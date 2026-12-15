#!/usr/bin/env bash
# Fetch all remotes, integrate the tracked branch, then test and rebuild.
set -euo pipefail

cd "$(dirname "$0")/.."

git fetch --all --prune --tags

if ! upstream=$(git rev-parse -q --verify '@{upstream}'); then
  echo "up: aucune branche amont configurée. Les sources distantes ont été récupérées." >&2
  exit 1
fi

if ! git merge-base --is-ancestor "$upstream" HEAD; then
  if git merge-base --is-ancestor HEAD "$upstream"; then
    git merge --ff-only --no-autostash --no-overwrite-ignore "$upstream"
  else
    if ! git merge-tree --write-tree --name-only HEAD "$upstream"; then
      echo "up: Git n'a pas pu préparer la fusion. Règle les conflits avant de relancer." >&2
      exit 1
    fi
    git merge --no-ff --no-edit --no-autostash --no-overwrite-ignore "$upstream"
  fi
fi

pnpm install --frozen-lockfile
make test
make build
