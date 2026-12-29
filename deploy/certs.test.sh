#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export CLOCKWISE_SECRETS=$work SOPS_AGE_KEY_FILE=$work/key.txt
age-keygen -o "$SOPS_AGE_KEY_FILE" 2>/dev/null
./secrets.sh t >/dev/null
read_value() { sops -d --extract "$1" "$work/t.sops.yaml"; }
anchors() { read_value '["linkerd"]["trustAnchor"]' | grep -c "BEGIN CERTIFICATE"; }
issuer_ok() {
  read_value '["linkerd"]["trustAnchor"]' >"$work/anchor.crt"
  read_value '["linkerd"]["issuerCert"]' >"$work/issuer.crt"
  openssl verify -CAfile "$work/anchor.crt" "$work/issuer.crt" >/dev/null
}
fail() { echo "FAIL: $1" >&2; exit 1; }

! ./certs.sh t 192.168.1.10 >/dev/null 2>&1 || fail "IP address refused as the domain"
./certs.sh t clockwise.test >/dev/null 2>&1
./certs.sh t --check >/dev/null || fail "fresh certificates pass the check"
old=$(read_value '["linkerd"]["trustAnchor"]')
ca=$(read_value '["tls"]["caCert"]')

./certs.sh t clockwise.test --new-anchor >/dev/null 2>&1
[[ $(anchors) == 2 ]] || fail "bundle holds both anchors"
issuer_ok || fail "old issuer valid during the overlap"
! ./certs.sh t clockwise.test --new-anchor >/dev/null 2>&1 || fail "second rotation refused"
! ./certs.sh t clockwise.test --drop-old-anchor >/dev/null 2>&1 || fail "drop refused before the issuer is renewed"
./certs.sh t clockwise.test >/dev/null 2>&1
[[ $(anchors) == 2 ]] || fail "renewal keeps the bundle"
issuer_ok || fail "new issuer valid"
./certs.sh t clockwise.test --drop-old-anchor >/dev/null 2>&1
[[ $(anchors) == 1 && $(read_value '["linkerd"]["trustAnchor"]') != "$old" ]] || fail "only the new anchor remains"
issuer_ok || fail "issuer valid under the new anchor"
[[ $(read_value '["tls"]["caCert"]') == "$ca" ]] || fail "instance CA untouched"

openssl ecparam -name prime256v1 -genkey -noout -out "$work/short.key"
openssl req -x509 -new -key "$work/short.key" -days 30 -subj /CN=short -out "$work/short.crt"
printf '"%s"' "$(sed ':a;N;$!ba;s/\n/\\n/g' "$work/short.crt")" >"$work/short.json"
sops set --value-file "$work/t.sops.yaml" '["linkerd"]["issuerCert"]' "$work/short.json"
! ./certs.sh t --check >/dev/null 2>&1 || fail "certificate with 30 days left fails the check"
echo "certificate rotation ok"
