package selector

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// defaultCardinalityGuard caps distinct label combinations per metric.
const defaultCardinalityGuard = 1000

// MetricDef is the compiled definition of a metric.
type MetricDef struct {
	Name   string
	Type   MetricType
	Help   string
	Unit   string
	Chart  string
	Buckets []float64

	// ValueSelector is the compiled selector for the observed value (counter/gauge/histogram).
	ValueSelector *compiledSelector
	// LabelSelectors maps label name -> compiled selector.
	LabelSelectors map[string]*compiledSelector
	// StateSelectors maps state name -> compiled selector (for stateset).
	StateSelectors map[string]*compiledSelector
}

// Observation is a single metric observation.
type Observation struct {
	Name   string
	Type   MetricType
	Value  float64
	Labels map[string]string
}

// MetricRegistry holds all metrics in memory with thread-safe access.
type MetricRegistry struct {
	mu          sync.RWMutex
	defs        map[string]*MetricDef
	// series stores the current value per metric+label key.
	// For counters: cumulative sum. For gauges: last value. For histograms: bucket counts.
	series      map[string]map[string]float64 // metricName+labelKey -> value
	cardinality int
	dropped     int64
}

// NewMetricRegistry creates a new MetricRegistry with the default cardinality guard.
func NewMetricRegistry() *MetricRegistry {
	return &MetricRegistry{
		defs:        make(map[string]*MetricDef),
		series:      make(map[string]map[string]float64),
		cardinality: defaultCardinalityGuard,
	}
}

// RegisterMetric registers a metric definition.
func (r *MetricRegistry) RegisterMetric(name string, def *MetricDef) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.defs[name]; exists {
		return fmt.Errorf("metric %q already registered", name)
	}
	r.defs[name] = def
	r.series[name] = make(map[string]float64)
	return nil
}

// Observe records an observation for a metric.
func (r *MetricRegistry) Observe(name string, value float64, labels map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	def, ok := r.defs[name]
	if !ok {
		return
	}

	labelKey := labelKey(labels)
	series, ok := r.series[name]
	if !ok {
		series = make(map[string]float64)
		r.series[name] = series
	}

	// Cardinality guard: check if adding a new series would exceed the cap.
	if _, exists := series[labelKey]; !exists {
		if len(series) >= r.cardinality {
			r.dropped++
			return
		}
	}

	switch def.Type {
	case MetricTypeCounter:
		series[labelKey] += value
	case MetricTypeGauge:
		series[labelKey] = value
	case MetricTypeHistogram:
		// For histograms, we store the count per bucket implicitly via the value.
		// The value is the observation; bucket aggregation happens at scrape time.
		series[labelKey] += value
	case MetricTypeStateset:
		series[labelKey] = value
	}
}

// labelKey produces a deterministic sorted key from labels.
func labelKey(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for i, k := range keys {
		if i > 0 {
			sb.WriteString("|")
		}
		sb.WriteString(k)
		sb.WriteString("=")
		sb.WriteString(labels[k])
	}
	return sb.String()
}

// DroppedSeries returns the total number of dropped series due to cardinality guard.
func (r *MetricRegistry) DroppedSeries() int64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.dropped
}

// Scrape returns all current observations for OpenMetrics output.
func (r *MetricRegistry) Scrape() []Observation {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var obs []Observation
	for name, series := range r.series {
		def, ok := r.defs[name]
		if !ok {
			continue
		}
		for labelKey, value := range series {
			labels := parseLabelKey(labelKey)
			obs = append(obs, Observation{
				Name:   name,
				Type:   def.Type,
				Value:  value,
				Labels: labels,
			})
		}
	}
	return obs
}

// parseLabelKey reverses labelKey.
func parseLabelKey(key string) map[string]string {
	labels := make(map[string]string)
	if key == "" {
		return labels
	}
	parts := strings.Split(key, "|")
	for _, part := range parts {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 {
			labels[kv[0]] = kv[1]
		}
	}
	return labels
}

// OpenMetricsWriter writes metrics in OpenMetrics text format.
type OpenMetricsWriter struct{}

// NewOpenMetricsWriter creates a new OpenMetrics text writer.
func NewOpenMetricsWriter() *OpenMetricsWriter {
	return &OpenMetricsWriter{}
}

// Write renders all observations from the registry into OpenMetrics text format.
func (w *OpenMetricsWriter) Write(r *MetricRegistry) string {
	obs := r.Scrape()

	// Group observations by metric name.
	type metricGroup struct {
		def      *MetricDef
		observations []Observation
	}
	groups := make(map[string]*metricGroup)
	var order []string

	for _, o := range obs {
		g, ok := groups[o.Name]
		if !ok {
			def, _ := r.defs[o.Name] // nolint:errcheck
			g = &metricGroup{def: def}
			groups[o.Name] = g
			order = append(order, o.Name)
		}
		g.observations = append(g.observations, o)
	}

	var sb strings.Builder

	for _, name := range order {
		g := groups[name]
		def := g.def

		// HELP line
		if def.Help != "" {
			sb.WriteString("# HELP ")
			sb.WriteString(name)
			sb.WriteString(" ")
			sb.WriteString(escapeString(def.Help))
			sb.WriteString("\n")
		}

		// TYPE line
		sb.WriteString("# TYPE ")
		sb.WriteString(name)
		sb.WriteString(" ")
		sb.WriteString(string(def.Type))
		sb.WriteString("\n")

		// UNIT line
		if def.Unit != "" {
			sb.WriteString("# UNIT ")
			sb.WriteString(name)
			sb.WriteString(" ")
			sb.WriteString(def.Unit)
			sb.WriteString("\n")
		}

		// Observations
		for _, o := range g.observations {
			sb.WriteString(name)
			if len(o.Labels) > 0 {
				sb.WriteString("{")
				keys := make([]string, 0, len(o.Labels))
				for k := range o.Labels {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for i, k := range keys {
					if i > 0 {
						sb.WriteString(",")
					}
					sb.WriteString(k)
					sb.WriteString("=\"")
					sb.WriteString(escapeString(o.Labels[k]))
					sb.WriteString("\"")
				}
				sb.WriteString("}")
			}
			sb.WriteString(" ")
			sb.WriteString(fmt.Sprintf("%g", o.Value))
			sb.WriteString("\n")
		}
	}

	sb.WriteString("# EOF\n")
	return sb.String()
}

// escapeString escapes a string for OpenMetrics output.
func escapeString(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	return s
}

// CompileMetrics compiles all metric configurations into MetricDef instances.
func CompileMetrics(metrics map[string]MetricConfig, engine *SelectorEngine) (map[string]*MetricDef, error) {
	defs := make(map[string]*MetricDef, len(metrics))

	for name, m := range metrics {
		def := &MetricDef{
			Name:   name,
			Type:   m.Type,
			Help:   m.Help,
			Unit:   m.Unit,
			Chart:  m.Chart,
			Buckets: m.Buckets,
		}

		// Compile value selector for counter/gauge/histogram.
		if m.Type == MetricTypeCounter || m.Type == MetricTypeGauge || m.Type == MetricTypeHistogram {
			if len(m.Selectors) == 0 {
				return nil, fmt.Errorf("metrics[%q]: type %q requires at least one value selector", name, m.Type)
			}
			// Use the first selector as the value selector.
			sel := m.Selectors[0]
			exprStr := sel.Expr
			if exprStr == "" {
				return nil, fmt.Errorf("metrics[%q]: value selector has no expression", name)
			}
			comp, err := compileSelector(exprStr, "record", nil)
			if err != nil {
				return nil, fmt.Errorf("metrics[%q] value selector: %w", name, err)
			}
			def.ValueSelector = comp
		}

		// Compile label selectors.
		def.LabelSelectors = make(map[string]*compiledSelector)
		for labelName, selRef := range m.Labels {
			exprStr := selRef.Expr
			if exprStr == "" {
				return nil, fmt.Errorf("metrics[%q] label %q: no expression", name, labelName)
			}
			comp, err := compileSelector(exprStr, "record", nil)
			if err != nil {
				return nil, fmt.Errorf("metrics[%q] label %q: %w", name, labelName, err)
			}
			def.LabelSelectors[labelName] = comp
		}

		// Compile state selectors for stateset.
		if m.Type == MetricTypeStateset {
			def.StateSelectors = make(map[string]*compiledSelector)
			for stateName, selRef := range m.States {
				exprStr := selRef.Expr
				if exprStr == "" {
					return nil, fmt.Errorf("metrics[%q] state %q: no expression", name, stateName)
				}
				comp, err := compileSelector(exprStr, "record", nil)
				if err != nil {
					return nil, fmt.Errorf("metrics[%q] state %q: %w", name, stateName, err)
				}
				def.StateSelectors[stateName] = comp
			}
		}

		defs[name] = def
	}

	return defs, nil
}
