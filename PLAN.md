# PLAN: document selector expressions and make every variable/function usable everywhere

## Goal

1. One complete, accurate reference for every variable and function in selector expressions.
2. Every variable and function works in every place a selector expression is used (agent ranking, filters-by-expression, metric counters/histograms/gauges/statesets, labels). No "not available in the X context" errors.
3. Adding a new variable or function later is a one-place change, and the docs cannot drift from the code.

## Where things are today (read before starting)

- `pkg/selector/env.go`: `Env` struct, plus **hand-maintained** `contextFields` (select / record / scrape), `fieldType`, `fieldUnit` tables. Three separate lists that must agree with the struct.
- `pkg/selector/selector.go`:
  - `compileSelector` rejects a field not in `contextFields(ctx)` (the "not available in the X context" error).
  - `exprFunctions` registers `ProviderSpeedScore`, `TierScore`, `AdaptiveTierScore`, `ContextTier`, `HasCap`, `HasExplicitCodeCap`.
  - `rank` builds `Env` per candidate and fills expensive fields lazily (`needCaps`, `needFamily`, `needTools`, `needSuccess`, `needHeadroom`).
- `pkg/selector/metrics.go`: `ProviderEnvs` builds scrape-time `Env` (Provider, SuccessRate, RateHeadroom, CooldownActive only). `RecordUses` gates expensive record-time fields.
- `pkg/proxy/server.go` `recordRequest`: builds record-time `Env` (request outcome fields only).
- Known gaps found while documenting:
  - `RateHeadroom` is **never wired** in `cmd/free-llm-proxy/main.go` (only `WithSuccessRate` is passed), so it is always 1.0 when ranking.
  - `HasExplicitCodeCap` is a stub that always returns false.
  - `SizeClass`, `ParamsB`, `Context`, `Caps`, `Family`, `Free`, `Tier`, `Meta`, `ToolsSupported` exist only for catalog candidates, so a metric cannot say "latency by model size".
  - `README.md` (around line 260) lists fields and helpers by hand and is already incomplete (omits `AdaptiveTierScore`, `HasExplicitCodeCap`, record/scrape fields).
  - No docs for the `unknown: keep|drop` interplay with fields that are unavailable.

## Design decisions

**D1. One Env, one meaning per field, in every context.**
Drop the context restriction. Every field exists in every context. A field that cannot be known at that moment gets its zero value, and the selector's `unknown` policy handles it. Do not invent defaults like "balanced".

**D2. Make "not known" distinguishable from a real zero.**
Zero values are ambiguous (`Context == 0`, `ParamsB == 0`, `LatencyMs == 0`, `Status == 0`). Pick one and apply it uniformly:
- Preferred: add a `Known(field)` function (or per-field `HasX` helpers, see D5) so expressions can test availability explicitly, e.g. `Known(ParamsB) ? ParamsB : 0`.
- Document the zero-value rule in the reference for each field.

**D3. Record and scrape contexts resolve candidate fields from the catalog.**
- Record: after a request, look up the catalog entry for `(Provider, ModelID)` and fill candidate fields (Context, ParamsB, SizeClass, Caps, Family, Free, Tier, Meta, ToolsSupported). If the model is not in the catalog (e.g. a native fallback model), leave them zero/unknown.
- Scrape: subject is a provider, so model-level fields are unknown (zero). Provider-level fields (`SuccessRate`, `RateHeadroom`, `CooldownActive`) stay real.
- Rank: request and record-only fields (`Status`, `LatencyMs`, `TTFTMs`, `CompletionTokens`, `Attempts`, `FallbackStep`, `ErrorKind`, `Agent`) are unknown at selection time (zero). `Agent` is known at rank time and must be filled in (the agent name being ranked for); `CooldownActive` is known per provider and must be filled in.

**D4. Keep the lazy-computation optimisation, generalised.**
The `need*` / `RecordUses` gating exists because Caps, Family, tool support, success rate and headroom cost something. Replace the ad-hoc flags with one mechanism: each compiled selector already records the fields it reads (`compiledSelector.fields`); the engine unions these per consumer (agent, metric) into a `fieldSet`, and a single `fillEnv(env, entry, fieldSet)` populates only what is needed. Same function serves rank, record and scrape.

**D5. Single source of truth for fields and functions.**
Replace the three hand-written tables with one declarative registry, e.g. `var envFields = []FieldSpec{{Name, Type, Unit, Doc, ZeroMeans}, ...}` and `var exprFuncs = []FuncSpec{{Name, Signature, Doc, Impl}, ...}`. Everything derives from it: `fieldType`, `fieldUnit`, `isEnvField`, the expr options, the generated docs, and a test that `Env`'s struct fields match the registry exactly (via reflection) so adding a field to the struct without registering it fails CI.

**D6. Functions are context-free by construction.**
Functions take values, not the Env, so they already work anywhere. The work is: make them discoverable, consistent, and fix the stubs (`HasExplicitCodeCap`).

## Work plan

### Phase 1: registry and docs generation (no behaviour change)
1. Add `pkg/selector/registry.go` with `FieldSpec` and `FuncSpec` (name, type, unit, description, example, "unknown when" note).
2. Populate it from the current `Env` and `exprFunctions`; derive `fieldType`/`fieldUnit`/`isEnvField` from it. Keep `contextFields` for now.
3. Add the reflection test: every `Env` struct field has a `FieldSpec` and vice versa; every registered function appears in `exprFunctions`.
4. Add a generator (`go run ./cmd/free-llm-docs` or a `go:generate` in `pkg/selector`) that writes `docs/selectors.md` from the registry: field table, function table, built-in preset table, `unknown` semantics, worked examples. Add `make docs` and a CI check that `git diff --exit-code docs/selectors.md` is clean after generating.
5. Replace the hand-written field/helper list in `README.md` with a short summary and a link to `docs/selectors.md`. Fix the `config.example.yaml` comments the same way.

### Phase 2: make all fields available everywhere
6. Introduce `fillEnv` (D4) and route `rank`, `ProviderEnvs` and `recordRequest` through it.
7. Remove the context check in `compileSelector` (keep the "unknown field" error for typos, and keep a clear message that lists valid names from the registry). Delete `contextFields` and the three context tags.
8. Record context: resolve the catalog entry (D3). The engine needs read access to the catalog snapshot, so pass a lookup func via a new `WithCatalogLookup` option, wired in `cmd/free-llm-proxy/main.go` and `cmd/free-llm-bench/main.go`.
9. Rank context: fill `Agent` and `CooldownActive`. Provide the cooldown func (`e.opts.cooldown`) to rank as well.
10. Scrape context: leave model-level fields zero; confirm `unknown` handling is correct for them.
11. Wire `RateHeadroom` for real: add `WithRateHeadroom(...)` in `main.go`, backed by the rate-limit tracker (remaining RPM/RPD fraction per provider, 1.0 when no limit is known). Add a test proving a nearly exhausted provider ranks later when a selector uses it.
12. Implement or remove `HasExplicitCodeCap`: either read `Meta` (e.g. a `capabilities` list in catalog metadata) or delete it and its docs. Decide and record the decision here before coding.

### Phase 3: new variables and functions (the "add" half)
Decide with the owner which of these are wanted; each is independent. Candidates, all registered through the registry so docs come for free:
- Variables: `ProviderModelCount` (free models the provider offers), `ProviderOnCooldown` alias for `CooldownActive`, `ModelOnCooldown` (per model), `LastLatencyMs` / `AvgLatencyMs` per provider from the reliability tracker, `Hour`/`Weekday` for time-of-day rules, `KeySlots` (number of configured keys).
- Functions: `Known(x)` (D2), `Has(list, x)` generic membership, `Clamp(x, lo, hi)`, `Rank(list, x)` is not needed since expr has `min`/`max`; keep the set small.
- Each addition needs: registry entry, filling logic in `fillEnv`, a test in each of rank/record/scrape, and an example in the docs.

### Phase 4: tests and migration
13. Golden tests: the existing `golden_test.go` must pass unchanged (rank behaviour must not move for existing presets). Run before and after Phase 2 and diff the ranked output on the shipped `configs/catalog.json` for every preset.
14. New tests:
    - every field and every function compiles and evaluates in rank, record and scrape selectors (table-driven from the registry, so new entries are covered automatically);
    - unknown/zero semantics per field (D2), including `unknown: drop` behaviour;
    - record-time catalog lookup hit and miss;
    - the reflection and docs-up-to-date checks from Phase 1.
15. Config compatibility: configs that were valid before stay valid. The only behaviour change is that expressions previously rejected for context now compile. Note this in the changelog / README.
16. Check `go vet`, `go test -race ./...`, and run the proxy with `configs/config.example.yaml` plus a metrics config that uses a candidate field in a record metric (e.g. latency by `SizeClass`) and a rank selector using `Agent` and `CooldownActive`.

## Acceptance criteria

- `docs/selectors.md` exists, is generated, lists every field (type, unit, when unknown) and every function (signature, behaviour), and is verified up to date in CI.
- Any field or function can be used in any selector (agent, filter, metric counter/histogram/gauge/stateset, label) without a context error.
- Adding a field means editing the `Env` struct and one registry entry; forgetting the registry fails a test.
- `RateHeadroom` reflects real rate-limit state; `HasExplicitCodeCap` is either functional or gone.
- Existing presets rank identically (golden tests unchanged).

## Risks and open questions

- **Zero vs unknown (D2)** is the main design risk: confirm `Known()` vs per-field helpers with the owner before Phase 2.
- Record-time catalog lookups add a map lookup per request; keep them behind the field-set gating (D4) so metrics that do not read candidate fields pay nothing.
- Hot reload swaps engine state atomically (`e.st.Load()`); the catalog lookup func must be safe to call from the new state during reload.
- Tool environment note: building needs Go 1.25 (`go.mod`). The sandbox used to write this plan only had 1.24 and no module cache, so nothing in this plan has been compiled or tested yet. Run the golden tests first on a machine that can build.
