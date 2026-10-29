#!/usr/bin/env bash
# Installs the cargo subcommands pinned in tools/rust-tools.txt into ~/.cargo/bin.
set -euo pipefail
while read -r tool; do
  [ -n "$tool" ] && cargo install --locked "$tool"
done < "$(dirname "$0")/rust-tools.txt"
