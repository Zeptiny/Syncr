-- +goose Up

-- Every read of a repository with its statistics (the repository list, the
-- dashboard and each scrape of /metrics) looks up its newest backup and
-- check and counts the jobs that may have changed its snapshots. With
-- jobs_repository_idx (repository_id, id) that read the table's row of
-- every job the repository ever had, twice when it had no check: about 3
-- seconds for ten repositories with 40,000 jobs each. This index finds the
-- newest job of a kind at once and holds every column these lookups read,
-- so they are index-only scans.
--
-- It replaces jobs_repository_idx, whose other reader, the job list's
-- repository filter, only needs repository_id first. It is a quarter
-- larger, and a change of a job writes the same number of index entries as
-- before (the columns are in jobs_totals_idx already).
CREATE INDEX jobs_repository_kind_idx ON jobs (repository_id, kind, id DESC)
    INCLUDE (status, created_at, dispatched_at, started_at, finished_at)
    WHERE repository_id IS NOT NULL;
DROP INDEX jobs_repository_idx;

-- +goose Down
CREATE INDEX jobs_repository_idx ON jobs (repository_id, id DESC) WHERE repository_id IS NOT NULL;
DROP INDEX jobs_repository_kind_idx;
