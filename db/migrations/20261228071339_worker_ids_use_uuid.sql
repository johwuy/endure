-- migrate:up
ALTER TABLE workers ALTER COLUMN worker_id DROP IDENTITY;
ALTER TABLE workers ALTER COLUMN worker_id TYPE UUID USING gen_random_uuid();
ALTER TABLE workers ALTER COLUMN worker_id SET DEFAULT gen_random_uuid();

-- migrate:down
ALTER TABLE workers RENAME COLUMN worker_id TO previous_worker_id;
ALTER TABLE workers ADD COLUMN worker_id BIGINT GENERATED ALWAYS AS IDENTITY;
ALTER TABLE workers DROP COLUMN previous_worker_id;
ALTER TABLE workers ADD PRIMARY KEY (worker_id);
