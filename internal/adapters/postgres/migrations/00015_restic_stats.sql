-- +goose Up

-- Cached repository storage stats (ADR 0025): what restic stats
-- --mode=raw-data last measured (the deduplicated size as stored, its
-- uncompressed size and the blob count), when, and the repository's change
-- mark read before the measurement started. All NULL (and the mark zero)
-- until the first measurement; the stats are stale when the mark differs
-- from the repository's current change mark.
ALTER TABLE restic_repositories
    ADD COLUMN stats_raw_bytes          bigint      CHECK (stats_raw_bytes IS NULL OR stats_raw_bytes >= 0),
    ADD COLUMN stats_uncompressed_bytes bigint      CHECK (stats_uncompressed_bytes IS NULL OR stats_uncompressed_bytes >= 0),
    ADD COLUMN stats_blob_count         bigint      CHECK (stats_blob_count IS NULL OR stats_blob_count >= 0),
    ADD COLUMN stats_refreshed_at       timestamptz,
    ADD COLUMN stats_mark_jobs          bigint      NOT NULL DEFAULT 0 CHECK (stats_mark_jobs >= 0),
    ADD COLUMN stats_mark_finished_at   timestamptz;

-- +goose Down
ALTER TABLE restic_repositories
    DROP COLUMN stats_mark_finished_at,
    DROP COLUMN stats_mark_jobs,
    DROP COLUMN stats_refreshed_at,
    DROP COLUMN stats_blob_count,
    DROP COLUMN stats_uncompressed_bytes,
    DROP COLUMN stats_raw_bytes;
