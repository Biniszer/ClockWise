#!/usr/bin/env bash
# Local infrastructure: `compose.sh up|down|ps`. Secrets come from SOPS.
set -euo pipefail
cd "$(dirname "$0")"

export CLOCKWISE_INSTANCE="${CLOCKWISE_INSTANCE:-dev}"
if [[ ! $CLOCKWISE_INSTANCE =~ ^[a-z][a-z0-9]{0,15}$ ]]; then
  echo "invalid CLOCKWISE_INSTANCE '$CLOCKWISE_INSTANCE': expected ^[a-z][a-z0-9]{0,15}\$" >&2
  exit 1
fi

case "${1:-}" in
  up) args="up -d --wait" ;;
  down) args="down" ;;
  ps) args="ps" ;;
  *) echo "usage: $0 up|down|ps" >&2; exit 2 ;;
esac

exec sops exec-env secrets/local.sops.env "docker compose -f compose/compose.yaml $args"
