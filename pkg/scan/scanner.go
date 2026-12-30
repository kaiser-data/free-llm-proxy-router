// Package scan implements provider-specific free-model discovery.
package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

// ProviderScanner is implemented by each provider's scanner.
type ProviderScanner interface {
	ScanFreeModels(ctx context.Context, cfg config.ProviderConfig) ([]catalog.CatalogEntry, error)
}

// Dispatcher selects the correct ProviderScanner for each provider.
type Dispatcher struct {
	client *http.Client
}

// NewDispatcher creates a Dispatcher with a default HTTP client.
func NewDispatcher() *Dispatcher {
	return &Dispatcher{
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// ScanAll runs all enabled provider scanners and merges the results.
func (d *Dispatcher) ScanAll(ctx context.Context, providers []config.ProviderConfig) (*catalog.Catalog, error) {
	cat := &catalog.Catalog{
		Version:   1,
		UpdatedAt: time.Now(),
	}

	for _, p := range providers {
		cat.Providers = append(cat.Providers, p.ID)
		if !p.Enabled {
			continue
		}
		scanner := d.scannerFor(p.ID)
		if scanner == nil {
			log.Printf("scan: no scanner registered for provider %q — skipping", p.ID)
			continue
		}

		log.Printf("scan: scanning provider %s ...", p.ID)
		entries, err := scanner.ScanFreeModels(ctx, p)
		if errors.Is(err, ErrNoFreeModels) {
			log.Printf("scan: %s → 0 entries (%v)", p.ID, err)
			cat.NoFreeModels = append(cat.NoFreeModels, p.ID)
			continue
		}
		if err != nil {
			log.Printf("scan: %s error: %v — continuing", p.ID, err)
			continue
		}
		entries = dropAutoDoubles(entries)
		entries = dropNonChat(entries)
		if n := len(entries); n > 0 {
			if entries = dropInvalidIDs(entries); len(entries) < n {
				log.Printf("scan: %s lists %d model ID(s) that are empty, oversized or not printable — skipped", p.ID, n-len(entries))
			}
		}
		cat.Entries = append(cat.Entries, entries...)
		log.Printf("scan: %s → %d entries", p.ID, len(entries))
	}
	return cat, nil
}

// dropAutoDoubles removes "model:auto" where the provider also lists "model",
// as ModelScope does since 28 Dec 2026. Such a pair would count twice, and one
// request could try the same model twice. A model listed only as ":auto" stays.
func dropAutoDoubles(entries []catalog.CatalogEntry) []catalog.CatalogEntry {
	listed := make(map[string]bool, len(entries))
	for _, e := range entries {
		listed[e.ModelID] = true
	}
	out := entries[:0]
	for _, e := range entries {
		if base, ok := strings.CutSuffix(e.ModelID, ":auto"); !ok || !listed[base] {
			out = append(out, e)
		}
	}
	return out
}

// dropNonChat removes embedders, classifiers and other models that cannot
// answer chat requests. Applied to every scanner, so none can forget it.
func dropNonChat(entries []catalog.CatalogEntry) []catalog.CatalogEntry {
	out := entries[:0]
	for _, e := range entries {
		if catalog.IsChatModel(e.ModelID) {
			out = append(out, e)
		}
	}
	return out
}

// dropInvalidIDs removes entries whose model ID could not be logged or
// printed as it is (see catalog.ValidModelID). Applied to every scanner.
func dropInvalidIDs(entries []catalog.CatalogEntry) []catalog.CatalogEntry {
	out := entries[:0]
	for _, e := range entries {
		if catalog.ValidModelID(e.ModelID) {
			out = append(out, e)
		}
	}
	return out
}

// maxListBytes caps a provider's model list, like maxResponseBytes caps an
// answer in the proxy. The scan also runs inside the proxy on the scanner
// machine, where a list that does not end would take the proxy's memory.
// A var so tests can lower it.
var maxListBytes int64 = 16 << 20

// readList reads a model-list response of at most maxListBytes.
func readList(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxListBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxListBytes {
		return nil, fmt.Errorf("response exceeds %d MB", maxListBytes>>20)
	}
	return data, nil
}

// errSnippet shortens a provider's error body for an error that goes to the
// log: one line of at most 200 bytes, printable characters only. A whole
// HTML error page would flood the log, and a line break or an escape code in
// it could forge a log line or drive the terminal that shows it.
func errSnippet(body []byte) string {
	const limit = 200
	cut := len(body) > 8*limit
	if cut {
		body = body[:8*limit] // plenty to fill the snippet once spaces are collapsed
	}
	msg := strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, strings.ToValidUTF8(strings.Join(strings.Fields(string(body)), " "), "?"))
	if len(msg) > limit {
		end := limit
		for end > 0 && !utf8.RuneStart(msg[end]) {
			end-- // do not cut a character in half
		}
		msg, cut = msg[:end], true
	}
	if cut {
		msg += "…"
	}
	return msg
}

// scannerFor returns the ProviderScanner for the given provider ID.
func (d *Dispatcher) scannerFor(providerID string) ProviderScanner {
	switch providerID {
	case "openrouter":
		return &OpenRouterScanner{Client: d.client}
	case "groq":
		return &GroqScanner{Client: d.client}
	case "gemini":
		return &GeminiScanner{Client: d.client}
	case "huggingface":
		return &HuggingFaceScanner{Client: d.client}
	default:
		return &GenericScanner{Client: d.client}
	}
}

// buildAuthHeader returns the (header-name, value) pair for a provider.
func buildAuthHeader(cfg config.ProviderConfig) (string, string) {
	return cfg.ResolvedAuth()
}

// makeRequest creates a GET request with provider auth headers applied.
func makeRequest(ctx context.Context, url string, cfg config.ProviderConfig) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	h, v := buildAuthHeader(cfg)
	if v != "" && v != "Bearer " {
		req.Header.Set(h, v)
	}

	for k, val := range cfg.ExtraHeaders {
		req.Header.Set(k, val)
	}
	return req, nil
}
