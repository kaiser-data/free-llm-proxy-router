#!/usr/bin/env bash
# Publish the Cursor proxy at https://<hostname> through a named Cloudflare
# tunnel. The domain must be on your Cloudflare account. Run again to restart.
#   scripts/cursor-tunnel.sh ia.example.com
set -euo pipefail
host=${1:?usage: cursor-tunnel.sh <hostname on your Cloudflare domain>}
repo=$(cd "$(dirname "$0")/.." && pwd)
dir=${CURSOR_PROXY_DIR:-$HOME/.config/free-llm-proxy-router/cursor}
port=${CURSOR_PROXY_PORT:-18787}
name=${CURSOR_TUNNEL_NAME:-cursor-llm}
version=2026.12.0 # linux amd64, checksum from the GitHub release
sha=55a73f40dfac9bee4a3bde83d8e8ff9364ba35816c4921adca949dc4fb9ba3ef

if ! command -v cloudflared >/dev/null; then
  [ "$(uname -sm)" = "Linux x86_64" ] || { echo "install cloudflared first" >&2; exit 1; }
  read -rp "Download cloudflared $version (40 MB) from GitHub into ~/.local/bin? [y/N] " yes
  [ "$yes" = y ] || exit 1
  mkdir -p "$HOME/.local/bin"
  tmp=$(mktemp)
  curl -fL -o "$tmp" "https://github.com/cloudflare/cloudflared/releases/download/$version/cloudflared-linux-amd64"
  echo "$sha  $tmp" | sha256sum -c -
  install -m 755 "$tmp" "$HOME/.local/bin/cloudflared"
  export PATH="$HOME/.local/bin:$PATH"
fi

# Opens a browser once: pick your domain.
[ -f "$HOME/.cloudflared/cert.pem" ] || cloudflared tunnel login
cloudflared tunnel info "$name" >/dev/null 2>&1 || cloudflared tunnel create "$name"
cloudflared tunnel route dns "$name" "$host"

# Never publish whatever else already listens on the port.
if curl -s --noproxy '*' -m 2 "http://127.0.0.1:$port/" >/dev/null; then
  echo "port $port is already in use; set CURSOR_PROXY_PORT" >&2
  exit 1
fi
"$repo/scripts/cursor-proxy.sh" -p "$port" &
proxy=$!
trap 'kill "$proxy" 2>/dev/null || true' EXIT
until curl -s --noproxy '*' -m 2 "http://127.0.0.1:$port/health" >/dev/null; do
  kill -0 "$proxy" 2>/dev/null || { echo "the proxy did not start" >&2; exit 1; }
  sleep 1
done
# The token is what protects the public address: check it is enforced.
code=$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/v1/models")
[ "$code" = 401 ] || { echo "the proxy accepts requests without a key; not publishing" >&2; exit 1; }

echo "Cursor base URL: https://$host"
echo "Deployment name: jpcode"
echo "API key:         the content of $dir/token"
cloudflared tunnel --url "http://127.0.0.1:$port" run "$name"
