#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
: "${KUBECONFIG:?KUBECONFIG is required}"
instance=${INSTANCE:-vm}
secrets=${CLOCKWISE_SECRETS:-$HOME/.config/clockwise/secrets}/$instance.sops.yaml
if [[ ! -f $secrets ]]; then
  echo "no secrets at $secrets; generate them: nx run deploy:secrets -- $instance" >&2
  exit 1
fi
host=mailpit.mailpit.svc.cluster.local
umask 077
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
if ! password=$(sops -d --extract '["secrets"]["smtpPassword"]' "$secrets" 2>/dev/null); then
  password=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
  printf '"%s"' "$password" >"$work/password.json"
  sops set --value-file "$secrets" '["secrets"]["smtpPassword"]' "$work/password.json"
fi
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 730 -subj "/CN=$host" \
  -addext "subjectAltName=DNS:$host" -keyout "$work/tls.key" -out "$work/tls.crt" 2>/dev/null
printf '"%s"' "$(sed ':a;N;$!ba;s/\n/\\n/g' "$work/tls.crt")" >"$work/ca.json"
printf 'clockwise:%s' "$password" >"$work/auth"
kubectl create namespace mailpit --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl --namespace mailpit create secret generic mailpit --from-file="$work/tls.crt" --from-file="$work/tls.key" --from-file="$work/auth" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sops set --value-file "$secrets" '["mail"]["ca"]' "$work/ca.json" 2>/dev/null || {
  printf '{"ca":%s}' "$(cat "$work/ca.json")" >"$work/mail.json"
  sops set --value-file "$secrets" '["mail"]' "$work/mail.json"
}
kubectl apply -f mailpit.yaml
kubectl --namespace mailpit rollout restart deployment mailpit
kubectl --namespace mailpit rollout status deployment mailpit --timeout 2m
echo "now run deploy:install; read the mails: kubectl --namespace mailpit port-forward deploy/mailpit 8025"
