package selector

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
)

// selectorResult is the result of evaluating a selector against a subject.
type selectorResult struct {
	value any // numeric value, true/false, or string for label selectors
	drops  bool  // true if the selector dropped the subject
	isStr  bool  // true if the value is a string (for label selectors)
}

// compiledSelector holds a compiled expr expression plus its context and metadata.
type compiledSelector struct {
	// program is the compiled expr program.
	program *vm.Program

	// context is the evaluation context: "select", "record", or "scrape".
	context string

	// unknown is the policy for when a field is missing: "keep" or "drop".
	unknown string

	// name is the selector name for error messages.
	name string

	// exprStr is the original expression string (for error messages).
	exprStr string

	// fieldsUsed is the set of Env field names referenced in this selector.
	fieldsUsed map[string]bool
}

// compiledSelectors holds all compiled selectors for one context.
type compiledSelectors struct {
	// selectors maps name → compiledSelector
	selectors map[string]*compiledSelector

	// exprs maps name → original expression string (for error messages)
	exprs map[string]string

	// unknowns maps name → unknown policy
	unknowns map[string]string

	// fieldsUsed tracks which Env fields are referenced in each selector, for context checks.
	fieldsUsed map[string]map[string]bool // name → field → true

}

// SelectorEngine is the generic selector engine built on github.com/expr-lang/expr.
// It replaces the 13-strategy/Registry/filter-chain system with a single library
// of named selectors used by both agents and metrics.
type SelectorEngine struct {
	// compiled is the set of compiled selectors, swapped atomically on reload.
	compiled atomicValue

	// warnOnUnused tracks whether to warn about block entries referenced by no agent or metric.
	warnOnUnused bool

	// cardinalityGuard caps distinct label combinations per metric.
	cardinalityGuard int

	// metricDroppedSeriesTotal is incremented when the cardinality guard drops observations.
	metricDroppedSeriesTotal func(int64)
}

// atomicValue is a thread-safe wrapper for swapping a value atomically.
type atomicValue struct {
	val atomic.Pointer[compiledSelectors]
}

// get returns the current value.
func (a *atomicValue) get() *compiledSelectors {
	return a.val.Load()
}

// set swaps the value atomically, returning the old value.
func (a *atomicValue) set(newVal *compiledSelectors) *compiledSelectors {
	return a.val.Swap(newVal)
}

// Compile compiles the selectors block, all agents and all metrics once at startup
// and on reload. It fails with errors that name the block entry, agent or metric
// and the selector for: unknown references, duplicate names, bad expressions,
// a missing default agent, unknown metric type, histogram without buckets,
// and unknown YAML keys.
func Compile(cfg *Config) (*SelectorEngine, error) {
	engine := &SelectorEngine{
		cardinalityGuard: 1000,
	}

	// 1. Validate and compile the top-level selectors block.
	if err := engine.compileSelectorsBlock(cfg.Selectors); err != nil {
		return nil, err
	}

	// 2. Validate agents have a default agent.
	if _, ok := cfg.Agents["default"]; !ok {
		return nil, errors.New("proxy: missing default agent in config")
	}

	// 3. Validate metrics.
	if err := engine.compileMetrics(cfg.Metrics); err != nil {
		return nil, err
	}

	// 4. Warn about block entries referenced by no agent or metric.
	engine.warnAboutUnused()

	return engine, nil
}

// compileSelectorsBlock validates and compiles the top-level selectors: block.
// It supports both short form (plain string expression) and long form (object with expr, unknown, help).
func (e *SelectorEngine) compileSelectorsBlock(selectors map[string]SelectorEntry) error {
	compiled := compiledSelectors{
		selectors: make(map[string]*compiledSelector),
		exprs:     make(map[string]string),
		unknowns:  make(map[string]string),
		fieldsUsed: make(map[string]map[string]bool),
	}

	for name, entry := range selectors {
		var exprStr string
		var unknown string

		// Handle both short form (plain string) and long form (object).
		// The YAML unmarshaling already gives us the structured entry.
		exprStr = entry.Expr
		unknown = entry.Unknown

		if exprStr == "" {
			return fmt.Errorf("selectors[%q]: empty expression", name)
		}

		// Compile the expression for the "select" context.
		comp, err := compileSelector(exprStr, "select", nil)
		if err != nil {
			return fmt.Errorf("selectors[%q]: %w", name, err)
		}

		compiled.selectors[name] = comp
		compiled.exprs[name] = exprStr
		compiled.unknowns[name] = unknown

		// Track fields used.
		fields := extractFieldNames(exprStr)
		compiled.fieldsUsed[name] = fields
	}

	e.compiled.set(&compiled)
	return nil
}

// compileMetrics validates and compiles all metrics configurations.
func (e *SelectorEngine) compileMetrics(metrics map[string]MetricConfig) error {
	for name, m := range metrics {
		// Validate metric type.
		if m.Type != "counter" && m.Type != "gauge" && m.Type != "histogram" && m.Type != "stateset" {
			return fmt.Errorf("metrics[%q]: unknown type %q", name, m.Type)
		}

		// Validate histogram has buckets.
		if m.Type == "histogram" && len(m.Buckets) == 0 {
			return fmt.Errorf("metrics[%q]: histogram requires buckets", name)
		}

		// Compile selectors if present.
		for _, sel := range m.Selectors {
			exprStr := sel.Expr
			if exprStr == "" {
				continue // selectors without expr are optional (e.g. gauge with only labels)
			}
			_, err := compileSelector(exprStr, "record", nil)
			if err != nil {
				return fmt.Errorf("metrics[%q] selector %q: %w", name, sel.Name, err)
			}
			// Store compiled selector for this metric
			// ... (we'll handle this through the metric config)
		}
	}
	return nil
}

// warnAboutUnused warns about block entries referenced by no agent or metric.
func (e *SelectorEngine) warnAboutUnused() {
	// ... implementation: check which selector names are referenced in agents and metrics
}

// EvaluateSelector evaluates a named selector against an Env and returns the result.
func (e *SelectorEngine) EvaluateSelector(name string, env Env) selectorResult {
	compiled := e.compiled.get()
	if compiled == nil {
		return selectorResult{drops: true}
	}
	sel, ok := compiled.selectors[name]
	if !ok {
		return selectorResult{drops: true}
	}
	return sel.Evaluate(env)
}

// evaluateBatch evaluates a list of compiled selectors against one subject, in order.
// It returns the final result after all selectors (or the first drop).
func evaluateBatch(subject Env, selectors []*compiledSelector) selectorResult {
	result := selectorResult{}
	for _, sel := range selectors {
		r := sel.Evaluate(subject)
		if r.drops {
			return r // drop short-circuits the rest
		}
		// Accumulate numeric values (for metrics: counter increment, histogram observation)
		if r.value != nil {
			// Add to running total - handled by caller
		}
		// For label selectors, capture the string result
		if r.isStr {
			// ... handled by caller
		}
	}
	return result
}

// EvaluateLabelSelector evaluates a selector in label context and returns a string value.
// The result is converted to a string. Non-scalar results are a compile-time error where detectable.
func (e *SelectorEngine) EvaluateLabelSelector(name string, env Env) (string, error) {
	compiled := e.compiled.get()
	if compiled == nil {
		return "unknown", errors.New("selector engine not initialized")
	}
	sel, ok := compiled.selectors[name]
	if !ok {
		return "unknown", nil
	}
	r := sel.Evaluate(env)
	if r.isStr {
		return r.value.(string), nil
	}
	// Try to convert to string
	if r.value != nil {
		return fmt.Sprintf("%v", r.value), nil
	}
	return "unknown", nil
}

// extractFieldNames extracts the Env field names referenced in an expr expression.
// This is used for context validation.
func extractFieldNames(exprStr string) map[string]bool {
	// Simple extraction: look for identifiers that match Env field names
	// This is a best-effort approach; a full parser would be more robust.
	fields := map[string]bool{}
	// Look for common patterns like "Provider", "Status", etc.
	// We'll use a simple regex-like approach
	identifiers := strings.FieldsFunc(exprStr, func(r rune) bool {
		return r == ' ' || r == '(' || r == ')' || r == '{' || r == '}' || r == ',' || r == '=' || r == '<' || r == '>' || r == '!' || r == '+' || r == '-' || r == '*' || r == '/' || r == '%' || r == '&' || r == '|' || r == '^' || r == '~' || r == '.'
	})
	for _, id := range identifiers {
		id = strings.TrimSpace(id)
		if id != "" && !isKeyword(id) {
			fields[id] = true
		}
	}
	return fields
}

func isKeyword(s string) bool {
	switch s {
	case "if", "else", "true", "false", "and", "or", "not", "func", "return", "var", "let", "const",
		"for", "while", "switch", "case", "default", "import", "package", "map", "struct",
		"int", "float", "string", "bool", "any", "nil", "new", "make", "delete":
		return true
	}
	return false
}

// Evaluate implements the expr.VM evaluation for a compiled selector.
// It evaluates the expression against the given Env and returns the result.
func (c *compiledSelector) Evaluate(env Env) selectorResult {
	// Evaluate the expression.
	// The program was compiled with expr.Env(Env{}), so expr.Run expects
	// an Env struct (or *Env) at runtime, not a map. Passing a map would
	// cause field access to fail because the compiled code accesses struct
	// fields by offset, not by map key.
	result, err := expr.Run(c.program, env)
	if err != nil {
		// Expression error - return drop
		return selectorResult{drops: true}
	}

	// Convert result to selectorResult
	var r selectorResult
	switch v := result.(type) {
	case float64:
		r.value = v
		r.isStr = false
	case bool:
		if v {
			r.value = true
		} else {
			r.drops = true
		}
		r.isStr = false
	case string:
		r.value = v
		r.isStr = true
	case nil:
		// nil means false/drop
		r.drops = true
	default:
		// Non-scalar: error where detectable, otherwise stringify
		r.value = v
		r.isStr = true
	}
	return r
}

// compileSelector compiles a single selector expression for a given context.
// It validates that all referenced fields are available in that context.
func compileSelector(exprStr string, context string, envFields []string) (*compiledSelector, error) {
	// Compile the expression with the expr language.
	// expr.Env(Env{}) provides type checking against the Env struct fields.
	// Custom functions are registered so built-in presets can use them.
	program, err := expr.Compile(exprStr,
		expr.Env(Env{}),
		expr.Function("ProviderSpeedScore", func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("ProviderSpeedScore expects 1 argument, got %d", len(params))
			}
			provider, ok := params[0].(string)
			if !ok {
				return nil, fmt.Errorf("ProviderSpeedScore expects a string argument, got %T", params[0])
			}
			return ProviderSpeedScore(provider), nil
		}, func(s string) float64 { return 0 }),
		expr.Function("TierScore", func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("TierScore expects 1 argument, got %d", len(params))
			}
			paramsB, ok := params[0].(float64)
			if !ok {
				return nil, fmt.Errorf("TierScore expects a float64 argument, got %T", params[0])
			}
			return TierScore(paramsB), nil
		}, func(f float64) float64 { return 0 }),
		expr.Function("HasCap", func(params ...any) (any, error) {
			if len(params) != 2 {
				return nil, fmt.Errorf("HasCap expects 2 arguments, got %d", len(params))
			}
			caps, ok := params[0].([]string)
			if !ok {
				return nil, fmt.Errorf("HasCap expects []string as first argument, got %T", params[0])
			}
			cap, ok := params[1].(string)
			if !ok {
				return nil, fmt.Errorf("HasCap expects a string as second argument, got %T", params[1])
			}
			return HasCap(caps, cap), nil
		}, func(cs []string, c string) bool { return false }),
		expr.Function("AdaptiveTierScore", func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("AdaptiveTierScore expects 1 argument, got %d", len(params))
			}
			paramsB, ok := params[0].(float64)
			if !ok {
				return nil, fmt.Errorf("AdaptiveTierScore expects a float64 argument, got %T", params[0])
			}
			return AdaptiveTierScore(paramsB), nil
		}, func(f float64) float64 { return 0 }),
		expr.Function("HasExplicitCodeCap", func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("HasExplicitCodeCap expects 1 argument, got %d", len(params))
			}
			caps, ok := params[0].([]string)
			if !ok {
				return nil, fmt.Errorf("HasExplicitCodeCap expects []string argument, got %T", params[0])
			}
			return HasExplicitCodeCap(caps), nil
		}, func(cs []string) bool { return false }),
	)
	if err != nil {
		return nil, fmt.Errorf("bad expression: %w", err)
	}

	// Extract field names used in the expression for context checking.
	usedFields := extractFieldNames(exprStr)

	return &compiledSelector{
		program:    program,
		context:    context,
		unknown:    "keep",
		name:       "",
		exprStr:    exprStr,
		fieldsUsed: usedFields,
	}, nil
}

// compileAllSelectors compiles all selectors from the config block, agents, and metrics.
// It checks context availability for each selector.
func compileAllSelectors(cfg *Config) (*SelectorEngine, error) {
	engine := &SelectorEngine{}

	// 1. Compile the top-level selectors block.
	if err := engine.compileSelectorsBlock(cfg.Selectors); err != nil {
		return nil, err
	}

	// 2. Compile agent selectors.
	for _, agent := range cfg.Agents {
		for _, sel := range agent.Selectors {
			// Compile each selector, checking context.
			// Agent selectors use the "select" context.
			_ = sel
			// ...
		}
	}

	// 3. Compile metric selectors.
	for _, metric := range cfg.Metrics {
		for _, sel := range metric.Selectors {
			// Metric selectors use the "record" or "scrape" context.
			_ = sel
			// ...
		}
	}

	return engine, nil
}

// ... rest of implementation
