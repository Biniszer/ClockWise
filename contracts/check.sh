#!/usr/bin/env bash
# Contract checks: `check.sh lint` and `check.sh breaking` (against main).
set -euo pipefail
cd "$(dirname "$0")"

case "${1:-}" in
  lint)
    (cd proto && ../../tools/run buf lint)
    for spec in openapi/*/v1.yaml; do
      ../tools/run oapi-codegen -generate types -package check "$spec" > /dev/null || { echo "invalid OpenAPI: $spec" >&2; exit 1; }
    done
    node check-permissions.mjs
    ;;
  breaking)
    # PR checkouts in CI have no local main, only origin/main.
    base=main
    git rev-parse -q --verify "$base^{commit}" > /dev/null || base=origin/main
    if ! git rev-parse -q --verify "$base^{commit}" > /dev/null; then
      echo "no main branch yet, nothing to compare" >&2
      exit 0
    fi
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    if git cat-file -e "$base:contracts/proto" 2>/dev/null; then
      git -C .. archive "$base" contracts/proto | tar -x -C "$tmp" # paths are relative to the cwd
      (cd proto && ../../tools/run buf breaking --against "$tmp/contracts/proto")
    fi
    for spec in openapi/*/v1.yaml; do
      git cat-file -e "$base:contracts/$spec" 2>/dev/null || continue # new on this branch
      old="$tmp/${spec//\//_}"
      git show "$base:contracts/$spec" > "$old"
      ../tools/run oasdiff breaking --fail-on ERR "$old" "$spec"
    done
    ;;
  *)
    echo "usage: $0 lint|breaking" >&2
    exit 2
    ;;
esac
