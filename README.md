<div align="center">

# free-llm-proxy-router

### When one free LLM says no, the next one answers.

**A free LLM router and proxy: one OpenAI-compatible API endpoint for Groq, OpenRouter, Gemini, NVIDIA, Hugging Face and more.**<br>
**It finds the free models, moves on when one hits its rate limit, and your tool gets one normal answer.**

**373 free models** · **12 providers** · **one 9 MB Go binary** · **runs on a Raspberry Pi Zero 2 W**

[![CI](https://github.com/kaiser-data/free-llm-proxy-router/actions/workflows/ci.yml/badge.svg)](https://github.com/kaiser-data/free-llm-proxy-router/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/kaiser-data/free-llm-proxy-router?color=2f7a4b)](https://github.com/kaiser-data/free-llm-proxy-router/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)

[**Free model list**](FREE_MODELS.md) · [Why this one](#why-this-one) · [What's new](#whats-new) · [Install](#install) · [Small boards](#run-it-on-a-10-board) · [Strategies](#pick-a-strategy) · [How it works](#how-it-works) · [Limits](#honest-limits)

</div>

> **Try it in one minute.** You need one free key from [Groq](https://console.groq.com/keys) (no credit card). No Go toolchain, no config file. On Linux or macOS:
>
> ```bash
> curl -fsSL https://raw.githubusercontent.com/kaiser-data/free-llm-proxy-router/main/scripts/install.sh | sh
> GROQ_API_KEY=gsk_... ./free-llm-proxy
> ```
>
> In a second terminal:
>
> ```bash
> curl -si localhost:8080/v1/chat/completions -H 'Content-Type: application/json' \
>   -d '{"model":"auto","messages":[{"role":"user","content":"In one sentence: why do free LLM tiers run dry?"}]}'
> ```
>
> The script picks the latest release for your OS and CPU (amd64, arm64, armv6, armv7, riscv64), checks it against `checksums.txt` and unpacks it into the current directory; `VERSION=x.y.z` pins a release, `DIR=…` picks another directory. The `X-Used-Model` header tells you which free model answered. The archive brings its own provider list and free-model catalog. Windows: the `.zip` on the [releases page](https://github.com/kaiser-data/free-llm-proxy-router/releases/latest), or Docker (see [Install](#install)).

<p align="center">
  <img src="docs/img/fallback.svg" width="860" alt="A real request on 31 October 2026. A tool sends model auto to the proxy on localhost. The proxy first tries Groq kimi-k2, which returns 404 model not found, and puts that model on a one-hour cooldown. It then tries Groq gpt-oss-20b, which answers. The other providers were not needed. The client saw one clean 200 after 0.45 seconds.">
</p>

## Why this one

Other small gateways route to models you list by hand. This one **finds the free models for you** and **knows what each provider's errors mean**, and it is small enough to live on a $10 board next to your agent.

| | |
|---|---|
| **373 free models from 12 providers, found for you** | Discovered by scanning the providers' own model APIs, [rescanned every week](FREE_MODELS.md). No hand-kept list that goes stale, no model names to type. |
| **Fallback that reads the error** | A `429` waits out the provider's own reset time, a `404` retires the model for an hour, a bad key tries your next key, an empty reply tries another model. Your tool sees one normal `200` ([full table](#how-it-works)). |
| **Prebuilt for the boards agents run on** | Pi Zero and Pi 1 (`armv6`), 32-bit Pi OS (`armv7`), RISC-V (`riscv64`), plus arm64, amd64, macOS and Windows, as archives and `.deb`/`.rpm`/`.apk`. One `curl \| sh` picks the right one. |
| **One 9 MB binary** | Static Go, no runtime, no database. |
| **About 11 MiB of RAM when idle** | With the full bundled catalog of about 1,150 models loaded; 13.7 MiB on a Raspberry Pi Zero 2 W with five providers' keys. Requests, provider answers and the cache are each capped at 16 MB, so it fits beside an agent on a 512 MB board. |
| **Under 0.5 ms to route a request** | On one Jetson Orin Nano core with a 3000-model catalog, 25× faster than v0.1.8 ([#42](https://github.com/kaiser-data/free-llm-proxy-router/pull/42), [#111](https://github.com/kaiser-data/free-llm-proxy-router/pull/111)). |
| **A 429 adds under a millisecond** | The next free model answers and your tool sees a normal `200` ([benchmark](#what-failover-costs-you)). |
| **Official free tiers only** | The API keys providers hand out. No OAuth tricks, no reused consumer sessions, no credit card. |
| **About 10.8k lines of Go** | Readable in an afternoon. CI runs all tests under the race detector. |

<sub>Measured on v0.1.20 (18 Dec 2026). Binary sizes are the published release assets: 8.3 MB (riscv64) to 9.4 MB (amd64). Idle RAM on `linux/arm64` (Jetson Orin Nano, median of 5 runs, 20 Dec 2026). Routing time on one Jetson Orin Nano core, which is much faster than a Pi Zero. Model counts from the catalog scan of 28 Dec 2026.</sub>

## The idea

Groq, OpenRouter, Google AI Studio, NVIDIA and Hugging Face all give away LLM inference on official API keys. Each tier is generous on its own, but small: a few requests per minute, a daily cap, models that disappear without notice. A script or a coding agent that leans on one of them stops working by the afternoon. Wiring all of them together by hand means juggling base URLs, model names, rate-limit headers and cooldowns in every tool.

This proxy does that once, locally, for every tool you use.

| Without | With |
|---|---|
| One provider's 429 stops your agent mid-task | The request moves on to the next free model; your agent sees a normal 200 |
| A model gets retired and your config breaks | A 404 puts that model on cooldown and the next one answers |
| Every tool needs its own key, base URL and model name | Every tool points at `localhost:8080/v1` and asks for `auto` |
| You keep your own list of which models are free this week | [`FREE_MODELS.md`](FREE_MODELS.md) is rebuilt every week by scanning the providers' model APIs |
| Quotas reset at different times, and you track them in your head | Per-model cooldowns, reliability scores and daily usage are tracked for you; scores and usage also survive a restart |

## How it works

1. **Your tool** sends a normal OpenAI chat request, with `model` set to `auto`, a strategy (`coding`, `speed`, `long_context`…), an agent profile, or a specific model.
2. **The strategy** ranks the free models in the catalog, for example *"largest context window first"* or *"fastest provider first"*.
3. **The fallback chain** tries them in order. It skips models on cooldown and moves on when a provider fails.

   | Upstream says | The proxy does |
   |---|---|
   | `429` rate limited | cools down that model on that key until the provider's reset time, and retries it at once with your next key if you have several |
   | `400` bad request | skips that provider for this request (also `413`/`422`, and a moderation `403`). If the error blames the model itself (decommissioned, not a chat model), that model sits out for an hour and the provider's next model is tried at once |
   | `404` model not found | cools down that model for an hour |
   | `401`/`403` bad key | cools down that key for ten minutes and tries your next key; the provider sits out only when no key works |
   | `403` from an aggregator about one model (consent needed, upstream out of credit) | cools down only that model and tries the next one; the key stays in use |
   | error inside a `200` stream | handled like the same status sent as a plain response, as long as no content has been sent yet |
   | `5xx` server error | rests that model for 30 seconds and lowers the provider's reliability score |
   | nothing (timeout, connection lost) | tries the next model. Once another provider answers, the silent model rests for 5 minutes and its provider's reliability score drops |
   | a provider cannot be reached | skips all its models at once, for 30 seconds if another provider answers. It does not count towards `max_attempts` |
   | no provider can be reached | blames your network, not the models: nothing is cooled down, so the best model answers again as soon as the network is back |
   | `200` with no content | tries another model; an empty reply cut off by `max_tokens` is kept only as a last resort |
4. **The first good answer** goes back to your tool. With `stream: true` the provider's own SSE stream is passed through token by token: the chain still falls back on anything that fails before the first content chunk (an error status, an error event, an empty stream, a dropped connection), then commits to that provider.
5. **If every free model fails**, `fallback.max_attempts` upstream calls have failed (default 5; `0` means no cap, so every ranked provider is tried; each provider gets at most `fallback.max_models_per_provider` models, default 3, `0` for all of them; with `fallback.min_providers: N`, off by default, providers not tried yet still get one model each after that, until N providers were tried), or `fallback.request_timeout` (90 s) passes, you get `503` with a `Retry-After` header, never a fake answer. If the request itself was rejected (`400`/`413`/`422`) by every provider that was called, and none was merely skipped for a cooldown (or two different providers rejected it), you get that error instead, since retrying would not help.

## Why not another gateway?

[FreeLLMAPI](https://github.com/tashfeenahmed/freellmapi) is the big one for free tiers: more providers, a dashboard, encrypted keys, images and audio, on Node.js with SQLite. LiteLLM and [OmniRoute](https://github.com/diegosouzapw/OmniRoute) are great when you want hundreds of providers, paid-key budgets and a web dashboard. Small Go gateways such as [llmhop](https://github.com/mirkolenz/llmhop) and [tiny-llm-gate](https://github.com/nSimonFR/tiny-llm-gate) are great in front of models you run or list yourself; tiny-llm-gate reports an even smaller binary and idle RAM than this one. **This project is the small one that brings the free models with it** and routes around their rate limits, without a runtime or a database:

| | free-llm-proxy-router | Full AI gateways |
|---|---|---|
| Install | one static binary, about 9 MB | Node or Python runtime, Docker, often a database |
| Scope | **free tiers only**: official, recharging, no card | paid, free and subscription logins |
| Terms of service | official API keys only, no OAuth or session reuse | some route through consumer subscriptions |
| Code you have to trust | about 10.8k lines of Go (tests not counted), readable in an afternoon | very large codebases |
| Free-model catalog | discovered from the providers' model APIs, [refreshed weekly](FREE_MODELS.md) | curated lists |
| Prebuilt for | Linux (amd64, arm64, armv6 for the Pi Zero, armv7, riscv64), macOS, Windows; benchmarked on a Mac, a Jetson Orin Nano and a Pi Zero 2 W so far | servers |

**OpenRouter is not an alternative but one of the providers.** Its free models are in the catalog, and the proxy uses OpenRouter's own `models[]` fallback and its `openrouter/free` router as the last resort. On its own, OpenRouter's free tier is one daily quota. Here it is one of 12 providers, and a 429 from it moves the request on to Groq, Gemini or NVIDIA.

## What's new

Latest release: [**v0.1.24**](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.24) (30 Dec 2026). Full notes on the [releases page](https://github.com/kaiser-data/free-llm-proxy-router/releases); credits in [Contributors](#contributors).

- **Fallback keeps going where it used to give up.** A short Groq limit no longer rests a model until the daily reset. A prompt that is too long for one model goes to larger ones. One rejected key no longer rests its whole provider, `openrouter/free` really is asked last, and `parallel` reaches every provider ([#137](https://github.com/kaiser-data/free-llm-proxy-router/pull/137)). Prompts sent as text parts are now counted, so they no longer go to models that are too small ([#136](https://github.com/kaiser-data/free-llm-proxy-router/pull/136)).
- **Updating the model list no longer loses models.** `free-llm-scan update` keeps the models of a provider that is down or has no key, and keeps context windows and tool support when models.dev is down ([#138](https://github.com/kaiser-data/free-llm-proxy-router/pull/138)). Providers you remove from your config are dropped ([#140](https://github.com/kaiser-data/free-llm-proxy-router/pull/140)).
- **You always see which model answered,** in `X-Used-Model` and in the log, also for cached answers and models you name yourself ([#135](https://github.com/kaiser-data/free-llm-proxy-router/pull/135)).
- **Safer logs and scans.** The normal log no longer contains the text of rejected requests, which can quote your prompt ([#139](https://github.com/kaiser-data/free-llm-proxy-router/pull/139)). Text from outside can't forge log lines, and a provider's model list is read only up to 16 MB ([#144](https://github.com/kaiser-data/free-llm-proxy-router/pull/144)).
- **376 free models from 13 providers** (was 390 from 14), plus 721 on a free monthly credit. Api.Airforce now marks all its models as paid ([#132](https://github.com/kaiser-data/free-llm-proxy-router/pull/132)), and models that ModelScope lists twice count once ([#145](https://github.com/kaiser-data/free-llm-proxy-router/pull/145)).
- **Removed:** `free-llm-scan refresh-llm`. Use `free-llm-scan update`, and change any cron job that calls the old command ([#139](https://github.com/kaiser-data/free-llm-proxy-router/pull/139)).

In [v0.1.23](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.23) (23 Dec 2026):

- **Copes when a free tier disappears.** Mistral's free plan no longer includes API use: every chat request is answered with `402 Payment Required`. The proxy now rests such a key for an hour and tries the next one, or skips the provider. Before, one request could spend up to three attempts on it. If only one model costs money, only that model rests ([#129](https://github.com/kaiser-data/free-llm-proxy-router/pull/129)).
- **390 free models from 14 providers:** Mistral is no longer listed as free. If you pay for it, its block is still in [`configs/config.example.yaml`](configs/config.example.yaml), commented out.

<details>
<summary>Earlier releases: v0.1.9 to v0.1.22</summary>

In [v0.1.22](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.22) (22 Dec 2026):

- **Back at once after a network drop.** When no provider can be reached, the proxy now blames the network and cools nothing down, so the best model answers as soon as the network returns. Before, models tried while offline sat out for five minutes ([#126](https://github.com/kaiser-data/free-llm-proxy-router/pull/126)).
- **A full answer cache no longer slows the proxy down:** 166 → 2,010 requests per second with 16 clients and 16 KB prompts on a Jetson Orin Nano (four cores). Only a busy, shared proxy fills its cache. Peak memory under that load rose from 69 to 94 MiB; [`GOMEMLIMIT`](#run-it-on-a-10-board) keeps it low ([#127](https://github.com/kaiser-data/free-llm-proxy-router/pull/127)).
- **420 free models instead of 426:** six Mistral OCR models cannot chat and are filtered out. The start-up log now counts free models and monthly-credit models separately ([#125](https://github.com/kaiser-data/free-llm-proxy-router/pull/125)).

In [v0.1.21](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.21) (21 Dec 2026):

- **`similar` ranking about 10× faster:** 2.50 ms → 236 µs per request, 1372 → 3 allocations, on one Jetson Orin Nano core. Model families and lowercased IDs are worked out once when the catalog loads ([#116](https://github.com/kaiser-data/free-llm-proxy-router/pull/116), [#120](https://github.com/kaiser-data/free-llm-proxy-router/pull/120)).
- **See when a request fell back:** a new `X-Fallback-Attempts` header says how many upstream calls a request needed, when it took more than one ([#118](https://github.com/kaiser-data/free-llm-proxy-router/pull/118)).
- **Bundled model list of 21 Dec 2026:** 426 free models across 15 providers plus 690 on a free monthly credit.

In [v0.1.20](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.20) (18 Dec 2026):

- **A fifth smaller: 8.9 MB instead of 11.4 MB** (`darwin/arm64`; 8.7 MB on `linux/arm64`, 9.2 MB on `linux/armv6`). Newer viper, cobra and fsnotify releases dropped most of their dependencies, and the proxy now uses one YAML library instead of two ([#108](https://github.com/kaiser-data/free-llm-proxy-router/pull/108), [#112](https://github.com/kaiser-data/free-llm-proxy-router/pull/112)).
- **Faster routing, same choices.** Ranking no longer copies every catalog entry per request: 530 → 474 µs per request with the default strategy and 716 → 544 µs for `long_context` ranking, on one Jetson Orin Nano core (18 Dec 2026). Every strategy picks the same models in the same order as before ([#111](https://github.com/kaiser-data/free-llm-proxy-router/pull/111)).

In [v0.1.19](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.19) (18 Dec 2026):

- **An empty key in one `.env` file no longer switches a provider off.** An empty `GROQ_API_KEY=` line, for example one copied from `.env.example`, used to hide the real key in a later env file. Empty values are now skipped ([#104](https://github.com/kaiser-data/free-llm-proxy-router/pull/104), fix by [@BenediktChlopik](https://github.com/BenediktChlopik)).
- **Bundled model list from the first refresh scanned with API keys** (17 Dec 2026): 437 free models across 15 providers plus 713 on a free monthly credit. Models that Groq and Mistral no longer serve for free are gone, so the proxy stops trying them.
- Building from source now needs Go 1.25 or newer. Release binaries, packages and images are unaffected.

In [v0.1.18](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.18) (13 Dec 2026):

- **Models that certainly can't serve a request are skipped, even with no filters configured.** A request with tools skips models known not to support tools, and a model whose known context window is smaller than the prompt is skipped. Models with no data are still tried, so these checks never empty the list on their own. Configuring `context-fit` or `tool-calling` replaces the matching check. Without configured filters and tools, the check costs about 1 µs per request on the 1,134-model catalog (Apple M2, 13 Dec 2026) ([#96](https://github.com/kaiser-data/free-llm-proxy-router/pull/96), from [#56](https://github.com/kaiser-data/free-llm-proxy-router/issues/56) by [@BenediktChlopik](https://github.com/BenediktChlopik)).
- **Tool support for most models, not just OpenRouter's.** `free-llm-scan update` now records whether each model can call tools (and whether it takes images) from [models.dev](https://models.dev), so the `tool-calling` filter can skip models known not to support tools instead of treating them as unknown. On the bundled catalog that is 770 of 1,150 models (664 with tools, 106 without; refresh of 17 Dec 2026), up from the 13 OpenRouter lists. When models.dev providers disagree about a model, it stays unknown ([#95](https://github.com/kaiser-data/free-llm-proxy-router/pull/95), asked for in [#56](https://github.com/kaiser-data/free-llm-proxy-router/issues/56) by [@BenediktChlopik](https://github.com/BenediktChlopik)).
- **Optional error log.** `proxy.error_log: <path>` writes every failed upstream call (provider, model, status, reason, error message) to a JSONL file, so you can see which models fail and why without reading the full log. Off by default ([#94](https://github.com/kaiser-data/free-llm-proxy-router/pull/94), asked for in [#54](https://github.com/kaiser-data/free-llm-proxy-router/issues/54) by [@BenediktChlopik](https://github.com/BenediktChlopik)).

In [v0.1.17](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.17) (12 Dec 2026):

- **Multi-turn chats no longer fail when they fall over to Groq.** Groq answers 400 when an earlier assistant message carries `reasoning_content`, `reasoning_details` or `annotations`, fields that reasoning models on other providers return and clients send back. The proxy now drops those three fields from requests to Groq only, and keeps `reasoning`, which Groq accepts (checked 12 Dec 2026) ([#92](https://github.com/kaiser-data/free-llm-proxy-router/pull/92), reported in [#54](https://github.com/kaiser-data/free-llm-proxy-router/issues/54) by [@BenediktChlopik](https://github.com/BenediktChlopik)).

In [v0.1.16](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.16) (12 Dec 2026):

- **Router models named `auto` or `free` no longer borrow another provider's context window.** Their window depends on whichever model the router picks, so `free-llm-scan update` only fills it from the router's own models.dev entry and otherwise leaves it at 0. Before, iteracompute `Auto` and bazaarlink `auto` got a wrong 32,000 tokens from another provider's listing ([#88](https://github.com/kaiser-data/free-llm-proxy-router/pull/88)).
- **Onomeo is removed.** Every Onomeo URL answers 404 "Application not found" (checked 11 Dec 2026). The entry was already disabled; if your own `config.yaml` still has an `onomeo` entry, delete it ([#89](https://github.com/kaiser-data/free-llm-proxy-router/pull/89)).

In [v0.1.15](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.15) (10 Dec 2026):

- **`free-llm-scan update --no-enrich` skips the models.dev lookup**, for offline or air-gapped scans. Without the flag, an unreachable or silent models.dev is now given up on sooner (5 s to connect, 5 s for TLS, 10 s for a first response, instead of one 30 s budget), and the scan carries on without it (follow-up to [#78](https://github.com/kaiser-data/free-llm-proxy-router/pull/78), suggested by [@zedtux](https://github.com/zedtux)).

In [v0.1.14](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.14) (9 Dec 2026):

- **Config now lives in `~/.config/free-llm-proxy-router/`** (`$XDG_CONFIG_HOME/free-llm-proxy-router/` if set). The old `~/.free-llm-proxy-router/` is still read, with a one-line log hint to move it; new files are written to the new directory ([#82](https://github.com/kaiser-data/free-llm-proxy-router/pull/82), from [#50](https://github.com/kaiser-data/free-llm-proxy-router/pull/50) by [@BenediktChlopik](https://github.com/BenediktChlopik)).
- **GitHub Models is removed.** GitHub [retired the service](https://docs.github.com/en/github-models) on 30 July 2026. If your own `config.yaml` still has a `github-models` entry, delete it or set `enabled: false`, so no fallback attempt is spent on it.
- **`free-llm-scan update` fills missing context windows** from [models.dev](https://models.dev), so `context-fit` and `long_context` can size models whose provider lists no window: 545 of 830 in the bundled catalog (15 Dec 2026). It uses the provider's own entry if there is one, also where models.dev names the provider differently ([#84](https://github.com/kaiser-data/free-llm-proxy-router/pull/84)), otherwise the smallest window listed ([#78](https://github.com/kaiser-data/free-llm-proxy-router/pull/78), by [@zedtux](https://github.com/zedtux)).
- **`fallback.max_models_per_provider` sets how many models of one provider a request tries** before moving on (default 3, as before; `0` walks every ranked model of the provider) ([#77](https://github.com/kaiser-data/free-llm-proxy-router/pull/77), by [@zedtux](https://github.com/zedtux)).

In [v0.1.13](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.13) (4 Dec 2026):

- **OpenRouter's daily free quota is respected.** When it runs out, every OpenRouter model on that key waits until the 00:00 UTC reset instead of being tried one by one; other keys stay usable ([#72](https://github.com/kaiser-data/free-llm-proxy-router/pull/72), from [#58](https://github.com/kaiser-data/free-llm-proxy-router/pull/58) by [@zedtux](https://github.com/zedtux)).
- **A 429 without a retry hint cools the model for 30 s**, not 5 s, so a spent per-minute window is not retried in the same minute. An explicit `Retry-After` is still used as sent ([#71](https://github.com/kaiser-data/free-llm-proxy-router/pull/71), from [#59](https://github.com/kaiser-data/free-llm-proxy-router/pull/59) by [@zedtux](https://github.com/zedtux)).
- **Provider hosts are looked up on start and reload**, in the background, so with a caching resolver the first request skips a cold DNS lookup: 19–55 ms cold vs 1–2 ms cached on a Jetson Orin Nano with systemd-resolved (4 Dec 2026). Without a caching resolver nothing changes; see [Honest limits](#honest-limits) ([#74](https://github.com/kaiser-data/free-llm-proxy-router/pull/74), from [#55](https://github.com/kaiser-data/free-llm-proxy-router/pull/55) by [@BenediktChlopik](https://github.com/BenediktChlopik)).

In [v0.1.12](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.12) (3 Dec 2026):

- **A stalled stream fails over in seconds, not after the full timeout.** `fallback.first_token_timeout` (10 s in the example config, off by default) moves on when a streaming provider sends no content token for that long. Reasoning chunks restart the clock, so a thinking model is not cut off. At `500ms`, a stall cost 529 ms instead of 2031 ms at p50 on one Jetson Orin Nano core, with no change for healthy requests (1 Dec 2026, [docs](docs/first-token-timeout.md), [#66](https://github.com/kaiser-data/free-llm-proxy-router/pull/66)).

In [v0.1.11](https://github.com/kaiser-data/free-llm-proxy-router/releases/tag/v0.1.11) (29 Nov 2026):

- **No open port without a token (breaking).** On a non-loopback host the proxy refuses to start unless `PROXY_AUTH_TOKEN` / `proxy.auth_token` is set, or you opt out with `--allow-no-auth`. The Docker image already opts out ([#61](https://github.com/kaiser-data/free-llm-proxy-router/pull/61)).
- **Cut-off streams are flagged.** A provider that closes a stream before `[DONE]` or a `finish_reason` now ends it with a `stream_interrupted` error event, never a silently truncated answer ([#64](https://github.com/kaiser-data/free-llm-proxy-router/pull/64)).
- **`fallback.max_attempts: 0` tries every model** ([#51](https://github.com/kaiser-data/free-llm-proxy-router/pull/51), [#65](https://github.com/kaiser-data/free-llm-proxy-router/pull/65), by [@BenediktChlopik](https://github.com/BenediktChlopik)).
- **`long_context` ranks by prompt + reply fit** ([#53](https://github.com/kaiser-data/free-llm-proxy-router/pull/53)).
- **Failover benchmark:** `make bench-failover` measures what a failing provider costs ([#62](https://github.com/kaiser-data/free-llm-proxy-router/pull/62)).

From v0.1.9: 24× faster routing ([#42](https://github.com/kaiser-data/free-llm-proxy-router/pull/42)), model filters for context size and tool calling ([#38](https://github.com/kaiser-data/free-llm-proxy-router/pull/38)), and a 16 MB memory ceiling for answers and cache ([#43](https://github.com/kaiser-data/free-llm-proxy-router/pull/43)).

</details>

## Use it with your tools

Anything that speaks the OpenAI API works. Point it at the proxy and use any API key, because the proxy holds the real ones:

```bash
export OPENAI_BASE_URL=http://localhost:8080/v1   # OpenAI SDKs, LangChain, most CLIs
export OPENAI_API_BASE=http://localhost:8080/v1   # older tools, e.g. aider
export OPENAI_API_KEY=unused                      # or your proxy.auth_token
```

In GUI tools (Continue, Cline, Open WebUI, LibreChat…), add an "OpenAI-compatible" provider with base URL `http://localhost:8080/v1`. `GET /v1/models` lists `auto`, every strategy, your agent profiles and all free models, so they show up in model pickers.

## Built with it

Running this behind an agent, a bot, a home-lab service or a board in a drawer? **Show it.** Open a [showcase issue](https://github.com/kaiser-data/free-llm-proxy-router/issues/new?template=showcase.yml) with what you built, the board or machine it runs on, and which strategy you use. Projects that people share land in this list, and real setups decide what gets built next.

- **[bun-engine](https://github.com/BenediktChlopik/bun-engine)** by [@BenediktChlopik](https://github.com/BenediktChlopik): runs a 35B model with a 256K window on a PC with a 6 GB graphics card. When several agents work in parallel, this proxy joins as the model `freellm`, so the local model and the free tiers share one address. The test with real keys is still to come ([#153](https://github.com/kaiser-data/free-llm-proxy-router/issues/153)).
- **[ZeroClaw on a Raspberry Pi Zero 2 W](https://github.com/kaiser-data/zeroclaw-pizero-setup)** (our own setup, [story on Medium](https://medium.com/@kaiserdata/my-ai-assistant-fits-in-50-mb-of-ram-1d393bd48cfa)): a personal assistant on Telegram that takes text and voice messages, searches the web, calculates and keeps notes. The [ZeroClaw](https://github.com/zeroclaw-labs/zeroclaw) agent and this proxy (strategy `auto`) share one 512 MB board and together used about 50 MiB while chatting. When we made the first provider answer `429`, the agent still had its reply 1.6 s after it started. Voice recordings go from ZeroClaw straight to Groq, not through this proxy. The bot is set up for one user, without shell or file access.<br><sub>Proxy v0.1.21, ZeroClaw 0.9.1, measured from the command line, one run each, 21 Dec 2026. Voice messages: Telegram, 23 Dec 2026.</sub>

## Run it on a $10 board

Agents now run on a Pi Zero or a Sipeed RISC-V board. They still need a model API, and a single free tier runs dry fast. Run this proxy **on the same board** and the agent gets every free tier you have, with fallback, through one local endpoint on `localhost:8080/v1`.

Example: [PicoClaw](https://github.com/sipeed/picoclaw) takes it as a custom OpenAI-compatible provider in its `config.json` ([PicoClaw's provider docs](https://github.com/sipeed/picoclaw/blob/main/docs/guides/providers.md)):

```json
{
  "model_list": [
    {
      "model_name": "free",
      "provider": "openai",
      "model": "auto",
      "api_base": "http://localhost:8080/v1",
      "api_keys": ["unused"]
    }
  ],
  "agents": { "defaults": { "model_name": "free" } }
}
```

Use `"model": "coding"`, `"speed"` or any other [strategy](#pick-a-strategy) in place of `auto`.

| | Measured |
|---|---|
| Binary | about 9 MB, static, no runtime (`CGO_ENABLED=0`; v0.1.20 release: 8.9 MB on `darwin/arm64`, 8.7 MB on `linux/arm64`, 9.2 MB on `linux/armv6`, 8.3 MB on `linux/riscv64`; v0.1.19 was 11.1–11.7 MB) |
| Memory | 11.2 MiB resident when idle (`linux/arm64` release-flag build of `main`, bundled catalog of 1,150 models loaded, no keys; median of 5 runs, range 10.6–11.7 MiB, Jetson Orin Nano, 20 Dec 2026). On a Raspberry Pi Zero 2 W with five providers' keys: 13.7 MiB (v0.1.21, median of 5 starts, 21 Dec 2026) |
| Routing overhead | 0.47 ms and 158 KB per request on one Jetson Orin Nano core, 3000-model catalog, default strategy (`BenchmarkChatCompletions_Buffered`, median of 6 runs, 18 Dec 2026; was 12 ms and 2.5 MB in v0.1.8) |
| Memory ceiling | requests, provider answers and the response cache are each capped at 16 MB |
| Prebuilt for | `linux/arm` v6 (Pi Zero, Pi 1), v7 (32-bit Pi OS, LicheePi), `linux/riscv64` (LicheeRV Nano), `linux/arm64`, `amd64`, as archives and `.deb`/`.rpm`/`.apk` |

### What failover costs you

How long a client waits for its first token when the first provider fails. Two local upstreams, the first one failing, 400 streaming requests per row, 16 concurrent clients, upstream first token after 25 ms, first-provider timeout 2 s (8-core Apple Silicon Mac, 27 Nov 2026):

| First provider | Completed | p50 TTFT | p95 TTFT | p99 TTFT |
|---|---|---|---|---|
| no proxy (direct to upstream) | 100% | 26.2 ms | 26.6 ms | 26.7 ms |
| healthy | 100% | 26.7 ms | 28.1 ms | 29.9 ms |
| returns 429 | 100% | 27.1 ms | 28.0 ms | 31.1 ms |
| stalls before its first token | 100% | 2028 ms | 2032 ms | 2036 ms |

Each request starts with no health history here, so every one of them pays the fallback. In a running proxy the first failures put the provider on cooldown: after a 429, 11 of 400 requests still reached it; after a stall, 16 did (one per client in flight), and p95 fell back to 33 ms. A 429 costs about half a millisecond. A stall costs the provider's `timeout`, because the proxy cannot tell a slow first token from none, unless `fallback.first_token_timeout` is set (10 s in the example config): then a stream with no content token for that long moves on, and every reasoning chunk restarts the clock so a thinking model is not cut off. With `first_token_timeout: 500ms` in the same run, a stall cost 528 ms at p50 instead of 2028 ms; the healthy and 429 rows did not change. How to pick a value and what it costs: [docs/first-token-timeout.md](docs/first-token-timeout.md). Reproduce with `make bench-failover` (knobs: `FAILOVER_BENCH_N`, `_CONC`, `_TIMEOUT`, `_UPSTREAM_TTFT`, `_FIRST_TOKEN`).

The [install script](#install) picks the right archive on the board itself. For `mipsle`, `loong64` or other targets, cross-compile from any machine with Go and copy the result over:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=mipsle go build -ldflags="-s -w" -o free-llm-proxy ./cmd/free-llm-proxy
scp -r free-llm-proxy configs/ user@board.local:~/free-llm-proxy-router/   # keep configs/ next to the binary
```

**Keep memory low on a small board** with Go's own memory limit. Set it where you start the proxy:

```bash
GOMEMLIMIT=48MiB ./free-llm-proxy        # systemd: Environment=GOMEMLIMIT=48MiB
```

Under heavy load with a full cache, the peak stayed at 51 MiB instead of 94, and the proxy handled 1,145 requests per second instead of 2,010 (16 clients, 16 KB prompts, Jetson Orin Nano with four cores, one run each, 22 Dec 2026). It is a soft limit: Go cleans up more often near it, so don't set it much lower.

On an SD card, `proxy.log_level: "warn"` drops the per-request log lines.

To see which providers and models fail and why, set `proxy.error_log` to a file path. Each failed upstream call becomes one JSON line with time, provider, model, HTTP status, the proxy's reason, the estimated prompt size (`est_prompt_tokens`), whether the request had tools (`had_tools`) and the first 500 characters of the error body; the file rotates to `<file>.1` at 5 MB. The estimate is rough, about four bytes of message text per token, and leaves out images and tool definitions. The body can quote part of your request, so keep the file private (it is created with mode 600). For the same reason the normal log leaves out the text of rejected requests (400, 413, 422 and moderation 403).

## Pick a strategy

Put a strategy name in the `model` field, or set the default in `config.yaml`:

| Strategy | Picks | Good for |
|---|---|---|
| `auto` / `adaptive` | reliability-weighted ranking that adjusts over time | everyday use |
| `performance` | the largest model available | hard questions |
| `speed` | fastest providers first (Groq) | chat, autocomplete |
| `volume` | highest daily request limits | batch jobs |
| `coding` | models with code capability | coding agents |
| `long_context` | largest context window first (small prompts can rank quality-first, off by default) | long documents |
| `balanced` | 14–79B models | quality per token |
| `small` / `tiny` | 3–13B / under 3B models | low latency |
| `reliable` | highest measured success rate | unattended scripts |
| `economical` | recharging free tiers before credit-based ones | saving credits |
| `similar` | the same model family as a reference model | consistency |
| `parallel` | the fastest model of each provider, fastest providers first, tried in turn | spreading load across providers |

**Agent profiles** bundle a strategy or a pinned model with defaults, so each tool can ask for its own name. The bundled config defines `coding`, `summariser`, `reliable`, `long-context` and `precise`:

```yaml
proxy:
  agents:
    coding:
      strategy: "coding"
      defaults: { temperature: 0.2, max_tokens: 8192 }   # client values win
    summariser:
      strategy: "volume"
      overrides: { max_tokens: 512 }                      # always applied
```

A pinned model that has left the free catalog falls back to the profile's strategy instead of failing.

**Filters** drop models that cannot serve a request before the strategy ranks the rest ([#13](https://github.com/kaiser-data/free-llm-proxy-router/issues/13)):

```yaml
proxy:
  filters:
    - name: context-fit      # prompt + max_tokens, times margin, must fit the context window
      margin: 1.2
    - name: tool-calling     # requests with tools skip models known not to support them
      unknown: keep          # keep (default) or drop models without that metadata
```

Two checks run even without any `filters:` entry: requests with tools skip models known not to support tools, and models whose known context window is smaller than the prompt are skipped. Unknown models are kept; configuring `context-fit` or `tool-calling` replaces the matching check with your settings. A model you name yourself, in the request or in an agent profile, is asked without these checks; they apply again if it fails and the proxy picks another one.

With `fall_through: true` on a filter, a request it would leave without any model is not refused: that filter is switched off for this one request and the log says so. That way a strict setting such as `margin: 2` or `unknown: drop` becomes a preference. The two built-in checks keep running, so a model known not to fit is still never chosen. It is off by default.

Tool support comes from OpenRouter's own model list, or else from models.dev (filled in by `free-llm-scan update`); a model neither one covers is "unknown". If no model is left, the `openrouter/free` router still runs where unknowns are kept (with `require_parameters` for tool requests); otherwise the client gets a `400 no_model_fits_request`, since a retry would fail the same way. Filters are checked at startup and on reload, so a typo stops the proxy instead of failing requests.

## Providers

One key is enough to start, and every extra key adds capacity. Groq and OpenRouter are a good first pair: Groq is fast, OpenRouter has free models from many labs. The providers that are on by default serve **about 330 free models** (scan of 28 Dec 2026). [`FREE_MODELS.md`](FREE_MODELS.md), refreshed every Monday, has the current count. The providers with a free monthly credit (Vercel AI Gateway, BazaarLink and others) and a few smaller free ones ship disabled. **These providers are on by default and stay idle until their key is set:**

| Provider | Free models (scan of 28 Dec 2026) | Key env var | Get a key |
|---|---:|---|---|
| Groq | 4 | `GROQ_API_KEY` | [console.groq.com/keys](https://console.groq.com/keys) |
| OpenRouter | 15 | `OPENROUTER_API_KEY` | [openrouter.ai/settings/keys](https://openrouter.ai/settings/keys) |
| Google AI Studio (Gemini) | 27 | `GEMINI_API_KEY` | [aistudio.google.com/app/apikey](https://aistudio.google.com/app/apikey) |
| Hugging Face | 46 | `HF_API_KEY` | [huggingface.co/settings/tokens](https://huggingface.co/settings/tokens) |
| NVIDIA NIM | 24 | `NVIDIA_API_KEY` | [build.nvidia.com](https://build.nvidia.com) |
| UnoRouter, LLM7, Api.Airforce, ModelScope, Hetzner | see [list](FREE_MODELS.md) | see [`.env.example`](.env.example) | aggregators and smaller free tiers |

About 25 more providers ship **disabled** in [`configs/config.example.yaml`](configs/config.example.yaml): gateways that also sell paid models, credit-based tiers, keyless endpoints and local servers (Ollama, LM Studio, llama.cpp…). Each has a comment saying why. Mistral is no longer among the free ones: its free plan [does not include API use](https://docs.mistral.ai/admin/billing-usage/usage-limits.md) any more (checked 22 Dec 2026). Neither is Cerebras: new accounts get [$5 of trial credit for 30 days](https://inference-docs.cerebras.ai/support/rate-limits) and need a payment method (checked 2 Jan 2027). Review one, then set `enabled: true`. For a gateway that mixes free and paid models, set `discovery.free_markers` (an ID suffix such as `:free`) or `discovery.free_detect_field` / `free_detect_value` (a field such as `isFree`), so that only its free models are cataloged.

Several keys per provider are pooled automatically, for example a free and a paid one: add `GEMINI_API_KEY_2`, `GEMINI_API_KEY_3`… and on a 429 the proxy retries the same model with the next key. Please don't open extra accounts to get around a limit: Groq [forbids it](https://console.groq.com/docs/legal/ai-policy), and at OpenRouter it [changes nothing](https://openrouter.ai/docs/api/reference/limits). A key from another provider helps more. Free tiers change often, so check each provider's own terms.

## Install

| | Command |
|---|---|
| **Install script** (Linux, macOS) | `curl -fsSL https://raw.githubusercontent.com/kaiser-data/free-llm-proxy-router/main/scripts/install.sh \| sh` ([read it first](scripts/install.sh)) |
| **Docker** (amd64, arm64) | `docker run --rm -p 127.0.0.1:8080:8080 -e GROQ_API_KEY=gsk_... ghcr.io/kaiser-data/free-llm-proxy-router:latest` |
| **Debian, Fedora, Alpine** | `.deb`, `.rpm` and `.apk` on the [releases page](https://github.com/kaiser-data/free-llm-proxy-router/releases/latest) |
| **Archive** (Linux, macOS, Windows) | `.tar.gz` / `.zip` on the [releases page](https://github.com/kaiser-data/free-llm-proxy-router/releases/latest); keep `configs/` next to the binaries |
| **From source** | `git clone … && make build` (binaries land in `bin/`) |
| **Go** | `go install github.com/kaiser-data/free-llm-proxy-router/cmd/free-llm-proxy@latest` (Go 1.25+; binary only, so pass `-c config.yaml`) |

Every package ships three binaries plus `configs/` (the provider definitions and the free-model catalog):

| Binary | Does |
|---|---|
| `free-llm-proxy` | the OpenAI-compatible proxy |
| `free-llm-scan` | discovers free models, probes them, exports `FREE_MODELS.md` |
| `free-llm-bench` | benchmarks every strategy across your providers |

<details>
<summary><b>Package install, step by step</b></summary>

```bash
VERSION=0.1.8
# Debian/Ubuntu
curl -LO https://github.com/kaiser-data/free-llm-proxy-router/releases/download/v$VERSION/free-llm-proxy-router_${VERSION}_amd64.deb
sudo dpkg -i free-llm-proxy-router_${VERSION}_amd64.deb      # or: sudo rpm -i …rpm / sudo apk add --allow-untrusted …apk

# macOS on Apple Silicon, from the archive
curl -LO https://github.com/kaiser-data/free-llm-proxy-router/releases/download/v$VERSION/free-llm-proxy-router_${VERSION}_darwin_arm64.tar.gz
tar xzf free-llm-proxy-router_${VERSION}_darwin_arm64.tar.gz && ./free-llm-proxy --help
```

</details>

### Keys and config

Keys are read from, first match wins:

1. environment variables (`export GROQ_API_KEY=...`)
2. `.env` in the working directory (see [`.env.example`](.env.example) for every supported key)
3. `~/.config/free-llm-proxy-router/.env` or `.secrets` (`$XDG_CONFIG_HOME/free-llm-proxy-router/` if set), which work from any directory

Config is read from `-c path`, `./config.yaml` or `~/.config/free-llm-proxy-router/config.yaml` (`$XDG_CONFIG_HOME/…` if set; the old `~/.free-llm-proxy-router/` is still read), and falls back to the bundled [`configs/config.example.yaml`](configs/config.example.yaml). Start it with `-c path/to/config.yaml` and most edits apply without a restart (`auth_token` and `host` need one). `bash scripts/setup.sh` writes a starter config to `~/.config/free-llm-proxy-router/`.

```yaml
proxy:
  strategy: "adaptive"   # default when a request says "auto"
  host: "127.0.0.1"      # "0.0.0.0" to expose it, and then set auth_token too
  port: 8080
  auth_token: ""         # when set, clients must send it as their API key
```

**It spends your quotas, so it listens on `127.0.0.1` by default.** To reach it from other machines, use `--host 0.0.0.0` *and* set a token. Without one it refuses to start on a non-loopback host; pass `--allow-no-auth` (or set `proxy.allow_no_auth: true`) only if access is already restricted, e.g. by a firewall or VPN. `PROXY_AUTH_TOKEN` in the environment or `.env` overrides `proxy.auth_token`, so the token never has to sit in a config file you might commit (`docker run -e PROXY_AUTH_TOKEN=…` works the same way). The Docker image listens on all interfaces inside the container, so publish its port to `127.0.0.1` as shown above.

### Keep the catalog fresh

```bash
./bin/free-llm-scan update        # rescan your providers, write the catalog
./bin/free-llm-scan export-md     # render it as a Markdown list
```

A provider that returns nothing (down, missing key) keeps its previous models. One that is no longer in your config loses them.

Context windows missing from a provider's own listing (ModelScope, …) are filled from [models.dev](https://models.dev) on every `update` — the smallest window on file wins when providers disagree (router models named `auto` or `free` only take their own provider's window), and models models.dev doesn't list stay at 0. The same lookup records tool-calling and image-input support in each model's metadata (`tool_call`, `vision`): the model's own provider block wins, otherwise only a value every provider agrees on is used, and OpenRouter's own `supported_parameters` is never overridden. Pass `--no-enrich` to skip the lookup (offline scans). Without the lookup, values already in the catalog are kept.

Or let one machine scan on a schedule and every other machine pull the result: see `catalog.git_sync` in the config. Before enabling a gateway that also sells paid models, check that its config entry sets `free_markers` or `free_detect_field` (see [Providers](#providers)); without one, the scan catalogs every model it lists.

## API

| Endpoint | Does |
|---|---|
| `POST /v1/chat/completions` | chat, streaming or not, routed through the fallback chain |
| `GET /v1/models` | `auto`, strategies, agent profiles and every free model |
| `GET /health` | liveness check |
| `GET /stats` | JSON counters since start (requests, cache hits, upstream attempts, fallbacks, errors), each provider's success rate and every active cooldown; needs the auth token if one is set |

| Response header | Means |
|---|---|
| `X-Used-Model` | the model that actually answered; also at the end of the request's log line |
| `X-Fallback-Attempts` | how many upstream calls it took, the answering one included; only sent when the first call did not answer |
| `X-Cache: HIT` | served from the short response cache (at most 16 MB): non-streaming requests without tools, with `temperature` 0 or unset and `n` ≤ 1 |
| `X-Proxy-Exhausted` + `Retry-After` | every free model failed (`503`); retry after that many seconds |

<details>
<summary><b>Architecture</b></summary>

```mermaid
sequenceDiagram
    participant T as Your tool
    participant P as free-llm-proxy
    participant S as Strategy
    participant A as Provider A
    participant B as Provider B
    T->>P: POST /v1/chat/completions {"model":"auto"}
    P->>S: rank the free catalog
    S-->>P: ranked models, cooled-down ones skipped
    P->>A: buffered request
    A-->>P: 429 Too Many Requests
    Note over P: cooldown until the reset time, rotate key
    P->>B: same request, next model
    B-->>P: 200
    P-->>T: 200 (or SSE chunks), X-Used-Model
```

```
cmd/
  free-llm-proxy/   the proxy server
  free-llm-scan/    free-model discovery, probing, FREE_MODELS.md export
  free-llm-bench/   strategy benchmark
pkg/
  proxy/            HTTP handlers, fallback chain, SSE re-emission, cache
  strategy/         the routing strategies
  catalog/          catalog model, persistence, hot reload, git sync
  scan/             one scanner per provider API
  ratelimit/        rate-limit header parsing, cooldowns, daily usage
  reliability/      per-provider success rates
  config/           config loading, key discovery, hot reload
configs/            bundled config and the free-model catalog
```

</details>

## Honest limits

- **Free tiers are small, and they change.** The proxy makes the most of them. It does not create capacity, and it is not a fit for production traffic with an SLA.
- **A stream that breaks after its first token cannot fall back.** The client already has part of the answer, so the stream ends with an SSE error event (`stream_interrupted`), never with a clean end that would look like a complete answer. That includes a provider that closes its connection cleanly before sending `[DONE]` or a `finish_reason`. Gemini is still buffered (its thought blocks are stripped from the full answer) and re-emitted as SSE.
- **The catalog can lag a provider's change by up to a week.** Models that vanish are cooled down on the first 404 and skipped.
- **A provider that stalls before its first token costs `fallback.first_token_timeout`** (10 s in the example config) before the fallback starts, or its full `timeout` (15–30 s) when that is off and for non-streaming requests, which have no first token to watch. After that the model is cooled down and skipped. A free model that is merely queued longer than `first_token_timeout` is dropped the same way; raise it if that costs you answers. See [First-token timeout](docs/first-token-timeout.md).
- **Local quota tracking is best-effort.** The proxy honours the providers' rate-limit headers, but under heavy concurrency a provider may still send the occasional 429, which simply triggers the fallback.
- **DNS pre-resolution only helps with a caching resolver.** On start and reload the proxy looks up every provider host in the background, so the first request finds the answer in the OS cache: 19–55 ms for a cold lookup vs 1–2 ms cached on a Jetson Orin Nano with systemd-resolved, 28–249 ms vs 1–5 ms on macOS (4 Dec 2026, `CGO_ENABLED=0` build as released). Go itself does not cache, so on a system without a caching resolver (Raspberry Pi OS without systemd-resolved, a minimal container) the first request still does a full lookup, and the cache only lasts as long as the record's TTL.

## Development

```bash
go test -race ./...
go vet ./...
make build
```

**Next:** ranking only the top candidates instead of the whole catalog · first-token benchmarks on a Pi Zero and a RISC-V board ([how to run them](docs/first-token-timeout.md#on-real-small-boards); results welcome).

## Contributors

Thank you to everyone who has helped make this better. Every report, review and pull request has shaped how the proxy behaves today.

- [@zedtux](https://github.com/zedtux):
  - free-model detection for gateways that mix free and paid models ([#34](https://github.com/kaiser-data/free-llm-proxy-router/pull/34));
  - the UnoRouter provider ([#36](https://github.com/kaiser-data/free-llm-proxy-router/pull/36)) and its consent and credit errors ([#35](https://github.com/kaiser-data/free-llm-proxy-router/pull/35));
  - context windows filled from models.dev ([#78](https://github.com/kaiser-data/free-llm-proxy-router/pull/78)) and a configurable per-provider model cap ([#77](https://github.com/kaiser-data/free-llm-proxy-router/pull/77));
  - OpenRouter's daily-quota handling ([#58](https://github.com/kaiser-data/free-llm-proxy-router/pull/58) → [#72](https://github.com/kaiser-data/free-llm-proxy-router/pull/72)) and a 30 s floor for hint-less 429s ([#59](https://github.com/kaiser-data/free-llm-proxy-router/pull/59) → [#71](https://github.com/kaiser-data/free-llm-proxy-router/pull/71));
  - `PROXY_AUTH_TOKEN` ([#31](https://github.com/kaiser-data/free-llm-proxy-router/pull/31)) and shorter cooldowns after a daily reset ([#32](https://github.com/kaiser-data/free-llm-proxy-router/pull/32));
  - a private request body for every provider attempt ([#25](https://github.com/kaiser-data/free-llm-proxy-router/pull/25)) and `max_completion_tokens` handling ([#18](https://github.com/kaiser-data/free-llm-proxy-router/pull/18));
  - Gemini thought signatures for multi-turn tool calls ([#30](https://github.com/kaiser-data/free-llm-proxy-router/pull/30)) and a tighter OpenRouter fallback ([#33](https://github.com/kaiser-data/free-llm-proxy-router/pull/33));
  - `long_context` ranking by prompt and reply fit ([#53](https://github.com/kaiser-data/free-llm-proxy-router/pull/53)).
- [@BenediktChlopik](https://github.com/BenediktChlopik):
  - config in the XDG directory, with a fallback to the old one ([#50](https://github.com/kaiser-data/free-llm-proxy-router/pull/50) → [#82](https://github.com/kaiser-data/free-llm-proxy-router/pull/82));
  - DNS pre-resolution for provider hosts on start and reload ([#55](https://github.com/kaiser-data/free-llm-proxy-router/pull/55) → [#74](https://github.com/kaiser-data/free-llm-proxy-router/pull/74));
  - **model filters** for context fit and tool calling ([#26](https://github.com/kaiser-data/free-llm-proxy-router/pull/26), merged in [#38](https://github.com/kaiser-data/free-llm-proxy-router/pull/38)), which started with their request for intelligent model routing ([#13](https://github.com/kaiser-data/free-llm-proxy-router/issues/13));
  - empty-completion detection, so a `200` with no content is never passed off as an answer ([#14](https://github.com/kaiser-data/free-llm-proxy-router/issues/14), [#16](https://github.com/kaiser-data/free-llm-proxy-router/pull/16), [#17](https://github.com/kaiser-data/free-llm-proxy-router/pull/17));
  - `fallback.max_attempts: 0` to try every model ([#51](https://github.com/kaiser-data/free-llm-proxy-router/pull/51) → [#65](https://github.com/kaiser-data/free-llm-proxy-router/pull/65)) and the fix for empty keys in `.env` files ([#104](https://github.com/kaiser-data/free-llm-proxy-router/pull/104));
  - new free providers ([#12](https://github.com/kaiser-data/free-llm-proxy-router/pull/12), [#15](https://github.com/kaiser-data/free-llm-proxy-router/pull/15));
  - the bug reports and requests behind the Groq replay fix ([#92](https://github.com/kaiser-data/free-llm-proxy-router/pull/92)), the error log ([#94](https://github.com/kaiser-data/free-llm-proxy-router/pull/94)) and tool support from models.dev with built-in fit checks ([#95](https://github.com/kaiser-data/free-llm-proxy-router/pull/95), [#96](https://github.com/kaiser-data/free-llm-proxy-router/pull/96)), in [#54](https://github.com/kaiser-data/free-llm-proxy-router/issues/54) and [#56](https://github.com/kaiser-data/free-llm-proxy-router/issues/56);
  - answering other users in the issue tracker ([#1](https://github.com/kaiser-data/free-llm-proxy-router/issues/1)).
- [@oomplay](https://github.com/oomplay): the first UnoRouter integration and the idea of canonical model aliases ([#2](https://github.com/kaiser-data/free-llm-proxy-router/pull/2)).
- [@Ludwik900](https://github.com/Ludwik900): the first bug report, a scan that found no models ([#1](https://github.com/kaiser-data/free-llm-proxy-router/issues/1)). It showed that a scan without a config still reported success with 0 entries.

## Acknowledgments

Free-tier limits and change tracking are informed by [cheahjs/free-llm-api-resources](https://github.com/cheahjs/free-llm-api-resources), the community reference for free LLM APIs.

---

<div align="center">

Built by [kaiser-data](https://github.com/kaiser-data) · MIT licensed · Issues and PRs welcome<br>
Keys stay in your environment or `.env`; never commit them.

</div>
