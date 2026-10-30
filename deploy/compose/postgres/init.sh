#!/bin/sh
# Role + database per service, plus Zitadel. Runs only on an empty volume.
set -eu

for svc in organization attendance schedules absences worktime reports zitadel; do
  password=$(printenv "$(echo "${svc}_DB_PASSWORD" | tr a-z A-Z)")
  psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" \
    -v role="$svc" -v password="$password" -v db="${CLOCKWISE_INSTANCE}_${svc}" <<'SQL'
CREATE ROLE :"role" LOGIN PASSWORD :'password';
CREATE DATABASE :"db" OWNER :"role";
REVOKE CONNECT ON DATABASE :"db" FROM PUBLIC;
SQL
done
