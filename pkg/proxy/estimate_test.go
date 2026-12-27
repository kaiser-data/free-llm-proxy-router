package proxy

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
)

// A prompt too long for a model's known window is not sent there, whichever
// of the two OpenAI forms its content has: a string or a list of parts.
func TestChatCompletions_LongPromptSkipsSmallWindow(t *testing.T) {
	long := strings.Repeat("word ", 4000) // about 5000 tokens
	for name, content := range map[string]string{
		"string":     `"` + long + `"`,
		"text parts": `[{"type":"text","text":"` + long + `"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			alpha, beta := httptest.NewServer(answers("alpha")), httptest.NewServer(answers("beta"))
			defer alpha.Close()
			defer beta.Close()
			s := failoverProxy(t, alpha.URL, beta.URL, 5*time.Second, 0)
			s.UpdateCatalog(&catalog.Catalog{Entries: []catalog.CatalogEntry{
				{ProviderID: "alpha", ModelID: "m", IsFree: true, TierType: "free", ContextWindow: 1000},
				{ProviderID: "beta", ModelID: "m", IsFree: true, TierType: "free", ContextWindow: 32768},
			}})
			rec := post(s, `{"model":"auto","messages":[{"role":"user","content":`+content+`}]}`)
			if got := rec.Header().Get("X-Used-Model"); got != "beta" {
				t.Errorf("answered by %q, want beta: the prompt does not fit alpha's 1000 tokens", got)
			}
		})
	}
}

func TestEstimateTokens(t *testing.T) {
	text := func(s string) any { return map[string]any{"type": "text", "text": s} }
	image := map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + strings.Repeat("A", 4000)}}
	for _, tc := range []struct {
		name    string
		content any
		want    int
	}{
		{"string", strings.Repeat("x", 400), 100},
		{"one part", []any{text(strings.Repeat("x", 400))}, 100},
		{"many short parts add up", []any{text("xx"), text("xx"), text("xx"), text("xx")}, 2},
		{"image data is not text", []any{text(strings.Repeat("x", 400)), image}, 100},
		{"no content (tool call)", nil, 0},
		{"malformed parts", []any{"x", 1, map[string]any{"text": 5}}, 0},
	} {
		if got := estimateTokens([]map[string]any{{"role": "user", "content": tc.content}}); got != tc.want {
			t.Errorf("%s: %d tokens, want %d", tc.name, got, tc.want)
		}
	}
}
