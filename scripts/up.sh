#!/usr/bin/env bash
# Fetch all remotes, fast-forward the current branch if it tracks one, then rebuild.
set -euo pipefail

cd "$(dirname "$0")/.."

git fetch --all --prune

if git rev-parse -q --verify '@{u}' >/dev/null; then
  git pull --ff-only
else
  echo "up: la branche '$(git branch --show-current)' n'a pas d'upstream, pull ignoré." >&2
  echo "    (pour la suivre : git branch --set-upstream-to=<remote>/<branche>)" >&2
fi

make build
