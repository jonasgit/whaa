package main

import (
	"html/template"
	"math"
	"strconv"
	"strings"
	"time"
)

var funcs = template.FuncMap{
	"kr":    func(f float64) string { return swedish(f, 0) },
	"kr2":   func(f float64) string { return swedish(f, 2) },
	"num":   formatQty,
	"pct":   func(f float64) string { return swedish(f, 1) + " %" },
	"date":  formatDate,
	"int64": func(i int) int64 { return int64(i) },
	"float": func(i int64) float64 { return float64(i) },
	"sign": func(f float64) string {
		switch {
		case f > 0.005:
			return "pos"
		case f < -0.005:
			return "neg"
		}
		return ""
	},
}

// swedish formats f with a non-breaking thin space between thousands and a
// decimal comma: 1 234 567,89.
func swedish(f float64, decimals int) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "–"
	}
	s := strconv.FormatFloat(math.Abs(f), 'f', decimals, 64)
	intPart, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	if f < 0 && strings.Trim(s, "0.") != "" {
		b.WriteString("−")
	}
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteString(" ")
		}
		b.WriteRune(r)
	}
	if frac != "" {
		b.WriteString(",")
		b.WriteString(frac)
	}
	return b.String()
}

// formatQty shows whole numbers of shares without decimals.
func formatQty(f float64) string {
	if f == math.Trunc(f) {
		return swedish(f, 0)
	}
	return strings.TrimRight(strings.TrimRight(swedish(f, 4), "0"), ",")
}

func formatDate(t time.Time) string {
	if t.IsZero() {
		return "–"
	}
	return t.Format("2006-01-02")
}
