#!/bin/bash
# Stops the lab's processes (only the ones start.sh started). The database is kept until the next start.
HERE="$(cd "$(dirname "$0")" && pwd)"
RUN="${RUN:-$HERE/run}"
for name in front quota newapi mock mock-fail; do
  if [ -f "$RUN/$name.pid" ]; then
    kill "$(cat "$RUN/$name.pid")" 2>/dev/null
    rm "$RUN/$name.pid"
  fi
done
sleep 0.5
