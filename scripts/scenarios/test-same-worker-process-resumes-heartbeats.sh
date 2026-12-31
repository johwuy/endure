#!/usr/bin/env bash
set -euo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/../test-support/workers.sh"

if ! { [[ $# -eq 2 ]] && is_uuid "$1" && [[ "$2" =~ ^[0-9]+$ ]]; } &&
   ! { [[ $# -eq 1 ]] && [[ "$1" =~ ^[0-9]+$ ]]; }; then
  cat >&2 <<'HELP'
Usage: bash scripts/test.sh test-same-worker-process-resumes-heartbeats WORKER_ID OUTAGE_SECONDS
       bash scripts/test.sh test-same-worker-process-resumes-heartbeats OUTAGE_SECONDS
HELP
  exit 2
fi
configure_test_database

verify_heartbeat_recovery() (
  id=$1
  duration=$2
  slot=$(worker_slot "$id")
  log="$ENDURE_TEST_DIR/worker-$slot.log"
  lock="$ENDURE_TEST_DIR/worker-$slot.action"
  if ! mkdir "$lock"; then
    echo "An action or outage is already running for worker $id." >&2
    exit 1
  fi
  proxy_stopped=false
  restore() {
    status=$?
    trap - EXIT
    if [[ "$proxy_stopped" == true ]]; then
      reconnect_slot "$slot" || status=1
    fi
    rmdir "$lock" || true
    exit "$status"
  }
  trap restore EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  worker_pid=$(tm display-message -p -t "$session:worker-$slot.0" '#{pane_pid}')
  query="SELECT last_heartbeat AT TIME ZONE 'UTC' FROM workers WHERE worker_id = '$id';"
  wait_for_worker_log "$log" 'heartbeat sent'
  refused_before=$(awk '/heartbeat:.*connection refused/ {count++} END {print count+0}' "$log")
  disconnect_slot "$slot"
  proxy_stopped=true
  before=$(db -c "$query")
  [[ -n "$before" ]]
  printf 'Worker %s disconnected for at least %s seconds\n' "$id" "$duration"
  printf 'Last heartbeat at disconnect (UTC): %s\n' "$before"

  sleep "$duration"
  during=$(db -c "$query")
  printf 'Last heartbeat before reconnect (UTC): %s\n' "$during"
  refused_after=$(awk '/heartbeat:.*connection refused/ {count++} END {print count+0}' "$log")
  printf 'Heartbeats refused during outage: %s\n' "$((refused_after - refused_before))"
  reconnect_slot "$slot"
  proxy_stopped=false
  [[ "$before" == "$during" ]] || { echo "Heartbeat changed during the outage" >&2; exit 1; }

  for ((attempt = 0; attempt < 120; attempt++)); do
    after=$(db -c "$query")
    if [[ "$after" > "$during" ]]; then
      break
    fi
    sleep .25
  done
  [[ "$after" > "$during" ]] || { echo "Heartbeat did not resume" >&2; exit 1; }
  [[ $(tm display-message -p -t "$session:worker-$slot.0" '#{pane_pid}') == "$worker_pid" ]]
  [[ $(registered_id "$log") == "$id" ]]
  printf 'Heartbeat resumed on the same worker ID (UTC): %s\n' "$after"
)


if [[ $# -eq 2 ]]; then
  verify_heartbeat_recovery "$(printf '%s' "$1" | tr 'A-F' 'a-f')" "$2"
else
  duration=$1
  ENDURE_TEST_DIR="$(mktemp -d /tmp/endure-outage.XXXXXX)/session"
  start_session 1
  trap 'status=$?; stop_session || status=1; rmdir "$(dirname "$ENDURE_TEST_DIR")"; exit "$status"' EXIT
  verify_heartbeat_recovery "$(registered_id "$ENDURE_TEST_DIR/worker-1.log")" "$duration"
fi
