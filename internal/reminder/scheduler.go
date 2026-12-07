package reminder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"my-keuangan/internal/db"
)

const reminderStartHour = 7

// Sender mengirim notifikasi pengingat ke kanal Telegram target.
type Sender interface {
	SendRecurringReminder(ctx context.Context, item db.DueRecurringReminder) error
	SendLoanH1Reminder(ctx context.Context, loan db.LoanSummary) error
}

// Config menyimpan konfigurasi penjadwal pengingat harian pukul 07.00 Asia/Jakarta.
type Config struct {
	Location *time.Location
	Now      func() time.Time
	Logf     func(format string, args ...any)
	Redact   func(string) string
	Interval time.Duration
}

// Scheduler menjalankan pengecekan & pengiriman pengingat pengeluaran tetap serta pinjaman H-1.
type Scheduler struct {
	db       *sql.DB
	sender   Sender
	loc      *time.Location
	now      func() time.Time
	logf     func(format string, args ...any)
	redact   func(string) string
	interval time.Duration
}

// NewScheduler membangun penjadwal pengingat harian.
func NewScheduler(conn *sql.DB, sender Sender, cfg Config) (*Scheduler, error) {
	if conn == nil {
		return nil, errors.New("koneksi database scheduler wajib diisi")
	}
	if sender == nil {
		return nil, errors.New("sender pengingat wajib diisi")
	}
	loc := cfg.Location
	if loc == nil {
		loc = time.UTC
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().In(loc) }
	}
	logFn := cfg.Logf
	if logFn == nil {
		logFn = log.Printf
	}
	redactFn := cfg.Redact
	if redactFn == nil {
		redactFn = func(s string) string { return s }
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = time.Minute
	}
	return &Scheduler{
		db:       conn,
		sender:   sender,
		loc:      loc,
		now:      nowFn,
		logf:     logFn,
		redact:   redactFn,
		interval: interval,
	}, nil
}

// Run menjalankan loop penjadwal hingga ctx dibatalkan.
func (s *Scheduler) Run(ctx context.Context) {
	s.safeLog("scheduler pengingat harian aktif (07:00 %s)", s.loc.String())
	s.runOnceSafe(ctx)

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runOnceSafe(ctx)
		}
	}
}

func (s *Scheduler) runOnceSafe(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			s.safeLog("scheduler panic recovered: %v", r)
		}
	}()
	if _, err := s.RunOnce(ctx, s.now()); err != nil && ctx.Err() == nil {
		s.safeLog("scheduler RunOnce error: %v", err)
	}
}

// RunOnce memproses pengingat harian bila waktu lokal >= pukul 07:00.
// Mengembalikan jumlah pesan pengingat yang berhasil dikirim.
func (s *Scheduler) RunOnce(ctx context.Context, now time.Time) (int, error) {
	now = now.In(s.loc)
	if now.Hour() < reminderStartHour {
		return 0, nil
	}

	sent := 0

	dueRec, err := db.ListDueRecurringReminders(ctx, s.db, now)
	if err != nil {
		return 0, err
	}
	for _, item := range dueRec {
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		if err := s.sender.SendRecurringReminder(ctx, item); err != nil {
			s.safeLog("gagal kirim pengingat pengeluaran tetap #%d: %v", item.RecurringID, err)
			continue
		}
		if err := db.MarkRecurringReminded(ctx, s.db, item.RecurringID, item.PeriodYM, now); err != nil {
			s.safeLog("gagal menandai pengingat pengeluaran tetap #%d: %v", item.RecurringID, err)
			continue
		}
		sent++
	}

	dueLoans, err := db.ListDueLoanH1Reminders(ctx, s.db, now)
	if err != nil {
		return sent, err
	}
	for _, loan := range dueLoans {
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		if err := s.sender.SendLoanH1Reminder(ctx, loan); err != nil {
			s.safeLog("gagal kirim pengingat pinjaman H-1 #%d: %v", loan.ID, err)
			continue
		}
		if err := db.MarkLoanH1Reminded(ctx, s.db, loan.ID, now); err != nil {
			s.safeLog("gagal menandai pengingat pinjaman H-1 #%d: %v", loan.ID, err)
			continue
		}
		sent++
	}

	return sent, nil
}

func (s *Scheduler) safeLog(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.logf("%s", s.redact(msg))
}
