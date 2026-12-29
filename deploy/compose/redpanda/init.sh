#!/usr/bin/env bash
set -euo pipefail
api=http://127.0.0.1:9644
curl -fs --retry 60 --retry-delay 1 --retry-all-errors -o /dev/null "$api/v1/status/ready"
code=$(printf '{"username":"%s","password":"%s","algorithm":"%s"}' "$RPK_USER" "$RPK_PASS" "$RPK_SASL_MECHANISM" |
  curl -s -o /dev/null -w "%{http_code}" --json @- "$api/v1/security/users")
if [[ $code != 200 && $code != 403 ]]; then
  echo "create kafka administrator: HTTP $code" >&2
  exit 1
fi
rpk cluster config set superusers "[\"$RPK_USER\"]"
rpk cluster config set enable_sasl true
rpk cluster config set admin_api_require_auth true
