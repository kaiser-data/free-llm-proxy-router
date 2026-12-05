package scan

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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
				"org/no-limit":   {},
				"org/zero-limit": {Limit: &modelsDevLimit{Context: 0}},
				"vendor/Model-Y": {Limit: &modelsDevLimit{Context: 262144}},
			},
		},
		// Same model name segment via another provider's variant: the
		// largest window wins.
		"provider-b": {
			Models: map[string]modelsDevModel{
				"other/Model-X": {Limit: &modelsDevLimit{Context: 1048576}},
			},
		},
	}
	idx := buildContextIndex(dev)
	if got := idx["model-x"]; got != 1048576 {
		t.Errorf("idx[model-x] = %d, want the largest window 1048576", got)
	}
	if got := idx["model-y"]; got != 262144 {
		t.Errorf("idx[model-y] = %d, want 262144", got)
	}
	if got := idx["no-limit"]; got != 0 {
		t.Errorf("idx[no-limit] = %d, want 0 (entry without a limit block)", got)
	}
}

func TestFillContextWindows(t *testing.T) {
	idx := contextIndex{
		"deepseek-v4-flash-0731": 131072,
		"qwen3.8-27b":            40960,
	}
	entries := []catalog.CatalogEntry{
		// Namespaced ID, missing window: filled.
		{ProviderID: "modelscope", ModelID: "deepseek-ai/DeepSeek-V4-Flash-0731"},
		// Already has a window: untouched.
		{ProviderID: "modelscope", ModelID: "qwen/qwen3.8-27b", ContextWindow: 8192},
		// Unknown segment: stays 0 (honest unknown).
		{ProviderID: "modelscope", ModelID: "totally/unknown-model"},
	}
	filled := FillContextWindows(entries, idx)
	if filled != 1 {
		t.Errorf("filled = %d, want 1", filled)
	}
	if entries[0].ContextWindow != 131072 {
		t.Errorf("entries[0].ContextWindow = %d, want 131072", entries[0].ContextWindow)
	}
	if entries[1].ContextWindow != 8192 {
		t.Errorf("entries[1].ContextWindow = %d, want it untouched at 8192", entries[1].ContextWindow)
	}
	if entries[2].ContextWindow != 0 {
		t.Errorf("entries[2].ContextWindow = %d, want it left at 0", entries[2].ContextWindow)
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

	idx, err := FetchContextIndex(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("FetchContextIndex: %v", err)
	}
	if idx["model-x"] != 131072 {
		t.Errorf("idx[model-x] = %d, want 131072", idx["model-x"])
	}
	if _, ok := idx["limited"]; ok {
		t.Error("a model without a limit block must not be indexed")
	}
}

func TestFetchContextIndex_NonFatalFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := FetchContextIndex(context.Background(), srv.Client(), srv.URL); err == nil {
		t.Error("a 500 from models.dev must surface as an error (the caller logs it non-fatally)")
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer bad.Close()
	if _, err := FetchContextIndex(context.Background(), bad.Client(), bad.URL); err == nil {
		t.Error("a malformed dump must surface as an error")
	}
}
