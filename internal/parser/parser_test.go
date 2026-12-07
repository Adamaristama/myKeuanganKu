package parser

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"my-keuangan/internal/db"
)

func setupSeededFixtures(t *testing.T) ([]db.Category, []db.Account, map[string][]db.CategoryAlias, time.Time) {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("gagal load Asia/Jakarta: %v", err)
	}
	now := time.Date(2026, 12, 7, 14, 30, 0, 0, loc)

	conn, err := db.Open(filepath.Join(t.TempDir(), "parser.db"))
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

	cats, err := db.ListCategories(ctx, conn)
	if err != nil {
		t.Fatalf("ListCategories gagal: %v", err)
	}
	accs, err := db.ListAccounts(ctx, conn)
	if err != nil {
		t.Fatalf("ListAccounts gagal: %v", err)
	}
	return cats, accs, db.ExtractCategoryAliases(seed), now
}

// TestParse_25Examples menjalankan ukuran uji wajib F2: 15 pesan sah + 10 pesan tidak sah.
func TestParse_25Examples(t *testing.T) {
	cats, accs, aliases, now := setupSeededFixtures(t)

	validCases := []struct {
		name     string
		input    string
		wantName string
		wantAmt  int64
		wantDir  string
		wantCat  string
		wantAcc  string
		wantDate string
	}{
		{"01_3ruas_rb_keluar", "Kopi susu - 300rb - Makan", "Kopi susu", 300000, "keluar", "Makan", "Tunai", "2026-12-07"},
		{"02_jt_masuk_lengkap", "Gaji bulanan - 9jt - Gaji - hari ini - BCA", "Gaji bulanan", 9000000, "masuk", "Gaji", "BCA", "2026-12-07"},
		{"03_titik_ribuan_kemarin", "Nasi padang - 25.000 - Makan - kemarin", "Nasi padang", 25000, "keluar", "Makan", "Tunai", "2026-12-06"},
		{"04_titik_jutaan_dmy", "Belanja bulanan - 1.250.000 - Belanja - 05/12/2026 - BCA", "Belanja bulanan", 1250000, "keluar", "Belanja", "BCA", "2026-12-05"},
		{"05_koma_jt_tabungan", "Dana darurat - 2,5jt - Tabungan - 2026-12-01 - BCA", "Dana darurat", 2500000, "tabungan_investasi", "Tabungan", "BCA", "2026-12-01"},
		{"06_ruas_kosong_waktu", "WiFi rumah - 300rb - Langganan - - bca", "WiFi rumah", 300000, "keluar", "Langganan", "BCA", "2026-12-07"},
		{"07_akun_sebagian_unik", "Topup parkir - 50rb - Transport - hari ini - wal", "Topup parkir", 50000, "keluar", "Transport", "E-Wallet", "2026-12-07"},
		{"08_tanggal_D", "Proyek web - 1,5jt - Usaha - tanggal 3 - BCA", "Proyek web", 1500000, "masuk", "Usaha", "BCA", "2026-12-03"},
		{"09_alias_kategori_keluar", "Isi pertalite - 40rb - bensin - kemarin - Tunai", "Isi pertalite", 40000, "keluar", "Transport", "Tunai", "2026-12-06"},
		{"10_alias_tabungan_investasi", "Beli reksadana - 500rb - reksadana - tanggal 2 - bca", "Beli reksadana", 500000, "tabungan_investasi", "Investasi", "BCA", "2026-12-02"},
		{"11_pemasukan_lainnya", "Cashback promo - 15000 - Pemasukan Lainnya - - E-Wallet", "Cashback promo", 15000, "masuk", "Pemasukan Lainnya", "E-Wallet", "2026-12-07"},
		{"12_pengeluaran_lainnya", "Admin bank - 6.500 - Pengeluaran Lainnya - 07/12/2026 - bca", "Admin bank", 6500, "keluar", "Pengeluaran Lainnya", "BCA", "2026-12-07"},
		{"13_koma_rb", "Obat flu - 12,5rb - Kesehatan", "Obat flu", 12500, "keluar", "Kesehatan", "Tunai", "2026-12-07"},
		{"14_nama_bertanda_hubung", "Bayar Wi-Fi bulanan - 250rb - Rumah Tangga - 2026-12-04", "Bayar Wi-Fi bulanan", 250000, "keluar", "Rumah Tangga", "Tunai", "2026-12-04"},
		{"15_alias_masuk_bonus", "Bonus akhir tahun - 3jt - bonus - - BCA", "Bonus akhir tahun", 3000000, "masuk", "Pemasukan Lainnya", "BCA", "2026-12-07"},
	}

	if len(validCases) != 15 {
		t.Fatalf("harus tepat 15 pesan sah, ada %d", len(validCases))
	}

	for _, tc := range validCases {
		t.Run("SAH_"+tc.name, func(t *testing.T) {
			got, err := Parse(tc.input, now, cats, accs, aliases)
			if err != nil {
				t.Fatalf("pesan sah %q gagal diparse: %v", tc.input, err)
			}
			if got.Name != tc.wantName || got.Amount != tc.wantAmt || got.Direction != tc.wantDir ||
				got.Category != tc.wantCat || got.Account != tc.wantAcc || got.OccurredAt.Format("2006-01-02") != tc.wantDate {
				t.Errorf("hasil tidak cocok:\ngot:  %+v (date=%s)\nwant: name=%q amt=%d dir=%q cat=%q acc=%q date=%s",
					got, got.OccurredAt.Format("2006-01-02"), tc.wantName, tc.wantAmt, tc.wantDir, tc.wantCat, tc.wantAcc, tc.wantDate)
			}
		})
	}

	// Tambahkan kategori ambigu & akun ambigu khusus pengujian penolakan.
	catsWithAmbig := append(append([]db.Category{}, cats...),
		db.Category{ID: 901, Name: "Ambigu", Direction: "masuk"},
		db.Category{ID: 902, Name: "Ambigu", Direction: "keluar"},
	)
	accsWithAmbig := append(append([]db.Account{}, accs...),
		db.Account{ID: 801, Name: "Bank Mandiri", IsDefault: false},
		db.Account{ID: 802, Name: "Bank BRI", IsDefault: false},
	)

	// Verifikasi juga bahwa 10 pesan tidak sah tidak menulis 0 baris ke DB.
	conn, err := db.Open(filepath.Join(t.TempDir(), "invalid.db"))
	if err != nil {
		t.Fatalf("db.Open gagal: %v", err)
	}
	defer conn.Close()
	if err := db.Migrate(context.Background(), conn); err != nil {
		t.Fatalf("db.Migrate gagal: %v", err)
	}

	invalidCases := []struct {
		name           string
		input          string
		wantReasonPart string
	}{
		{"01_kategori_tidak_dikenal", "Kopi - 25rb - TidakAdaKategori", "tidak dikenal"},
		{"02_kategori_ambigu_lintas_arah", "Transfer - 50rb - Ambigu", "ambigu"},
		{"03_format_waktu_tidak_sah", "Kopi - 25rb - Makan - minggu lalu", "tidak dikenali"},
		{"04_tanggal_mustahil_februari", "Kopi - 25rb - Makan - 31/02/2026", "tidak valid pada kalender"},
		{"05_nominal_koma_tanpa_satuan", "Kopi - 25,5 - Makan", "format nominal"},
		{"06_nominal_nol", "Kopi - 0 - Makan", "format nominal"},
		{"07_nominal_titik_salah", "Kopi - 25.00 - Makan", "format nominal"},
		{"08_akun_tidak_dikenal", "Kopi - 25rb - Makan - hari ini - TidakAdaAkun", "tidak ditemukan"},
		{"09_akun_ambigu_sebagian", "Kopi - 25rb - Makan - hari ini - bank", "ambigu"},
		{"10_pemisah_salah_kurang_ruas", "Kopi-25rb-Makan", "jumlah ruas"},
	}

	if len(invalidCases) != 10 {
		t.Fatalf("harus tepat 10 pesan tidak sah, ada %d", len(invalidCases))
	}

	for _, tc := range invalidCases {
		t.Run("TOLAK_"+tc.name, func(t *testing.T) {
			_, err := Parse(tc.input, now, catsWithAmbig, accsWithAmbig, aliases)
			if err == nil {
				t.Fatalf("pesan tidak sah %q seharusnya ditolak", tc.input)
			}
			msg := err.Error()
			if !strings.Contains(strings.ToLower(msg), tc.wantReasonPart) {
				t.Errorf("pesan penolakan harus memuat alasan %q, dapat: %s", tc.wantReasonPart, msg)
			}
			if !strings.Contains(msg, "Format:") {
				t.Errorf("pesan penolakan harus menyertakan contoh format, dapat: %s", msg)
			}
		})
	}

	var txCount int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM transactions`).Scan(&txCount); err != nil {
		t.Fatalf("gagal hitung transactions: %v", err)
	}
	if txCount != 0 {
		t.Fatalf("pesan tidak sah tidak boleh mencatat ke DB, dapat %d baris", txCount)
	}
}

func TestParserEdgeCases_AmountTimeSplitAndAmbiguousAlias(t *testing.T) {
	// Nominal: 0rb, negatif, dan melebihi batas atas ditolak.
	for _, bad := range []string{"0rb", "-5000", "9223372036854775807", "20000000jt"} {
		if _, err := ParseAmount(bad); err == nil {
			t.Errorf("ParseAmount(%q) seharusnya ditolak", bad)
		}
	}

	// Waktu: tahun kabisat 2028 sah vs 2027 ditolak, tanggal 31 di bulan 30 hari ditolak, tanggal 0 & 32 ditolak.
	loc := time.FixedZone("WIB", 7*3600)
	aprilNow := time.Date(2026, 4, 15, 10, 0, 0, 0, loc)
	if _, err := ParseTime("29/02/2028", aprilNow); err != nil {
		t.Errorf("29/02/2028 (kabisat) seharusnya sah: %v", err)
	}
	for _, badTime := range []string{"29/02/2027", "tanggal 31", "tanggal 0", "tanggal 32"} {
		if _, err := ParseTime(badTime, aprilNow); err == nil {
			t.Errorf("ParseTime(%q) seharusnya ditolak", badTime)
		}
	}

	// Alias ambigu lintas kategori harus ditolak.
	cats := []db.Category{
		{ID: 1, Name: "Gaji", Direction: "masuk"},
		{ID: 2, Name: "Makan", Direction: "keluar"},
	}
	accs := []db.Account{{ID: 1, Name: "Tunai", IsDefault: true}}
	ambigAliases := map[string][]db.CategoryAlias{
		"dobel": {
			{Name: "Gaji", Direction: "masuk"},
			{Name: "Makan", Direction: "keluar"},
		},
	}
	if _, err := Parse("Tes - 10rb - dobel", aprilNow, cats, accs, ambigAliases); err == nil || !strings.Contains(err.Error(), "ambigu") {
		t.Errorf("alias ambigu seharusnya ditolak dengan pesan ambigu, dapat: %v", err)
	}
}
