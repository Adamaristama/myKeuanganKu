package web

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"my-keuangan/internal/db"
)

func loginAndGetSession(t *testing.T, srv *Server, password string) (*http.Cookie, string) {
	t.Helper()
	form := url.Values{"password": {password}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login gagal: status=%d", rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c, srv.csrfToken(hashSessionToken(c.Value))
		}
	}
	t.Fatal("cookie sesi tidak ditemukan")
	return nil, ""
}

func postFormAuth(srv *Server, cookie *http.Cookie, target string, vals url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func getAuth(srv *Server, cookie *http.Cookie, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func approxEqual(a, b float64) bool {
	return math.Abs(a-b) < 0.01
}

// TestDashboard_30TransactionsExactVerification menjalankan ukuran uji wajib F3:
// dataset tetap tepat 30 transaksi dalam 1 bulan (3 akun, 5 kategori keluar, 3 kategori masuk, 3 tabungan_investasi).
func TestDashboard_30TransactionsExactVerification(t *testing.T) {
	const pass = "sandi-uji-f3-30tx"
	srv, _ := setupTestServer(t, pass)
	ctx := context.Background()
	now := srv.now()

	// 3 akun.
	tunaiID, err := db.CreateAccount(ctx, srv.db, "Tunai", true, now)
	if err != nil {
		t.Fatalf("buat Tunai: %v", err)
	}
	bcaID, err := db.CreateAccount(ctx, srv.db, "BCA", false, now)
	if err != nil {
		t.Fatalf("buat BCA: %v", err)
	}
	ewalletID, err := db.CreateAccount(ctx, srv.db, "E-Wallet", false, now)
	if err != nil {
		t.Fatalf("buat E-Wallet: %v", err)
	}

	intPtr := func(v int64) *int64 { return &v }

	// 3 kategori pemasukan.
	gajiID, _ := db.CreateCategory(ctx, srv.db, "Gaji", "masuk", nil, "#059669", now)
	usahaID, _ := db.CreateCategory(ctx, srv.db, "Usaha", "masuk", nil, "#0ea5e9", now)
	lainMasukID, _ := db.CreateCategory(ctx, srv.db, "Pemasukan Lainnya", "masuk", nil, "#14b8a6", now)

	// 5 kategori pengeluaran (Belanja tanpa budget untuk uji nullable).
	makanID, _ := db.CreateCategory(ctx, srv.db, "Makan", "keluar", intPtr(2000000), "#ef4444", now)
	transID, _ := db.CreateCategory(ctx, srv.db, "Transport", "keluar", intPtr(1000000), "#f59e0b", now)
	langgID, _ := db.CreateCategory(ctx, srv.db, "Langganan", "keluar", intPtr(1000000), "#8b5cf6", now)
	belanjaID, _ := db.CreateCategory(ctx, srv.db, "Belanja", "keluar", nil, "#ec4899", now)
	kesehID, _ := db.CreateCategory(ctx, srv.db, "Kesehatan", "keluar", intPtr(500000), "#10b981", now)

	// 2 kategori tabungan_investasi.
	tabID, _ := db.CreateCategory(ctx, srv.db, "Tabungan", "tabungan_investasi", intPtr(2000000), "#4f46e5", now)
	invID, _ := db.CreateCategory(ctx, srv.db, "Investasi", "tabungan_investasi", nil, "#6366f1", now)

	type txSpec struct {
		name   string
		amount int64
		catID  int64
		accID  int64
		day    int
	}
	dataset := []txSpec{
		// 6 Pemasukan = 12.000.000
		{"Gaji Pokok", 8000000, gajiID, bcaID, 1},
		{"Tunjangan", 1000000, gajiID, bcaID, 5},
		{"Proyek A", 1500000, usahaID, bcaID, 10},
		{"Jasa Cepat", 500000, usahaID, tunaiID, 12},
		{"Cashback", 600000, lainMasukID, ewalletID, 15},
		{"Jual Barang", 400000, lainMasukID, tunaiID, 18},

		// 21 Pengeluaran = 5.000.000
		// Makan (6 tx = 1.500.000: Tunai 750k, E-Wallet 750k)
		{"Makan 1", 300000, makanID, tunaiID, 2},
		{"Makan 2", 250000, makanID, tunaiID, 4},
		{"Makan 3", 200000, makanID, tunaiID, 6},
		{"Makan 4", 150000, makanID, ewalletID, 8},
		{"Makan 5", 400000, makanID, ewalletID, 11},
		{"Makan 6", 200000, makanID, ewalletID, 14},
		// Transport (4 tx = 800.000: E-Wallet 500k, Tunai 300k)
		{"Transport 1", 200000, transID, ewalletID, 3},
		{"Transport 2", 150000, transID, ewalletID, 7},
		{"Transport 3", 150000, transID, ewalletID, 13},
		{"Transport 4", 300000, transID, tunaiID, 16},
		// Langganan (4 tx = 1.000.000: BCA 1.000k)
		{"WiFi", 350000, langgID, bcaID, 5},
		{"Listrik", 250000, langgID, bcaID, 9},
		{"Cloud", 200000, langgID, bcaID, 17},
		{"Pulsa", 200000, langgID, bcaID, 19},
		// Belanja (4 tx = 1.200.000: BCA 700k, E-Wallet 500k)
		{"Belanja 1", 400000, belanjaID, bcaID, 10},
		{"Belanja 2", 300000, belanjaID, bcaID, 15},
		{"Belanja 3", 300000, belanjaID, ewalletID, 20},
		{"Belanja 4", 200000, belanjaID, ewalletID, 21},
		// Kesehatan (3 tx = 500.000: Tunai 500k)
		{"Apotek 1", 200000, kesehID, tunaiID, 12},
		{"Dokter", 150000, kesehID, tunaiID, 22},
		{"Vitamin", 150000, kesehID, tunaiID, 24},

		// 3 Tabungan & Investasi = 2.000.000
		{"Dana Darurat 1", 1000000, tabID, bcaID, 2},
		{"Dana Darurat 2", 500000, tabID, bcaID, 25},
		{"Reksadana", 500000, invID, bcaID, 26},
	}

	if len(dataset) != 30 {
		t.Fatalf("dataset wajib tepat 30 transaksi, ada %d", len(dataset))
	}
	for _, tx := range dataset {
		occ := time.Date(2026, time.December, tx.day, 10, 0, 0, 0, srv.loc)
		if _, err := db.CreateTransactionAutoDir(ctx, srv.db, tx.name, tx.amount, tx.catID, tx.accID, occ, now); err != nil {
			t.Fatalf("insert %s gagal: %v", tx.name, err)
		}
	}

	// Tambah 1 pinjaman open & 1 pengeluaran tetap tanggal 31 untuk komponen (g) & (h).
	if _, err := db.CreateLoan(ctx, srv.db, "Budi Dummy", "Pinjaman uji", 1000000, "2026-12-20", now); err != nil {
		t.Fatalf("buat loan: %v", err)
	}
	if _, err := db.CreateRecurringExpense(ctx, srv.db, "Tagihan Akhir Bulan", 300000, langgID, bcaID, 31, true, now); err != nil {
		t.Fatalf("buat recurring: %v", err)
	}

	// Verifikasi data analitik eksak terhadap hitungan manual.
	data, err := db.GetDashboardData(ctx, srv.db, 2026, time.December)
	if err != nil {
		t.Fatalf("GetDashboardData gagal: %v", err)
	}

	// (a) 4 Kartu Ringkasan.
	if data.Summary.TotalIn != 12000000 || data.Summary.TotalOut != 5000000 ||
		data.Summary.TotalSavings != 2000000 || data.Summary.Remaining != 5000000 {
		t.Fatalf("ringkasan 4 kartu tidak cocok: %+v", data.Summary)
	}

	// (c) Column chart per akun.
	wantAcc := map[string][2]int64{
		"Tunai":    {900000, 1550000},
		"BCA":      {10500000, 1700000},
		"E-Wallet": {600000, 1750000},
	}
	if len(data.AccountTotals) != 3 {
		t.Fatalf("harus 3 akun, dapat %d", len(data.AccountTotals))
	}
	for _, a := range data.AccountTotals {
		w, ok := wantAcc[a.AccountName]
		if !ok || a.TotalIn != w[0] || a.TotalOut != w[1] {
			t.Errorf("akun %s salah: got in=%d out=%d, want in=%d out=%d", a.AccountName, a.TotalIn, a.TotalOut, w[0], w[1])
		}
	}

	// (d) Pie chart pengeluaran per kategori.
	wantExp := map[string]struct {
		total int64
		pct   float64
	}{
		"Makan":     {1500000, 30.0},
		"Belanja":   {1200000, 24.0},
		"Langganan": {1000000, 20.0},
		"Transport": {800000, 16.0},
		"Kesehatan": {500000, 10.0},
	}
	if len(data.ExpenseByCategory) != 5 {
		t.Fatalf("harus 5 kategori pengeluaran, dapat %d", len(data.ExpenseByCategory))
	}
	for _, s := range data.ExpenseByCategory {
		w := wantExp[s.Name]
		if s.Total != w.total || !approxEqual(s.Percent, w.pct) {
			t.Errorf("pie keluar %s salah: got total=%d pct=%.2f, want total=%d pct=%.2f", s.Name, s.Total, s.Percent, w.total, w.pct)
		}
	}

	// (e) Pie chart pemasukan per kategori.
	wantInc := map[string]struct {
		total int64
		pct   float64
	}{
		"Gaji":              {9000000, 75.0},
		"Usaha":             {2000000, 16.6667},
		"Pemasukan Lainnya": {1000000, 8.3333},
	}
	if len(data.IncomeByCategory) != 3 {
		t.Fatalf("harus 3 kategori pemasukan, dapat %d", len(data.IncomeByCategory))
	}
	for _, s := range data.IncomeByCategory {
		w := wantInc[s.Name]
		if s.Total != w.total || !approxEqual(s.Percent, w.pct) {
			t.Errorf("pie masuk %s salah: got total=%d pct=%.2f, want total=%d pct=%.2f", s.Name, s.Total, s.Percent, w.total, w.pct)
		}
	}

	// (f) Tabel budget vs realisasi (verifikasi seluruh kategori ber-budget & tanpa budget).
	budgetMap := make(map[string]db.BudgetRow)
	for _, r := range data.BudgetRows {
		budgetMap[r.Name] = r
	}
	checkBudget := func(name string, wantBudget, wantActual, wantRem int64, wantPct float64) {
		t.Helper()
		row := budgetMap[name]
		if row.MonthlyBudget == nil || *row.MonthlyBudget != wantBudget || row.Actual != wantActual ||
			row.Remaining == nil || *row.Remaining != wantRem || row.Percent == nil || !approxEqual(*row.Percent, wantPct) {
			t.Errorf("baris budget %s salah: %+v", name, row)
		}
	}
	checkBudget("Makan", 2000000, 1500000, 500000, 75.0)
	checkBudget("Transport", 1000000, 800000, 200000, 80.0)
	checkBudget("Langganan", 1000000, 1000000, 0, 100.0)
	checkBudget("Kesehatan", 500000, 500000, 0, 100.0)
	checkBudget("Tabungan", 2000000, 1500000, 500000, 75.0)

	for _, noBudget := range []struct {
		name   string
		actual int64
	}{{"Belanja", 1200000}, {"Investasi", 500000}} {
		row := budgetMap[noBudget.name]
		if row.MonthlyBudget != nil || row.Remaining != nil || row.Percent != nil || row.Actual != noBudget.actual {
			t.Errorf("baris kategori tanpa budget (%s) salah: %+v", noBudget.name, row)
		}
	}

	// (b) Verifikasi deret harian (contoh hari 1: Gaji 8jt; hari 5: Tunjangan 1jt + WiFi 350rb; hari 26: Reksadana 500rb).
	if len(data.Daily) != 31 || data.Daily[0].In != 8000000 || data.Daily[4].In != 1000000 || data.Daily[4].Out != 350000 || data.Daily[25].Savings != 500000 {
		t.Errorf("deret harian tidak cocok: day1=%+v day5=%+v day26=%+v", data.Daily[0], data.Daily[4], data.Daily[25])
	}

	// Verifikasi HTML GET /?month=2026-12 memuat 8 komponen, <svg, CSP ketat, tanpa <script, tanpa http(s)://, tanpa style=.
	cookie, _ := loginAndGetSession(t, srv, pass)
	rec := getAuth(srv, cookie, "/?month=2026-12")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /?month=2026-12 status=%d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, mustCSP := range []string{"default-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, mustCSP) {
			t.Errorf("CSP kurang direktif %q: %s", mustCSP, csp)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP tidak boleh memuat unsafe-*: %s", csp)
	}

	body := rec.Body.String()
	for _, mustHave := range []string{
		"Total Pemasukan", "Rp12.000.000",
		"Total Pengeluaran", "Rp5.000.000",
		"Total Tabungan &amp; Investasi", "Rp2.000.000",
		"Sisa Pendapatan",
		"Transaksi Harian per Arah",
		"Pemasukan vs Pengeluaran per Akun",
		"Pengeluaran per Kategori",
		"Pemasukan per Kategori",
		"Budget vs Realisasi per Kategori",
		"Pinjaman Belum Lunas", "Budi Dummy",
		"Pengeluaran Tetap Jatuh Tempo", "Tagihan Akhir Bulan",
		"<svg",
	} {
		if !strings.Contains(body, mustHave) {
			t.Errorf("HTML dashboard tidak memuat %q", mustHave)
		}
	}
	for _, forbidden := range []string{"<script", "http://", "https://", `style="`, `style='`} {
		if strings.Contains(strings.ToLower(body), forbidden) {
			t.Errorf("HTML dashboard dilarang memuat %q", forbidden)
		}
	}

	// Verifikasi aturan tanggal 31 pada bulan pendek: Feb 2026 (28), Feb 2028 kabisat (29), April 2026 (30).
	if db.EffectiveDueDay(2026, time.February, 31) != 28 ||
		db.EffectiveDueDay(2028, time.February, 31) != 29 ||
		db.EffectiveDueDay(2026, time.April, 31) != 30 {
		t.Errorf("EffectiveDueDay untuk tanggal 31 salah")
	}
	recFeb := getAuth(srv, cookie, "/?month=2026-02")
	if recFeb.Code != http.StatusOK || !strings.Contains(recFeb.Body.String(), "2026-02-28") {
		t.Errorf("jatuh tempo tanggal 31 di Februari 2026 harus tampil 2026-02-28")
	}
}

func TestWeb_CRUDAllEntitiesAuthAndCSRF(t *testing.T) {
	const pass = "sandi-uji-crud"
	srv, _ := setupTestServer(t, pass)

	// 1. Proteksi auth semua halaman kelola.
	for _, path := range []string{"/", "/transactions", "/accounts", "/categories", "/recurring", "/loans"} {
		rec := getAuth(srv, nil, path)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("GET %s tanpa login harus redirect /login, dapat %d", path, rec.Code)
		}
	}

	cookie, csrf := loginAndGetSession(t, srv, pass)

	// 2. Proteksi CSRF & Auth pada seluruh 21 route POST mutasi.
	allMutatingPosts := []string{
		"/logout",
		"/transactions/create", "/transactions/update", "/transactions/delete",
		"/accounts/create", "/accounts/update", "/accounts/default", "/accounts/delete",
		"/categories/create", "/categories/update", "/categories/delete",
		"/recurring/create", "/recurring/update", "/recurring/delete",
		"/loans/create", "/loans/update", "/loans/delete", "/loans/pay", "/loans/payment/delete",
	}
	for _, ep := range allMutatingPosts {
		if rec := postFormAuth(srv, nil, ep, url.Values{}); rec.Code != http.StatusSeeOther {
			t.Errorf("POST %s tanpa sesi harus 303, dapat %d", ep, rec.Code)
		}
		if rec := postFormAuth(srv, cookie, ep, url.Values{"csrf_token": {"token-palsu"}}); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s dengan CSRF salah harus 403, dapat %d", ep, rec.Code)
		}
	}

	// 3. CRUD Akun: tambah 2 akun, ganti nama, ganti default, hapus.
	rec := postFormAuth(srv, cookie, "/accounts/create", url.Values{"csrf_token": {csrf}, "name": {"Tunai"}, "is_default": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create Tunai gagal: %d", rec.Code)
	}
	rec = postFormAuth(srv, cookie, "/accounts/create", url.Values{"csrf_token": {csrf}, "name": {"BCA"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create BCA gagal: %d", rec.Code)
	}
	accs, _ := db.ListAccounts(context.Background(), srv.db)
	if len(accs) != 2 {
		t.Fatalf("harus 2 akun, dapat %d", len(accs))
	}
	tunaiID, bcaID := accs[0].ID, accs[1].ID
	postFormAuth(srv, cookie, "/accounts/update", url.Values{"csrf_token": {csrf}, "id": {strconv.FormatInt(bcaID, 10)}, "name": {"Bank BCA"}})
	postFormAuth(srv, cookie, "/accounts/default", url.Values{"csrf_token": {csrf}, "id": {strconv.FormatInt(bcaID, 10)}})
	accs, _ = db.ListAccounts(context.Background(), srv.db)
	if !accs[0].IsDefault || accs[0].Name != "Bank BCA" {
		t.Fatalf("set default & update nama gagal: %+v", accs)
	}

	// 4. CRUD Kategori + validasi warna hex ketat.
	rec = postFormAuth(srv, cookie, "/categories/create", url.Values{
		"csrf_token": {csrf}, "name": {"BadColor"}, "direction": {"keluar"}, "color": {"red"},
	})
	if !strings.Contains(rec.Header().Get("Location"), "err=") {
		t.Errorf("warna bukan hex harus ditolak: loc=%s", rec.Header().Get("Location"))
	}
	postFormAuth(srv, cookie, "/categories/create", url.Values{
		"csrf_token": {csrf}, "name": {"Makan"}, "direction": {"keluar"}, "monthly_budget": {"1000000"}, "color": {"#ef4444"},
	})
	postFormAuth(srv, cookie, "/categories/create", url.Values{
		"csrf_token": {csrf}, "name": {"Gaji"}, "direction": {"masuk"}, "color": {"#059669"},
	})
	cats, _ := db.ListCategoryDetails(context.Background(), srv.db)
	if len(cats) != 2 {
		t.Fatalf("harus 2 kategori valid, dapat %d", len(cats))
	}
	var makanID, gajiID int64
	for _, c := range cats {
		if c.Name == "Makan" {
			makanID = c.ID
		} else if c.Name == "Gaji" {
			gajiID = c.ID
		}
	}

	// 5. CRUD Transaksi + filter + edit sinkron arah + tolak hapus akun terpakai + hapus transaksi.
	postFormAuth(srv, cookie, "/transactions/create", url.Values{
		"csrf_token": {csrf}, "name": {"Nasi"}, "amount": {"25000"},
		"category_id": {strconv.FormatInt(makanID, 10)}, "account_id": {strconv.FormatInt(tunaiID, 10)}, "date": {"2026-12-07"},
	})
	rec = postFormAuth(srv, cookie, "/accounts/delete", url.Values{"csrf_token": {csrf}, "id": {strconv.FormatInt(tunaiID, 10)}})
	if !strings.Contains(rec.Header().Get("Location"), "err=") {
		t.Errorf("hapus akun yang masih dipakai transaksi harus ditolak")
	}

	txs, _ := db.ListTransactions(context.Background(), srv.db, db.TransactionFilter{Month: "2026-12", CategoryID: makanID, AccountID: tunaiID})
	if len(txs) != 1 || txs[0].Direction != "keluar" {
		t.Fatalf("filter transaksi gagal: %+v", txs)
	}
	// Ubah kategori ke Gaji (masuk) -> direction harus otomatis berubah ke masuk.
	postFormAuth(srv, cookie, "/transactions/update", url.Values{
		"csrf_token": {csrf}, "id": {strconv.FormatInt(txs[0].ID, 10)}, "name": {"Bonus"}, "amount": {"50000"},
		"category_id": {strconv.FormatInt(gajiID, 10)}, "account_id": {strconv.FormatInt(bcaID, 10)}, "date": {"2026-12-07"},
	})
	txs, _ = db.ListTransactions(context.Background(), srv.db, db.TransactionFilter{Month: "2026-12"})
	if len(txs) != 1 || txs[0].Direction != "masuk" || txs[0].Amount != 50000 {
		t.Fatalf("update transaksi gagal sinkron arah: %+v", txs)
	}
	postFormAuth(srv, cookie, "/transactions/delete", url.Values{"csrf_token": {csrf}, "id": {strconv.FormatInt(txs[0].ID, 10)}})
	// Sekarang Tunai bebas dihapus.
	rec = postFormAuth(srv, cookie, "/accounts/delete", url.Values{"csrf_token": {csrf}, "id": {strconv.FormatInt(tunaiID, 10)}})
	if !strings.Contains(rec.Header().Get("Location"), "msg=") {
		t.Errorf("hapus akun tidak terpakai harus berhasil: %s", rec.Header().Get("Location"))
	}

	// 6. CRUD Pengeluaran Tetap.
	postFormAuth(srv, cookie, "/recurring/create", url.Values{
		"csrf_token": {csrf}, "name": {"WiFi"}, "amount": {"300000"},
		"category_id": {strconv.FormatInt(makanID, 10)}, "account_id": {strconv.FormatInt(bcaID, 10)}, "due_day": {"31"}, "is_active": {"1"},
	})
	recs, _ := db.ListRecurringExpenses(context.Background(), srv.db)
	if len(recs) != 1 {
		t.Fatalf("create recurring gagal")
	}
	postFormAuth(srv, cookie, "/recurring/update", url.Values{
		"csrf_token": {csrf}, "id": {strconv.FormatInt(recs[0].ID, 10)}, "name": {"WiFi Baru"}, "amount": {"350000"},
		"category_id": {strconv.FormatInt(makanID, 10)}, "account_id": {strconv.FormatInt(bcaID, 10)}, "due_day": {"15"}, "is_active": {"1"},
	})
	postFormAuth(srv, cookie, "/recurring/delete", url.Values{"csrf_token": {csrf}, "id": {strconv.FormatInt(recs[0].ID, 10)}})
	recs, _ = db.ListRecurringExpenses(context.Background(), srv.db)
	if len(recs) != 0 {
		t.Fatalf("delete recurring gagal")
	}

	// 7. CRUD Pinjaman & Pembayaran (parsial -> tolak lebih -> lunas otomatis -> hapus bayar buka kembali -> hapus pinjaman).
	postFormAuth(srv, cookie, "/loans/create", url.Values{
		"csrf_token": {csrf}, "borrower_name": {"Andi"}, "principal_amount": {"1000000"}, "due_date": {"2026-12-30"}, "note": {"Uji"},
	})
	loans, _ := db.ListLoans(context.Background(), srv.db)
	if len(loans) != 1 || loans[0].Remaining != 1000000 || loans[0].Status != "open" {
		t.Fatalf("create loan gagal: %+v", loans)
	}
	loanIDStr := strconv.FormatInt(loans[0].ID, 10)

	// Bayar parsial 400k.
	postFormAuth(srv, cookie, "/loans/pay", url.Values{"csrf_token": {csrf}, "loan_id": {loanIDStr}, "amount": {"400000"}, "paid_at": {"2026-12-07"}})
	loans, _ = db.ListLoans(context.Background(), srv.db)
	if loans[0].Remaining != 600000 || loans[0].Status != "open" {
		t.Fatalf("bayar parsial salah: %+v", loans[0])
	}
	// Tolak bayar melebihi sisa (700k > 600k).
	rec = postFormAuth(srv, cookie, "/loans/pay", url.Values{"csrf_token": {csrf}, "loan_id": {loanIDStr}, "amount": {"700000"}, "paid_at": {"2026-12-07"}})
	if !strings.Contains(rec.Header().Get("Location"), "err=") {
		t.Errorf("pembayaran melebihi sisa harus ditolak")
	}
	// Bayar pelunasan 600k -> otomatis status='paid'.
	postFormAuth(srv, cookie, "/loans/pay", url.Values{"csrf_token": {csrf}, "loan_id": {loanIDStr}, "amount": {"600000"}, "paid_at": {"2026-12-08"}})
	loans, _ = db.ListLoans(context.Background(), srv.db)
	if loans[0].Remaining != 0 || loans[0].Status != "paid" {
		t.Fatalf("pelunasan otomatis gagal: %+v", loans[0])
	}
	// Hapus pembayaran terakhir -> status kembali 'open'.
	pays, _ := db.ListLoanPayments(context.Background(), srv.db)
	postFormAuth(srv, cookie, "/loans/payment/delete", url.Values{"csrf_token": {csrf}, "payment_id": {strconv.FormatInt(pays[loans[0].ID][0].ID, 10)}})
	loans, _ = db.ListLoans(context.Background(), srv.db)
	if loans[0].Status != "open" || loans[0].Remaining <= 0 {
		t.Fatalf("hapus pembayaran harus membuka kembali status open: %+v", loans[0])
	}
	postFormAuth(srv, cookie, "/loans/delete", url.Values{"csrf_token": {csrf}, "id": {loanIDStr}})
	loans, _ = db.ListLoans(context.Background(), srv.db)
	if len(loans) != 0 {
		t.Fatalf("delete loan gagal")
	}

	// 8. Uji integritas tambahan: tolak hapus akun default, tolak recurring berarah bukan keluar,
	// tolak ubah arah kategori dipakai recurring, UpdateCategory sinkron arah transaksi & budget 0/NULL,
	// serta UpdateLoan principal < totalPaid (tolak) & == totalPaid (lunas otomatis).
	rec = postFormAuth(srv, cookie, "/accounts/delete", url.Values{"csrf_token": {csrf}, "id": {strconv.FormatInt(bcaID, 10)}})
	if !strings.Contains(rec.Header().Get("Location"), "err=") {
		t.Errorf("hapus akun default harus ditolak")
	}

	rec = postFormAuth(srv, cookie, "/recurring/create", url.Values{
		"csrf_token": {csrf}, "name": {"SalahArah"}, "amount": {"100000"},
		"category_id": {strconv.FormatInt(gajiID, 10)}, "account_id": {strconv.FormatInt(bcaID, 10)}, "due_day": {"5"}, "is_active": {"1"},
	})
	if !strings.Contains(rec.Header().Get("Location"), "err=") {
		t.Errorf("pengeluaran tetap dengan kategori masuk harus ditolak")
	}

	postFormAuth(srv, cookie, "/recurring/create", url.Values{
		"csrf_token": {csrf}, "name": {"Listrik"}, "amount": {"200000"},
		"category_id": {strconv.FormatInt(makanID, 10)}, "account_id": {strconv.FormatInt(bcaID, 10)}, "due_day": {"5"}, "is_active": {"1"},
	})
	rec = postFormAuth(srv, cookie, "/categories/update", url.Values{
		"csrf_token": {csrf}, "id": {strconv.FormatInt(makanID, 10)}, "name": {"Makan"}, "direction": {"masuk"},
	})
	if !strings.Contains(rec.Header().Get("Location"), "err=") {
		t.Errorf("ubah arah kategori yang masih dipakai pengeluaran tetap harus ditolak")
	}
	rec = postFormAuth(srv, cookie, "/categories/delete", url.Values{"csrf_token": {csrf}, "id": {strconv.FormatInt(makanID, 10)}})
	if !strings.Contains(rec.Header().Get("Location"), "err=") {
		t.Errorf("hapus kategori yang masih dipakai pengeluaran tetap harus ditolak")
	}

	// UpdateCategory sinkronkan arah transaksi & budget 0 aman dari divide-by-zero + bisa dikosongkan ke NULL.
	postFormAuth(srv, cookie, "/transactions/create", url.Values{
		"csrf_token": {csrf}, "name": {"TesSinkron"}, "amount": {"100000"},
		"category_id": {strconv.FormatInt(gajiID, 10)}, "account_id": {strconv.FormatInt(bcaID, 10)}, "date": {"2026-12-07"},
	})
	postFormAuth(srv, cookie, "/categories/update", url.Values{
		"csrf_token": {csrf}, "id": {strconv.FormatInt(gajiID, 10)}, "name": {"Gaji"}, "direction": {"tabungan_investasi"}, "monthly_budget": {"0"},
	})
	txs, _ = db.ListTransactions(context.Background(), srv.db, db.TransactionFilter{Month: "2026-12", CategoryID: gajiID})
	if len(txs) != 1 || txs[0].Direction != "tabungan_investasi" {
		t.Fatalf("UpdateCategory harus menyinkronkan direction transaksi: %+v", txs)
	}
	dashData, err := db.GetDashboardData(context.Background(), srv.db, 2026, time.December)
	if err != nil {
		t.Fatalf("GetDashboardData dengan budget 0 gagal: %v", err)
	}
	for _, r := range dashData.BudgetRows {
		if r.CategoryID == gajiID && (r.MonthlyBudget == nil || *r.MonthlyBudget != 0 || r.Percent != nil) {
			t.Errorf("budget 0 harus aman tanpa divide-by-zero (Percent=nil): %+v", r)
		}
	}
	postFormAuth(srv, cookie, "/categories/update", url.Values{
		"csrf_token": {csrf}, "id": {strconv.FormatInt(gajiID, 10)}, "name": {"Gaji"}, "direction": {"masuk"}, "monthly_budget": {""},
	})
	catsAfter, _ := db.ListCategoryDetails(context.Background(), srv.db)
	for _, c := range catsAfter {
		if c.ID == gajiID && c.MonthlyBudget != nil {
			t.Errorf("kosongkan monthly_budget saat update harus menjadi NULL")
		}
	}

	// UpdateLoan: principal < totalPaid ditolak; principal == totalPaid otomatis jadi paid.
	postFormAuth(srv, cookie, "/loans/create", url.Values{
		"csrf_token": {csrf}, "borrower_name": {"Citra"}, "principal_amount": {"500000"}, "due_date": {"2026-12-25"},
	})
	loans, _ = db.ListLoans(context.Background(), srv.db)
	cidStr := strconv.FormatInt(loans[0].ID, 10)
	postFormAuth(srv, cookie, "/loans/pay", url.Values{"csrf_token": {csrf}, "loan_id": {cidStr}, "amount": {"300000"}, "paid_at": {"2026-12-07"}})
	rec = postFormAuth(srv, cookie, "/loans/update", url.Values{
		"csrf_token": {csrf}, "id": {cidStr}, "borrower_name": {"Citra"}, "principal_amount": {"200000"}, "due_date": {"2026-12-25"},
	})
	if !strings.Contains(rec.Header().Get("Location"), "err=") {
		t.Errorf("UpdateLoan dengan principal < totalPaid harus ditolak")
	}
	postFormAuth(srv, cookie, "/loans/update", url.Values{
		"csrf_token": {csrf}, "id": {cidStr}, "borrower_name": {"Citra"}, "principal_amount": {"300000"}, "due_date": {"2026-12-25"},
	})
	loans, _ = db.ListLoans(context.Background(), srv.db)
	if loans[0].Status != "paid" || loans[0].Remaining != 0 {
		t.Errorf("UpdateLoan dengan principal == totalPaid harus otomatis paid: %+v", loans[0])
	}

	// 9. Pastikan error DB internal (mis. duplikat constraint SQLite) tidak membocorkan detail mentah ke banner ?err=.
	rec = postFormAuth(srv, cookie, "/accounts/create", url.Values{"csrf_token": {csrf}, "name": {"Bank BCA"}})
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "err=Terjadi+kesalahan+saat+memproses+data.") || strings.Contains(strings.ToLower(loc), "constraint") || strings.Contains(strings.ToLower(loc), "sqlite") {
		t.Errorf("error DB internal harus disamarkan ke pesan baku aman, dapat: %s", loc)
	}
}
