-- migrate:up
ALTER TABLE runs ADD CONSTRAINT pending_runs_must_be_unowned
    CHECK (status <> 'pending' OR worker_id IS NULL);

-- migrate:down
ALTER TABLE runs DROP CONSTRAINT pending_runs_must_be_unowned;
