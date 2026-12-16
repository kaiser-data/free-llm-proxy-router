# Plan: expr-based selector engine for model selection and metrics

## Goal
Replace `pkg/strategy` (13 strategies, Registry, filter chain) with a generic selector engine built on github.com/expr-lang/expr, and use the same selectors to define `/metrics`. Keep the OpenAI-compatible API unchanged.

## Phase 1: Add the engine next to the old code (do not touch pkg/strategy)
- [x] 1.1 Rewrite pkg/selector/config.go: strict YAML decoding, entry forms (string ref, inline {name?,expr,unknown?}, long form), validation errors naming block entry/agent/metric/selector, custom YAML unmarshalers for mixed string/map sequences
- [x] 1.2 Verify pkg/selector/env.go: Env struct with context tags, field type/unit documentation, contextFields validation table (already mostly complete)
- [x] 1.3 Rewrite pkg/selector/selector.go: compilation per context, sync.Pool VM reuse, atomic swap on reload, evaluateBatch semantics (false drops, number accumulates, unknown keep/drop), label selectors, context check errors
- [x] 1.4 Create pkg/selector/metrics.go: metric types (counter/gauge/histogram/stateset), in-memory storage, Vega-Lite spec builder, cardinality guard
- [x] 1.5 Unit tests for semantics, short/long forms, context check, validation errors, agent choice via model and implicit default, reload swap, pool reuse (-race)
- [x] 1.6 Built-in presets mirroring old strategy names (economical, speed, adaptive, coding, ...)

## Phase 2: Golden tests
- [x] 2.1 Fixed fixture catalogs and requests
- [x] 2.2 Assert presets economical, speed, adaptive, coding return same ordered model IDs as old strategies
- [x] 2.3 Document any intentional differences explicitly

## Phase 3: Metrics
- [x] 3.1 Metrics context (record/scrape) and output
- [x] 3.2 Vega-Lite (v5) spec builder per metric, chart hint selects the mark; /metrics serves the specs, /dashboard draws them (replaces OpenMetrics text)
- [x] 3.3 In-memory only, atomic counters/per-metric mutex, no per-request allocation beyond label key
- [x] 3.4 Cardinality guard: reject free-text label selectors at compile time, cap distinct label combos (default 1000), drop + metrics_dropped_series_total
- [x] 3.5 Tests for spec output, cardinality-guard tests
- [x] 3.6 /stats JSON endpoint with chart hints (line|bar|heatmap|band)

## Phase 4: Switch defaults, delete old code
- [x] 4.1 Wire selector engine into proxy server (replace strategy.Registry usage)
- [x] 4.2 Update config.yaml comments and README config docs
- [x] 4.3 Delete pkg/strategy, its tests, README references
- [ ] 4.4 go vet ./... and go test -race ./... pass

## Acceptance criteria
- go vet ./... passes
- go test -race ./... passes
- All four golden strategy comparisons pass (economical, speed, adaptive, coding)
- Proxy starts with example config
- /metrics returns valid Vega-Lite specs (OpenMetrics dropped)
- README updated
