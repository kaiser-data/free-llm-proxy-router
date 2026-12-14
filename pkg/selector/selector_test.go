package selector

import (
	"strings"
	"testing"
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

func TestMetricRegistryCounter(t *testing.T) {
	r := NewMetricRegistry()
	def := &MetricDef{Name: "requests_total", Type: MetricTypeCounter}
	if err := r.RegisterMetric("requests_total", def); err != nil {
		t.Fatalf("RegisterMetric: %v", err)
	}

	r.Observe("requests_total", 1, map[string]string{"agent": "default"})
	r.Observe("requests_total", 1, map[string]string{"agent": "default"})
	r.Observe("requests_total", 1, map[string]string{"agent": "other"})

	obs := r.Scrape()
	found := make(map[string]float64)
	for _, o := range obs {
		key := labelKey(o.Labels)
		found[key] = o.Value
	}

	if found["agent=default"] != 2 {
		t.Errorf("expected counter value 2 for agent=default, got %v", found["agent=default"])
	}
	if found["agent=other"] != 1 {
		t.Errorf("expected counter value 1 for agent=other, got %v", found["agent=other"])
	}
}

func TestMetricRegistryGauge(t *testing.T) {
	r := NewMetricRegistry()
	def := &MetricDef{Name: "concurrent_requests", Type: MetricTypeGauge}
	if err := r.RegisterMetric("concurrent_requests", def); err != nil {
		t.Fatalf("RegisterMetric: %v", err)
	}

	r.Observe("concurrent_requests", 5, nil)
	r.Observe("concurrent_requests", 3, nil)

	obs := r.Scrape()
	if len(obs) != 1 {
		t.Fatalf("expected 1 observation, got %d", len(obs))
	}
	if obs[0].Value != 3 {
		t.Errorf("expected gauge value 3, got %v", obs[0].Value)
	}
}

func TestMetricRegistryCardinalityGuard(t *testing.T) {
	r := NewMetricRegistry()
	r.cardinality = 2
	def := &MetricDef{Name: "test_counter", Type: MetricTypeCounter}
	if err := r.RegisterMetric("test_counter", def); err != nil {
		t.Fatalf("RegisterMetric: %v", err)
	}

	r.Observe("test_counter", 1, map[string]string{"a": "1"})
	r.Observe("test_counter", 1, map[string]string{"a": "2"})
	r.Observe("test_counter", 1, map[string]string{"a": "3"}) // should be dropped

	if r.DroppedSeries() != 1 {
		t.Errorf("expected 1 dropped series, got %d", r.DroppedSeries())
	}

	obs := r.Scrape()
	if len(obs) != 2 {
		t.Errorf("expected 2 observations, got %d", len(obs))
	}
}

func TestOpenMetricsWriter(t *testing.T) {
	r := NewMetricRegistry()
	def := &MetricDef{
		Name:  "test_counter",
		Type:  MetricTypeCounter,
		Help:  "A test counter",
		Unit:  "requests",
	}
	if err := r.RegisterMetric("test_counter", def); err != nil {
		t.Fatalf("RegisterMetric: %v", err)
	}

	r.Observe("test_counter", 1, map[string]string{"agent": "default"})
	r.Observe("test_counter", 2, map[string]string{"agent": "other"})

	w := NewOpenMetricsWriter()
	output := w.Write(r)

	if !strings.Contains(output, "# HELP test_counter A test counter") {
		t.Errorf("missing HELP line in output:\n%s", output)
	}
	if !strings.Contains(output, "# TYPE test_counter counter") {
		t.Errorf("missing TYPE line in output:\n%s", output)
	}
	if !strings.Contains(output, "# UNIT test_counter requests") {
		t.Errorf("missing UNIT line in output:\n%s", output)
	}
	if !strings.Contains(output, "# EOF") {
		t.Errorf("missing EOF line in output:\n%s", output)
	}
}

func TestLabelKey(t *testing.T) {
	tests := []struct {
		labels map[string]string
		want   string
	}{
		{nil, ""},
		{map[string]string{}, ""},
		{map[string]string{"b": "2", "a": "1"}, "a=1|b=2"},
		{map[string]string{"a": "1"}, "a=1"},
	}
	for _, tt := range tests {
		got := labelKey(tt.labels)
		if got != tt.want {
			t.Errorf("labelKey(%v) = %q, want %q", tt.labels, got, tt.want)
		}
	}
}

func TestCompileMetrics(t *testing.T) {
	engine := &SelectorEngine{cardinalityGuard: 1000}
	metrics := map[string]MetricConfig{
		"requests": {
			Type: MetricTypeCounter,
			Help: "Total requests",
			Selectors: []SelectorRef{
				{Expr: `1`, inline: true},
			},
			Labels: map[string]SelectorRef{
				"agent": {Expr: `Agent`, inline: true},
			},
		},
	}
	defs, err := CompileMetrics(metrics, engine)
	if err != nil {
		t.Fatalf("CompileMetrics: %v", err)
	}
	if _, ok := defs["requests"]; !ok {
		t.Error("expected requests metric def")
	}
	if defs["requests"].ValueSelector == nil {
		t.Error("expected value selector to be compiled")
	}
	if _, ok := defs["requests"].LabelSelectors["agent"]; !ok {
		t.Error("expected agent label selector")
	}
}

func TestCompileMetricsMissingValueSelector(t *testing.T) {
	engine := &SelectorEngine{}
	metrics := map[string]MetricConfig{
		"requests": {
			Type: MetricTypeCounter,
		},
	}
	_, err := CompileMetrics(metrics, engine)
	if err == nil {
		t.Error("expected error for counter without value selector")
	}
}
