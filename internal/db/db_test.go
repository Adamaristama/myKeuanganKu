package db

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAndMigrate_WALForeignKeysIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	conn, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open gagal: %v", err)
	}
	defer conn.Close()

	var journalMode string
	if err := conn.QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("gagal baca journal_mode: %v", err)
	}
	if strings.ToLower(journalMode) != "wal" {
		t.Fatalf("journal_mode harus wal, dapat: %q", journalMode)
	}

	var fk int
	if err := conn.QueryRow("PRAGMA foreign_keys;").Scan(&fk); err != nil {
		t.Fatalf("gagal baca foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys harus 1, dapat: %d", fk)
	}

	ctx := context.Background()
	if err := Migrate(ctx, conn); err != nil {
		t.Fatalf("Migrate pertama gagal: %v", err)
	}
	if err := Migrate(ctx, conn); err != nil {
		t.Fatalf("Migrate kedua (idempoten) gagal: %v", err)
	}

	expectedTables := []string{
		"accounts",
		"categories",
		"transactions",
		"recurring_expenses",
		"recurring_occurrences",
		"loans",
		"loan_payments",
		"sessions",
	}
	for _, tbl := range expectedTables {
		var name string
		err := conn.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name = ?", tbl).Scan(&name)
		if err != nil {
			t.Errorf("tabel %q tidak ditemukan: %v", tbl, err)
		}
	}
}

func TestSchema_Constraints(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "constraints.db")
	conn, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open gagal: %v", err)
	}
	defer conn.Close()

	ctx := context.Background()
	if err := Migrate(ctx, conn); err != nil {
		t.Fatalf("Migrate gagal: %v", err)
	}

	now := "2026-12-07T07:00:00+07:00"

	// 1. accounts: unique case-insensitive & maksimal 1 default.
	if _, err := conn.Exec(`INSERT INTO accounts(name, is_default, created_at, updated_at) VALUES ('Tunai', 1, ?, ?)`, now, now); err != nil {
		t.Fatalf("insert account default gagal: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO accounts(name, is_default, created_at, updated_at) VALUES ('tunai', 0, ?, ?)`, now, now); err == nil {
		t.Error("seharusnya menolak duplikat nama akun beda kapitalisasi")
	}
	if _, err := conn.Exec(`INSERT INTO accounts(name, is_default, created_at, updated_at) VALUES ('BCA', 1, ?, ?)`, now, now); err == nil {
		t.Error("seharusnya menolak lebih dari satu akun default")
	}

	// 2. categories: UNIQUE(name, direction) + nullable monthly_budget & color.
	if _, err := conn.Exec(`INSERT INTO categories(name, direction, monthly_budget, color, created_at, updated_at) VALUES ('Lainnya', 'masuk', NULL, NULL, ?, ?)`, now, now); err != nil {
		t.Fatalf("insert category masuk gagal: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO categories(name, direction, monthly_budget, color, created_at, updated_at) VALUES ('Lainnya', 'keluar', NULL, NULL, ?, ?)`, now, now); err != nil {
		t.Fatalf("insert category keluar dengan nama sama harus boleh: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO categories(name, direction, monthly_budget, color, created_at, updated_at) VALUES ('Lainnya', 'keluar', NULL, NULL, ?, ?)`, now, now); err == nil {
		t.Error("seharusnya menolak duplikat (name, direction)")
	}
	if _, err := conn.Exec(`INSERT INTO categories(name, direction, created_at, updated_at) VALUES ('Invalid', 'bukan_arah', ?, ?)`, now, now); err == nil {
		t.Error("seharusnya menolak direction tidak valid")
	}

	// 3. transactions: FK harus aktif dan amount > 0.
	if _, err := conn.Exec(`INSERT INTO transactions(name, amount, direction, category_id, account_id, occurred_at, created_at, updated_at) VALUES ('Tes FK', 10000, 'keluar', 999, 1, ?, ?, ?)`, now, now, now); err == nil {
		t.Error("seharusnya menolak category_id FK yang tidak ada")
	}
	if _, err := conn.Exec(`INSERT INTO transactions(name, amount, direction, category_id, account_id, occurred_at, created_at, updated_at) VALUES ('Tes 0', 0, 'keluar', 2, 1, ?, ?, ?)`, now, now, now); err == nil {
		t.Error("seharusnya menolak amount <= 0")
	}

	// 4. recurring_expenses & recurring_occurrences: status valid & UNIQUE(recurring_expense_id, period_ym).
	if _, err := conn.Exec(`INSERT INTO recurring_expenses(name, amount, category_id, account_id, due_day, is_active, created_at, updated_at) VALUES ('WiFi', 300000, 2, 1, 5, 1, ?, ?)`, now, now); err != nil {
		t.Fatalf("insert recurring_expenses gagal: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO recurring_occurrences(recurring_expense_id, period_ym, status, next_remind_date, transaction_id) VALUES (1, '2026-12', 'pending', '2026-12-05', NULL)`); err != nil {
		t.Fatalf("insert recurring_occurrences gagal: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO recurring_occurrences(recurring_expense_id, period_ym, status) VALUES (1, '2026-12', 'paid')`); err == nil {
		t.Error("seharusnya menolak duplikat (recurring_expense_id, period_ym)")
	}
	if _, err := conn.Exec(`INSERT INTO recurring_occurrences(recurring_expense_id, period_ym, status) VALUES (1, '2027-01', 'unknown')`); err == nil {
		t.Error("seharusnya menolak status recurring_occurrences tidak valid")
	}

	// 5. sessions: PK token_hash.
	if _, err := conn.Exec(`INSERT INTO sessions(token_hash, expires_at, created_at) VALUES ('hash_a', ?, ?)`, now, now); err != nil {
		t.Fatalf("insert session gagal: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO sessions(token_hash, expires_at, created_at) VALUES ('hash_a', ?, ?)`, now, now); err == nil {
		t.Error("seharusnya menolak duplikat token_hash PK")
	}
}

func TestOpen_RelativePath(t *testing.T) {
	t.Chdir(t.TempDir())
	conn, err := Open("sub folder/relatif.db")
	if err != nil {
		t.Fatalf("Open dengan path relatif gagal: %v", err)
	}
	defer conn.Close()

	var journalMode string
	if err := conn.QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("gagal baca journal_mode: %v", err)
	}
	if strings.ToLower(journalMode) != "wal" {
		t.Fatalf("journal_mode harus wal, dapat: %q", journalMode)
	}
	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("Migrate pada path relatif gagal: %v", err)
	}
}
