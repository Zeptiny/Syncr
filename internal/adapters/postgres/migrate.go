package postgres

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrationLockID is the key of the session-level advisory lock that
// serializes migrators (an arbitrary constant; "SYNCR" in ASCII-ish hex).
const migrationLockID int64 = 0x53594e4352

// Migrate applies every pending migration. It is idempotent and safe to call
// from several controllers at once: each caller takes a Postgres advisory
// lock (blocking until it is free, or until ctx ends) before looking at the
// schema version, so the later ones find nothing left to do.
//
// Migrations only move forward at runtime; the down scripts exist for
// development and tests (see docs/adr/0004-postgres-store.md).
//
// A database that a newer version already migrated further is refused with
// ErrNewerSchema and left as it is: goose itself ignores versions it does
// not know, and this version would run on data whose meaning it does not
// know (e.g. delete a remote that an encrypted remote of the newer version
// stores its files in). Call Migrate with the controller lock held
// (AcquireControllerLock), so no newer controller migrates between this
// check and the controller's work.
func (s *Store) Migrate(ctx context.Context) error {
	p, closeDB, err := s.migrationProvider()
	if err != nil {
		return err
	}
	defer closeDB()
	if err := checkSchemaVersion(ctx, p); err != nil {
		return err
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("postgres: migrate up: %w", err)
	}
	return nil
}

// ErrNewerSchema is returned by Migrate for a database that a newer version
// of the controller has migrated.
var ErrNewerSchema = errors.New("the database belongs to a newer version of Syncr")

// checkSchemaVersion returns ErrNewerSchema, saying what to do, if the
// newest migration applied to the database is newer than p's newest.
func checkSchemaVersion(ctx context.Context, p *goose.Provider) error {
	applied, err := p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("postgres: read the schema version: %w", err)
	}
	sources := p.ListSources() // sorted by version, never empty
	if newest := sources[len(sources)-1].Version; applied > newest {
		return fmt.Errorf("postgres: %w: its schema is at version %d, and this version only knows versions up to %d; "+
			"start the newer version again, or restore the backup made before the upgrade (docs/upgrade.md)",
			ErrNewerSchema, applied, newest)
	}
	return nil
}

// migrationProvider returns a goose provider that runs on its own small set
// of connections, so a migration never waits behind (or starves) pool
// traffic, plus a function releasing them.
func (s *Store) migrationProvider() (*goose.Provider, func(), error) {
	files, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return nil, nil, fmt.Errorf("postgres: open embedded migrations: %w", err)
	}
	sqlDB := stdlib.OpenDB(*s.connConfig.Copy())
	// One connection holds the advisory lock while another runs the
	// migrations.
	sqlDB.SetMaxOpenConns(2)
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, files,
		goose.WithSessionLocker(advisoryLocker{id: migrationLockID}))
	if err != nil {
		_ = sqlDB.Close()
		return nil, nil, fmt.Errorf("postgres: create migration provider: %w", err)
	}
	return p, func() {
		_ = p.Close()
		_ = sqlDB.Close()
	}, nil
}

// advisoryLocker is a goose lock.SessionLocker on a blocking
// pg_advisory_lock. goose's own Postgres locker polls once per second at
// best; blocking in the server wakes the next migrator as soon as the lock is
// released, and an abandoned lock disappears with its session.
type advisoryLocker struct{ id int64 }

func (l advisoryLocker) SessionLock(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", l.id); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	return nil
}

func (l advisoryLocker) SessionUnlock(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", l.id); err != nil {
		return fmt.Errorf("release migration lock: %w", err)
	}
	return nil
}
