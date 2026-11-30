-- +goose Up

-- The repository a job or schedule reads snapshots from: the source of a
-- restic_copy (its destination is repository_id). Set at creation and never
-- changed on jobs, like repository_id; the job filter and a repository's
-- schedule count and deletion match either column.
ALTER TABLE jobs ADD COLUMN source_repository_id uuid REFERENCES restic_repositories (id);
CREATE INDEX jobs_source_repository_idx ON jobs (source_repository_id, id DESC) WHERE source_repository_id IS NOT NULL;

ALTER TABLE schedules ADD COLUMN source_repository_id uuid REFERENCES restic_repositories (id);
CREATE INDEX schedules_source_repository_idx ON schedules (source_repository_id) WHERE source_repository_id IS NOT NULL;

-- +goose Down
-- Copies cannot be represented without these columns: they are dropped with
-- their deliveries (job_samples and job_remotes cascade; schedule runs and
-- links cascade; jobs.schedule_id is set NULL).
DELETE FROM deliveries WHERE job_id IN (SELECT id FROM jobs WHERE source_repository_id IS NOT NULL);
DELETE FROM jobs WHERE source_repository_id IS NOT NULL;
DELETE FROM schedules WHERE source_repository_id IS NOT NULL;
DROP INDEX schedules_source_repository_idx;
ALTER TABLE schedules DROP COLUMN source_repository_id;
DROP INDEX jobs_source_repository_idx;
ALTER TABLE jobs DROP COLUMN source_repository_id;
