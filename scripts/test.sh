#!/usr/bin/env bash
set -euo pipefail

scripts_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

usage() {
  cat <<'HELP'
Usage: bash scripts/test.sh COMMAND [ARGS]

Session commands:
       start [WORKER_COUNT]         Start the manager and workers in tmux. Defaults to one worker.
       logs                         Follow the manager log. Press Ctrl+C to stop following.
       stop                         Stop the session and delete the workers and runs it created.

Actions for an active session:
       spawn-worker                 Start another worker and print its UUID.
       create-task                  Insert a pending test run and print its UUID.
       kill-worker WORKER_ID        Stop the worker process and keep its database row until stop.
       disconnect-worker WORKER_ID  Cut the worker's connection to the manager. The process keeps running.
       reconnect-worker WORKER_ID   Restore the same worker's connection to the manager.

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
  -h|--help)
    usage
    ;;
  *)
    usage >&2
    exit 2
    ;;
esac
