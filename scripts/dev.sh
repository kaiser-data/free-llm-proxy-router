#!/usr/bin/env bash
# Start the proxy on 127.0.0.1:8080. Builds it first only if the binary is missing
# (run `pnpm up` to fetch the latest code and rebuild everything).
set -euo pipefail

cd "$(dirname "$0")/.."

if [ ! -x bin/free-llm-proxy ]; then
  make build-proxy
fi

exec ./bin/free-llm-proxy "$@"
