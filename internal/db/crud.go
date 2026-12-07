package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrInUse        = errors.New("data masih digunakan oleh catatan lain")
	ErrInvalidInput = errors.New("input tidak valid")
)

type TransactionRow struct {
	ID           int64
	Name         string
	Amount       int64
	Direction    string
	CategoryID   int64
	CategoryName string
	AccountID    int64
	AccountName  string
	OccurredAt   string
}

type TransactionFilter struct {
	Month      string
	CategoryID int64
	AccountID  int64
}

type CategoryDetail struct {
	ID            int64
	Name          string
	Direction     string
	MonthlyBudget *int64
	Color         string
}

type RecurringRow struct {
	ID           int64
	Name         string
	Amount       int64
	CategoryID   int64
	CategoryName string
	AccountID    int64
	AccountName  string
	DueDay       int
	IsActive     bool
}

type LoanSummary struct {
	ID              int64
	BorrowerName    string
	Note            string
	PrincipalAmount int64
	TotalPaid       int64
	Remaining       int64
	DueDate         string
	Status          string
}

type LoanPaymentRow struct {
	ID     int64
	LoanID int64
	Amount int64
	PaidAt string
	Note   string
}

// --- TRANSAKSI ---

func ListTransactions(ctx context.Context, conn *sql.DB, f TransactionFilter) ([]TransactionRow, error) {
	query := `SELECT t.id, t.name, t.amount, t.direction, t.category_id, c.name, t.account_id, a.name, t.occurred_at
	          FROM transactions t
	          JOIN categories c ON c.id = t.category_id
	          JOIN accounts a ON a.id = t.account_id
	          WHERE 1=1`
	var args []any
	if f.Month != "" {
		query += ` AND substr(t.occurred_at, 1, 7) = ?`
		args = append(args, f.Month)
	}
	if f.CategoryID > 0 {
		query += ` AND t.category_id = ?`
		args = append(args, f.CategoryID)
	}
	if f.AccountID > 0 {
		query += ` AND t.account_id = ?`
		args = append(args, f.AccountID)
	}
	query += ` ORDER BY t.occurred_at DESC, t.id DESC`

	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil daftar transaksi: %w", err)
	}
	defer rows.Close()

	var out []TransactionRow
	for rows.Next() {
		var r TransactionRow
		if err := rows.Scan(&r.ID, &r.Name, &r.Amount, &r.Direction, &r.CategoryID, &r.CategoryName, &r.AccountID, &r.AccountName, &r.OccurredAt); err != nil {
			return nil, fmt.Errorf("gagal memindai transaksi: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func CreateTransactionAutoDir(ctx context.Context, conn *sql.DB, name string, amount, categoryID, accountID int64, occurredAt, now time.Time) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" || amount <= 0 {
		return 0, fmt.Errorf("%w: nama wajib diisi dan nominal harus > 0", ErrInvalidInput)
	}
	var dir string
	err := conn.QueryRowContext(ctx, `SELECT direction FROM categories WHERE id = ?`, categoryID).Scan(&dir)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: kategori tidak ditemukan", ErrInvalidInput)
	}
	if err != nil {
		return 0, fmt.Errorf("gagal memeriksa kategori: %w", err)
	}
	return InsertTransaction(ctx, conn, TransactionInput{
		Name:       name,
		Amount:     amount,
		Direction:  dir,
		CategoryID: categoryID,
		AccountID:  accountID,
		OccurredAt: occurredAt,
	}, now)
}

func UpdateTransaction(ctx context.Context, conn *sql.DB, id int64, name string, amount, categoryID, accountID int64, occurredAt, now time.Time) error {
	name = strings.TrimSpace(name)
	if id <= 0 || name == "" || amount <= 0 {
		return fmt.Errorf("%w: data transaksi tidak valid", ErrInvalidInput)
	}
	var dir string
	err := conn.QueryRowContext(ctx, `SELECT direction FROM categories WHERE id = ?`, categoryID).Scan(&dir)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: kategori tidak ditemukan", ErrInvalidInput)
	}
	if err != nil {
		return fmt.Errorf("gagal memeriksa kategori: %w", err)
	}
	res, err := conn.ExecContext(
		ctx,
		`UPDATE transactions
		 SET name = ?, amount = ?, direction = ?, category_id = ?, account_id = ?, occurred_at = ?, updated_at = ?
		 WHERE id = ?`,
		name, amount, dir, categoryID, accountID, occurredAt.Format(time.RFC3339), now.Format(time.RFC3339), id,
	)
	if err != nil {
		return fmt.Errorf("gagal memperbarui transaksi: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func DeleteTransaction(ctx context.Context, conn *sql.DB, id int64) error {
	res, err := conn.ExecContext(ctx, `DELETE FROM transactions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("gagal menghapus transaksi: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- AKUN ---

func CreateAccount(ctx context.Context, conn *sql.DB, name string, isDefault bool, now time.Time) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, fmt.Errorf("%w: nama akun wajib diisi", ErrInvalidInput)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	ts := now.Format(time.RFC3339)
	defInt := 0
	if isDefault {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET is_default = 0, updated_at = ? WHERE is_default = 1`, ts); err != nil {
			return 0, fmt.Errorf("gagal memperbarui akun default lama: %w", err)
		}
		defInt = 1
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO accounts (name, is_default, created_at, updated_at) VALUES (?, ?, ?, ?)`, name, defInt, ts, ts)
	if err != nil {
		return 0, fmt.Errorf("gagal menambah akun (pastikan nama belum dipakai): %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func UpdateAccountName(ctx context.Context, conn *sql.DB, id int64, name string, now time.Time) error {
	name = strings.TrimSpace(name)
	if id <= 0 || name == "" {
		return fmt.Errorf("%w: nama akun wajib diisi", ErrInvalidInput)
	}
	res, err := conn.ExecContext(ctx, `UPDATE accounts SET name = ?, updated_at = ? WHERE id = ?`, name, now.Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("gagal memperbarui nama akun (pastikan nama unik): %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func SetDefaultAccount(ctx context.Context, conn *sql.DB, id int64, now time.Time) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = ?`, id).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}

	ts := now.Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET is_default = 0, updated_at = ? WHERE is_default = 1`, ts); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET is_default = 1, updated_at = ? WHERE id = ?`, ts, id); err != nil {
		return err
	}
	return tx.Commit()
}

func DeleteAccount(ctx context.Context, conn *sql.DB, id int64) error {
	var isDefault int
	err := conn.QueryRowContext(ctx, `SELECT is_default FROM accounts WHERE id = ?`, id).Scan(&isDefault)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if isDefault == 1 {
		return fmt.Errorf("%w: akun default tidak dapat dihapus; jadikan akun lain sebagai default terlebih dahulu", ErrInvalidInput)
	}
	var used int
	if err := conn.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM transactions WHERE account_id = ?) + (SELECT COUNT(*) FROM recurring_expenses WHERE account_id = ?)`, id, id).Scan(&used); err != nil {
		return err
	}
	if used > 0 {
		return fmt.Errorf("%w: akun masih dipakai pada transaksi atau pengeluaran tetap", ErrInUse)
	}
	res, err := conn.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("gagal menghapus akun: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- KATEGORI ---

func ListCategoryDetails(ctx context.Context, conn *sql.DB) ([]CategoryDetail, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, name, direction, monthly_budget, COALESCE(color, '') FROM categories ORDER BY direction ASC, name ASC`)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil detail kategori: %w", err)
	}
	defer rows.Close()

	var out []CategoryDetail
	for rows.Next() {
		var c CategoryDetail
		var budget sql.NullInt64
		if err := rows.Scan(&c.ID, &c.Name, &c.Direction, &budget, &c.Color); err != nil {
			return nil, err
		}
		if budget.Valid {
			b := budget.Int64
			c.MonthlyBudget = &b
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func CreateCategory(ctx context.Context, conn *sql.DB, name, direction string, monthlyBudget *int64, color string, now time.Time) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" || !isValidDirection(direction) {
		return 0, fmt.Errorf("%w: nama dan arah kategori wajib valid", ErrInvalidInput)
	}
	if monthlyBudget != nil && *monthlyBudget < 0 {
		return 0, fmt.Errorf("%w: budget tidak boleh negatif", ErrInvalidInput)
	}
	var budgetVal, colorVal any
	if monthlyBudget != nil {
		budgetVal = *monthlyBudget
	}
	if strings.TrimSpace(color) != "" {
		colorVal = strings.TrimSpace(color)
	}
	ts := now.Format(time.RFC3339)
	res, err := conn.ExecContext(
		ctx,
		`INSERT INTO categories (name, direction, monthly_budget, color, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		name, direction, budgetVal, colorVal, ts, ts,
	)
	if err != nil {
		return 0, fmt.Errorf("gagal menambah kategori (pastikan kombinasi nama & arah unik): %w", err)
	}
	return res.LastInsertId()
}

func UpdateCategory(ctx context.Context, conn *sql.DB, id int64, name, direction string, monthlyBudget *int64, color string, now time.Time) error {
	name = strings.TrimSpace(name)
	if id <= 0 || name == "" || !isValidDirection(direction) {
		return fmt.Errorf("%w: data kategori tidak valid", ErrInvalidInput)
	}
	if monthlyBudget != nil && *monthlyBudget < 0 {
		return fmt.Errorf("%w: budget tidak boleh negatif", ErrInvalidInput)
	}
	var budgetVal, colorVal any
	if monthlyBudget != nil {
		budgetVal = *monthlyBudget
	}
	if strings.TrimSpace(color) != "" {
		colorVal = strings.TrimSpace(color)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if direction != "keluar" {
		var recUsed int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM recurring_expenses WHERE category_id = ?`, id).Scan(&recUsed); err != nil {
			return err
		}
		if recUsed > 0 {
			return fmt.Errorf("%w: arah kategori tidak dapat diubah karena masih dipakai pengeluaran tetap", ErrInUse)
		}
	}

	ts := now.Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`UPDATE categories SET name = ?, direction = ?, monthly_budget = ?, color = ?, updated_at = ? WHERE id = ?`,
		name, direction, budgetVal, colorVal, ts, id,
	)
	if err != nil {
		return fmt.Errorf("gagal memperbarui kategori: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	// Sinkronkan arah transaksi yang menggunakan kategori ini agar analitik tetap konsisten.
	if _, err := tx.ExecContext(ctx, `UPDATE transactions SET direction = ?, updated_at = ? WHERE category_id = ? AND direction != ?`, direction, ts, id, direction); err != nil {
		return err
	}
	return tx.Commit()
}

func DeleteCategory(ctx context.Context, conn *sql.DB, id int64) error {
	var used int
	if err := conn.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM transactions WHERE category_id = ?) + (SELECT COUNT(*) FROM recurring_expenses WHERE category_id = ?)`, id, id).Scan(&used); err != nil {
		return err
	}
	if used > 0 {
		return fmt.Errorf("%w: kategori masih dipakai pada transaksi atau pengeluaran tetap", ErrInUse)
	}
	res, err := conn.ExecContext(ctx, `DELETE FROM categories WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("gagal menghapus kategori: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- PENGELUARAN TETAP ---

func ListRecurringExpenses(ctx context.Context, conn *sql.DB) ([]RecurringRow, error) {
	rows, err := conn.QueryContext(
		ctx,
		`SELECT r.id, r.name, r.amount, r.category_id, c.name, r.account_id, a.name, r.due_day, r.is_active
		 FROM recurring_expenses r
		 JOIN categories c ON c.id = r.category_id
		 JOIN accounts a ON a.id = r.account_id
		 ORDER BY r.is_active DESC, r.due_day ASC, r.id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil daftar pengeluaran tetap: %w", err)
	}
	defer rows.Close()

	var out []RecurringRow
	for rows.Next() {
		var r RecurringRow
		var active int
		if err := rows.Scan(&r.ID, &r.Name, &r.Amount, &r.CategoryID, &r.CategoryName, &r.AccountID, &r.AccountName, &r.DueDay, &active); err != nil {
			return nil, err
		}
		r.IsActive = active == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

func ensureExpenseCategory(ctx context.Context, conn *sql.DB, categoryID int64) error {
	var dir string
	err := conn.QueryRowContext(ctx, `SELECT direction FROM categories WHERE id = ?`, categoryID).Scan(&dir)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: kategori tidak ditemukan", ErrInvalidInput)
	}
	if err != nil {
		return err
	}
	if dir != "keluar" {
		return fmt.Errorf("%w: kategori pengeluaran tetap harus berarah keluar", ErrInvalidInput)
	}
	return nil
}

func CreateRecurringExpense(ctx context.Context, conn *sql.DB, name string, amount, categoryID, accountID int64, dueDay int, isActive bool, now time.Time) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" || amount <= 0 || dueDay < 1 || dueDay > 31 {
		return 0, fmt.Errorf("%w: nama, nominal (>0), dan tanggal jatuh tempo (1-31) wajib valid", ErrInvalidInput)
	}
	if err := ensureExpenseCategory(ctx, conn, categoryID); err != nil {
		return 0, err
	}
	activeInt := 0
	if isActive {
		activeInt = 1
	}
	ts := now.Format(time.RFC3339)
	res, err := conn.ExecContext(
		ctx,
		`INSERT INTO recurring_expenses (name, amount, category_id, account_id, due_day, is_active, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		name, amount, categoryID, accountID, dueDay, activeInt, ts, ts,
	)
	if err != nil {
		return 0, fmt.Errorf("gagal menambah pengeluaran tetap: %w", err)
	}
	return res.LastInsertId()
}

func UpdateRecurringExpense(ctx context.Context, conn *sql.DB, id int64, name string, amount, categoryID, accountID int64, dueDay int, isActive bool, now time.Time) error {
	name = strings.TrimSpace(name)
	if id <= 0 || name == "" || amount <= 0 || dueDay < 1 || dueDay > 31 {
		return fmt.Errorf("%w: data pengeluaran tetap tidak valid", ErrInvalidInput)
	}
	if err := ensureExpenseCategory(ctx, conn, categoryID); err != nil {
		return err
	}
	activeInt := 0
	if isActive {
		activeInt = 1
	}
	res, err := conn.ExecContext(
		ctx,
		`UPDATE recurring_expenses
		 SET name = ?, amount = ?, category_id = ?, account_id = ?, due_day = ?, is_active = ?, updated_at = ?
		 WHERE id = ?`,
		name, amount, categoryID, accountID, dueDay, activeInt, now.Format(time.RFC3339), id,
	)
	if err != nil {
		return fmt.Errorf("gagal memperbarui pengeluaran tetap: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func DeleteRecurringExpense(ctx context.Context, conn *sql.DB, id int64) error {
	res, err := conn.ExecContext(ctx, `DELETE FROM recurring_expenses WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("gagal menghapus pengeluaran tetap: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- PINJAMAN & PEMBAYARAN ---

func ListLoans(ctx context.Context, conn *sql.DB) ([]LoanSummary, error) {
	return listLoansByStatus(ctx, conn, false)
}

func listLoansByStatus(ctx context.Context, conn *sql.DB, onlyOpen bool) ([]LoanSummary, error) {
	query := `SELECT l.id, l.borrower_name, l.note, l.principal_amount,
	                 COALESCE(SUM(p.amount), 0) AS total_paid, l.due_date, l.status
	          FROM loans l
	          LEFT JOIN loan_payments p ON p.loan_id = l.id`
	if onlyOpen {
		query += ` WHERE l.status = 'open'`
	}
	query += ` GROUP BY l.id, l.borrower_name, l.note, l.principal_amount, l.due_date, l.status
	           ORDER BY CASE l.status WHEN 'open' THEN 0 ELSE 1 END, l.due_date ASC, l.id ASC`

	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil daftar pinjaman: %w", err)
	}
	defer rows.Close()

	var out []LoanSummary
	for rows.Next() {
		var l LoanSummary
		if err := rows.Scan(&l.ID, &l.BorrowerName, &l.Note, &l.PrincipalAmount, &l.TotalPaid, &l.DueDate, &l.Status); err != nil {
			return nil, err
		}
		l.Remaining = l.PrincipalAmount - l.TotalPaid
		out = append(out, l)
	}
	return out, rows.Err()
}

func ListLoanPayments(ctx context.Context, conn *sql.DB) (map[int64][]LoanPaymentRow, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, loan_id, amount, paid_at, note FROM loan_payments ORDER BY paid_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil pembayaran pinjaman: %w", err)
	}
	defer rows.Close()

	out := make(map[int64][]LoanPaymentRow)
	for rows.Next() {
		var p LoanPaymentRow
		if err := rows.Scan(&p.ID, &p.LoanID, &p.Amount, &p.PaidAt, &p.Note); err != nil {
			return nil, err
		}
		out[p.LoanID] = append(out[p.LoanID], p)
	}
	return out, rows.Err()
}

func CreateLoan(ctx context.Context, conn *sql.DB, borrowerName, note string, principalAmount int64, dueDate string, now time.Time) (int64, error) {
	borrowerName = strings.TrimSpace(borrowerName)
	dueDate = strings.TrimSpace(dueDate)
	if borrowerName == "" || principalAmount <= 0 {
		return 0, fmt.Errorf("%w: nama peminjam dan nominal (>0) wajib diisi", ErrInvalidInput)
	}
	if _, err := time.Parse("2006-01-02", dueDate); err != nil {
		return 0, fmt.Errorf("%w: tanggal penagihan harus berformat YYYY-MM-DD", ErrInvalidInput)
	}
	ts := now.Format(time.RFC3339)
	res, err := conn.ExecContext(
		ctx,
		`INSERT INTO loans (borrower_name, note, principal_amount, due_date, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 'open', ?, ?)`,
		borrowerName, strings.TrimSpace(note), principalAmount, dueDate, ts, ts,
	)
	if err != nil {
		return 0, fmt.Errorf("gagal menambah pinjaman: %w", err)
	}
	return res.LastInsertId()
}

func UpdateLoan(ctx context.Context, conn *sql.DB, id int64, borrowerName, note string, principalAmount int64, dueDate string, now time.Time) error {
	borrowerName = strings.TrimSpace(borrowerName)
	dueDate = strings.TrimSpace(dueDate)
	if id <= 0 || borrowerName == "" || principalAmount <= 0 {
		return fmt.Errorf("%w: data pinjaman tidak valid", ErrInvalidInput)
	}
	if _, err := time.Parse("2006-01-02", dueDate); err != nil {
		return fmt.Errorf("%w: tanggal penagihan harus berformat YYYY-MM-DD", ErrInvalidInput)
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var totalPaid int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount), 0) FROM loan_payments WHERE loan_id = ?`, id).Scan(&totalPaid); err != nil {
		return err
	}
	if principalAmount < totalPaid {
		return fmt.Errorf("%w: nominal pinjaman tidak boleh lebih kecil dari total pembayaran (%d)", ErrInvalidInput, totalPaid)
	}
	status := "open"
	if principalAmount == totalPaid {
		status = "paid"
	}

	res, err := tx.ExecContext(
		ctx,
		`UPDATE loans
		 SET borrower_name = ?, note = ?, principal_amount = ?, due_date = ?, status = ?,
		     h1_reminded_at = CASE WHEN due_date != ? AND ? = 'open' THEN NULL ELSE h1_reminded_at END,
		     updated_at = ?
		 WHERE id = ?`,
		borrowerName, strings.TrimSpace(note), principalAmount, dueDate, status, dueDate, status, now.Format(time.RFC3339), id,
	)
	if err != nil {
		return fmt.Errorf("gagal memperbarui pinjaman: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func DeleteLoan(ctx context.Context, conn *sql.DB, id int64) error {
	res, err := conn.ExecContext(ctx, `DELETE FROM loans WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("gagal menghapus pinjaman: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordLoanPayment mencatat pembayaran pinjaman secara atomik & otomatis melunasi pinjaman bila sisa = 0.
func RecordLoanPayment(ctx context.Context, conn *sql.DB, loanID, amount int64, paidAt, note string, now time.Time) (int64, error) {
	paidAt = strings.TrimSpace(paidAt)
	if loanID <= 0 || amount <= 0 {
		return 0, fmt.Errorf("%w: nominal pembayaran harus > 0", ErrInvalidInput)
	}
	if _, err := time.Parse("2006-01-02", paidAt); err != nil {
		return 0, fmt.Errorf("%w: tanggal pembayaran harus berformat YYYY-MM-DD", ErrInvalidInput)
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var principal int64
	err = tx.QueryRowContext(ctx, `SELECT principal_amount FROM loans WHERE id = ?`, loanID).Scan(&principal)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}

	var totalPaid int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount), 0) FROM loan_payments WHERE loan_id = ?`, loanID).Scan(&totalPaid); err != nil {
		return 0, err
	}
	remaining := principal - totalPaid
	if amount > remaining {
		return 0, fmt.Errorf("%w: nominal pembayaran melebihi sisa pinjaman (%d)", ErrInvalidInput, remaining)
	}

	ts := now.Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO loan_payments (loan_id, amount, paid_at, note, created_at) VALUES (?, ?, ?, ?, ?)`,
		loanID, amount, paidAt, strings.TrimSpace(note), ts,
	)
	if err != nil {
		return 0, fmt.Errorf("gagal mencatat pembayaran pinjaman: %w", err)
	}
	payID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	if remaining-amount == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE loans SET status = 'paid', updated_at = ? WHERE id = ?`, ts, loanID); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return payID, nil
}

// DeleteLoanPayment menghapus satu pembayaran & mengembalikan status pinjaman ke 'open' bila sisa > 0.
func DeleteLoanPayment(ctx context.Context, conn *sql.DB, paymentID int64, now time.Time) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var loanID int64
	err = tx.QueryRowContext(ctx, `SELECT loan_id FROM loan_payments WHERE id = ?`, paymentID).Scan(&loanID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM loan_payments WHERE id = ?`, paymentID); err != nil {
		return err
	}

	var principal, totalPaid int64
	if err := tx.QueryRowContext(ctx, `SELECT principal_amount FROM loans WHERE id = ?`, loanID).Scan(&principal); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount), 0) FROM loan_payments WHERE loan_id = ?`, loanID).Scan(&totalPaid); err != nil {
		return err
	}
	if principal-totalPaid > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE loans SET status = 'open', updated_at = ? WHERE id = ?`, now.Format(time.RFC3339), loanID); err != nil {
			return err
		}
	}

	return tx.Commit()
}
