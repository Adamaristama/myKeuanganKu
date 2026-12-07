package telegram

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"my-keuangan/internal/db"
	"my-keuangan/internal/parser"
)

const (
	defaultBaseURL     = "https://api.telegram.org"
	defaultPollTimeout = 30
	maxAPIResponseSize = 4 << 20 // 4 MiB
)

// Config menyimpan konfigurasi bot Telegram long-polling.
type Config struct {
	Token         string
	AllowedUserID int64
	ChatID        int64
	ThreadID      int64
	Location      *time.Location
	Aliases       map[string][]db.CategoryAlias
	BaseURL       string
	HTTPClient    *http.Client
	PollTimeout   int
	Now           func() time.Time
	Logf          func(format string, args ...any)
}

// Bot menjalankan long-polling Telegram, filter ketat kanal/user, perintah v1, dan pencatatan transaksi.
type Bot struct {
	db            *sql.DB
	token         string
	allowedUserID int64
	chatID        int64
	threadID      int64
	loc           *time.Location
	aliases       map[string][]db.CategoryAlias
	baseURL       string
	client        *http.Client
	pollTimeout   int
	now           func() time.Time
	logf          func(format string, args ...any)
	// shortcut: offset is kept in memory (no dedicated state table in schema §3); restart mid-batch may replay unacknowledged text updates.
	offset int64
}

type getUpdatesResponse struct {
	OK          bool     `json:"ok"`
	Result      []Update `json:"result"`
	Description string   `json:"description"`
}

type apiResponse struct {
	OK          bool   `json:"ok"`
	Description string `json:"description"`
}

type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message"`
	CallbackQuery *CallbackQuery `json:"callback_query"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    *User    `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

type Message struct {
	MessageID       int64  `json:"message_id"`
	MessageThreadID int64  `json:"message_thread_id"`
	From            *User  `json:"from"`
	Chat            *Chat  `json:"chat"`
	Text            string `json:"text"`
}

type User struct {
	ID int64 `json:"id"`
}

type Chat struct {
	ID int64 `json:"id"`
}

type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

type sendMessageRequest struct {
	ChatID          int64                 `json:"chat_id"`
	MessageThreadID int64                 `json:"message_thread_id"`
	Text            string                `json:"text"`
	ReplyMarkup     *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
}

type answerCallbackRequest struct {
	CallbackQueryID string `json:"callback_query_id"`
	Text            string `json:"text,omitempty"`
}

type editReplyMarkupRequest struct {
	ChatID      int64                `json:"chat_id"`
	MessageID   int64                `json:"message_id"`
	ReplyMarkup InlineKeyboardMarkup `json:"reply_markup"`
}

// NewBot membangun klien bot Telegram long-polling berbasis net/http.
func NewBot(conn *sql.DB, cfg Config) (*Bot, error) {
	if conn == nil {
		return nil, errors.New("koneksi database bot wajib diisi")
	}
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("token bot Telegram wajib diisi")
	}
	if cfg.AllowedUserID <= 0 || cfg.ChatID == 0 || cfg.ThreadID <= 0 {
		return nil, errors.New("filter TELEGRAM_ALLOWED_USER_ID, TELEGRAM_CHAT_ID, dan TELEGRAM_MESSAGE_THREAD_ID wajib valid")
	}
	loc := cfg.Location
	if loc == nil {
		loc = time.UTC
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	pollTimeout := cfg.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = defaultPollTimeout
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: time.Duration(pollTimeout+15) * time.Second}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().In(loc) }
	}
	logFn := cfg.Logf
	if logFn == nil {
		logFn = log.Printf
	}

	return &Bot{
		db:            conn,
		token:         cfg.Token,
		allowedUserID: cfg.AllowedUserID,
		chatID:        cfg.ChatID,
		threadID:      cfg.ThreadID,
		loc:           loc,
		aliases:       cfg.Aliases,
		baseURL:       baseURL,
		client:        client,
		pollTimeout:   pollTimeout,
		now:           nowFn,
		logf:          logFn,
	}, nil
}

// Run menjalankan loop long-polling hingga ctx dibatalkan.
func (b *Bot) Run(ctx context.Context) error {
	b.safeLog("bot telegram long-polling mulai berjalan")
	for {
		if ctx.Err() != nil {
			return nil
		}
		if err := b.PollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			b.safeLog("telegram poll error: %v", b.redactError(err))
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// PollOnce mengambil satu batch update via getUpdates lalu memprosesnya secara berurutan.
func (b *Bot) PollOnce(ctx context.Context) error {
	updates, err := b.getUpdates(ctx)
	if err != nil {
		return err
	}
	for _, u := range updates {
		if u.UpdateID >= b.offset {
			b.offset = u.UpdateID + 1
		}
		b.HandleUpdate(ctx, u)
	}
	return nil
}

// HandleUpdate memfilter dan memproses satu update Telegram dengan drop-reason log eksplisit.
func (b *Bot) HandleUpdate(ctx context.Context, u Update) {
	defer func() {
		if r := recover(); r != nil {
			b.safeLog("telegram panic recovered update_id=%d: %v", u.UpdateID, r)
		}
	}()
	if u.CallbackQuery != nil {
		b.handleCallbackQuery(ctx, u.UpdateID, u.CallbackQuery)
		return
	}
	if u.Message == nil {
		b.safeLog("telegram drop update_id=%d reason=update bukan pesan", u.UpdateID)
		return
	}
	msg := u.Message
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		b.safeLog("telegram drop update_id=%d reason=bukan pesan teks", u.UpdateID)
		return
	}
	if msg.Chat == nil || msg.Chat.ID != b.chatID || msg.MessageThreadID != b.threadID {
		b.safeLog("telegram drop update_id=%d reason=salah topik", u.UpdateID)
		return
	}
	if msg.From == nil || msg.From.ID != b.allowedUserID {
		b.safeLog("telegram drop update_id=%d reason=salah user", u.UpdateID)
		return
	}

	reply := b.processText(ctx, text)
	if err := b.sendMessage(ctx, msg.Chat.ID, msg.MessageThreadID, reply, nil); err != nil {
		b.safeLog("telegram sendMessage error: %v", b.redactError(err))
	}
}

// SendRecurringReminder mengirim pengingat pengeluaran tetap dengan 3 tombol inline ke topik target.
func (b *Bot) SendRecurringReminder(ctx context.Context, item db.DueRecurringReminder) error {
	text := fmt.Sprintf(
		"Pengingat Pengeluaran Tetap (#%d)\nNama: %s\nNominal: %s\nKategori: %s\nAkun: %s\nPeriode: %s (Jatuh tempo: %s)\n\nKonfirmasi dengan tombol di bawah atau kirim /bayar %d",
		item.RecurringID,
		item.Name,
		parser.FormatRupiah(item.Amount),
		item.CategoryName,
		item.AccountName,
		item.PeriodYM,
		item.DueDate,
		item.RecurringID,
	)
	markup := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineKeyboardButton{
			{
				{Text: "Sudah Dibayar", CallbackData: fmt.Sprintf("rec:paid:%d:%s", item.RecurringID, item.PeriodYM)},
			},
			{
				{Text: "Lewati Bulan Ini", CallbackData: fmt.Sprintf("rec:skip:%d:%s", item.RecurringID, item.PeriodYM)},
				{Text: "Tunda Besok", CallbackData: fmt.Sprintf("rec:snooze:%d:%s", item.RecurringID, item.PeriodYM)},
			},
		},
	}
	return b.sendMessage(ctx, b.chatID, b.threadID, text, markup)
}

// SendLoanH1Reminder mengirim pengingat pinjaman H-1 kepada pemilik di topik target (bukan ke peminjam).
func (b *Bot) SendLoanH1Reminder(ctx context.Context, loan db.LoanSummary) error {
	text := fmt.Sprintf(
		"Pengingat Penagihan Pinjaman (H-1)\nPeminjam: %s\nNominal Pinjaman: %s\nSudah Dibayar: %s\nSisa Pinjaman: %s\nTanggal Penagihan: %s",
		loan.BorrowerName,
		parser.FormatRupiah(loan.PrincipalAmount),
		parser.FormatRupiah(loan.TotalPaid),
		parser.FormatRupiah(loan.Remaining),
		loan.DueDate,
	)
	if loan.Note != "" {
		text += "\nCatatan: " + loan.Note
	}
	return b.sendMessage(ctx, b.chatID, b.threadID, text, nil)
}

func (b *Bot) handleCallbackQuery(ctx context.Context, updateID int64, cq *CallbackQuery) {
	if cq.Message == nil || cq.Message.Chat == nil || cq.Message.Chat.ID != b.chatID || cq.Message.MessageThreadID != b.threadID {
		b.safeLog("telegram drop update_id=%d reason=salah topik", updateID)
		return
	}
	if cq.From == nil || cq.From.ID != b.allowedUserID {
		b.safeLog("telegram drop update_id=%d reason=salah user", updateID)
		return
	}

	action, recID, periodYM, ok := parseRecurringCallbackData(cq.Data)
	if !ok {
		if err := b.answerCallbackQuery(ctx, cq.ID, "Data tombol tidak valid."); err != nil {
			b.safeLog("telegram answerCallbackQuery error: %v", b.redactError(err))
		}
		return
	}

	now := b.now().In(b.loc)
	var toast, reply string
	clearButtons := false

	switch action {
	case "paid":
		res, err := db.ConfirmRecurringPaymentForPeriod(ctx, b.db, recID, periodYM, now)
		if errors.Is(err, db.ErrNotFound) {
			toast = "Pengeluaran tetap tidak ditemukan."
		} else if err != nil {
			b.safeLog("telegram callback paid error: %v", b.redactError(err))
			toast = "Gagal mencatat pembayaran."
		} else if res.AlreadyPaid {
			toast = "Sudah tercatat dibayar sebelumnya."
			clearButtons = true
			if res.TransactionID > 0 {
				reply = fmt.Sprintf("Pengeluaran tetap %q (%s) periode %s sudah tercatat dibayar sebelumnya (transaksi #%d).", res.RecurringName, parser.FormatRupiah(res.Amount), res.PeriodYM, res.TransactionID)
			} else {
				reply = fmt.Sprintf("Pengeluaran tetap %q (%s) periode %s sudah berstatus dibayar sebelumnya.", res.RecurringName, parser.FormatRupiah(res.Amount), res.PeriodYM)
			}
		} else {
			toast = "Pembayaran tercatat."
			clearButtons = true
			reply = fmt.Sprintf(
				"Pembayaran pengeluaran tetap tercatat (#%d)\nNama: %s\nNominal: %s\nPeriode: %s\nKategori: %s\nAkun: %s",
				res.TransactionID, res.RecurringName, parser.FormatRupiah(res.Amount), res.PeriodYM, res.CategoryName, res.AccountName,
			)
		}

	case "skip":
		name, err := db.SkipRecurringForPeriod(ctx, b.db, recID, periodYM, now)
		if errors.Is(err, db.ErrNotFound) {
			toast = "Pengeluaran tetap tidak ditemukan."
		} else if errors.Is(err, db.ErrAlreadyResolved) {
			toast = "Periode ini sudah dibayar."
			clearButtons = true
		} else if err != nil {
			b.safeLog("telegram callback skip error: %v", b.redactError(err))
			toast = "Gagal melewati pengeluaran tetap."
		} else {
			toast = "Dilewati untuk periode ini."
			clearButtons = true
			reply = fmt.Sprintf("Pengeluaran tetap %q untuk periode %s dilewati (tidak dicatat sebagai transaksi).", name, periodYM)
		}

	case "snooze":
		nextDate := now.AddDate(0, 0, 1).Format("2006-01-02")
		name, err := db.SnoozeRecurringForPeriod(ctx, b.db, recID, periodYM, nextDate, now)
		if errors.Is(err, db.ErrNotFound) {
			toast = "Pengeluaran tetap tidak ditemukan."
		} else if errors.Is(err, db.ErrAlreadyResolved) {
			toast = "Periode ini sudah diselesaikan."
			clearButtons = true
		} else if err != nil {
			b.safeLog("telegram callback snooze error: %v", b.redactError(err))
			toast = "Gagal menunda pengingat."
		} else {
			toast = "Ditunda hingga besok."
			clearButtons = true
			reply = fmt.Sprintf("Pengingat %q periode %s ditunda ke %s pukul 07.00 WIB.", name, periodYM, nextDate)
		}
	}

	if err := b.answerCallbackQuery(ctx, cq.ID, toast); err != nil {
		b.safeLog("telegram answerCallbackQuery error: %v", b.redactError(err))
	}
	if clearButtons && cq.Message.MessageID > 0 {
		if err := b.clearInlineKeyboard(ctx, cq.Message.Chat.ID, cq.Message.MessageID); err != nil {
			b.safeLog("telegram editMessageReplyMarkup error: %v", b.redactError(err))
		}
	}
	if reply != "" {
		if err := b.sendMessage(ctx, cq.Message.Chat.ID, cq.Message.MessageThreadID, reply, nil); err != nil {
			b.safeLog("telegram sendMessage callback reply error: %v", b.redactError(err))
		}
	}
}

func parseRecurringCallbackData(data string) (action string, recID int64, periodYM string, ok bool) {
	if len(data) == 0 || len(data) > 64 {
		return "", 0, "", false
	}
	parts := strings.Split(data, ":")
	if len(parts) != 4 || parts[0] != "rec" {
		return "", 0, "", false
	}
	switch parts[1] {
	case "paid", "skip", "snooze":
		action = parts[1]
	default:
		return "", 0, "", false
	}
	id, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || id <= 0 {
		return "", 0, "", false
	}
	if _, err := time.Parse("2006-01", parts[3]); err != nil {
		return "", 0, "", false
	}
	return action, id, parts[3], true
}

func (b *Bot) processText(ctx context.Context, text string) string {
	if strings.HasPrefix(text, "/") {
		return b.handleCommand(ctx, text)
	}
	return b.handleTransaction(ctx, text)
}

func (b *Bot) handleCommand(ctx context.Context, text string) string {
	parts := strings.Fields(text)
	cmdToken := strings.ToLower(parts[0])
	if at := strings.IndexByte(cmdToken, '@'); at >= 0 {
		cmdToken = cmdToken[:at]
	}

	switch cmdToken {
	case "/bantuan":
		return "Panduan Bot My Keuangan\n\n" +
			parser.FormatGuide + "\n\n" +
			"Perintah tersedia:\n" +
			"• /bantuan — panduan format & perintah\n" +
			"• /rekap — ringkasan keuangan bulan berjalan\n" +
			"• /bayar <id> — konfirmasi pembayaran pengeluaran tetap\n" +
			"• /undo — batalkan/hapus transaksi terakhir\n" +
			"• /hapus <id> — hapus transaksi berdasarkan ID"

	case "/rekap":
		now := b.now().In(b.loc)
		sum, err := db.GetMonthlySummary(ctx, b.db, now.Year(), now.Month())
		if err != nil {
			b.safeLog("telegram /rekap error: %v", b.redactError(err))
			return "Gagal mengambil rekap bulan berjalan."
		}
		return fmt.Sprintf(
			"Rekap %s\nTotal Pemasukan: %s\nTotal Pengeluaran: %s\nTotal Tabungan & Investasi: %s\nSisa Pendapatan: %s",
			sum.PeriodYM,
			parser.FormatRupiah(sum.TotalIn),
			parser.FormatRupiah(sum.TotalOut),
			parser.FormatRupiah(sum.TotalSavings),
			parser.FormatRupiah(sum.Remaining),
		)

	case "/bayar":
		if len(parts) != 2 {
			return "Format perintah salah. Gunakan: /bayar <id>"
		}
		recID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || recID <= 0 {
			return "ID pengeluaran tetap harus berupa angka bulat positif. Contoh: /bayar 1"
		}
		now := b.now().In(b.loc)
		res, err := db.ConfirmRecurringPayment(ctx, b.db, recID, now)
		if errors.Is(err, db.ErrNotFound) {
			return fmt.Sprintf("Pengeluaran tetap dengan ID %d tidak ditemukan atau tidak aktif.", recID)
		}
		if err != nil {
			b.safeLog("telegram /bayar error: %v", b.redactError(err))
			return "Gagal memproses konfirmasi pembayaran."
		}
		if res.AlreadyPaid {
			if res.TransactionID > 0 {
				return fmt.Sprintf(
					"Pengeluaran tetap %q (%s) untuk periode %s sudah tercatat dibayar sebelumnya (transaksi #%d).",
					res.RecurringName, parser.FormatRupiah(res.Amount), res.PeriodYM, res.TransactionID,
				)
			}
			return fmt.Sprintf(
				"Pengeluaran tetap %q (%s) untuk periode %s sudah berstatus dibayar sebelumnya.",
				res.RecurringName, parser.FormatRupiah(res.Amount), res.PeriodYM,
			)
		}
		return fmt.Sprintf(
			"Pembayaran pengeluaran tetap tercatat (#%d)\nNama: %s\nNominal: %s\nPeriode: %s\nKategori: %s\nAkun: %s",
			res.TransactionID, res.RecurringName, parser.FormatRupiah(res.Amount), res.PeriodYM, res.CategoryName, res.AccountName,
		)

	case "/undo":
		if len(parts) != 1 {
			return "Gunakan: /undo (tanpa argumen)"
		}
		row, err := db.DeleteLatestTransaction(ctx, b.db)
		if errors.Is(err, db.ErrNotFound) {
			return "Belum ada transaksi untuk dibatalkan."
		}
		if err != nil {
			b.safeLog("telegram /undo error: %v", b.redactError(err))
			return "Gagal membatalkan transaksi terakhir."
		}
		return formatDeletedTransactionReply(row)

	case "/hapus":
		if len(parts) != 2 {
			return "Format perintah salah. Gunakan: /hapus <id>"
		}
		txID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || txID <= 0 {
			return "Format perintah salah. Gunakan: /hapus <id>"
		}
		row, err := db.DeleteTransactionWithDetail(ctx, b.db, txID)
		if errors.Is(err, db.ErrNotFound) {
			return fmt.Sprintf("Transaksi dengan ID %d tidak ditemukan.", txID)
		}
		if err != nil {
			b.safeLog("telegram /hapus error: %v", b.redactError(err))
			return "Gagal menghapus transaksi."
		}
		return formatDeletedTransactionReply(row)

	default:
		return "Perintah tidak dikenali. Ketik /bantuan untuk melihat daftar perintah dan format pencatatan."
	}
}

func formatDeletedTransactionReply(row db.TransactionRow) string {
	dateStr := row.OccurredAt
	if t, err := time.Parse(time.RFC3339, row.OccurredAt); err == nil {
		dateStr = t.Format("02/01/2006")
	} else if len(dateStr) >= 10 {
		dateStr = dateStr[:10]
	}
	return fmt.Sprintf(
		"Transaksi dihapus (#%d)\nNama: %s\nNominal: %s\nArah: %s\nKategori: %s\nTanggal: %s\nAkun: %s",
		row.ID,
		row.Name,
		parser.FormatRupiah(row.Amount),
		row.Direction,
		row.CategoryName,
		dateStr,
		row.AccountName,
	)
}

func (b *Bot) handleTransaction(ctx context.Context, text string) string {
	cats, err := db.ListCategories(ctx, b.db)
	if err != nil {
		b.safeLog("telegram list categories error: %v", b.redactError(err))
		return "Gagal memuat daftar kategori."
	}
	accs, err := db.ListAccounts(ctx, b.db)
	if err != nil {
		b.safeLog("telegram list accounts error: %v", b.redactError(err))
		return "Gagal memuat daftar akun."
	}

	now := b.now().In(b.loc)
	res, err := parser.Parse(text, now, cats, accs, b.aliases)
	if err != nil {
		return err.Error()
	}

	txID, err := db.InsertTransaction(ctx, b.db, db.TransactionInput{
		Name:       res.Name,
		Amount:     res.Amount,
		Direction:  res.Direction,
		CategoryID: res.CategoryID,
		AccountID:  res.AccountID,
		OccurredAt: res.OccurredAt,
	}, now)
	if err != nil {
		b.safeLog("telegram insert transaction error: %v", b.redactError(err))
		return "Gagal menyimpan transaksi ke database."
	}
	return parser.FormatSuccessReply(txID, res)
}

func (b *Bot) getUpdates(ctx context.Context) ([]Update, error) {
	endpoint := fmt.Sprintf("%s/bot%s/getUpdates?offset=%d&timeout=%d", b.baseURL, b.token, b.offset, b.pollTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, b.redactError(err)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, b.redactError(err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseSize))
	if err != nil {
		return nil, b.redactError(err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, b.redactError(fmt.Errorf("telegram getUpdates status %d", resp.StatusCode))
	}

	var parsed getUpdatesResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, b.redactError(fmt.Errorf("gagal decode getUpdates: %w", err))
	}
	if !parsed.OK {
		return nil, b.redactError(fmt.Errorf("telegram getUpdates gagal: %s", parsed.Description))
	}
	return parsed.Result, nil
}

func (b *Bot) sendMessage(ctx context.Context, chatID, threadID int64, text string, markup *InlineKeyboardMarkup) error {
	return b.postAPI(ctx, "sendMessage", sendMessageRequest{
		ChatID:          chatID,
		MessageThreadID: threadID,
		Text:            text,
		ReplyMarkup:     markup,
	})
}

func (b *Bot) answerCallbackQuery(ctx context.Context, callbackID, text string) error {
	return b.postAPI(ctx, "answerCallbackQuery", answerCallbackRequest{
		CallbackQueryID: callbackID,
		Text:            text,
	})
}

func (b *Bot) clearInlineKeyboard(ctx context.Context, chatID, messageID int64) error {
	return b.postAPI(ctx, "editMessageReplyMarkup", editReplyMarkupRequest{
		ChatID:      chatID,
		MessageID:   messageID,
		ReplyMarkup: InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{}},
	})
}

func (b *Bot) postAPI(ctx context.Context, method string, bodyObj any) error {
	payload, err := json.Marshal(bodyObj)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/bot%s/%s", b.baseURL, b.token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return b.redactError(err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.client.Do(req)
	if err != nil {
		return b.redactError(err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseSize))
	if err != nil {
		return b.redactError(err)
	}
	if resp.StatusCode != http.StatusOK {
		return b.redactError(fmt.Errorf("telegram %s status %d", method, resp.StatusCode))
	}

	var parsed apiResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return b.redactError(fmt.Errorf("gagal decode %s: %w", method, err))
	}
	if !parsed.OK {
		return b.redactError(fmt.Errorf("telegram %s gagal: %s", method, parsed.Description))
	}
	return nil
}

// redactString menyensor token mentah dan bentuk URL-encoded-nya dari teks/error/log.
func (b *Bot) redactString(s string) string {
	if b.token == "" {
		return s
	}
	s = strings.ReplaceAll(s, b.token, "[REDACTED]")
	if enc := url.QueryEscape(b.token); enc != "" && enc != b.token {
		s = strings.ReplaceAll(s, enc, "[REDACTED]")
	}
	return s
}

func (b *Bot) redactError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(b.redactString(err.Error()))
}

func (b *Bot) safeLog(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	b.logf("%s", b.redactString(msg))
}
