#!/usr/bin/env bash
set -euo pipefail
: "${KUBECONFIG:?KUBECONFIG is required}"
gateway=${GATEWAY:-http://clockwise.test}
namespace=${NAMESPACE:-clockwise}
organization="kubectl --namespace $namespace exec deploy/organization -c organization -- /organization"
export E2E_REMOTE=1
export E2E_ORGANIZATION_URL=$gateway/organization
export E2E_ATTENDANCE_URL=$gateway/attendance
export E2E_WORKTIME_URL=$gateway/worktime
export E2E_ADMIN_TOKEN_CMD="$organization zitadel-setup --token"
export E2E_SEED_CMD="$organization seed-e2e"
cd "$(dirname "$0")/../services/attendance"
exec go test -tags e2e -count=1 -v -timeout 30m ./e2e "$@"
