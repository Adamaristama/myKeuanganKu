package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"golang.org/x/crypto/bcrypt"
)

var (
	tailscaleIPv4Prefix = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleIPv6Prefix = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

const redactedText = "[REDACTED]"

// Secret membungkus string sensitif agar tidak pernah tercetak di fmt/log.
type Secret string

// Value mengembalikan nilai rahasia asli untuk pemakaian internal yang sah.
func (s Secret) Value() string {
	return string(s)
}

func (Secret) String() string {
	return redactedText
}

func (Secret) GoString() string {
	return redactedText
}

func (Secret) MarshalText() ([]byte, error) {
	return []byte(redactedText), nil
}

// Config menyimpan konfigurasi aplikasi hasil pembacaan variabel lingkungan.
type Config struct {
	TelegramBotToken        Secret
	TelegramAllowedUserID   int64
	TelegramChatID          int64
	TelegramMessageThreadID int64
	DashboardPasswordHash   Secret
	TailscaleBindAddr       string
	DBPath                  string
	SeedConfigPath          string
	Location                *time.Location
}

// Load membaca konfigurasi dari environment OS dan memvalidasi field wajib.
func Load() (Config, error) {
	return LoadFrom(os.Getenv)
}

// LoadFrom membaca konfigurasi dari fungsi lookup (memudahkan unit test tanpa mutasi env global).
func LoadFrom(getenv func(string) string) (Config, error) {
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		return Config{}, fmt.Errorf("gagal memuat zona waktu Asia/Jakarta: %w", err)
	}

	var errs []error

	token := strings.TrimSpace(getenv("TELEGRAM_BOT_TOKEN"))
	if token == "" {
		errs = append(errs, errors.New("TELEGRAM_BOT_TOKEN wajib diisi"))
	}

	allowedUserID, err := parseRequiredInt64(getenv, "TELEGRAM_ALLOWED_USER_ID", func(v int64) bool { return v > 0 })
	if err != nil {
		errs = append(errs, err)
	}

	chatID, err := parseRequiredInt64(getenv, "TELEGRAM_CHAT_ID", func(v int64) bool { return v != 0 })
	if err != nil {
		errs = append(errs, err)
	}

	threadID, err := parseRequiredInt64(getenv, "TELEGRAM_MESSAGE_THREAD_ID", func(v int64) bool { return v > 0 })
	if err != nil {
		errs = append(errs, err)
	}

	passHash := strings.TrimSpace(getenv("DASHBOARD_PASSWORD_HASH"))
	if passHash == "" {
		errs = append(errs, errors.New("DASHBOARD_PASSWORD_HASH wajib diisi"))
	} else if cost, err := bcrypt.Cost([]byte(passHash)); err != nil || cost < bcrypt.DefaultCost {
		// Jangan bungkus err/nilai hash agar fragmen rahasia tidak bocor ke log.
		errs = append(errs, errors.New("DASHBOARD_PASSWORD_HASH bukan hash bcrypt yang valid (minimal cost 10)"))
	}

	bindAddr := strings.TrimSpace(getenv("TAILSCALE_BIND_ADDR"))
	if err := validateBindAddr(bindAddr); err != nil {
		errs = append(errs, err)
	}

	dbPath := strings.TrimSpace(getenv("DB_PATH"))
	if dbPath == "" {
		dbPath = "my-keuangan.db"
	}

	seedPath := strings.TrimSpace(getenv("SEED_CONFIG_PATH"))

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}

	return Config{
		TelegramBotToken:        Secret(token),
		TelegramAllowedUserID:   allowedUserID,
		TelegramChatID:          chatID,
		TelegramMessageThreadID: threadID,
		DashboardPasswordHash:   Secret(passHash),
		TailscaleBindAddr:       bindAddr,
		DBPath:                  dbPath,
		SeedConfigPath:          seedPath,
		Location:                loc,
	}, nil
}

func parseRequiredInt64(getenv func(string) string, name string, valid func(int64) bool) (int64, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return 0, fmt.Errorf("%s wajib diisi", name)
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || !valid(v) {
		return 0, fmt.Errorf("%s tidak valid", name)
	}
	return v, nil
}

func validateBindAddr(addr string) error {
	if addr == "" {
		return errors.New("TAILSCALE_BIND_ADDR wajib diisi")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || host == "" || portStr == "" {
		return errors.New("TAILSCALE_BIND_ADDR harus berformat host:port dengan host eksplisit")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("TAILSCALE_BIND_ADDR harus memakai port numerik 1-65535")
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return errors.New("TAILSCALE_BIND_ADDR harus berupa alamat IP Tailscale atau loopback")
	}
	if ip.IsLoopback() || tailscaleIPv4Prefix.Contains(ip) || tailscaleIPv6Prefix.Contains(ip) {
		return nil
	}
	return errors.New("TAILSCALE_BIND_ADDR hanya boleh bind ke loopback atau rentang Tailscale (100.64.0.0/10, fd7a:115c:a1e0::/48)")
}

// String menyensor seluruh field rahasia agar aman dipakai di log.
func (c Config) String() string {
	tz := ""
	if c.Location != nil {
		tz = c.Location.String()
	}
	return fmt.Sprintf(
		"Config{TelegramBotToken:%s TelegramAllowedUserID:%s TelegramChatID:%s TelegramMessageThreadID:%s DashboardPasswordHash:%s TailscaleBindAddr:%s DBPath:%q SeedConfigPath:%q Location:%q}",
		redactedText, redactedText, redactedText, redactedText, redactedText, redactedText,
		c.DBPath, c.SeedConfigPath, tz,
	)
}

// GoString menyensor seluruh field rahasia untuk format %#v.
func (c Config) GoString() string {
	return c.String()
}

// Redact mengganti seluruh nilai rahasia yang muncul pada teks (mis. pesan error/URL) dengan [REDACTED].
func (c Config) Redact(s string) string {
	if tok := c.TelegramBotToken.Value(); tok != "" {
		s = strings.ReplaceAll(s, tok, redactedText)
	}
	if hash := c.DashboardPasswordHash.Value(); hash != "" {
		s = strings.ReplaceAll(s, hash, redactedText)
	}
	return s
}
