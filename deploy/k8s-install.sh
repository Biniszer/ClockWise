#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
: "${KUBECONFIG:?KUBECONFIG is required}"
: "${RELEASE:?RELEASE is required: X.Y.Z or sha-<commit> published to GHCR}"
if ! [[ $RELEASE =~ ^(sha-[0-9a-f]{7,40}|[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?)$ ]]; then
  echo "RELEASE must be X.Y.Z or sha-<commit> published to GHCR, got $RELEASE" >&2
  exit 1
fi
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
./certs.sh "$instance" --check || echo "continuing with the installation" >&2
helm() { ../tools/run helm "$@"; }
oras() { ../tools/run oras "$@"; }
chart_values() { sops -d "$secrets" | awk '/^(pki|linkerd):/ { skip = 1; next } /^[^[:space:]]/ { skip = 0 } !skip'; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
sops -d --extract '["linkerd"]["trustAnchor"]' "$secrets" >"$work/linkerd-trust-anchor.crt"
sops -d --extract '["linkerd"]["issuerCert"]' "$secrets" >"$work/linkerd-issuer.crt"
sops -d --extract '["linkerd"]["issuerKey"]' "$secrets" >"$work/linkerd-issuer.key"
registry=$(helm show values helm/clockwise --jsonpath '{.images.registry}')
if [[ -z $registry ]]; then
  echo "images.registry is empty in the chart" >&2
  exit 1
fi
printf '%s' "$(sops -d --extract '["secrets"]["ghcrToken"]' "$secrets")" | oras login ghcr.io --username "$(sops -d --extract '["secrets"]["ghcrUser"]' "$secrets")" --password-stdin --registry-config "$work/docker/config.json"
release=$(DOCKER_CONFIG=$work/docker REGISTRY=$registry ./release-verify.sh "$RELEASE")
oras pull "$release" -o "$work/release" --registry-config "$work/docker/config.json"
image_value() { awk -v section="  $1:" '/^  [^ ]/ { inside = $0 == section } inside && $1 == "postgres-operator:" { print $2 }' "$work/release/release.yaml"; }
operator_tag=$(image_value tags)
operator_digest=$(image_value digests)
if [[ -z $operator_tag || -z $operator_digest ]]; then
  echo "$release has no postgres-operator image" >&2
  exit 1
fi
chart=helm/clockwise
if [[ $RELEASE != sha-* ]]; then
  chart=$work/release/clockwise-$RELEASE.tgz
  [[ -f $chart ]] || { echo "$release has no chart" >&2; exit 1; }
fi

helm upgrade --install linkerd-crds linkerd-crds --repo https://helm.linkerd.io/edge --version 2026.12.4 \
  --namespace linkerd --create-namespace --set installGatewayAPI=false --wait
helm upgrade --install linkerd-control-plane linkerd-control-plane --repo https://helm.linkerd.io/edge --version 2026.12.4 \
  --namespace linkerd -f linkerd.yaml \
  --set-file identityTrustAnchorsPEM="$work/linkerd-trust-anchor.crt" \
  --set-file identity.issuer.tls.crtPEM="$work/linkerd-issuer.crt" \
  --set-file identity.issuer.tls.keyPEM="$work/linkerd-issuer.key" --wait
for ns in postgres-operator clockwise; do
  kubectl get namespace "$ns" >/dev/null 2>&1 || kubectl create namespace "$ns"
  kubectl annotate namespace "$ns" linkerd.io/inject=enabled --overwrite
done
kubectl annotate namespace clockwise config.linkerd.io/default-inbound-policy=all-authenticated --overwrite
kubectl --namespace postgres-operator create secret generic ghcr --type kubernetes.io/dockerconfigjson \
  --from-file=.dockerconfigjson="$work/docker/config.json" --dry-run=client -o yaml | kubectl apply -f -
kubectl --namespace clockwise apply -f - <<EOF
apiVersion: v1
kind: ServiceAccount
metadata: { name: postgres-pod }
imagePullSecrets: [{ name: ghcr }]
EOF
helm upgrade --install postgres-operator postgres-operator \
  --repo https://opensource.zalando.com/postgres-operator/charts/postgres-operator --version 2.0.3 \
  --namespace postgres-operator --create-namespace \
  --set image.registry="${registry%%/*}" --set image.repository="${registry#*/}/clockwise-postgres-operator" \
  --set image.tag="$operator_tag@$operator_digest" --set 'imagePullSecrets[0].name=ghcr' --wait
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
if [[ $chart == helm/clockwise ]]; then helm dependency update "$chart"; fi
cluster=$(helm template clockwise "$chart" -f "$values" -f <(chart_values) "$@" -f "$work/release/release.yaml" --show-only templates/postgres.yaml |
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
helm upgrade --install clockwise "$chart" --namespace clockwise --create-namespace \
  -f "$values" -f <(chart_values) "$@" -f <(zitadel_db) -f "$work/release/release.yaml" --timeout 20m
kubectl --namespace clockwise wait --for=condition=Available deployment --all --timeout 10m
kubectl --namespace clockwise exec deploy/organization-access -c organization-access -- /organization mail-test || {
  echo "ClockWise is installed, but mails about sensitive operations do not leave: fix mail.* in the values and secrets.smtpPassword, then install again" >&2
  exit 1
}
