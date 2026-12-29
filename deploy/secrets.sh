#!/usr/bin/env bash
set -euo pipefail

env=${1:-}
if [[ ! $env =~ ^[a-z][a-z0-9-]{0,30}$ ]]; then
  echo "usage: nx run deploy:secrets -- <environment>   (local, vm or an instance name: ^[a-z][a-z0-9-]{0,30}\$)" >&2
  exit 2
fi
dir=${CLOCKWISE_SECRETS:-$HOME/.config/clockwise/secrets}
key=${SOPS_AGE_KEY_FILE:-$HOME/.config/sops/age/keys.txt}
if [[ ! -f $key ]]; then
  echo "no age key at $key; create your own first: age-keygen -o $key (keep an offline copy)" >&2
  exit 1
fi

if [[ $env == local ]]; then
  file=local.sops.env
  type=dotenv
else
  file=$env.sops.yaml
  type=yaml
fi
mkdir -p -m 700 "$dir"
if [[ -e $dir/$file ]]; then
  echo "$dir/$file already exists; not overwriting" >&2
  exit 1
fi

hex() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }

if [[ $env == local ]]; then
  content="POSTGRES_PASSWORD=$(hex 24)
ORGANIZATION_DB_PASSWORD=$(hex 24)
ORGANIZATION_API_DB_PASSWORD=$(hex 24)
ORGANIZATION_ACCESS_DB_PASSWORD=$(hex 24)
ATTENDANCE_DB_PASSWORD=$(hex 24)
SCHEDULES_DB_PASSWORD=$(hex 24)
ABSENCES_DB_PASSWORD=$(hex 24)
WORKTIME_DB_PASSWORD=$(hex 24)
REPORTS_DB_PASSWORD=$(hex 24)
ZITADEL_DB_PASSWORD=$(hex 24)
ZITADEL_MASTERKEY=$(hex 16)
ADMIN_KAFKA_PASSWORD=$(hex 24)
ORGANIZATION_KAFKA_PASSWORD=$(hex 24)
ORGANIZATION_ACCESS_KAFKA_PASSWORD=$(hex 24)
ATTENDANCE_KAFKA_PASSWORD=$(hex 24)
SCHEDULES_KAFKA_PASSWORD=$(hex 24)
ABSENCES_KAFKA_PASSWORD=$(hex 24)
WORKTIME_KAFKA_PASSWORD=$(hex 24)
REPORTS_KAFKA_PASSWORD=$(hex 24)
RUSTFS_ACCESS_KEY=$(hex 10)
RUSTFS_SECRET_KEY=$(hex 20)
ORGANIZATION_BADGE_KEYS=$(cat /proc/sys/kernel/random/uuid):$(head -c 32 /dev/urandom | base64 -w0)"
else
  content="backup:
  endpoint: pending
secrets:
  backupAccessKey: pending
  backupSecretKey: pending
  walgLibsodiumKey: \"$(hex 32)\"
  zitadelMasterkey: \"$(hex 16)\"
  rustfsAccessKey: \"$(hex 10)\"
  rustfsSecretKey: \"$(hex 20)\"
  kafka:
    admin: \"$(hex 24)\"
    organization: \"$(hex 24)\"
    organization-access: \"$(hex 24)\"
    attendance: \"$(hex 24)\"
    schedules: \"$(hex 24)\"
    absences: \"$(hex 24)\"
    worktime: \"$(hex 24)\"
    reports: \"$(hex 24)\"
  ghcrUser: pending
  ghcrToken: pending
  primeuiLicense: pending"
fi

recipient=$(age-keygen -y "$key" | head -n1)
tmp=$(mktemp "$dir/.$file.XXXXXX")
trap 'rm -f "$tmp"' EXIT
(cd "$dir" && printf '%s\n' "$content" | sops encrypt --input-type "$type" --output-type "$type" --age "$recipient" /dev/stdin) >"$tmp"
chmod 600 "$tmp"
ln "$tmp" "$dir/$file"
echo "created $dir/$file"
[[ $env == local ]] || echo "fill in the pending values: sops $dir/$file"
