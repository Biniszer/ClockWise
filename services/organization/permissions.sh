#!/usr/bin/env bash
set -euo pipefail
printf 'package permissions\n\nvar All = []string{\n'
awk '$1 == "-" && $2 == "name:" { printf "\t\"%s\",\n", $3 }' "$1"
printf '}\n'
