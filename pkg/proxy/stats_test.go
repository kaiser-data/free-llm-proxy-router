package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/ratelimit"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/reliability"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/strategy"
)

func getStats(t *testing.T, s *Server) statsReply {
	t.Helper()
	rec := httptest.NewRecorder()
	s.handleStats(rec, httptest.NewRequest(http.MethodGet, "/stats", nil))
	var got statsReply
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v in %s", err, rec.Body)
	}
	return got
}

func TestStats(t *testing.T) {
	// "gone" is a retired model; every other one answers.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "gone" {
			http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusNotFound)
			return
		}
		io.WriteString(w, okBody)
	}))
	defer up.Close()

	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: "b", BaseURL: up.URL, Enabled: true},
			{ID: "a", BaseURL: up.URL, Enabled: true},
			{ID: "off", BaseURL: up.URL},
		},
		Fallback: config.FallbackConfig{MaxAttempts: 5},
	}
	cfg.Proxy.Strategy = "adaptive"
	cfg.Proxy.CacheTTL = 60
	cat := &catalog.Catalog{Entries: []catalog.CatalogEntry{
		{ProviderID: "a", ModelID: "gone", IsFree: true, TierType: "free"},
		{ProviderID: "b", ModelID: "ok", IsFree: true, TierType: "free"},
	}}
	rl, rel := ratelimit.NewGlobalTracker(), reliability.New()
	s, err := NewServer(cfg, cat, strategy.NewRegistry(rel, rl, "", "", 5, strategy.LongContextOptions{}), rl, nil, rel)
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string) int {
		rec := httptest.NewRecorder()
		s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
		return rec.Code
	}
	msg := func(model, text string) string {
		return `{"model":"` + model + `","messages":[{"role":"user","content":"` + text + `"}]}`
	}

	if got := getStats(t, s); got.Requests != 0 || len(got.Providers) != 2 || got.Providers[0].ID != "a" || got.Providers[0].SuccessRate != nil || len(got.Cooldowns) != 0 {
		t.Errorf("fresh server: %+v, want no counts and the enabled providers a and b, unrated", got)
	}

	post(`not json`)                        // not counted
	fallback := post(msg("a/gone", "one"))  // a/gone fails, the chain asks b/ok
	first := post(msg("b/ok", "two"))       // answered by the first call
	cached := post(msg("b/ok", "two"))      // may come from the cache
	missing := post(msg("nobody/x", "one")) // unknown model
	if fallback != 200 || first != 200 || cached != 200 || missing != 404 {
		t.Fatalf("statuses %d %d %d %d, want 200 200 200 404", fallback, first, cached, missing)
	}

	got := getStats(t, s)
	if got.Requests != 4 || got.Fallbacks != 1 || got.Errors != 1 {
		t.Errorf("requests %d fallbacks %d errors %d, want 4 1 1", got.Requests, got.Fallbacks, got.Errors)
	}
	// Each answered request was a cache hit or cost calls: 2 + 1 + (0 or 1).
	if got.Attempts+got.CacheHits != 4 {
		t.Errorf("attempts %d + cache hits %d, want 4 together", got.Attempts, got.CacheHits)
	}
	if _, ok := got.Cooldowns["a/gone"]; !ok || got.Providers[0].OnCooldown {
		t.Errorf("want the model a/gone on cooldown but not its provider: %+v", got)
	}
	if r := got.Providers[1].SuccessRate; r == nil || *r != 1 {
		t.Errorf("success rate of b = %v, want 1", r)
	}
}

// A request nobody can answer is one error, and its calls still count.
func TestStats_Exhausted(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"down"}}`, http.StatusServiceUnavailable)
	}))
	defer up.Close()
	s := singleProviderServer(up.URL, func(*config.Config) {})
	rec := httptest.NewRecorder()
	s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	if got := getStats(t, s); got.Requests != 1 || got.Errors != 1 || got.Attempts != 1 || got.Fallbacks != 0 {
		t.Errorf("%+v, want 1 request, 1 attempt, 1 error, no fallback", got)
	}
}
