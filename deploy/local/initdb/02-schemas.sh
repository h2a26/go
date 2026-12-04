#!/bin/bash
# Each service owns one schema in its cluster's database and sees nothing else.
set -euo pipefail
schemas() { # database, then service roles
  local db=$1; shift
  for svc in "$@"; do
    psql -v ON_ERROR_STOP=1 -U postgres -d "$db" <<SQL
CREATE SCHEMA $svc AUTHORIZATION $svc;
REVOKE ALL ON SCHEMA public FROM $svc;
ALTER ROLE $svc IN DATABASE $db SET search_path = $svc;
GRANT CONNECT ON DATABASE $db TO $svc;
SQL
  done
}
for db in accounts platform trip ledger; do
  psql -v ON_ERROR_STOP=1 -U postgres -d "$db" -c "REVOKE ALL ON DATABASE $db FROM PUBLIC; CREATE EXTENSION IF NOT EXISTS pgcrypto;"
done
psql -v ON_ERROR_STOP=1 -U postgres -d platform -c "CREATE EXTENSION IF NOT EXISTS postgis;"
psql -v ON_ERROR_STOP=1 -U postgres -d trip -c "CREATE EXTENSION IF NOT EXISTS postgis;"
schemas accounts identity driver_supply
schemas platform maps pricing notification trust_safety
schemas trip trip dispatch
schemas ledger payments ledger
