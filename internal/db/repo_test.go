package db

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestApplySeed_IdempotentAndPreservesUserChanges(t *testing.T) {
	conn, err := Open(filepath.Join(t.TempDir(), "seed.db"))
	if err != nil {
		t.Fatalf("Open gagal: %v", err)
	}
	defer conn.Close()

	ctx := context.Background()
	if err := Migrate(ctx, conn); err != nil {
		t.Fatalf("Migrate gagal: %v", err)
	}

	seed, err := LoadSeedFile(filepath.Join("..", "..", "config", "seed.example.yaml"))
	if err != nil {
		t.Fatalf("LoadSeedFile gagal: %v", err)
	}

	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.FixedZone("WIB", 7*3600))
	if err := ApplySeed(ctx, conn, seed, now); err != nil {
		t.Fatalf("ApplySeed pertama gagal: %v", err)
	}

	// Simulasikan pengguna mengubah budget kategori Makan; seed kedua tidak boleh menimpa.
	if _, err := conn.Exec(`UPDATE categories SET monthly_budget = 1500000 WHERE name = 'Makan'`); err != nil {
		t.Fatalf("update budget gagal: %v", err)
	}
	if err := ApplySeed(ctx, conn, seed, now); err != nil {
		t.Fatalf("ApplySeed kedua gagal: %v", err)
	}

	var budget int64
	if err := conn.QueryRow(`SELECT monthly_budget FROM categories WHERE name = 'Makan'`).Scan(&budget); err != nil {
		t.Fatalf("gagal baca budget: %v", err)
	}
	if budget != 1500000 {
		t.Fatalf("seed menimpa perubahan pengguna: budget=%d, harap 1500000", budget)
	}

	accounts, err := ListAccounts(ctx, conn)
	if err != nil || len(accounts) != 3 {
		t.Fatalf("jumlah akun harus 3, dapat %d (err=%v)", len(accounts), err)
	}
	cats, err := ListCategories(ctx, conn)
	if err != nil || len(cats) != 12 {
		t.Fatalf("jumlah kategori harus 12, dapat %d (err=%v)", len(cats), err)
	}
}

func TestMonthlySummaryAndConfirmRecurringPayment_Idempotent(t *testing.T) {
	conn, err := Open(filepath.Join(t.TempDir(), "repo.db"))
	if err != nil {
		t.Fatalf("Open gagal: %v", err)
	}
	defer conn.Close()

	ctx := context.Background()
	if err := Migrate(ctx, conn); err != nil {
		t.Fatalf("Migrate gagal: %v", err)
	}
	seed, err := LoadSeedFile(filepath.Join("..", "..", "config", "seed.example.yaml"))
	if err != nil {
		t.Fatalf("LoadSeedFile gagal: %v", err)
	}
	loc := time.FixedZone("WIB", 7*3600)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, loc)
	if err := ApplySeed(ctx, conn, seed, now); err != nil {
		t.Fatalf("ApplySeed gagal: %v", err)
	}

	var accID, catIn, catOut, catSave int64
	_ = conn.QueryRow(`SELECT id FROM accounts WHERE name = 'BCA'`).Scan(&accID)
	_ = conn.QueryRow(`SELECT id FROM categories WHERE name = 'Gaji'`).Scan(&catIn)
	_ = conn.QueryRow(`SELECT id FROM categories WHERE name = 'Langganan'`).Scan(&catOut)
	_ = conn.QueryRow(`SELECT id FROM categories WHERE name = 'Tabungan'`).Scan(&catSave)

	if _, err := InsertTransaction(ctx, conn, TransactionInput{
		Name: "Gaji Bulanan", Amount: 9000000, Direction: "masuk", CategoryID: catIn, AccountID: accID, OccurredAt: now,
	}, now); err != nil {
		t.Fatalf("insert masuk gagal: %v", err)
	}
	if _, err := InsertTransaction(ctx, conn, TransactionInput{
		Name: "Nabung", Amount: 1000000, Direction: "tabungan_investasi", CategoryID: catSave, AccountID: accID, OccurredAt: now,
	}, now); err != nil {
		t.Fatalf("insert tabungan gagal: %v", err)
	}

	// Buat pengeluaran tetap WiFi 300rb lalu konfirmasi /bayar 2 kali (harus idempoten).
	res, err := conn.Exec(
		`INSERT INTO recurring_expenses (name, amount, category_id, account_id, due_day, is_active, created_at, updated_at) VALUES ('WiFi', 300000, ?, ?, 5, 1, ?, ?)`,
		catOut, accID, now.Format(time.RFC3339), now.Format(time.RFC3339),
	)
	if err != nil {
		t.Fatalf("insert recurring gagal: %v", err)
	}
	recID, _ := res.LastInsertId()

	pay1, err := ConfirmRecurringPayment(ctx, conn, recID, now)
	if err != nil {
		t.Fatalf("ConfirmRecurringPayment pertama gagal: %v", err)
	}
	if pay1.AlreadyPaid || pay1.TransactionID == 0 {
		t.Fatalf("bayar pertama harus membuat transaksi baru: %+v", pay1)
	}

	pay2, err := ConfirmRecurringPayment(ctx, conn, recID, now)
	if err != nil {
		t.Fatalf("ConfirmRecurringPayment kedua gagal: %v", err)
	}
	if !pay2.AlreadyPaid || pay2.TransactionID != pay1.TransactionID {
		t.Fatalf("bayar kedua harus idempoten dengan ID sama: %+v vs %+v", pay2, pay1)
	}

	if _, err := ConfirmRecurringPayment(ctx, conn, 9999, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ID tidak ada harus mengembalikan ErrNotFound, dapat: %v", err)
	}

	sum, err := GetMonthlySummary(ctx, conn, 2026, time.December)
	if err != nil {
		t.Fatalf("GetMonthlySummary gagal: %v", err)
	}
	if sum.TotalIn != 9000000 || sum.TotalOut != 300000 || sum.TotalSavings != 1000000 || sum.Remaining != 7700000 {
		t.Fatalf("rekap bulanan salah: %+v", sum)
	}
}

func TestDeleteLatestAndWithDetail_Atomic(t *testing.T) {
	conn, err := Open(filepath.Join(t.TempDir(), "del.db"))
	if err != nil {
		t.Fatalf("Open gagal: %v", err)
	}
	defer conn.Close()

	ctx := context.Background()
	if err := Migrate(ctx, conn); err != nil {
		t.Fatalf("Migrate gagal: %v", err)
	}
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.FixedZone("WIB", 7*3600))
	accID, _ := CreateAccount(ctx, conn, "Tunai", true, now)
	catID, _ := CreateCategory(ctx, conn, "Makan", "keluar", nil, "", now)

	// DB kosong -> ErrNotFound.
	if _, err := DeleteLatestTransaction(ctx, conn); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteLatestTransaction pada DB kosong harus ErrNotFound, dapat: %v", err)
	}

	id1, _ := CreateTransactionAutoDir(ctx, conn, "Kopi 1", 20000, catID, accID, now, now)
	id2, _ := CreateTransactionAutoDir(ctx, conn, "Kopi 2", 30000, catID, accID, now, now)
	id3, _ := CreateTransactionAutoDir(ctx, conn, "Kopi 3", 40000, catID, accID, now, now)

	// Hapus ID tengah tanpa menyentuh ID lain.
	del2, err := DeleteTransactionWithDetail(ctx, conn, id2)
	if err != nil || del2.ID != id2 || del2.Name != "Kopi 2" || del2.CategoryName != "Makan" || del2.AccountName != "Tunai" {
		t.Fatalf("DeleteTransactionWithDetail gagal: row=%+v err=%v", del2, err)
	}
	if _, err := DeleteTransactionWithDetail(ctx, conn, id2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hapus ulang ID %d harus ErrNotFound, dapat: %v", id2, err)
	}

	// Hapus terbaru -> harus id3, lalu id1, lalu ErrNotFound.
	delLatest, err := DeleteLatestTransaction(ctx, conn)
	if err != nil || delLatest.ID != id3 || delLatest.Amount != 40000 {
		t.Fatalf("DeleteLatestTransaction pertama harus #%d, dapat %+v (err=%v)", id3, delLatest, err)
	}
	delLatest2, err := DeleteLatestTransaction(ctx, conn)
	if err != nil || delLatest2.ID != id1 {
		t.Fatalf("DeleteLatestTransaction kedua harus #%d, dapat %+v (err=%v)", id1, delLatest2, err)
	}
	if _, err := DeleteLatestTransaction(ctx, conn); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteLatestTransaction setelah habis harus ErrNotFound, dapat: %v", err)
	}
}
