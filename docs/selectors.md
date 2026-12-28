# Selector reference

What an expression in `selectors:`, `agents:` or `metrics:` can read and call. The language itself (operators, `contains`, `? :`, built-in functions such as `lower`) is described at [expr-lang.org](https://expr-lang.org/docs/language-definition).

## Fields

**select** is for agents, evaluated per model. **record** is for counters and histograms, evaluated per finished request. **scrape** is for gauges and statesets, evaluated per provider when somebody asks. An expression that reads a field outside its context is rejected at startup.

| Field | Type | select | record | scrape | Meaning |
|---|---|:-:|:-:|:-:|---|
| `PromptTokens` | int | ✓ | ✓ | | estimated tokens of the prompt |
| `MaxTokens` | int | ✓ | ✓ | | `max_tokens` of the request, 0 if not set |
| `Stream` | bool | ✓ | ✓ | | the client asked for a stream |
| `HasTools` | bool | ✓ | ✓ | | the request carries tools |
| `Model` | string | ✓ | ✓ | | the `model` field the client sent |
| `Provider` | string | ✓ | ✓ | ✓ | provider ID, such as `groq` |
| `ModelID` | string | ✓ | ✓ | | the model's ID at the provider |
| `Free` | bool | ✓ | | | always true: only free models are ranked |
| `Tier` | string | ✓ | | | `free` or `credit` |
| `Context` | int | ✓ | | | context window in tokens, 0 if unknown |
| `ParamsB` | float64 | ✓ | | | size in billions of parameters, 0 if unknown |
| `SizeClass` | string | ✓ | | | size class of the model |
| `Caps` | []string | ✓ | | | capabilities found from the name; use `HasCap` |
| `Family` | string | ✓ | | | model family found from the name |
| `SuccessRate` | float64 | ✓ | | ✓ | recent success rate of the provider, 0 to 1 |
| `RateHeadroom` | float64 | ✓ | | ✓ | remaining allowance, 0 to 1; the proxy does not measure it yet, so it is always 1 |
| `ToolsSupported` | bool | ✓ | | | the catalog says the model can call tools; false also if unknown |
| `Meta` | map | ✓ | | | the catalog entry's metadata |
| `Agent` | string | | ✓ | | agent that served the request, `direct` for a named model |
| `Status` | int | | ✓ | | HTTP status sent to the client |
| `ErrorKind` | string | | ✓ | | error code of a failed request, else empty |
| `LatencyMs` | int | | ✓ | | time until the answer, for a stream until its first content |
| `TTFTMs` | int | | ✓ | | not measured yet, always 0 |
| `CompletionTokens` | int | | ✓ | | tokens of the answer, 0 for streams |
| `Attempts` | int | | ✓ | | upstream calls the request took |
| `FallbackStep` | int | | ✓ | | how many other providers failed first |
| `CooldownActive` | bool | | | ✓ | the provider is on cooldown |

## Functions

| Function | Returns |
|---|---|
| `HasCap(Caps, "code")` | whether the model has a capability |
| `HasExplicitCodeCap(Caps)` | reserved, always false |
| `ProviderSpeedScore(Provider)` | typical speed of the provider, 1 is fastest, 7 if not known |
| `TierScore(ParamsB)` | 1 for 14–79B, 2 for 3–13B, 3 for 80B and up, 4 below 3B |
| `AdaptiveTierScore(ParamsB)` | the same order in smaller steps: 1, 1.5, 2, 2.5 |
| `ContextTier(Context)` | 1 from 1M tokens, 2 from 128k, 3 from 32k, 5 if unknown, else 10 |
| `LongContextScore(ModelID, Context, ParamsB, Caps, PromptTokens, MaxTokens, n)` | the `long_context` ranking; prompts up to `n` tokens rank strongest model first |
