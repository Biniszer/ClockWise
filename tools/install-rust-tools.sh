#!/usr/bin/env bash
set -euo pipefail
while read -r tool; do
  [ -n "$tool" ] && cargo install --locked "$tool"
done < "$(dirname "$0")/rust-tools.txt"
