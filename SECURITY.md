# Security policy

## Reporting a vulnerability

Please report security problems privately, not in a public issue:
**[Report a vulnerability](https://github.com/kaiser-data/free-llm-proxy-router/security/advisories/new)** (GitHub private vulnerability reporting).

Include what you found, how to reproduce it, and the release tag or commit you run. You'll get an answer within 7 days. Once a fix is released, the advisory is published with credit to you, unless you'd rather stay anonymous.

## Supported versions

Only the latest release gets fixes. Upgrade before reporting if you can.

## In scope

- Leaking provider API keys: in logs, the error log (`proxy.error_log`), HTTP responses such as `/v1/models` or `/health`, or requests sent to the wrong provider.
- Bypassing `proxy.auth_token`.
- Request handling that lets a client read files, reach hosts other than the configured providers, or crash the proxy.
- Problems in the release artifacts: binaries, packages, container images, the Homebrew formula, `scripts/install.sh`.

A provider's own rate limits, outages or model behaviour are not security issues here; open a normal issue.

## If a key leaked

Revoke the key at the provider first, then report. Keys in `.env` / `.secrets` are never needed in a bug report: please remove them before sharing logs or configs.
