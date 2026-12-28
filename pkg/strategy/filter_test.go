package strategy

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

func mustBuild(t *testing.T, cfgs ...config.FilterConfig) Filters {
	t.Helper()
	fs, err := BuildFilters(cfgs)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func filterCfg(name string, kv ...any) config.FilterConfig {
	s := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		s[kv[i].(string)] = kv[i+1]
	}
	return config.FilterConfig{Name: name, Settings: s}
}

// The shipped example must load and build, or every fresh install fails.
func TestBuildFilters_ExampleConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg, err := config.Load("../../configs/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := BuildFilters(cfg.Proxy.Filters)
	if err != nil {
		t.Fatalf("example filters do not build: %v", err)
	}
	if got := strings.Join(fs.Names(), ","); got != "context-fit,tool-calling" {
		t.Errorf("filters = %s, want context-fit,tool-calling", got)
	}
	if fs[0].Filter.(*contextFitFilter).margin != 1.2 {
		t.Errorf("context-fit margin not read from the example: %+v", fs[0].Filter)
	}
}

func TestBuildFilters_RejectsTypos(t *testing.T) {
	cases := map[string]config.FilterConfig{
		"unknown filter":         filterCfg("context-fits"),
		"empty name":             filterCfg(""),
		"bad unknown value":      filterCfg("tool-calling", "unknown", "maybe"),
		"unknown setting":        filterCfg("context-fit", "margn", 1.5),
		"tool-calling setting":   filterCfg("tool-calling", "margin", 1.5),
		"margin below 1":         filterCfg("context-fit", "margin", 0.5),
		"margin is not a number": filterCfg("context-fit", "margin", "1.2"),
		"bad fall_through value": filterCfg("context-fit", "fall_through", "yes"),
	}
	for name, fc := range cases {
		if _, err := BuildFilters([]config.FilterConfig{fc}); err == nil {
			t.Errorf("%s: %+v built without error", name, fc)
		}
	}
}

func TestContextFit(t *testing.T) {
	req := Request{EstimatedPromptTokens: 800, MaxTokens: 200} // 1000 * 1.2 = 1200
	cases := []struct {
		name    string
		window  int
		unknown string
		keep    bool
	}{
		{"fits", 1200, "", true},
		{"too small", 1199, "", false},
		{"no context window, default keep", 0, "", true},
		{"no context window, unknown drop", 0, "drop", false},
		{"too small, unknown keep does not rescue it", 1000, "keep", false},
	}
	for _, c := range cases {
		fc := filterCfg("context-fit")
		if c.unknown != "" {
			fc.Settings["unknown"] = c.unknown
		}
		fs := mustBuild(t, fc)
		e := catalog.CatalogEntry{ProviderID: "p", ModelID: "m", ContextWindow: c.window}
		if got := fs.Keeps(req, e); got != c.keep {
			t.Errorf("%s: keep = %v, want %v", c.name, got, c.keep)
		}
	}
}

func TestToolCalling(t *testing.T) {
	withParams := func(params ...string) catalog.CatalogEntry {
		return catalog.CatalogEntry{Metadata: map[string]any{"supported_parameters": params}}
	}
	// After a catalog round-trip through JSON the list is []any.
	var reloaded catalog.CatalogEntry
	if err := json.Unmarshal([]byte(`{"metadata":{"supported_parameters":["temperature","tools"]}}`), &reloaded); err != nil {
		t.Fatal(err)
	}
	tools := Request{HasTools: true}

	cases := []struct {
		name    string
		req     Request
		e       catalog.CatalogEntry
		unknown string
		keep    bool
	}{
		{"no tools in request", Request{}, withParams("temperature"), "drop", true},
		{"supports tools", tools, withParams("temperature", "tools"), "", true},
		{"supports tools, from JSON", tools, reloaded, "", true},
		{"listed params without tools is a definite drop", tools, withParams("temperature"), "keep", false},
		{"empty list is a definite drop", tools, withParams(), "keep", false},
		{"no metadata, default keep", tools, catalog.CatalogEntry{}, "", true},
		{"models.dev tool_call true", tools, catalog.CatalogEntry{Metadata: map[string]any{"tool_call": true}}, "drop", true},
		{"models.dev tool_call false", tools, catalog.CatalogEntry{Metadata: map[string]any{"tool_call": false}}, "keep", false},
		{"supported_parameters wins over tool_call", tools,
			catalog.CatalogEntry{Metadata: map[string]any{"supported_parameters": []string{"tools"}, "tool_call": false}}, "", true},
		{"no metadata, unknown drop", tools, catalog.CatalogEntry{}, "drop", false},
	}
	for _, c := range cases {
		fc := filterCfg("tool-calling")
		if c.unknown != "" {
			fc.Settings["unknown"] = c.unknown
		}
		if got := mustBuild(t, fc).Keeps(c.req, c.e); got != c.keep {
			t.Errorf("%s: keep = %v, want %v", c.name, got, c.keep)
		}
	}
}

func TestFilters_Apply(t *testing.T) {
	entries := []catalog.CatalogEntry{
		{ModelID: "small", ContextWindow: 100},
		{ModelID: "no-tools", ContextWindow: 100000, Metadata: map[string]any{"supported_parameters": []string{"temperature"}}},
		{ModelID: "unknown", ContextWindow: 0},
		{ModelID: "good", ContextWindow: 100000, Metadata: map[string]any{"supported_parameters": []string{"tools"}}},
	}
	req := Request{EstimatedPromptTokens: 1000, HasTools: true}

	if got, _ := Filters(nil).Apply(req, entries); len(got) != len(entries) {
		t.Errorf("no filters: %d entries, want all %d", len(got), len(entries))
	}

	fs := mustBuild(t, filterCfg("context-fit"), filterCfg("tool-calling"))
	var ids []string
	before := append([]catalog.CatalogEntry(nil), entries...)
	kept, _ := fs.Apply(req, entries)
	for _, e := range kept {
		ids = append(ids, e.ModelID)
	}
	// The proxy shares one free-entry slice across requests: Apply must not
	// write into it.
	if !reflect.DeepEqual(entries, before) {
		t.Errorf("Apply modified its input: %+v, was %+v", entries, before)
	}
	if got := strings.Join(ids, ","); got != "unknown,good" {
		t.Errorf("kept %s, want unknown,good (order preserved)", got)
	}

	fs = mustBuild(t, filterCfg("context-fit", "unknown", "drop"), filterCfg("tool-calling"))
	if got, _ := fs.Apply(Request{EstimatedPromptTokens: 1 << 20}, entries); len(got) != 0 {
		t.Errorf("nothing fits a 1M-token prompt, kept %d", len(got))
	}
}

func names(fs Filters) string { return strings.Join(fs.Names(), ",") }

// With no filters configured, the built-in checks still run; a configured
// filter of the same kind replaces its built-in one.
func TestBuildFilters_Builtins(t *testing.T) {
	cases := []struct {
		cfgs []config.FilterConfig
		want string
	}{
		{nil, "prompt-fit,tool-calling"},
		{[]config.FilterConfig{filterCfg("context-fit")}, "context-fit,tool-calling"},
		{[]config.FilterConfig{filterCfg("tool-calling", "unknown", "drop")}, "tool-calling,prompt-fit"},
		{[]config.FilterConfig{filterCfg("tool-calling"), filterCfg("context-fit")}, "tool-calling,context-fit"},
	}
	for _, c := range cases {
		if got := names(mustBuild(t, c.cfgs...)); got != c.want {
			t.Errorf("BuildFilters(%v) = %s, want %s", c.cfgs, got, c.want)
		}
	}
}

func TestBuiltins_DropOnlyKnownUnfit(t *testing.T) {
	fs := mustBuild(t) // nothing configured
	noTools := map[string]any{"tool_call": false}
	cases := []struct {
		name string
		req  Request
		e    catalog.CatalogEntry
		keep bool
	}{
		{"prompt fits", Request{EstimatedPromptTokens: 8000}, catalog.CatalogEntry{ContextWindow: 8192}, true},
		{"prompt larger than known window", Request{EstimatedPromptTokens: 9000}, catalog.CatalogEntry{ContextWindow: 8192}, false},
		{"max_tokens is not counted", Request{EstimatedPromptTokens: 8000, MaxTokens: 4096}, catalog.CatalogEntry{ContextWindow: 8192}, true},
		{"unknown window kept", Request{EstimatedPromptTokens: 1 << 20}, catalog.CatalogEntry{}, true},
		{"tools request, known no tools", Request{HasTools: true}, catalog.CatalogEntry{Metadata: noTools}, false},
		{"tools request, unknown tools kept", Request{HasTools: true}, catalog.CatalogEntry{}, true},
		{"no tools in request", Request{}, catalog.CatalogEntry{Metadata: noTools}, true},
	}
	for _, c := range cases {
		if got := fs.Keeps(c.req, c.e); got != c.keep {
			t.Errorf("%s: keep = %v, want %v", c.name, got, c.keep)
		}
	}
}

// The fast path for the built-in checks must drop exactly what the general
// path drops.
func TestApplyPromptFit_MatchesGeneralPath(t *testing.T) {
	entries := []catalog.CatalogEntry{
		{ModelID: "a", ContextWindow: 4096},
		{ModelID: "b"},
		{ModelID: "c", ContextWindow: 1000},
		{ModelID: "d", ContextWindow: 128000, Metadata: map[string]any{"tool_call": false}},
	}
	fs := mustBuild(t)
	for _, prompt := range []int{0, 999, 1000, 1001, 5000, 200000} {
		req := Request{EstimatedPromptTokens: prompt}
		var fast, slow []string
		kept, _ := fs.Apply(req, entries)
		for _, e := range kept {
			fast = append(fast, e.ModelID)
		}
		for _, e := range entries {
			if fs.Keeps(req, e) {
				slow = append(slow, e.ModelID)
			}
		}
		if !reflect.DeepEqual(fast, slow) {
			t.Errorf("prompt %d: fast path kept %v, general path %v", prompt, fast, slow)
		}
	}
}

// fall_through: a filter that would leave no model is off for that request,
// but the built-in checks still drop what is known not to fit.
func TestFilters_FallThrough(t *testing.T) {
	noTools := map[string]any{"tool_call": false}
	withTools := map[string]any{"tool_call": true}
	small := catalog.CatalogEntry{ModelID: "small", ContextWindow: 1000}
	tight := catalog.CatalogEntry{ModelID: "tight", ContextWindow: 4100}
	big := catalog.CatalogEntry{ModelID: "big", ContextWindow: 100000}
	bigNoTools := catalog.CatalogEntry{ModelID: "big-no-tools", ContextWindow: 100000, Metadata: noTools}
	tightTools := catalog.CatalogEntry{ModelID: "tight-tools", ContextWindow: 4100, Metadata: withTools}

	fit := filterCfg("context-fit", "fall_through", true) // needs (4000+0)*1.2 = 4800
	strictFit := filterCfg("context-fit")
	tools := filterCfg("tool-calling", "unknown", "drop", "fall_through", true)
	strictTools := filterCfg("tool-calling", "unknown", "drop")

	cases := []struct {
		name    string
		cfgs    []config.FilterConfig
		hasTool bool
		entries []catalog.CatalogEntry
		want    string // kept
		active  string
	}{
		{"filter that fits something stays on", []config.FilterConfig{fit}, false,
			[]catalog.CatalogEntry{small, tight, big}, "big", "prompt-fit,tool-calling,context-fit"},
		{"filter that fits nothing is off", []config.FilterConfig{fit}, false,
			[]catalog.CatalogEntry{small, tight}, "tight", "prompt-fit,tool-calling"},
		{"a prompt no known window holds still fails", []config.FilterConfig{fit}, false,
			[]catalog.CatalogEntry{small}, "", "prompt-fit,tool-calling"},
		{"unknown: drop gives way to unknown models", []config.FilterConfig{tools}, true,
			[]catalog.CatalogEntry{big, bigNoTools}, "big", "prompt-fit,tool-calling"},
		{"known without tools is never chosen", []config.FilterConfig{tools}, true,
			[]catalog.CatalogEntry{bigNoTools}, "", "prompt-fit,tool-calling"},
		{"without fall_through it fails as before", []config.FilterConfig{strictTools}, true,
			[]catalog.CatalogEntry{big}, "", "tool-calling,prompt-fit"},
		{"fall_through: false is the default", []config.FilterConfig{filterCfg("context-fit", "fall_through", false)}, false,
			[]catalog.CatalogEntry{tight}, "", "context-fit,tool-calling"},
		// The order in the config does not matter here: the strict filter
		// decides first, then the optional one gives way.
		{"gives way to a strict filter after it", []config.FilterConfig{fit, strictTools}, true,
			[]catalog.CatalogEntry{big, tightTools}, "tight-tools", "tool-calling,prompt-fit"},
		{"gives way to a strict filter before it", []config.FilterConfig{strictFit, tools}, true,
			[]catalog.CatalogEntry{big, tightTools}, "big", "context-fit,tool-calling"},
		{"two optional filters: the first one wins", []config.FilterConfig{fit, tools}, true,
			[]catalog.CatalogEntry{big, tightTools}, "big", "prompt-fit,tool-calling,context-fit"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs := mustBuild(t, c.cfgs...)
			before := append(Filters(nil), fs...)
			kept, active := fs.Apply(Request{EstimatedPromptTokens: 4000, HasTools: c.hasTool}, c.entries)
			var ids []string
			for _, e := range kept {
				ids = append(ids, e.ModelID)
			}
			if got := strings.Join(ids, ","); got != c.want {
				t.Errorf("kept %q, want %q", got, c.want)
			}
			if got := names(active); got != c.active {
				t.Errorf("active = %s, want %s", got, c.active)
			}
			if !reflect.DeepEqual(fs, before) {
				t.Error("Apply changed the shared filters")
			}
		})
	}
}
