# Endure agent instructions

When asked to test Endure's manager and worker, use the `tmux` skill.

Use `bash scripts/test.sh` to manage test sessions and run scenarios against a migrated local `endure_test` database with `TEST_DATABASE_URL` in `.env`.

```sh
bash scripts/test.sh start 2
bash scripts/test.sh logs
bash scripts/test.sh test-same-worker-process-resumes-heartbeats WORKER_UUID 15
bash scripts/test.sh stop
```

`start` launches one manager and the specified number of workers in tmux. Run `logs` in a separate terminal and press Ctrl+C to stop watching. Replace `WORKER_UUID` with a UUID from the launcher output or manager heartbeat log. The outage scenario disconnects that worker for the specified number of seconds and verifies that its heartbeat resumes on the same UUID. The other workers stay connected. Use `stop` to end the session and remove its worker rows.

Use these actions to change a running test session:

```sh
bash scripts/test.sh spawn-worker
bash scripts/test.sh disconnect-worker WORKER_UUID
bash scripts/test.sh reconnect-worker WORKER_UUID
bash scripts/test.sh kill-worker WORKER_UUID
```

Disconnect cuts the connection and leaves the worker process running. Reconnect restores the connection to the same process. Kill ends the worker process and keeps its database row available for inspection until `stop`.

To verify heartbeat recovery with a temporary worker, use `bash scripts/test.sh test-same-worker-process-resumes-heartbeats 15`.
