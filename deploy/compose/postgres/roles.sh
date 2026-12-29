#!/bin/sh
set -eu

until pg_isready -q -h 127.0.0.1 -U postgres; do sleep 1; done
for role in organization_api organization_access; do
  password=$(printenv "$(echo "${role}_DB_PASSWORD" | tr a-z A-Z)")
  psql -v ON_ERROR_STOP=1 -U postgres -v role="$role" -v password="$password" <<'SQL'
SELECT format('CREATE ROLE %I LOGIN', :'role') WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'role') \gexec
ALTER ROLE :"role" PASSWORD :'password';
SQL
done
