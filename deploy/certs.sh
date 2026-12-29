#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: nx run deploy:certs -- <instance> <domain> [--new-ca | --new-anchor | --drop-old-anchor]" >&2
  echo "       nx run deploy:certs -- <instance> --check" >&2
  exit 2
}
env=${1:-}
domain=${2:-}
mode=${3:-}
if [[ $domain == --check ]]; then
  mode=--check
  domain=check
fi
[[ $env =~ ^[a-z][a-z0-9-]{0,30}$ && $env != local ]] || usage
[[ $domain =~ ^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$ ]] || usage
if [[ $domain =~ ^[0-9.]+$ ]]; then
  echo "the domain must be a DNS name, got $domain: the certificate, Zitadel and paired kiosks are bound to it" >&2
  exit 2
fi
case $mode in "" | --new-ca | --new-anchor | --drop-old-anchor | --check) ;; *) usage ;; esac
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

check() {
  local name path left failed=0
  while read -r name path; do
    if ! get "$path" >check.crt; then
      echo "$name: missing in $file" >&2
      failed=1
      continue
    fi
    left=$((($(date -d "$(openssl x509 -in check.crt -noout -enddate | cut -d= -f2)" +%s) - $(date +%s)) / 86400))
    echo "$name: $left days left"
    if ((left < 60)); then
      echo "$name expires in less than 60 days: nx run deploy:certs, then deploy:install" >&2
      failed=1
    fi
  done <<'LIST'
server ["tls"]["serverCert"]
instance-ca ["tls"]["caCert"]
linkerd-issuer ["linkerd"]["issuerCert"]
linkerd-trust-anchor ["linkerd"]["trustAnchor"]
LIST
  return "$failed"
}

case $mode in
  --check)
    check
    exit
    ;;
  --new-anchor)
    get '["linkerd"]["trustAnchor"]' >old.crt
    if (($(grep -c "BEGIN CERTIFICATE" old.crt) != 1)); then
      echo "a trust anchor rotation is already in progress; finish it with --drop-old-anchor" >&2
      exit 1
    fi
    ca anchor root.linkerd.cluster.local
    cat anchor.crt old.crt >bundle.crt
    put '["linkerd"]["trustAnchor"]' bundle.crt
    put '["linkerd"]["trustAnchorKey"]' anchor.key
    echo "new trust anchor added next to the old one; install, restart the mesh, then run deploy:certs without options"
    exit
    ;;
  --drop-old-anchor)
    get '["linkerd"]["trustAnchor"]' | openssl x509 -out anchor.crt
    get '["linkerd"]["issuerCert"]' >issuer.crt
    if ! openssl verify -CAfile anchor.crt issuer.crt >/dev/null 2>&1; then
      echo "the issuer is still signed by the old trust anchor; run deploy:certs without options and install first" >&2
      exit 1
    fi
    put '["linkerd"]["trustAnchor"]' anchor.crt
    echo "old trust anchor removed; install and restart the mesh"
    exit
    ;;
esac

if [[ $mode != --new-ca ]] && get '["pki"]["caKey"]' >ca.key && get '["tls"]["caCert"]' >ca.crt; then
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

if get '["linkerd"]["trustAnchorKey"]' >anchor.key && get '["linkerd"]["trustAnchor"]' >anchor.crt; then
  echo "keeping the Linkerd trust anchor"
else
  ca anchor root.linkerd.cluster.local
  put '["linkerd"]["trustAnchorKey"]' anchor.key
  put '["linkerd"]["trustAnchor"]' anchor.crt
fi
sign issuer identity.linkerd.cluster.local anchor "basicConstraints=critical,CA:true,pathlen:0
keyUsage=critical,keyCertSign,cRLSign"
put '["linkerd"]["issuerCert"]' issuer.crt
put '["linkerd"]["issuerKey"]' issuer.key

echo "certificates for $domain in $file (server and Linkerd issuer valid 730 days)"
