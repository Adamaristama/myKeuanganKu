package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrAlreadyResolved = errors.New("pengeluaran tetap periode ini sudah diselesaikan")

type DueRecurringReminder struct {
	RecurringID  int64
	Name         string
	Amount       int64
	CategoryName string
	AccountName  string
	DueDay       int
	PeriodYM     string
	DueDate      string
	IsSnoozed    bool
}

// ListDueRecurringReminders mengembalikan daftar pengeluaran tetap aktif yang wajib diingatkan pada hari today.
func ListDueRecurringReminders(ctx context.Context, conn *sql.DB, today time.Time) ([]DueRecurringReminder, error) {
	todayStr := today.Format("2006-01-02")
	currentYM := today.Format("2006-01")

	var out []DueRecurringReminder
	seen := make(map[string]struct{})

	// 1. Ambil seluruh occurrence berstatus snoozed yang next_remind_date <= todayStr (termasuk lintas pergantian bulan)
	// dan belum diingatkan lagi pada tanggal todayStr.
	snoozeRows, err := conn.QueryContext(
		ctx,
		`SELECT r.id, r.name, r.amount, c.name, a.name, r.due_day, o.period_ym, COALESCE(o.next_remind_date, '')
		 FROM recurring_occurrences o
		 JOIN recurring_expenses r ON r.id = o.recurring_expense_id
		 JOIN categories c ON c.id = r.category_id
		 JOIN accounts a ON a.id = r.account_id
		 WHERE r.is_active = 1
		   AND o.status = 'snoozed'
		   AND o.next_remind_date IS NOT NULL
		   AND o.next_remind_date <= ?
		   AND (o.reminded_at IS NULL OR substr(o.reminded_at, 1, 10) < ?)
		 ORDER BY o.period_ym ASC, r.due_day ASC, r.id ASC`,
		todayStr, todayStr,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil pengingat snoozed: %w", err)
	}
	defer snoozeRows.Close()

	for snoozeRows.Next() {
		var item DueRecurringReminder
		var nextDate string
		if err := snoozeRows.Scan(&item.RecurringID, &item.Name, &item.Amount, &item.CategoryName, &item.AccountName, &item.DueDay, &item.PeriodYM, &nextDate); err != nil {
			return nil, fmt.Errorf("gagal memindai pengingat snoozed: %w", err)
		}
		item.DueDate = nextDate
		item.IsSnoozed = true
		seen[fmt.Sprintf("%d|%s", item.RecurringID, item.PeriodYM)] = struct{}{}
		out = append(out, item)
	}
	if err := snoozeRows.Err(); err != nil {
		return nil, err
	}

	// 2. Ambil pengeluaran tetap aktif untuk bulan berjalan yang belum diingatkan (belum ada occurrence atau pending & reminded_at NULL).
	rows, err := conn.QueryContext(
		ctx,
		`SELECT r.id, r.name, r.amount, c.name, a.name, r.due_day,
		        COALESCE(o.status, ''), COALESCE(o.reminded_at, '')
		 FROM recurring_expenses r
		 JOIN categories c ON c.id = r.category_id
		 JOIN accounts a ON a.id = r.account_id
		 LEFT JOIN recurring_occurrences o ON o.recurring_expense_id = r.id AND o.period_ym = ?
		 WHERE r.is_active = 1
		 ORDER BY r.due_day ASC, r.id ASC`,
		currentYM,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil pengeluaran tetap jatuh tempo: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var item DueRecurringReminder
		var status, remindedAt string
		if err := rows.Scan(&item.RecurringID, &item.Name, &item.Amount, &item.CategoryName, &item.AccountName, &item.DueDay, &status, &remindedAt); err != nil {
			return nil, fmt.Errorf("gagal memindai pengeluaran tetap jatuh tempo: %w", err)
		}
		if status == "paid" || status == "skipped" || status == "snoozed" {
			continue
		}
		if remindedAt != "" {
			continue
		}
		effDay := EffectiveDueDay(today.Year(), today.Month(), item.DueDay)
		if today.Day() < effDay {
			continue
		}
		key := fmt.Sprintf("%d|%s", item.RecurringID, currentYM)
		if _, dup := seen[key]; dup {
			continue
		}
		item.PeriodYM = currentYM
		item.DueDate = fmt.Sprintf("%04d-%02d-%02d", today.Year(), int(today.Month()), effDay)
		out = append(out, item)
	}
	return out, rows.Err()
}

// MarkRecurringReminded menandai pengingat telah dikirim tanpa membuat transaksi otomatis.
func MarkRecurringReminded(ctx context.Context, conn *sql.DB, recurringID int64, periodYM string, now time.Time) error {
	ts := now.Format(time.RFC3339)
	_, err := conn.ExecContext(
		ctx,
		`INSERT INTO recurring_occurrences (recurring_expense_id, period_ym, status, next_remind_date, reminded_at)
		 VALUES (?, ?, 'pending', NULL, ?)
		 ON CONFLICT(recurring_expense_id, period_ym) DO UPDATE SET
		     status = CASE WHEN status IN ('paid', 'skipped') THEN status ELSE 'pending' END,
		     next_remind_date = CASE WHEN status IN ('paid', 'skipped') THEN next_remind_date ELSE NULL END,
		     reminded_at = CASE WHEN status IN ('paid', 'skipped') THEN reminded_at ELSE excluded.reminded_at END`,
		recurringID, periodYM, ts,
	)
	if err != nil {
		return fmt.Errorf("gagal menandai pengingat pengeluaran tetap: %w", err)
	}
	return nil
}

// SkipRecurringForPeriod menandai pengeluaran tetap periode terpilih sebagai dilewati (0 transaksi dibuat).
func SkipRecurringForPeriod(ctx context.Context, conn *sql.DB, recurringID int64, periodYM string, now time.Time) (string, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM recurring_expenses WHERE id = ? AND is_active = 1`, recurringID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}

	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM recurring_occurrences WHERE recurring_expense_id = ? AND period_ym = ?`, recurringID, periodYM).Scan(&status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil && status == "paid" {
		return name, ErrAlreadyResolved
	}

	ts := now.Format(time.RFC3339)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO recurring_occurrences (recurring_expense_id, period_ym, status, next_remind_date, resolved_at)
		 VALUES (?, ?, 'skipped', NULL, ?)
		 ON CONFLICT(recurring_expense_id, period_ym) DO UPDATE SET
		     status = 'skipped',
		     next_remind_date = NULL,
		     resolved_at = excluded.resolved_at`,
		recurringID, periodYM, ts,
	); err != nil {
		return "", fmt.Errorf("gagal melewati pengeluaran tetap: %w", err)
	}
	return name, tx.Commit()
}

// SnoozeRecurringForPeriod menunda pengingat pengeluaran tetap hingga nextDate (YYYY-MM-DD) tanpa membuat transaksi.
func SnoozeRecurringForPeriod(ctx context.Context, conn *sql.DB, recurringID int64, periodYM, nextDate string, now time.Time) (string, error) {
	if _, err := time.Parse("2006-01-02", nextDate); err != nil {
		return "", fmt.Errorf("%w: format next_remind_date harus YYYY-MM-DD", ErrInvalidInput)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM recurring_expenses WHERE id = ? AND is_active = 1`, recurringID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}

	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM recurring_occurrences WHERE recurring_expense_id = ? AND period_ym = ?`, recurringID, periodYM).Scan(&status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil && (status == "paid" || status == "skipped") {
		return name, ErrAlreadyResolved
	}

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO recurring_occurrences (recurring_expense_id, period_ym, status, next_remind_date)
		 VALUES (?, ?, 'snoozed', ?)
		 ON CONFLICT(recurring_expense_id, period_ym) DO UPDATE SET
		     status = 'snoozed',
		     next_remind_date = excluded.next_remind_date`,
		recurringID, periodYM, nextDate,
	); err != nil {
		return "", fmt.Errorf("gagal menunda pengingat pengeluaran tetap: %w", err)
	}
	return name, tx.Commit()
}

// ListDueLoanH1Reminders mengembalikan pinjaman open dengan due_date = besok (H-1) yang belum diingatkan dan masih punya sisa > 0.
func ListDueLoanH1Reminders(ctx context.Context, conn *sql.DB, today time.Time) ([]LoanSummary, error) {
	tomorrow := today.AddDate(0, 0, 1).Format("2006-01-02")
	rows, err := conn.QueryContext(
		ctx,
		`SELECT l.id, l.borrower_name, l.note, l.principal_amount,
		        COALESCE(SUM(p.amount), 0) AS total_paid, l.due_date, l.status
		 FROM loans l
		 LEFT JOIN loan_payments p ON p.loan_id = l.id
		 WHERE l.status = 'open'
		   AND l.h1_reminded_at IS NULL
		   AND l.due_date = ?
		 GROUP BY l.id, l.borrower_name, l.note, l.principal_amount, l.due_date, l.status
		 HAVING (l.principal_amount - COALESCE(SUM(p.amount), 0)) > 0
		 ORDER BY l.id ASC`,
		tomorrow,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil pengingat pinjaman H-1: %w", err)
	}
	defer rows.Close()

	var out []LoanSummary
	for rows.Next() {
		var l LoanSummary
		if err := rows.Scan(&l.ID, &l.BorrowerName, &l.Note, &l.PrincipalAmount, &l.TotalPaid, &l.DueDate, &l.Status); err != nil {
			return nil, fmt.Errorf("gagal memindai pengingat pinjaman H-1: %w", err)
		}
		l.Remaining = l.PrincipalAmount - l.TotalPaid
		out = append(out, l)
	}
	return out, rows.Err()
}

// MarkLoanH1Reminded menandai pengingat H-1 pinjaman telah terkirim agar tidak dobel.
func MarkLoanH1Reminded(ctx context.Context, conn *sql.DB, loanID int64, now time.Time) error {
	_, err := conn.ExecContext(
		ctx,
		`UPDATE loans SET h1_reminded_at = ?, updated_at = ? WHERE id = ?`,
		now.Format(time.RFC3339), now.Format(time.RFC3339), loanID,
	)
	if err != nil {
		return fmt.Errorf("gagal menandai pengingat H-1 pinjaman: %w", err)
	}
	return nil
}
