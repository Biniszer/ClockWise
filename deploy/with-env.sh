#!/usr/bin/env bash
# Runs a service locally against `deploy:up`: `with-env.sh <service> <command...>`.
# DATABASE_URL is built from the SOPS secrets; already exported variables win.
set -euo pipefail
service=$1
shift
secrets="$(dirname "$0")/secrets/local.sops.env"
var="$(echo "${service}" | tr a-z A-Z)_DB_PASSWORD"

export CLOCKWISE_INSTANCE="${CLOCKWISE_INSTANCE:-dev}"
export OTEL_EXPORTER_OTLP_ENDPOINT="${OTEL_EXPORTER_OTLP_ENDPOINT-http://localhost:4318}"
# shellcheck disable=SC2016 # expanded by the inner shell, after sops sets the secret
exec sops exec-env "$secrets" "$(printf 'DATABASE_URL="${DATABASE_URL:-postgres://%s:${%s}@localhost:5432/${CLOCKWISE_INSTANCE}_%s}" exec %s' \
  "$service" "$var" "$service" "$(printf '%q ' "$@")")"
