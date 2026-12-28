package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/ratelimit"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/reliability"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/strategy"
)

// mockStrategy always returns a single ranked entry for the given provider/model.
type mockStrategy struct {
	providerID string
	modelID    string
}

func (m *mockStrategy) Name() string { return "mock" }
func (m *mockStrategy) Rank(_ strategy.Request, _ []catalog.CatalogEntry, _ *models.EnrichedCatalog) []strategy.RankedEntry {
	return []strategy.RankedEntry{{
		ProviderID: m.providerID,
		ModelID:    m.modelID,
	}}
}

// newTestChain builds a minimal FallbackChain pointing at the given server URL.
func newTestChain(serverURL, providerID, modelID string) (*FallbackChain, *ratelimit.GlobalTracker, *catalog.Catalog) {
	cat := &catalog.Catalog{
		Entries: []catalog.CatalogEntry{
			{ProviderID: providerID, ModelID: modelID, IsFree: true, TierType: "free"},
		},
	}
	rl := ratelimit.NewGlobalTracker()
	rel := reliability.New()
	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: providerID, BaseURL: serverURL, Enabled: true},
		},
		Fallback: config.FallbackConfig{MaxAttempts: 3},
	}
	fc := &FallbackChain{
		Cfg:                cfg,
		Strategy:           &mockStrategy{providerID: providerID, modelID: modelID},
		Catalog:            cat,
		RateLimiter:        rl,
		ReliabilityTracker: rel,
		HTTPClient:         &http.Client{},
	}
	return fc, rl, cat
}

func TestFallbackChain_404TriggersCooldown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusNotFound)
	}))
	defer srv.Close()

	fc, rl, _ := newTestChain(srv.URL, "testprovider", "test-model")
	req := Request{
		Model:    "test-model",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	}

	_, _ = fc.Execute(context.Background(), req)

	if !rl.IsOnCooldown("testprovider/test-model") {
		t.Error("expected test-model to be on cooldown after 404")
	}
	if rl.IsOnCooldown("testprovider") {
		t.Error("a 404 for one model must not put the whole provider on cooldown")
	}
}

// The 30s 429 floor applies only when the provider sent no retry hint;
// an explicit Retry-After must be honored as-is.
func TestCooldown429_FloorOnlyWithoutHint(t *testing.T) {
	rl := ratelimit.NewGlobalTracker()
	fc := &FallbackChain{RateLimiter: rl}
	noHint := &Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       []byte(`{"error":{"message":"rate limited"}}`),
	}

	// No Retry-After / reset header: the 5s guessed backoff is floored at 30s.
	fc.cooldown429("testprovider", "guessed-model", 0, 1, noHint)
	until, ok := rl.CooldownUntil("testprovider/guessed-model")
	if !ok {
		t.Fatal("expected guessed-model on cooldown after a hint-less 429")
	}
	// Small slack for the time between setting and reading the cooldown.
	if wait := time.Until(until); wait < 29*time.Second {
		t.Errorf("wait = %v, want ~30s floor", wait)
	}

	// An explicit Retry-After is honored — no 30s floor on top of it.
	hinted := &Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"2"}},
		Body:       []byte(`{"error":{"message":"rate limited"}}`),
	}
	fc.cooldown429("testprovider", "hinted-model", 0, 1, hinted)
	until, ok = rl.CooldownUntil("testprovider/hinted-model")
	if !ok {
		t.Fatal("expected hinted-model on cooldown with a Retry-After hint")
	}
	if wait := time.Until(until); wait >= 30*time.Second {
		t.Errorf("wait = %v, want ~2s (Retry-After must not be floored)", wait)
	}
}

func TestFallbackChain_401TriggersCooldown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"unauthorized"}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()

	fc, rl, _ := newTestChain(srv.URL, "testprovider", "test-model")
	req := Request{
		Model:    "test-model",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	}

	_, _ = fc.Execute(context.Background(), req)

	if !rl.IsOnCooldown("testprovider") {
		t.Error("expected testprovider to be on cooldown after 401, got not on cooldown")
	}
}

// Requests share one catalog; a failing upstream must not write to it while
// other requests read it (run with -race).
func TestFallbackChain_ConcurrentFailuresDoNotRaceOnCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"slow down"}}`, http.StatusTooManyRequests)
	}))
	defer srv.Close()

	fc, _, cat := newTestChain(srv.URL, "testprovider", "test-model")
	req := Request{Model: "test-model", Messages: []map[string]any{{"role": "user", "content": "hi"}}}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = fc.Execute(context.Background(), req) }()
		go func() { defer wg.Done(); _ = cat.FreeEntries() }()
	}
	wg.Wait()
}

func TestBuildBodyServiceTierOnlyWhenConfigured(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderConfig{{ID: "groq", Enabled: true}}}
	fc := &FallbackChain{Cfg: cfg}
	raw := map[string]any{"model": "auto", "stream": true}

	body := fc.buildBody("groq", raw, "llama-3.3-70b-versatile")
	if _, ok := body["service_tier"]; ok {
		t.Fatalf("service_tier sent without config (free Groq orgs reject it): %v", body)
	}
	if _, ok := body["stream"]; ok {
		t.Fatalf("stream must be stripped for buffered fallback: %v", body)
	}

	cfg.Providers[0].NativeFeatures.ServiceTier = "flex"
	body = fc.buildBody("groq", raw, "llama-3.3-70b-versatile")
	if body["service_tier"] != "flex" {
		t.Fatalf("service_tier = %v, want flex", body["service_tier"])
	}
}

// Gemini's OpenAI-compatible endpoint 400s when a body carries both
// max_tokens and max_completion_tokens; buildBody must collapse the two
// spellings into max_tokens only.
func TestBuildBodyCollapsesMaxCompletionTokens(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderConfig{{ID: "gemini", Enabled: true}}}
	fc := &FallbackChain{Cfg: cfg}

	// Both present: max_tokens wins, max_completion_tokens is dropped.
	raw := map[string]any{"model": "auto", "max_tokens": 500, "max_completion_tokens": 800}
	body := fc.buildBody("gemini", raw, "gemini-3.5-flash")
	if _, ok := body["max_completion_tokens"]; ok {
		t.Fatalf("max_completion_tokens must be stripped when max_tokens is set: %v", body)
	}
	if got, _ := toInt(body["max_tokens"]); got != 500 {
		t.Fatalf("max_tokens = %d, want 500", got)
	}

	// Only max_completion_tokens: renamed to max_tokens so caps and quotas see it.
	raw = map[string]any{"model": "auto", "max_completion_tokens": 800}
	body = fc.buildBody("gemini", raw, "gemini-3.5-flash")
	if _, ok := body["max_completion_tokens"]; ok {
		t.Fatalf("max_completion_tokens must be normalized to max_tokens: %v", body)
	}
	if got, _ := toInt(body["max_tokens"]); got != 800 {
		t.Fatalf("max_tokens = %d, want 800", got)
	}
}

// Every provider attempt builds its body from the same parsed request.
// buildBody must hand each attempt its own messages, so a provider-specific
// transform (a tool-call rewrite, say) cannot leak into another provider's
// attempt — or into the caller's request.
func TestBuildBodyAttemptsDoNotShareMessages(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderConfig{{ID: "gemini", Enabled: true}}}
	fc := &FallbackChain{Cfg: cfg}
	raw := map[string]any{
		"model": "auto",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "call-1", "type": "function",
					"function": map[string]any{"name": "get_weather", "arguments": "{}"}},
			}},
		},
	}

	first := fc.buildBody("gemini", raw, "gemini-3.5-flash")
	// A provider-specific transform writes into the first attempt's body.
	toolCall := first["messages"].([]any)[1].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	toolCall["extra_content"] = map[string]any{"google": map[string]any{"thought_signature": "sig"}}

	second := fc.buildBody("groq", raw, "llama-3.3-70b-versatile")
	if leaked := second["messages"].([]any)[1].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["extra_content"]; leaked != nil {
		t.Fatalf("tool-call rewrite leaked into the next provider's attempt: %v", leaked)
	}
	if leaked := raw["messages"].([]any)[1].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["extra_content"]; leaked != nil {
		t.Fatalf("tool-call rewrite leaked into the caller's request: %v", leaked)
	}
}

// Groq rejects a replayed assistant message that carries reasoning_content,
// reasoning_details or annotations with a 400 ("property '…' is
// unsupported", verified 2026-12-12; reported in #54). Reasoning models on
// other providers return these fields and clients send them back, so a
// multi-turn chat that fell over to Groq failed. "reasoning" is accepted.
func TestBuildBodyStripsReplayedReasoningForGroq(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderConfig{
		{ID: "groq", Enabled: true}, {ID: "openrouter", Enabled: true},
	}}
	fc := &FallbackChain{Cfg: cfg}
	raw := map[string]any{
		"model": "auto",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi", "annotations": []any{}},
			map[string]any{"role": "assistant", "content": "hello",
				"reasoning":         "kept",
				"reasoning_content": "thinking",
				"reasoning_details": []any{map[string]any{"type": "reasoning.text", "text": "x"}},
				"annotations":       []any{},
			},
			map[string]any{"role": "user", "content": "again"},
		},
	}

	body := fc.buildBody("groq", raw, "openai/gpt-oss-20b")
	asst := body["messages"].([]any)[1].(map[string]any)
	for _, f := range []string{"reasoning_content", "reasoning_details", "annotations"} {
		if _, ok := asst[f]; ok {
			t.Errorf("groq body still carries assistant %s: %v", f, asst)
		}
	}
	if asst["reasoning"] != "kept" || asst["content"] != "hello" {
		t.Errorf("groq body lost accepted fields: %v", asst)
	}
	if _, ok := body["messages"].([]any)[0].(map[string]any)["annotations"]; !ok {
		t.Errorf("only assistant messages should be touched")
	}

	// Other providers and the caller's request keep every field.
	other := fc.buildBody("openrouter", raw, "deepseek/deepseek-r1:free")
	if _, ok := other["messages"].([]any)[1].(map[string]any)["reasoning_content"]; !ok {
		t.Errorf("non-groq body lost reasoning_content")
	}
	if _, ok := raw["messages"].([]any)[1].(map[string]any)["reasoning_content"]; !ok {
		t.Errorf("caller's request was mutated")
	}
}

func TestIsZeroQuota(t *testing.T) {
	gemini := []byte(`[{"error":{"code":429,"message":"Quota exceeded for metric: generativelanguage.googleapis.com/generate_content_free_tier_requests, limit: 0, model: gemini-nano-banana-2.1"}}]`)
	if !isZeroQuota(gemini) {
		t.Error("Gemini zero-quota 429 not detected")
	}
	if isZeroQuota([]byte(`{"error":{"message":"limit: 10, model: x"}}`)) {
		t.Error("limit: 10 detected as zero quota")
	}
}

// listStrategy returns the given entries in order.
type listStrategy []strategy.RankedEntry

func (l listStrategy) Name() string { return "list" }
func (l listStrategy) Rank(_ strategy.Request, _ []catalog.CatalogEntry, _ *models.EnrichedCatalog) []strategy.RankedEntry {
	return l
}

func TestFallbackChain_429TriesNextModelOfSameProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "paid-model" {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"message":"Quota exceeded for metric: free_tier_requests, limit: 0, model: paid-model"}}`))
			return
		}
		w.Write([]byte(`{"model":"free-model","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	fc, rl, _ := newTestChain(srv.URL, "gemini", "paid-model")
	fc.Strategy = listStrategy{
		{ProviderID: "gemini", ModelID: "paid-model"},
		{ProviderID: "gemini", ModelID: "free-model"},
	}
	resp, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if err != nil {
		t.Fatalf("expected the second model to answer, got %v", err)
	}
	if resp.UsedModel != "free-model" {
		t.Errorf("UsedModel = %q, want free-model", resp.UsedModel)
	}
	if !rl.IsOnCooldown("gemini/paid-model") {
		t.Error("expected paid-model on cooldown after zero-quota 429")
	}
}

func TestFallbackChain_ModelErrorsCappedPerProvider(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusNotFound)
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "nvidia-nim", "m0")
	fc.Cfg.Fallback.MaxAttempts = 10
	fc.Cfg.Fallback.MaxModelsPerProvider = 3
	var ranked listStrategy
	for _, id := range []string{"m0", "m1", "m2", "m3", "m4", "m5"} {
		ranked = append(ranked, strategy.RankedEntry{ProviderID: "nvidia-nim", ModelID: id})
	}
	fc.Strategy = ranked
	_, _ = fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if calls != 3 {
		t.Errorf("provider called %d times, want 3 (max_models_per_provider)", calls)
	}
}

// With the per-provider cap disabled (0), one request walks every ranked
// ready model before giving up — no client-side retry needed to dig deeper.
func TestFallbackChain_ExhaustiveWalkTriesEveryReadyModel(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusNotFound)
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "gemini", "m0")
	fc.Cfg.Fallback.MaxAttempts = 100
	fc.Cfg.Fallback.MaxModelsPerProvider = 0 // unlimited
	var ranked listStrategy
	for i := 0; i < 6; i++ {
		ranked = append(ranked, strategy.RankedEntry{ProviderID: "gemini", ModelID: fmt.Sprintf("m%d", i)})
	}
	fc.Strategy = ranked
	_, _ = fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if calls != 6 {
		t.Errorf("walked %d models, want all 6 (exhaustive walk)", calls)
	}
}

func TestStripGeminiThoughts(t *testing.T) {
	in := []byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"<thought>*   Question: capital?\n    *   Rome.</thought>Rome"}}],"model":"gemma-4-26b-a4b-it"}`)
	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(StripGeminiThoughts(in), &out); err != nil {
		t.Fatal(err)
	}
	if got := out.Choices[0].Message.Content; got != "Rome" {
		t.Errorf("content = %q, want Rome", got)
	}
	if out.Model != "gemma-4-26b-a4b-it" {
		t.Errorf("model field lost: %q", out.Model)
	}
	plain := []byte(`{"choices":[{"message":{"content":"no thoughts here"}}]}`)
	if string(StripGeminiThoughts(plain)) != string(plain) {
		t.Error("body without <thought> must be returned unchanged")
	}
}

// Provider: OpenRouter — the free tier rejects a models[] array with more
// than 3 items (400 "'models' array must have 3 items or fewer"). The
// native fallback must cap the array to the best-ranked models.
func TestFallbackChain_OpenRouterModelsArrayCappedAtThree(t *testing.T) {
	// Handler goroutines can outlive the request that spawned them, so the
	// capture is synchronized (run with -race).
	var mu sync.Mutex
	var gotModels []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if arr, ok := body["models"].([]any); ok {
			mu.Lock()
			gotModels = arr
			mu.Unlock()
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "openrouter", "m0")
	fc.Cfg.Fallback.MaxAttempts = 50
	var ranked listStrategy
	for i := 0; i < 5; i++ {
		ranked = append(ranked, strategy.RankedEntry{ProviderID: "openrouter", ModelID: fmt.Sprintf("m%d", i)})
	}
	fc.Strategy = ranked
	_, _ = fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	mu.Lock()
	got := len(gotModels)
	mu.Unlock()
	if got != openRouterModelsArrayLimit {
		t.Errorf("models[] array has %d items, want capped at %d", got, openRouterModelsArrayLimit)
	}
}

// A transport timeout on one model must not stop the walk (nor kill the
// whole provider): the model cools down and its siblings are tried.
func TestFallbackChain_TransportTimeoutWalksOn(t *testing.T) {
	// The slow handler goroutines are still finishing when Execute returns
	// (the proxy cancels its side at the provider timeout), so plain counters
	// race with the assertions — sync/atomic and a short wait keep -race happy.
	var slowCalls, goodCalls atomic.Int64
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowCalls.Add(1)
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodCalls.Add(1)
		w.Write([]byte(`{"model":"good-model","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer good.Close()

	fc, rl, _ := newTestChain(slow.URL, "slowprovider", "m0")
	fc.Cfg.Providers[0].Timeout = "80ms"
	fc.Cfg.Providers = append(fc.Cfg.Providers, config.ProviderConfig{
		ID: "good", BaseURL: good.URL, Enabled: true,
	})
	fc.Cfg.Fallback.MaxAttempts = 50
	fc.Strategy = listStrategy{
		{ProviderID: "slowprovider", ModelID: "m0"},
		{ProviderID: "slowprovider", ModelID: "m1"},
		{ProviderID: "good", ModelID: "good-model"},
	}
	resp, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if err != nil || resp.UsedModel != "good-model" {
		t.Fatalf("expected good-model after the slow provider timed out, got resp=%v err=%v", resp, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for slowCalls.Load() != 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := slowCalls.Load(); got != 2 {
		t.Errorf("slow provider called %d times, want 2 (both its models tried)", got)
	}
	if got := goodCalls.Load(); got != 1 {
		t.Errorf("good provider called %d times, want 1", got)
	}
	if !rl.IsOnCooldown("slowprovider/m0") {
		t.Error("timed-out model was not cooled down")
	}
}

// A model-specific 400 skips the provider for this request (a malformed
// request would fail on every model), but cools the model down so the next
// request reaches the provider's next model.
func TestFallbackChain_400CoolsDownModelForLaterRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "interactions-only" {
			http.Error(w, `{"error":{"code":400,"message":"This model only supports Interactions API."}}`, http.StatusBadRequest)
			return
		}
		w.Write([]byte(`{"model":"chat-model","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	fc, rl, _ := newTestChain(srv.URL, "gemini", "interactions-only")
	fc.Strategy = listStrategy{
		{ProviderID: "gemini", ModelID: "interactions-only"},
		{ProviderID: "gemini", ModelID: "chat-model"},
	}
	req := Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}}
	// The 400 blames the model, so the provider's next model answers at once.
	if resp, err := fc.Execute(context.Background(), req); err != nil || resp.UsedModel != "chat-model" {
		t.Fatalf("a model-specific 400 should move on to the next model, got resp=%v err=%v", resp, err)
	}
	if !rl.IsOnCooldown("gemini/interactions-only") {
		t.Fatal("model that answered 400 was not cooled down")
	}
	resp, err := fc.Execute(context.Background(), req)
	if err != nil || resp.UsedModel != "chat-model" {
		t.Fatalf("next request should reach chat-model, got resp=%v err=%v", resp, err)
	}
}

func TestFallbackChain_OverloadedModelTriesNext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "busy-model" {
			http.Error(w, `{"error":{"code":503,"message":"This model is currently experiencing high demand."}}`, http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"model":"idle-model","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "gemini", "busy-model")
	fc.Strategy = listStrategy{
		{ProviderID: "gemini", ModelID: "busy-model"},
		{ProviderID: "gemini", ModelID: "idle-model"},
	}
	resp, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if err != nil || resp.UsedModel != "idle-model" {
		t.Fatalf("expected idle-model after a 503 on busy-model, got resp=%v err=%v", resp, err)
	}
}

func TestFallbackChain_AuthErrorSkipsProvider(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, `{"error":{"message":"Invalid API Key"}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "groq", "a")
	fc.Strategy = listStrategy{{ProviderID: "groq", ModelID: "a"}, {ProviderID: "groq", ModelID: "b"}}
	_, _ = fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if calls != 1 {
		t.Errorf("provider called %d times after 401, want 1", calls)
	}
}

func TestCallProviderHonorsTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "slow", "m")
	pc := fc.Cfg.Providers[0]
	pc.Timeout = "50ms"
	start := time.Now()
	_, err := fc.callProvider(context.Background(), pc, map[string]any{"model": "m"})
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if time.Since(start) > 400*time.Millisecond {
		t.Errorf("timeout not applied: took %v", time.Since(start))
	}
}

func TestFallbackChain_ModelErrorsDoNotCoolDownProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"limit: 0, model: x"}}`, http.StatusTooManyRequests)
	}))
	defer srv.Close()

	fc, rl, _ := newTestChain(srv.URL, "gemini", "m0")
	fc.Cfg.Fallback.MaxAttempts = 20
	var ranked listStrategy
	for i := 0; i < 12; i++ {
		ranked = append(ranked, strategy.RankedEntry{ProviderID: "gemini", ModelID: fmt.Sprintf("m%d", i)})
	}
	fc.Strategy = ranked
	for i := 0; i < 4; i++ {
		_, _ = fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	}
	if rl.IsOnCooldown("gemini") {
		t.Error("model-level 429s must not put the whole provider on cooldown")
	}
}

func TestFallbackChain_EmptyTruncatedTriesNextModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "reasoner" {
			w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":""},"finish_reason":"length"}]}`))
			return
		}
		w.Write([]byte(`{"model":"chat-model","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "groq", "reasoner")
	fc.Strategy = listStrategy{
		{ProviderID: "groq", ModelID: "reasoner"},
		{ProviderID: "groq", ModelID: "chat-model"},
	}
	resp, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if err != nil || resp.UsedModel != "chat-model" {
		t.Fatalf("expected chat-model after empty truncated reply, got resp=%v err=%v", resp, err)
	}
}

func TestFallbackChain_EmptyTruncatedReturnedWhenNothingElse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":""},"finish_reason":"length"}]}`))
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "groq", "reasoner")
	fc.Strategy = listStrategy{{ProviderID: "groq", ModelID: "reasoner"}}
	resp, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if err != nil || resp.UsedModel != "reasoner" {
		t.Fatalf("expected the truncated reply rather than exhaustion, got resp=%v err=%v", resp, err)
	}
	if !resp.Truncated {
		t.Error("a last-resort truncated reply must be flagged so it is not cached")
	}
}

func TestIsEmptyTruncated(t *testing.T) {
	cases := map[string]bool{
		`{"choices":[{"message":{"content":""},"finish_reason":"length"}]}`:                     true,
		`{"choices":[{"message":{"content":null},"finish_reason":"length"}]}`:                   true,
		`{"choices":[{"message":{"content":"partial"},"finish_reason":"length"}]}`:              false,
		`{"choices":[{"message":{"content":""},"finish_reason":"stop"}]}`:                       false,
		`{"choices":[{"message":{"content":null,"tool_calls":[{}]},"finish_reason":"length"}]}`: false,
		`not json`: false,
	}
	for body, want := range cases {
		if got := isEmptyTruncated([]byte(body)); got != want {
			t.Errorf("isEmptyTruncated(%s) = %v, want %v", body, got, want)
		}
	}
}

func TestFallbackChain_OpenRouterFollowsStrategyOrder(t *testing.T) {
	orHits := 0
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		orHits++
		w.Write([]byte(`{"model":"or-model","choices":[{"message":{"content":"from openrouter"}}]}`))
	}))
	defer or.Close()
	groq := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"model":"fast","choices":[{"message":{"content":"from groq"}}]}`))
	}))
	defer groq.Close()

	fc, _, _ := newTestChain(groq.URL, "groq", "fast")
	fc.Cfg.Providers = append(fc.Cfg.Providers, config.ProviderConfig{ID: "openrouter", BaseURL: or.URL, Enabled: true})
	ranked := listStrategy{
		{ProviderID: "groq", ModelID: "fast"},
		{ProviderID: "openrouter", ModelID: "or-model"},
	}
	fc.Strategy = ranked
	resp, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if err != nil || resp.UsedModel != "fast" {
		t.Fatalf("expected groq (ranked first) to answer, got resp=%v err=%v", resp, err)
	}
	if orHits != 0 {
		t.Errorf("openrouter called %d times although groq was ranked first and answered", orHits)
	}

	// Ranked first, OpenRouter answers before Groq is tried.
	fc.Strategy = listStrategy{ranked[1], ranked[0]}
	resp, err = fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if err != nil || resp.UsedModel != "or-model" {
		t.Fatalf("expected openrouter (ranked first) to answer, got resp=%v err=%v", resp, err)
	}
}

// Daily usage is persisted from the provider trackers, so a successful
// request has to be counted there or usage.json stays empty.
func TestFallbackChain_SuccessIsCountedInDailyUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	fc, rl, _ := newTestChain(srv.URL, "testprovider", "test-model")
	for i := 0; i < 2; i++ {
		if _, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := rl.Snapshot().Providers["testprovider"].ModelDayCounts["test-model"]; got != 2 {
		t.Errorf("daily count = %d, want 2", got)
	}
}

// One Gemini model over its local quota must not hide the other Gemini models.
func TestFallbackChain_GeminiModelOverQuotaTriesNextGeminiModel(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body["model"].(string)
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "gemini", "full")
	fc.Strategy = listStrategy{{ProviderID: "gemini", ModelID: "full"}, {ProviderID: "gemini", ModelID: "spare"}}
	gt := ratelimit.NewGeminiTracker()
	gt.SetLimits("full", ratelimit.GeminiModelLimits{RPM: 1})
	gt.RecordRequest("full", 0)
	fc.GeminiTracker = gt

	if _, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}}); err != nil {
		t.Fatalf("expected the spare Gemini model to answer: %v", err)
	}
	if gotModel != "spare" {
		t.Errorf("upstream got model %q, want spare", gotModel)
	}
}

// A HuggingFace cold-start wait must end when the client goes away.
func TestFallbackChain_HFLoadingWaitHonoursContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":"Model is currently loading","estimated_time":30}`))
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "huggingface", "m")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	fc.Execute(ctx, Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Execute took %s after the context ended; the wait ignores ctx", took.Round(time.Millisecond))
	}
}

// max_attempts: 0 walks every ranked provider; a negative value falls back
// to the default of 5; a positive value caps the walk.
func TestFallbackChain_MaxAttempts(t *testing.T) {
	const providers = 8 // more than the default cap, so 0 must go past it
	for _, tc := range []struct {
		name      string
		max       int
		wantCalls int32
		wantOK    bool
	}{
		{"zero is unlimited", 0, providers, true},
		{"negative uses default 5", -1, 5, false},
		{"positive caps", 3, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				if body["model"] == "last" {
					io.WriteString(w, okBody)
					return
				}
				http.Error(w, `{"error":{"message":"unavailable"}}`, http.StatusServiceUnavailable)
			}))
			defer srv.Close()

			fc, _, _ := newTestChain(srv.URL, "p0", "m")
			fc.Cfg.Fallback.MaxAttempts = tc.max
			var ranked listStrategy
			fc.Cfg.Providers = nil
			for i := 0; i < providers; i++ {
				id, model := fmt.Sprintf("p%d", i), "m"
				if i == providers-1 {
					model = "last"
				}
				fc.Cfg.Providers = append(fc.Cfg.Providers, config.ProviderConfig{ID: id, BaseURL: srv.URL, Enabled: true})
				ranked = append(ranked, strategy.RankedEntry{ProviderID: id, ModelID: model})
			}
			fc.Strategy = ranked

			_, err := fc.Execute(context.Background(), hiReq())
			if (err == nil) != tc.wantOK {
				t.Fatalf("err = %v, want success %v", err, tc.wantOK)
			}
			if n := calls.Load(); n != tc.wantCalls {
				t.Errorf("upstream calls = %d, want %d", n, tc.wantCalls)
			}
		})
	}
}

// min_providers: a provider that fails on several models must not use up
// max_attempts before others had a turn. Once the budget is spent, only
// providers not tried yet are called, one model each.
func TestFallbackChain_MinProviders(t *testing.T) {
	// "a" and "b" take turns in the ranking, so counting changes of provider
	// instead of different providers would stop too early.
	interleaved := []string{"a/1", "b/1", "a/2", "b/2", "c/ok"}
	sameFirst := []string{"a/1", "a/2", "a/3", "a/4", "b/1", "b/2", "c/ok"}
	for _, tc := range []struct {
		name         string
		ranked       []string
		status       int // what every model but "ok" answers
		max, min     int
		maxPerProv   int
		cooled, dead string // a provider on cooldown, one that cannot be reached
		want         string // models called, in order
		wantOK       bool
	}{
		{name: "off: the budget is a hard cap", ranked: sameFirst, status: 404, max: 3, want: "a/1,a/2,a/3"},
		{name: "negative is off", ranked: sameFirst, status: 404, max: 3, min: -1, want: "a/1,a/2,a/3"},
		{name: "one model per new provider", ranked: sameFirst, status: 404, max: 3, min: 3, want: "a/1,a/2,a/3,b/1,c/ok", wantOK: true},
		{name: "stops once enough were tried", ranked: sameFirst, status: 404, max: 3, min: 2, want: "a/1,a/2,a/3,b/1"},
		{name: "met within the budget", ranked: interleaved, status: 404, max: 4, min: 2, want: "a/1,b/1,a/2,b/2"},
		{name: "counts different providers", ranked: interleaved, status: 404, max: 3, min: 3, want: "a/1,b/1,a/2,c/ok", wantOK: true},
		{name: "all models of the first provider", ranked: sameFirst, status: 404, max: 1, min: 3, maxPerProv: -1, want: "a/1,b/1,c/ok", wantOK: true},
		{name: "provider-level failures count", ranked: []string{"a/1", "b/1", "c/ok"}, status: 401, max: 1, min: 2, want: "a/1,b/1"},
		{name: "a provider on cooldown does not count", ranked: sameFirst, status: 404, max: 3, min: 2, cooled: "b", want: "a/1,a/2,a/3,c/ok", wantOK: true},
		{name: "an unreachable provider does not count", ranked: sameFirst, status: 404, max: 3, min: 2, dead: "b", want: "a/1,a/2,a/3,c/ok", wantOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var called []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				model, _ := body["model"].(string)
				called = append(called, strings.Trim(r.URL.Path[:2], "/")+"/"+model)
				if model == "ok" {
					io.WriteString(w, okBody)
					return
				}
				http.Error(w, `{"error":{"message":"no"}}`, tc.status)
			}))
			defer srv.Close()

			fc, rl, _ := newTestChain(srv.URL, "a", "1")
			fc.Cfg.Fallback = config.FallbackConfig{MaxAttempts: tc.max, MinProviders: tc.min, MaxModelsPerProvider: tc.maxPerProv}
			fc.Cfg.Providers = nil
			for _, id := range []string{"a", "b", "c"} {
				base := srv.URL + "/" + id
				if id == tc.dead {
					base = "http://127.0.0.1:1" // nothing listens here
				}
				fc.Cfg.Providers = append(fc.Cfg.Providers, config.ProviderConfig{ID: id, BaseURL: base, Enabled: true})
			}
			if tc.cooled != "" {
				rl.SetCooldown(tc.cooled, time.Now().Add(time.Hour))
			}
			var ranked listStrategy
			for _, m := range tc.ranked {
				p, model, _ := strings.Cut(m, "/")
				ranked = append(ranked, strategy.RankedEntry{ProviderID: p, ModelID: model})
			}
			fc.Strategy = ranked

			_, err := fc.Execute(context.Background(), hiReq())
			if got := strings.Join(called, ","); got != tc.want {
				t.Errorf("called %s, want %s", got, tc.want)
			}
			if (err == nil) != tc.wantOK {
				t.Errorf("err = %v, want success %v", err, tc.wantOK)
			}
		})
	}
}

// When OpenRouter's models[] call fails because of the models (retired, rate
// limited upstream, empty answer), the openrouter/free router can still find
// one that answers. Only a failure of the provider itself rules it out.
func TestFallbackChain_OpenRouterLastResortAfterModelFailure(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string // models asked, in order
	}{
		{"404", 404, `{"error":{"message":"No endpoints found"}}`, "a:free,openrouter/free"},
		{"upstream 429", 429, `{"error":{"message":"Provider returned error"}}`, "a:free,openrouter/free"},
		{"empty answer", 200, `{"model":"a:free","choices":[{"message":{"content":""},"finish_reason":"stop"}]}`, "a:free,openrouter/free"},
		{"prompt too long", 400, `{"error":{"message":"This endpoint's maximum context length is 8192 tokens"}}`, "a:free,openrouter/free"},
		{"key rejected", 401, `{"error":{"message":"No auth credentials found"}}`, "a:free"},
	}
	for _, c := range cases {
		for _, perProvider := range []int{0, 1, 3} {
			t.Run(fmt.Sprintf("%s, %d models per provider", c.name, perProvider), func(t *testing.T) {
				var asked []string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					json.NewDecoder(r.Body).Decode(&body)
					m, _ := body["model"].(string)
					asked = append(asked, m)
					if m == "openrouter/free" {
						io.WriteString(w, okBody)
						return
					}
					w.WriteHeader(c.status)
					io.WriteString(w, c.body)
				}))
				defer srv.Close()

				fc, _, _ := newTestChain(srv.URL, "openrouter", "a:free")
				fc.Cfg.Fallback.MaxModelsPerProvider = perProvider
				resp, err := fc.Execute(context.Background(), hiReq())
				if got := strings.Join(asked, ","); got != c.want {
					t.Errorf("asked %s, want %s", got, c.want)
				}
				if answered := err == nil && resp.StatusCode == 200; answered != strings.HasSuffix(c.want, "openrouter/free") {
					t.Errorf("answered = %v (resp %+v, err %v)", answered, resp, err)
				}
			})
		}
	}
}

// parallel must reach a provider with a key even when all faster ones have
// none.
func TestFallbackChain_ParallelSkipsProvidersWithoutKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, okBody)
	}))
	defer srv.Close()

	fc, _, _ := newTestChain(srv.URL, "", "")
	fc.Strategy = &strategy.StrategyParallel{}
	fc.Cfg.Providers, fc.Catalog.Entries = nil, nil
	for _, id := range []string{"cerebras", "groq", "gemini", "nvidia-nim"} { // fastest first
		p := config.ProviderConfig{ID: id, BaseURL: srv.URL, Enabled: true, APIKeyEnv: "FLPR_TEST_NOT_SET"}
		if id == "nvidia-nim" {
			p.APIKeyEnv, p.APIKey = "", "k"
		}
		fc.Cfg.Providers = append(fc.Cfg.Providers, p)
		fc.Catalog.Entries = append(fc.Catalog.Entries, catalog.CatalogEntry{ProviderID: id, ModelID: "llama-8b", IsFree: true})
	}
	resp, err := fc.Execute(context.Background(), hiReq())
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("resp %+v, err %v; nvidia-nim has a key and answers", resp, err)
	}
}

// "Prompt too long" is about one model's window. The provider's next model is
// worth a call only if its window is known to be larger; otherwise the
// attempts go to the other providers.
func TestFallbackChain_PromptTooLongTriesLargerModel(t *testing.T) {
	type model struct {
		id     string
		window int
	}
	cases := []struct {
		name   string
		models []model // provider alpha, in ranked order
		fits   string  // the model of alpha that answers
		want   string
	}{
		{"larger model answers", []model{{"small", 8192}, {"large", 131072}}, "large", "small,large"},
		{"same and unknown windows are skipped", []model{{"small", 8192}, {"twin", 8192}, {"unknown", 0}}, "", "small,beta"},
		{"smaller ones on the way are skipped", []model{{"mid", 32768}, {"small", 8192}, {"large", 131072}}, "large", "mid,large"},
		{"known window after an unknown one", []model{{"unknown", 0}, {"large", 131072}}, "large", "unknown,large"},
		{"each rejection raises the bar", []model{{"a", 8192}, {"b", 32768}, {"c", 32768}, {"d", 8192}}, "", "a,b,beta"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var asked []string
			alpha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				m, _ := body["model"].(string)
				asked = append(asked, m)
				if m == c.fits {
					io.WriteString(w, okBody)
					return
				}
				http.Error(w, `{"error":{"code":"context_length_exceeded"}}`, http.StatusBadRequest)
			}))
			defer alpha.Close()
			beta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, "beta")
				io.WriteString(w, okBody)
			}))
			defer beta.Close()

			fc := twoProviderChain(alpha.URL, beta.URL)
			fc.Stream = false
			var ranked listStrategy
			for _, m := range c.models {
				ranked = append(ranked, strategy.RankedEntry{ProviderID: "alpha", ModelID: m.id,
					Entry: &catalog.CatalogEntry{ProviderID: "alpha", ModelID: m.id, ContextWindow: m.window}})
			}
			fc.Strategy = append(ranked, strategy.RankedEntry{ProviderID: "beta", ModelID: "beta"})

			resp, err := fc.Execute(context.Background(), hiReq())
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("resp %+v, err %v", resp, err)
			}
			if got := strings.Join(asked, ","); got != c.want {
				t.Errorf("asked %s, want %s", got, c.want)
			}
			for _, m := range c.models {
				if fc.RateLimiter.IsOnCooldown("alpha/" + m.id) {
					t.Errorf("alpha/%s rests although only this prompt was too long", m.id)
				}
			}
		})
	}
}
