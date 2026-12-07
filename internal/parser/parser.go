package parser

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"my-keuangan/internal/db"
)

const (
	// Batas atas nominal Rp10 triliun agar SUM(amount) SQLite & /rekap bebas overflow int64.
	maxAmount int64 = 10_000_000_000_000

	FormatGuide = "Format: nama - nominal - kategori [- waktu [- akun]]\n" +
		"Contoh:\n" +
		"• Kopi susu - 25rb - Makan\n" +
		"• Gaji bulanan - 9jt - Gaji - tanggal 1 - BCA\n" +
		"• Listrik - 300rb - Langganan - - BCA\n" +
		"Nominal sah: 300rb, 9jt, 25.000, 1.250.000, 2,5jt\n" +
		"Waktu sah: hari ini, kemarin, tanggal <D>, DD/MM/YYYY, YYYY-MM-DD"
)

var (
	reAbbrAmount  = regexp.MustCompile(`^([0-9]+)(?:,([0-9]+))?(rb|jt)$`)
	reDotAmount   = regexp.MustCompile(`^[1-9][0-9]{0,2}(\.[0-9]{3})+$`)
	rePlainAmount = regexp.MustCompile(`^[1-9][0-9]*$`)
	reTanggalDay  = regexp.MustCompile(`^tanggal\s+([0-9]{1,2})$`)
	reDateDMY     = regexp.MustCompile(`^([0-9]{2})/([0-9]{2})/([0-9]{4})$`)
	reDateYMD     = regexp.MustCompile(`^([0-9]{4})-([0-9]{2})-([0-9]{2})$`)
)

// ParseError menyimpan alasan penolakan persis beserta contoh format.
type ParseError struct {
	Reason string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("Gagal mencatat: %s\n\n%s", e.Reason, FormatGuide)
}

// Result adalah hasil parse transaksi yang sudah tervalidasi.
type Result struct {
	Name       string
	Amount     int64
	Direction  string
	CategoryID int64
	Category   string
	AccountID  int64
	Account    string
	OccurredAt time.Time
}

// Parse mem-parse pesan transaksi secara deterministik menggunakan regexp + daftar kategori/akun.
func Parse(
	raw string,
	now time.Time,
	categories []db.Category,
	accounts []db.Account,
	aliases map[string][]db.CategoryAlias,
) (Result, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return Result{}, &ParseError{Reason: "pesan kosong"}
	}

	fields := splitFields(text)
	if len(fields) < 3 || len(fields) > 5 {
		return Result{}, &ParseError{Reason: fmt.Sprintf("jumlah ruas %d tidak valid (harus 3-5 ruas dengan pemisah \" - \")", len(fields))}
	}

	name := strings.TrimSpace(fields[0])
	if name == "" {
		return Result{}, &ParseError{Reason: "nama transaksi tidak boleh kosong"}
	}

	amount, err := ParseAmount(fields[1])
	if err != nil {
		return Result{}, &ParseError{Reason: err.Error()}
	}

	cat, err := matchCategory(fields[2], categories, aliases)
	if err != nil {
		return Result{}, &ParseError{Reason: err.Error()}
	}

	var rawTime, rawAccount string
	if len(fields) >= 4 {
		rawTime = strings.TrimSpace(fields[3])
	}
	if len(fields) == 5 {
		rawAccount = strings.TrimSpace(fields[4])
	}

	occurredAt, err := ParseTime(rawTime, now)
	if err != nil {
		return Result{}, &ParseError{Reason: err.Error()}
	}

	acc, err := matchAccount(rawAccount, accounts)
	if err != nil {
		return Result{}, &ParseError{Reason: err.Error()}
	}

	return Result{
		Name:       name,
		Amount:     amount,
		Direction:  cat.Direction,
		CategoryID: cat.ID,
		Category:   cat.Name,
		AccountID:  acc.ID,
		Account:    acc.Name,
		OccurredAt: occurredAt,
	}, nil
}

// splitFields memecah string dengan pemisah " - ", termasuk kasus ruas kosong " - - ".
func splitFields(s string) []string {
	var fields []string
	cur := s
	for {
		idx := strings.Index(cur, " - ")
		if idx < 0 {
			// Tangani kasus pemisah ruas kosong di akhir (jarang, mis. "a - b - c - -")
			fields = append(fields, strings.TrimSpace(cur))
			break
		}
		fields = append(fields, strings.TrimSpace(cur[:idx]))
		rest := cur[idx+3:]
		// Jika setelah " - " langsung diikuti "- " (ruas kosong: "a - b - c - - d"),
		// tambahkan field kosong dan lanjutkan setelah "- ".
		for strings.HasPrefix(rest, "- ") {
			fields = append(fields, "")
			rest = rest[2:]
		}
		if rest == "-" {
			fields = append(fields, "")
			fields = append(fields, "")
			break
		}
		cur = rest
	}
	return fields
}

// ParseAmount mem-parse nominal Indonesia (300rb, 9jt, 25.000, 1.250.000, 2,5jt, bilangan bulat > 0).
func ParseAmount(raw string) (int64, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, errors.New("nominal tidak boleh kosong")
	}

	if m := reAbbrAmount.FindStringSubmatch(s); m != nil {
		intPart, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("nominal %q terlalu besar", raw)
		}
		fracStr := m[2]
		unit := m[3]

		var factor int64 = 1000
		maxFracDigits := 3
		if unit == "jt" {
			factor = 1_000_000
			maxFracDigits = 6
		}
		if len(fracStr) > maxFracDigits {
			return 0, fmt.Errorf("nominal %q memiliki terlalu banyak angka di belakang koma untuk satuan %s", raw, unit)
		}
		if intPart > math.MaxInt64/factor {
			return 0, fmt.Errorf("nominal %q terlalu besar", raw)
		}
		total := intPart * factor
		if fracStr != "" {
			padded := fracStr + strings.Repeat("0", maxFracDigits-len(fracStr))
			fracVal, err := strconv.ParseInt(padded, 10, 64)
			if err != nil || total > math.MaxInt64-fracVal {
				return 0, fmt.Errorf("nominal %q terlalu besar", raw)
			}
			total += fracVal
		}
		if total <= 0 {
			return 0, fmt.Errorf("nominal %q harus lebih dari 0", raw)
		}
		if total > maxAmount {
			return 0, fmt.Errorf("nominal %q melebihi batas maksimum", raw)
		}
		return total, nil
	}

	if reDotAmount.MatchString(s) {
		clean := strings.ReplaceAll(s, ".", "")
		val, err := strconv.ParseInt(clean, 10, 64)
		if err != nil || val <= 0 {
			return 0, fmt.Errorf("nominal %q tidak valid", raw)
		}
		if val > maxAmount {
			return 0, fmt.Errorf("nominal %q melebihi batas maksimum", raw)
		}
		return val, nil
	}

	if rePlainAmount.MatchString(s) {
		val, err := strconv.ParseInt(s, 10, 64)
		if err != nil || val <= 0 {
			return 0, fmt.Errorf("nominal %q tidak valid", raw)
		}
		if val > maxAmount {
			return 0, fmt.Errorf("nominal %q melebihi batas maksimum", raw)
		}
		return val, nil
	}

	return 0, fmt.Errorf("format nominal %q tidak valid (koma desimal hanya sah dengan satuan rb/jt, ribuan pakai titik)", raw)
}

// ParseTime mem-parse 5 format waktu sah dalam zona waktu now (Asia/Jakarta).
func ParseTime(raw string, now time.Time) (time.Time, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "hari ini" {
		return now, nil
	}
	if s == "kemarin" {
		return now.AddDate(0, 0, -1), nil
	}

	loc := now.Location()
	if m := reTanggalDay.FindStringSubmatch(s); m != nil {
		day, err := strconv.Atoi(m[1])
		if err != nil || day < 1 {
			return time.Time{}, fmt.Errorf("format waktu %q tidak valid", raw)
		}
		return validateDate(now.Year(), now.Month(), day, now, loc, raw)
	}

	if m := reDateDMY.FindStringSubmatch(s); m != nil {
		day, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		year, _ := strconv.Atoi(m[3])
		return validateDate(year, time.Month(month), day, now, loc, raw)
	}

	if m := reDateYMD.FindStringSubmatch(s); m != nil {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		return validateDate(year, time.Month(month), day, now, loc, raw)
	}

	return time.Time{}, fmt.Errorf("format waktu %q tidak dikenali", raw)
}

func validateDate(year int, month time.Month, day int, now time.Time, loc *time.Location, raw string) (time.Time, error) {
	if month < time.January || month > time.December || day < 1 {
		return time.Time{}, fmt.Errorf("tanggal %q tidak valid pada kalender", raw)
	}
	candidate := time.Date(year, month, day, now.Hour(), now.Minute(), now.Second(), 0, loc)
	if candidate.Year() != year || candidate.Month() != month || candidate.Day() != day {
		return time.Time{}, fmt.Errorf("tanggal %q tidak valid pada kalender", raw)
	}
	return candidate, nil
}

func matchCategory(raw string, categories []db.Category, aliases map[string][]db.CategoryAlias) (db.Category, error) {
	q := strings.ToLower(strings.TrimSpace(raw))
	if q == "" {
		return db.Category{}, errors.New("kategori tidak boleh kosong")
	}

	var exact []db.Category
	for _, c := range categories {
		if strings.ToLower(strings.TrimSpace(c.Name)) == q {
			exact = append(exact, c)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(exact) > 1 {
		return db.Category{}, fmt.Errorf("kategori %q ambigu lintas arah; gunakan nama kategori yang spesifik", raw)
	}

	if targets, ok := aliases[q]; ok && len(targets) > 0 {
		seen := make(map[int64]db.Category)
		for _, t := range targets {
			for _, c := range categories {
				if strings.EqualFold(c.Name, t.Name) && c.Direction == t.Direction {
					seen[c.ID] = c
				}
			}
		}
		if len(seen) == 1 {
			for _, c := range seen {
				return c, nil
			}
		}
		if len(seen) > 1 {
			return db.Category{}, fmt.Errorf("alias kategori %q ambigu; gunakan nama kategori spesifik", raw)
		}
	}

	return db.Category{}, fmt.Errorf("kategori %q tidak dikenal", raw)
}

func matchAccount(raw string, accounts []db.Account) (db.Account, error) {
	q := strings.ToLower(strings.TrimSpace(raw))
	if q == "" {
		for _, a := range accounts {
			if a.IsDefault {
				return a, nil
			}
		}
		return db.Account{}, errors.New("akun default belum diatur")
	}

	for _, a := range accounts {
		if strings.ToLower(strings.TrimSpace(a.Name)) == q {
			return a, nil
		}
	}

	var partial []db.Account
	for _, a := range accounts {
		if strings.Contains(strings.ToLower(a.Name), q) {
			partial = append(partial, a)
		}
	}
	if len(partial) == 1 {
		return partial[0], nil
	}
	if len(partial) > 1 {
		names := make([]string, len(partial))
		for i, a := range partial {
			names[i] = a.Name
		}
		return db.Account{}, fmt.Errorf("nama akun %q ambigu (cocok: %s)", raw, strings.Join(names, ", "))
	}

	return db.Account{}, fmt.Errorf("akun %q tidak ditemukan", raw)
}

// FormatRupiah memformat integer Rupiah dengan pemisah ribuan titik Indonesia.
func FormatRupiah(amount int64) string {
	neg := amount < 0
	var digits string
	if neg {
		// Hindari overflow jika amount == math.MinInt64.
		digits = strconv.FormatUint(uint64(-amount), 10)
	} else {
		digits = strconv.FormatInt(amount, 10)
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteString("Rp")
	rem := len(digits) % 3
	if rem > 0 {
		b.WriteString(digits[:rem])
		if len(digits) > rem {
			b.WriteByte('.')
		}
	}
	for i := rem; i < len(digits); i += 3 {
		if i > rem {
			b.WriteByte('.')
		}
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

// FormatSuccessReply menyusun balasan ringkasan transaksi yang berhasil dicatat.
func FormatSuccessReply(txID int64, r Result) string {
	return fmt.Sprintf(
		"Tercatat (#%d)\nNama: %s\nNominal: %s\nArah: %s\nKategori: %s\nTanggal: %s\nAkun: %s",
		txID,
		r.Name,
		FormatRupiah(r.Amount),
		r.Direction,
		r.Category,
		r.OccurredAt.Format("02/01/2006"),
		r.Account,
	)
}
