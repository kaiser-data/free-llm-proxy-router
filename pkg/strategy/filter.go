package strategy

import (
	"errors"
	"fmt"
	"log"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

// Verdict is a filter's decision about one candidate.
type Verdict int

const (
	// Keep: the candidate can serve the request.
	Keep Verdict = iota
	// Drop: the candidate cannot serve the request.
	Drop
	// Unknown: the filter lacks the metadata to decide. The filter's
	// "unknown" setting (keep|drop, default keep) settles it in Filters.keeps.
	Unknown
)

// Filter narrows the candidate list before a strategy ranks it.
type Filter interface {
	// Name returns the filter identifier used in config.
	Name() string
	// Judge decides whether e can serve req. It returns Unknown instead of
	// guessing when the entry lacks the metadata it needs.
	Judge(req Request, e catalog.CatalogEntry) Verdict
}

// ErrNoCandidates is returned when the filters leave no model that can serve
// the request. Retrying will not help, so it is not a 503.
var ErrNoCandidates = errors.New("no free model fits the request after filtering")

// filterConstructors maps config names to constructors. A constructor gets the
// filter's settings without "name" and "unknown", and must reject keys it does
// not know so a typo fails at startup.
var filterConstructors = map[string]func(settings map[string]any) (Filter, error){
	"context-fit":  newContextFitFilter,
	"tool-calling": newToolCallingFilter,
}

// configuredFilter is a built filter plus the settings every filter shares.
type configuredFilter struct {
	Filter
	dropUnknown bool // policy for Unknown verdicts
	// fallThrough switches the filter off for a request it would leave
	// without any candidate.
	fallThrough bool
}

// Filters is a validated filter chain, built once per config load. The zero
// value filters nothing. Filters with fall_through come last (see Apply).
type Filters []configuredFilter

// BuildFilters validates the configured filters and builds them in order,
// then adds the built-in checks (see builtinFilters) for any of them the
// config leaves out.
func BuildFilters(cfgs []config.FilterConfig) (Filters, error) {
	var out, optional Filters
	for i, fc := range cfgs {
		ctor, ok := filterConstructors[fc.Name]
		if !ok {
			return nil, fmt.Errorf("proxy.filters[%d]: unknown filter %q", i, fc.Name)
		}
		settings := make(map[string]any, len(fc.Settings))
		var dropUnknown, fallThrough bool
		for k, v := range fc.Settings {
			switch k {
			case "unknown":
				switch v {
				case "keep":
				case "drop":
					dropUnknown = true
				default:
					return nil, fmt.Errorf("proxy.filters[%d] %s: unknown must be keep or drop, got %v", i, fc.Name, v)
				}
			case "fall_through":
				b, ok := v.(bool)
				if !ok {
					return nil, fmt.Errorf("proxy.filters[%d] %s: fall_through must be true or false, got %v", i, fc.Name, v)
				}
				fallThrough = b
			default:
				settings[k] = v
			}
		}
		f, err := ctor(settings)
		if err != nil {
			return nil, fmt.Errorf("proxy.filters[%d] %s: %w", i, fc.Name, err)
		}
		cf := configuredFilter{Filter: f, dropUnknown: dropUnknown, fallThrough: fallThrough}
		if fallThrough {
			optional = append(optional, cf)
		} else {
			out = append(out, cf)
		}
	}
	// The built-in checks look only at the filters that always run: next to
	// one with fall_through the built-in check stays, so a model known not to
	// fit is never chosen, even once that filter is switched off.
	return append(appendBuiltins(out), optional...), nil
}

// builtinFilters run on every request even when proxy.filters leaves them
// out, so a model that certainly cannot serve a request is never chosen
// (#56). Each one only drops on known data and keeps unknowns, so they never
// empty the list on missing metadata. A configured filter of the same kind
// replaces its built-in one, settings included.
//
//   - tool-calling: a request with tools skips models known not to call tools.
//   - prompt-fit: skips models whose known context window is smaller than the
//     prompt alone. The estimate (len/4 of text content) tends to undercount,
//     so this only catches certain failures. max_tokens is left out: some
//     providers clamp it instead of failing. context-fit is the stricter,
//     configurable check.
func appendBuiltins(fs Filters) Filters {
	var hasFit, hasTools bool
	for _, f := range fs {
		switch f.Name() {
		case "context-fit":
			hasFit = true
		case "tool-calling":
			hasTools = true
		}
	}
	if !hasFit {
		fs = append(fs, configuredFilter{Filter: promptFitFilter{}})
	}
	if !hasTools {
		fs = append(fs, configuredFilter{Filter: toolCallingFilter{}})
	}
	return fs
}

// onlyBuiltins reports whether fs is just the built-in checks, as when
// proxy.filters is empty.
func (fs Filters) onlyBuiltins() bool {
	for _, f := range fs {
		switch f.Filter.(type) {
		case promptFitFilter, toolCallingFilter:
		default:
			return false
		}
	}
	return true
}

// applyPromptFit is narrow for the built-in checks on a request without
// tools, where only prompt-fit can drop a model. It is the path every
// request takes with no filters configured, so it reads one field per entry
// and copies nothing unless a model is dropped.
func applyPromptFit(prompt int, entries []catalog.CatalogEntry) []catalog.CatalogEntry {
	var kept []catalog.CatalogEntry
	for i := range entries {
		cw := entries[i].ContextWindow
		if cw <= 0 || prompt <= cw {
			if kept != nil {
				kept = append(kept, entries[i])
			}
			continue
		}
		if kept == nil {
			kept = make([]catalog.CatalogEntry, i, len(entries))
			copy(kept, entries[:i])
		}
	}
	if kept == nil {
		return entries
	}
	return kept
}

// promptFitFilter is the built-in context check: see builtinFilters.
type promptFitFilter struct{}

func (promptFitFilter) Name() string { return "prompt-fit" }

func (f promptFitFilter) Judge(req Request, e catalog.CatalogEntry) Verdict {
	return f.judge(&req, &e)
}

func (f promptFitFilter) judge(req *Request, e *catalog.CatalogEntry) Verdict {
	if e.ContextWindow <= 0 {
		return Unknown
	}
	if req.EstimatedPromptTokens > e.ContextWindow {
		return Drop
	}
	return Keep
}

// Keeps reports whether every filter lets e serve req. This is the one place
// an Unknown verdict becomes keep or drop.
func (fs Filters) Keeps(req Request, e catalog.CatalogEntry) bool {
	return fs.keeps(&req, &e)
}

// keeps is Keeps on pointers. narrow runs it for every free model on every
// request, so the package's own filters are called directly: through the
// Filter interface each call would copy the whole catalog entry, which made
// the built-in checks cost ~36 µs per request on a 1,134-model catalog.
func (fs Filters) keeps(req *Request, e *catalog.CatalogEntry) bool {
	for i := range fs {
		var v Verdict
		switch f := fs[i].Filter.(type) {
		case promptFitFilter:
			v = f.judge(req, e)
		case *contextFitFilter:
			v = f.judge(req, e)
		case toolCallingFilter:
			v = f.judge(req, e)
		default:
			v = f.Judge(*req, *e)
		}
		switch v {
		case Drop:
			return false
		case Unknown:
			if fs[i].dropUnknown {
				return false
			}
		}
	}
	return true
}

// Apply returns the entries that pass the filters, in their original order,
// and the filters that were in force for this request.
//
// Filters without fall_through run first; the entries may be empty after
// them. Each filter with fall_through then narrows what is left, in config
// order. One that would leave nothing is switched off for this request and
// missing from the returned filters, so later checks of the same request
// (Keeps on openrouter/free) skip it too.
//
// entries is never modified: the proxy shares one free-entry slice across all
// requests.
func (fs Filters) Apply(req Request, entries []catalog.CatalogEntry) ([]catalog.CatalogEntry, Filters) {
	n := len(fs)
	for n > 0 && fs[n-1].fallThrough {
		n--
	}
	kept := fs[:n].narrow(req, entries)
	if n == len(fs) {
		return kept, fs
	}
	active := fs[:n:n]
	for i := n; i < len(fs); i++ {
		next := fs[i:i+1].narrow(req, kept)
		if len(next) == 0 {
			if len(kept) > 0 {
				log.Printf("filters: %s fits none of %d models — off for this request (fall_through)", fs[i].Name(), len(kept))
			}
			continue
		}
		kept = next
		active = append(active, fs[i])
	}
	return kept, active
}

// narrow returns the entries that pass every filter, in their original order.
// When every entry passes, entries itself is returned (no allocation); a new
// slice is made only once a filter drops something. The result may be empty.
func (fs Filters) narrow(req Request, entries []catalog.CatalogEntry) []catalog.CatalogEntry {
	if len(fs) == 0 {
		return entries
	}
	if !req.HasTools && fs.onlyBuiltins() {
		return applyPromptFit(req.EstimatedPromptTokens, entries)
	}
	var kept []catalog.CatalogEntry // nil until the first entry is dropped
	for i := range entries {
		if fs.keeps(&req, &entries[i]) {
			if kept != nil {
				kept = append(kept, entries[i])
			}
			continue
		}
		if kept == nil {
			kept = make([]catalog.CatalogEntry, i, len(entries))
			copy(kept, entries[:i])
		}
	}
	if kept == nil {
		return entries
	}
	return kept
}

// Names lists the filters for log and error messages.
func (fs Filters) Names() []string {
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = f.Name()
	}
	return names
}

// contextFitFilter drops models whose context window cannot hold
// (prompt + max_tokens) * margin.
type contextFitFilter struct {
	margin float64
}

// newContextFitFilter: margin (number >= 1, default 1.2) is the safety factor
// on the estimated token count.
func newContextFitFilter(settings map[string]any) (Filter, error) {
	f := &contextFitFilter{margin: 1.2}
	for k, v := range settings {
		if k != "margin" {
			return nil, fmt.Errorf("unknown setting %q", k)
		}
		switch n := v.(type) {
		case float64:
			f.margin = n
		case int:
			f.margin = float64(n)
		default:
			return nil, fmt.Errorf("margin must be a number, got %v", v)
		}
		if f.margin < 1 {
			return nil, fmt.Errorf("margin must be at least 1, got %v", v)
		}
	}
	return f, nil
}

func (f *contextFitFilter) Name() string { return "context-fit" }

func (f *contextFitFilter) Judge(req Request, e catalog.CatalogEntry) Verdict {
	return f.judge(&req, &e)
}

func (f *contextFitFilter) judge(req *Request, e *catalog.CatalogEntry) Verdict {
	if e.ContextWindow <= 0 {
		return Unknown
	}
	required := float64(req.EstimatedPromptTokens+req.MaxTokens) * f.margin
	if required > float64(e.ContextWindow) {
		return Drop
	}
	return Keep
}

// toolCallingFilter drops models that cannot call tools when the request
// carries tools. It reads the provider's own supported_parameters
// (OpenRouter) first, then the "tool_call" flag free-llm-scan fills from
// models.dev. A model with neither is Unknown.
type toolCallingFilter struct{}

func newToolCallingFilter(settings map[string]any) (Filter, error) {
	for k := range settings {
		return nil, fmt.Errorf("unknown setting %q", k)
	}
	return toolCallingFilter{}, nil
}

func (toolCallingFilter) Name() string { return "tool-calling" }

func (f toolCallingFilter) Judge(req Request, e catalog.CatalogEntry) Verdict {
	return f.judge(&req, &e)
}

func (f toolCallingFilter) judge(req *Request, e *catalog.CatalogEntry) Verdict {
	if !req.HasTools {
		return Keep
	}
	params, ok := supportedParameters(e)
	if !ok {
		switch e.Metadata["tool_call"] {
		case true:
			return Keep
		case false:
			return Drop
		}
		return Unknown
	}
	for _, p := range params {
		if p == "tools" {
			return Keep
		}
	}
	return Drop // the provider listed its parameters and tools is not one
}

// supportedParameters reads the "supported_parameters" metadata: []string
// straight from a scan, []any once the catalog has been through JSON.
func supportedParameters(e *catalog.CatalogEntry) ([]string, bool) {
	switch v := e.Metadata["supported_parameters"].(type) {
	case []string:
		return v, true
	case []any:
		out := make([]string, 0, len(v))
		for _, p := range v {
			if s, ok := p.(string); ok {
				out = append(out, s)
			}
		}
		return out, true
	}
	return nil, false
}
