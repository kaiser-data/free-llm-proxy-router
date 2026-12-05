package scan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
)

// modelsDevURL is SST's public model database (https://models.dev), the
// fallback source for context windows a provider's /models listing does not
// carry (ModelScope et al. list models with no context length at all).
const modelsDevURL = "https://models.dev/api.json"

// modelsDevLimit carries the token limits models.dev reports for a model.
type modelsDevLimit struct {
	Context int `json:"context"`
}

// modelsDevModel is one model entry of the models.dev dump. The limit block
// may be absent; Context is a token count.
type modelsDevModel struct {
	Limit *modelsDevLimit `json:"limit,omitempty"`
}

// modelsDevProvider is one provider block of the models.dev dump.
type modelsDevProvider struct {
	Models map[string]modelsDevModel `json:"models,omitempty"`
}

// contextIndex maps a lowercase model-name segment (the part of a model ID
// after its namespace: "deepseek-ai/DeepSeek-V4-Flash-0731" ->
// "deepseek-v4-flash-0731") to the largest context window seen for it
// across models.dev providers.
type contextIndex map[string]int

// nameSegment extracts the lowercase model-name segment of a model ID.
func nameSegment(modelID string) string {
	if i := strings.LastIndex(modelID, "/"); i >= 0 {
		modelID = modelID[i+1:]
	}
	return strings.ToLower(modelID)
}

// buildContextIndex indexes the models.dev dump by name segment. When
// several providers list the same segment (a model served through several
// API variants), the largest window wins.
func buildContextIndex(dev map[string]modelsDevProvider) contextIndex {
	idx := make(contextIndex)
	for _, p := range dev {
		for id, m := range p.Models {
			if m.Limit == nil || m.Limit.Context <= 0 {
				continue
			}
			seg := nameSegment(id)
			if seg == "" {
				continue
			}
			if idx[seg] < m.Limit.Context {
				idx[seg] = m.Limit.Context
			}
		}
	}
	return idx
}

// FetchContextIndex downloads the models.dev dump and indexes it by
// model-name segment. Client may be nil for a default.
func FetchContextIndex(ctx context.Context, client *http.Client, url string) (contextIndex, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("models.dev request: %w", err)
	}
	req.Header.Set("User-Agent", "free-llm-proxy-router/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching models.dev: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models.dev returned status %d", resp.StatusCode)
	}
	var dev map[string]modelsDevProvider
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&dev); err != nil {
		return nil, fmt.Errorf("decoding models.dev dump: %w", err)
	}
	return buildContextIndex(dev), nil
}

// FillContextWindows fills every entry's missing context window (0) from the
// index. Matching is conservative: the entry's model-name segment must exist
// in the index, and unmatched entries stay 0 — an honest unknown beats a
// guessed window. Returns how many entries were filled.
func FillContextWindows(entries []catalog.CatalogEntry, idx contextIndex) int {
	filled := 0
	for i := range entries {
		e := &entries[i]
		if e.ContextWindow > 0 {
			continue
		}
		if cw := idx[nameSegment(e.ModelID)]; cw > 0 {
			e.ContextWindow = cw
			filled++
		}
	}
	return filled
}

// EnrichContextWindows fills missing context windows in catalog entries from
// models.dev (see FetchContextIndex). Client may be nil for a default.
func EnrichContextWindows(ctx context.Context, client *http.Client, entries []catalog.CatalogEntry) (int, error) {
	idx, err := FetchContextIndex(ctx, client, modelsDevURL)
	if err != nil {
		return 0, err
	}
	return FillContextWindows(entries, idx), nil
}
