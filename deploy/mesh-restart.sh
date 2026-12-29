#!/usr/bin/env bash
set -euo pipefail
: "${KUBECONFIG:?KUBECONFIG is required}"
namespace=${NAMESPACE:-clockwise}
envoy=(-n envoy-gateway-system -l "gateway.envoyproxy.io/owning-gateway-name=clockwise")

for sts in $(kubectl -n "$namespace" get statefulset -l '!cluster-name' -o name); do
  kubectl -n "$namespace" rollout restart "$sts"
  kubectl -n "$namespace" rollout status "$sts" --timeout 5m
done
for pod in $(kubectl -n "$namespace" get pods -l cluster-name -o name); do
  kubectl -n "$namespace" delete "$pod" --timeout 6m
  kubectl -n "$namespace" wait --for=create "$pod" --timeout 2m
  kubectl -n "$namespace" wait --for=condition=Ready "$pod" --timeout 5m
done
kubectl -n postgres-operator rollout restart deployment
for deployment in $(kubectl -n "$namespace" get deployment -o name); do
  kubectl -n "$namespace" rollout restart "$deployment"
  kubectl -n "$namespace" rollout status "$deployment" --timeout 5m
done
for deployment in $(kubectl "${envoy[@]}" get deployment -o name); do
  kubectl -n envoy-gateway-system rollout restart "$deployment"
  kubectl -n envoy-gateway-system rollout status "$deployment" --timeout 5m
done
kubectl -n postgres-operator rollout status deployment --timeout 5m
