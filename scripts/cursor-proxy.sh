#!/usr/bin/env bash
# Start the proxy for Cursor with the models scripts/cursor_models.py picked.
# The access token is created once and reused, so Cursor is configured once.
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
dir=${CURSOR_PROXY_DIR:-$HOME/.config/free-llm-proxy-router/cursor}

cd "$repo" # the proxy and the scan read .env from here
mkdir -p "$dir"
# First run, or after deleting cursor.yaml: rescan the providers and re-measure.
if [ ! -f "$dir/cursor.yaml" ]; then
  cp configs/catalog.json "$dir/scan.json"
  go run ./cmd/free-llm-scan update -c configs/config.example.yaml --catalog "$dir/scan.json"
  python3 scripts/cursor_models.py --catalog "$dir/scan.json" --out "$dir"
fi
[ -s "$dir/token" ] || (umask 077; python3 -c 'import secrets; print("sk-" + secrets.token_hex(24))' > "$dir/token")

go build -o "$dir/free-llm-proxy" ./cmd/free-llm-proxy
echo "Model (deployment name): jpcode"
echo "API key: the content of $dir/token"
PROXY_AUTH_TOKEN=$(cat "$dir/token") exec "$dir/free-llm-proxy" -c "$dir/cursor.yaml" "$@"
