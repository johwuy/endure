# Endure

Endure is a lightweight, PostgreSQL-backed durable execution engine written in Go. It is an exploration of how distributed systems can preserve workflow progress and transfer execution ownership when workers fail.

## Current state

- Workers register with a manager and receive a unique UUID stored in PostgreSQL.
- Workers periodically send heartbeats. The manager persists the last heartbeat for each worker.
- `POST /workers/heartbeat` returns `204 No Content` with only a `worker_id`. With a `run_id`, it returns `200 OK` and an `owns_run` boolean indicating whether the run is still assigned to that worker.
- Workers continue attempting heartbeats during network failures and reuse their existing identity when connectivity returns.
- Idle workers request work after sending a heartbeat. Assigned workers include their run ID in heartbeats. When the manager reports that ownership was lost, the worker discards the assignment and requests work again.
- The run schema records workflow input, status, and worker ownership. A database constraint prevents pending runs from having an owner.
- The manager assigns the oldest eligible run by creation time, including pending runs and runs assigned to a worker whose heartbeat exceeds `HEARTBEAT_TIMEOUT` (default `30s`).
- `POST /workers/request-work` accepts `{"worker_id":"<uuid>"}` and returns `200 OK` with `{"run_id":"<uuid>"}` for an existing or newly claimed assignment, or `204 No Content` when no run is available.
- `POST /workers/complete-run` accepts a `worker_id` and `run_id`. It marks the run completed and returns `204 No Content` if the worker owns the assignment. A retry by the worker that completed the run also returns `204`. A rejected completion returns `409 Conflict`.
- Tests cover worker registration, heartbeat handling, and work assignment.

Workflow execution, fencing stale workers, and durable workflow replay are not yet implemented.

## Getting started

Prerequisites: Go 1.27.5, Docker with Compose, and dbmate.

Start PostgreSQL:

```sh
docker compose up -d
```

Create a local `.env` file using the development database settings from Docker Compose:

```dotenv
DATABASE_URL=postgres://admin:password@127.0.0.1:5432/endure?sslmode=disable
MANAGER_ADDR=127.0.0.1:8080
MANAGER_URL=http://127.0.0.1:8080
HEARTBEAT_INTERVAL=5s
HEARTBEAT_TIMEOUT=30s
TEST_DATABASE_URL=postgres://admin:password@127.0.0.1:5432/endure_test?sslmode=disable
```

Apply database migrations:

```sh
dbmate up
```

Start the manager and worker in separate terminals, from the repository root:

```sh
go run ./manager
```

```sh
go run ./worker
```

## Testing

Create and migrate a separate test database:

```sh
docker compose exec -T postgres createdb -U admin endure_test
DATABASE_URL="postgres://admin:password@127.0.0.1:5432/endure_test?sslmode=disable" dbmate up
go test ./...
```

The end-to-end harness also requires Bash, tmux, Python 3, and curl.

To create a pending test run, start a test session and run `bash scripts/test.sh create-task`. The command prints the run ID. `bash scripts/test.sh stop` removes runs created by the session.

For other test harness commands, see `bash scripts/test.sh --help`.
