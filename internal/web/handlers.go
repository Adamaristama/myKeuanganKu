package web

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"my-keuangan/internal/db"
)

type pageBase struct {
	Title     string
	ActiveNav string
	CSRFToken string
	FlashOK   string
	FlashErr  string
}

func (s *Server) baseView(r *http.Request, title, nav string) pageBase {
	return pageBase{
		Title:     title,
		ActiveNav: nav,
		CSRFToken: s.csrfFromRequest(r),
		FlashOK:   strings.TrimSpace(r.URL.Query().Get("msg")),
		FlashErr:  strings.TrimSpace(r.URL.Query().Get("err")),
	}
}

func (s *Server) renderPage(w http.ResponseWriter, name string, data any) {
	tmpl, ok := s.pages[name]
	if !ok {
		http.Error(w, "Template tidak ditemukan.", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout.html", data); err != nil {
		log.Printf("web: gagal render %s: %v", name, err)
		http.Error(w, "Gagal merender halaman.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func redirectFlash(w http.ResponseWriter, r *http.Request, path, key, msg string) {
	q := url.Values{}
	q.Set(key, msg)
	http.Redirect(w, r, path+"?"+q.Encode(), http.StatusSeeOther)
}

// redirectDBError hanya meneruskan pesan aman untuk error bisnis/validasi; error DB internal dicatat ke stderr.
func redirectDBError(w http.ResponseWriter, r *http.Request, path, action string, err error) {
	switch {
	case errors.Is(err, db.ErrInvalidInput), errors.Is(err, db.ErrInUse), errors.Is(err, db.ErrNotFound):
		redirectFlash(w, r, path, "err", err.Error())
	default:
		log.Printf("web: gagal %s: %v", action, err)
		redirectFlash(w, r, path, "err", "Terjadi kesalahan saat memproses data.")
	}
}

func parseMonthParam(raw string, now time.Time) (int, time.Month) {
	raw = strings.TrimSpace(raw)
	if len(raw) == 7 && raw[4] == '-' {
		if t, err := time.Parse("2006-01", raw); err == nil {
			return t.Year(), t.Month()
		}
	}
	return now.Year(), now.Month()
}

func parsePositiveAmount(raw string) (int64, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || v <= 0 || v > maxDashboardAmount {
		return 0, fmt.Errorf("nominal harus bilangan bulat antara 1 dan %d", maxDashboardAmount)
	}
	return v, nil
}

// --- DASHBOARD ---

type dashboardPage struct {
	pageBase
	Data             db.DashboardData
	DailyLineSVG     template.HTML
	AccountColumnSVG template.HTML
	ExpensePieSVG    template.HTML
	IncomePieSVG     template.HTML
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	year, month := parseMonthParam(r.URL.Query().Get("month"), s.now().In(s.loc))
	data, err := db.GetDashboardData(r.Context(), s.db, year, month)
	if err != nil {
		log.Printf("web: gagal muat dashboard: %v", err)
		http.Error(w, "Gagal memuat data dashboard.", http.StatusInternalServerError)
		return
	}

	s.renderPage(w, "dashboard.html", dashboardPage{
		pageBase:         s.baseView(r, "Dashboard Bulanan", "dashboard"),
		Data:             data,
		DailyLineSVG:     RenderDailyLineChartSVG(data.Daily),
		AccountColumnSVG: RenderAccountColumnChartSVG(data.AccountTotals),
		ExpensePieSVG:    RenderDonutChartSVG(data.ExpenseByCategory, "Pengeluaran"),
		IncomePieSVG:     RenderDonutChartSVG(data.IncomeByCategory, "Pemasukan"),
	})
}

// --- TRANSAKSI ---

type transactionsPage struct {
	pageBase
	Filter     db.TransactionFilter
	Rows       []db.TransactionRow
	Categories []db.Category
	Accounts   []db.Account
	Today      string
}

func (s *Server) handleTransactionsGet(w http.ResponseWriter, r *http.Request) {
	now := s.now().In(s.loc)
	q := r.URL.Query()
	month := strings.TrimSpace(q.Get("month"))
	if month == "" {
		month = now.Format("2006-01")
	} else if _, err := time.Parse("2006-01", month); err != nil {
		month = now.Format("2006-01")
	}
	catID, _ := strconv.ParseInt(q.Get("category_id"), 10, 64)
	accID, _ := strconv.ParseInt(q.Get("account_id"), 10, 64)
	filter := db.TransactionFilter{Month: month, CategoryID: catID, AccountID: accID}

	rows, err := db.ListTransactions(r.Context(), s.db, filter)
	if err != nil {
		http.Error(w, "Gagal memuat transaksi.", http.StatusInternalServerError)
		return
	}
	cats, err := db.ListCategories(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat kategori.", http.StatusInternalServerError)
		return
	}
	accs, err := db.ListAccounts(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat akun.", http.StatusInternalServerError)
		return
	}

	s.renderPage(w, "transactions.html", transactionsPage{
		pageBase:   s.baseView(r, "Transaksi", "transactions"),
		Filter:     filter,
		Rows:       rows,
		Categories: cats,
		Accounts:   accs,
		Today:      now.Format("2006-01-02"),
	})
}

func (s *Server) handleTransactionCreate(w http.ResponseWriter, r *http.Request) {
	now := s.now().In(s.loc)
	amount, err := parsePositiveAmount(r.PostFormValue("amount"))
	if err != nil {
		redirectFlash(w, r, "/transactions", "err", err.Error())
		return
	}
	catID, err := strconv.ParseInt(r.PostFormValue("category_id"), 10, 64)
	if err != nil || catID <= 0 {
		redirectFlash(w, r, "/transactions", "err", "Kategori tidak valid.")
		return
	}
	accID, err := strconv.ParseInt(r.PostFormValue("account_id"), 10, 64)
	if err != nil || accID <= 0 {
		redirectFlash(w, r, "/transactions", "err", "Akun tidak valid.")
		return
	}
	dt, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(r.PostFormValue("date")), s.loc)
	if err != nil {
		redirectFlash(w, r, "/transactions", "err", "Tanggal harus berformat YYYY-MM-DD.")
		return
	}
	occurredAt := time.Date(dt.Year(), dt.Month(), dt.Day(), now.Hour(), now.Minute(), now.Second(), 0, s.loc)
	if _, err := db.CreateTransactionAutoDir(r.Context(), s.db, r.PostFormValue("name"), amount, catID, accID, occurredAt, now); err != nil {
		redirectDBError(w, r, "/transactions", "tambah transaksi", err)
		return
	}
	redirectFlash(w, r, "/transactions", "msg", "Transaksi berhasil ditambahkan.")
}

func (s *Server) handleTransactionUpdate(w http.ResponseWriter, r *http.Request) {
	now := s.now().In(s.loc)
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/transactions", "err", "ID transaksi tidak valid.")
		return
	}
	amount, err := parsePositiveAmount(r.PostFormValue("amount"))
	if err != nil {
		redirectFlash(w, r, "/transactions", "err", err.Error())
		return
	}
	catID, err := strconv.ParseInt(r.PostFormValue("category_id"), 10, 64)
	if err != nil || catID <= 0 {
		redirectFlash(w, r, "/transactions", "err", "Kategori tidak valid.")
		return
	}
	accID, err := strconv.ParseInt(r.PostFormValue("account_id"), 10, 64)
	if err != nil || accID <= 0 {
		redirectFlash(w, r, "/transactions", "err", "Akun tidak valid.")
		return
	}
	dt, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(r.PostFormValue("date")), s.loc)
	if err != nil {
		redirectFlash(w, r, "/transactions", "err", "Tanggal harus berformat YYYY-MM-DD.")
		return
	}
	occurredAt := time.Date(dt.Year(), dt.Month(), dt.Day(), now.Hour(), now.Minute(), now.Second(), 0, s.loc)
	if err := db.UpdateTransaction(r.Context(), s.db, id, r.PostFormValue("name"), amount, catID, accID, occurredAt, now); err != nil {
		redirectDBError(w, r, "/transactions", "perbarui transaksi", err)
		return
	}
	redirectFlash(w, r, "/transactions", "msg", "Transaksi berhasil diperbarui.")
}

func (s *Server) handleTransactionDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/transactions", "err", "ID transaksi tidak valid.")
		return
	}
	if err := db.DeleteTransaction(r.Context(), s.db, id); err != nil {
		redirectDBError(w, r, "/transactions", "hapus transaksi", err)
		return
	}
	redirectFlash(w, r, "/transactions", "msg", "Transaksi berhasil dihapus.")
}

// --- AKUN ---

type accountsPage struct {
	pageBase
	Accounts []db.Account
}

func (s *Server) handleAccountsGet(w http.ResponseWriter, r *http.Request) {
	accs, err := db.ListAccounts(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat akun.", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "accounts.html", accountsPage{
		pageBase: s.baseView(r, "Kelola Akun", "accounts"),
		Accounts: accs,
	})
}

func (s *Server) handleAccountCreate(w http.ResponseWriter, r *http.Request) {
	isDef := r.PostFormValue("is_default") == "1"
	if _, err := db.CreateAccount(r.Context(), s.db, r.PostFormValue("name"), isDef, s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/accounts", "tambah akun", err)
		return
	}
	redirectFlash(w, r, "/accounts", "msg", "Akun berhasil ditambahkan.")
}

func (s *Server) handleAccountUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/accounts", "err", "ID akun tidak valid.")
		return
	}
	if err := db.UpdateAccountName(r.Context(), s.db, id, r.PostFormValue("name"), s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/accounts", "perbarui akun", err)
		return
	}
	redirectFlash(w, r, "/accounts", "msg", "Nama akun berhasil diperbarui.")
}

func (s *Server) handleAccountDefault(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/accounts", "err", "ID akun tidak valid.")
		return
	}
	if err := db.SetDefaultAccount(r.Context(), s.db, id, s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/accounts", "ubah akun default", err)
		return
	}
	redirectFlash(w, r, "/accounts", "msg", "Akun default berhasil diperbarui.")
}

func (s *Server) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/accounts", "err", "ID akun tidak valid.")
		return
	}
	if err := db.DeleteAccount(r.Context(), s.db, id); err != nil {
		redirectDBError(w, r, "/accounts", "hapus akun", err)
		return
	}
	redirectFlash(w, r, "/accounts", "msg", "Akun berhasil dihapus.")
}

// --- KATEGORI ---

type categoriesPage struct {
	pageBase
	Categories []db.CategoryDetail
}

func (s *Server) handleCategoriesGet(w http.ResponseWriter, r *http.Request) {
	cats, err := db.ListCategoryDetails(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat kategori.", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "categories.html", categoriesPage{
		pageBase:   s.baseView(r, "Kelola Kategori", "categories"),
		Categories: cats,
	})
}

func parseOptionalBudget(raw string) (*int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 || v > maxDashboardAmount {
		return nil, fmt.Errorf("budget bulanan harus bilangan bulat >= 0")
	}
	return &v, nil
}

func parseOptionalHexColor(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if !IsValidHexColor(raw) {
		return "", fmt.Errorf("warna harus kosong atau berformat hex #RRGGBB (contoh: #4f46e5)")
	}
	return raw, nil
}

func (s *Server) handleCategoryCreate(w http.ResponseWriter, r *http.Request) {
	budget, err := parseOptionalBudget(r.PostFormValue("monthly_budget"))
	if err != nil {
		redirectFlash(w, r, "/categories", "err", err.Error())
		return
	}
	color, err := parseOptionalHexColor(r.PostFormValue("color"))
	if err != nil {
		redirectFlash(w, r, "/categories", "err", err.Error())
		return
	}
	if _, err := db.CreateCategory(r.Context(), s.db, r.PostFormValue("name"), r.PostFormValue("direction"), budget, color, s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/categories", "tambah kategori", err)
		return
	}
	redirectFlash(w, r, "/categories", "msg", "Kategori berhasil ditambahkan.")
}

func (s *Server) handleCategoryUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/categories", "err", "ID kategori tidak valid.")
		return
	}
	budget, err := parseOptionalBudget(r.PostFormValue("monthly_budget"))
	if err != nil {
		redirectFlash(w, r, "/categories", "err", err.Error())
		return
	}
	color, err := parseOptionalHexColor(r.PostFormValue("color"))
	if err != nil {
		redirectFlash(w, r, "/categories", "err", err.Error())
		return
	}
	if err := db.UpdateCategory(r.Context(), s.db, id, r.PostFormValue("name"), r.PostFormValue("direction"), budget, color, s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/categories", "perbarui kategori", err)
		return
	}
	redirectFlash(w, r, "/categories", "msg", "Kategori berhasil diperbarui.")
}

func (s *Server) handleCategoryDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/categories", "err", "ID kategori tidak valid.")
		return
	}
	if err := db.DeleteCategory(r.Context(), s.db, id); err != nil {
		redirectDBError(w, r, "/categories", "hapus kategori", err)
		return
	}
	redirectFlash(w, r, "/categories", "msg", "Kategori berhasil dihapus.")
}

// --- PENGELUARAN TETAP ---

type recurringPage struct {
	pageBase
	Rows       []db.RecurringRow
	Categories []db.Category
	Accounts   []db.Account
}

func (s *Server) handleRecurringGet(w http.ResponseWriter, r *http.Request) {
	rows, err := db.ListRecurringExpenses(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat pengeluaran tetap.", http.StatusInternalServerError)
		return
	}
	cats, err := db.ListCategories(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat kategori.", http.StatusInternalServerError)
		return
	}
	accs, err := db.ListAccounts(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat akun.", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "recurring.html", recurringPage{
		pageBase:   s.baseView(r, "Pengeluaran Tetap", "recurring"),
		Rows:       rows,
		Categories: cats,
		Accounts:   accs,
	})
}

func (s *Server) handleRecurringCreate(w http.ResponseWriter, r *http.Request) {
	amount, err := parsePositiveAmount(r.PostFormValue("amount"))
	if err != nil {
		redirectFlash(w, r, "/recurring", "err", err.Error())
		return
	}
	catID, err := strconv.ParseInt(r.PostFormValue("category_id"), 10, 64)
	if err != nil || catID <= 0 {
		redirectFlash(w, r, "/recurring", "err", "Kategori tidak valid.")
		return
	}
	accID, err := strconv.ParseInt(r.PostFormValue("account_id"), 10, 64)
	if err != nil || accID <= 0 {
		redirectFlash(w, r, "/recurring", "err", "Akun tidak valid.")
		return
	}
	dueDay, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("due_day")))
	if err != nil || dueDay < 1 || dueDay > 31 {
		redirectFlash(w, r, "/recurring", "err", "Tanggal jatuh tempo harus 1 sampai 31.")
		return
	}
	isActive := r.PostFormValue("is_active") == "1"
	if _, err := db.CreateRecurringExpense(r.Context(), s.db, r.PostFormValue("name"), amount, catID, accID, dueDay, isActive, s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/recurring", "tambah pengeluaran tetap", err)
		return
	}
	redirectFlash(w, r, "/recurring", "msg", "Pengeluaran tetap berhasil ditambahkan.")
}

func (s *Server) handleRecurringUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/recurring", "err", "ID pengeluaran tetap tidak valid.")
		return
	}
	amount, err := parsePositiveAmount(r.PostFormValue("amount"))
	if err != nil {
		redirectFlash(w, r, "/recurring", "err", err.Error())
		return
	}
	catID, err := strconv.ParseInt(r.PostFormValue("category_id"), 10, 64)
	if err != nil || catID <= 0 {
		redirectFlash(w, r, "/recurring", "err", "Kategori tidak valid.")
		return
	}
	accID, err := strconv.ParseInt(r.PostFormValue("account_id"), 10, 64)
	if err != nil || accID <= 0 {
		redirectFlash(w, r, "/recurring", "err", "Akun tidak valid.")
		return
	}
	dueDay, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("due_day")))
	if err != nil || dueDay < 1 || dueDay > 31 {
		redirectFlash(w, r, "/recurring", "err", "Tanggal jatuh tempo harus 1 sampai 31.")
		return
	}
	isActive := r.PostFormValue("is_active") == "1"
	if err := db.UpdateRecurringExpense(r.Context(), s.db, id, r.PostFormValue("name"), amount, catID, accID, dueDay, isActive, s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/recurring", "perbarui pengeluaran tetap", err)
		return
	}
	redirectFlash(w, r, "/recurring", "msg", "Pengeluaran tetap berhasil diperbarui.")
}

func (s *Server) handleRecurringDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/recurring", "err", "ID pengeluaran tetap tidak valid.")
		return
	}
	if err := db.DeleteRecurringExpense(r.Context(), s.db, id); err != nil {
		redirectDBError(w, r, "/recurring", "hapus pengeluaran tetap", err)
		return
	}
	redirectFlash(w, r, "/recurring", "msg", "Pengeluaran tetap berhasil dihapus.")
}

// --- PINJAMAN & PEMBAYARAN ---

type loansPage struct {
	pageBase
	Loans    []db.LoanSummary
	Payments map[int64][]db.LoanPaymentRow
	Today    string
}

func (s *Server) handleLoansGet(w http.ResponseWriter, r *http.Request) {
	loans, err := db.ListLoans(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat pinjaman.", http.StatusInternalServerError)
		return
	}
	payments, err := db.ListLoanPayments(r.Context(), s.db)
	if err != nil {
		http.Error(w, "Gagal memuat riwayat pembayaran.", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "loans.html", loansPage{
		pageBase: s.baseView(r, "Kelola Pinjaman", "loans"),
		Loans:    loans,
		Payments: payments,
		Today:    s.now().In(s.loc).Format("2006-01-02"),
	})
}

func (s *Server) handleLoanCreate(w http.ResponseWriter, r *http.Request) {
	amount, err := parsePositiveAmount(r.PostFormValue("principal_amount"))
	if err != nil {
		redirectFlash(w, r, "/loans", "err", err.Error())
		return
	}
	if _, err := db.CreateLoan(r.Context(), s.db, r.PostFormValue("borrower_name"), r.PostFormValue("note"), amount, r.PostFormValue("due_date"), s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/loans", "tambah pinjaman", err)
		return
	}
	redirectFlash(w, r, "/loans", "msg", "Pinjaman berhasil ditambahkan.")
}

func (s *Server) handleLoanUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/loans", "err", "ID pinjaman tidak valid.")
		return
	}
	amount, err := parsePositiveAmount(r.PostFormValue("principal_amount"))
	if err != nil {
		redirectFlash(w, r, "/loans", "err", err.Error())
		return
	}
	if err := db.UpdateLoan(r.Context(), s.db, id, r.PostFormValue("borrower_name"), r.PostFormValue("note"), amount, r.PostFormValue("due_date"), s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/loans", "perbarui pinjaman", err)
		return
	}
	redirectFlash(w, r, "/loans", "msg", "Pinjaman berhasil diperbarui.")
}

func (s *Server) handleLoanDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectFlash(w, r, "/loans", "err", "ID pinjaman tidak valid.")
		return
	}
	if err := db.DeleteLoan(r.Context(), s.db, id); err != nil {
		redirectDBError(w, r, "/loans", "hapus pinjaman", err)
		return
	}
	redirectFlash(w, r, "/loans", "msg", "Pinjaman berhasil dihapus.")
}

func (s *Server) handleLoanPay(w http.ResponseWriter, r *http.Request) {
	loanID, err := strconv.ParseInt(r.PostFormValue("loan_id"), 10, 64)
	if err != nil || loanID <= 0 {
		redirectFlash(w, r, "/loans", "err", "ID pinjaman tidak valid.")
		return
	}
	amount, err := parsePositiveAmount(r.PostFormValue("amount"))
	if err != nil {
		redirectFlash(w, r, "/loans", "err", err.Error())
		return
	}
	if _, err := db.RecordLoanPayment(r.Context(), s.db, loanID, amount, r.PostFormValue("paid_at"), r.PostFormValue("note"), s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/loans", "catat pembayaran pinjaman", err)
		return
	}
	redirectFlash(w, r, "/loans", "msg", "Pembayaran pinjaman berhasil dicatat.")
}

func (s *Server) handleLoanPaymentDelete(w http.ResponseWriter, r *http.Request) {
	payID, err := strconv.ParseInt(r.PostFormValue("payment_id"), 10, 64)
	if err != nil || payID <= 0 {
		redirectFlash(w, r, "/loans", "err", "ID pembayaran tidak valid.")
		return
	}
	if err := db.DeleteLoanPayment(r.Context(), s.db, payID, s.now().In(s.loc)); err != nil {
		redirectDBError(w, r, "/loans", "hapus pembayaran pinjaman", err)
		return
	}
	redirectFlash(w, r, "/loans", "msg", "Pembayaran pinjaman berhasil dihapus.")
}
