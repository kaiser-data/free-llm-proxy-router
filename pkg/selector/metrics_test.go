package selector

import (
	"encoding/json"
	"testing"
)

const metricsYAML = `
agents:
  default: {}
metrics:
  requests_total:
    type: counter
    help: Requests.
    labels: {agent: Agent, status: Status}
  latency_seconds:
    type: histogram
    unit: seconds
    help: Latency.
    selectors: ["LatencyMs / 1000.0"]
    buckets: [0.5, 1]
  provider_up:
    type: stateset
    states: {up: "!CooldownActive", cooling: CooldownActive}
    labels: {provider: Provider}
  success_ratio:
    type: gauge
    unit: ratio
    chart: bar
    selectors: [SuccessRate]
    labels: {provider: Provider}
`

func recordFixture(e *Engine) {
	e.Record(&Env{Agent: "default", Status: 200, LatencyMs: 500})
	e.Record(&Env{Agent: "default", Status: 200, LatencyMs: 1000})
	e.Record(&Env{Agent: "x", Status: 500, LatencyMs: 2000})
}

func specByMetric(t *testing.T, e *Engine) map[string]map[string]any {
	t.Helper()
	// Round-trip through JSON: the specs must be serialisable.
	raw, err := json.Marshal(e.Specs(e.ProviderEnvs([]string{"groq"})))
	if err != nil {
		t.Fatal(err)
	}
	var specs []map[string]any
	if err := json.Unmarshal(raw, &specs); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, sp := range specs {
		meta := sp["usermeta"].(map[string]any)
		out[meta["metric"].(string)] = sp
	}
	return out
}

func rowsOf(sp map[string]any) []any {
	return sp["data"].(map[string]any)["values"].([]any)
}

func TestVegaLiteSpecs(t *testing.T) {
	e := mustCompile(t, metricsYAML)
	recordFixture(e)
	specs := specByMetric(t, e)
	if len(specs) != 4 {
		t.Fatalf("got %d specs, want 4", len(specs))
	}
	for name, sp := range specs {
		if sp["$schema"] != vegaLiteSchema {
			t.Errorf("%s: schema = %v", name, sp["$schema"])
		}
	}

	// counter: default hint line; one row per label combination with its count.
	req := specs["requests_total"]
	if req["mark"].(map[string]any)["type"] != "line" {
		t.Errorf("counter mark = %v, want line", req["mark"])
	}
	rows := rowsOf(req)
	if len(rows) != 2 {
		t.Fatalf("counter rows = %v", rows)
	}
	first := rows[0].(map[string]any)
	if first["series"] != "agent=default, status=200" || first["value"] != float64(2) {
		t.Errorf("first counter row = %v", first)
	}

	// histogram with the default hint (band): quantile range layers.
	lat := specs["latency_seconds"]
	if _, ok := lat["layer"]; !ok {
		t.Errorf("histogram band must use layers: %v", lat)
	}
	row := rowsOf(lat)[0].(map[string]any)
	p10, p50, p90 := row["p10"].(float64), row["p50"].(float64), row["p90"].(float64)
	if !(p10 <= p50 && p50 <= p90) || p90 > 2 || p10 < 0 {
		t.Errorf("quantiles out of order or range: %v %v %v", p10, p50, p90)
	}

	// stateset: default heatmap grid, one row per series and state.
	up := specs["provider_up"]
	if up["mark"] != "rect" || len(rowsOf(up)) != 2 {
		t.Errorf("stateset spec = %v", up)
	}

	// gauge with chart: bar.
	if specs["success_ratio"]["mark"] != "bar" {
		t.Errorf("gauge mark = %v", specs["success_ratio"]["mark"])
	}
}

func TestHistogramHintsChangeTheChart(t *testing.T) {
	for hint, want := range map[string]string{"heatmap": "rect", "bar": "bar", "line": "line"} {
		e := mustCompile(t, `
agents: {default: {}}
metrics:
  d:
    type: histogram
    chart: `+hint+`
    selectors: ["LatencyMs / 1000.0"]
    buckets: [1, 2]
`)
		e.Record(&Env{LatencyMs: 1500})
		mark := specByMetric(t, e)["d"]["mark"]
		if m, ok := mark.(map[string]any); ok {
			mark = m["type"]
		}
		if mark != want {
			t.Errorf("chart %s: mark = %v, want %s", hint, mark, want)
		}
		if n := len(rowsOf(specByMetric(t, e)["d"])); n != 3 {
			t.Errorf("chart %s: %d bucket rows, want 3 (≤1, ≤2, +Inf)", hint, n)
		}
	}
}

func TestQuantileInterpolates(t *testing.T) {
	m := &metric{buckets: []float64{1, 2}}
	sr := seriesSnap{counts: []uint64{0, 10, 0}, n: 10}
	if got := quantile(m, sr, 0.5); got != 1.5 {
		t.Errorf("median = %v, want 1.5", got)
	}
}

func TestChartValidation(t *testing.T) {
	msg := compileErr(t, "agents: {default: {}}\nmetrics:\n  m: {type: counter, chart: pie}\n")
	if msg == "" {
		t.Error("expected an error for an unknown chart hint")
	}
}

func TestCardinalityGuard(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
agents: {default: {}}
metrics:
  by_provider_total:
    type: counter
    labels: {provider: Provider}
`))
	if err != nil {
		t.Fatal(err)
	}
	e, err := Compile(cfg, WithCardinalityLimit(2))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a", "b", "c", "a", "d"} {
		e.Record(&Env{Provider: p})
	}
	if got := e.DroppedSeries(); got != 2 {
		t.Errorf("dropped = %d, want 2 (c and d)", got)
	}
	if got := e.Stats(nil).DroppedSeries; got != 2 {
		t.Errorf("Stats dropped_series = %d, want 2", got)
	}
	rows := rowsOf(specByMetric(t, e)["by_provider_total"])
	if len(rows) != 2 {
		t.Errorf("guard kept %d series, want 2 (a, b): %v", len(rows), rows)
	}
}

func TestFalseSelectorSkipsRecord(t *testing.T) {
	e := mustCompile(t, `
agents: {default: {}}
metrics:
  errors_total:
    type: counter
    selectors: ["Status >= 500"]
`)
	e.Record(&Env{Status: 200})
	e.Record(&Env{Status: 503})
	rows := rowsOf(specByMetric(t, e)["errors_total"])
	if len(rows) != 1 || rows[0].(map[string]any)["value"] != float64(1) {
		t.Errorf("only the 503 should count: %v", rows)
	}
}

func TestReloadKeepsSeriesOfUnchangedMetrics(t *testing.T) {
	e := mustCompile(t, metricsYAML)
	recordFixture(e)
	cfg, _ := ParseConfig([]byte(metricsYAML))
	if err := e.Reload(cfg); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(specByMetric(t, e)["requests_total"])
	if len(rows) != 2 || rows[0].(map[string]any)["value"] != float64(2) {
		t.Errorf("series lost on reload: %v", rows)
	}
}

func TestStatsJSONHasChartHints(t *testing.T) {
	e := mustCompile(t, metricsYAML)
	recordFixture(e)
	raw, err := json.Marshal(e.Stats(e.ProviderEnvs([]string{"groq"})))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Metrics []struct {
			Name  string `json:"name"`
			Chart string `json:"chart"`
		} `json:"metrics"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"latency_seconds": "band", "provider_up": "heatmap", "requests_total": "line", "success_ratio": "bar"}
	if len(doc.Metrics) != len(want) {
		t.Fatalf("metrics = %+v", doc.Metrics)
	}
	for _, m := range doc.Metrics {
		if want[m.Name] != m.Chart {
			t.Errorf("%s chart = %q, want %q", m.Name, m.Chart, want[m.Name])
		}
	}
}

func TestDefaultMetricsCompile(t *testing.T) {
	e := MustDefaultEngine()
	e.Record(&Env{Agent: "default", Provider: "groq", ModelID: "m", Status: 200, LatencyMs: 300, Attempts: 1})
	specs := specByMetric(t, e)
	for _, name := range []string{"requests_total", "request_duration_seconds", "model_request_duration_seconds",
		"request_attempts", "fallbacks_total", "request_errors_total", "provider_success_ratio", "provider_cooldown"} {
		if _, ok := specs[name]; !ok {
			t.Errorf("default metrics lack %q", name)
		}
	}
}
