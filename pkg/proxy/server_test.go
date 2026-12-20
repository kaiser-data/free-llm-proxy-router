package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/ratelimit"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/reliability"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/selector"
)

// newTestServer builds a Server with one free Gemini model served by upstreamURL.
func newTestServer(upstreamURL string, cacheTTL int) *Server {
	cfg := &config.Config{
		Providers: []config.ProviderConfig{{ID: "gemini", BaseURL: upstreamURL, Enabled: true}},
		Fallback:  config.FallbackConfig{MaxAttempts: 3},
	}
	cfg.Proxy.Strategy = "adaptive"
	cfg.Proxy.CacheTTL = cacheTTL
	cat := &catalog.Catalog{Entries: []catalog.CatalogEntry{{ProviderID: "gemini", ModelID: "gemma", IsFree: true}}}
	rl, rel := ratelimit.NewGlobalTracker(), reliability.New()
	reg := selector.MustDefaultEngine(selector.WithSuccessRate(rel.SuccessRate), selector.WithCooldown(rl.IsOnCooldown))
	s, err := NewServer(cfg, cat, reg, rl, nil, rel)
	if err != nil {
		panic(err)
	}
	return s
}

// StripGeminiThoughts shortens the body; the upstream Content-Length must not
// reach the client or the response is cut off.
func TestChatCompletions_RewrittenBodyIsNotTruncated(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"model":"gemma","choices":[{"message":{"content":"<thought>long hidden reasoning</thought>Rome"},"finish_reason":"stop"}]}`
		w.Header().Set("Content-Length", fmtLen(body))
		w.Header().Set("X-Ratelimit-Remaining-Requests", "7")
		w.Header().Set("Set-Cookie", "upstream=1")
		io.WriteString(w, body)
	}))
	defer upstream.Close()

	proxy := httptest.NewServer(http.HandlerFunc(newTestServer(upstream.URL, 0).handleChatCompletions))
	defer proxy.Close()

	resp, err := http.Post(proxy.URL, "application/json", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"capital of Italy?"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading proxied body: %v", err)
	}
	if !strings.Contains(string(got), `"Rome"`) || strings.Contains(string(got), "thought") {
		t.Errorf("body = %s", got)
	}
	if resp.Header.Get("X-Ratelimit-Remaining-Requests") != "7" {
		t.Error("rate-limit headers should still be forwarded")
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Error("upstream cookies must not be forwarded")
	}
}

func TestChatCompletions_TruncatedReplyIsNotCached(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.WriteString(w, `{"model":"gemma","choices":[{"message":{"content":""},"finish_reason":"length"}]}`)
	}))
	defer upstream.Close()

	s := newTestServer(upstream.URL, 300)
	body := `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
		if rec.Header().Get("X-Cache") == "HIT" {
			t.Fatal("empty truncated reply was served from cache")
		}
	}
	if calls < 2 {
		t.Errorf("upstream calls = %d, want a fresh call per request", calls)
	}
}

// YAML numbers from agent profiles are ints; a strategy's max_tokens_cap must
// not mistake a profile's max_tokens for "unset" and raise it.
func TestBuildBody_ProfileIntMaxTokensKeptUnderCap(t *testing.T) {
	cfg := &config.Config{}
	cfg.Proxy.StrategyOverrides = map[string]map[string]any{"mock": {"max_tokens_cap": 4096}}
	fc := &FallbackChain{Cfg: cfg, Strategy: &mockStrategy{}}
	body := fc.buildBody("groq", map[string]any{"max_tokens": 500}, "m")
	if got, _ := toInt(body["max_tokens"]); got != 500 {
		t.Errorf("max_tokens = %v, want 500", body["max_tokens"])
	}
	body = fc.buildBody("groq", map[string]any{"max_tokens": 9000}, "m")
	if got, _ := toInt(body["max_tokens"]); got != 4096 {
		t.Errorf("max_tokens = %v, want capped 4096", body["max_tokens"])
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1": true, "::1": true, "localhost": true,
		"0.0.0.0": false, "": false, "192.168.1.5": false,
	} {
		if got := isLoopbackHost(host); got != want {
			t.Errorf("isLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func fmtLen(s string) string { return strconv.Itoa(len(s)) }

// B7: when every provider fails, clients must see a retryable error, not a
// fake assistant reply they would treat as a real answer.
func TestChatCompletions_ExhaustedChainReturns503(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	for _, stream := range []bool{false, true} {
		s := newTestServer(upstream.URL, 0)
		body := `{"model":"auto","messages":[{"role":"user","content":"hi"}],"stream":` + strconv.FormatBool(stream) + `}`
		rec := httptest.NewRecorder()
		s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("stream=%v: status = %d, want 503; body %s", stream, rec.Code, rec.Body)
		}
		if ra, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || ra < 1 {
			t.Errorf("stream=%v: Retry-After = %q, want an integer >= 1", stream, rec.Header().Get("Retry-After"))
		}
		if !strings.Contains(rec.Body.String(), `"all_providers_exhausted"`) || strings.Contains(rec.Body.String(), "choices") {
			t.Errorf("stream=%v: body = %s", stream, rec.Body)
		}
	}
}

func TestRetryAfterSeconds(t *testing.T) {
	cases := []struct {
		in   time.Time
		want int
	}{
		{time.Time{}, 5},
		{time.Now().Add(-time.Minute), 1},
		{time.Now().Add(90*time.Second + 500*time.Millisecond), 91},
	}
	for _, c := range cases {
		if got := retryAfterSeconds(c.in); got != c.want {
			t.Errorf("retryAfterSeconds(%v) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestDirectModel_SuccessIsCountedInDailyUsage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"model":"gemma","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()

	s := newTestServer(upstream.URL, 0)
	rec := httptest.NewRecorder()
	s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gemini/gemma","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := s.rateLimiter.Snapshot().Providers["gemini"].ModelDayCounts["gemma"]; got != 1 {
		t.Errorf("daily count = %d, want 1", got)
	}
}

// A client's max_completion_tokens is its explicit budget: an agent profile's
// max_tokens default must not replace it, and the upstream must see only one
// of the two spellings (Gemini 400s on both).
func TestChatCompletions_MaxCompletionTokensBeatsProfileDefault(t *testing.T) {
	var got map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		io.WriteString(w, `{"model":"gemma","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()

	s := newTestServer(upstream.URL, 0)
	s.config().Proxy.Agents = map[string]config.AgentProfile{
		"my-agent": {Strategy: "adaptive", Defaults: map[string]any{"max_tokens": 4096}},
	}
	body := `{"model":"my-agent","max_completion_tokens":800,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Errorf("upstream got max_completion_tokens: %v", got)
	}
	if mt, _ := toInt(got["max_tokens"]); mt != 800 {
		t.Errorf("upstream max_tokens = %v, want client's 800", got["max_tokens"])
	}
}

// A profile override of stream must change how the proxy serves the request,
// not only the body: a client asking for SSE through a profile that forces
// stream:false gets one buffered JSON answer.
func TestChatCompletions_ProfileStreamOverrideChangesRouting(t *testing.T) {
	var got map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"gemma","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()

	s := newTestServer(upstream.URL, 0)
	s.config().Proxy.Agents = map[string]config.AgentProfile{
		"batch-agent": {Strategy: "adaptive", Overrides: map[string]any{"stream": false}},
	}
	body := `{"model":"batch-agent","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want JSON: the profile turned streaming off", ct)
	}
	if _, ok := got["stream"]; ok {
		t.Errorf("upstream got stream=%v, want it absent", got["stream"])
	}
}

// DNS pre-resolution runs in the background: a reload whose host cannot
// resolve returns at once, and the server keeps working.
func TestUpdateConfig_DNSPreResolveDoesNotBlock(t *testing.T) {
	s := newTestServer("http://127.0.0.1:1", 0)

	started := make(chan string, 1)
	release := make(chan struct{})
	prev := lookupHost
	lookupHost = func(h string) ([]string, error) {
		started <- h
		<-release // a lookup that hangs until the test ends
		return nil, nil
	}

	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: "bad", BaseURL: "http://this-host-does-not-exist.example.invalid/v1", Enabled: true},
			{ID: "gemini", BaseURL: "http://127.0.0.1:1/v1", Enabled: true},
		},
		Fallback: config.FallbackConfig{MaxAttempts: 3},
	}
	cfg.Proxy.Strategy = "adaptive"

	done := make(chan error, 1)
	go func() { done <- s.UpdateConfig(cfg) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("UpdateConfig blocked on a DNS lookup")
	}
	if h := <-started; h != "this-host-does-not-exist.example.invalid" {
		t.Errorf("looked up %q, want the bad host only (IP literals are skipped)", h)
	}
	// The goroutine has read lookupHost; restoring it now cannot race.
	close(release)
	lookupHost = prev

	rec := httptest.NewRecorder()
	s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("after reload: status = %d, want 503; body %s", rec.Code, rec.Body)
	}
}

func TestDNSHostsToResolve(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderConfig{
		{ID: "a", BaseURL: "https://api.groq.com/openai/v1", Enabled: true},
		{ID: "b", BaseURL: "https://api.groq.com:443/v1", Enabled: true}, // same host, deduplicated
		{ID: "c", BaseURL: "http://127.0.0.1:8080/v1", Enabled: true},    // IP literal
		{ID: "d", BaseURL: "http://[::1]:8080/v1", Enabled: true},        // IPv6 literal
		{ID: "e", BaseURL: "https://openrouter.ai/api/v1", Enabled: false},
		{ID: "f", BaseURL: "http://localhost:11434/v1", Enabled: true},
	}}
	got := strings.Join(dnsHostsToResolve(cfg), ",")
	if want := "api.groq.com,localhost"; got != want {
		t.Errorf("hosts = %q, want %q", got, want)
	}
}

// readFields re-reads everything a profile can change, and resets what the
// profile removed.
func TestRequest_ReadFieldsAfterProfileChange(t *testing.T) {
	raw := map[string]any{
		"stream":     true,
		"max_tokens": float64(100),
		"messages":   []any{map[string]any{"role": "user", "content": "short"}},
	}
	req := Request{Raw: raw}
	req.readFields()
	if !req.Stream || req.MaxTokens != 100 || len(req.Messages) != 1 {
		t.Fatalf("first read: %+v", req)
	}

	raw["stream"] = false
	delete(raw, "max_tokens")
	raw["max_completion_tokens"] = 50 // YAML int
	raw["messages"] = []any{
		map[string]any{"role": "system", "content": "be brief"},
		map[string]any{"role": "user", "content": strings.Repeat("x", 400)},
	}
	req.readFields()
	if req.Stream {
		t.Error("Stream still true after the profile set it false")
	}
	if req.MaxTokens != 50 {
		t.Errorf("MaxTokens = %d, want 50 from max_completion_tokens", req.MaxTokens)
	}
	if len(req.Messages) != 2 || estimateTokens(req.Messages) != 102 {
		t.Errorf("Messages = %v (est %d), want the profile's 2 messages", req.Messages, estimateTokens(req.Messages))
	}
}

func TestCheckExposure(t *testing.T) {
	for _, tc := range []struct {
		p       config.ProxyConfig
		wantErr bool
	}{
		{config.ProxyConfig{Host: "127.0.0.1"}, false},
		{config.ProxyConfig{Host: "localhost"}, false},
		{config.ProxyConfig{Host: "0.0.0.0"}, true},
		{config.ProxyConfig{Host: ""}, true}, // empty host listens on every interface
		{config.ProxyConfig{Host: "0.0.0.0", AuthToken: "t"}, false},
		{config.ProxyConfig{Host: "0.0.0.0", AllowNoAuth: true}, false},
	} {
		if err := checkExposure(tc.p); (err != nil) != tc.wantErr {
			t.Errorf("checkExposure(%+v) err = %v, wantErr %v", tc.p, err, tc.wantErr)
		}
	}
}
