package scan

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
)

func TestNameSegment(t *testing.T) {
	cases := map[string]string{
		"deepseek-ai/DeepSeek-V4-Flash-0731": "deepseek-v4-flash-0731",
		"openai/gpt-oss-120b":                "gpt-oss-120b",
		"qwen/qwen3.8-27b":                   "qwen3.8-27b",
		"gpt-5.5":                            "gpt-5.5", // no namespace
		"a/b/c/model":                        "model",   // last segment wins
		"MixCase-Model-ID":                   "mixcase-model-id",
	}
	for id, want := range cases {
		if got := nameSegment(id); got != want {
			t.Errorf("nameSegment(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestBuildContextIndex(t *testing.T) {
	dev := map[string]modelsDevProvider{
		"provider-a": {
			Models: map[string]modelsDevModel{
				"org/Model-X":    {Limit: &modelsDevLimit{Context: 131072}},
				"alt/Model-X":    {Limit: &modelsDevLimit{Context: 65536}},
				"org/no-limit":   {},
				"org/zero-limit": {Limit: &modelsDevLimit{Context: 0}},
				"vendor/Model-Y": {Limit: &modelsDevLimit{Context: 262144}},
			},
		},
		// Same model name segment via another provider's variant: the
		// smallest window wins, both within a provider and across
		// providers — a filled value is a hard Keep/Drop, so the smaller
		// window is the only safe answer when sources disagree.
		"provider-b": {
			Models: map[string]modelsDevModel{
				"other/Model-X": {Limit: &modelsDevLimit{Context: 1048576}},
			},
		},
	}
	idx := buildContextIndex(dev)
	if got := idx.minWindow["model-x"]; got != 65536 {
		t.Errorf("idx.minWindow[model-x] = %d, want the smallest window 65536", got)
	}
	// The entry's own provider block wins over the cross-provider minimum,
	// matched case-insensitively.
	if got := idx.windowFor("provider-a", "model-x"); got != 65536 {
		t.Errorf("windowFor(provider-a, model-x) = %d, want its own smallest window 65536", got)
	}
	if got := idx.windowFor("Provider-B", "model-x"); got != 1048576 {
		t.Errorf("windowFor(Provider-B, model-x) = %d, want its own window 1048576", got)
	}
	// A provider without a models.dev block falls back to the minimum.
	if got := idx.windowFor("provider-c", "model-x"); got != 65536 {
		t.Errorf("windowFor(provider-c, model-x) = %d, want the cross-provider minimum 65536", got)
	}
	if got := idx.minWindow["model-y"]; got != 262144 {
		t.Errorf("idx.minWindow[model-y] = %d, want 262144", got)
	}
	if got := idx.minWindow["no-limit"]; got != 0 {
		t.Errorf("idx.minWindow[no-limit] = %d, want 0 (entry without a limit block)", got)
	}
}

func TestFillContextWindows(t *testing.T) {
	idx := buildContextIndex(map[string]modelsDevProvider{
		"modelscope": {
			Models: map[string]modelsDevModel{
				"deepseek-ai/DeepSeek-V4-Flash-0731": {Limit: &modelsDevLimit{Context: 98304}},
			},
		},
		"other-provider": {
			Models: map[string]modelsDevModel{
				"deepseek-ai/DeepSeek-V4-Flash-0731": {Limit: &modelsDevLimit{Context: 131072}},
				"qwen/qwen3.8-27b":                   {Limit: &modelsDevLimit{Context: 40960}},
			},
		},
	})
	entries := []catalog.CatalogEntry{
		// Namespaced ID, missing window: filled from the entry's own
		// models.dev provider block, not the cross-provider minimum.
		{ProviderID: "modelscope", ModelID: "deepseek-ai/DeepSeek-V4-Flash-0731"},
		// Provider without a models.dev block: filled with the
		// cross-provider minimum (98304 < 131072).
		{ProviderID: "unknown-provider", ModelID: "deepseek-ai/DeepSeek-V4-Flash-0731"},
		// Already has a window: untouched.
		{ProviderID: "modelscope", ModelID: "qwen/qwen3.8-27b", ContextWindow: 8192},
		// Unknown segment: stays 0 (honest unknown).
		{ProviderID: "modelscope", ModelID: "totally/unknown-model"},
	}
	filled := FillContextWindows(entries, idx)
	if filled != 2 {
		t.Errorf("filled = %d, want 2", filled)
	}
	if entries[0].ContextWindow != 98304 {
		t.Errorf("entries[0].ContextWindow = %d, want the modelscope block's 98304", entries[0].ContextWindow)
	}
	if entries[1].ContextWindow != 98304 {
		t.Errorf("entries[1].ContextWindow = %d, want the cross-provider minimum 98304", entries[1].ContextWindow)
	}
	if entries[2].ContextWindow != 8192 {
		t.Errorf("entries[2].ContextWindow = %d, want it untouched at 8192", entries[2].ContextWindow)
	}
	if entries[3].ContextWindow != 0 {
		t.Errorf("entries[3].ContextWindow = %d, want it left at 0", entries[3].ContextWindow)
	}
}

func TestFetchContextIndex(t *testing.T) {
	const fixture = `{
	  "provider-a": {
	    "models": {
	      "org/model-x": {"limit": {"context": 131072}},
	      "org/limited": {}
	    }
	  }
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fixture))
	}))
	defer srv.Close()

	idx, err := fetchContextIndex(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("fetchContextIndex: %v", err)
	}
	if idx.minWindow["model-x"] != 131072 {
		t.Errorf("idx.minWindow[model-x] = %d, want 131072", idx.minWindow["model-x"])
	}
	if _, ok := idx.minWindow["limited"]; ok {
		t.Error("a model without a limit block must not be indexed")
	}
}

func TestFetchContextIndex_NonFatalFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := fetchContextIndex(context.Background(), srv.Client(), srv.URL); err == nil {
		t.Error("a 500 from models.dev must surface as an error (the caller logs it non-fatally)")
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer bad.Close()
	if _, err := fetchContextIndex(context.Background(), bad.Client(), bad.URL); err == nil {
		t.Error("a malformed dump must surface as an error")
	}
}

// The default client must fail fast on an unreachable or stalled models.dev
// instead of spending the whole 30 s budget before the first byte.
func TestNewModelsDevClient_Timeouts(t *testing.T) {
	c := newModelsDevClient()
	if c.Timeout != 30*time.Second {
		t.Errorf("overall timeout = %v, want 30s", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T, want *http.Transport", c.Transport)
	}
	if tr.TLSHandshakeTimeout != 5*time.Second || tr.ResponseHeaderTimeout != 10*time.Second {
		t.Errorf("TLS/header timeouts = %v/%v, want 5s/10s", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
	}
	if tr.DialContext == nil || tr.Proxy == nil {
		t.Error("transport must keep a bounded dialer and the environment proxy")
	}
}

// Our provider IDs that differ from models.dev's (nvidia-nim vs nvidia, …)
// must still find their own block, not the cross-provider minimum.
func TestWindowFor_ProviderAliases(t *testing.T) {
	dev := map[string]modelsDevProvider{
		"vercel": {Models: map[string]modelsDevModel{
			"alibaba/qwen3-next-80b-a3b-instruct": {Limit: &modelsDevLimit{Context: 262144}},
		}},
		"nvidia": {Models: map[string]modelsDevModel{
			"nvidia/nemotron-3-ultra-550b-a55b": {Limit: &modelsDevLimit{Context: 1000000}},
		}},
		"other": {Models: map[string]modelsDevModel{
			"qwen/qwen3-next-80b-a3b-instruct":  {Limit: &modelsDevLimit{Context: 65536}},
			"nvidia/nemotron-3-ultra-550b-a55b": {Limit: &modelsDevLimit{Context: 262144}},
		}},
	}
	idx := buildContextIndex(dev)
	cases := []struct {
		provider, seg string
		want          int
	}{
		{"vercel-ai-gateway", "qwen3-next-80b-a3b-instruct", 262144},
		{"Vercel-AI-Gateway", "qwen3-next-80b-a3b-instruct", 262144}, // case-insensitive
		{"nvidia-nim", "nemotron-3-ultra-550b-a55b", 1000000},
		{"vercel", "qwen3-next-80b-a3b-instruct", 262144},  // a models.dev name still matches as is
		{"unlisted", "qwen3-next-80b-a3b-instruct", 65536}, // no block: cross-provider minimum
	}
	for _, c := range cases {
		if got := idx.windowFor(c.provider, c.seg); got != c.want {
			t.Errorf("windowFor(%q, %q) = %d, want %d", c.provider, c.seg, got, c.want)
		}
	}
}

// Router aliases such as "auto" and "free" name a different router at every
// provider (morph's "auto" is 32k, openrouter's 2M), so a provider without its
// own entry must stay unknown rather than borrow another router's window.
func TestWindowFor_RouterAliasesNeedOwnProvider(t *testing.T) {
	dev := map[string]modelsDevProvider{
		"morph": {Models: map[string]modelsDevModel{
			"auto": {Limit: &modelsDevLimit{Context: 32000}},
		}},
		"openrouter": {Models: map[string]modelsDevModel{
			"openrouter/auto": {Limit: &modelsDevLimit{Context: 2000000}},
			"openrouter/free": {Limit: &modelsDevLimit{Context: 200000}},
		}},
		"orcarouter": {Models: map[string]modelsDevModel{
			"orcarouter/free": {Limit: &modelsDevLimit{Context: 65536}},
		}},
		"kilo": {Models: map[string]modelsDevModel{
			"kilo-auto/free": {Limit: &modelsDevLimit{Context: 256000}},
		}},
	}
	idx := buildContextIndex(dev)
	cases := []struct {
		provider, seg string
		want          int
	}{
		{"openrouter", "auto", 2000000},  // own entry still wins
		{"kilo-gateway", "free", 256000}, // own entry via alias
		{"iteracompute", "auto", 0},      // no own entry: unknown, not morph's 32k
		{"bazaarlink", "auto", 0},        // no block at all: unknown
		{"somegateway", "free", 0},       // not orcarouter's 65k
	}
	for _, c := range cases {
		if got := idx.windowFor(c.provider, c.seg); got != c.want {
			t.Errorf("windowFor(%q, %q) = %d, want %d", c.provider, c.seg, got, c.want)
		}
	}
}
