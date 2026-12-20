package selector

// debugLatencyBuckets are seconds, doubling from 125 ms to 32 s, so the 2 s
// bucket sits in the middle of the range.
var debugLatencyBuckets = []float64{0.125, 0.25, 0.5, 1, 2, 4, 8, 16, 32}

// DefaultMetrics returns the metrics the proxy exports when the config has no
// metrics: section. They are plain selector-defined metrics, so a config can
// copy and change them (see configs/config.example.yaml).
func DefaultMetrics() map[string]MetricConfig {
	byAgent := map[string]SelectorRef{
		"agent":    {Name: "Agent"},
		"provider": {Name: "Provider"},
	}
	return map[string]MetricConfig{
		"requests_total": {
			Type: MetricTypeCounter,
			Help: "Chat requests answered, by agent, provider and HTTP status.",
			Labels: map[string]SelectorRef{
				"agent":    {Name: "Agent"},
				"provider": {Name: "Provider"},
				"status":   {Name: "Status"},
			},
		},
		"request_duration_seconds": {
			Type:      MetricTypeHistogram,
			Unit:      "seconds",
			Help:      "Time from request to final answer.",
			Selectors: []SelectorRef{{Expr: "LatencyMs / 1000.0", inline: true}},
			Labels:    byAgent,
			// Log-symmetric around 2 s: a typical answer lands in the middle
			// buckets, fast outliers on the left, slow ones on the right.
			Buckets: debugLatencyBuckets,
		},
		"model_request_duration_seconds": {
			Type:      MetricTypeHistogram,
			Unit:      "seconds",
			Help:      "Time to answer per provider and model, for spotting a slow model.",
			Selectors: []SelectorRef{{Expr: `ModelID != ""`, inline: true}, {Expr: "LatencyMs / 1000.0", inline: true}},
			Labels: map[string]SelectorRef{
				"provider": {Name: "Provider"},
				"model":    {Name: "ModelID"},
			},
			Buckets: debugLatencyBuckets,
			Chart:   "band",
		},
		"request_attempts": {
			Type:      MetricTypeHistogram,
			Help:      "Upstream calls needed per answered request (1 = first try).",
			Selectors: []SelectorRef{{Expr: "Attempts > 0", inline: true}, {Name: "Attempts"}},
			Labels:    map[string]SelectorRef{"agent": {Name: "Agent"}},
			Buckets:   []float64{1, 2, 3, 4, 5},
		},
		"fallbacks_total": {
			Type:      MetricTypeCounter,
			Help:      "Requests answered only after another provider failed, by the provider that answered.",
			Selectors: []SelectorRef{{Expr: "FallbackStep > 0", inline: true}},
			Labels:    map[string]SelectorRef{"provider": {Name: "Provider"}},
		},
		"request_errors_total": {
			Type:      MetricTypeCounter,
			Help:      "Requests the router could not answer, by error kind.",
			Selectors: []SelectorRef{{Expr: `ErrorKind != ""`, inline: true}},
			Labels: map[string]SelectorRef{
				"agent": {Name: "Agent"},
				"kind":  {Name: "ErrorKind"},
			},
		},
		"provider_success_ratio": {
			Type:      MetricTypeGauge,
			Unit:      "ratio",
			Help:      "Recent success rate of each provider (1 = every call succeeded).",
			Selectors: []SelectorRef{{Name: "SuccessRate"}},
			Labels:    map[string]SelectorRef{"provider": {Name: "Provider"}},
		},
		"provider_cooldown": {
			Type: MetricTypeStateset,
			Help: "Whether a provider is cooling down after a rate limit.",
			States: map[string]SelectorRef{
				"active": {Name: "CooldownActive"},
				"ready":  {Expr: "!CooldownActive", inline: true},
			},
			Labels: map[string]SelectorRef{"provider": {Name: "Provider"}},
		},
	}
}

// BuildConfig reads the selector sections of the config file at path and
// fills what the file leaves out: a default agent that ranks with
// defaultAgent (a preset, block selector or agent name; "adaptive" when
// empty), and DefaultMetrics when there is no metrics: section.
func BuildConfig(path, defaultAgent string) (*Config, error) {
	cfg, err := LoadConfigFile(path)
	if err != nil {
		return nil, err
	}
	if cfg.Agents == nil {
		cfg.Agents = map[string]AgentConfig{}
	}
	if _, ok := cfg.Agents["default"]; !ok {
		if defaultAgent == "" {
			defaultAgent = "adaptive"
		}
		cfg.Agents["default"] = AgentConfig{Selectors: []SelectorRef{{Name: defaultAgent}}}
	}
	if cfg.Metrics == nil {
		cfg.Metrics = DefaultMetrics()
	}
	return cfg, nil
}

// MustDefaultEngine compiles the engine of a config with no selector
// sections (default agent "adaptive", every preset routable, DefaultMetrics).
// It panics if that fails, which only a bug in the built-ins can cause; tests
// and tools use it where there is no config file.
func MustDefaultEngine(opts ...Option) *Engine {
	cfg, err := BuildConfig("", "adaptive")
	if err != nil {
		panic(err)
	}
	e, err := Compile(cfg, opts...)
	if err != nil {
		panic(err)
	}
	return e
}
