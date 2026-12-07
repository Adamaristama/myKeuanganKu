package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrNotFound = errors.New("data tidak ditemukan")

type Account struct {
	ID        int64
	Name      string
	IsDefault bool
}

type Category struct {
	ID        int64
	Name      string
	Direction string
}

type TransactionInput struct {
	Name       string
	Amount     int64
	Direction  string
	CategoryID int64
	AccountID  int64
	OccurredAt time.Time
}

type MonthlySummary struct {
	PeriodYM     string
	TotalIn      int64
	TotalOut     int64
	TotalSavings int64
	Remaining    int64
}

type PayRecurringResult struct {
	AlreadyPaid   bool
	TransactionID int64
	RecurringName string
	Amount        int64
	PeriodYM      string
	CategoryName  string
	AccountName   string
}

func ListAccounts(ctx context.Context, conn *sql.DB) ([]Account, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, name, is_default FROM accounts ORDER BY is_default DESC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil daftar akun: %w", err)
	}
	defer rows.Close()

	var out []Account
	for rows.Next() {
		var a Account
		var def int
		if err := rows.Scan(&a.ID, &a.Name, &def); err != nil {
			return nil, fmt.Errorf("gagal memindai akun: %w", err)
		}
		a.IsDefault = def == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

func ListCategories(ctx context.Context, conn *sql.DB) ([]Category, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, name, direction FROM categories ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil daftar kategori: %w", err)
	}
	defer rows.Close()

	var out []Category
	for rows.Next() {
		var c Category
		if err := rows.Scan(&c.ID, &c.Name, &c.Direction); err != nil {
			return nil, fmt.Errorf("gagal memindai kategori: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func InsertTransaction(ctx context.Context, conn *sql.DB, in TransactionInput, now time.Time) (int64, error) {
	ts := now.Format(time.RFC3339)
	res, err := conn.ExecContext(
		ctx,
		`INSERT INTO transactions (name, amount, direction, category_id, account_id, occurred_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Name,
		in.Amount,
		in.Direction,
		in.CategoryID,
		in.AccountID,
		in.OccurredAt.Format(time.RFC3339),
		ts,
		ts,
	)
	if err != nil {
		return 0, fmt.Errorf("gagal menyimpan transaksi: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("gagal membaca ID transaksi: %w", err)
	}
	return id, nil
}

// GetMonthlySummary menghitung ringkasan transaksi bulan berjalan (format occurred_at RFC3339).
func GetMonthlySummary(ctx context.Context, conn *sql.DB, year int, month time.Month) (MonthlySummary, error) {
	periodYM := fmt.Sprintf("%04d-%02d", year, int(month))
	rows, err := conn.QueryContext(
		ctx,
		`SELECT direction, COALESCE(SUM(amount), 0)
		 FROM transactions
		 WHERE substr(occurred_at, 1, 7) = ?
		 GROUP BY direction`,
		periodYM,
	)
	if err != nil {
		return MonthlySummary{}, fmt.Errorf("gagal menghitung rekap bulanan: %w", err)
	}
	defer rows.Close()

	summary := MonthlySummary{PeriodYM: periodYM}
	for rows.Next() {
		var dir string
		var total int64
		if err := rows.Scan(&dir, &total); err != nil {
			return MonthlySummary{}, fmt.Errorf("gagal memindai rekap bulanan: %w", err)
		}
		switch dir {
		case "masuk":
			summary.TotalIn = total
		case "keluar":
			summary.TotalOut = total
		case "tabungan_investasi":
			summary.TotalSavings = total
		}
	}
	if err := rows.Err(); err != nil {
		return MonthlySummary{}, err
	}
	summary.Remaining = summary.TotalIn - summary.TotalOut - summary.TotalSavings
	return summary, nil
}

// ConfirmRecurringPayment mencatat pembayaran pengeluaran tetap secara atomik & idempoten.
// Jika ada periode sebelumnya yang masih pending/snoozed (mis. snooze lintas bulan), periode tertunda tersebut diprioritaskan.
func ConfirmRecurringPayment(ctx context.Context, conn *sql.DB, recurringID int64, now time.Time) (PayRecurringResult, error) {
	periodYM := now.Format("2006-01")
	var pendingYM string
	err := conn.QueryRowContext(
		ctx,
		`SELECT period_ym FROM recurring_occurrences
		 WHERE recurring_expense_id = ? AND status IN ('pending', 'snoozed') AND period_ym < ?
		 ORDER BY period_ym ASC LIMIT 1`,
		recurringID, periodYM,
	).Scan(&pendingYM)
	if err == nil && pendingYM != "" {
		periodYM = pendingYM
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PayRecurringResult{}, fmt.Errorf("gagal memeriksa periode tertunda: %w", err)
	}
	return ConfirmRecurringPaymentForPeriod(ctx, conn, recurringID, periodYM, now)
}

// ConfirmRecurringPaymentForPeriod mencatat pembayaran pengeluaran tetap untuk periode YYYY-MM tertentu secara atomik & idempoten.
func ConfirmRecurringPaymentForPeriod(ctx context.Context, conn *sql.DB, recurringID int64, periodYM string, now time.Time) (PayRecurringResult, error) {
	if _, err := time.Parse("2006-01", periodYM); err != nil {
		return PayRecurringResult{}, fmt.Errorf("%w: format periode harus YYYY-MM", ErrInvalidInput)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return PayRecurringResult{}, fmt.Errorf("gagal memulai transaksi /bayar: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		recName    string
		amount     int64
		categoryID int64
		accountID  int64
		catName    string
		direction  string
		accName    string
	)
	err = tx.QueryRowContext(
		ctx,
		`SELECT r.name, r.amount, r.category_id, r.account_id, c.name, c.direction, a.name
		 FROM recurring_expenses r
		 JOIN categories c ON c.id = r.category_id
		 JOIN accounts a ON a.id = r.account_id
		 WHERE r.id = ? AND r.is_active = 1`,
		recurringID,
	).Scan(&recName, &amount, &categoryID, &accountID, &catName, &direction, &accName)
	if errors.Is(err, sql.ErrNoRows) {
		return PayRecurringResult{}, ErrNotFound
	}
	if err != nil {
		return PayRecurringResult{}, fmt.Errorf("gagal membaca pengeluaran tetap: %w", err)
	}

	var (
		occStatus string
		occTxID   sql.NullInt64
	)
	err = tx.QueryRowContext(
		ctx,
		`SELECT status, transaction_id FROM recurring_occurrences WHERE recurring_expense_id = ? AND period_ym = ?`,
		recurringID, periodYM,
	).Scan(&occStatus, &occTxID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PayRecurringResult{}, fmt.Errorf("gagal memeriksa status periode pengeluaran tetap: %w", err)
	}
	if err == nil && occStatus == "paid" {
		return PayRecurringResult{
			AlreadyPaid:   true,
			TransactionID: occTxID.Int64,
			RecurringName: recName,
			Amount:        amount,
			PeriodYM:      periodYM,
			CategoryName:  catName,
			AccountName:   accName,
		}, nil
	}

	ts := now.Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO transactions (name, amount, direction, category_id, account_id, occurred_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		recName, amount, direction, categoryID, accountID, ts, ts, ts,
	)
	if err != nil {
		return PayRecurringResult{}, fmt.Errorf("gagal mencatat transaksi pengeluaran tetap: %w", err)
	}
	txID, err := res.LastInsertId()
	if err != nil {
		return PayRecurringResult{}, fmt.Errorf("gagal membaca ID transaksi pengeluaran tetap: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO recurring_occurrences (recurring_expense_id, period_ym, status, next_remind_date, transaction_id, resolved_at)
		 VALUES (?, ?, 'paid', NULL, ?, ?)
		 ON CONFLICT(recurring_expense_id, period_ym) DO UPDATE SET
		     status = 'paid',
		     next_remind_date = NULL,
		     transaction_id = excluded.transaction_id,
		     resolved_at = excluded.resolved_at`,
		recurringID, periodYM, txID, ts,
	); err != nil {
		return PayRecurringResult{}, fmt.Errorf("gagal memperbarui recurring_occurrences: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return PayRecurringResult{}, fmt.Errorf("gagal commit /bayar: %w", err)
	}

	return PayRecurringResult{
		AlreadyPaid:   false,
		TransactionID: txID,
		RecurringName: recName,
		Amount:        amount,
		PeriodYM:      periodYM,
		CategoryName:  catName,
		AccountName:   accName,
	}, nil
}

// DeleteLatestTransaction menghapus transaksi terbaru (id terbesar) secara atomik dan mengembalikan detailnya.
func DeleteLatestTransaction(ctx context.Context, conn *sql.DB) (TransactionRow, error) {
	return deleteTransactionWithDetailByQuery(
		ctx, conn,
		`SELECT t.id, t.name, t.amount, t.direction, t.category_id, c.name, t.account_id, a.name, t.occurred_at
		 FROM transactions t
		 JOIN categories c ON c.id = t.category_id
		 JOIN accounts a ON a.id = t.account_id
		 ORDER BY t.id DESC LIMIT 1`,
	)
}

// DeleteTransactionWithDetail menghapus transaksi berdasarkan id secara atomik dan mengembalikan detailnya.
func DeleteTransactionWithDetail(ctx context.Context, conn *sql.DB, id int64) (TransactionRow, error) {
	if id <= 0 {
		return TransactionRow{}, ErrNotFound
	}
	return deleteTransactionWithDetailByQuery(
		ctx, conn,
		`SELECT t.id, t.name, t.amount, t.direction, t.category_id, c.name, t.account_id, a.name, t.occurred_at
		 FROM transactions t
		 JOIN categories c ON c.id = t.category_id
		 JOIN accounts a ON a.id = t.account_id
		 WHERE t.id = ?`,
		id,
	)
}

func deleteTransactionWithDetailByQuery(ctx context.Context, conn *sql.DB, selectQuery string, args ...any) (TransactionRow, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return TransactionRow{}, fmt.Errorf("gagal memulai transaksi hapus: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var row TransactionRow
	err = tx.QueryRowContext(ctx, selectQuery, args...).Scan(
		&row.ID, &row.Name, &row.Amount, &row.Direction,
		&row.CategoryID, &row.CategoryName, &row.AccountID, &row.AccountName, &row.OccurredAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return TransactionRow{}, ErrNotFound
	}
	if err != nil {
		return TransactionRow{}, fmt.Errorf("gagal membaca transaksi: %w", err)
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM transactions WHERE id = ?`, row.ID)
	if err != nil {
		return TransactionRow{}, fmt.Errorf("gagal menghapus transaksi: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return TransactionRow{}, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return TransactionRow{}, fmt.Errorf("gagal commit hapus transaksi: %w", err)
	}
	return row, nil
}
