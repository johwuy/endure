# Endure agent instructions

When asked to test Endure's manager and worker, use the `tmux` skill.

Start with `bash scripts/test.sh --help` to discover the available actions and their arguments.

Use actions to run a test in tmux and the `db` helper to validate database state. Ask the user before saving an action sequence as a scenario. A saved scenario earns its keep when you want to rerun those exact checks in one command.

The harness uses a migrated local `endure_test` database configured through `TEST_DATABASE_URL` in `.env`. For debugging, open `manager.log` or `worker-*.log` in `/tmp/endure-outage-$(id -u)/`.

## Inspect test database state

Use the harness's `db` helper for read-only SQL when you need the current run status, assignment, or worker heartbeat. Run this from the repository root.

```sh
bash -e -c '
source scripts/test-support/workers.sh
configure_test_database
db -c "SELECT run_id, status, worker_id, created_at, assigned_at FROM runs ORDER BY created_at;"
db -c "SELECT worker_id, last_heartbeat FROM workers ORDER BY last_heartbeat DESC;"
'
```

## Run reassignment example

1. Start with one worker, then create a task. Save the worker UUID printed by `start` as `WORKER_ID` and the run UUID printed by `create-task` as `RUN_ID`.

   ```sh
   bash scripts/test.sh start 1
   bash scripts/test.sh create-task
   ```

2. Wait for `assigned run` for that run in `worker-1.log`. Disconnect the first worker and start a second worker.

   ```sh
   rg -F "assigned run $RUN_ID" "/tmp/endure-outage-$(id -u)/worker-1.log" &&
     bash scripts/test.sh disconnect-worker "$WORKER_ID" &&
     bash scripts/test.sh spawn-worker
   ```

3. After the first worker's last heartbeat exceeds `HEARTBEAT_TIMEOUT` (default `30s`), use `db` to verify that the same run UUID is assigned to the second worker. You can also check for `assigned run` in `worker-2.log`.

   ```sh
   rg -F "assigned run $RUN_ID" "/tmp/endure-outage-$(id -u)/worker-2.log"
   ```

4. Reconnect the first worker. Check that `worker-1.log` shows `lost assignment for run` for that UUID, then stop the test session.

   ```sh
   bash scripts/test.sh reconnect-worker "$WORKER_ID"
   rg -F "lost assignment for run $RUN_ID" "/tmp/endure-outage-$(id -u)/worker-1.log" &&
     bash scripts/test.sh stop
   ```
