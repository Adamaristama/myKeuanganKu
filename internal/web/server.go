package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log"
	"math"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"my-keuangan/internal/parser"
)

const (
	sessionCookieName  = "my_keuangan_session"
	sessionDuration    = 7 * 24 * time.Hour
	maxLoginBodyBytes  = 4096
	maxFormBodyBytes   = 64 << 10
	maxLoginFails      = 10
	loginWindow        = time.Minute
	maxDashboardAmount = 10_000_000_000_000
)

//go:embed templates/*.html static/style.css
var assetsFS embed.FS

type ctxKey int

const ctxSessionHashKey ctxKey = 1

type failBucket struct {
	count   int
	resetAt time.Time
}

// Server menangani endpoint HTTP dashboard, autentikasi sesi, CSRF, dan halaman CRUD.
type Server struct {
	db           *sql.DB
	passwordHash []byte
	csrfKey      [32]byte
	loc          *time.Location
	now          func() time.Time
	loginTmpl    *template.Template
	pages        map[string]*template.Template
	styleCSS     []byte
	mux          *http.ServeMux
	failMu       sync.Mutex
	loginFails   map[string]failBucket
}

// NewServer membangun HTTP handler dashboard dengan aset yang di-embed.
func NewServer(db *sql.DB, passwordHash string, loc *time.Location) (*Server, error) {
	if db == nil {
		return nil, errors.New("koneksi database wajib diisi")
	}
	if _, err := bcrypt.Cost([]byte(passwordHash)); err != nil {
		return nil, errors.New("hash kata sandi dashboard tidak valid")
	}
	if loc == nil {
		loc = time.UTC
	}

	funcMap := template.FuncMap{
		"rupiah": parser.FormatRupiah,
		"rupiahPtr": func(p *int64) string {
			if p == nil {
				return "—"
			}
			return parser.FormatRupiah(*p)
		},
		"pct": func(v float64) string {
			return fmt.Sprintf("%.1f%%", v)
		},
		"pctPtr": func(p *float64) string {
			if p == nil {
				return "—"
			}
			return fmt.Sprintf("%.1f%%", *p)
		},
		"clampPct": func(p *float64) int {
			if p == nil {
				return 0
			}
			v := int(math.Round(*p))
			if v < 0 {
				return 0
			}
			if v > 100 {
				return 100
			}
			return v
		},
		"swatch":     RenderColorSwatchSVG,
		"chartColor": ChartColorFor,
		"dateOnly": func(s string) string {
			if len(s) >= 10 {
				return s[:10]
			}
			return s
		},
		"dirLabel": func(d string) string {
			switch d {
			case "masuk":
				return "Pemasukan"
			case "keluar":
				return "Pengeluaran"
			case "tabungan_investasi":
				return "Tabungan/Investasi"
			default:
				return d
			}
		},
		"statusLabel": func(s string) string {
			switch s {
			case "paid":
				return "Dibayar"
			case "pending":
				return "Menunggu"
			case "skipped":
				return "Dilewati"
			case "snoozed":
				return "Ditunda"
			default:
				return "Belum Diingatkan"
			}
		},
	}

	loginTmpl, err := template.ParseFS(assetsFS, "templates/login.html")
	if err != nil {
		return nil, fmt.Errorf("gagal parse template login: %w", err)
	}

	pageNames := []string{"dashboard.html", "transactions.html", "accounts.html", "categories.html", "recurring.html", "loans.html"}
	pages := make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		tmpl, err := template.New("layout.html").Funcs(funcMap).ParseFS(assetsFS, "templates/layout.html", "templates/"+name)
		if err != nil {
			return nil, fmt.Errorf("gagal parse template %s: %w", name, err)
		}
		pages[name] = tmpl
	}

	styleCSS, err := assetsFS.ReadFile("static/style.css")
	if err != nil {
		return nil, fmt.Errorf("gagal membaca style.css: %w", err)
	}

	csrfSeed := append([]byte("my-keuangan-csrf-v1:"), []byte(passwordHash)...)
	s := &Server{
		db:           db,
		passwordHash: []byte(passwordHash),
		csrfKey:      sha256.Sum256(csrfSeed),
		loc:          loc,
		now:          func() time.Time { return time.Now().In(loc) },
		loginTmpl:    loginTmpl,
		pages:        pages,
		styleCSS:     styleCSS,
		mux:          http.NewServeMux(),
		loginFails:   make(map[string]failBucket),
	}

	s.mux.HandleFunc("GET /static/style.css", s.handleStyleCSS)
	s.mux.HandleFunc("GET /login", s.handleLoginGet)
	s.mux.HandleFunc("POST /login", s.handleLoginPost)

	// Seluruh route di bawah ini wajib sesi valid; seluruh POST wajib token CSRF valid.
	s.mux.Handle("POST /logout", s.requireAuth(http.HandlerFunc(s.handleLogoutPost)))
	s.mux.Handle("GET /transactions", s.requireAuth(http.HandlerFunc(s.handleTransactionsGet)))
	s.mux.Handle("POST /transactions/create", s.requireAuth(http.HandlerFunc(s.handleTransactionCreate)))
	s.mux.Handle("POST /transactions/update", s.requireAuth(http.HandlerFunc(s.handleTransactionUpdate)))
	s.mux.Handle("POST /transactions/delete", s.requireAuth(http.HandlerFunc(s.handleTransactionDelete)))

	s.mux.Handle("GET /accounts", s.requireAuth(http.HandlerFunc(s.handleAccountsGet)))
	s.mux.Handle("POST /accounts/create", s.requireAuth(http.HandlerFunc(s.handleAccountCreate)))
	s.mux.Handle("POST /accounts/update", s.requireAuth(http.HandlerFunc(s.handleAccountUpdate)))
	s.mux.Handle("POST /accounts/default", s.requireAuth(http.HandlerFunc(s.handleAccountDefault)))
	s.mux.Handle("POST /accounts/delete", s.requireAuth(http.HandlerFunc(s.handleAccountDelete)))

	s.mux.Handle("GET /categories", s.requireAuth(http.HandlerFunc(s.handleCategoriesGet)))
	s.mux.Handle("POST /categories/create", s.requireAuth(http.HandlerFunc(s.handleCategoryCreate)))
	s.mux.Handle("POST /categories/update", s.requireAuth(http.HandlerFunc(s.handleCategoryUpdate)))
	s.mux.Handle("POST /categories/delete", s.requireAuth(http.HandlerFunc(s.handleCategoryDelete)))

	s.mux.Handle("GET /recurring", s.requireAuth(http.HandlerFunc(s.handleRecurringGet)))
	s.mux.Handle("POST /recurring/create", s.requireAuth(http.HandlerFunc(s.handleRecurringCreate)))
	s.mux.Handle("POST /recurring/update", s.requireAuth(http.HandlerFunc(s.handleRecurringUpdate)))
	s.mux.Handle("POST /recurring/delete", s.requireAuth(http.HandlerFunc(s.handleRecurringDelete)))

	s.mux.Handle("GET /loans", s.requireAuth(http.HandlerFunc(s.handleLoansGet)))
	s.mux.Handle("POST /loans/create", s.requireAuth(http.HandlerFunc(s.handleLoanCreate)))
	s.mux.Handle("POST /loans/update", s.requireAuth(http.HandlerFunc(s.handleLoanUpdate)))
	s.mux.Handle("POST /loans/delete", s.requireAuth(http.HandlerFunc(s.handleLoanDelete)))
	s.mux.Handle("POST /loans/pay", s.requireAuth(http.HandlerFunc(s.handleLoanPay)))
	s.mux.Handle("POST /loans/payment/delete", s.requireAuth(http.HandlerFunc(s.handleLoanPaymentDelete)))

	s.mux.Handle("/", s.requireAuth(http.HandlerFunc(s.handleDashboard)))

	return s, nil
}

// ServeHTTP menerapkan header keamanan ketat lalu meneruskan ke router.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleStyleCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(s.styleCSS)
}

type loginView struct {
	Error string
}

func (s *Server) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.validSessionHash(r.Context(), r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.renderLogin(w, http.StatusOK, "")
}

func (s *Server) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	clientIP := clientKey(r.RemoteAddr)
	if s.isRateLimited(clientIP) {
		s.renderLogin(w, http.StatusTooManyRequests, "Terlalu banyak percobaan login. Coba lagi nanti.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBodyBytes)
	if err := r.ParseForm(); err != nil {
		s.renderLogin(w, http.StatusBadRequest, "Permintaan tidak valid.")
		return
	}

	// Hanya baca dari body POST agar kata sandi tidak pernah diterima lewat query string.
	password := r.PostFormValue("password")
	if password == "" || bcrypt.CompareHashAndPassword(s.passwordHash, []byte(password)) != nil {
		s.recordLoginFailure(clientIP)
		log.Printf("auth: percobaan login gagal dari %s", clientIP)
		s.renderLogin(w, http.StatusUnauthorized, "Kata sandi salah.")
		return
	}
	s.resetLoginFailure(clientIP)

	rawToken, err := generateSessionToken()
	if err != nil {
		http.Error(w, "Gagal membuat sesi.", http.StatusInternalServerError)
		return
	}

	now := s.now()
	expiresAt := now.Add(sessionDuration)
	tokenHash := hashSessionToken(rawToken)

	// Bersihkan sesi kedaluwarsa saat login agar tabel tetap ramping.
	_, _ = s.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE expires_at <= ?`, now.UTC().Format(time.RFC3339))

	if _, err := s.db.ExecContext(
		r.Context(),
		`INSERT INTO sessions (token_hash, expires_at, created_at) VALUES (?, ?, ?)`,
		tokenHash,
		expiresAt.UTC().Format(time.RFC3339),
		now.UTC().Format(time.RFC3339),
	); err != nil {
		http.Error(w, "Gagal menyimpan sesi.", http.StatusInternalServerError)
		return
	}

	// shortcut: Secure follows r.TLS since Tailscale IP traffic is WireGuard-encrypted HTTP;
	// force Secure=true if fronted by HTTPS Tailscale Serve.
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionDuration.Seconds()),
		Expires:  expiresAt,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogoutPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if tokenHash, ok := sessionHashFromContext(r.Context()); ok && tokenHash != "" {
		if _, err := s.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE token_hash = ?`, tokenHash); err != nil {
			log.Printf("auth: gagal menghapus sesi saat logout: %v", err)
		}
	}
	clearSessionCookie(w, r.TLS != nil)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		tokenHash, ok := s.validSessionHash(r.Context(), r)
		if !ok {
			clearSessionCookie(w, r.TLS != nil)
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Permintaan form tidak valid.", http.StatusBadRequest)
				return
			}
			gotToken := r.PostFormValue("csrf_token")
			wantToken := s.csrfToken(tokenHash)
			if gotToken == "" || subtle.ConstantTimeCompare([]byte(gotToken), []byte(wantToken)) != 1 {
				http.Error(w, "Token CSRF tidak valid.", http.StatusForbidden)
				return
			}
		}
		ctx := context.WithValue(r.Context(), ctxSessionHashKey, tokenHash)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) validSessionHash(ctx context.Context, r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return "", false
	}
	tokenHash := hashSessionToken(c.Value)
	var expiresRaw string
	err = s.db.QueryRowContext(ctx, `SELECT expires_at FROM sessions WHERE token_hash = ?`, tokenHash).Scan(&expiresRaw)
	if err != nil {
		return "", false
	}
	expiresAt, err := time.Parse(time.RFC3339, expiresRaw)
	if err != nil || !s.now().Before(expiresAt) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
		return "", false
	}
	return tokenHash, true
}

func (s *Server) csrfToken(sessionHash string) string {
	mac := hmac.New(sha256.New, s.csrfKey[:])
	_, _ = mac.Write([]byte(sessionHash))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) csrfFromRequest(r *http.Request) string {
	if h, ok := sessionHashFromContext(r.Context()); ok {
		return s.csrfToken(h)
	}
	return ""
}

func sessionHashFromContext(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(ctxSessionHashKey).(string)
	return v, ok
}

func (s *Server) renderLogin(w http.ResponseWriter, status int, errMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = s.loginTmpl.Execute(w, loginView{Error: errMsg})
}

func generateSessionToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func hashSessionToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func clearSessionCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
}

func clientKey(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil && host != "" {
		return host
	}
	return remoteAddr
}

// shortcut: in-memory per-IP login throttle; resets on process restart (sufficient for single-user Tailscale STB).
func (s *Server) isRateLimited(ip string) bool {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	b, ok := s.loginFails[ip]
	if !ok {
		return false
	}
	if !s.now().Before(b.resetAt) {
		delete(s.loginFails, ip)
		return false
	}
	return b.count >= maxLoginFails
}

func (s *Server) recordLoginFailure(ip string) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	now := s.now()
	b := s.loginFails[ip]
	if !now.Before(b.resetAt) {
		b = failBucket{count: 0, resetAt: now.Add(loginWindow)}
	}
	b.count++
	s.loginFails[ip] = b
}

func (s *Server) resetLoginFailure(ip string) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	delete(s.loginFails, ip)
}
