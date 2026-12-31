#!/usr/bin/env bash

export ENDURE_TEST_DIR="/tmp/endure-outage-$UID"

is_uuid() {
  [[ "$1" =~ ^[[:xdigit:]]{8}(-[[:xdigit:]]{4}){3}-[[:xdigit:]]{12}$ ]]
}

configure_test_database() {
  cd "$(dirname "${BASH_SOURCE[0]}")/../.."
  set -a
  source .env
  set +a
  export DATABASE_URL="${TEST_DATABASE_URL:?Set TEST_DATABASE_URL in .env}"
  python3 - <<'PYCODE'
import os
from urllib.parse import urlsplit

url = urlsplit(os.environ["DATABASE_URL"])
if url.hostname not in ("127.0.0.1", "localhost") or url.port != 5432 or url.path != "/endure_test":
    raise SystemExit("TEST_DATABASE_URL must point to local Docker Compose endure_test on port 5432")
PYCODE
}

session=endure-worker-outage

tm() { tmux -S "$ENDURE_TEST_DIR/tmux.sock" "$@"; }

db() {
  docker compose exec -T postgres sh -c '
    exec psql -X -v ON_ERROR_STOP=1 -At -U "$POSTGRES_USER" -d endure_test "$@"
  ' sh "$@" </dev/null
}

free_port() {
  python3 - <<'PYCODE'
import socket

with socket.socket() as listener:
    listener.bind(("127.0.0.1", 0))
    print(listener.getsockname()[1])
PYCODE
}

wait_http() {
  local port=$1 attempt
  for ((attempt = 0; attempt < 100; attempt++)); do
    if curl -s -o /dev/null --max-time .3 "http://127.0.0.1:$port/"; then
      return 0
    fi
    sleep .05
  done
  echo "Timed out waiting for HTTP on port $port" >&2
  return 1
}

wait_for_worker_log() {
  local log=$1 pattern=$2 attempt
  for ((attempt = 0; attempt < 600; attempt++)); do
    if grep -qE "$pattern" "$log" 2>/dev/null; then
      return 0
    fi
    sleep .1
  done
  echo "Timed out waiting for $pattern in $log" >&2
  return 1
}

registered_id() {
  sed -nE 's/.*registered as worker ([[:xdigit:]-]{36})$/\1/p' "$1"
}

worker_slot() {
  local id log slot
  id=$(printf '%s' "$1" | tr 'A-F' 'a-f')
  for log in "$ENDURE_TEST_DIR"/worker-*.log; do
    [[ -f "$log" ]] || continue
    if [[ $(registered_id "$log") == "$id" ]]; then
      slot=${log##*/worker-}
      printf '%s\n' "${slot%.log}"
      return 0
    fi
  done
  echo "Worker $id is outside this test session." >&2
  return 1
}

has_window() {
  tm list-windows -t "$session" -F '#{window_name}' | grep -Fx "$1" >/dev/null
}

stop_session() {
  local log id status=0
  tm kill-session -t "$session" 2>/dev/null || true
  if [[ -f "$ENDURE_TEST_DIR/runs" ]]; then
    while IFS= read -r id; do
      if is_uuid "$id"; then
        db -c "DELETE FROM runs WHERE run_id = '$id';" || status=1
      fi
    done < "$ENDURE_TEST_DIR/runs"
  fi
  for log in "$ENDURE_TEST_DIR"/worker-*.log; do
    [[ -f "$log" ]] || continue
    id=$(registered_id "$log")
    if is_uuid "$id"; then
      db -c "DELETE FROM workers WHERE worker_id = '$id';" || status=1
    fi
  done

  if [[ "$status" -eq 0 ]]; then
    rm -rf "$ENDURE_TEST_DIR"
  else
    echo "Test data cleanup failed. Run stop again to retry." >&2
  fi
  return "$status"
}

create_task() {
  local id
  if ! tm has-session -t "$session" 2>/dev/null; then
    echo "Start a worker test session before creating a task." >&2
    return 1
  fi
  id=$(db -q -c "
    INSERT INTO runs (workflow_name, input)
    VALUES ('test-task', '{}'::jsonb)
    RETURNING run_id;
  ")
  is_uuid "$id"
  printf '%s\n' "$id" >> "$ENDURE_TEST_DIR/runs"
  printf 'Created pending run %s\n' "$id"
}

start_proxy() {
  local slot=$1 proxy_port=$2 manager_port
  manager_port=$(cat "$ENDURE_TEST_DIR/manager.port")
  tm new-window -d -t "$session" -n "proxy-$slot" \
    -e "ENDURE_PROXY_PORT=$proxy_port" -e "ENDURE_MANAGER_PORT=$manager_port" \
    -e "ENDURE_WORKER_SLOT=$slot" \
    'exec python3 "$ENDURE_TEST_DIR/proxy.py" >> "$ENDURE_TEST_DIR/proxy-$ENDURE_WORKER_SLOT.log" 2>&1'
  wait_http "$proxy_port"
}

disconnect_slot() {
  tm kill-window -t "$session:proxy-$1"
}

reconnect_slot() {
  start_proxy "$1" "$(cat "$ENDURE_TEST_DIR/worker-$1.port")"
}

spawn_worker() (
  if ! tm has-session -t "$session" 2>/dev/null; then
    echo "Start a worker test session before spawning a worker." >&2
    exit 1
  fi
  lock="$ENDURE_TEST_DIR/spawn.lock"
  if ! mkdir "$lock"; then
    echo "A worker is already being spawned." >&2
    exit 1
  fi
  trap 'rmdir "$lock"' EXIT
  slot=1
  while [[ -f "$ENDURE_TEST_DIR/worker-$slot.port" ]]; do
    ((slot += 1))
  done
  port=$(free_port)
  printf '%s\n' "$port" > "$ENDURE_TEST_DIR/worker-$slot.port"
  start_proxy "$slot" "$port"
  tm new-window -d -t "$session" -n "worker-$slot" \
    -e "MANAGER_URL=http://127.0.0.1:$port" -e "ENDURE_WORKER_SLOT=$slot" \
    'exec "$ENDURE_TEST_DIR/worker" > "$ENDURE_TEST_DIR/worker-$ENDURE_WORKER_SLOT.log" 2>&1'
  log="$ENDURE_TEST_DIR/worker-$slot.log"
  wait_for_worker_log "$log" 'registered as worker '
  id=$(registered_id "$log")
  is_uuid "$id"
  printf 'Worker %s: %s\n' "$slot" "$id"
)

worker_action() (
  action=$1
  id=$2
  slot=$(worker_slot "$id")
  lock="$ENDURE_TEST_DIR/worker-$slot.action"
  if ! mkdir "$lock"; then
    echo "An action or outage is already running for worker $id." >&2
    exit 1
  fi
  trap 'rmdir "$lock"' EXIT
  if ! has_window "worker-$slot"; then
    echo "Worker $id is no longer running." >&2
    exit 1
  fi

  case "$action" in
    kill-worker)
      tm kill-window -t "$session:worker-$slot"
      if has_window "proxy-$slot"; then disconnect_slot "$slot"; fi
      printf 'Killed worker %s\n' "$id"
      ;;
    disconnect-worker)
      if has_window "proxy-$slot"; then disconnect_slot "$slot"; fi
      printf 'Disconnected worker %s\n' "$id"
      ;;
    reconnect-worker)
      if ! has_window "proxy-$slot"; then reconnect_slot "$slot"; fi
      printf 'Reconnected worker %s\n' "$id"
      ;;
  esac
)

write_proxy() {
  cat > "$ENDURE_TEST_DIR/proxy.py" <<'PY'
import asyncio
import os


async def relay(source, destination):
    while data := await source.read(65536):
        destination.write(data)
        await destination.drain()


async def forward(client, client_writer):
    manager_writer = None
    try:
        manager, manager_writer = await asyncio.open_connection(
            "127.0.0.1", int(os.environ["ENDURE_MANAGER_PORT"])
        )
        tasks = [
            asyncio.create_task(relay(client, manager_writer)),
            asyncio.create_task(relay(manager, client_writer)),
        ]
        _, pending = await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
        for task in pending:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
    finally:
        client_writer.close()
        if manager_writer is not None:
            manager_writer.close()


async def main():
    server = await asyncio.start_server(
        forward, "127.0.0.1", int(os.environ["ENDURE_PROXY_PORT"])
    )
    async with server:
        await server.serve_forever()


asyncio.run(main())
PY
}

start_session() {
  local count=$1 manager_port slot
  db -c 'SELECT worker_id, last_heartbeat FROM workers LIMIT 0;'
  if ! mkdir -m 700 "$ENDURE_TEST_DIR"; then
    echo "A worker test session already exists. Run stop before starting another." >&2
    return 1
  fi
  trap 'status=$?; stop_session || true; exit "$status"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  write_proxy
  go build -o "$ENDURE_TEST_DIR/manager" ./manager
  go build -o "$ENDURE_TEST_DIR/worker" ./worker
  manager_port=$(free_port)
  printf '%s\n' "$manager_port" > "$ENDURE_TEST_DIR/manager.port"

  tm new-session -d -s "$session" -n manager -e "MANAGER_ADDR=127.0.0.1:$manager_port" \
    'exec "$ENDURE_TEST_DIR/manager" > "$ENDURE_TEST_DIR/manager.log" 2>&1'
  wait_http "$manager_port"
  for ((slot = 1; slot <= count; slot++)); do
    spawn_worker
  done
  trap - EXIT INT TERM
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  set -euo pipefail
  case "${1:-}" in
    kill-worker|disconnect-worker|reconnect-worker)
      if [[ $# -ne 2 ]] || ! is_uuid "$2"; then
        echo "Usage: bash scripts/test.sh $1 WORKER_ID" >&2
        exit 2
      fi
      worker_action "$1" "$2"
      exit
      ;;
  esac
  if [[ $# -ne 1 ]]; then
    echo "See bash scripts/test.sh --help for usage." >&2
    exit 2
  fi
  case "$1" in
    spawn-worker)
      cd "$(dirname "${BASH_SOURCE[0]}")/../.."
      spawn_worker
      ;;
    create-task)
      configure_test_database
      create_task
      ;;
    logs)
      if [[ ! -f "$ENDURE_TEST_DIR/manager.log" ]]; then
        echo "Start a worker test session before watching the manager log." >&2
        exit 1
      fi
      exec tail -n 40 -f "$ENDURE_TEST_DIR/manager.log"
      ;;
    stop)
      if [[ -d "$ENDURE_TEST_DIR" ]]; then
        configure_test_database
        stop_session
      fi
      ;;
    *)
      if [[ ! "$1" =~ ^[1-9][0-9]*$ ]]; then
        echo "Worker count must be a positive integer." >&2
        exit 2
      fi
      configure_test_database
      start_session "$1"
      ;;
  esac
fi
