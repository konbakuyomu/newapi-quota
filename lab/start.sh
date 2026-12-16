#!/bin/bash
# Starts an isolated lab on this machine and prepares it: New API (the binary you name) on a fresh
# PostgreSQL database, two fake upstreams, the quota service, and one address in front of both.
# Nothing here touches a real deployment. See README.md.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
RUN="${RUN:-$HERE/run}"
: "${NEWAPI_BIN:?set NEWAPI_BIN to the New API binary to test}"
PSQL_ADMIN="${PSQL_ADMIN:-runuser -u postgres -- psql}" # how to run psql as a PostgreSQL superuser
PG="127.0.0.1:${PGPORT:-5432}"

"$HERE/stop.sh"
mkdir -p "$RUN/logs"
cd "$RUN"

# A fresh database every time. The names are fixed and end in _lab.
$PSQL_ADMIN -q -v ON_ERROR_STOP=1 <<'SQL'
DROP DATABASE IF EXISTS newapi_lab;
DROP ROLE IF EXISTS quota_lab;
DROP ROLE IF EXISTS newapi_lab;
CREATE ROLE newapi_lab LOGIN PASSWORD 'newapi_lab';
CREATE DATABASE newapi_lab OWNER newapi_lab;
SQL

background() { # name, command...
  local name=$1
  shift
  nohup "$@" >"$name.out" 2>&1 &
  echo $! >"$name.pid"
}
wait_for() { # url
  for _ in $(seq 100); do
    curl -fsS -o /dev/null "$1" 2>/dev/null && return 0
    sleep 0.2
  done
  echo "no answer from $1" >&2
  return 1
}

background mock python3 "$HERE/mock_upstream.py" 18081
background mock-fail python3 "$HERE/mock_upstream.py" 18083 fail
SQL_DSN="postgresql://newapi_lab:newapi_lab@$PG/newapi_lab" GIN_MODE=release \
  SESSION_SECRET=lab-session-secret-0123456789 CRYPTO_SECRET=lab-crypto-secret-0123456789 \
  CRITICAL_RATE_LIMIT=1000 \
  background newapi "$NEWAPI_BIN" --port 13000 --log-dir ./logs
wait_for http://127.0.0.1:13000/api/status

# Users, channels, prices, API keys, the gate plugin and an access token for the service.
python3 "$HERE/setup.py" "$RUN"

# The service's database role, exactly as in a deployment.
$PSQL_ADMIN -q -v ON_ERROR_STOP=1 -d newapi_lab -v role=quota_lab -v password=quota_lab -f "$HERE/../deploy/privileges.sql"

(cd "$HERE/.." && go build -o "$RUN/newapi-quota" ./cmd/newapi-quota)
cat >quota.env <<ENV
DATABASE_URL=postgres://quota_lab:quota_lab@$PG/newapi_lab
NEWAPI_URL=http://127.0.0.1:13000
NEWAPI_TOKEN_FILE=$RUN/newapi_token
GATE_SECRET=lab-gate-secret-0123456789abcdef
LISTEN=127.0.0.1:18090
GATE_LISTEN=127.0.0.1:18091
QUOTA_TIMEZONE=Asia/Shanghai
ENV
"$HERE/service.sh" start
background front python3 "$HERE/front.py" 18080 http://127.0.0.1:13000 http://127.0.0.1:18090
wait_for http://127.0.0.1:18080/quota/
echo "lab is up: New API and the pages on http://127.0.0.1:18080 (pages under /quota/); details in $RUN/lab.json"
