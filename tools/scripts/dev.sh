#!/usr/bin/env bash
# Runs every service on the host against the `make up` stack, the way `make e2e` does, so the whole system can be
# explored by hand: from Postman, pgAdmin, Kafka UI, Redis Insight and Grafana (docs/06-delivery/local-stack.md).
#
#   tools/scripts/dev.sh up              build, migrate, start devidp and the 15 services, wait until all are ready
#   tools/scripts/dev.sh down            stop them (SIGTERM, then SIGKILL after 20 s)
#   tools/scripts/dev.sh status          each service's readiness and ports
#   tools/scripts/dev.sh restart <name>  rebuild and restart one service
#   tools/scripts/dev.sh logs <name>     follow one service's log
#
# Configuration is deploy/local/.env.example (as for e2e), with info logs and the e2e's short job intervals so a
# flow walked by hand does not wait minutes. Binaries, logs and pids are in build/dev (ignored by git).
# The ports are e2e's too: stop this stack before `make e2e`, or run `E2E_EXTERNAL=1 make e2e` against it.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
run="$root/build/dev"
# name:ENV_PREFIX:migrates, in start order; the BFFs last, as they call the others.
services=(identity:IDENTITY:1 driver-supply:SUPPLY:1 trip:TRIP:1 location:LOCATION:0 maps:MAPS:1 pricing:PRICING:1
  dispatch:DISPATCH:1 device-gateway:GATEWAY:0 push-router:PUSH:0 ledger:LEDGER:1 payments:PAYMENTS:1
  trust-safety:TRUST_SAFETY:1 rider-bff:RIDER_BFF:0 driver-bff:DRIVER_BFF:0 ops-bff:OPS_BFF:0)

load_env() {
  set -a; . "$root/deploy/local/.env.example"; set +a
  export LOG_LEVEL=info LOG_FORMAT=json
  export PAYMENTS_CAPTURE_SCHEDULE=0s,1s,2s TRUST_SAFETY_EVIDENCE_EVERY=5s PAYMENTS_DISPUTE_EVERY=5s
}

admin_port() { eval "echo \${${1}_ADMIN_ADDR}" | sed 's/^.*://'; }

ready() { curl -sf -m 2 "http://localhost:$1/readyz" >/dev/null; }

stop_one() {
  local f="$run/pids/$1"
  [ -f "$f" ] || return 0
  local pid; pid=$(cat "$f")
  kill -TERM -- "-$pid" 2>/dev/null || true
  for _ in $(seq 1 80); do kill -0 "$pid" 2>/dev/null || break; sleep 0.25; done
  kill -KILL -- "-$pid" 2>/dev/null || true
  rm -f "$f"
}

start_one() {
  local name=$1; shift
  set -m
  "$run/bin/$name" "$@" >>"$run/logs/$name.log" 2>&1 &
  echo $! >"$run/pids/$name"
  set +m
}

wait_ready() {
  local name=$1 port=$2
  for _ in $(seq 1 360); do ready "$port" && return 0; sleep 0.25; done
  echo "$name is not ready after 90 s; the end of build/dev/logs/$name.log:" >&2
  tail -5 "$run/logs/$name.log" >&2
  return 1
}

check_stack() {
  curl -sf -m 3 "$MAPS_VALHALLA_URL/status" >/dev/null ||
    { echo "Valhalla is not answering at $MAPS_VALHALLA_URL: run \`make maps-tiles\` once, then \`make up\`" >&2; exit 1; }
  local busy=""
  for s in "${services[@]}"; do
    IFS=: read -r name prefix _ <<<"$s"
    [ -f "$run/pids/$name" ] && continue
    port=$(admin_port "$prefix")
    lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1 && busy="$busy $name(:$port)"
  done
  [ -z "$busy" ] || { echo "ports in use by processes this script did not start:$busy (make run-* or make e2e?)" >&2; exit 1; }
}

up() {
  load_env
  check_stack
  down
  mkdir -p "$run/bin" "$run/logs" "$run/pids"
  echo "building the services"
  (cd "$root" && go run ./tools/devca >/dev/null && go build -o "$run/bin/" ./services/... ./tools/devidp)
  cd "$root"
  for s in "${services[@]}"; do
    IFS=: read -r name _ migrates <<<"$s"
    [ "$migrates" = 1 ] || continue
    "$run/bin/$name" migrate >"$run/logs/$name-migrate.log" 2>&1 ||
      { echo "$name migrate failed:" >&2; tail -5 "$run/logs/$name-migrate.log" >&2; exit 1; }
  done
  echo "starting devidp and ${#services[@]} services; logs in build/dev/logs"
  : >"$run/logs/devidp.log"
  start_one devidp
  for s in "${services[@]}"; do
    IFS=: read -r name _ _ <<<"$s"
    printf '\n--- started %s ---\n' "$(date '+%F %T')" >>"$run/logs/$name.log"
    start_one "$name" serve
  done
  for s in "${services[@]}"; do
    IFS=: read -r name prefix _ <<<"$s"
    wait_ready "$name" "$(admin_port "$prefix")"
  done
  status
}

down() {
  [ -d "$run/pids" ] || return 0
  # BFFs first, as e2e does.
  for ((i = ${#services[@]} - 1; i >= 0; i--)); do
    IFS=: read -r name _ _ <<<"${services[$i]}"
    stop_one "$name"
  done
  stop_one devidp
}

# What each service serves, for status (the admin port, main port + 1, answers /readyz).
serves() {
  case $1 in
    rider-bff) echo "HTTP :8100" ;; driver-bff) echo "HTTP :8200" ;; ops-bff) echo "HTTP :8300" ;;
    device-gateway) echo "apps :9700 (HTTP/3, HTTP/2), gRPC :9702" ;; push-router) echo "-" ;;
    identity) echo "gRPC :9200, JWKS :9202" ;; payments) echo "gRPC :9910, card page and sandbox :9912" ;;
    *) eval "echo gRPC \${${2}_GRPC_ADDR}" ;;
  esac
}

status() {
  load_env
  printf '%-15s %-6s %-6s %s\n' SERVICE STATE ADMIN SERVES
  for s in "${services[@]}"; do
    IFS=: read -r name prefix _ <<<"$s"
    port=$(admin_port "$prefix")
    state=down; ready "$port" && state=ready
    printf '%-15s %-6s :%-5s %s\n' "$name" "$state" "$port" "$(serves "$name" "$prefix")"
  done
  state=down; curl -sf -m 2 http://localhost:8400/.well-known/openid-configuration >/dev/null && state=ready
  printf '%-15s %-6s %-6s %s\n' devidp "$state" "-" "HTTP :8400 (staff sign-in)"
}

restart() {
  local name=${1:?usage: dev.sh restart <service>} prefix=""
  for s in "${services[@]}"; do IFS=: read -r n p _ <<<"$s"; [ "$n" = "$name" ] && prefix=$p; done
  [ -n "$prefix" ] || { echo "unknown service $name" >&2; exit 1; }
  load_env
  (cd "$root" && go build -o "$run/bin/" "./services/$name/cmd/$name")
  stop_one "$name"
  cd "$root"
  printf '\n--- restarted %s ---\n' "$(date '+%F %T')" >>"$run/logs/$name.log"
  start_one "$name" serve
  wait_ready "$name" "$(admin_port "$prefix")"
  echo "$name ready"
}

case "${1:-}" in
  up) up ;;
  down) down ;;
  status) status ;;
  restart) restart "${2:-}" ;;
  logs) tail -n 50 -F "$run/logs/${2:?usage: dev.sh logs <service>}.log" ;;
  *) sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
