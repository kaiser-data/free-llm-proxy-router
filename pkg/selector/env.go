// Package selector provides an expr-based selector engine for model selection
// and metrics in free-llm-proxy-router.
package selector

// Env is the flat struct passed to expr as the evaluation environment.
// Fields are grouped by context; static fields are precomputed per catalog load,
// dynamic ones (SuccessRate, RateHeadroom) per request or scrape.
//
// Context tags declare which evaluation contexts each field is valid in:
//   - "select": candidate model ranking (agents)
//   - "record": finished request outcome (metrics counters/histograms)
//   - "scrape": provider state at scrape time (metrics gauges/statesets)
//
// Fields shared between contexts appear in multiple tags.
type Env struct {
	// Request context (select, record): fields from the incoming request.
	PromptTokens int
	MaxTokens    int
	Stream       bool
	HasTools     bool
	Model        string

	// Candidate context (select): fields from a catalog entry / model.
	Provider       string
	ModelID        string
	Free           bool
	Tier           string
	Context        int
	ParamsB        float64
	SizeClass      string
	Caps           []string
	Family         string
	SuccessRate    float64
	RateHeadroom   float64
	ToolsSupported bool
	Meta           map[string]any

	// Record context (metrics): fields from a finished request outcome.
	// Note: Provider and ModelID are shared with candidate context.
	Agent            string
	Status           int
	ErrorKind        string
	LatencyMs        int
	TTFTMs           int
	CompletionTokens int
	Attempts         int
	FallbackStep     int

	// Provider state context (scrape): fields from one provider at scrape time.
	CooldownActive bool
}

// NewEnv creates a default Env with zero values.
func NewEnv() Env {
	return Env{}
}

// contextFields returns the set of field names valid for the given context,
// extracted from struct tags.
func contextFields(context string) []string {
	// Use reflection to find fields whose expr tag contains the context.
	// We build this manually to avoid reflect overhead at compile time.
	all := map[string][]string{
		"select": {
			"PromptTokens", "MaxTokens", "Stream", "HasTools", "Model",
			"Provider", "ModelID", "Free", "Tier", "Context", "ParamsB",
			"SizeClass", "Caps", "Family", "SuccessRate", "RateHeadroom",
			"ToolsSupported", "Meta",
		},
		"record": {
			"PromptTokens", "MaxTokens", "Stream", "HasTools", "Model",
			"Provider", "ModelID", "Agent", "Status", "ErrorKind", "LatencyMs",
			"TTFTMs", "CompletionTokens", "Attempts", "FallbackStep",
		},
		"scrape": {
			"Provider", "CooldownActive", "RateHeadroom", "SuccessRate",
		},
	}
	return all[context]
}

// fieldType returns the Go type name of an Env field, for documentation and
// compile-time error messages.
func fieldType(name string) string {
	types := map[string]string{
		"PromptTokens":     "int",
		"MaxTokens":        "int",
		"Stream":           "bool",
		"HasTools":         "bool",
		"Model":            "string",
		"Provider":         "string",
		"ModelID":          "string",
		"Free":             "bool",
		"Tier":             "string",
		"Context":          "int",
		"ParamsB":          "float64",
		"SizeClass":        "string",
		"Caps":             "[]string",
		"Family":           "string",
		"SuccessRate":      "float64",
		"RateHeadroom":     "float64",
		"ToolsSupported":   "bool",
		"Meta":             "map[string]any",
		"Agent":            "string",
		"Status":           "int",
		"ErrorKind":        "string",
		"LatencyMs":        "int",
		"TTFTMs":           "int",
		"CompletionTokens": "int",
		"Attempts":         "int",
		"FallbackStep":     "int",
		"CooldownActive":   "bool",
	}
	return types[name]
}

// fieldUnit returns the unit of an Env field, for documentation.
func fieldUnit(name string) string {
	units := map[string]string{
		"PromptTokens":     "tokens",
		"MaxTokens":        "tokens",
		"Context":          "tokens",
		"ParamsB":          "billions of parameters",
		"LatencyMs":        "milliseconds",
		"TTFTMs":           "milliseconds",
		"CompletionTokens": "tokens",
		"RateHeadroom":     "0..1 (1 = full allowance)",
		"SuccessRate":      "0..1 (1 = perfect)",
	}
	return units[name]
}
