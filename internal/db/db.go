package db

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

// Open membuka koneksi SQLite pure-Go dalam mode WAL dengan foreign_keys aktif.
func Open(path string) (*sql.DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("path database tidak boleh kosong")
	}
	dsn := path
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		absPath, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("gagal menormalisasi path database: %w", err)
		}
		if dir := filepath.Dir(absPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("gagal membuat direktori database: %w", err)
			}
		}
		slashed := filepath.ToSlash(absPath)
		if !strings.HasPrefix(slashed, "/") {
			slashed = "/" + slashed
		}
		// Pasang PRAGMA pada DSN agar tetap berlaku bila database/sql membuka koneksi baru.
		u := url.URL{
			Scheme:   "file",
			Path:     slashed,
			RawQuery: "_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)",
		}
		dsn = u.String()
	}

	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("gagal membuka sqlite: %w", err)
	}

	// shortcut: single connection avoids SQLITE_BUSY and guarantees per-connection PRAGMA foreign_keys;
	// upgrade to a separate read-only pool if concurrent dashboard traffic grows.
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
	}
	for _, p := range pragmas {
		if _, err := conn.Exec(p); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("gagal menjalankan %s: %w", p, err)
		}
	}

	if err := conn.Ping(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("gagal ping sqlite: %w", err)
	}

	return conn, nil
}

// Migrate menerapkan skema tabel inti secara idempoten dalam satu transaksi.
func Migrate(ctx context.Context, conn *sql.DB) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("gagal memulai transaksi migrasi: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("gagal menjalankan migrasi skema: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("gagal commit migrasi skema: %w", err)
	}
	return nil
}
