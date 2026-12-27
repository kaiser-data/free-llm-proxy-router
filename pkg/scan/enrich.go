package scan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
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

// modelsDevModalities lists the input and output kinds a model accepts.
type modelsDevModalities struct {
	Input []string `json:"input"`
}

// modelsDevModel is one model entry of the models.dev dump. Every field may
// be absent; Context is a token count.
type modelsDevModel struct {
	Limit      *modelsDevLimit      `json:"limit,omitempty"`
	ToolCall   *bool                `json:"tool_call,omitempty"`
	Modalities *modelsDevModalities `json:"modalities,omitempty"`
}

// modelsDevProvider is one provider block of the models.dev dump.
type modelsDevProvider struct {
	Models map[string]modelsDevModel `json:"models,omitempty"`
}

// contextIndex maps a lowercase model-name segment (the part of a model ID
// after its namespace: "deepseek-ai/DeepSeek-V4-Flash-0731" ->
// "deepseek-v4-flash-0731") to the context windows models.dev reports. A
// filled value is a hard Keep/Drop for the context-fit filter, so when
// sources disagree the smallest window wins: a too-large guess turns an
// honest unknown into a wrong Keep whose upstream 400 burns a fallback
// attempt, while a too-small guess only costs a rank.
type contextIndex struct {
	// byProvider holds each models.dev provider block's own windows, keyed
	// by lowercase provider name then name segment. A block matching a
	// catalog entry's provider (modelscope, …) is the most specific source
	// and wins over the cross-provider minimum.
	byProvider map[string]map[string]int
	// minWindow holds the smallest window seen for a segment across all
	// providers — the fallback when the entry's provider has no block (or
	// no entry) in models.dev.
	minWindow map[string]int
}

// modelsDevProviderAliases maps our provider IDs to the models.dev block for
// the same service where the two names differ. Without it those entries miss
// their own block and fall to the cross-provider minimum, which can be far
// smaller than the provider's real window (Vercel qwen3-next-80b-a3b-instruct:
// 64k instead of 256k) and makes context-fit drop a model that would fit.
// Provider IDs not listed here are matched by name as they are.
var modelsDevProviderAliases = map[string]string{
	"gemini":            "google",
	"kilo-gateway":      "kilo",
	"nvidia-nim":        "nvidia",
	"ovh-ai":            "ovhcloud",
	"vercel-ai-gateway": "vercel",
}

// modelsDevProviderKey returns the lowercase models.dev provider name for one
// of our provider IDs.
func modelsDevProviderKey(providerID string) string {
	id := strings.ToLower(providerID)
	if alias, ok := modelsDevProviderAliases[id]; ok {
		return alias
	}
	return id
}

// routerAliasSegments are name segments that gateways use for their own
// routers ("openrouter/auto", "kilo-auto/free", morph's bare "auto"), not for
// one model. The same segment names a different router at each provider
// (models.dev, 10 Dec 2026: "auto" ranges from 32k to 2M), so only the
// entry's own provider block may fill it.
var routerAliasSegments = map[string]bool{
	"auto": true,
	"free": true,
}

// windowFor returns the context window to use for a catalog entry's provider
// and model-name segment: the entry's own provider block when models.dev has
// one, otherwise the cross-provider minimum. Router aliases get no
// cross-provider fallback and stay 0 without an own entry.
func (idx contextIndex) windowFor(providerID, seg string) int {
	if pm := idx.byProvider[modelsDevProviderKey(providerID)]; pm != nil {
		if cw, ok := pm[seg]; ok && cw > 0 {
			return cw
		}
	}
	if routerAliasSegments[seg] {
		return 0
	}
	return idx.minWindow[seg]
}

// nameSegment extracts the lowercase model-name segment of a model ID.
func nameSegment(modelID string) string {
	if i := strings.LastIndex(modelID, "/"); i >= 0 {
		modelID = modelID[i+1:]
	}
	return strings.ToLower(modelID)
}

// buildContextIndex indexes the models.dev dump by name segment. Windows are
// kept per provider (for an exact match against a catalog entry's provider)
// and as a cross-provider minimum per segment; both take the smallest window
// when several entries share a segment. See contextIndex for why.
func buildContextIndex(dev map[string]modelsDevProvider) contextIndex {
	idx := contextIndex{
		byProvider: make(map[string]map[string]int),
		minWindow:  make(map[string]int),
	}
	for name, p := range dev {
		provider := strings.ToLower(name)
		for id, m := range p.Models {
			if m.Limit == nil || m.Limit.Context <= 0 {
				continue
			}
			seg := nameSegment(id)
			if seg == "" {
				continue
			}
			pm := idx.byProvider[provider]
			if pm == nil {
				pm = make(map[string]int)
				idx.byProvider[provider] = pm
			}
			if cur, ok := pm[seg]; !ok || m.Limit.Context < cur {
				pm[seg] = m.Limit.Context
			}
			if cur, ok := idx.minWindow[seg]; !ok || m.Limit.Context < cur {
				idx.minWindow[seg] = m.Limit.Context
			}
		}
	}
	return idx
}

// capFlag is what models.dev says about one capability of a model name.
type capFlag uint8

const (
	capUnknown  capFlag = iota // not reported
	capYes                     // reported as supported
	capNo                      // reported as not supported
	capConflict                // reported both ways; treated as unknown
)

// add folds one more report into f.
func (f capFlag) add(v bool) capFlag {
	next := capNo
	if v {
		next = capYes
	}
	switch f {
	case capUnknown:
		return next
	case next:
		return f
	}
	return capConflict
}

// known reports whether f settles the capability, and which way.
func (f capFlag) known() (supported, ok bool) {
	return f == capYes, f == capYes || f == capNo
}

// devCaps is the tool-calling and image-input support models.dev reports for
// one model name.
type devCaps struct {
	tools, vision capFlag
}

func (c devCaps) add(m modelsDevModel) devCaps {
	if m.ToolCall != nil {
		c.tools = c.tools.add(*m.ToolCall)
	}
	if m.Modalities != nil && m.Modalities.Input != nil {
		image := false
		for _, in := range m.Modalities.Input {
			if in == "image" {
				image = true
				break
			}
		}
		c.vision = c.vision.add(image)
	}
	return c
}

// capIndex maps a name segment to the capabilities models.dev reports, per
// provider block and across all providers. Unlike context windows there is
// no safe side to round to: a wrong "no tools" drops a model that works, a
// wrong "tools" lets one through that fails. So a segment that providers
// report both ways stays unknown (capConflict) instead of taking a minimum.
// models.dev, 13 Dec 2026: 118 of 2751 segments disagree on tool_call.
type capIndex struct {
	byProvider map[string]map[string]devCaps
	all        map[string]devCaps
}

func buildCapIndex(dev map[string]modelsDevProvider) capIndex {
	idx := capIndex{
		byProvider: make(map[string]map[string]devCaps),
		all:        make(map[string]devCaps),
	}
	for name, p := range dev {
		provider := strings.ToLower(name)
		for id, m := range p.Models {
			seg := nameSegment(id)
			if seg == "" || (m.ToolCall == nil && m.Modalities == nil) {
				continue
			}
			pm := idx.byProvider[provider]
			if pm == nil {
				pm = make(map[string]devCaps)
				idx.byProvider[provider] = pm
			}
			pm[seg] = pm[seg].add(m)
			idx.all[seg] = idx.all[seg].add(m)
		}
	}
	return idx
}

// capsFor returns the capabilities for a catalog entry's provider and
// model-name segment: the entry's own provider block when models.dev has
// one, otherwise what all providers agree on. Router aliases get no
// cross-provider fallback, as in windowFor.
func (idx capIndex) capsFor(providerID, seg string) devCaps {
	if pm := idx.byProvider[modelsDevProviderKey(providerID)]; pm != nil {
		if c, ok := pm[seg]; ok {
			return c
		}
	}
	if routerAliasSegments[seg] {
		return devCaps{}
	}
	return idx.all[seg]
}

// modelsDevIndex is everything the scanner takes from one models.dev dump.
type modelsDevIndex struct {
	contextIndex
	caps capIndex
}

// newModelsDevClient returns the default client for the models.dev fetch.
// An unreachable or stalled models.dev fails within seconds (5 s to connect
// or finish TLS, 10 s for response headers), while the overall 30 s cap
// leaves room to pull the ~6.9 MB dump (9 Dec 2026) over a slow link: it took
// 0.3–0.9 s on a fast one. Enrichment is optional, so failing early is cheap.
func newModelsDevClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	t.TLSHandshakeTimeout = 5 * time.Second
	t.ResponseHeaderTimeout = 10 * time.Second
	return &http.Client{Transport: t, Timeout: 30 * time.Second}
}

// fetchModelsDevIndex downloads the models.dev dump and indexes it by
// model-name segment. Client may be nil for a default.
func fetchModelsDevIndex(ctx context.Context, client *http.Client, url string) (modelsDevIndex, error) {
	if client == nil {
		client = newModelsDevClient()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return modelsDevIndex{}, fmt.Errorf("models.dev request: %w", err)
	}
	req.Header.Set("User-Agent", "free-llm-proxy-router/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return modelsDevIndex{}, fmt.Errorf("fetching models.dev: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return modelsDevIndex{}, fmt.Errorf("models.dev returned status %d", resp.StatusCode)
	}
	var dev map[string]modelsDevProvider
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&dev); err != nil {
		return modelsDevIndex{}, fmt.Errorf("decoding models.dev dump: %w", err)
	}
	return modelsDevIndex{contextIndex: buildContextIndex(dev), caps: buildCapIndex(dev)}, nil
}

// FillContextWindows fills every entry's missing context window (0) from the
// index. Matching is conservative: the entry's model-name segment must exist
// in the index, and unmatched entries stay 0 — an honest unknown beats a
// guessed window. When models.dev has a block for the entry's own provider,
// that block's window wins; otherwise the cross-provider minimum is used.
// Returns how many entries were filled.
func FillContextWindows(entries []catalog.CatalogEntry, idx contextIndex) int {
	filled := 0
	for i := range entries {
		e := &entries[i]
		if e.ContextWindow > 0 {
			continue
		}
		if cw := idx.windowFor(e.ProviderID, nameSegment(e.ModelID)); cw > 0 {
			e.ContextWindow = cw
			filled++
		}
	}
	return filled
}

// Metadata keys written by FillCapabilities. The tool-calling filter reads
// MetaToolCall when a provider lists no supported_parameters.
const (
	MetaToolCall = "tool_call"
	MetaVision   = "vision"
)

// FillCapabilities records tool-calling and image-input support from the
// index in each entry's metadata (MetaToolCall, MetaVision) where models.dev
// settles it. A value already there is kept, and tool_call is not written
// for an entry whose provider listed supported_parameters: the provider's
// own list is the better source. Returns how many entries got each key.
func FillCapabilities(entries []catalog.CatalogEntry, idx capIndex) (tools, vision int) {
	for i := range entries {
		e := &entries[i]
		c := idx.capsFor(e.ProviderID, nameSegment(e.ModelID))
		if v, ok := c.tools.known(); ok {
			_, listed := e.Metadata["supported_parameters"]
			if _, has := e.Metadata[MetaToolCall]; !listed && !has {
				setMeta(e, MetaToolCall, v)
				tools++
			}
		}
		if v, ok := c.vision.known(); ok {
			if _, has := e.Metadata[MetaVision]; !has {
				setMeta(e, MetaVision, v)
				vision++
			}
		}
	}
	return tools, vision
}

// KeepDetails fills missing context windows, tool-calling and image-input
// support from the same model's entry in prev (may be nil). It is for scans
// that did not get them from models.dev: the download needs about 20 MB of
// memory, too much for the scan inside the proxy.
func KeepDetails(entries []catalog.CatalogEntry, prev *catalog.Catalog) {
	if prev == nil {
		return
	}
	for i := range entries {
		e := &entries[i]
		old := prev.Find(e.ProviderID, e.ModelID)
		if old == nil {
			continue
		}
		if e.ContextWindow == 0 {
			e.ContextWindow = old.ContextWindow
		}
		_, listed := e.Metadata["supported_parameters"]
		for _, k := range [...]string{MetaToolCall, MetaVision} {
			v, had := old.Metadata[k]
			_, has := e.Metadata[k]
			if had && !has && !(listed && k == MetaToolCall) {
				setMeta(e, k, v)
			}
		}
	}
}

func setMeta(e *catalog.CatalogEntry, k string, v any) {
	if e.Metadata == nil {
		e.Metadata = make(map[string]any, 2)
	}
	e.Metadata[k] = v
}

// EnrichResult counts what EnrichFromModelsDev filled.
type EnrichResult struct {
	ContextWindows, ToolCall, Vision int
}

// EnrichFromModelsDev fills missing context windows, tool-calling support
// and image-input support in catalog entries from one models.dev download
// (see fetchModelsDevIndex). Client may be nil for a default.
func EnrichFromModelsDev(ctx context.Context, client *http.Client, entries []catalog.CatalogEntry) (EnrichResult, error) {
	idx, err := fetchModelsDevIndex(ctx, client, modelsDevURL)
	if err != nil {
		return EnrichResult{}, err
	}
	res := EnrichResult{ContextWindows: FillContextWindows(entries, idx.contextIndex)}
	res.ToolCall, res.Vision = FillCapabilities(entries, idx.caps)
	return res, nil
}
