package selector

import (
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/vm"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
)

// Evaluation contexts. A selector is compiled for one context and may only
// read the Env fields valid there (see contextFields).
const (
	ctxSelect = "select" // agents: rank candidate models
	ctxRecord = "record" // metrics: counters and histograms, once per finished request
	ctxScrape = "scrape" // metrics: gauges and statesets, once per provider per scrape
)

// Unknown policies: what a selector does when it cannot decide (the
// expression fails or yields nil, typically a missing Meta key).
const (
	unknownKeep = "keep"
	unknownDrop = "drop"
)

// options configures an Engine.
type options struct {
	successRate  func(provider string) float64
	rateHeadroom func(provider string) float64
	cooldown     func(provider string) bool
	fanOut       int
	cardinality  int
}

// Option configures an Engine.
type Option func(*options)

// WithSuccessRate supplies the provider success rate (0..1) behind Env.SuccessRate.
func WithSuccessRate(f func(provider string) float64) Option {
	return func(o *options) { o.successRate = f }
}

// WithRateHeadroom supplies the remaining rate allowance (0..1) behind Env.RateHeadroom.
func WithRateHeadroom(f func(provider string) float64) Option {
	return func(o *options) { o.rateHeadroom = f }
}

// WithCooldown supplies Env.CooldownActive for scrape-time selectors.
func WithCooldown(f func(provider string) bool) Option {
	return func(o *options) { o.cooldown = f }
}

// WithParallelFanOut sets how many providers the built-in "parallel" agent keeps.
func WithParallelFanOut(n int) Option {
	return func(o *options) {
		if n > 0 {
			o.fanOut = n
		}
	}
}

// WithCardinalityLimit caps the distinct label combinations per metric.
func WithCardinalityLimit(n int) Option {
	return func(o *options) {
		if n > 0 {
			o.cardinality = n
		}
	}
}

func defaultOptions() options {
	return options{
		successRate:  func(string) float64 { return 1.0 },
		rateHeadroom: func(string) float64 { return 1.0 },
		cooldown:     func(string) bool { return false },
		fanOut:       3,
		cardinality:  defaultCardinalityGuard,
	}
}

// Engine is the selector engine built on github.com/expr-lang/expr. Agents
// rank models with it and metrics are defined with it. Compiled state is
// swapped atomically on Reload, so requests never see a half-built config.
type Engine struct {
	opts    options
	st      atomic.Pointer[state]
	base    atomic.Pointer[catalogBase] // see memo.go
	dropped atomic.Int64                // series dropped by the cardinality guard
}

// state is one immutable compiled configuration.
type state struct {
	agents   map[string]*agent
	metrics  []*metric // sorted by name
	warnings []string
}

// agent is a compiled agent: an ordered selector list plus routing options.
type agent struct {
	name         string
	sels         []*compiledSelector
	parallel     int
	orNative     bool
	maxTokensCap int

	// What the selectors read, so ranking fetches only what is needed.
	needCaps, needFamily, needSuccess, needHeadroom, needTools bool
	reads                                                      map[string]bool

	memo atomic.Pointer[memo] // the last ranking of the catalog
}

// AgentInfo describes an agent to the proxy.
type AgentInfo struct {
	Name                     string
	Parallel                 int
	OpenRouterNativeFallback bool
	MaxTokensCap             int
}

// Compile builds an Engine from cfg. It validates and compiles every block
// entry, agent and metric once, and fails with an error that names the block
// entry, agent or metric and the selector at fault: unknown references, bad
// expressions, fields outside the selector's context, a missing default
// agent, unknown metric type, histogram without buckets.
func Compile(cfg *Config, opts ...Option) (*Engine, error) {
	e := &Engine{opts: defaultOptions()}
	for _, o := range opts {
		o(&e.opts)
	}
	st, err := e.build(cfg, nil)
	if err != nil {
		return nil, err
	}
	e.st.Store(st)
	return e, nil
}

// Reload compiles cfg and swaps it in atomically. On error the previous
// configuration stays in force. Metric series carry over for metrics whose
// shape (type, labels, buckets) did not change.
func (e *Engine) Reload(cfg *Config) error {
	st, err := e.build(cfg, e.st.Load())
	if err != nil {
		return err
	}
	e.st.Store(st)
	e.warm()
	return nil
}

// Warnings lists non-fatal findings of the current config, such as block
// entries that no agent or metric references.
func (e *Engine) Warnings() []string {
	return append([]string(nil), e.st.Load().warnings...)
}

// Has reports whether name is an agent (configured or built-in preset).
func (e *Engine) Has(name string) bool {
	_, ok := e.st.Load().agents[name]
	return ok
}

// AgentNames returns every routable agent name, sorted.
func (e *Engine) AgentNames() []string {
	st := e.st.Load()
	names := make([]string, 0, len(st.agents))
	for n := range st.agents {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Agent returns the options of the named agent, falling back to "default".
func (e *Engine) Agent(name string) AgentInfo {
	a := e.st.Load().pick(name)
	return AgentInfo{Name: a.name, Parallel: a.parallel, OpenRouterNativeFallback: a.orNative, MaxTokensCap: a.maxTokensCap}
}

// pick returns the agent called name, or the default agent.
func (st *state) pick(name string) *agent {
	if a, ok := st.agents[name]; ok {
		return a
	}
	return st.agents["default"]
}

// build compiles cfg into a new state.
func (e *Engine) build(cfg *Config, prev *state) (*state, error) {
	if cfg == nil {
		return nil, errors.New("selector: nil config")
	}
	c := &compiler{
		block: BuiltinPresets(),
		user:  map[string]bool{},
		cache: map[string]*compiledSelector{},
		used:  map[string]bool{},
	}

	for name, entry := range cfg.presets {
		c.block[name] = entry
	}

	// 1. The selectors block: user entries override built-in presets. Every
	//    entry must at least be a valid expression.
	for name, entry := range cfg.Selectors {
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("selectors: entry with an empty name")
		}
		c.block[name] = entry
		c.user[name] = true
	}
	for _, name := range sortedKeys(c.block) {
		entry := c.block[name]
		if err := checkUnknownPolicy(entry.Unknown); err != nil {
			return nil, fmt.Errorf("selectors[%q]: %w", name, err)
		}
		if _, err := compileSelector(name, entry.Expr, "", entry.Unknown); err != nil {
			return nil, fmt.Errorf("selectors[%q]: %w", name, err)
		}
	}

	st := &state{agents: map[string]*agent{}}

	// 2. Agents.
	if _, ok := cfg.Agents["default"]; !ok {
		return nil, errors.New(`agents: missing required agent "default"`)
	}
	for _, name := range sortedKeys(cfg.Agents) {
		ac := cfg.Agents[name]
		if ac.Parallel < 0 {
			return nil, fmt.Errorf("agents[%q]: parallel must not be negative", name)
		}
		if ac.MaxTokensCap < 0 {
			return nil, fmt.Errorf("agents[%q]: max_tokens_cap must not be negative", name)
		}
		ag := &agent{name: name, parallel: ac.Parallel, orNative: ac.OpenRouterNativeFallback, maxTokensCap: ac.MaxTokensCap}
		for i, ref := range ac.Selectors {
			sel, err := c.ref(ref, ctxSelect)
			if err != nil {
				return nil, fmt.Errorf("agents[%q] selector #%d: %w", name, i+1, err)
			}
			ag.sels = append(ag.sels, sel)
		}
		ag.finish()
		st.agents[name] = ag
	}

	// 3. Metrics.
	metrics, err := e.buildMetrics(cfg.Metrics, c, prev)
	if err != nil {
		return nil, err
	}
	st.metrics = metrics

	// 4. Block entries nobody references (before implicit agents are added).
	for _, name := range sortedKeys(c.user) {
		if !c.used[name] {
			st.warnings = append(st.warnings, fmt.Sprintf("selectors[%q] is referenced by no agent or metric", name))
		}
	}

	// 5. Every block entry that works as a ranking selector is also routable
	//    by name (model: "speed"), unless an agent of that name exists.
	for _, name := range sortedKeys(c.block) {
		if _, ok := st.agents[name]; ok {
			continue
		}
		sel, err := c.ref(SelectorRef{Name: name}, ctxSelect)
		if err != nil {
			continue // e.g. reads record-only fields: usable by metrics only
		}
		ag := &agent{name: name, sels: []*compiledSelector{sel}}
		if name == "parallel" {
			ag.parallel = e.opts.fanOut
		}
		ag.finish()
		st.agents[name] = ag
	}

	for _, w := range st.warnings {
		log.Printf("selector: warning: %s", w)
	}
	return st, nil
}

// finish derives what the agent's selectors read.
func (a *agent) finish() {
	a.reads = map[string]bool{}
	for _, s := range a.sels {
		for f := range s.fields {
			a.reads[f] = true
		}
		a.needCaps = a.needCaps || s.fields["Caps"]
		a.needFamily = a.needFamily || s.fields["Family"]
		a.needSuccess = a.needSuccess || s.fields["SuccessRate"]
		a.needHeadroom = a.needHeadroom || s.fields["RateHeadroom"]
		a.needTools = a.needTools || s.fields["ToolsSupported"]
	}
}

// compiler resolves selector references and caches what it compiled.
type compiler struct {
	block map[string]SelectorEntry // presets + user entries
	user  map[string]bool          // names the user defined
	cache map[string]*compiledSelector
	used  map[string]bool // block names referenced by an agent or metric
}

// ref compiles one selector reference for a context. A string that names a
// block entry is a reference; any other string is read as an expression, so
// metrics can write `agent: Agent`.
func (c *compiler) ref(r SelectorRef, ctx string) (*compiledSelector, error) {
	if err := checkUnknownPolicy(r.Unknown); err != nil {
		return nil, err
	}
	if r.IsInline() {
		name := r.Name
		if name == "" {
			name = "inline"
		}
		return compileSelector(name, r.Expr, ctx, r.Unknown)
	}
	if r.Name == "" {
		return nil, errors.New("selector reference has neither a name nor an expr")
	}
	if entry, ok := c.block[r.Name]; ok {
		c.used[r.Name] = true
		unknown := entry.Unknown
		if r.Unknown != "" {
			unknown = r.Unknown
		}
		key := r.Name + "\x00" + ctx + "\x00" + unknown
		if s, ok := c.cache[key]; ok {
			return s, nil
		}
		s, err := compileSelector(r.Name, entry.Expr, ctx, unknown)
		if err != nil {
			return nil, fmt.Errorf("selector %q: %w", r.Name, err)
		}
		c.cache[key] = s
		return s, nil
	}
	s, err := compileSelector(r.Name, r.Name, ctx, r.Unknown)
	if err != nil {
		return nil, fmt.Errorf("%q is neither a selector in the selectors block nor a valid expression (%v)", r.Name, err)
	}
	return s, nil
}

func checkUnknownPolicy(u string) error {
	switch u {
	case "", unknownKeep, unknownDrop:
		return nil
	}
	return fmt.Errorf("unknown must be keep or drop, got %q", u)
}

// compiledSelector holds a compiled expr program plus its context and policy.
type compiledSelector struct {
	name    string
	exprStr string
	context string
	unknown string // keep | drop
	program *vm.Program
	// fields is the set of Env fields the expression reads.
	fields map[string]bool
	// rootIdent is the Env field the whole expression is, when it is one
	// (`Model`, `Meta.key`); used to reject unbounded label sources.
	rootIdent string
}

// vmPool reuses VMs across evaluations.
var vmPool = sync.Pool{New: func() any { return new(vm.VM) }}

// run evaluates the selector against env.
func (c *compiledSelector) run(env *Env) (any, error) {
	m := vmPool.Get().(*vm.VM)
	out, err := m.Run(c.program, env)
	vmPool.Put(m)
	return out, err
}

// identVisitor collects identifier names from an expr AST.
type identVisitor struct{ names map[string]bool }

func (v *identVisitor) Visit(node *ast.Node) {
	if id, ok := (*node).(*ast.IdentifierNode); ok {
		v.names[id.Value] = true
	}
}

// rootIdentOf returns the Env field an expression consists of, or "".
func rootIdentOf(n ast.Node) string {
	switch v := n.(type) {
	case *ast.IdentifierNode:
		return v.Value
	case *ast.MemberNode:
		return rootIdentOf(v.Node)
	}
	return ""
}

// compileSelector compiles exprStr. With a context it also checks that every
// Env field the expression reads is available there; ctx "" skips that check.
func compileSelector(name, exprStr, ctx, unknown string) (*compiledSelector, error) {
	if strings.TrimSpace(exprStr) == "" {
		return nil, errors.New("empty expression")
	}
	opts := append([]expr.Option{expr.Env(Env{})}, exprFunctions...)
	prog, err := expr.Compile(exprStr, opts...)
	if err != nil {
		return nil, fmt.Errorf("bad expression %q: %w", exprStr, err)
	}
	node := prog.Node()
	v := &identVisitor{names: map[string]bool{}}
	ast.Walk(&node, v)
	fields := map[string]bool{}
	for n := range v.names {
		if isEnvField(n) {
			fields[n] = true
		}
	}
	if ctx != "" {
		valid := map[string]bool{}
		for _, f := range contextFields(ctx) {
			valid[f] = true
		}
		var bad []string
		for f := range fields {
			if !valid[f] {
				bad = append(bad, f)
			}
		}
		if len(bad) > 0 {
			sort.Strings(bad)
			avail := append([]string(nil), contextFields(ctx)...)
			sort.Strings(avail)
			return nil, fmt.Errorf("expression %q reads %s, not available in the %s context (available: %s)",
				exprStr, strings.Join(bad, ", "), ctx, strings.Join(avail, ", "))
		}
	}
	if unknown == "" {
		unknown = unknownKeep
	}
	return &compiledSelector{
		name:      name,
		exprStr:   exprStr,
		context:   ctx,
		unknown:   unknown,
		program:   prog,
		fields:    fields,
		rootIdent: rootIdentOf(node),
	}, nil
}

// isEnvField reports whether name is a field of Env in any context.
func isEnvField(name string) bool {
	return fieldType(name) != ""
}

// exprFunctions are the helper functions expressions may call.
var exprFunctions = []expr.Option{
	fnString("ProviderSpeedScore", ProviderSpeedScore),
	fnFloat("TierScore", TierScore),
	fnFloat("AdaptiveTierScore", AdaptiveTierScore),
	fnInt("ContextTier", ContextTier),
	expr.Function("LongContextScore", func(p ...any) (any, error) {
		if len(p) != 7 {
			return nil, fmt.Errorf("LongContextScore expects 7 arguments, got %d", len(p))
		}
		id, _ := p[0].(string)
		caps, _ := p[3].([]string)
		var n [7]float64
		for _, i := range []int{1, 2, 4, 5, 6} {
			f, ok := toFloat(p[i])
			if !ok {
				return nil, fmt.Errorf("LongContextScore expects a number as argument %d, got %T", i+1, p[i])
			}
			n[i] = f
		}
		return LongContextScore(id, int(n[1]), n[2], caps, int(n[4]), int(n[5]), int(n[6])), nil
	}, LongContextScore),
	expr.Function("HasCap", func(p ...any) (any, error) {
		if len(p) != 2 {
			return nil, fmt.Errorf("HasCap expects 2 arguments, got %d", len(p))
		}
		caps, _ := p[0].([]string)
		cp, ok := p[1].(string)
		if !ok {
			return nil, fmt.Errorf("HasCap expects a string capability, got %T", p[1])
		}
		return HasCap(caps, cp), nil
	}, func(cs []string, c string) bool { return false }),
	expr.Function("HasExplicitCodeCap", func(p ...any) (any, error) {
		if len(p) != 1 {
			return nil, fmt.Errorf("HasExplicitCodeCap expects 1 argument, got %d", len(p))
		}
		caps, _ := p[0].([]string)
		return HasExplicitCodeCap(caps), nil
	}, func(cs []string) bool { return false }),
}

func fnString(name string, f func(string) float64) expr.Option {
	return expr.Function(name, func(p ...any) (any, error) {
		if len(p) != 1 {
			return nil, fmt.Errorf("%s expects 1 argument, got %d", name, len(p))
		}
		s, ok := p[0].(string)
		if !ok {
			return nil, fmt.Errorf("%s expects a string, got %T", name, p[0])
		}
		return f(s), nil
	}, func(s string) float64 { return 0 })
}

func fnFloat(name string, f func(float64) float64) expr.Option {
	return expr.Function(name, func(p ...any) (any, error) {
		if len(p) != 1 {
			return nil, fmt.Errorf("%s expects 1 argument, got %d", name, len(p))
		}
		x, ok := toFloat(p[0])
		if !ok {
			return nil, fmt.Errorf("%s expects a number, got %T", name, p[0])
		}
		return f(x), nil
	}, func(x float64) float64 { return 0 })
}

func fnInt(name string, f func(int) float64) expr.Option {
	return expr.Function(name, func(p ...any) (any, error) {
		if len(p) != 1 {
			return nil, fmt.Errorf("%s expects 1 argument, got %d", name, len(p))
		}
		x, ok := toFloat(p[0])
		if !ok {
			return nil, fmt.Errorf("%s expects a number, got %T", name, p[0])
		}
		return f(int(x)), nil
	}, func(x int) float64 { return 0 })
}

// toFloat converts any Go number to float64.
func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	}
	return 0, false
}

// verdict is one selector's decision about one subject.
type verdict struct {
	drop    bool
	numeric bool
	add     float64
}

// judge evaluates the selector for filtering/scoring: false drops, true
// keeps, a number is added to the subject's score. Errors, nil and non-scalar
// results follow the selector's unknown policy.
func (c *compiledSelector) judge(env *Env) verdict {
	out, err := c.run(env)
	if err != nil || out == nil {
		return c.unknownVerdict()
	}
	if b, ok := out.(bool); ok {
		return verdict{drop: !b}
	}
	if f, ok := toFloat(out); ok && !math.IsNaN(f) {
		return verdict{numeric: true, add: f}
	}
	return c.unknownVerdict()
}

func (c *compiledSelector) unknownVerdict() verdict {
	return verdict{drop: c.unknown == unknownDrop}
}

// truth evaluates the selector as a yes/no question (stateset states).
func (c *compiledSelector) truth(env *Env) bool {
	out, err := c.run(env)
	if err != nil || out == nil {
		return false
	}
	if b, ok := out.(bool); ok {
		return b
	}
	if f, ok := toFloat(out); ok {
		return f != 0
	}
	return false
}

// label evaluates the selector as a label value.
func (c *compiledSelector) label(env *Env) string {
	out, err := c.run(env)
	if err != nil || out == nil {
		return "unknown"
	}
	switch x := out.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	}
	if f, ok := toFloat(out); ok {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	return "unknown"
}

// evaluateBatch evaluates selectors in order against one subject. A false
// (or a drop-policy failure) drops the subject and stops; numbers accumulate
// into the score. numeric reports whether any selector returned a number.
func evaluateBatch(env *Env, sels []*compiledSelector) (score float64, numeric, kept bool) {
	for _, s := range sels {
		v := s.judge(env)
		if v.drop {
			return 0, false, false
		}
		if v.numeric {
			score += v.add
			numeric = true
		}
	}
	return score, numeric, true
}

// Rank ranks the free entries for req with the named agent (the default agent
// when name is unknown). Lower score ranks first; ties keep catalog order. The
// result is shared between requests and must not be modified.
func (e *Engine) Rank(agentName string, req Request, entries []catalog.CatalogEntry) []RankedEntry {
	return e.rank(e.st.Load().pick(agentName), req, entries)
}

func (e *Engine) rank(ag *agent, req Request, entries []catalog.CatalogEntry) []RankedEntry {
	if base := e.base.Load(); base != nil {
		if in, all, ok := base.members(entries); ok {
			m := e.memoFor(ag, &req, base)
			if all && ag.parallel == 0 {
				return m.ranked
			}
			ranked := make([]RankedEntry, 0, min(len(entries), len(m.ranked)))
			for n, i := range m.pos {
				if all || in[i] {
					ranked = append(ranked, m.ranked[n])
				}
			}
			return ag.limit(ranked)
		}
	}

	// Not the catalog: evaluate everything.
	env := requestEnv(&req)
	providers := map[string]providerInput{}
	ranked := make([]RankedEntry, 0, len(entries))
	for i := range entries {
		ent := &entries[i]
		if !ent.IsFree {
			continue
		}
		p, ok := providers[ent.ProviderID]
		if !ok {
			p = e.providerInput(ag, ent.ProviderID)
			providers[ent.ProviderID] = p
		}
		fillEnv(&env, ag, ent, p)
		score, _, kept := evaluateBatch(&env, ag.sels)
		if !kept {
			continue
		}
		ranked = append(ranked, RankedEntry{Entry: ent, Score: score, ProviderID: ent.ProviderID, ModelID: ent.ModelID})
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].Score < ranked[j].Score })
	return ag.limit(ranked)
}

// limit applies the agent's parallel setting: the best model of each
// provider, best providers first, top N. It reuses ranked.
func (ag *agent) limit(ranked []RankedEntry) []RankedEntry {
	if ag.parallel > 0 {
		// The best model of each provider, best providers first, top N.
		seen := map[string]bool{}
		out := ranked[:0]
		for _, r := range ranked {
			if seen[r.ProviderID] {
				continue
			}
			seen[r.ProviderID] = true
			out = append(out, r)
			if len(out) >= ag.parallel {
				break
			}
		}
		ranked = out
	}
	return ranked
}

// toolsSupported reports whether the catalog says the model can call tools.
func toolsSupported(e *catalog.CatalogEntry) bool {
	if params, ok := supportedParameters(e); ok {
		for _, p := range params {
			if p == "tools" {
				return true
			}
		}
		return false
	}
	b, _ := e.Metadata["tool_call"].(bool)
	return b
}

// Strategy returns the named agent as a Strategy, falling back to the default
// agent for unknown names. The agent is looked up on every Rank call, so a
// Strategy held across a Reload follows the new configuration.
func (e *Engine) Strategy(name string) Strategy {
	return agentStrategy{e: e, name: name}
}

type agentStrategy struct {
	e    *Engine
	name string
}

func (s agentStrategy) Name() string { return s.name }

func (s agentStrategy) Rank(req Request, entries []catalog.CatalogEntry) []RankedEntry {
	return s.e.Rank(s.name, req, entries)
}

// sortedKeys returns the keys of any string-keyed map, sorted.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
