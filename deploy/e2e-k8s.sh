#!/usr/bin/env bash
set -euo pipefail
: "${KUBECONFIG:?KUBECONFIG is required}"
gateway=${GATEWAY:-https://clockwise.test}
namespace=${NAMESPACE:-clockwise}
secrets=${CLOCKWISE_SECRETS:-$HOME/.config/clockwise/secrets}/${INSTANCE:-vm}.sops.yaml
ca=$(mktemp -d)
trap 'rm -rf "$ca"' EXIT
sops -d --extract '["tls"]["caCert"]' "$secrets" >"$ca/ca.crt"
export SSL_CERT_DIR=$ca${SSL_CERT_DIR:+:$SSL_CERT_DIR}
organization="kubectl --namespace $namespace exec deploy/organization-access -c organization-access -- /organization"
export E2E_REMOTE=1
export E2E_ORGANIZATION_URL=$gateway/organization
export E2E_ATTENDANCE_URL=$gateway/attendance
export E2E_WORKTIME_URL=$gateway/worktime
export E2E_ADMIN_TOKEN_CMD="$organization zitadel-setup --token"
database=$(kubectl --namespace "$namespace" get deployment organization -o jsonpath='{.spec.template.spec.initContainers[?(@.name=="migrate")].env[?(@.name=="DB_PASSWORD")].valueFrom.secretKeyRef.name}')
export E2E_SEED_CMD="kubectl --namespace $namespace get secret clockwise-owner clockwise-badge-keys ${database:?} -o json | kubectl --namespace $namespace exec -i deploy/organization-access -c organization-access -- /organization seed-e2e --secrets /dev/stdin"
cd "$(dirname "$0")/../services/attendance"
go test -tags e2e -count=1 -v -timeout 30m ./e2e "$@"
