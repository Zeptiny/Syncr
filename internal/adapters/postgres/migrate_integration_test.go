//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/workers"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// jobsFilterAll lists every job.
func jobsFilterAll() jobs.ListFilter { return jobs.ListFilter{Limit: -1} }

// appliedVersions returns the goose bookkeeping rows of the store's database.
func appliedVersions(t *testing.T, s *Store) []int64 {
	t.Helper()
	rows, err := s.pool.Query(t.Context(),
		"SELECT version_id FROM goose_db_version WHERE is_applied AND version_id > 0 ORDER BY version_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func tableExists(t *testing.T, s *Store, name string) bool {
	t.Helper()
	var ok bool
	err := s.pool.QueryRow(t.Context(), "SELECT to_regclass($1) IS NOT NULL", "public."+name).Scan(&ok)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

var schemaTables = []string{
	"workers", "enrollment_tokens", "jobs", "job_samples",
	"users", "sessions", "api_tokens", "remotes", "union_members", "job_remotes",
	"contacts", "schedules", "schedule_remotes", "schedule_contacts", "schedule_runs", "deliveries",
	"restic_repositories", "restic_snapshots", "schedule_groups",
}

// milestone4Tables are the tables of migration 00003.
var milestone4Tables = []string{"contacts", "schedules", "schedule_remotes", "schedule_contacts", "schedule_runs", "deliveries"}

// milestone5Tables are the tables of migration 00007.
var milestone5Tables = []string{"restic_repositories", "restic_snapshots"}

// allVersions are the versions of the embedded migrations.
var allVersions = []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19}

func columnExists(t *testing.T, s *Store, table, column string) bool {
	t.Helper()
	var ok bool
	err := s.pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2)`, table, column).Scan(&ok)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestMigrateIdempotent(t *testing.T) {
	s := openStore(t, createDB(t, false))
	for _, table := range schemaTables {
		if tableExists(t, s, table) {
			t.Fatalf("table %s exists before Migrate", table)
		}
	}
	for i := range 3 {
		if err := s.Migrate(t.Context()); err != nil {
			t.Fatalf("Migrate #%d: %v", i+1, err)
		}
	}
	for _, table := range schemaTables {
		if !tableExists(t, s, table) {
			t.Errorf("table %s missing after Migrate", table)
		}
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
}

// TestMigrateConcurrent starts several "controllers" (separate stores, as in
// separate processes) plus several callers on one store, all migrating an
// empty database at once.
func TestMigrateConcurrent(t *testing.T) {
	name := createDB(t, false)
	stores := make([]*Store, 4)
	for i := range stores {
		stores[i] = openStore(t, name)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 16 {
		wg.Go(func() { errs <- stores[i%len(stores)].Migrate(t.Context()) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent Migrate: %v", err)
		}
	}
	if got := appliedVersions(t, stores[0]); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v (each migration applied once)", got, allVersions)
	}
}

// TestMigrateRefusesNewerSchema: a database that a newer version migrated
// is refused with a message that says so, and nothing in it changes.
func TestMigrateRefusesNewerSchema(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	newest := allVersions[len(allVersions)-1]
	if _, err := s.pool.Exec(ctx, "INSERT INTO goose_db_version (version_id, is_applied) VALUES ($1, true)", newest+1); err != nil {
		t.Fatal(err)
	}
	before := appliedVersions(t, s)
	err := s.Migrate(ctx)
	if !errors.Is(err, ErrNewerSchema) {
		t.Fatalf("Migrate = %v, want ErrNewerSchema", err)
	}
	for _, want := range []string{fmt.Sprintf("version %d,", newest+1), fmt.Sprintf("up to %d;", newest), "docs/upgrade.md"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not say %q: %v", want, err)
		}
	}
	if got := appliedVersions(t, s); !slices.Equal(got, before) {
		t.Errorf("applied versions = %v, want %v unchanged", got, before)
	}
	// Back on the version the binary knows, it migrates (nothing) again.
	if _, err := s.pool.Exec(ctx, "DELETE FROM goose_db_version WHERE version_id = $1", newest+1); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Errorf("Migrate at its own version: %v", err)
	}
}

// TestMigrateBlocksOnLock checks the advisory lock: while another session
// holds it, Migrate waits (and gives up with the context), and it proceeds
// once the lock is released.
func TestMigrateBlocksOnLock(t *testing.T) {
	s := openStore(t, createDB(t, false))
	ctx := t.Context()
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
		t.Fatal(err)
	}

	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	err = s.Migrate(short)
	cancel()
	if err == nil {
		t.Fatal("Migrate succeeded while the lock was held")
	}
	if tableExists(t, s, "workers") {
		t.Fatal("Migrate changed the schema without holding the lock")
	}

	done := make(chan error, 1)
	go func() { done <- s.Migrate(ctx) }()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", migrationLockID); err != nil {
		t.Fatal(err)
	}
	conn.Release()
	if err := <-done; err != nil {
		t.Fatalf("Migrate after unlock: %v", err)
	}
	if !tableExists(t, s, "workers") {
		t.Error("schema missing after Migrate")
	}
}

func TestMigrateDownUp(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()

	if _, err := p.DownTo(ctx, 0); err != nil {
		t.Fatalf("down: %v", err)
	}
	for _, table := range schemaTables {
		if tableExists(t, s, table) {
			t.Errorf("table %s survived the down migration", table)
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	for _, table := range schemaTables {
		if !tableExists(t, s, table) {
			t.Errorf("table %s missing after down+up", table)
		}
	}
}

// TestMigrateUsersRemotesDown checks the down migration of 00002: back at
// version 1 the Milestone 3 tables are gone and jobs has its Milestone 2
// columns again; migrating up restores version 2.
func TestMigrateUsersRemotesDown(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	// A Milestone 3 job, which the down migration drops.
	w := newTestWorker()
	if err := s.CreateWorker(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateJob(ctx, newTestJob(w.ID, seedUser(t, s))); err != nil {
		t.Fatal(err)
	}
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()

	if _, err := p.DownTo(ctx, 1); err != nil {
		t.Fatalf("down to 1: %v", err)
	}
	for _, table := range []string{"users", "sessions", "api_tokens", "remotes", "union_members", "job_remotes"} {
		if tableExists(t, s, table) {
			t.Errorf("table %s survived the down migration", table)
		}
	}
	if !columnExists(t, s, "jobs", "spec_enc") || columnExists(t, s, "jobs", "owner_id") ||
		columnExists(t, s, "jobs", "definition") || columnExists(t, s, "jobs", "search_text") {
		t.Error("jobs does not have its version 1 columns after the down migration")
	}
	var jobs int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM jobs").Scan(&jobs); err != nil || jobs != 0 {
		t.Errorf("jobs after down = (%d, %v), want 0", jobs, err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, []int64{1}) {
		t.Errorf("applied versions = %v, want [1]", got)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	if !columnExists(t, s, "jobs", "owner_id") || columnExists(t, s, "jobs", "spec_enc") {
		t.Error("jobs does not have its version 2 columns after up")
	}
}

// TestMigrateSchedulesNotificationsDown checks migration 00003: going up it
// suffixes duplicate live worker names and marks finished job history
// notified; going down to version 2 removes its tables and columns, and
// migrating up again restores version 3.
func TestMigrateSchedulesNotificationsDown(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()

	if _, err := p.DownTo(ctx, 2); err != nil {
		t.Fatalf("down to 2: %v", err)
	}
	for _, table := range milestone4Tables {
		if tableExists(t, s, table) {
			t.Errorf("table %s survived the down migration", table)
		}
	}
	if columnExists(t, s, "workers", "labels") || columnExists(t, s, "jobs", "schedule_id") || columnExists(t, s, "jobs", "notified_at") {
		t.Error("the 00003 columns survived the down migration")
	}
	if got := appliedVersions(t, s); !slices.Equal(got, []int64{1, 2}) {
		t.Errorf("applied versions = %v, want [1 2]", got)
	}

	// Version 2 data the up migration rewrites: two live workers named
	// alike (and a removed one), and a finished job.
	owner := seedUser(t, s)
	const insertWorker = `INSERT INTO workers (id, name, mode, secret_enc, info, created_at, removed_at)
		VALUES ($1, $2, 'active', '\x00', '{}', now(), $3)`
	// UUIDv7 IDs of the same millisecond (equal timestamp bits, so equal
	// first 12 hex digits), in creation order. Among them: three live
	// duplicates, a removed one, a live name equal to the first suffix the
	// duplicates would get, and duplicates of the maximum length.
	long := strings.Repeat("x", 64)
	workers := []struct {
		name, want string
		removed    bool
	}{
		{name: "nas", want: "nas"},
		{name: "NAS", want: "NAS-3"}, // "nas-2" is taken by a live worker
		{name: "nas", want: "nas", removed: true},
		{name: "Nas", want: "Nas-4"}, // "NAS-3" was taken by the rename above
		{name: "nas-2", want: "nas-2"},
		{name: long, want: long},
		{name: strings.ToUpper(long), want: strings.ToUpper(long[:62]) + "-2"},
	}
	ids := make([]string, len(workers))
	for i, w := range workers {
		ids[i] = fmt.Sprintf("0193a1b2-c3d4-7abc-8def-%012x", i+1)
		var removed *time.Time
		if w.removed {
			now := time.Now()
			removed = &now
		}
		if _, err := s.pool.Exec(ctx, insertWorker, ids[i], w.name, removed); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO jobs (id, worker_id, owner_id, kind, status, definition, created_at, queued_at, finished_at, exit_code, version)
		VALUES ('00000000-0000-7000-8000-000000000010', $1, $2, 'rclone_transfer', 'succeeded', '{}', now(), now(), now(), 0, 1),
		       ('00000000-0000-7000-8000-000000000011', $1, $2, 'rclone_transfer', 'queued', '{}', now(), now(), NULL, -1, 1)`,
		ids[0], owner.String()); err != nil {
		t.Fatal(err)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	for _, table := range milestone4Tables {
		if !tableExists(t, s, table) {
			t.Errorf("table %s missing after up", table)
		}
	}
	names := map[string]string{}
	rows, err := s.pool.Query(ctx, "SELECT id::text, name FROM workers ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatal(err)
		}
		names[id] = name
	}
	rows.Close()
	for i, w := range workers {
		if got := names[ids[i]]; got != w.want {
			t.Errorf("worker %d (%q) is named %q after up, want %q", i+1, w.name, got, w.want)
		}
	}
	var notified, pending int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE notified_at IS NOT NULL), count(*) FILTER (WHERE notified_at IS NULL) FROM jobs`).
		Scan(&notified, &pending); err != nil || notified != 1 || pending != 1 {
		t.Errorf("notified jobs = %d, unnotified = %d (%v); want the finished one marked", notified, pending, err)
	}
	// The unique index now holds.
	w := newTestWorker()
	w.Name = "Nas"
	wantErr := s.CreateWorker(ctx, w)
	if !errors.Is(wantErr, domain.ErrAlreadyExists) {
		t.Errorf("CreateWorker(taken name) = %v, want ErrAlreadyExists", wantErr)
	}
}

// TestMigrateResticDown checks migration 00007: going down to version 6
// removes the restic tables and columns, together with the restic jobs and
// schedules (and their deliveries), which cannot exist without them; other
// jobs survive. Migrating up again restores version 7.
func TestMigrateResticDown(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	owner := seedUser(t, s)
	w := newTestWorker()
	if err := s.CreateWorker(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateJob(ctx, newTestJob(w.ID, owner)); err != nil {
		t.Fatal(err)
	}
	// Version 7 data the down migration drops: a repository with a cached
	// snapshot, a restic job with a delivery and a restic schedule.
	const (
		remote = "00000000-0000-7000-8000-000000000101"
		repo   = "00000000-0000-7000-8000-000000000102"
		job    = "00000000-0000-7000-8000-000000000103"
		sched  = "00000000-0000-7000-8000-000000000104"
		cont   = "00000000-0000-7000-8000-000000000105"
		deliv  = "00000000-0000-7000-8000-000000000106"
	)
	hex64 := strings.Repeat("ab", 32)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO remotes (id, owner_id, name, backend_type, options, created_at, updated_at, version)
			VALUES ($1, $2, 'B2', 'b2', '{}', now(), now(), 1)`, []any{remote, owner.String()}},
		{`INSERT INTO restic_repositories (id, owner_id, name, remote_id, path, password_enc, restic_id, created_at, updated_at)
			VALUES ($1, $2, 'Photos', $3, 'restic', '\x00', $4, now(), now())`, []any{repo, owner.String(), remote, hex64}},
		{`INSERT INTO restic_snapshots (repository_id, snapshot_id, taken_at) VALUES ($1, $2, now())`, []any{repo, hex64}},
		{`INSERT INTO jobs (id, worker_id, owner_id, kind, status, definition, created_at, queued_at, exit_code, version, repository_id, concurrency_keys)
			VALUES ($1, $2, $3, 'restic_backup', 'queued', '{}', now(), now(), -1, 1, $4, $5)`,
			[]any{job, w.ID.String(), owner.String(), repo, []string{"restic-repo:" + repo}}},
		{`INSERT INTO schedules (id, owner_id, name, cron, timezone, kind, definition, worker_id, missed_action, overlap,
			enabled, created_at, updated_at, version, repository_id)
			VALUES ($1, $2, 'Nightly', '0 2 * * *', 'UTC', 'restic_backup', '{}', $3, 'run_late', 'skip', false, now(), now(), 1, $4)`,
			[]any{sched, owner.String(), w.ID.String(), repo}},
		{`INSERT INTO contacts (id, owner_id, name, channel_type, created_at, updated_at) VALUES ($1, $2, 'Me', 'webhook', now(), now())`,
			[]any{cont, owner.String()}},
		{`INSERT INTO deliveries (id, contact_id, owner_id, event, dedupe_key, job_id, payload, status, max_attempts, next_attempt_at, created_at)
			VALUES ($1, $2, $3, 'succeeded', $4, $5, '{}', 'pending', 5, now(), now())`,
			[]any{deliv, cont, owner.String(), "job:" + job + ":succeeded", job}},
	} {
		if _, err := s.pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("%s: %v", stmt.sql, err)
		}
	}
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()

	if _, err := p.DownTo(ctx, 6); err != nil {
		t.Fatalf("down to 6: %v", err)
	}
	for _, table := range milestone5Tables {
		if tableExists(t, s, table) {
			t.Errorf("table %s survived the down migration", table)
		}
	}
	if columnExists(t, s, "jobs", "repository_id") || columnExists(t, s, "jobs", "concurrency_keys") || columnExists(t, s, "schedules", "repository_id") {
		t.Error("the 00007 columns survived the down migration")
	}
	var jobCount, scheduleCount, deliveryCount int
	if err := s.pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM jobs), (SELECT count(*) FROM schedules), (SELECT count(*) FROM deliveries)").
		Scan(&jobCount, &scheduleCount, &deliveryCount); err != nil || jobCount != 1 || scheduleCount != 0 || deliveryCount != 0 {
		t.Errorf("after down: %d jobs, %d schedules, %d deliveries (%v); want the transfer job only", jobCount, scheduleCount, deliveryCount, err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, []int64{1, 2, 3, 4, 5, 6}) {
		t.Errorf("applied versions = %v, want [1 2 3 4 5 6]", got)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	for _, table := range milestone5Tables {
		if !tableExists(t, s, table) {
			t.Errorf("table %s missing after up", table)
		}
	}
	if !columnExists(t, s, "jobs", "concurrency_keys") || !columnExists(t, s, "schedules", "repository_id") {
		t.Error("the 00007 columns are missing after up")
	}
	// The surviving job reads back without a repository or keys.
	js, err := s.ListJobs(ctx, jobsFilterAll())
	if err != nil || len(js) != 1 || !js[0].RepositoryID.IsZero() || js[0].ConcurrencyKeys != nil {
		t.Errorf("jobs after up = %+v (%v)", js, err)
	}
}

// TestMigrateWorkerInfoEpoch checks migration 00008: the info stored before
// it is the Hello of the worker's current epoch (a running worker does not
// send it again), so it is tagged with that epoch; a worker that never
// connected keeps its enrollment info untagged. Down removes the tags.
func TestMigrateWorkerInfoEpoch(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 7); err != nil {
		t.Fatalf("down to 7: %v", err)
	}
	const (
		running = "00000000-0000-7000-8000-000000000201"
		never   = "00000000-0000-7000-8000-000000000202"
	)
	for _, w := range []struct{ id, name, epoch, info string }{
		{running, "nas", "e1", `{"version":"v2.0.0","os":"linux","features":["probe","restic.v2"]}`},
		{never, "pc", "", `{"os":"windows","arch":"amd64"}`},
	} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO workers (id, name, mode, secret_enc, info, epoch, created_at)
			VALUES ($1, $2, 'active', '\x00', $3, $4, now())`, w.id, w.name, w.info, w.epoch); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	got, err := s.GetWorker(ctx, mustWorkerID(t, running))
	if err != nil || got.Info.Epoch != "e1" || !got.InfoCurrent() || got.Info.Version != "v2.0.0" || !got.Info.HasFeatures("restic.v2") {
		t.Errorf("connected worker after up = %+v (%v), want its info tagged with e1", got.Info, err)
	}
	got, err = s.GetWorker(ctx, mustWorkerID(t, never))
	if err != nil || got.Info.Epoch != "" || got.InfoCurrent() || got.Info.OS != "windows" {
		t.Errorf("never connected worker after up = %+v (%v)", got.Info, err)
	}
	if _, err := p.DownTo(ctx, 7); err != nil {
		t.Fatalf("down to 7 again: %v", err)
	}
	var tagged int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM workers WHERE info ? 'epoch'`).Scan(&tagged); err != nil || tagged != 0 {
		t.Errorf("tagged infos after down = %d (%v), want 0", tagged, err)
	}
}

// TestMigrateRelease checks migration 00009: it adds the partial index on
// deliveries.schedule_id that deleting a schedule uses, down removes it and
// up restores it.
func TestMigrateRelease(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	indexDef := func() string {
		t.Helper()
		var def string
		err := s.pool.QueryRow(ctx, "SELECT coalesce((SELECT indexdef FROM pg_indexes WHERE indexname = 'deliveries_schedule_idx'), '')").Scan(&def)
		if err != nil {
			t.Fatal(err)
		}
		return def
	}
	if def := indexDef(); !strings.Contains(def, "(schedule_id)") || !strings.Contains(def, "WHERE (schedule_id IS NOT NULL)") {
		t.Errorf("deliveries_schedule_idx = %q, want a partial index on schedule_id", def)
	}
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 8); err != nil {
		t.Fatalf("down to 8: %v", err)
	}
	if def := indexDef(); def != "" {
		t.Errorf("deliveries_schedule_idx survived the down migration: %q", def)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions[:8]) {
		t.Errorf("applied versions = %v, want %v", got, allVersions[:8])
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if indexDef() == "" {
		t.Error("deliveries_schedule_idx is missing after up")
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
}

// TestMigrateJobHooks checks migration 00010: it adds jobs.hook_runs, down
// removes it and up restores it; a job that was there before reads back
// without hook runs.
func TestMigrateJobHooks(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	w := newTestWorker()
	if err := s.CreateWorker(ctx, w); err != nil {
		t.Fatal(err)
	}
	j := newTestJob(w.ID, seedUser(t, s))
	j.HookRuns = []jobs.HookRun{{Name: "stop-app", Phase: domain.HookBefore, Status: domain.HookSucceeded, Output: "stopped"}}
	if _, err := s.CreateJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetJob(ctx, j.ID); err != nil || len(got.HookRuns) != 1 || got.HookRuns[0] != j.HookRuns[0] {
		t.Fatalf("GetJob = %+v, %v; want the hook run", got.HookRuns, err)
	}
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 9); err != nil {
		t.Fatalf("down to 9: %v", err)
	}
	if columnExists(t, s, "jobs", "hook_runs") {
		t.Error("jobs.hook_runs survived the down migration")
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions[:9]) {
		t.Errorf("applied versions = %v, want %v", got, allVersions[:9])
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	// The job is one from before the column existed now.
	var runs string
	if err := s.pool.QueryRow(ctx, `SELECT hook_runs::text FROM jobs WHERE id = $1`, j.ID.String()).Scan(&runs); err != nil || runs != "[]" {
		t.Errorf("hook_runs of a job from before the migration = %q (%v), want []", runs, err)
	}
	if got, err := s.GetJob(ctx, j.ID); err != nil || got.HookRuns != nil {
		t.Errorf("GetJob of a job from before the migration: hook runs %+v, %v", got.HookRuns, err)
	}
}

// TestMigrateEnrollmentTokenIDs checks migration 00011: it gives every
// enrollment token an ID, the tokens already there too, so they can still be
// looked up and redeemed; down removes the column.
func TestMigrateEnrollmentTokenIDs(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 10); err != nil {
		t.Fatalf("down to 10: %v", err)
	}
	if columnExists(t, s, "enrollment_tokens", "id") {
		t.Fatal("enrollment_tokens.id survived the down migration")
	}
	hashes := []workers.TokenHash{{1}, {2}}
	for _, h := range hashes {
		if _, err := s.pool.Exec(ctx, `INSERT INTO enrollment_tokens (hash, created_at, expires_at) VALUES ($1, now(), now() + interval '1 hour')`, h[:]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}

	seen := map[domain.EnrollmentTokenID]bool{}
	for _, h := range hashes {
		var raw string
		if err := s.pool.QueryRow(ctx, `SELECT id::text FROM enrollment_tokens WHERE hash = $1`, h[:]).Scan(&raw); err != nil {
			t.Fatalf("token %x: %v", h[:1], err)
		}
		id, err := domain.ParseEnrollmentTokenID(raw)
		if err != nil || seen[id] {
			t.Fatalf("token %x got the ID %q (%v), want a new one", h[:1], raw, err)
		}
		seen[id] = true
		if got, err := s.GetEnrollmentToken(ctx, id); err != nil || got.Hash != h || got.ID != id {
			t.Errorf("GetEnrollmentToken(%s) = (%+v, %v)", id, got, err)
		}
	}
	// A token from before the migration can still be redeemed.
	w := newTestWorker()
	if got, err := s.EnrollWorker(ctx, hashes[0], time.Now(), w); err != nil || got.UsedBy != w.ID || got.ID.IsZero() {
		t.Errorf("EnrollWorker(old token) = (%+v, %v)", got, err)
	}
}

// TestMigrateWrappedRemotes checks migration 00012: remotes get a wrapped
// remote and path (unset for the remotes already there), a remote cannot
// wrap itself or have a path without a remote, ListRemotesUsing finds both
// the unions and the wrappers that use a remote, down is refused while a
// live wrapper exists (it would lose where its data is stored), and once
// none is left down removes the columns, the constraints and the index.
func TestMigrateWrappedRemotes(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	owner := seedUser(t, s)
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 11); err != nil {
		t.Fatalf("down to 11: %v", err)
	}
	const (
		store  = "00000000-0000-7000-8000-000000000301" // the remote that is wrapped
		other  = "00000000-0000-7000-8000-000000000302"
		union  = "00000000-0000-7000-8000-000000000303"
		vault  = "00000000-0000-7000-8000-000000000304" // created after the migration
		unused = "00000000-0000-7000-8000-000000000305"
	)
	insert := func(id, name, typ string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `INSERT INTO remotes (id, owner_id, name, backend_type, created_at, updated_at)
			VALUES ($1, $2, $3, $4, now(), now())`, id, owner.String(), name, typ); err != nil {
			t.Fatal(err)
		}
	}
	insert(store, "Store", "s3")
	insert(other, "Other", "sftp")
	insert(union, "All", "union")
	if _, err := s.pool.Exec(ctx, `INSERT INTO union_members (union_remote_id, ord, member_remote_id, path, mode)
		VALUES ($1, 0, $2, 'a', 'read_write'), ($1, 1, $3, 'b', 'read_write')`, union, store, other); err != nil {
		t.Fatal(err)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	row, err := s.q.GetRemote(ctx, pgID(mustRemoteID(t, store)))
	if err != nil || row.WrappedRemoteID.Valid || row.WrappedPath != "" {
		t.Errorf("a remote from before the migration: wrapped (%v, %q), %v; want none", row.WrappedRemoteID, row.WrappedPath, err)
	}

	insert(vault, "Vault", "crypt")
	insert(unused, "Unused", "s3")
	if _, err := s.pool.Exec(ctx, `UPDATE remotes SET wrapped_remote_id = $2, wrapped_path = 'backup/vault' WHERE id = $1`, vault, store); err != nil {
		t.Fatalf("a wrapper: %v", err)
	}
	for name, stmt := range map[string]string{
		"wraps itself":       `UPDATE remotes SET wrapped_remote_id = id WHERE id = $1`,
		"path without wraps": `UPDATE remotes SET wrapped_path = 'x' WHERE id = $1`,
		"missing remote":     `UPDATE remotes SET wrapped_remote_id = '00000000-0000-7000-8000-0000000003ff' WHERE id = $1`,
	} {
		if _, err := s.pool.Exec(ctx, stmt, unused); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	names := func(id string) []string {
		t.Helper()
		rows, err := s.q.ListRemotesUsing(ctx, pgID(mustRemoteID(t, id)))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Name)
		}
		return out
	}
	if got := names(store); !slices.Equal(got, []string{"All", "Vault"}) {
		t.Errorf("ListRemotesUsing(store) = %v, want the union and the wrapper, by name", got)
	}
	if got := names(other); !slices.Equal(got, []string{"All"}) {
		t.Errorf("ListRemotesUsing(other) = %v, want the union", got)
	}
	if got := names(unused); len(got) != 0 {
		t.Errorf("ListRemotesUsing(unused) = %v, want none", got)
	}
	// Down is refused while Vault is live, and changes nothing of 00012
	// (the later migrations are undone before it refuses).
	if _, err := p.DownTo(ctx, 11); err == nil || !strings.Contains(err.Error(), "cannot undo migration 00012: 1 encrypted remote(s) store their data in other remotes") {
		t.Errorf("down to 11 with a live encrypted remote = %v, want it refused", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions[:12]) || !columnExists(t, s, "remotes", "wrapped_remote_id") {
		t.Errorf("after the refused down: applied versions = %v, wrapped_remote_id exists: %v", got, columnExists(t, s, "remotes", "wrapped_remote_id"))
	}
	if got := names(store); !slices.Equal(got, []string{"All", "Vault"}) {
		t.Errorf("ListRemotesUsing(store) after the refused down = %v", got)
	}

	if _, err := s.pool.Exec(ctx, `UPDATE remotes SET deleted_at = now() WHERE id IN ($1, $2)`, vault, union); err != nil {
		t.Fatal(err)
	}
	if got := names(store); len(got) != 0 {
		t.Errorf("ListRemotesUsing(store) after deleting its users = %v, want none", got)
	}
	if _, err := s.q.ShareLiveRemote(ctx, pgID(mustRemoteID(t, store))); err != nil {
		t.Errorf("ShareLiveRemote(live) = %v", err)
	}
	if _, err := s.q.ShareLiveRemote(ctx, pgID(mustRemoteID(t, vault))); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("ShareLiveRemote(deleted) = %v, want no rows", err)
	}

	if _, err := p.DownTo(ctx, 11); err != nil {
		t.Fatalf("down to 11 again: %v", err)
	}
	if columnExists(t, s, "remotes", "wrapped_remote_id") || columnExists(t, s, "remotes", "wrapped_path") {
		t.Error("the wrapped columns survived the down migration")
	}
	var leftovers int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_indexes WHERE indexname = 'remotes_wrapped_remote_idx')
		+ (SELECT count(*) FROM pg_constraint WHERE conname LIKE 'remotes_wrapped_%')`).Scan(&leftovers); err != nil || leftovers != 0 {
		t.Errorf("index and constraints after down = %d (%v), want 0", leftovers, err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
}

// TestMigrateScheduleGroups checks migration 00014: schedules from before
// it are in no group, a schedule can only be in a group of its own owner,
// deleting a group moves its schedules out of it (keeping their owner),
// and down removes the column, the constraint and the table.
func TestMigrateScheduleGroups(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	owner := seedUser(t, s)
	other := seedUser(t, s)
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 13); err != nil {
		t.Fatalf("down to 13: %v", err)
	}
	const (
		sched   = "00000000-0000-7000-8000-000000000401"
		mine    = "00000000-0000-7000-8000-000000000402"
		theirs  = "00000000-0000-7000-8000-000000000403"
		missing = "00000000-0000-7000-8000-0000000004ff"
	)
	if _, err := s.pool.Exec(ctx, `INSERT INTO schedules (id, owner_id, name, cron, timezone, kind, definition,
		worker_label, missed_action, overlap, enabled, created_at, updated_at)
		VALUES ($1, $2, 'Nightly', '0 2 * * *', 'UTC', 'rclone_transfer', '{}', 'nas', 'skip', 'skip', false, now(), now())`,
		sched, owner.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	row, err := s.q.GetSchedule(ctx, pgID(mustScheduleID(t, sched)))
	if err != nil || row.GroupID.Valid {
		t.Errorf("a schedule from before the migration: group %v, %v; want none", row.GroupID, err)
	}
	for id, o := range map[string]string{mine: owner.String(), theirs: other.String()} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO schedule_groups (id, owner_id, name, created_at, updated_at)
			VALUES ($1, $2, 'Photos', now(), now())`, id, o); err != nil {
			t.Fatal(err)
		}
	}
	for name, group := range map[string]string{"another owner's group": theirs, "a missing group": missing} {
		if _, err := s.pool.Exec(ctx, `UPDATE schedules SET group_id = $2 WHERE id = $1`, sched, group); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE schedules SET group_id = $2 WHERE id = $1`, sched, mine); err != nil {
		t.Fatalf("the owner's group: %v", err)
	}
	// The foreign key's own action keeps the owner.
	if _, err := s.pool.Exec(ctx, `DELETE FROM schedule_groups WHERE id = $1`, mine); err != nil {
		t.Fatal(err)
	}
	row, err = s.q.GetSchedule(ctx, pgID(mustScheduleID(t, sched)))
	if err != nil || row.GroupID.Valid || row.OwnerID != pgID(owner) {
		t.Errorf("after deleting its group: group %v, owner %v, %v; want no group and the same owner", row.GroupID, row.OwnerID, err)
	}

	if _, err := p.DownTo(ctx, 13); err != nil {
		t.Fatalf("down to 13: %v", err)
	}
	if columnExists(t, s, "schedules", "group_id") || tableExists(t, s, "schedule_groups") {
		t.Error("down left schedules.group_id or schedule_groups")
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// TestMigrateResticStats checks migration 00015: repositories from before
// it have no cached stats (NULL figures, a zero mark), the stats columns
// refuse negative values, and down removes them again.
func TestMigrateResticStats(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	owner := seedUser(t, s)
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 14); err != nil {
		t.Fatalf("down to 14: %v", err)
	}
	const (
		remote = "00000000-0000-7000-8000-000000000501"
		repo   = "00000000-0000-7000-8000-000000000502"
	)
	if _, err := s.pool.Exec(ctx, `INSERT INTO remotes (id, owner_id, name, backend_type, options, created_at, updated_at, version)
		VALUES ($1, $2, 'B2', 'b2', '{}', now(), now(), 1)`, remote, owner.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO restic_repositories (id, owner_id, name, remote_id, path, password_enc, restic_id, created_at, updated_at)
		VALUES ($1, $2, 'Photos', $3, 'restic', '\x00', $4, now(), now())`, repo, owner.String(), remote, strings.Repeat("cd", 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	var (
		unset bool
		jobs  int64
	)
	if err := s.pool.QueryRow(ctx, `SELECT stats_raw_bytes IS NULL AND stats_uncompressed_bytes IS NULL AND stats_blob_count IS NULL
		AND stats_refreshed_at IS NULL AND stats_mark_finished_at IS NULL, stats_mark_jobs FROM restic_repositories WHERE id = $1`,
		repo).Scan(&unset, &jobs); err != nil {
		t.Fatal(err)
	}
	if !unset || jobs != 0 {
		t.Errorf("a repository from before the migration: stats unset %v, mark jobs %d; want unset and 0", unset, jobs)
	}
	for _, col := range []string{"stats_raw_bytes", "stats_uncompressed_bytes", "stats_blob_count", "stats_mark_jobs"} {
		if _, err := s.pool.Exec(ctx, `UPDATE restic_repositories SET `+col+` = -1 WHERE id = $1`, repo); err == nil {
			t.Errorf("%s = -1: accepted", col)
		}
	}

	if _, err := p.DownTo(ctx, 14); err != nil {
		t.Fatalf("down to 14: %v", err)
	}
	for _, col := range []string{"stats_raw_bytes", "stats_uncompressed_bytes", "stats_blob_count", "stats_refreshed_at", "stats_mark_jobs", "stats_mark_finished_at"} {
		if columnExists(t, s, "restic_repositories", col) {
			t.Errorf("down left restic_repositories.%s", col)
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// TestMigrateResticCopy checks migration 00016: jobs and schedules from
// before it have no source repository, the columns refer to repositories,
// and down drops the copies with the columns.
func TestMigrateResticCopy(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	owner := seedUser(t, s)
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 15); err != nil {
		t.Fatalf("down to 15: %v", err)
	}
	const (
		remote   = "00000000-0000-7000-8000-000000000601"
		repo     = "00000000-0000-7000-8000-000000000602"
		schedule = "00000000-0000-7000-8000-000000000603"
	)
	if _, err := s.pool.Exec(ctx, `INSERT INTO remotes (id, owner_id, name, backend_type, options, created_at, updated_at, version)
		VALUES ($1, $2, 'B2', 'b2', '{}', now(), now(), 1)`, remote, owner.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO restic_repositories (id, owner_id, name, remote_id, path, password_enc, restic_id, created_at, updated_at)
		VALUES ($1, $2, 'Photos', $3, 'restic', '\x00', $4, now(), now())`, repo, owner.String(), remote, strings.Repeat("ef", 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO schedules (id, owner_id, name, cron, timezone, kind, definition, worker_label,
		missed_action, overlap, enabled, created_at, updated_at, version, repository_id)
		VALUES ($1, $2, 'Nightly', '0 3 * * *', 'UTC', 'restic_backup', '{}', 'nas', 'skip', 'skip', false, now(), now(), 1, $3)`,
		schedule, owner.String(), repo); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	var unset bool
	if err := s.pool.QueryRow(ctx, `SELECT source_repository_id IS NULL FROM schedules WHERE id = $1`, schedule).Scan(&unset); err != nil || !unset {
		t.Errorf("a schedule from before the migration has a source repository (%v, %v)", unset, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE schedules SET source_repository_id = $1 WHERE id = $2`, "00000000-0000-7000-8000-000000000699", schedule); err == nil {
		t.Error("a source repository that does not exist was accepted")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE schedules SET source_repository_id = $1 WHERE id = $2`, repo, schedule); err != nil {
		t.Fatal(err)
	}

	if _, err := p.DownTo(ctx, 15); err != nil {
		t.Fatalf("down to 15: %v", err)
	}
	for table, col := range map[string]string{"jobs": "source_repository_id", "schedules": "source_repository_id"} {
		if columnExists(t, s, table, col) {
			t.Errorf("down left %s.%s", table, col)
		}
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM schedules WHERE id = $1`, schedule).Scan(&n); err != nil || n != 0 {
		t.Errorf("down kept the copy schedule (%d, %v)", n, err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// TestMigrateJobEndedAt checks migration 00017: it adds jobs.ended_at and
// its index, down removes both and up restores them. A job that ended
// before it has no EndedAt, and the dispatch timeout of a job waiting for
// its key falls back to its FinishedAt.
func TestMigrateJobEndedAt(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	w := newTestWorker()
	if err := s.CreateWorker(ctx, w); err != nil {
		t.Fatal(err)
	}
	owner := seedUser(t, s)
	head, waiter := newTestJob(w.ID, owner), newTestJob(w.ID, owner)
	head.ConcurrencyKeys, waiter.ConcurrencyKeys = []string{"k"}, []string{"k"}
	for _, j := range []*jobs.Job{&head, &waiter} {
		var err error
		if *j, err = s.CreateJob(ctx, *j); err != nil {
			t.Fatal(err)
		}
	}
	finished := waiter.CreatedAt.Add(time.Hour)
	head.Status, head.FinishedAt, head.EndedAt = domain.JobSucceeded, finished, finished.Add(24*time.Hour)
	if _, err := s.UpdateJob(ctx, head); err != nil {
		t.Fatal(err)
	}

	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 16); err != nil {
		t.Fatalf("down to 16: %v", err)
	}
	if columnExists(t, s, "jobs", "ended_at") {
		t.Error("down left jobs.ended_at")
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}

	got, err := s.GetJob(ctx, head.ID)
	if err != nil || !got.EndedAt.IsZero() || !got.FinishedAt.Equal(finished) {
		t.Errorf("a job from before the migration: finished %v, ended %v, %v", got.FinishedAt, got.EndedAt, err)
	}
	for _, tt := range []struct {
		before time.Time
		want   int
	}{{finished, 0}, {finished.Add(time.Second), 1}} {
		if js, err := s.ListQueuedJobs(ctx, tt.before, -1); err != nil || len(js) != tt.want {
			t.Errorf("ListQueuedJobs(%v) = %d jobs, %v; want %d", tt.before, len(js), err, tt.want)
		}
	}
}

func mustScheduleID(t *testing.T, s string) domain.ScheduleID {
	t.Helper()
	id, err := domain.ParseScheduleID(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustRemoteID(t *testing.T, s string) domain.RemoteID {
	t.Helper()
	id, err := domain.ParseRemoteID(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustWorkerID(t *testing.T, s string) domain.WorkerID {
	t.Helper()
	id, err := domain.ParseWorkerID(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestMigrateWarningEvent checks migration 00019: links and contacts that
// asked for failures are asked for warnings too, in the order of
// domain.NotificationEvents, and nobody else is; down removes the event
// again, with a link that had nothing else.
func TestMigrateWarningEvent(t *testing.T) {
	s := openStore(t, createDB(t, true))
	ctx := t.Context()
	w := newTestWorker()
	if err := s.CreateWorker(ctx, w); err != nil {
		t.Fatal(err)
	}
	owner := seedUser(t, s)
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 18); err != nil {
		t.Fatalf("down to 18: %v", err)
	}

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	contact, quiet := domain.NewContactID().String(), domain.NewContactID().String()
	for id, events := range map[string][]string{contact: {"succeeded", "failed", "interrupted"}, quiet: {"succeeded"}} {
		exec(`INSERT INTO contacts (id, owner_id, name, channel_type, job_events, created_at, updated_at) VALUES ($1, $2, $3, 'webhook', $4, now(), now())`,
			id, owner.String(), "Contact "+id, events)
	}
	schedule := func(kind string, events ...string) string {
		t.Helper()
		id := domain.NewScheduleID().String()
		exec(`INSERT INTO schedules (id, owner_id, name, cron, timezone, worker_id, missed_action, overlap, enabled, kind, definition, created_at, updated_at)
			VALUES ($1, $2, $3, '0 2 * * *', 'UTC', $4, 'run_late', 'skip', true, $5, '{}', now(), now())`, id, owner.String(), "Schedule "+id, w.ID.String(), kind)
		exec(`INSERT INTO schedule_contacts (schedule_id, contact_id, events) VALUES ($1, $2, $3)`, id, contact, events)
		return id
	}
	backup := schedule("restic_backup", "failed", "interrupted", "missed")
	successes := schedule("restic_backup", "succeeded", "missed")
	twoWay := schedule("rclone_bisync", "failed", "missed")

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := appliedVersions(t, s); !slices.Equal(got, allVersions) {
		t.Errorf("applied versions = %v, want %v", got, allVersions)
	}
	linkEvents := func(schedule string) (events []string) {
		t.Helper()
		err := s.pool.QueryRow(ctx, `SELECT events FROM schedule_contacts WHERE schedule_id = $1`, schedule).Scan(&events)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return events
	}
	jobEvents := func(contact string) (events []string) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT job_events FROM contacts WHERE id = $1`, contact).Scan(&events); err != nil {
			t.Fatal(err)
		}
		return events
	}
	for name, tt := range map[string]struct{ got, want []string }{
		"backup":                   {linkEvents(backup), []string{"warning", "failed", "interrupted", "missed"}},
		"successes only":           {linkEvents(successes), []string{"succeeded", "missed"}},
		"two-way sync":             {linkEvents(twoWay), []string{"warning", "failed", "missed"}},
		"manual jobs":              {jobEvents(contact), []string{"succeeded", "warning", "failed", "interrupted"}},
		"manual jobs, no failures": {jobEvents(quiet), []string{"succeeded"}},
	} {
		if !slices.Equal(tt.got, tt.want) {
			t.Errorf("%s: events = %q, want %q", name, tt.got, tt.want)
		}
	}

	exec(`UPDATE schedule_contacts SET events = '{warning}' WHERE schedule_id = $1`, successes)
	if _, err := p.DownTo(ctx, 18); err != nil {
		t.Fatalf("down to 18: %v", err)
	}
	if got := linkEvents(backup); !slices.Equal(got, []string{"failed", "interrupted", "missed"}) {
		t.Errorf("after down: events = %q", got)
	}
	if got := linkEvents(successes); got != nil {
		t.Errorf("after down: a link with only warnings has events %q, want no link", got)
	}
	if got := jobEvents(contact); !slices.Equal(got, []string{"succeeded", "failed", "interrupted"}) {
		t.Errorf("after down: job events = %q", got)
	}
}
