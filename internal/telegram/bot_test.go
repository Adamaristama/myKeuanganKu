package telegram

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
)

const (
	dummyBotToken = "999999:DUMMY_TEST_BOT_TOKEN_SECRET"
	dummyUserID   = int64(100001)
	dummyChatID   = int64(-100999999)
	dummyThreadID = int64(42)
)

type sentMsg struct {
	ChatID          int64  `json:"chat_id"`
	MessageThreadID int64  `json:"message_thread_id"`
	Text            string `json:"text"`
}

func setupBotTest(t *testing.T, updatesJSON string) (*Bot, *sql.DB, *[]sentMsg, *[]string) {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("gagal load Asia/Jakarta: %v", err)
	}
	now := time.Date(2026, 12, 7, 14, 0, 0, 0, loc)

	conn, err := db.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatalf("db.Open gagal: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := context.Background()
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("db.Migrate gagal: %v", err)
	}
	seed, err := db.LoadSeedFile(filepath.Join("..", "..", "config", "seed.example.yaml"))
	if err != nil {
		t.Fatalf("LoadSeedFile gagal: %v", err)
	}
	if err := db.ApplySeed(ctx, conn, seed, now); err != nil {
		t.Fatalf("ApplySeed gagal: %v", err)
	}

	var (
		mu   sync.Mutex
		sent []sentMsg
		logs []string
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(updatesJSON))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var m sentMsg
			if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			mu.Lock()
			sent = append(sent, m)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	bot, err := NewBot(conn, Config{
		Token:         dummyBotToken,
		AllowedUserID: dummyUserID,
		ChatID:        dummyChatID,
		ThreadID:      dummyThreadID,
		Location:      loc,
		Aliases:       db.ExtractCategoryAliases(seed),
		BaseURL:       ts.URL,
		HTTPClient:    ts.Client(),
		PollTimeout:   1,
		Now:           func() time.Time { return now },
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewBot gagal: %v", err)
	}
	return bot, conn, &sent, &logs
}

func TestBot_DropReasonsAndNonMessageResilience(t *testing.T) {
	updates := `{
		"ok": true,
		"result": [
			{"update_id": 1, "edited_message": {"message_id": 10, "text": "edit"}},
			{"update_id": 2, "my_chat_member": {"chat": {"id": -100999999}}},
			{"update_id": 3, "message": {"message_id": 11, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "forum_topic_created": {"name": "Topik"}}},
			{"update_id": 4, "message": {"message_id": 12, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "migrate_to_chat_id": -100111}},
			{"update_id": 5, "message": {"message_id": 13, "message_thread_id": 99, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "Kopi - 25rb - Makan"}},
			{"update_id": 6, "message": {"message_id": 14, "message_thread_id": 42, "from": {"id": 777777}, "chat": {"id": -100999999}, "text": "Kopi - 25rb - Makan"}}
		]
	}`

	bot, conn, sent, logs := setupBotTest(t, updates)
	if err := bot.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce gagal: %v", err)
	}
	if len(*sent) != 0 {
		t.Fatalf("update terfilter tidak boleh dibalas, terkirim %d", len(*sent))
	}

	joined := strings.Join(*logs, "\n")
	for _, reason := range []string{"update bukan pesan", "bukan pesan teks", "salah topik", "salah user"} {
		if !strings.Contains(joined, "reason="+reason) {
			t.Errorf("log tidak memuat drop-reason %q; logs:\n%s", reason, joined)
		}
	}

	var txCount int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM transactions`).Scan(&txCount)
	if txCount != 0 {
		t.Fatalf("update terfilter tidak boleh menulis transaksi, dapat %d", txCount)
	}
}

func TestBot_CommandsAndTransactionsAndIdempotentBayar(t *testing.T) {
	updates := `{
		"ok": true,
		"result": [
			{"update_id": 10, "message": {"message_id": 1, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/bantuan"}},
			{"update_id": 11, "message": {"message_id": 2, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/bantuan@botuji"}},
			{"update_id": 12, "message": {"message_id": 3, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "Gaji - 9jt - Gaji - hari ini - BCA"}},
			{"update_id": 13, "message": {"message_id": 4, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "Kopi - 25rb - TidakAdaKategori"}},
			{"update_id": 14, "message": {"message_id": 5, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/bayar 1"}},
			{"update_id": 15, "message": {"message_id": 6, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/bayar@botuji 1"}},
			{"update_id": 16, "message": {"message_id": 7, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/rekap"}},
			{"update_id": 17, "message": {"message_id": 8, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/rekap@botuji"}},
			{"update_id": 18, "message": {"message_id": 9, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/perintah_asing"}}
		]
	}`

	bot, conn, sent, _ := setupBotTest(t, updates)

	// Siapkan 1 pengeluaran tetap (ID=1) untuk uji /bayar.
	var accID, catID int64
	_ = conn.QueryRow(`SELECT id FROM accounts WHERE name = 'BCA'`).Scan(&accID)
	_ = conn.QueryRow(`SELECT id FROM categories WHERE name = 'Langganan'`).Scan(&catID)
	if _, err := conn.Exec(
		`INSERT INTO recurring_expenses (id, name, amount, category_id, account_id, due_day, is_active, created_at, updated_at)
		 VALUES (1, 'WiFi Rumah', 300000, ?, ?, 5, 1, '2026-12-01T00:00:00+07:00', '2026-12-01T00:00:00+07:00')`,
		catID, accID,
	); err != nil {
		t.Fatalf("gagal insert recurring_expenses: %v", err)
	}

	if err := bot.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce gagal: %v", err)
	}

	if len(*sent) != 9 {
		t.Fatalf("harus ada 9 balasan, dapat %d", len(*sent))
	}
	for i, m := range *sent {
		if m.ChatID != dummyChatID || m.MessageThreadID != dummyThreadID {
			t.Errorf("balasan #%d dikirim ke chat=%d thread=%d, harap chat=%d thread=%d", i, m.ChatID, m.MessageThreadID, dummyChatID, dummyThreadID)
		}
	}

	if !strings.Contains((*sent)[0].Text, "Panduan Bot My Keuangan") || !strings.Contains((*sent)[1].Text, "Panduan Bot My Keuangan") {
		t.Errorf("/bantuan dan /bantuan@botuji tidak sesuai")
	}
	if !strings.Contains((*sent)[2].Text, "Tercatat (#") || !strings.Contains((*sent)[2].Text, "Rp9.000.000") {
		t.Errorf("balasan transaksi sah tidak sesuai: %s", (*sent)[2].Text)
	}
	if !strings.Contains((*sent)[3].Text, "Gagal mencatat") || !strings.Contains((*sent)[3].Text, "Format:") {
		t.Errorf("balasan transaksi gagal tidak sesuai: %s", (*sent)[3].Text)
	}
	if !strings.Contains((*sent)[4].Text, "Pembayaran pengeluaran tetap tercatat") {
		t.Errorf("/bayar pertama harus mencatat pembayaran: %s", (*sent)[4].Text)
	}
	if !strings.Contains((*sent)[5].Text, "sudah tercatat dibayar sebelumnya") {
		t.Errorf("/bayar kedua harus idempoten anti-dobel: %s", (*sent)[5].Text)
	}
	if !strings.Contains((*sent)[6].Text, "Total Pemasukan: Rp9.000.000") || !strings.Contains((*sent)[6].Text, "Total Pengeluaran: Rp300.000") || !strings.Contains((*sent)[6].Text, "Sisa Pendapatan: Rp8.700.000") {
		t.Errorf("/rekap tidak sesuai: %s", (*sent)[6].Text)
	}
	if (*sent)[6].Text != (*sent)[7].Text {
		t.Errorf("/rekap@botuji harus identik dengan /rekap")
	}
	if !strings.Contains((*sent)[8].Text, "/bantuan") {
		t.Errorf("perintah asing harus diarahkan ke /bantuan: %s", (*sent)[8].Text)
	}

	// Pastikan hanya ada 2 transaksi di DB (Gaji 9jt + WiFi 300rb; bukan transaksi gagal & bukan dobel /bayar).
	var txCount int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM transactions`).Scan(&txCount)
	if txCount != 2 {
		t.Fatalf("jumlah transaksi di DB harus 2, dapat %d", txCount)
	}
}

func TestBot_RedactsTokenInURLErrorAndLogs(t *testing.T) {
	conn, err := db.Open(filepath.Join(t.TempDir(), "redact.db"))
	if err != nil {
		t.Fatalf("db.Open gagal: %v", err)
	}
	defer conn.Close()

	// Tutup server segera agar http.Client mengembalikan *url.Error yang mengandung full URL + token.
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	var logs []string
	bot, err := NewBot(conn, Config{
		Token:         dummyBotToken,
		AllowedUserID: dummyUserID,
		ChatID:        dummyChatID,
		ThreadID:      dummyThreadID,
		BaseURL:       closedURL,
		PollTimeout:   1,
		Logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	})
	if err != nil {
		t.Fatalf("NewBot gagal: %v", err)
	}

	err = bot.PollOnce(context.Background())
	if err == nil {
		t.Fatal("seharusnya gagal menghubungi server tertutup")
	}
	if strings.Contains(err.Error(), dummyBotToken) {
		t.Fatalf("*url.Error membocorkan token bot: %s", err.Error())
	}

	bot.safeLog("simulasi log error dengan token https://api.telegram.org/bot%s/getUpdates", dummyBotToken)
	for _, line := range logs {
		if strings.Contains(line, dummyBotToken) {
			t.Fatalf("log membocorkan token bot: %s", line)
		}
	}
}

func TestBot_UndoAndHapusCommandsAndSecurity(t *testing.T) {
	updates := `{
		"ok": true,
		"result": [
			{"update_id": 100, "message": {"message_id": 1, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/undo"}},
			{"update_id": 101, "message": {"message_id": 2, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/undo ekstra"}},
			{"update_id": 102, "message": {"message_id": 3, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "Kopi A - 20rb - Makan"}},
			{"update_id": 103, "message": {"message_id": 4, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "Kopi B - 30rb - Makan"}},
			{"update_id": 104, "message": {"message_id": 5, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "Kopi C - 40rb - Makan"}},
			{"update_id": 105, "message": {"message_id": 6, "message_thread_id": 42, "from": {"id": 777777}, "chat": {"id": -100999999}, "text": "/undo"}},
			{"update_id": 106, "message": {"message_id": 7, "message_thread_id": 99, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/hapus 1"}},
			{"update_id": 107, "message": {"message_id": 8, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/undo@botuji"}},
			{"update_id": 108, "message": {"message_id": 9, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/hapus"}},
			{"update_id": 109, "message": {"message_id": 10, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/hapus abc"}},
			{"update_id": 110, "message": {"message_id": 11, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/hapus 0"}},
			{"update_id": 111, "message": {"message_id": 12, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/hapus 999"}},
			{"update_id": 112, "message": {"message_id": 13, "message_thread_id": 42, "from": {"id": 100001}, "chat": {"id": -100999999}, "text": "/hapus@botuji 1"}}
		]
	}`

	bot, conn, sent, logs := setupBotTest(t, updates)
	if err := bot.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce gagal: %v", err)
	}

	// 13 update - 2 terfilter (user salah & topik salah) = 11 balasan.
	if len(*sent) != 11 {
		t.Fatalf("harus 11 balasan, dapat %d", len(*sent))
	}

	if !strings.Contains((*sent)[0].Text, "Belum ada transaksi untuk dibatalkan.") {
		t.Errorf("/undo saat kosong salah: %s", (*sent)[0].Text)
	}
	if !strings.Contains((*sent)[1].Text, "Gunakan: /undo (tanpa argumen)") {
		t.Errorf("/undo dengan argumen salah: %s", (*sent)[1].Text)
	}
	// Index 2,3,4 = Kopi A (#1), Kopi B (#2), Kopi C (#3).
	// Index 5 = /undo@botuji -> harus hapus Kopi C (#3).
	if !strings.Contains((*sent)[5].Text, "Transaksi dihapus (#3)") || !strings.Contains((*sent)[5].Text, "Kopi C") || !strings.Contains((*sent)[5].Text, "Rp40.000") {
		t.Errorf("/undo@botuji harus menghapus Kopi C (#3): %s", (*sent)[5].Text)
	}
	// Index 6,7,8 = /hapus, /hapus abc, /hapus 0 -> format salah.
	for _, idx := range []int{6, 7, 8} {
		if !strings.Contains((*sent)[idx].Text, "Format perintah salah. Gunakan: /hapus <id>") {
			t.Errorf("balasan #%d harus format salah: %s", idx, (*sent)[idx].Text)
		}
	}
	// Index 9 = /hapus 999 -> tidak ditemukan.
	if !strings.Contains((*sent)[9].Text, "Transaksi dengan ID 999 tidak ditemukan.") {
		t.Errorf("/hapus 999 salah: %s", (*sent)[9].Text)
	}
	// Index 10 = /hapus@botuji 1 -> hapus Kopi A (#1), menyisakan Kopi B (#2).
	if !strings.Contains((*sent)[10].Text, "Transaksi dihapus (#1)") || !strings.Contains((*sent)[10].Text, "Kopi A") {
		t.Errorf("/hapus@botuji 1 salah: %s", (*sent)[10].Text)
	}

	// Pastikan tepat 1 transaksi tersisa yaitu Kopi B (#2).
	var remainID int64
	var remainName string
	if err := conn.QueryRow(`SELECT id, name FROM transactions`).Scan(&remainID, &remainName); err != nil {
		t.Fatalf("gagal baca sisa transaksi: %v", err)
	}
	if remainID != 2 || remainName != "Kopi B" {
		t.Fatalf("transaksi tersisa harus #2 Kopi B, dapat #%d %q", remainID, remainName)
	}

	joinedLogs := strings.Join(*logs, "\n")
	if !strings.Contains(joinedLogs, "reason=salah user") || !strings.Contains(joinedLogs, "reason=salah topik") {
		t.Errorf("drop-reason keamanan /undo & /hapus tidak tercatat: %s", joinedLogs)
	}
}
