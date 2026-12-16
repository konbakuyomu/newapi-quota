#!/bin/bash
# Starts or stops the lab's quota service: service.sh start|stop
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
RUN="${RUN:-$HERE/run}"
cd "$RUN"
case "${1:-}" in
start)
  set -a
  . ./quota.env
  set +a
  nohup ./newapi-quota >>quota.out 2>&1 &
  echo $! >quota.pid
  for _ in $(seq 100); do
    curl -fsS -o /dev/null http://127.0.0.1:18091/healthz 2>/dev/null && exit 0
    sleep 0.2
  done
  echo "the quota service did not come up; see $RUN/quota.out" >&2
  exit 1
  ;;
stop)
  if [ -f quota.pid ]; then
    kill "$(cat quota.pid)" 2>/dev/null || true
    rm quota.pid
    sleep 0.5
  fi
  ;;
*)
  echo "usage: service.sh start|stop" >&2
  exit 2
  ;;
esac
