package selector

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// defaultCardinalityGuard caps distinct label combinations per metric.
const defaultCardinalityGuard = 1000

var (
	metricNameRe = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelNameRe  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// unboundedLabelFields are Env fields whose values are free text or
// continuous numbers. A label that is one of them would create a series per
// distinct value, so metrics reject it at compile time. Bucket the value with
// an expression instead, e.g. `LatencyMs > 2000 ? "slow" : "fast"`.
var unboundedLabelFields = map[string]bool{
	"Model": true, "Meta": true,
	"PromptTokens": true, "MaxTokens": true, "CompletionTokens": true,
	"LatencyMs": true, "TTFTMs": true,
	"Context": true, "ParamsB": true, "SuccessRate": true, "RateHeadroom": true,
}

// metric is a compiled metric definition plus its in-memory series.
type metric struct {
	name   string // as configured
	family string // name used in output (same as name)
	typ    MetricType
	help   string
	unit   string
	chart  string
	ctx    string // ctxRecord (counter, histogram) or ctxScrape (gauge, stateset)
	limit  int    // cardinality cap

	buckets    []float64
	sels       []*compiledSelector // filters and value
	labelNames []string            // sorted
	labelSels  []*compiledSelector // aligned with labelNames
	stateNames []string            // sorted (stateset)
	stateSels  []*compiledSelector // aligned with stateNames
	fields     map[string]bool     // every Env field the metric reads

	// store holds the series of counters and histograms. Gauges and
	// statesets keep nothing: they are computed at scrape time.
	store *store
}

// store is the in-memory series of one metric behind its own mutex.
type store struct {
	mu     sync.Mutex
	series map[string]*series
}

func newStore() *store { return &store{series: map[string]*series{}} }

// series is one label combination of a counter or histogram.
type series struct {
	labels []string // aligned with metric.labelNames; never modified
	value  float64  // counter
	counts []uint64 // histogram, per bucket (not cumulative); last = +Inf
	sum    float64
	n      uint64
}

// buildMetrics compiles the metrics: block. Series of a metric whose shape
// did not change carry over from prev.
func (e *Engine) buildMetrics(cfgs map[string]MetricConfig, c *compiler, prev *state) ([]*metric, error) {
	out := make([]*metric, 0, len(cfgs))
	for _, name := range sortedKeys(cfgs) {
		m, err := e.buildMetric(name, cfgs[name], c)
		if err != nil {
			return nil, err
		}
		if prev != nil {
			for _, pm := range prev.metrics {
				if pm.name == name && sameShape(pm, m) {
					m.store = pm.store
				}
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// sameShape reports whether two definitions can share series.
func sameShape(a, b *metric) bool {
	if a.typ != b.typ || len(a.labelNames) != len(b.labelNames) || len(a.buckets) != len(b.buckets) {
		return false
	}
	for i := range a.labelNames {
		if a.labelNames[i] != b.labelNames[i] {
			return false
		}
	}
	for i := range a.buckets {
		if a.buckets[i] != b.buckets[i] {
			return false
		}
	}
	return true
}

func (e *Engine) buildMetric(name string, mc MetricConfig, c *compiler) (*metric, error) {
	if !metricNameRe.MatchString(name) {
		return nil, fmt.Errorf("metrics[%q]: not a valid metric name", name)
	}
	switch mc.Type {
	case MetricTypeCounter, MetricTypeGauge, MetricTypeHistogram, MetricTypeStateset:
	default:
		return nil, fmt.Errorf("metrics[%q]: unknown type %q (counter, gauge, histogram or stateset)", name, mc.Type)
	}
	family := name
	switch mc.Chart {
	case "", "line", "bar", "heatmap", "band":
	default:
		return nil, fmt.Errorf("metrics[%q]: chart must be line, bar, heatmap or band, got %q", name, mc.Chart)
	}
	if mc.Type == MetricTypeHistogram {
		if len(mc.Buckets) == 0 {
			return nil, fmt.Errorf("metrics[%q]: histogram requires buckets", name)
		}
		for i, b := range mc.Buckets {
			if math.IsNaN(b) || math.IsInf(b, 0) || (i > 0 && b <= mc.Buckets[i-1]) {
				return nil, fmt.Errorf("metrics[%q]: buckets must be finite and strictly increasing", name)
			}
		}
	} else if len(mc.Buckets) > 0 {
		return nil, fmt.Errorf("metrics[%q]: buckets only apply to histograms", name)
	}
	if mc.Type == MetricTypeStateset {
		if len(mc.States) == 0 {
			return nil, fmt.Errorf("metrics[%q]: stateset requires states", name)
		}
	} else if len(mc.States) > 0 {
		return nil, fmt.Errorf("metrics[%q]: states only apply to statesets", name)
	}
	if (mc.Type == MetricTypeHistogram || mc.Type == MetricTypeGauge) && len(mc.Selectors) == 0 {
		return nil, fmt.Errorf("metrics[%q]: %s requires a selector that yields the value", name, mc.Type)
	}

	m := &metric{
		name: name, family: family, typ: mc.Type, help: mc.Help, unit: mc.Unit, chart: mc.Chart,
		ctx: ctxRecord, limit: e.opts.cardinality, buckets: mc.Buckets,
		fields: map[string]bool{}, store: newStore(),
	}
	if mc.Type == MetricTypeGauge || mc.Type == MetricTypeStateset {
		m.ctx = ctxScrape
	}
	addFields := func(s *compiledSelector) {
		for f := range s.fields {
			m.fields[f] = true
		}
	}

	for i, ref := range mc.Selectors {
		sel, err := c.ref(ref, m.ctx)
		if err != nil {
			return nil, fmt.Errorf("metrics[%q] selector #%d (%s context): %w", name, i+1, m.ctx, err)
		}
		m.sels = append(m.sels, sel)
		addFields(sel)
	}

	for _, ln := range sortedKeys(mc.Labels) {
		if !labelNameRe.MatchString(ln) || strings.HasPrefix(ln, "__") {
			return nil, fmt.Errorf("metrics[%q] label %q: not a valid label name", name, ln)
		}
		sel, err := c.ref(mc.Labels[ln], m.ctx)
		if err != nil {
			return nil, fmt.Errorf("metrics[%q] label %q (%s context): %w", name, ln, m.ctx, err)
		}
		if unboundedLabelFields[sel.rootIdent] {
			return nil, fmt.Errorf("metrics[%q] label %q: %s is free text or unbounded and would create a series per value; "+
				"bucket it, e.g. an expression that returns a few fixed strings", name, ln, sel.rootIdent)
		}
		m.labelNames = append(m.labelNames, ln)
		m.labelSels = append(m.labelSels, sel)
		addFields(sel)
	}

	for _, sn := range sortedKeys(mc.States) {
		sel, err := c.ref(mc.States[sn], m.ctx)
		if err != nil {
			return nil, fmt.Errorf("metrics[%q] state %q (%s context): %w", name, sn, m.ctx, err)
		}
		m.stateNames = append(m.stateNames, sn)
		m.stateSels = append(m.stateSels, sel)
		addFields(sel)
	}
	return m, nil
}

// Record feeds one finished request to every counter and histogram. Selectors
// run in the record context: a false selector skips the request, numbers add
// up to the observed value (a counter without a number counts 1).
func (e *Engine) Record(env *Env) {
	for _, m := range e.st.Load().metrics {
		if m.ctx == ctxRecord {
			m.record(env, &e.dropped)
		}
	}
}

// RecordUses reports whether any counter or histogram reads the Env field, so
// the caller can skip computing fields nobody uses.
func (e *Engine) RecordUses(field string) bool {
	for _, m := range e.st.Load().metrics {
		if m.ctx == ctxRecord && m.fields[field] {
			return true
		}
	}
	return false
}

// DroppedSeries returns how many observations the cardinality guard dropped.
func (e *Engine) DroppedSeries() int64 { return e.dropped.Load() }

func (m *metric) record(env *Env, dropped *atomic.Int64) {
	score, numeric, kept := evaluateBatch(env, m.sels)
	if !kept {
		return
	}
	val := 1.0
	if numeric {
		val = score
	}
	switch m.typ {
	case MetricTypeCounter:
		if val < 0 || math.IsInf(val, 0) {
			return // counters only go up
		}
	case MetricTypeHistogram:
		if !numeric || math.IsInf(val, 0) {
			return
		}
	}
	var buf [8]string
	labels := buf[:0]
	for _, ls := range m.labelSels {
		labels = append(labels, ls.label(env))
	}
	m.store.observe(m, strings.Join(labels, "\xff"), labels, val, dropped)
}

func (s *store) observe(m *metric, key string, labels []string, val float64, dropped *atomic.Int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sr := s.series[key]
	if sr == nil {
		if len(s.series) >= m.limit {
			dropped.Add(1)
			return
		}
		sr = &series{labels: append([]string(nil), labels...)}
		if m.typ == MetricTypeHistogram {
			sr.counts = make([]uint64, len(m.buckets)+1)
		}
		s.series[key] = sr
	}
	switch m.typ {
	case MetricTypeCounter:
		sr.value += val
	case MetricTypeHistogram:
		// First bucket whose upper bound is >= val (le semantics); past the
		// last bound it is the +Inf bucket.
		sr.counts[sort.SearchFloat64s(m.buckets, val)]++
		sr.sum += val
		sr.n++
	}
}

// ProviderEnvs builds the scrape-context subjects: one Env per provider.
func (e *Engine) ProviderEnvs(providers []string) []Env {
	out := make([]Env, len(providers))
	for i, p := range providers {
		out[i] = Env{
			Provider:       p,
			SuccessRate:    e.opts.successRate(p),
			RateHeadroom:   e.opts.rateHeadroom(p),
			CooldownActive: e.opts.cooldown(p),
		}
	}
	return out
}

// seriesSnap is a copy of one series, safe to read without a lock.
type seriesSnap struct {
	labels []string
	value  float64
	counts []uint64
	sum    float64
	n      uint64
	states []bool
}

type familySnap struct {
	m      *metric
	series []seriesSnap
}

// snapshot copies the recorded series and evaluates gauges and statesets
// against the scrape subjects. Families come out sorted by metric name.
func (e *Engine) snapshot(scrape []Env) []familySnap {
	st := e.st.Load()
	out := make([]familySnap, 0, len(st.metrics))
	for _, m := range st.metrics {
		fs := familySnap{m: m}
		if m.ctx == ctxRecord {
			m.store.mu.Lock()
			for _, k := range sortedKeys(m.store.series) {
				sr := m.store.series[k]
				fs.series = append(fs.series, seriesSnap{
					labels: sr.labels, value: sr.value, sum: sr.sum, n: sr.n,
					counts: append([]uint64(nil), sr.counts...),
				})
			}
			m.store.mu.Unlock()
		} else {
			for i := range scrape {
				env := &scrape[i]
				score, numeric, kept := evaluateBatch(env, m.sels)
				if !kept {
					continue
				}
				if len(fs.series) >= m.limit {
					e.dropped.Add(1)
					continue
				}
				labels := make([]string, len(m.labelSels))
				for j, ls := range m.labelSels {
					labels[j] = ls.label(env)
				}
				sn := seriesSnap{labels: labels}
				if m.typ == MetricTypeGauge {
					sn.value = 1
					if numeric {
						sn.value = score
					}
				} else {
					sn.states = make([]bool, len(m.stateSels))
					for j, ss := range m.stateSels {
						sn.states[j] = ss.truth(env)
					}
				}
				fs.series = append(fs.series, sn)
			}
		}
		out = append(out, fs)
	}
	return out
}

// Stats is the /stats JSON document: the same metrics as /metrics, shaped for
// a dashboard, each with a chart hint.
type Stats struct {
	Metrics       []StatsMetric `json:"metrics"`
	DroppedSeries int64         `json:"dropped_series"`
}

// StatsMetric is one metric of Stats. Chart is line, bar, heatmap or band.
type StatsMetric struct {
	Name   string        `json:"name"`
	Type   string        `json:"type"`
	Help   string        `json:"help,omitempty"`
	Unit   string        `json:"unit,omitempty"`
	Chart  string        `json:"chart"`
	Series []StatsSeries `json:"series"`
}

// StatsSeries is one label combination. Counters and gauges fill Value,
// histograms Count, Sum and Buckets (cumulative), statesets States.
type StatsSeries struct {
	Labels  map[string]string `json:"labels,omitempty"`
	Value   *float64          `json:"value,omitempty"`
	Count   *uint64           `json:"count,omitempty"`
	Sum     *float64          `json:"sum,omitempty"`
	Buckets []StatsBucket     `json:"buckets,omitempty"`
	States  map[string]bool   `json:"states,omitempty"`
}

// StatsBucket is one cumulative histogram bucket.
type StatsBucket struct {
	Le    string `json:"le"`
	Count uint64 `json:"count"`
}

// defaultChart is the chart hint of a metric that sets none.
func defaultChart(t MetricType) string {
	switch t {
	case MetricTypeHistogram:
		return "band"
	case MetricTypeStateset:
		return "heatmap"
	case MetricTypeGauge:
		return "bar"
	}
	return "line"
}

// Stats renders the current metrics for the /stats endpoint.
func (e *Engine) Stats(scrape []Env) Stats {
	out := Stats{Metrics: []StatsMetric{}, DroppedSeries: e.dropped.Load()}
	for _, fs := range e.snapshot(scrape) {
		m := fs.m
		chart := m.chart
		if chart == "" {
			chart = defaultChart(m.typ)
		}
		sm := StatsMetric{Name: m.family, Type: string(m.typ), Help: m.help, Unit: m.unit, Chart: chart, Series: []StatsSeries{}}
		for _, sr := range fs.series {
			ss := StatsSeries{}
			if len(m.labelNames) > 0 {
				ss.Labels = make(map[string]string, len(m.labelNames))
				for i, n := range m.labelNames {
					ss.Labels[n] = sr.labels[i]
				}
			}
			switch m.typ {
			case MetricTypeCounter, MetricTypeGauge:
				v := sr.value
				ss.Value = &v
			case MetricTypeHistogram:
				n, sum := sr.n, sr.sum
				ss.Count, ss.Sum = &n, &sum
				var cum uint64
				for i, ub := range m.buckets {
					cum += sr.counts[i]
					ss.Buckets = append(ss.Buckets, StatsBucket{Le: fmtFloat(ub), Count: cum})
				}
				cum += sr.counts[len(m.buckets)]
				ss.Buckets = append(ss.Buckets, StatsBucket{Le: "+Inf", Count: cum})
			case MetricTypeStateset:
				ss.States = make(map[string]bool, len(m.stateNames))
				for j, sn := range m.stateNames {
					ss.States[sn] = sr.states[j]
				}
			}
			sm.Series = append(sm.Series, ss)
		}
		out.Metrics = append(out.Metrics, sm)
	}
	return out
}
