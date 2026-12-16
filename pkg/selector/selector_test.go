package selector

import (
	"strings"
	"sync"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
)

func TestSelectorEntryShortForm(t *testing.T) {
	entry := SelectorEntry{Expr: `Provider == "groq"`}
	if !entry.IsShortForm() {
		t.Error("expected IsShortForm to be true for plain expr")
	}
	expr, err := entry.ResolveExpr()
	if err != nil {
		t.Fatalf("ResolveExpr: %v", err)
	}
	if expr != `Provider == "groq"` {
		t.Errorf("expected %q, got %q", `Provider == "groq"`, expr)
	}
}

func TestSelectorEntryLongForm(t *testing.T) {
	entry := SelectorEntry{Expr: `Provider == "groq"`, Unknown: "drop", Help: "fast models"}
	if entry.IsShortForm() {
		t.Error("expected IsShortForm to be false for long form")
	}
	expr, err := entry.ResolveExpr()
	if err != nil {
		t.Fatalf("ResolveExpr: %v", err)
	}
	if expr != `Provider == "groq"` {
		t.Errorf("expected %q, got %q", `Provider == "groq"`, expr)
	}
}

func TestSelectorEntryEmpty(t *testing.T) {
	entry := SelectorEntry{}
	_, err := entry.ResolveExpr()
	if err == nil {
		t.Error("expected error for empty expression")
	}
}

func TestSelectorRefStringForm(t *testing.T) {
	ref := SelectorRef{Name: "economical"}
	if ref.IsInline() {
		t.Error("expected IsInline to be false for string ref")
	}
	expr, isInline, err := ref.ResolveExpr()
	if err != nil {
		t.Fatalf("ResolveExpr: %v", err)
	}
	if isInline {
		t.Error("expected isInline to be false")
	}
	if expr != "economical" {
		t.Errorf("expected %q, got %q", "economical", expr)
	}
}

func TestSelectorRefInlineForm(t *testing.T) {
	ref := SelectorRef{Name: "fast", Expr: `Provider == "groq"`, inline: true}
	if !ref.IsInline() {
		t.Error("expected IsInline to be true for inline selector")
	}
	expr, isInline, err := ref.ResolveExpr()
	if err != nil {
		t.Fatalf("ResolveExpr: %v", err)
	}
	if !isInline {
		t.Error("expected isInline to be true")
	}
	if expr != `Provider == "groq"` {
		t.Errorf("expected %q, got %q", `Provider == "groq"`, expr)
	}
}

func TestSelectorRefEmpty(t *testing.T) {
	ref := SelectorRef{}
	_, _, err := ref.ResolveExpr()
	if err == nil {
		t.Error("expected error for empty selector ref")
	}
}

func TestConfigValidateMissingDefault(t *testing.T) {
	cfg := &Config{
		Agents: map[string]AgentConfig{},
	}
	err := cfg.Validate()
	if err == nil {
		t.Error("expected error for missing default agent")
	}
}

func TestConfigValidateHasDefault(t *testing.T) {
	cfg := &Config{
		Agents: map[string]AgentConfig{
			"default": {},
		},
	}
	err := cfg.Validate()
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestConfigValidateUnknownMetricType(t *testing.T) {
	cfg := &Config{
		Agents: map[string]AgentConfig{
			"default": {},
		},
		Metrics: map[string]MetricConfig{
			"bad": {Type: "unknown_type"},
		},
	}
	err := cfg.Validate()
	if err == nil {
		t.Error("expected error for unknown metric type")
	}
}

func TestConfigValidateHistogramNoBuckets(t *testing.T) {
	cfg := &Config{
		Agents: map[string]AgentConfig{
			"default": {},
		},
		Metrics: map[string]MetricConfig{
			"latency": {Type: MetricTypeHistogram},
		},
	}
	err := cfg.Validate()
	if err == nil {
		t.Error("expected error for histogram without buckets")
	}
}

func TestBuiltinPresets(t *testing.T) {
	presets := BuiltinPresets()
	expected := []string{"economical", "speed", "adaptive", "coding", "performance", "volume", "balanced", "small", "tiny", "long_context", "parallel", "reliable", "similar"}
	for _, name := range expected {
		if _, ok := presets[name]; !ok {
			t.Errorf("missing builtin preset: %s", name)
		}
	}
}

func mustCompile(t *testing.T, y string, opts ...Option) *Engine {
	t.Helper()
	cfg, err := ParseConfig([]byte(y))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	e, err := Compile(cfg, opts...)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return e
}

func compileErr(t *testing.T, y string) string {
	t.Helper()
	cfg, err := ParseConfig([]byte(y))
	if err != nil {
		return err.Error()
	}
	_, err = Compile(cfg)
	if err == nil {
		t.Fatalf("expected a compile error for:\n%s", y)
	}
	return err.Error()
}

func twoModels() []catalog.CatalogEntry {
	return []catalog.CatalogEntry{
		{ProviderID: "groq", ModelID: "a-8b", IsFree: true, ContextWindow: 1000},
		{ProviderID: "gemini", ModelID: "b-70b", IsFree: true, ContextWindow: 5000},
		{ProviderID: "paid", ModelID: "c-8b", IsFree: false},
	}
}

func ids(r []RankedEntry) string {
	var s []string
	for _, e := range r {
		s = append(s, e.ProviderID+"/"+e.ModelID)
	}
	return strings.Join(s, ",")
}

func TestYAMLForms(t *testing.T) {
	e := mustCompile(t, `
selectors:
  big: Context > 2000
  fast:
    expr: 'Provider == "groq" ? 1 : 2'
    unknown: drop
    help: groq first
agents:
  default:
    selectors:
      - big
      - {name: inline, expr: "-ParamsB"}
      - {expr: "0"}
  quick:
    selectors: [fast]
    max_tokens_cap: 64
`)
	if got := ids(e.Rank("default", Request{}, twoModels())); got != "gemini/b-70b" {
		t.Errorf("default = %q", got) // big drops groq (Context 1000)
	}
	if got := ids(e.Rank("quick", Request{}, twoModels())); got != "groq/a-8b,gemini/b-70b" {
		t.Errorf("quick = %q", got)
	}
	if e.Agent("quick").MaxTokensCap != 64 {
		t.Error("max_tokens_cap lost")
	}
}

func TestStrictYAML(t *testing.T) {
	for _, y := range []string{
		"agents:\n  default:\n    bogus: 1\n",
		"selectors:\n  x:\n    expr: \"1\"\n    nope: 1\n",
		"metrics:\n  m:\n    type: counter\n    nope: 1\n",
		"agents:\n  default:\n    selectors:\n      - {expr: \"1\", typo: 2}\n",
	} {
		if msg := compileErr(t, y); !strings.Contains(msg, "unknown key") {
			t.Errorf("want unknown key error, got %q", msg)
		}
	}
}

func TestCompileErrorsNameTheirSource(t *testing.T) {
	cases := []struct{ y, want string }{
		{"agents:\n  default: {}\n  bad:\n    selectors: [\"ParamsB +\"]\n", `agents["bad"] selector #1`},
		{"selectors:\n  broken: \"1 +\"\nagents:\n  default: {}\n", `selectors["broken"]`},
		{"agents:\n  other: {}\n", `missing required agent "default"`},
		{"agents:\n  default:\n    selectors: [nosuchthing]\n", "neither a selector"},
		{"agents:\n  default:\n    selectors: [LatencyMs]\n", "not available in the select context"},
		{"agents:\n  default: {}\nmetrics:\n  m: {type: wat}\n", `metrics["m"]`},
		{"agents:\n  default: {}\nmetrics:\n  m: {type: histogram, selectors: [LatencyMs]}\n", "requires buckets"},
		{"agents:\n  default: {}\nmetrics:\n  m:\n    type: counter\n    labels: {x: Model}\n", "unbounded"},
		{"agents:\n  default: {}\nmetrics:\n  m:\n    type: counter\n    labels: {x: LatencyMs}\n", "unbounded"},
		{"agents:\n  default:\n    selectors: [{name: s, unknown: maybe, expr: \"1\"}]\n", "keep or drop"},
		{"agents:\n  default: {}\nmetrics:\n  m: {type: gauge, unit: seconds, selectors: [SuccessRate]}\n", "unit"},
	}
	for _, c := range cases {
		if msg := compileErr(t, c.y); !strings.Contains(msg, c.want) {
			t.Errorf("error %q does not contain %q", msg, c.want)
		}
	}
}

func TestSemanticsDropAccumulateUnknown(t *testing.T) {
	e := mustCompile(t, `
selectors:
  keepdrop: "Meta.nope + 1"
  dropdrop: {expr: "Meta.nope + 1", unknown: drop}
agents:
  default: {selectors: [{expr: "ParamsB"}, {expr: "ParamsB"}]}
  lenient: {selectors: [keepdrop]}
  strict: {selectors: [dropdrop]}
`)
	r := e.Rank("default", Request{}, twoModels())
	if len(r) != 2 || r[0].Score != 16 || r[1].Score != 140 {
		t.Errorf("numbers must accumulate (8+8, 70+70): %+v", r)
	}
	if got := len(e.Rank("lenient", Request{}, twoModels())); got != 2 {
		t.Errorf("unknown: keep kept %d, want 2", got)
	}
	if got := len(e.Rank("strict", Request{}, twoModels())); got != 0 {
		t.Errorf("unknown: drop kept %d, want 0", got)
	}
}

func TestAgentChoiceAndImplicitDefault(t *testing.T) {
	e := mustCompile(t, "agents:\n  default:\n    selectors: [speed]\n")
	if !e.Has("speed") || !e.Has("default") || e.Has("nope") {
		t.Error("Has wrong")
	}
	// Preset names route without being declared; unknown names use default.
	if ids(e.Rank("economical", Request{}, twoModels())) != "groq/a-8b,gemini/b-70b" {
		t.Error("economical preset by model name")
	}
	if ids(e.Rank("whatever", Request{}, twoModels())) != "groq/a-8b,gemini/b-70b" {
		t.Error("unknown name must use the default agent")
	}
}

func TestParallelAgentKeepsBestPerProvider(t *testing.T) {
	e := mustCompile(t, "agents:\n  default:\n    selectors: [\"ParamsB\"]\n    parallel: 1\n")
	entries := append(twoModels(), catalog.CatalogEntry{ProviderID: "groq", ModelID: "z-1b", IsFree: true})
	if got := ids(e.Rank("default", Request{}, entries)); got != "groq/z-1b" {
		t.Errorf("got %q", got)
	}
}

func TestReloadSwapsAtomicallyAndKeepsOldOnError(t *testing.T) {
	e := mustCompile(t, "agents:\n  default:\n    selectors: [\"-ParamsB\"]\n")
	if ids(e.Rank("default", Request{}, twoModels())) != "gemini/b-70b,groq/a-8b" {
		t.Fatal("initial order")
	}
	good, _ := ParseConfig([]byte("agents:\n  default:\n    selectors: [\"ParamsB\"]\n"))
	if err := e.Reload(good); err != nil {
		t.Fatal(err)
	}
	if ids(e.Rank("default", Request{}, twoModels())) != "groq/a-8b,gemini/b-70b" {
		t.Error("reload not applied")
	}
	bad, _ := ParseConfig([]byte("agents:\n  default:\n    selectors: [\"ParamsB +\"]\n"))
	if err := e.Reload(bad); err == nil {
		t.Fatal("bad reload accepted")
	}
	if ids(e.Rank("default", Request{}, twoModels())) != "groq/a-8b,gemini/b-70b" {
		t.Error("failed reload changed the config")
	}
}

func TestUnusedSelectorWarning(t *testing.T) {
	e := mustCompile(t, "selectors:\n  lonely: ParamsB\nagents:\n  default: {}\n")
	if w := e.Warnings(); len(w) != 1 || !strings.Contains(w[0], "lonely") {
		t.Errorf("warnings = %v", w)
	}
}

// Many goroutines share the VM pool and the swapped state; run with -race.
func TestConcurrentRankReloadRecord(t *testing.T) {
	e := MustDefaultEngine()
	cfg, _ := BuildConfig("", "speed")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				switch {
				case i == 0:
					_ = e.Reload(cfg)
				case i%2 == 0:
					e.Record(&Env{Agent: "default", Provider: "groq", Status: 200, LatencyMs: 10})
				default:
					e.Rank("default", Request{}, twoModels())
				}
			}
		}(i)
	}
	wg.Wait()
}
