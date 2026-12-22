-- +goose Up

-- When the controller recorded a job's end, by its own clock.
-- finished_at is the worker's time (when the job ended there), and worker
-- clocks may be wrong; the dispatch timeout of a job waiting on a
-- concurrency key counts from when the job before it ended, so it needs a
-- time it can compare with the controller's (ListQueuedJobs). Not shown to
-- anyone. NULL while the job is unfinished, and for the jobs that ended
-- before this column existed: they fall back to finished_at.
ALTER TABLE jobs ADD COLUMN ended_at timestamptz;

-- ListQueuedJobs' look at the sharers of a key that ended recently.
CREATE INDEX jobs_keyed_ended_idx ON jobs (coalesce(ended_at, finished_at))
    WHERE cardinality(concurrency_keys) > 0;

-- +goose Down
DROP INDEX jobs_keyed_ended_idx;
ALTER TABLE jobs DROP COLUMN ended_at;
