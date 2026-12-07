package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"my-keuangan/internal/db"
)

func setupTestServer(t *testing.T, password string) (*Server, *time.Time) {
	t.Helper()
	conn, err := db.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatalf("db.Open gagal: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	if err := db.Migrate(context.Background(), conn); err != nil {
		t.Fatalf("db.Migrate gagal: %v", err)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt gagal: %v", err)
	}

	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		loc = time.UTC
	}
	srv, err := NewServer(conn, string(hash), loc)
	if err != nil {
		t.Fatalf("NewServer gagal: %v", err)
	}

	current := time.Date(2026, 12, 7, 10, 0, 0, 0, loc)
	srv.now = func() time.Time { return current }
	return srv, &current
}

func TestAuthFlow_FullLifecycle(t *testing.T) {
	const dummyPass = "sandi-dummy-uji-123"
	srv, now := setupTestServer(t, dummyPass)

	// 1. Akses / tanpa login -> redirect /login.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("akses / tanpa login harus redirect /login, dapat status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 2. Login password salah -> ditolak (401) tanpa cookie sesi.
	formBad := url.Values{"password": {"salah-total"}}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(formBad.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("login salah harus 401, dapat %d", rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("login salah tidak boleh menerbitkan cookie")
	}

	// 3. Login password benar -> dapat cookie HttpOnly SameSite=Lax 7 hari & token mentah tidak disimpan di DB.
	formOK := url.Values{"password": {dummyPass}}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(formOK.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("login benar harus redirect /, dapat status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	var sessCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil {
		t.Fatal("cookie sesi tidak diterbitkan")
	}
	if !sessCookie.HttpOnly {
		t.Error("cookie sesi harus HttpOnly")
	}
	if sessCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie SameSite harus Lax, dapat %v", sessCookie.SameSite)
	}
	if sessCookie.MaxAge != int((7 * 24 * time.Hour).Seconds()) {
		t.Errorf("cookie MaxAge harus 7 hari (604800), dapat %d", sessCookie.MaxAge)
	}

	// Pastikan DB menyimpan hash SHA-256, bukan token mentah.
	var storedHash string
	if err := srv.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&storedHash); err != nil {
		t.Fatalf("gagal baca sessions: %v", err)
	}
	if storedHash == sessCookie.Value {
		t.Fatal("token mentah tidak boleh disimpan di DB")
	}
	if storedHash != hashSessionToken(sessCookie.Value) {
		t.Fatalf("token_hash di DB tidak cocok dengan SHA-256 cookie")
	}

	// 4. Akses / dengan cookie valid -> 200 OK.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("akses / dengan sesi valid harus 200, dapat %d", rec.Code)
	}

	// 5. POST /logout tanpa CSRF -> 403 Forbidden; dengan CSRF valid -> hapus sesi & redirect /login.
	req = httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("logout tanpa CSRF harus 403, dapat %d", rec.Code)
	}

	csrfTok := srv.csrfToken(hashSessionToken(sessCookie.Value))
	formLogout := url.Values{"csrf_token": {csrfTok}}
	req = httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(formLogout.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logout harus redirect /login, dapat status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var count int
	if err := srv.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&count); err != nil {
		t.Fatalf("gagal hitung sessions: %v", err)
	}
	if count != 0 {
		t.Fatalf("sesi harus terhapus setelah logout, tersisa %d", count)
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("akses / setelah logout harus redirect /login, dapat status=%d", rec.Code)
	}

	// 6. Sesi kedaluwarsa (> 7 hari) ditolak dan dihapus dari DB.
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(formOK.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var expCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			expCookie = c
		}
	}
	if expCookie == nil {
		t.Fatal("cookie sesi kedua tidak diterbitkan")
	}

	*now = now.Add(7*24*time.Hour + time.Minute)
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(expCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("sesi kedaluwarsa harus redirect /login, dapat status=%d", rec.Code)
	}
	if err := srv.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&count); err != nil {
		t.Fatalf("gagal hitung sessions pasca-kedaluwarsa: %v", err)
	}
	if count != 0 {
		t.Fatalf("sesi kedaluwarsa harus dibersihkan dari DB, tersisa %d", count)
	}
}

func TestAuthSecurity_QueryPasswordRejectedRateLimitAndCSP(t *testing.T) {
	const dummyPass = "sandi-dummy-uji-123"
	srv, now := setupTestServer(t, dummyPass)

	// 1. Password lewat query string harus ditolak (PostFormValue only) + header CSP terpasang.
	req := httptest.NewRequest(http.MethodPost, "/login?password="+dummyPass, nil)
	req.RemoteAddr = "100.64.0.10:50001"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("password lewat query string harus ditolak 401, dapat %d", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("header CSP tidak sesuai: %q", csp)
	}

	// 2. Percobaan gagal berulang dari IP sama -> 429 Too Many Requests.
	formBad := url.Values{"password": {"salah"}}
	for i := 0; i < maxLoginFails-1; i++ {
		req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(formBad.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "100.64.0.10:50002"
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("percobaan #%d harus 401, dapat %d", i+2, rec.Code)
		}
	}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(formBad.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "100.64.0.10:50003"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("setelah %d gagal harus 429, dapat %d", maxLoginFails, rec.Code)
	}

	// 3. Setelah jendela waktu berlalu, login benar kembali diizinkan.
	*now = now.Add(loginWindow + time.Second)
	formOK := url.Values{"password": {dummyPass}}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(formOK.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "100.64.0.10:50004"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("setelah window reset, login benar harus 303 ke /, dapat %d", rec.Code)
	}
}
