// Package storage provides durable SQLite storage for the broker.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

const (
	databaseFileMode = 0o600
	busyTimeoutMS    = 5000
	maxOpenConns     = 8
)

// Open opens the broker database, applies restrictive file permissions, and
// runs all pending schema migrations before returning it for use.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	if ctx == nil {
		return nil, errors.New("storage: nil context")
	}

	absolutePath, err := prepareDatabaseFile(path)
	if err != nil {
		return nil, err
	}
	if err := secureSidecars(absolutePath); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", databaseDSN(absolutePath))
	if err != nil {
		return nil, fmt.Errorf("open SQLite database: %w", err)
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxOpenConns)

	fail := func(cause error) (*sql.DB, error) {
		if closeErr := db.Close(); closeErr != nil {
			cause = errors.Join(cause, fmt.Errorf("close SQLite database after open failure: %w", closeErr))
		}
		return nil, cause
	}

	if err := db.PingContext(ctx); err != nil {
		return fail(fmt.Errorf("connect to SQLite database: %w", err))
	}
	if err := migrate(ctx, db); err != nil {
		return fail(fmt.Errorf("migrate SQLite database: %w", err))
	}
	if err := secureDatabaseFile(absolutePath); err != nil {
		return fail(err)
	}
	if err := secureSidecars(absolutePath); err != nil {
		return fail(err)
	}
	return db, nil
}

// WithTx executes fn in a transaction. The transaction uses an immediate
// SQLite write lock, and is rolled back on callback or commit failure.
func WithTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) (err error) {
	if ctx == nil {
		return errors.New("storage: nil context")
	}
	if db == nil {
		return errors.New("storage: nil database")
	}
	if fn == nil {
		return errors.New("storage: nil transaction callback")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin storage transaction: %w", err)
	}

	committed := false
	defer func() {
		if committed {
			return
		}
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("roll back storage transaction: %w", rollbackErr))
		}
	}()

	if err := fn(tx); err != nil {
		return fmt.Errorf("storage transaction callback: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit storage transaction: %w", err)
	}
	committed = true
	return nil
}

func databaseDSN(path string) string {
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	query := u.Query()
	query.Set("_foreign_keys", "on")
	query.Set("_busy_timeout", fmt.Sprint(busyTimeoutMS))
	query.Set("_journal_mode", "WAL")
	query.Set("_synchronous", "FULL")
	query.Set("_txlock", "immediate")
	u.RawQuery = query.Encode()
	return u.String()
}

func prepareDatabaseFile(path string) (string, error) {
	if path == "" {
		return "", errors.New("storage: database path must not be empty")
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve database path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absolutePath), 0o700); err != nil {
		return "", fmt.Errorf("create database directory: %w", err)
	}

	info, err := os.Lstat(absolutePath)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("storage: database path must not be a symbolic link")
		}
		if !info.Mode().IsRegular() {
			return "", errors.New("storage: database path is not a regular file")
		}
	case errors.Is(err, os.ErrNotExist):
		file, createErr := os.OpenFile(absolutePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, databaseFileMode)
		if createErr != nil {
			return "", fmt.Errorf("create database file: %w", createErr)
		}
		if closeErr := file.Close(); closeErr != nil {
			return "", fmt.Errorf("close newly created database file: %w", closeErr)
		}
	default:
		return "", fmt.Errorf("inspect database path: %w", err)
	}

	if err := secureDatabaseFile(absolutePath); err != nil {
		return "", err
	}
	return absolutePath, nil
}

func secureDatabaseFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect database file permissions: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("storage: database path must be a regular, non-symlink file")
	}
	if err := os.Chmod(path, databaseFileMode); err != nil {
		return fmt.Errorf("restrict database file permissions: %w", err)
	}
	return nil
}

func secureSidecars(path string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := path + suffix
		info, err := os.Lstat(sidecar)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect SQLite sidecar %q: %w", suffix, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("storage: SQLite sidecar %q must be a regular, non-symlink file", suffix)
		}
		if err := os.Chmod(sidecar, databaseFileMode); err != nil {
			return fmt.Errorf("restrict SQLite sidecar %q permissions: %w", suffix, err)
		}
	}
	return nil
}
