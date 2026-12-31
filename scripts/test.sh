#!/usr/bin/env bash
set -euo pipefail

scripts_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

usage() {
  cat <<'HELP'
Usage: bash scripts/test.sh start [WORKER_COUNT]
       bash scripts/test.sh logs
       bash scripts/test.sh stop

Actions:
       bash scripts/test.sh spawn-worker
       bash scripts/test.sh create-task
       bash scripts/test.sh kill-worker WORKER_ID
       bash scripts/test.sh disconnect-worker WORKER_ID
       bash scripts/test.sh reconnect-worker WORKER_ID

Scenarios:
       bash scripts/test.sh test-worker-outage WORKER_ID OUTAGE_SECONDS
       bash scripts/test.sh test-worker-outage OUTAGE_SECONDS

The outage scenario accepts a UUID from a running test session. With only a
duration, it starts and cleans up its own worker.
HELP
}

case "${1:-}" in
  start)
    shift
    if [[ $# -gt 1 ]]; then usage >&2; exit 2; fi
    exec bash "$scripts_dir/test-support/workers.sh" "${1:-1}"
    ;;
  logs|stop|spawn-worker|create-task|kill-worker|disconnect-worker|reconnect-worker)
    exec bash "$scripts_dir/test-support/workers.sh" "$@"
    ;;
  test-worker-outage)
    shift
    exec bash "$scripts_dir/scenarios/test-worker-outage.sh" "$@"
    ;;
  -h|--help)
    usage
    ;;
  *)
    usage >&2
    exit 2
    ;;
esac
