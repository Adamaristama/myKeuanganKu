package web

import (
	"fmt"
	"html"
	"html/template"
	"math"
	"regexp"
	"strings"

	"my-keuangan/internal/db"
	"my-keuangan/internal/parser"
)

var (
	reHexColor    = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	fallbackPalet = []string{
		"#4f46e5", "#0ea5e9", "#10b981", "#f59e0b",
		"#ef4444", "#8b5cf6", "#ec4899", "#14b8a6",
	}
)

// IsValidHexColor memvalidasi warna hex ketat format #RRGGBB.
func IsValidHexColor(s string) bool {
	return reHexColor.MatchString(s)
}

// SafeHexColor mengembalikan s jika valid #RRGGBB, atau fallback.
func SafeHexColor(s, fallback string) string {
	if reHexColor.MatchString(s) {
		return s
	}
	return fallback
}

// ChartColorFor memilih warna valid kategori atau warna fallback berdasarkan indeks.
func ChartColorFor(color string, idx int) string {
	return SafeHexColor(color, fallbackPalet[idx%len(fallbackPalet)])
}

// RenderColorSwatchSVG merender indikator warna kecil via SVG tanpa inline style.
func RenderColorSwatchSVG(color string) template.HTML {
	c := SafeHexColor(color, "#94a3b8")
	return template.HTML(fmt.Sprintf(
		`<svg class="swatch" viewBox="0 0 14 14" width="14" height="14" aria-hidden="true"><rect x="1" y="1" width="12" height="12" rx="3" fill="%s"/></svg>`,
		c,
	))
}

// RenderDailyLineChartSVG merender grafik garis harian 3 arah (masuk, keluar, tabungan_investasi).
func RenderDailyLineChartSVG(points []db.DailyPoint) template.HTML {
	const (
		w      = 760.0
		h      = 240.0
		padL   = 62.0
		padR   = 20.0
		padT   = 26.0
		padB   = 34.0
		chartW = w - padL - padR
		chartH = h - padT - padB
	)

	var maxVal int64
	for _, p := range points {
		if p.In > maxVal {
			maxVal = p.In
		}
		if p.Out > maxVal {
			maxVal = p.Out
		}
		if p.Savings > maxVal {
			maxVal = p.Savings
		}
	}

	var b strings.Builder
	b.WriteString(`<svg class="chart-svg" viewBox="0 0 760 240" role="img" aria-label="Grafik garis transaksi harian">`)
	if len(points) == 0 || maxVal == 0 {
		b.WriteString(`<rect x="1" y="1" width="758" height="238" rx="10" fill="#f8fafc" stroke="#e2e8f0"/>`)
		b.WriteString(`<text x="380" y="124" text-anchor="middle" fill="#64748b" font-size="14">Belum ada transaksi pada bulan ini</text>`)
		b.WriteString(`</svg>`)
		return template.HTML(b.String())
	}

	// Grid horizontal 4 tingkat.
	for i := 0; i <= 4; i++ {
		ratio := float64(i) / 4.0
		y := padT + chartH*(1.0-ratio)
		val := int64(math.Round(float64(maxVal) * ratio))
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#e2e8f0" stroke-width="1"/>`, padL, y, w-padR, y)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="end" fill="#64748b" font-size="11">%s</text>`, padL-8, y+4, html.EscapeString(formatShortRupiah(val)))
	}

	// Label sumbu X (hari 1, 5, 10, 15, 20, 25, hari terakhir).
	n := len(points)
	xAt := func(idx int) float64 {
		if n <= 1 {
			return padL + chartW/2
		}
		return padL + (float64(idx)/float64(n-1))*chartW
	}
	yAt := func(v int64) float64 {
		return padT + chartH*(1.0-float64(v)/float64(maxVal))
	}
	for idx, p := range points {
		if p.Day == 1 || p.Day%5 == 0 || p.Day == n {
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="middle" fill="#64748b" font-size="11">%d</text>`, xAt(idx), h-12, p.Day)
		}
	}

	drawSeries := func(color string, pick func(db.DailyPoint) int64) {
		var pts strings.Builder
		for idx, p := range points {
			if idx > 0 {
				pts.WriteByte(' ')
			}
			fmt.Fprintf(&pts, "%.1f,%.1f", xAt(idx), yAt(pick(p)))
		}
		fmt.Fprintf(&b, `<polyline fill="none" stroke="%s" stroke-width="2.5" stroke-linejoin="round" stroke-linecap="round" points="%s"/>`, color, pts.String())
		for idx, p := range points {
			if v := pick(p); v > 0 {
				fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="3" fill="%s"/>`, xAt(idx), yAt(v), color)
			}
		}
	}

	drawSeries("#059669", func(p db.DailyPoint) int64 { return p.In })
	drawSeries("#dc2626", func(p db.DailyPoint) int64 { return p.Out })
	drawSeries("#4f46e5", func(p db.DailyPoint) int64 { return p.Savings })

	// Legenda atas.
	b.WriteString(`<circle cx="72" cy="11" r="4" fill="#059669"/><text x="80" y="15" fill="#334155" font-size="11">Pemasukan</text>`)
	b.WriteString(`<circle cx="162" cy="11" r="4" fill="#dc2626"/><text x="170" y="15" fill="#334155" font-size="11">Pengeluaran</text>`)
	b.WriteString(`<circle cx="262" cy="11" r="4" fill="#4f46e5"/><text x="270" y="15" fill="#334155" font-size="11">Tabungan &amp; Investasi</text>`)
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// RenderAccountColumnChartSVG merender column chart Pemasukan vs Pengeluaran per akun.
func RenderAccountColumnChartSVG(accounts []db.AccountTotal) template.HTML {
	const (
		w      = 760.0
		h      = 240.0
		padL   = 62.0
		padR   = 20.0
		padT   = 30.0
		padB   = 44.0
		chartW = w - padL - padR
		chartH = h - padT - padB
	)

	var maxVal int64
	for _, a := range accounts {
		if a.TotalIn > maxVal {
			maxVal = a.TotalIn
		}
		if a.TotalOut > maxVal {
			maxVal = a.TotalOut
		}
	}

	var b strings.Builder
	b.WriteString(`<svg class="chart-svg" viewBox="0 0 760 240" role="img" aria-label="Column chart pemasukan dan pengeluaran per akun">`)
	if len(accounts) == 0 || maxVal == 0 {
		b.WriteString(`<rect x="1" y="1" width="758" height="238" rx="10" fill="#f8fafc" stroke="#e2e8f0"/>`)
		b.WriteString(`<text x="380" y="124" text-anchor="middle" fill="#64748b" font-size="14">Belum ada transaksi per akun pada bulan ini</text>`)
		b.WriteString(`</svg>`)
		return template.HTML(b.String())
	}

	for i := 0; i <= 4; i++ {
		ratio := float64(i) / 4.0
		y := padT + chartH*(1.0-ratio)
		val := int64(math.Round(float64(maxVal) * ratio))
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#e2e8f0" stroke-width="1"/>`, padL, y, w-padR, y)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="end" fill="#64748b" font-size="11">%s</text>`, padL-8, y+4, html.EscapeString(formatShortRupiah(val)))
	}

	groupW := chartW / float64(len(accounts))
	barW := math.Min(34.0, (groupW-16.0)/2.0)
	if barW < 8 {
		barW = 8
	}

	for i, a := range accounts {
		cx := padL + groupW*(float64(i)+0.5)
		inH := (float64(a.TotalIn) / float64(maxVal)) * chartH
		outH := (float64(a.TotalOut) / float64(maxVal)) * chartH

		inX := cx - barW - 2
		outX := cx + 2
		inY := padT + chartH - inH
		outY := padT + chartH - outH

		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="4" fill="#059669"/>`, inX, inY, barW, inH)
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="4" fill="#dc2626"/>`, outX, outY, barW, outH)
		if a.TotalIn > 0 {
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="middle" fill="#065f46" font-size="10">%s</text>`, inX+barW/2, inY-4, html.EscapeString(formatShortRupiah(a.TotalIn)))
		}
		if a.TotalOut > 0 {
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="middle" fill="#991b1b" font-size="10">%s</text>`, outX+barW/2, outY-4, html.EscapeString(formatShortRupiah(a.TotalOut)))
		}
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="middle" fill="#334155" font-size="12">%s</text>`, cx, h-16, html.EscapeString(truncateLabel(a.AccountName, 16)))
	}

	b.WriteString(`<rect x="68" y="6" width="10" height="10" rx="2" fill="#059669"/><text x="83" y="15" fill="#334155" font-size="11">Pemasukan</text>`)
	b.WriteString(`<rect x="160" y="6" width="10" height="10" rx="2" fill="#dc2626"/><text x="175" y="15" fill="#334155" font-size="11">Pengeluaran</text>`)
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// RenderDonutChartSVG merender pie/donut chart kategori beserta total di tengah.
func RenderDonutChartSVG(slices []db.CategorySlice, centerTitle string) template.HTML {
	const (
		cx     = 110.0
		cy     = 110.0
		outerR = 88.0
		innerR = 54.0
	)

	var total int64
	for _, s := range slices {
		total += s.Total
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="donut-svg" viewBox="0 0 220 220" role="img" aria-label="%s">`, html.EscapeString(centerTitle))
	if len(slices) == 0 || total == 0 {
		b.WriteString(`<circle cx="110" cy="110" r="71" fill="none" stroke="#e2e8f0" stroke-width="34"/>`)
		b.WriteString(`<text x="110" y="114" text-anchor="middle" fill="#64748b" font-size="12">Belum ada data</text>`)
		b.WriteString(`</svg>`)
		return template.HTML(b.String())
	}

	if len(slices) == 1 {
		c := ChartColorFor(slices[0].Color, 0)
		fmt.Fprintf(&b, `<circle cx="110" cy="110" r="71" fill="none" stroke="%s" stroke-width="34"/>`, c)
	} else {
		startAngle := -math.Pi / 2
		for i, s := range slices {
			sweep := (float64(s.Total) / float64(total)) * 2 * math.Pi
			endAngle := startAngle + sweep
			largeArc := 0
			if sweep > math.Pi {
				largeArc = 1
			}
			x1 := cx + outerR*math.Cos(startAngle)
			y1 := cy + outerR*math.Sin(startAngle)
			x2 := cx + outerR*math.Cos(endAngle)
			y2 := cy + outerR*math.Sin(endAngle)
			x3 := cx + innerR*math.Cos(endAngle)
			y3 := cy + innerR*math.Sin(endAngle)
			x4 := cx + innerR*math.Cos(startAngle)
			y4 := cy + innerR*math.Sin(startAngle)

			c := ChartColorFor(s.Color, i)
			fmt.Fprintf(
				&b,
				`<path d="M %.2f %.2f A %.2f %.2f 0 %d 1 %.2f %.2f L %.2f %.2f A %.2f %.2f 0 %d 0 %.2f %.2f Z" fill="%s"/>`,
				x1, y1, outerR, outerR, largeArc, x2, y2, x3, y3, innerR, innerR, largeArc, x4, y4, c,
			)
			startAngle = endAngle
		}
	}

	fmt.Fprintf(&b, `<text x="110" y="105" text-anchor="middle" fill="#64748b" font-size="11">%s</text>`, html.EscapeString(centerTitle))
	fmt.Fprintf(&b, `<text x="110" y="124" text-anchor="middle" fill="#0f172a" font-size="12" font-weight="700">%s</text>`, html.EscapeString(parser.FormatRupiah(total)))
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

func formatShortRupiah(v int64) string {
	if v >= 1_000_000 {
		jt := float64(v) / 1_000_000.0
		if v%1_000_000 == 0 {
			return fmt.Sprintf("%djt", v/1_000_000)
		}
		return strings.ReplaceAll(fmt.Sprintf("%.1fjt", jt), ".", ",")
	}
	if v >= 1_000 {
		if v%1_000 == 0 {
			return fmt.Sprintf("%drb", v/1_000)
		}
		return strings.ReplaceAll(fmt.Sprintf("%.1frb", float64(v)/1_000.0), ".", ",")
	}
	return fmt.Sprintf("%d", v)
}

func truncateLabel(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
