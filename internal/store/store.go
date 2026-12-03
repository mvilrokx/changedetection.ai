// Package store owns the SQLite database. It opens the database, applies the goose migrations and hands out the sqlc
// queries generated into package db from queries/*.sql.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"

	"changedetection/internal/store/db"

	"github.com/pressly/goose/v3"
	// Registers the pure-Go "sqlite" driver that Open asks database/sql for.
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	db *sql.DB
	q  *db.Queries
}

// Open opens the database at path, creating it if needed, and applies any pending migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	params := url.Values{"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)"}}
	sqlDB, err := sql.Open("sqlite", path+"?"+params.Encode())
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	// SQLite allows one writer at a time. A single connection queues every statement inside the app instead of
	// failing with SQLITE_BUSY. The app's load is a few small queries a minute, so reads lose nothing that matters by
	// sharing it.
	sqlDB.SetMaxOpenConns(1)

	if err := migrate(ctx, sqlDB); err != nil {
		return nil, errors.Join(fmt.Errorf("store: migrate %s: %w", path, err), sqlDB.Close())
	}
	return &Store{db: sqlDB, q: db.New(sqlDB)}, nil
}

func migrate(ctx context.Context, sqlDB *sql.DB) error {
	fsys, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB, fsys)
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}

func (s *Store) Q() *db.Queries { return s.q }

func (s *Store) Close() error { return s.db.Close() }

// LocalUserID is the user that acts when login is off. Everything made before users existed belongs to it, and the
// first admin to log in takes it over.
const LocalUserID int64 = 1
