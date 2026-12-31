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

Scenarios:
       bash scripts/test.sh test-same-worker-process-resumes-heartbeats WORKER_ID OUTAGE_SECONDS
       bash scripts/test.sh test-same-worker-process-resumes-heartbeats OUTAGE_SECONDS

Disconnect a worker and verify that the same process resumes heartbeats.
Pass a worker UUID from a running test session, or pass only a duration to
start and clean up a temporary test session.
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
  test-same-worker-process-resumes-heartbeats)
    shift
    exec bash "$scripts_dir/scenarios/test-same-worker-process-resumes-heartbeats.sh" "$@"
    ;;
  -h|--help)
    usage
    ;;
  *)
    usage >&2
    exit 2
    ;;
esac
