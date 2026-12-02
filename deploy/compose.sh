#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

export CLOCKWISE_INSTANCE="${CLOCKWISE_INSTANCE:-dev}"
if [[ ! $CLOCKWISE_INSTANCE =~ ^[a-z][a-z0-9]{0,15}$ ]]; then
  echo "invalid CLOCKWISE_INSTANCE '$CLOCKWISE_INSTANCE': expected ^[a-z][a-z0-9]{0,15}\$" >&2
  exit 1
fi

mkdir -p "$HOME/.local/state/clockwise/$CLOCKWISE_INSTANCE/zitadel"

case "${1:-}" in
  up) args="up -d --wait ${*:2}" ;;
  down) args="down" ;;
  ps) args="ps" ;;
  *) echo "usage: $0 up [service…]|down|ps" >&2; exit 2 ;;
esac

secrets=${CLOCKWISE_SECRETS:-$HOME/.config/clockwise/secrets}/local.sops.env
if [[ ! -f $secrets ]]; then
  echo "no secrets at $secrets; generate them: nx run deploy:secrets -- local" >&2
  exit 1
fi
exec sops exec-env "$secrets" "docker compose -f compose/compose.yaml $args"
