#!/usr/bin/env bash
set -euo pipefail
service=$1
shift
secrets=${CLOCKWISE_SECRETS:-$HOME/.config/clockwise/secrets}/local.sops.env
if [[ ! -f $secrets ]]; then
  echo "no secrets at $secrets; generate them: nx run deploy:secrets -- local" >&2
  exit 1
fi
database=${service%%-*}
role=${service//-/_}
kafka=${service%-api}
upper() { echo "$1" | tr a-z- A-Z_; }

export CLOCKWISE_INSTANCE="${CLOCKWISE_INSTANCE:-dev}"
export OTEL_EXPORTER_OTLP_ENDPOINT="${OTEL_EXPORTER_OTLP_ENDPOINT-http://localhost:4318}"
export AWS_ENDPOINT="${AWS_ENDPOINT:-http://localhost:9000}"
export AWS_ALLOW_HTTP="${AWS_ALLOW_HTTP:-true}"
export AWS_REGION="${AWS_REGION:-us-east-1}"
export KAFKA_BROKERS="${KAFKA_BROKERS:-127.0.0.1:19092}"
state="$HOME/.local/state/clockwise/$CLOCKWISE_INSTANCE/zitadel"
export ZITADEL_URL="${ZITADEL_URL:-http://localhost:8081}"
export ZITADEL_KEY_FILE="${ZITADEL_KEY_FILE:-$state/organization.json}"
export ORGANIZATION_PUBLIC_URL="${ORGANIZATION_PUBLIC_URL:-http://localhost:8088}"
[[ -n ${SMTP_HOST:-} ]] || export SMTP_DISABLED=true
export OIDC_ISSUER="${OIDC_ISSUER:-http://localhost:8081}"
export OIDC_JWKS_URL="${OIDC_JWKS_URL:-http://localhost:8081/oauth/v2/keys}"
export OIDC_CLIENT_ID="${OIDC_CLIENT_ID:-$(cat "$state/client-id" 2>/dev/null || true)}"
export OIDC_AUDIENCE="${OIDC_AUDIENCE:-$(cat "$state/project-id" 2>/dev/null || true)}"
# shellcheck disable=SC2016
exec sops exec-env "$secrets" "$(printf 'KAFKA_USERNAME=%s KAFKA_PASSWORD="$%s" DATABASE_URL="${DATABASE_URL:-postgres://%s:${%s}@localhost:5432/${CLOCKWISE_INSTANCE}_%s}" AWS_ACCESS_KEY_ID="${AWS_ACCESS_KEY_ID:-$RUSTFS_ACCESS_KEY}" AWS_SECRET_ACCESS_KEY="${AWS_SECRET_ACCESS_KEY:-$RUSTFS_SECRET_KEY}" exec %s' \
  "$kafka" "$(upper "$kafka")_KAFKA_PASSWORD" "$role" "$(upper "$role")_DB_PASSWORD" "$database" "$(printf '%q ' "$@")")"
