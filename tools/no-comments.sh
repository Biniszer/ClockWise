#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

generated=(':!*/gen/*' ':!apps/*/src/api/*' ':!*proptest-regressions*')
code=('*.go' '*.rs' '*.ts' '*.tsx' '*.js' '*.mjs' '*.scss' '*.css')

found=$(
  { git grep -nE '(^|[[:space:]])//([/![:space:]]|$)' -- "${code[@]}" "${generated[@]}" || true; } |
    { grep -vE '//(go:|nolint)' || true; }
  git grep -nE '(^|[[:space:]])/\*' -- "${code[@]}" "${generated[@]}" || true
  git grep -nE '<!--' -- '*.html' "${generated[@]}" || true
  { git grep -nE '^[[:space:]]*#([[:space:]]|$)' -- '*.sh' '*.yml' '*.yaml' '*.toml' '*Dockerfile*' '.gitignore' "${generated[@]}" || true; } |
    { grep -vE '#[[:space:]]shellcheck[[:space:]]disable=' || true; }
  { git grep -nE '^[[:space:]]*--([[:space:]]|$)' -- '*.sql' || true; } |
    { grep -vE -- '--[[:space:]](\+goose|name:)' || true; }
)

if [ -n "$found" ]; then
  echo "$found"
  echo "Comments are not allowed in this repository." >&2
  exit 1
fi
