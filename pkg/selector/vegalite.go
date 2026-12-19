package selector

import (
	"math"
	"strconv"
	"strings"
)

// vegaLiteSchema is the schema URL of every spec Specs returns.
const vegaLiteSchema = "https://vega.github.io/schema/vega-lite/v5.json"

// fmtFloat formats a float for labels and JSON strings (+Inf for the last
// histogram bucket).
func fmtFloat(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// seriesLabel names one series by its label values: `agent=default, status=200`.
func seriesLabel(m *metric, labels []string) string {
	if len(m.labelNames) == 0 {
		return "all"
	}
	parts := make([]string, len(m.labelNames))
	for i, n := range m.labelNames {
		parts[i] = n + "=" + labels[i]
	}
	return strings.Join(parts, ", ")
}

// quantile estimates the q-quantile of a histogram series by linear
// interpolation inside the bucket that holds it. The +Inf bucket clamps to
// the last finite bound.
func quantile(m *metric, sr seriesSnap, q float64) float64 {
	if sr.n == 0 || len(m.buckets) == 0 {
		return 0
	}
	last := m.buckets[len(m.buckets)-1]
	target := q * float64(sr.n)
	var cum float64
	for i, c := range sr.counts {
		prev := cum
		cum += float64(c)
		if c == 0 || cum < target {
			continue
		}
		if i >= len(m.buckets) {
			return last
		}
		lo := 0.0
		if i > 0 {
			lo = m.buckets[i-1]
		}
		return lo + (m.buckets[i]-lo)*(target-prev)/float64(c)
	}
	return last
}

// Specs renders every metric as a Vega-Lite (v5) spec with its current data
// inlined, drawn as the chart its `chart:` hint names (line, bar, heatmap or
// band; a metric without a hint gets a default for its type). There is no time
// axis: the router keeps current totals, not history, so a "line" connects the
// series of one snapshot. gauges and statesets are evaluated at call time
// against scrape (see ProviderEnvs).
func (e *Engine) Specs(scrape []Env) []map[string]any {
	out := []map[string]any{}
	for _, fs := range e.snapshot(scrape) {
		out = append(out, buildSpec(fs))
	}
	return out
}

func buildSpec(fs familySnap) map[string]any {
	m := fs.m
	chart := m.chart
	if chart == "" {
		chart = defaultChart(m.typ)
	}
	title := m.name
	if m.unit != "" {
		title += " (" + m.unit + ")"
	}
	spec := map[string]any{
		"$schema":  vegaLiteSchema,
		"title":    title,
		"width":    520,
		"height":   220,
		"usermeta": map[string]any{"metric": m.name, "type": string(m.typ), "chart": chart},
	}
	if m.help != "" {
		spec["description"] = m.help
	}
	valueTitle := m.unit
	if valueTitle == "" {
		valueTitle = "value"
	}
	series := func() map[string]any { return map[string]any{"field": "series", "type": "nominal", "title": nil} }

	switch m.typ {
	case MetricTypeCounter, MetricTypeGauge:
		rows := []map[string]any{}
		for _, sr := range fs.series {
			rows = append(rows, map[string]any{"series": seriesLabel(m, sr.labels), "metric": m.name, "value": sr.value})
		}
		spec["data"] = map[string]any{"values": rows}
		value := map[string]any{"field": "value", "type": "quantitative", "title": valueTitle}
		switch chart {
		case "line":
			spec["mark"] = map[string]any{"type": "line", "point": true}
			spec["encoding"] = map[string]any{"x": map[string]any{"field": "series", "type": "ordinal", "title": nil}, "y": value}
		case "heatmap":
			spec["mark"] = "rect"
			spec["encoding"] = map[string]any{
				"x":     series(),
				"y":     map[string]any{"field": "metric", "type": "nominal", "title": nil},
				"color": value,
			}
		default: // bar, and band (a single value has no range)
			spec["mark"] = "bar"
			spec["encoding"] = map[string]any{"x": series(), "y": value}
		}

	case MetricTypeHistogram:
		order := make([]string, 0, len(m.buckets)+1)
		for _, b := range m.buckets {
			order = append(order, "≤"+fmtFloat(b))
		}
		order = append(order, "+Inf")
		le := map[string]any{"field": "le", "type": "ordinal", "sort": order, "title": valueTitle}
		count := map[string]any{"field": "count", "type": "quantitative", "title": "answers"}

		if chart == "band" {
			rows := []map[string]any{}
			for _, sr := range fs.series {
				rows = append(rows, map[string]any{
					"series": seriesLabel(m, sr.labels),
					"p10":    quantile(m, sr, 0.10),
					"p50":    quantile(m, sr, 0.50),
					"p90":    quantile(m, sr, 0.90),
				})
			}
			spec["data"] = map[string]any{"values": rows}
			y := map[string]any{"field": "series", "type": "nominal", "title": nil}
			spec["layer"] = []map[string]any{
				{
					"mark": map[string]any{"type": "bar", "height": 12, "opacity": 0.45},
					"encoding": map[string]any{
						"x":  map[string]any{"field": "p10", "type": "quantitative", "title": valueTitle + " (p10 – p90, tick = median)"},
						"x2": map[string]any{"field": "p90"},
						"y":  y,
					},
				},
				{
					"mark": map[string]any{"type": "tick", "thickness": 3, "size": 18},
					"encoding": map[string]any{
						"x": map[string]any{"field": "p50", "type": "quantitative"},
						"y": y,
					},
				},
			}
			break
		}

		rows := []map[string]any{}
		for _, sr := range fs.series {
			label := seriesLabel(m, sr.labels)
			for i, c := range sr.counts {
				rows = append(rows, map[string]any{"series": label, "le": order[i], "count": c})
			}
		}
		spec["data"] = map[string]any{"values": rows}
		switch chart {
		case "heatmap":
			spec["mark"] = "rect"
			spec["encoding"] = map[string]any{"x": le, "y": series(), "color": count}
		case "line":
			spec["mark"] = map[string]any{"type": "line", "point": true}
			spec["encoding"] = map[string]any{"x": le, "y": count, "color": series()}
		default: // bar
			spec["mark"] = "bar"
			spec["encoding"] = map[string]any{"x": le, "y": count, "color": series()}
		}

	case MetricTypeStateset:
		rows := []map[string]any{}
		for _, sr := range fs.series {
			label := seriesLabel(m, sr.labels)
			for j, sn := range m.stateNames {
				v := 0
				if sr.states[j] {
					v = 1
				}
				rows = append(rows, map[string]any{"series": label, "state": sn, "value": v})
			}
		}
		spec["data"] = map[string]any{"values": rows}
		if chart == "bar" {
			spec["mark"] = "bar"
			spec["encoding"] = map[string]any{
				"x":     series(),
				"y":     map[string]any{"field": "value", "type": "quantitative", "title": "on"},
				"color": map[string]any{"field": "state", "type": "nominal"},
			}
		} else { // heatmap, line, band: a grid of states
			spec["mark"] = "rect"
			spec["encoding"] = map[string]any{
				"x":     map[string]any{"field": "state", "type": "nominal", "title": nil},
				"y":     series(),
				"color": map[string]any{"field": "value", "type": "ordinal", "scale": map[string]any{"domain": []int{0, 1}}, "title": "on"},
			}
		}
	}
	return spec
}
