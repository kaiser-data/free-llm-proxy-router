package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/ratelimit"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/reliability"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/selector"
)

// fixedRT answers every upstream call in memory, so the benchmark measures
// the proxy's own work, not the loopback network.
type fixedRT struct{ body string }

func (f fixedRT) RoundTrip(r *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(f.body)),
		Request:    r,
	}, nil
}

// benchServer builds a server over a catalog the size of the shipped one
// (~3000 entries over 10 providers), every provider answering at once.
func benchServer(b *testing.B, entries int) *Server {
	b.Helper()
	providers := []string{"groq", "cerebras", "mistral", "nvidia-nim", "modelscope", "huggingface", "kilo", "requesty", "api-airforce", "unorouter"}
	cfg := &config.Config{Fallback: config.FallbackConfig{MaxAttempts: 5}}
	for _, p := range providers {
		cfg.Providers = append(cfg.Providers, config.ProviderConfig{ID: p, BaseURL: "http://upstream.invalid/v1", Enabled: true})
	}
	cfg.Proxy.Strategy = "adaptive"
	cat := &catalog.Catalog{}
	for i := 0; i < entries; i++ {
		cat.Entries = append(cat.Entries, catalog.CatalogEntry{
			ProviderID:    providers[i%len(providers)],
			ModelID:       fmt.Sprintf("vendor/model-%d-instruct", i),
			IsFree:        i%5 != 0,
			TierType:      "free",
			ContextWindow: 32768,
		})
	}
	rl, rel := ratelimit.NewGlobalTracker(), reliability.New()
	reg := selector.MustDefaultEngine(selector.WithSuccessRate(rel.SuccessRate), selector.WithCooldown(rl.IsOnCooldown))
	s, err := NewServer(cfg, cat, reg, rl, nil, rel)
	if err != nil {
		b.Fatal(err)
	}
	return s
}

func BenchmarkChatCompletions_Buffered(b *testing.B) {
	orig := upstreamClient
	upstreamClient = &http.Client{Transport: fixedRT{body: `{"id":"x","model":"vendor/model-1-instruct","choices":[{"index":0,"message":{"role":"assistant","content":"` + strings.Repeat("token ", 200) + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":200}}`}}
	defer func() { upstreamClient = orig }()

	s := benchServer(b, 3000)
	reqBody := `{"model":"auto","messages":[{"role":"system","content":"You are helpful."},{"role":"user","content":"` + strings.Repeat("lorem ipsum ", 300) + `"}]}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody)))
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
	}
}

// The cases where the ranking kept between requests helps less: a provider's
// success rate that changes on every request, tools (the filter leaves some
// models out), and a selector that reads the prompt size.
func BenchmarkRank(b *testing.B) {
	s := benchServer(b, 3000)
	free := s.catalog.Load().free
	some := append([]catalog.CatalogEntry(nil), free[:len(free)/2]...)
	for _, c := range []struct {
		name, agent string
		list        []catalog.CatalogEntry
		before      func(i int, r *selector.Request)
	}{
		{"unchanged", "default", free, func(int, *selector.Request) {}},
		{"filtered", "default", some, func(int, *selector.Request) {}},
		{"success rate changes", "default", free, func(i int, _ *selector.Request) { s.reliabilityTracker.Record("cerebras", i%2 == 0) }},
		{"prompt size changes", "long_context", free, func(i int, r *selector.Request) { r.EstimatedPromptTokens = 1000 + i }},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			var req selector.Request
			for i := 0; i < b.N; i++ {
				c.before(i, &req)
				s.engine.Rank(c.agent, req, c.list)
			}
		})
	}
}
