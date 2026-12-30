-- migrate:up
ALTER TABLE runs
    ADD COLUMN workflow_name TEXT NOT NULL,
    ADD COLUMN input JSONB NOT NULL;

-- migrate:down
ALTER TABLE runs
    DROP COLUMN input,
    DROP COLUMN workflow_name;
