package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"

	"my-keuangan/internal/config"
	"my-keuangan/internal/db"
	"my-keuangan/internal/reminder"
	"my-keuangan/internal/telegram"
	"my-keuangan/internal/web"
)

func main() {
	hashPass := flag.Bool("hash-password", false, "baca 1 baris kata sandi dari stdin lalu cetak hash bcrypt ke stdout")
	flag.Parse()

	if *hashPass {
		if flag.NArg() > 0 {
			log.Fatalf("--hash-password tidak menerima argumen CLI (masukkan kata sandi lewat stdin agar tidak tercatat di shell history)")
		}
		if err := hashPasswordFromReader(os.Stdin, os.Stdout); err != nil {
			log.Fatalf("gagal membuat hash kata sandi: %v", err)
		}
		return
	}

	if err := run(); err != nil {
		log.Fatalf("aplikasi berhenti: %v", err)
	}
}

func hashPasswordFromReader(r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("gagal membaca stdin: %w", err)
		}
		return errors.New("kata sandi tidak boleh kosong")
	}
	pass := strings.TrimRight(scanner.Text(), "\r\n")
	if pass == "" {
		return errors.New("kata sandi tidak boleh kosong")
	}
	if len(pass) > 72 {
		return errors.New("panjang kata sandi maksimal 72 byte untuk bcrypt")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(hash))
	return err
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("konfigurasi tidak valid: %w", err)
	}

	conn, err := db.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("gagal membuka database: %s", cfg.Redact(err.Error()))
	}
	defer func() { _ = conn.Close() }()

	if err := db.Migrate(context.Background(), conn); err != nil {
		return fmt.Errorf("gagal migrasi database: %s", cfg.Redact(err.Error()))
	}

	var aliases map[string][]db.CategoryAlias
	if cfg.SeedConfigPath != "" {
		seed, err := db.LoadSeedFile(cfg.SeedConfigPath)
		if err != nil {
			return fmt.Errorf("gagal memuat seed YAML: %s", cfg.Redact(err.Error()))
		}
		if err := db.ApplySeed(context.Background(), conn, seed, time.Now().In(cfg.Location)); err != nil {
			return fmt.Errorf("gagal menerapkan seed YAML: %s", cfg.Redact(err.Error()))
		}
		aliases = db.ExtractCategoryAliases(seed)
	}

	handler, err := web.NewServer(conn, cfg.DashboardPasswordHash.Value(), cfg.Location)
	if err != nil {
		return fmt.Errorf("gagal inisialisasi server web: %s", cfg.Redact(err.Error()))
	}

	bot, err := telegram.NewBot(conn, telegram.Config{
		Token:         cfg.TelegramBotToken.Value(),
		AllowedUserID: cfg.TelegramAllowedUserID,
		ChatID:        cfg.TelegramChatID,
		ThreadID:      cfg.TelegramMessageThreadID,
		Location:      cfg.Location,
		Aliases:       aliases,
	})
	if err != nil {
		return fmt.Errorf("gagal inisialisasi bot telegram: %s", cfg.Redact(err.Error()))
	}

	sched, err := reminder.NewScheduler(conn, bot, reminder.Config{
		Location: cfg.Location,
		Redact:   cfg.Redact,
	})
	if err != nil {
		return fmt.Errorf("gagal inisialisasi scheduler pengingat: %s", cfg.Redact(err.Error()))
	}

	httpServer := &http.Server{
		Addr:              cfg.TailscaleBindAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = bot.Run(ctx)
	}()
	go func() {
		defer wg.Done()
		sched.Run(ctx)
	}()

	errCh := make(chan error, 1)
	go func() {
		log.Printf("server dashboard siap (%s)", cfg.Location.String())
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil {
			runErr = fmt.Errorf("server web berhenti dengan error: %s", cfg.Redact(err.Error()))
		}
		stop()
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("error saat shutdown server: %s", cfg.Redact(err.Error()))
	}
	wg.Wait()
	return runErr
}
