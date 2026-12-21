#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
: "${KUBECONFIG:?KUBECONFIG is required}"
: "${IMAGE_TAG:?IMAGE_TAG is required: sha-<commit> published to GHCR}"
values=${VALUES:-helm/clockwise/values-vm.yaml}
instance=${INSTANCE:-vm}
secrets=${CLOCKWISE_SECRETS:-$HOME/.config/clockwise/secrets}/$instance.sops.yaml
if [[ ! -f $secrets ]]; then
  echo "no secrets at $secrets; generate them: nx run deploy:secrets -- $instance" >&2
  exit 1
fi
if sops -d "$secrets" | grep -q ": pending$"; then
  echo "$secrets still has pending values; fill them in: sops $secrets" >&2
  exit 1
fi
helm() { ../tools/run helm "$@"; }
chart_values() { sops -d "$secrets" | awk '/^pki:/ { skip = 1; next } /^[^[:space:]]/ { skip = 0 } !skip'; }

helm upgrade --install postgres-operator postgres-operator \
  --repo https://opensource.zalando.com/postgres-operator/charts/postgres-operator --version 2.0.3 \
  --namespace postgres-operator --create-namespace --wait
gateway_api=()
case ${GATEWAY_API_CRDS:-cluster} in
  cluster) ;;
  install) gateway_api=(--set crds.gatewayAPI.enabled=true --set crds.gatewayAPI.channel=standard) ;;
  *) echo "GATEWAY_API_CRDS must be cluster or install" >&2; exit 2 ;;
esac
helm template envoy-gateway-crds oci://docker.io/envoyproxy/gateway-crds-helm --version v1.10.0 \
  --set crds.envoyGateway.enabled=true "${gateway_api[@]}" | kubectl apply --server-side -f - >/dev/null
helm upgrade --install envoy-gateway oci://docker.io/envoyproxy/gateway-helm --version v1.10.0 \
  --namespace envoy-gateway-system --create-namespace --skip-crds --set crds.enabled=false --wait
helm dependency update helm/clockwise
cluster=$(helm template clockwise helm/clockwise -f "$values" -f <(chart_values) "$@" --show-only templates/postgres.yaml |
  awk '/^metadata:/ { m = 1; next } m && /^  name:/ { print $2; exit }')
: "${cluster:?postgres.cluster not found in the rendered chart}"
zitadel_db() {
  cat <<EOF
zitadel:
  zitadel:
    configmapConfig:
      Database:
        Postgres:
          Host: $cluster
  env:
    - name: ZITADEL_DATABASE_POSTGRES_USER_PASSWORD
      valueFrom: { secretKeyRef: { name: zitadel.$cluster.credentials.postgresql.acid.zalan.do, key: password } }
    - name: ZITADEL_DATABASE_POSTGRES_ADMIN_PASSWORD
      valueFrom: { secretKeyRef: { name: postgres.$cluster.credentials.postgresql.acid.zalan.do, key: password } }
EOF
}
helm upgrade --install clockwise helm/clockwise --namespace clockwise --create-namespace \
  -f "$values" -f <(chart_values) "$@" -f <(zitadel_db) --set images.tag="$IMAGE_TAG" --timeout 20m
kubectl --namespace clockwise wait --for=condition=Available deployment --all --timeout 10m
