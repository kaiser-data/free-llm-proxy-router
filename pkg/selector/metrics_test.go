package selector

import (
	"encoding/json"
	"strings"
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

func render(t *testing.T, e *Engine, om bool) string {
	t.Helper()
	var sb strings.Builder
	if err := e.WriteMetrics(&sb, om, e.ProviderEnvs([]string{"groq"})); err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

func TestOpenMetricsGolden(t *testing.T) {
	e := mustCompile(t, metricsYAML)
	recordFixture(e)
	want := `# HELP latency_seconds Latency.
# TYPE latency_seconds histogram
# UNIT latency_seconds seconds
latency_seconds_bucket{le="0.5"} 1
latency_seconds_bucket{le="1"} 2
latency_seconds_bucket{le="+Inf"} 3
latency_seconds_count 3
latency_seconds_sum 3.5
# TYPE provider_up stateset
provider_up{provider="groq",provider_up="cooling"} 0
provider_up{provider="groq",provider_up="up"} 1
# HELP requests Requests.
# TYPE requests counter
requests_total{agent="default",status="200"} 2
requests_total{agent="x",status="500"} 1
# TYPE success_ratio gauge
# UNIT success_ratio ratio
success_ratio{provider="groq"} 1
# HELP metrics_dropped_series Observations dropped by the label cardinality guard.
# TYPE metrics_dropped_series counter
metrics_dropped_series_total 0
# EOF
`
	if got := render(t, e, true); got != want {
		t.Errorf("OpenMetrics output differs.\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestPrometheusFormat(t *testing.T) {
	e := mustCompile(t, metricsYAML)
	recordFixture(e)
	got := render(t, e, false)
	for _, must := range []string{
		"# TYPE requests_total counter\n", "requests_total{agent=\"default\",status=\"200\"} 2\n",
		"# TYPE provider_up gauge\n", "metrics_dropped_series_total 0\n",
	} {
		if !strings.Contains(got, must) {
			t.Errorf("missing %q in:\n%s", must, got)
		}
	}
	if strings.Contains(got, "# EOF") || strings.Contains(got, "# UNIT") {
		t.Errorf("Prometheus text must not carry OpenMetrics-only lines:\n%s", got)
	}
}

func TestNegotiateOpenMetrics(t *testing.T) {
	cases := map[string]bool{
		"":                             false,
		"text/plain":                   false,
		"*/*":                          false,
		"application/openmetrics-text": true,
		"application/openmetrics-text; version=1.0.0; q=0.9,text/plain;q=0.5": true,
		"text/plain, application/openmetrics-text;version=1.0.0":              true,
	}
	for accept, want := range cases {
		if got := NegotiateOpenMetrics(accept); got != want {
			t.Errorf("NegotiateOpenMetrics(%q) = %v, want %v", accept, got, want)
		}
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
	out := render(t, e, true)
	if !strings.Contains(out, "metrics_dropped_series_total 2\n") {
		t.Errorf("dropped counter missing:\n%s", out)
	}
	if !strings.Contains(out, `by_provider_total{provider="a"} 2`) || strings.Contains(out, `provider="c"`) {
		t.Errorf("guard kept the wrong series:\n%s", out)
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
	if out := render(t, e, true); !strings.Contains(out, "errors_total 1\n") {
		t.Errorf("only the 503 should count:\n%s", out)
	}
}

func TestReloadKeepsSeriesOfUnchangedMetrics(t *testing.T) {
	e := mustCompile(t, metricsYAML)
	recordFixture(e)
	cfg, _ := ParseConfig([]byte(metricsYAML))
	if err := e.Reload(cfg); err != nil {
		t.Fatal(err)
	}
	if out := render(t, e, true); !strings.Contains(out, `requests_total{agent="default",status="200"} 2`) {
		t.Errorf("series lost on reload:\n%s", out)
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
	want := map[string]string{"latency_seconds": "band", "provider_up": "heatmap", "requests": "line", "success_ratio": "bar"}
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
	e.Record(&Env{Agent: "default", Provider: "groq", Status: 200, LatencyMs: 300})
	out := render(t, e, true)
	for _, must := range []string{"requests_total{", "request_duration_seconds_bucket{", "provider_cooldown{", "# EOF\n"} {
		if !strings.Contains(out, must) {
			t.Errorf("default /metrics lacks %q:\n%s", must, out)
		}
	}
}
