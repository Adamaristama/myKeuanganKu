package config

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func dummyValidEnv(t *testing.T) (map[string]string, string, string) {
	t.Helper()
	hashBytes, err := bcrypt.GenerateFromPassword([]byte("dummy-pass-123"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("gagal buat dummy bcrypt hash: %v", err)
	}
	dummyToken := "000000:DUMMY_SYNTHETIC_TOKEN_SECRET"
	dummyHash := string(hashBytes)
	env := map[string]string{
		"TELEGRAM_BOT_TOKEN":         dummyToken,
		"TELEGRAM_ALLOWED_USER_ID":   "100001",
		"TELEGRAM_CHAT_ID":           "-100999999",
		"TELEGRAM_MESSAGE_THREAD_ID": "42",
		"DASHBOARD_PASSWORD_HASH":    dummyHash,
		"TAILSCALE_BIND_ADDR":        "127.0.0.1:8080",
		"DB_PATH":                    "/tmp/test-dummy.db",
		"SEED_CONFIG_PATH":           "config/seed.example.yaml",
	}
	return env, dummyToken, dummyHash
}

func mapLookup(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadFrom_ValidAndTimezone(t *testing.T) {
	env, token, hash := dummyValidEnv(t)

	cfg, err := LoadFrom(mapLookup(env))
	if err != nil {
		t.Fatalf("LoadFrom gagal untuk env valid: %v", err)
	}
	if cfg.TelegramBotToken.Value() != token {
		t.Fatalf("token tidak sesuai")
	}
	if cfg.DashboardPasswordHash.Value() != hash {
		t.Fatalf("password hash tidak sesuai")
	}
	if cfg.Location == nil || cfg.Location.String() != "Asia/Jakarta" {
		t.Fatalf("lokasi waktu harus Asia/Jakarta, dapat: %v", cfg.Location)
	}
	if cfg.DBPath != "/tmp/test-dummy.db" {
		t.Fatalf("DBPath tidak sesuai: %q", cfg.DBPath)
	}
}

func TestLoadFrom_RedactionInStringGoStringAndErrors(t *testing.T) {
	env, token, hash := dummyValidEnv(t)
	cfg, err := LoadFrom(mapLookup(env))
	if err != nil {
		t.Fatalf("LoadFrom gagal: %v", err)
	}

	outputs := []string{
		cfg.String(),
		cfg.GoString(),
		fmt.Sprintf("%v", cfg),
		fmt.Sprintf("%+v", cfg),
		fmt.Sprintf("%#v", cfg),
		fmt.Sprintf("%s", cfg.TelegramBotToken),
		fmt.Sprintf("%#v", cfg.TelegramBotToken),
		fmt.Sprintf("%s", cfg.DashboardPasswordHash),
		fmt.Sprintf("%#v", cfg.DashboardPasswordHash),
	}
	for _, out := range outputs {
		for _, secret := range []string{token, hash, "100001", "-100999999", "127.0.0.1:8080"} {
			if strings.Contains(out, secret) {
				t.Errorf("output membocorkan nilai sensitif %q dalam %q", secret, out)
			}
		}
	}

	rawErr := fmt.Sprintf("Post https://api.telegram.org/bot%s/getUpdates: dial tcp; hash=%s", token, hash)
	redacted := cfg.Redact(rawErr)
	if strings.Contains(redacted, token) || strings.Contains(redacted, hash) {
		t.Errorf("Redact gagal menyensor rahasia: %q", redacted)
	}
}

func TestLoadFrom_ValidationErrorsDoNotLeakValues(t *testing.T) {
	badHash := "not-a-valid-bcrypt-secret-value-xyz"
	env := map[string]string{
		"TELEGRAM_BOT_TOKEN":         "",
		"TELEGRAM_ALLOWED_USER_ID":   "bukan-angka-rahasia",
		"TELEGRAM_CHAT_ID":           "0",
		"TELEGRAM_MESSAGE_THREAD_ID": "-5",
		"DASHBOARD_PASSWORD_HASH":    badHash,
		"TAILSCALE_BIND_ADDR":        "0.0.0.0:8080",
	}

	_, err := LoadFrom(mapLookup(env))
	if err == nil {
		t.Fatal("seharusnya gagal validasi")
	}
	msg := err.Error()
	for _, leaked := range []string{badHash, "bukan-angka-rahasia"} {
		if strings.Contains(msg, leaked) {
			t.Errorf("pesan error membocorkan input mentah %q: %s", leaked, msg)
		}
	}
	for _, expectedKey := range []string{
		"TELEGRAM_BOT_TOKEN",
		"TELEGRAM_ALLOWED_USER_ID",
		"TELEGRAM_CHAT_ID",
		"TELEGRAM_MESSAGE_THREAD_ID",
		"DASHBOARD_PASSWORD_HASH",
		"TAILSCALE_BIND_ADDR",
	} {
		if !strings.Contains(msg, expectedKey) {
			t.Errorf("pesan error seharusnya menyebut %s, dapat: %s", expectedKey, msg)
		}
	}
}

func TestValidateBindAddr_TailscaleAndRejectPublic(t *testing.T) {
	valid := []string{
		"127.0.0.1:8080",
		"[::1]:8080",
		"localhost:8080",
		"100.64.0.1:8080",
		"[fd7a:115c:a1e0::1]:8080",
	}
	for _, addr := range valid {
		if err := validateBindAddr(addr); err != nil {
			t.Errorf("seharusnya valid untuk %q, dapat error: %v", addr, err)
		}
	}

	invalid := []string{
		"",
		":8080",
		"0.0.0.0:8080",
		"[::]:8080",
		"192.168.1.10:8080",
		"8.8.8.8:8080",
		"127.0.0.1:99999",
		"127.0.0.1:abc",
	}
	for _, addr := range invalid {
		if err := validateBindAddr(addr); err == nil {
			t.Errorf("seharusnya menolak %q", addr)
		}
	}
}

func TestLoadFrom_RejectsWeakBcryptCost(t *testing.T) {
	env, _, _ := dummyValidEnv(t)
	weakHash, err := bcrypt.GenerateFromPassword([]byte("dummy-pass-123"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("gagal buat weak hash: %v", err)
	}
	env["DASHBOARD_PASSWORD_HASH"] = string(weakHash)
	if _, err := LoadFrom(mapLookup(env)); err == nil {
		t.Fatal("seharusnya menolak bcrypt hash dengan cost < 10")
	}
}
