package db

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"
)

type DailyPoint struct {
	Day     int
	In      int64
	Out     int64
	Savings int64
}

type AccountTotal struct {
	AccountID   int64
	AccountName string
	TotalIn     int64
	TotalOut    int64
}

type CategorySlice struct {
	CategoryID int64
	Name       string
	Color      string
	Total      int64
	Percent    float64
}

type BudgetRow struct {
	CategoryID    int64
	Name          string
	Direction     string
	Color         string
	MonthlyBudget *int64
	Actual        int64
	Remaining     *int64
	Percent       *float64
}

type RecurringDueItem struct {
	ID            int64
	Name          string
	Amount        int64
	CategoryName  string
	AccountName   string
	DueDay        int
	ActualDueDay  int
	ActualDueDate string
	Status        string
}

type DashboardData struct {
	PeriodYM          string
	Year              int
	Month             time.Month
	DaysInMonth       int
	Summary           MonthlySummary
	Daily             []DailyPoint
	AccountTotals     []AccountTotal
	ExpenseByCategory []CategorySlice
	IncomeByCategory  []CategorySlice
	BudgetRows        []BudgetRow
	OpenLoans         []LoanSummary
	ActiveRecurring   []RecurringDueItem
}

// DaysInMonth mengembalikan jumlah hari nyata pada bulan & tahun tertentu.
func DaysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// EffectiveDueDay menerapkan aturan tanggal 31 -> hari terakhir bulan pendek.
func EffectiveDueDay(year int, month time.Month, dueDay int) int {
	maxDay := DaysInMonth(year, month)
	if dueDay > maxDay {
		return maxDay
	}
	if dueDay < 1 {
		return 1
	}
	return dueDay
}

// GetDashboardData mengambil seluruh 8 komponen (a)-(h) Dashboard Bulanan untuk bulan terpilih.
func GetDashboardData(ctx context.Context, conn *sql.DB, year int, month time.Month) (DashboardData, error) {
	periodYM := fmt.Sprintf("%04d-%02d", year, int(month))
	daysCount := DaysInMonth(year, month)

	summary, err := GetMonthlySummary(ctx, conn, year, month)
	if err != nil {
		return DashboardData{}, err
	}

	daily, err := queryDailySeries(ctx, conn, periodYM, daysCount)
	if err != nil {
		return DashboardData{}, err
	}

	accTotals, err := queryAccountTotals(ctx, conn, periodYM)
	if err != nil {
		return DashboardData{}, err
	}

	expSlices, err := queryCategorySlices(ctx, conn, periodYM, "keluar", summary.TotalOut)
	if err != nil {
		return DashboardData{}, err
	}

	incSlices, err := queryCategorySlices(ctx, conn, periodYM, "masuk", summary.TotalIn)
	if err != nil {
		return DashboardData{}, err
	}

	budgetRows, err := queryBudgetRows(ctx, conn, periodYM)
	if err != nil {
		return DashboardData{}, err
	}

	openLoans, err := listLoansByStatus(ctx, conn, true)
	if err != nil {
		return DashboardData{}, err
	}

	activeRec, err := queryActiveRecurring(ctx, conn, year, month, periodYM)
	if err != nil {
		return DashboardData{}, err
	}

	return DashboardData{
		PeriodYM:          periodYM,
		Year:              year,
		Month:             month,
		DaysInMonth:       daysCount,
		Summary:           summary,
		Daily:             daily,
		AccountTotals:     accTotals,
		ExpenseByCategory: expSlices,
		IncomeByCategory:  incSlices,
		BudgetRows:        budgetRows,
		OpenLoans:         openLoans,
		ActiveRecurring:   activeRec,
	}, nil
}

func queryDailySeries(ctx context.Context, conn *sql.DB, periodYM string, daysCount int) ([]DailyPoint, error) {
	points := make([]DailyPoint, daysCount)
	for i := 0; i < daysCount; i++ {
		points[i].Day = i + 1
	}

	rows, err := conn.QueryContext(
		ctx,
		`SELECT CAST(substr(occurred_at, 9, 2) AS INTEGER) AS day_num, direction, COALESCE(SUM(amount), 0)
		 FROM transactions
		 WHERE substr(occurred_at, 1, 7) = ?
		 GROUP BY day_num, direction`,
		periodYM,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil deret harian: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var day int
		var dir string
		var total int64
		if err := rows.Scan(&day, &dir, &total); err != nil {
			return nil, fmt.Errorf("gagal memindai deret harian: %w", err)
		}
		if day < 1 || day > daysCount {
			continue
		}
		switch dir {
		case "masuk":
			points[day-1].In = total
		case "keluar":
			points[day-1].Out = total
		case "tabungan_investasi":
			points[day-1].Savings = total
		}
	}
	return points, rows.Err()
}

func queryAccountTotals(ctx context.Context, conn *sql.DB, periodYM string) ([]AccountTotal, error) {
	rows, err := conn.QueryContext(
		ctx,
		`SELECT a.id, a.name,
		        COALESCE(SUM(CASE WHEN t.direction = 'masuk' THEN t.amount ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN t.direction = 'keluar' THEN t.amount ELSE 0 END), 0)
		 FROM accounts a
		 LEFT JOIN transactions t ON t.account_id = a.id AND substr(t.occurred_at, 1, 7) = ?
		 GROUP BY a.id, a.name
		 ORDER BY a.is_default DESC, a.id ASC`,
		periodYM,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil agregasi per akun: %w", err)
	}
	defer rows.Close()

	var out []AccountTotal
	for rows.Next() {
		var item AccountTotal
		if err := rows.Scan(&item.AccountID, &item.AccountName, &item.TotalIn, &item.TotalOut); err != nil {
			return nil, fmt.Errorf("gagal memindai agregasi akun: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func queryCategorySlices(ctx context.Context, conn *sql.DB, periodYM, direction string, grandTotal int64) ([]CategorySlice, error) {
	rows, err := conn.QueryContext(
		ctx,
		`SELECT c.id, c.name, COALESCE(c.color, ''), COALESCE(SUM(t.amount), 0) AS total
		 FROM transactions t
		 JOIN categories c ON c.id = t.category_id
		 WHERE substr(t.occurred_at, 1, 7) = ? AND t.direction = ?
		 GROUP BY c.id, c.name, c.color
		 HAVING total > 0
		 ORDER BY total DESC, c.name ASC`,
		periodYM, direction,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil agregasi kategori (%s): %w", direction, err)
	}
	defer rows.Close()

	var out []CategorySlice
	for rows.Next() {
		var s CategorySlice
		if err := rows.Scan(&s.CategoryID, &s.Name, &s.Color, &s.Total); err != nil {
			return nil, fmt.Errorf("gagal memindai agregasi kategori: %w", err)
		}
		if grandTotal > 0 {
			s.Percent = float64(s.Total) * 100.0 / float64(grandTotal)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func queryBudgetRows(ctx context.Context, conn *sql.DB, periodYM string) ([]BudgetRow, error) {
	rows, err := conn.QueryContext(
		ctx,
		`SELECT c.id, c.name, c.direction, COALESCE(c.color, ''), c.monthly_budget,
		        COALESCE(SUM(t.amount), 0) AS actual
		 FROM categories c
		 LEFT JOIN transactions t ON t.category_id = c.id AND substr(t.occurred_at, 1, 7) = ?
		 GROUP BY c.id, c.name, c.direction, c.color, c.monthly_budget
		 ORDER BY CASE c.direction WHEN 'keluar' THEN 1 WHEN 'tabungan_investasi' THEN 2 ELSE 3 END, c.name ASC`,
		periodYM,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil tabel budget: %w", err)
	}
	defer rows.Close()

	var out []BudgetRow
	for rows.Next() {
		var r BudgetRow
		var budget sql.NullInt64
		if err := rows.Scan(&r.CategoryID, &r.Name, &r.Direction, &r.Color, &budget, &r.Actual); err != nil {
			return nil, fmt.Errorf("gagal memindai baris budget: %w", err)
		}
		if budget.Valid {
			b := budget.Int64
			r.MonthlyBudget = &b
			rem := b - r.Actual
			r.Remaining = &rem
			if b > 0 {
				pct := float64(r.Actual) * 100.0 / float64(b)
				r.Percent = &pct
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func queryActiveRecurring(ctx context.Context, conn *sql.DB, year int, month time.Month, periodYM string) ([]RecurringDueItem, error) {
	rows, err := conn.QueryContext(
		ctx,
		`SELECT r.id, r.name, r.amount, c.name, a.name, r.due_day, COALESCE(o.status, 'belum_diingatkan')
		 FROM recurring_expenses r
		 JOIN categories c ON c.id = r.category_id
		 JOIN accounts a ON a.id = r.account_id
		 LEFT JOIN recurring_occurrences o ON o.recurring_expense_id = r.id AND o.period_ym = ?
		 WHERE r.is_active = 1
		 ORDER BY r.due_day ASC, r.id ASC`,
		periodYM,
	)
	if err != nil {
		return nil, fmt.Errorf("gagal mengambil pengeluaran tetap aktif: %w", err)
	}
	defer rows.Close()

	var out []RecurringDueItem
	for rows.Next() {
		var item RecurringDueItem
		if err := rows.Scan(
			&item.ID, &item.Name, &item.Amount, &item.CategoryName,
			&item.AccountName, &item.DueDay, &item.Status,
		); err != nil {
			return nil, fmt.Errorf("gagal memindai pengeluaran tetap: %w", err)
		}
		item.ActualDueDay = EffectiveDueDay(year, month, item.DueDay)
		item.ActualDueDate = fmt.Sprintf("%04d-%02d-%02d", year, int(month), item.ActualDueDay)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ActualDueDay != out[j].ActualDueDay {
			return out[i].ActualDueDay < out[j].ActualDueDay
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
