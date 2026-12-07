package web

import (
	"strings"
	"testing"

	"my-keuangan/internal/db"
)

func TestHexColorValidation_RejectsInjection(t *testing.T) {
	valid := []string{"#000000", "#ffffff", "#4f46e5", "#Ab12Ef"}
	for _, c := range valid {
		if !IsValidHexColor(c) {
			t.Errorf("seharusnya valid: %q", c)
		}
	}

	invalid := []string{
		"",
		"red",
		"#fff",
		"#12345",
		"#1234567",
		"#GGGGGG",
		`#4f46e5" onload="alert(1)`,
		"#4f46e5\n",
		"javascript:alert(1)",
	}
	for _, c := range invalid {
		if IsValidHexColor(c) {
			t.Errorf("seharusnya ditolak: %q", c)
		}
		if got := SafeHexColor(c, "#94a3b8"); got != "#94a3b8" {
			t.Errorf("SafeHexColor(%q) harus kembali ke fallback, dapat %q", c, got)
		}
	}
}

func TestSVGCharts_EscapesXSSAndHandlesEdgeCases(t *testing.T) {
	// Payload XSS pada nama akun & kategori + warna injeksi.
	evilName := `<script>alert("xss")</script>`
	evilColor := `#000000" onload="alert(1)`

	colSVG := string(RenderAccountColumnChartSVG([]db.AccountTotal{
		{AccountID: 1, AccountName: evilName, TotalIn: 100000, TotalOut: 50000},
	}))
	if strings.Contains(colSVG, "<script>") || strings.Contains(colSVG, "onload=") {
		t.Fatalf("column chart tidak aman dari XSS: %s", colSVG)
	}

	// Donut 0 data, 1 kategori (lingkaran penuh), dan banyak kategori dengan warna invalid jatuh ke fallback.
	emptyDonut := string(RenderDonutChartSVG(nil, "Kosong"))
	if !strings.Contains(emptyDonut, "Belum ada data") {
		t.Errorf("donut kosong harus tampil empty state")
	}

	singleDonut := string(RenderDonutChartSVG([]db.CategorySlice{
		{CategoryID: 1, Name: evilName, Color: evilColor, Total: 500000, Percent: 100},
	}, evilName))
	if strings.Contains(singleDonut, "<script>") || strings.Contains(singleDonut, "onload=") {
		t.Fatalf("donut chart tidak aman dari XSS/injeksi warna: %s", singleDonut)
	}
	if !strings.Contains(singleDonut, "<circle") {
		t.Errorf("donut 1 kategori harus memakai circle 360 derajat")
	}

	swatch := string(RenderColorSwatchSVG(evilColor))
	if strings.Contains(swatch, "onload=") || !strings.Contains(swatch, `fill="#94a3b8"`) {
		t.Errorf("swatch warna invalid harus pakai fallback aman: %s", swatch)
	}
}
