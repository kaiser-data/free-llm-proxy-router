#!/usr/bin/env bash
# Build from the current checkout before starting the proxy.
set -euo pipefail

cd "$(dirname "$0")/.."

make build-proxy
exec ./bin/free-llm-proxy "$@"
