// SPDX-License-Identifier: AGPL-3.0-only

// Package store is the Postgres access layer (pgx, hand-written SQL). It owns
// every SQL statement and every change_log write: each mutating method
// validates against the runtime schema, writes, and appends its field-level
// diff to change_log in one transaction.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/soupyframe/ngcdb/internal/schema"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Errors returned by Store methods. Validation failures are schema.Problems.
var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	// ErrForbidden is a request the asker's token may not make.
	ErrForbidden = errors.New("forbidden")
)

// ConflictError is ErrConflict with a reason.
func conflictf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrConflict, fmt.Sprintf(format, args...))
}

// Actor identifies who made a change and through which source, for
// change_log and for the source column of attribute values and edges.
type Actor struct {
	Name   string // e.g. "token:admin"
	Source string // e.g. "api", "proxmox"
	// Client is the sender's User-Agent, for ingest only: properties with
	// x-ngcdb-client-version take its version. Never logged.
	Client string
}

// MigrateUp applies every pending embedded migration. dsn may use the
// postgres:// or pgx5:// scheme.
func MigrateUp(dsn string) error {
	src, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("store: load migrations: %w", err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, migrateDSN(dsn))
	if err != nil {
		return fmt.Errorf("store: init migrator: %w", err)
	}
	defer m.Close()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("store: apply migrations: %w", err)
	}
	return nil
}

// migrateDSN is dsn for golang-migrate: its pgx5:// scheme, without the
// pool_* settings (pool_max_conns=10), which only pgxpool knows. The
// migrator's plain connection would send them to PostgreSQL as parameters
// of its own, and PostgreSQL refuses the connection.
func migrateDSN(dsn string) string {
	for _, p := range []string{"postgres://", "postgresql://"} {
		if rest, ok := strings.CutPrefix(dsn, p); ok {
			dsn = "pgx5://" + rest
			break
		}
	}
	base, query, ok := strings.Cut(dsn, "?")
	if !ok {
		return dsn
	}
	params := slices.DeleteFunc(strings.Split(query, "&"), func(kv string) bool {
		return strings.HasPrefix(kv, "pool_")
	})
	if len(params) == 0 {
		return base
	}
	return base + "?" + strings.Join(params, "&")
}

func poolDSN(dsn string) string {
	if strings.HasPrefix(dsn, "pgx5://") {
		return "postgres://" + strings.TrimPrefix(dsn, "pgx5://")
	}
	return dsn
}

// dbtx is the query surface shared by *pgxpool.Pool and pgx.Tx.
type dbtx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Store is a pooled Postgres connection plus the compiled-schema cache.
type Store struct {
	pool    *pgxpool.Pool
	db      dbtx
	schemas *schema.Cache
}

// DefaultStatementTimeout ends any one SQL statement that runs longer, so
// a runaway query can't hold a connection and its locks for good. The
// slowest the server runs on purpose (an inventory of every host, an audit
// log search, a purge batch) take seconds. A statement_timeout in the DSN
// (?statement_timeout=120s, or 0 for none) replaces it.
const DefaultStatementTimeout = "60s"

// Open connects to Postgres at dsn. The pool holds at most
// max(4, CPUs) connections unless the DSN sets pool_max_conns.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(poolDSN(dsn))
	if err != nil {
		return nil, fmt.Errorf("store: open pool: %w", err)
	}
	if _, set := cfg.ConnConfig.RuntimeParams["statement_timeout"]; !set {
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = DefaultStatementTimeout
	}
	cfg.ConnConfig.Tracer = newQueryTracer()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: open pool: %w", err)
	}
	return &Store{pool: pool, db: pool, schemas: schema.NewCache()}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// Ping checks the database is reachable (readiness probe).
func (s *Store) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.pool.Ping(ctx)
}

// InTx runs fn on a Store whose queries all run in one transaction,
// committed if fn returns nil. Nested calls reuse the outer transaction
// through a savepoint.
func (s *Store) InTx(ctx context.Context, fn func(tx *Store) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return fn(&Store{pool: s.pool, db: tx, schemas: s.schemas})
	})
}

// mapPgError turns constraint violations into store errors.
func mapPgError(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case "23505": // unique_violation
		return conflictf("already exists (%s)", pgErr.ConstraintName)
	case "23503": // foreign_key_violation
		return conflictf("still referenced or refers to something missing (%s)", pgErr.ConstraintName)
	case "23514": // check_violation
		return schema.Problems{fmt.Sprintf("value rejected by constraint %s", pgErr.ConstraintName)}
	}
	return err
}
