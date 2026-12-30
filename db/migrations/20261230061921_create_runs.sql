-- migrate:up
CREATE TABLE IF NOT EXISTS runs (
    run_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    worker_id UUID REFERENCES workers(worker_id),
    status TEXT NOT NULL DEFAULT 'pending'
);

-- migrate:down
DROP TABLE runs;
