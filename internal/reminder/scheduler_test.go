package reminder

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"my-keuangan/internal/db"
	"my-keuangan/internal/telegram"
)

const (
	dummyToken    = "888888:DUMMY_REMINDER_BOT_TOKEN"
	dummyUserID   = int64(100001)
	dummyChatID   = int64(-100999999)
	dummyThreadID = int64(42)
)

type capturedMessage struct {
	ChatID          int64                          `json:"chat_id"`
	MessageThreadID int64                          `json:"message_thread_id"`
	Text            string                         `json:"text"`
	ReplyMarkup     *telegram.InlineKeyboardMarkup `json:"reply_markup"`
}

type capturedAnswer struct {
	CallbackQueryID string `json:"callback_query_id"`
	Text            string `json:"text"`
}

type harness struct {
	conn     *sql.DB
	bot      *telegram.Bot
	sched    *Scheduler
	loc      *time.Location
	now      *time.Time
	mu       sync.Mutex
	messages []capturedMessage
	answers  []capturedAnswer
	edits    int
	logs     []string
}

func setupHarness(t *testing.T, initial time.Time) *harness {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("gagal load Asia/Jakarta: %v", err)
	}
	cur := initial.In(loc)

	conn, err := db.Open(filepath.Join(t.TempDir(), "reminder.db"))
	if err != nil {
		t.Fatalf("db.Open gagal: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := context.Background()
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("db.Migrate gagal: %v", err)
	}

	h := &harness{conn: conn, loc: loc, now: &cur}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var m capturedMessage
			_ = json.NewDecoder(r.Body).Decode(&m)
			h.mu.Lock()
			h.messages = append(h.messages, m)
			h.mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			var a capturedAnswer
			_ = json.NewDecoder(r.Body).Decode(&a)
			h.mu.Lock()
			h.answers = append(h.answers, a)
			h.mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/editMessageReplyMarkup"):
			h.mu.Lock()
			h.edits++
			h.mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	logFn := func(format string, args ...any) {
		h.mu.Lock()
		h.logs = append(h.logs, fmt.Sprintf(format, args...))
		h.mu.Unlock()
	}

	bot, err := telegram.NewBot(conn, telegram.Config{
		Token:         dummyToken,
		AllowedUserID: dummyUserID,
		ChatID:        dummyChatID,
		ThreadID:      dummyThreadID,
		Location:      loc,
		BaseURL:       ts.URL,
		HTTPClient:    ts.Client(),
		Now:           func() time.Time { return *h.now },
		Logf:          logFn,
	})
	if err != nil {
		t.Fatalf("NewBot gagal: %v", err)
	}

	sched, err := NewScheduler(conn, bot, Config{
		Location: loc,
		Now:      func() time.Time { return *h.now },
		Logf:     logFn,
	})
	if err != nil {
		t.Fatalf("NewScheduler gagal: %v", err)
	}

	h.bot = bot
	h.sched = sched
	return h
}

func (h *harness) txCount() int {
	var n int
	_ = h.conn.QueryRow(`SELECT COUNT(*) FROM transactions`).Scan(&n)
	return n
}

func (h *harness) resetMessages() {
	h.mu.Lock()
	h.messages = nil
	h.answers = nil
	h.mu.Unlock()
}

func (h *harness) makeCallback(updateID int64, userID, chatID, threadID int64, data string) telegram.Update {
	return telegram.Update{
		UpdateID: updateID,
		CallbackQuery: &telegram.CallbackQuery{
			ID:   fmt.Sprintf("cb-%d", updateID),
			From: &telegram.User{ID: userID},
			Message: &telegram.Message{
				MessageID:       100 + updateID,
				MessageThreadID: threadID,
				Chat:            &telegram.Chat{ID: chatID},
			},
			Data: data,
		},
	}
}

// TestScheduler_3RecurringExpensesAndCallbacks menjalankan ukuran uji wajib F4:
// 3 pengeluaran tetap termasuk tanggal 31 di Februari (non-kabisat & kabisat), konfirmasi [Sudah Dibayar], [Lewati Bulan Ini], dan [Tunda Besok].
func TestScheduler_3RecurringExpensesAndCallbacks(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Jakarta")
	h := setupHarness(t, time.Date(2026, 2, 5, 6, 59, 0, 0, loc))
	ctx := context.Background()

	accID, _ := db.CreateAccount(ctx, h.conn, "BCA", true, *h.now)
	catID, _ := db.CreateCategory(ctx, h.conn, "Langganan", "keluar", nil, "", *h.now)

	wifiID, _ := db.CreateRecurringExpense(ctx, h.conn, "WiFi", 300000, catID, accID, 5, true, *h.now)
	sewaID, _ := db.CreateRecurringExpense(ctx, h.conn, "Sewa Akhir Bulan", 1000000, catID, accID, 31, true, *h.now)
	hostID, _ := db.CreateRecurringExpense(ctx, h.conn, "Hosting", 150000, catID, accID, 10, true, *h.now)

	// --- #1 WiFi (tanggal 5) ---
	// Sebelum pukul 07:00 WIB tidak mengirim apa-apa.
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 0 {
		t.Fatalf("sebelum 07:00 harus 0 terkirim, dapat sent=%d err=%v", sent, err)
	}

	// Pukul 07:00 WIB -> 1 pengingat dengan 3 tombol inline, 0 transaksi dibuat di DB.
	*h.now = time.Date(2026, 2, 5, 7, 0, 0, 0, loc)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 1 {
		t.Fatalf("pukul 07:00 tgl 5 harus kirim 1 pengingat WiFi, dapat sent=%d err=%v", sent, err)
	}
	if h.txCount() != 0 {
		t.Fatalf("pengingat tidak boleh mencatat transaksi otomatis, txCount=%d", h.txCount())
	}
	if len(h.messages) != 1 || h.messages[0].ReplyMarkup == nil {
		t.Fatalf("pesan pengingat harus memiliki inline keyboard: %+v", h.messages)
	}
	// Pastikan tepat 3 tombol inline & ada cadangan /bayar.
	btnCount := 0
	for _, row := range h.messages[0].ReplyMarkup.InlineKeyboard {
		btnCount += len(row)
	}
	if btnCount != 3 || !strings.Contains(h.messages[0].Text, fmt.Sprintf("/bayar %d", wifiID)) {
		t.Fatalf("harus tepat 3 tombol inline + cadangan /bayar, btnCount=%d text=%s", btnCount, h.messages[0].Text)
	}

	// RunOnce ulang di hari sama -> anti-dobel (0 pengingat baru).
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 0 {
		t.Fatalf("RunOnce kedua harus anti-dobel (0), dapat %d", sent)
	}

	// Klik [Sudah Dibayar] -> tepat 1 transaksi dibuat, status paid, answerCallbackQuery & editMessageReplyMarkup terpanggil.
	h.bot.HandleUpdate(ctx, h.makeCallback(1, dummyUserID, dummyChatID, dummyThreadID, fmt.Sprintf("rec:paid:%d:2026-02", wifiID)))
	if h.txCount() != 1 {
		t.Fatalf("setelah [Sudah Dibayar] harus tepat 1 transaksi, dapat %d", h.txCount())
	}
	if len(h.answers) == 0 || h.edits == 0 {
		t.Fatalf("answerCallbackQuery dan editMessageReplyMarkup harus terpanggil: answers=%d edits=%d", len(h.answers), h.edits)
	}
	// Klik ulang [Sudah Dibayar] -> idempoten (tetap 1 transaksi).
	h.bot.HandleUpdate(ctx, h.makeCallback(2, dummyUserID, dummyChatID, dummyThreadID, fmt.Sprintf("rec:paid:%d:2026-02", wifiID)))
	if h.txCount() != 1 {
		t.Fatalf("klik ulang [Sudah Dibayar] tidak boleh dobel, dapat %d", h.txCount())
	}

	// --- #3 Hosting (tanggal 10) -> [Lewati Bulan Ini] ---
	h.resetMessages()
	*h.now = time.Date(2026, 2, 10, 7, 0, 0, 0, loc)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 1 {
		t.Fatalf("tgl 10 harus kirim 1 pengingat Hosting, dapat sent=%d err=%v", sent, err)
	}
	h.bot.HandleUpdate(ctx, h.makeCallback(3, dummyUserID, dummyChatID, dummyThreadID, fmt.Sprintf("rec:skip:%d:2026-02", hostID)))
	if h.txCount() != 1 {
		t.Fatalf("[Lewati Bulan Ini] tidak boleh membuat transaksi, txCount=%d", h.txCount())
	}
	// Hari berikutnya tidak diingatkan lagi.
	*h.now = time.Date(2026, 2, 11, 7, 0, 0, 0, loc)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 0 {
		t.Fatalf("setelah skipped tidak boleh diingatkan lagi, sent=%d", sent)
	}

	// --- #2 Sewa (due_day=31 di Februari non-kabisat 2026 -> 28 Feb) + [Tunda Besok] ---
	h.resetMessages()
	*h.now = time.Date(2026, 2, 27, 7, 0, 0, 0, loc)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 0 {
		t.Fatalf("27 Feb belum jatuh tempo untuk due_day=31, sent=%d", sent)
	}

	*h.now = time.Date(2026, 2, 28, 7, 0, 0, 0, loc)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 1 {
		t.Fatalf("28 Feb harus jatuh tempo untuk due_day=31 (non-kabisat), sent=%d err=%v", sent, err)
	}
	if !strings.Contains(h.messages[0].Text, "2026-02-28") {
		t.Errorf("teks pengingat harus menyebut 2026-02-28: %s", h.messages[0].Text)
	}
	if h.txCount() != 1 {
		t.Fatalf("sebelum konfirmasi Sewa tidak boleh ada transaksi baru, txCount=%d", h.txCount())
	}

	// Klik [Tunda Besok] -> status snoozed, next_remind_date = 2026-03-01, 0 transaksi baru.
	h.bot.HandleUpdate(ctx, h.makeCallback(4, dummyUserID, dummyChatID, dummyThreadID, fmt.Sprintf("rec:snooze:%d:2026-02", sewaID)))
	if h.txCount() != 1 {
		t.Fatalf("[Tunda Besok] tidak boleh membuat transaksi, txCount=%d", h.txCount())
	}
	// Hari sama tidak diingatkan lagi.
	*h.now = time.Date(2026, 2, 28, 8, 0, 0, 0, loc)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 0 {
		t.Fatalf("snoozed tidak boleh diingatkan ulang di hari sama, sent=%d", sent)
	}

	// Esok hari (1 Maret 07:00 WIB) -> diingatkan kembali untuk periode 2026-02!
	h.resetMessages()
	*h.now = time.Date(2026, 3, 1, 7, 0, 0, 0, loc)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 1 {
		t.Fatalf("esok hari 1 Maret 07:00 harus mengirim ulang pengingat snoozed, sent=%d err=%v", sent, err)
	}
	// Konfirmasi lewat perintah cadangan /bayar <id> lintas pergantian bulan -> harus melunasi 2026-02, bukan 2026-03.
	h.bot.HandleUpdate(ctx, telegram.Update{
		UpdateID: 5,
		Message: &telegram.Message{
			MessageID:       105,
			MessageThreadID: dummyThreadID,
			From:            &telegram.User{ID: dummyUserID},
			Chat:            &telegram.Chat{ID: dummyChatID},
			Text:            fmt.Sprintf("/bayar %d", sewaID),
		},
	})
	if h.txCount() != 2 {
		t.Fatalf("setelah konfirmasi /bayar Sewa harus 2 transaksi, dapat %d", h.txCount())
	}
	var febStatus string
	if err := h.conn.QueryRow(`SELECT status FROM recurring_occurrences WHERE recurring_expense_id = ? AND period_ym = '2026-02'`, sewaID).Scan(&febStatus); err != nil || febStatus != "paid" {
		t.Fatalf("periode 2026-02 harus berstatus paid, dapat %q (err=%v)", febStatus, err)
	}
	var marCount int
	_ = h.conn.QueryRow(`SELECT COUNT(*) FROM recurring_occurrences WHERE recurring_expense_id = ? AND period_ym = '2026-03'`, sewaID).Scan(&marCount)
	if marCount != 0 {
		t.Fatalf("periode 2026-03 tidak boleh ditandai paid secara prematur, dapat %d baris", marCount)
	}

	// Uji Februari kabisat (2028): 28 Feb belum jatuh tempo, 29 Feb jatuh tempo.
	h.resetMessages()
	*h.now = time.Date(2028, 2, 28, 7, 0, 0, 0, loc)
	// Tandai wifi & hosting 2028-02 sudah skipped agar fokus hanya pada sewa (due_day=31).
	_, _ = db.SkipRecurringForPeriod(ctx, h.conn, wifiID, "2028-02", *h.now)
	_, _ = db.SkipRecurringForPeriod(ctx, h.conn, hostID, "2028-02", *h.now)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 0 {
		t.Fatalf("28 Feb 2028 (kabisat) belum jatuh tempo due_day=31, sent=%d", sent)
	}
	*h.now = time.Date(2028, 2, 29, 7, 0, 0, 0, loc)
	if sent, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent != 1 {
		t.Fatalf("29 Feb 2028 (kabisat) harus jatuh tempo due_day=31, sent=%d err=%v", sent, err)
	}
	if !strings.Contains(h.messages[0].Text, "2028-02-29") {
		t.Errorf("teks pengingat kabisat harus menyebut 2028-02-29: %s", h.messages[0].Text)
	}
}

// TestScheduler_3LoansH1PartialAndPaid menjalankan ukuran uji wajib F4 untuk 3 pinjaman.
func TestScheduler_3LoansH1PartialAndPaid(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Jakarta")
	h := setupHarness(t, time.Date(2026, 12, 9, 7, 0, 0, 0, loc))
	ctx := context.Background()

	// Pinjaman #1: H-1 penagihan (due_date 2026-12-10), belum dibayar.
	loan1ID, _ := db.CreateLoan(ctx, h.conn, "Budi", "Darurat", 1000000, "2026-12-10", *h.now)
	// Pinjaman #2: H-1 penagihan, lunas sebagian (1.000.000 - 400.000 = 600.000).
	loan2ID, _ := db.CreateLoan(ctx, h.conn, "Citra", "Modal", 1000000, "2026-12-10", *h.now)
	if _, err := db.RecordLoanPayment(ctx, h.conn, loan2ID, 400000, "2026-12-05", "Cicilan 1", *h.now); err != nil {
		t.Fatalf("RecordLoanPayment loan2 gagal: %v", err)
	}
	// Pinjaman #3: Lunas penuh (status='paid'), meski due_date besok.
	loan3ID, _ := db.CreateLoan(ctx, h.conn, "Dedi", "Sudah Lunas", 500000, "2026-12-10", *h.now)
	if _, err := db.RecordLoanPayment(ctx, h.conn, loan3ID, 500000, "2026-12-06", "Lunas", *h.now); err != nil {
		t.Fatalf("RecordLoanPayment loan3 gagal: %v", err)
	}

	sent, err := h.sched.RunOnce(ctx, *h.now)
	if err != nil {
		t.Fatalf("RunOnce pinjaman gagal: %v", err)
	}
	if sent != 2 || len(h.messages) != 2 {
		t.Fatalf("harus kirim tepat 2 pengingat (Budi & Citra, bukan Dedi), dapat sent=%d msgs=%d", sent, len(h.messages))
	}

	// Semua pengingat dikirim ke chat+thread Adam (bukan ke peminjam).
	for i, m := range h.messages {
		if m.ChatID != dummyChatID || m.MessageThreadID != dummyThreadID {
			t.Errorf("pengingat #%d salah tujuan chat/thread", i)
		}
	}
	if !strings.Contains(h.messages[0].Text, "Budi") || !strings.Contains(h.messages[0].Text, "Sisa Pinjaman: Rp1.000.000") {
		t.Errorf("pengingat Budi tidak sesuai: %s", h.messages[0].Text)
	}
	if !strings.Contains(h.messages[1].Text, "Citra") || !strings.Contains(h.messages[1].Text, "Sudah Dibayar: Rp400.000") || !strings.Contains(h.messages[1].Text, "Sisa Pinjaman: Rp600.000") {
		t.Errorf("pengingat Citra (lunas sebagian) tidak sesuai: %s", h.messages[1].Text)
	}

	// RunOnce kedua di hari sama -> anti-dobel (0 pengingat baru).
	if sent2, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent2 != 0 {
		t.Fatalf("RunOnce kedua harus anti-dobel (0), dapat %d", sent2)
	}

	// Jika due_date pinjaman open diubah ke tanggal baru, h1_reminded_at di-reset agar H-1 baru diingatkan.
	if err := db.UpdateLoan(ctx, h.conn, loan1ID, "Budi", "Diperpanjang", 1000000, "2026-12-20", *h.now); err != nil {
		t.Fatalf("UpdateLoan gagal: %v", err)
	}
	*h.now = time.Date(2026, 12, 19, 7, 0, 0, 0, loc)
	if sent3, err := h.sched.RunOnce(ctx, *h.now); err != nil || sent3 != 1 {
		t.Fatalf("setelah due_date diubah, H-1 baru harus diingatkan (1), dapat %d", sent3)
	}
}

func TestCallbackQuery_SecurityAndMalformedData(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Jakarta")
	h := setupHarness(t, time.Date(2026, 12, 5, 7, 0, 0, 0, loc))
	ctx := context.Background()

	accID, _ := db.CreateAccount(ctx, h.conn, "BCA", true, *h.now)
	catID, _ := db.CreateCategory(ctx, h.conn, "Langganan", "keluar", nil, "", *h.now)
	recID, _ := db.CreateRecurringExpense(ctx, h.conn, "WiFi", 300000, catID, accID, 5, true, *h.now)

	// 1. User salah -> ditolak (reason=salah user), 0 transaksi.
	h.bot.HandleUpdate(ctx, h.makeCallback(10, 999999, dummyChatID, dummyThreadID, fmt.Sprintf("rec:paid:%d:2026-12", recID)))
	// 2. Topik salah & chat_id salah -> ditolak (reason=salah topik), 0 transaksi.
	h.bot.HandleUpdate(ctx, h.makeCallback(11, dummyUserID, dummyChatID, 999, fmt.Sprintf("rec:paid:%d:2026-12", recID)))
	h.bot.HandleUpdate(ctx, h.makeCallback(12, dummyUserID, -100111111, dummyThreadID, fmt.Sprintf("rec:paid:%d:2026-12", recID)))
	// 3. callback_data rusak -> ditolak aman, 0 transaksi.
	for i, bad := range []string{"", "rec:hapus:1:2026-12", "rec:paid:abc:2026-12", "rec:paid:1:2026-99", strings.Repeat("x", 80)} {
		h.bot.HandleUpdate(ctx, h.makeCallback(int64(20+i), dummyUserID, dummyChatID, dummyThreadID, bad))
	}

	if h.txCount() != 0 {
		t.Fatalf("callback tidak sah tidak boleh mencatat transaksi, txCount=%d", h.txCount())
	}
	joinedLogs := strings.Join(h.logs, "\n")
	if !strings.Contains(joinedLogs, "reason=salah user") || !strings.Contains(joinedLogs, "reason=salah topik") {
		t.Errorf("drop-reason callback_query tidak lengkap: %s", joinedLogs)
	}
	if strings.Contains(joinedLogs, dummyToken) {
		t.Errorf("log membocorkan token bot!")
	}
}

type flakySender struct {
	failRecID int64
	sentRecs  []int64
	sentLoans []int64
}

func (f *flakySender) SendRecurringReminder(_ context.Context, item db.DueRecurringReminder) error {
	if item.RecurringID == f.failRecID {
		return fmt.Errorf("simulasi gagal kirim")
	}
	f.sentRecs = append(f.sentRecs, item.RecurringID)
	return nil
}

func (f *flakySender) SendLoanH1Reminder(_ context.Context, loan db.LoanSummary) error {
	f.sentLoans = append(f.sentLoans, loan.ID)
	return nil
}

func TestScheduler_ErrorResiliencePerItem(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Jakarta")
	now := time.Date(2026, 12, 9, 7, 0, 0, 0, loc)
	conn, err := db.Open(filepath.Join(t.TempDir(), "resilience.db"))
	if err != nil {
		t.Fatalf("db.Open gagal: %v", err)
	}
	defer conn.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("db.Migrate gagal: %v", err)
	}

	accID, _ := db.CreateAccount(ctx, conn, "BCA", true, now)
	catID, _ := db.CreateCategory(ctx, conn, "Langganan", "keluar", nil, "", now)
	r1, _ := db.CreateRecurringExpense(ctx, conn, "Gagal Satu", 100000, catID, accID, 5, true, now)
	r2, _ := db.CreateRecurringExpense(ctx, conn, "Sukses Dua", 200000, catID, accID, 5, true, now)
	loanID, _ := db.CreateLoan(ctx, conn, "Eka", "", 500000, "2026-12-10", now)

	flaky := &flakySender{failRecID: r1}
	sched, err := NewScheduler(conn, flaky, Config{Location: loc, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatalf("NewScheduler gagal: %v", err)
	}

	sent, err := sched.RunOnce(ctx, now)
	if err != nil {
		t.Fatalf("RunOnce error: %v", err)
	}
	if sent != 2 || len(flaky.sentRecs) != 1 || flaky.sentRecs[0] != r2 || len(flaky.sentLoans) != 1 || flaky.sentLoans[0] != loanID {
		t.Fatalf("kegagalan 1 item tidak boleh menghalangi item lain: sent=%d recs=%v loans=%v", sent, flaky.sentRecs, flaky.sentLoans)
	}
	// Item yang gagal kirim tidak boleh ditandai reminded_at sehingga bisa dicoba ulang.
	var r1Count int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM recurring_occurrences WHERE recurring_expense_id = ?`, r1).Scan(&r1Count)
	if r1Count != 0 {
		t.Fatalf("item yang gagal kirim tidak boleh ditandai reminded_at, dapat %d baris", r1Count)
	}
}
