-- migrate:up
ALTER TABLE runs
    ADD COLUMN created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ADD COLUMN assigned_at TIMESTAMPTZ;

-- migrate:down
ALTER TABLE runs
    DROP COLUMN assigned_at,
    DROP COLUMN created_at;
