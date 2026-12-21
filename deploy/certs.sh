#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: nx run deploy:certs -- <instance> <domain> [--new-ca]" >&2
  exit 2
}
env=${1:-}
domain=${2:-}
new_ca=${3:-}
[[ $env =~ ^[a-z][a-z0-9-]{0,30}$ && $env != local ]] || usage
[[ $domain =~ ^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$ ]] || usage
[[ -z $new_ca || $new_ca == --new-ca ]] || usage
file=${CLOCKWISE_SECRETS:-$HOME/.config/clockwise/secrets}/$env.sops.yaml
if [[ ! -f $file ]]; then
  echo "no secrets at $file; create them first: nx run deploy:secrets -- $env" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
umask 077

get() { sops -d --extract "$1" "$file" 2>/dev/null; }
put() {
  printf '"%s"' "$(sed ':a;N;$!ba;s/\n/\\n/g' "$2")" >value.json
  sops set --value-file "$file" "$1" value.json
}
ca() {
  openssl ecparam -name prime256v1 -genkey -noout -out "$1.key"
  openssl req -x509 -new -key "$1.key" -sha256 -days 3650 -subj "/CN=$2" \
    -addext "basicConstraints=critical,CA:true${3:+,pathlen:$3}" -addext "keyUsage=critical,keyCertSign,cRLSign" -out "$1.crt"
}
sign() {
  openssl ecparam -name prime256v1 -genkey -noout -out "$1.key"
  openssl req -new -key "$1.key" -subj "/CN=$2" -out "$1.csr"
  printf '%s\n' "$4" >"$1.ext"
  openssl x509 -req -in "$1.csr" -CA "$3.crt" -CAkey "$3.key" -CAcreateserial -days 730 -sha256 -extfile "$1.ext" -out "$1.crt"
}

if [[ -z $new_ca ]] && get '["pki"]["caKey"]' >ca.key && get '["tls"]["caCert"]' >ca.crt; then
  echo "keeping the instance CA"
else
  ca ca "ClockWise $env CA" 0
  put '["pki"]["caKey"]' ca.key
  put '["tls"]["caCert"]' ca.crt
fi
openssl x509 -in ca.crt -outform der | sha256sum | cut -d' ' -f1 | tr -d '\n' >ca.sha256
put '["tls"]["caSha256"]' ca.sha256
sign server "$domain" ca "basicConstraints=critical,CA:false
keyUsage=critical,digitalSignature
extendedKeyUsage=serverAuth
subjectAltName=DNS:$domain"
cat server.crt ca.crt >chain.crt
put '["tls"]["serverCert"]' chain.crt
put '["tls"]["serverKey"]' server.key

if get '["pki"]["linkerdTrustAnchorKey"]' >anchor.key && get '["pki"]["linkerdTrustAnchor"]' >anchor.crt; then
  echo "keeping the Linkerd trust anchor"
else
  ca anchor root.linkerd.cluster.local
  put '["pki"]["linkerdTrustAnchorKey"]' anchor.key
  put '["pki"]["linkerdTrustAnchor"]' anchor.crt
fi
sign issuer identity.linkerd.cluster.local anchor "basicConstraints=critical,CA:true,pathlen:0
keyUsage=critical,keyCertSign,cRLSign"
put '["pki"]["linkerdIssuerCert"]' issuer.crt
put '["pki"]["linkerdIssuerKey"]' issuer.key

echo "certificates for $domain in $file (server and Linkerd issuer valid 730 days)"
