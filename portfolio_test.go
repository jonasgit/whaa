package main

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"testing"
)

// TestSummary checks the average-cost bookkeeping on a small SQLite
// database with the HEMAKTIE schema. It runs on every build except
// 32-bit Windows, which has no SQLite driver.
func TestSummary(t *testing.T) {
	if dbFileName != "HEMAKTIE.sqlite" {
		t.Skip("needs the SQLite build")
	}
	path := filepath.Join(t.TempDir(), "HEMAKTIE.sqlite")
	w, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`CREATE TABLE "Portföljer" ("PortföljID" INTEGER PRIMARY KEY, "Namn" TEXT, "Datum" DATETIME, "Ägare" TEXT, "Anteckningar" TEXT)`,
		`CREATE TABLE "Aktier" ("AktieID" INTEGER PRIMARY KEY, "Namn" TEXT, "Tag" TEXT)`,
		`CREATE TABLE "Kurser" ("KursID" INTEGER PRIMARY KEY, "AktieID" INTEGER, "Datum" DATETIME, "Kurs" REAL, "Typ" INTEGER)`,
		`CREATE TABLE "Affärer" ("AffärsID" INTEGER PRIMARY KEY, "PortföljID" INTEGER, "AktieID" INTEGER, "Pris" REAL, "Antal" REAL, "Typ" INTEGER, "Kommission" REAL, "Datum" DATETIME)`,
		`INSERT INTO "Portföljer" VALUES (1, 'Test', NULL, 'Ägaren', NULL)`,
		`INSERT INTO "Aktier" VALUES (10, 'Ericsson B', 'LME  B'), (11, 'Utan kurs', NULL)`,
		`INSERT INTO "Kurser" VALUES (1, 10, '1995-01-01 00:00:00', 50, 0), (2, 10, '1995-06-01 00:00:00', 60, 0), (3, 10, '1995-03-01 00:00:00', 99, 0)`,
		`INSERT INTO "Affärer" VALUES
			(1, 1, 10, 170, 50, 0, 150, '1990-12-31 00:00:00'),  -- buy 50 @170 + 150
			(2, 1, 10, 476, -30, 1, 185, '1995-04-10 00:00:00'), -- sell 30 @476 - 185
			(3, 1, 10, 0, 60, 3, 0, '1995-06-16 00:00:00'),      -- split: +60
			(4, 1, 10, 2, 80, 2, 0, '1995-07-01 00:00:00'),      -- dividend 2 × 80
			(5, 1, 11, 10, 5, 0, 0, '1995-01-01 00:00:00')`,
	} {
		if _, err := w.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	w.Close()

	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sum, err := loadSummary(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Portfolios) != 1 {
		t.Fatalf("got %d portfolios, want 1", len(sum.Portfolios))
	}
	p := sum.Portfolios[0]
	near := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-6 {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	// 50 shares cost 8650 (173 each); 30 sold for 14280-185 = 14095,
	// realising 14095 - 30×173 = 8905; 20 left cost 3460, +60 from the split.
	near("Realiserat", p.Realiserat, 8905)
	near("Utdelning", p.Utdelning, 160)
	if len(p.Innehav) != 2 {
		t.Fatalf("got %d holdings, want 2", len(p.Innehav))
	}
	h := p.Innehav[0]
	near("Antal", h.Antal, 80)
	near("Anskaffat", h.Anskaffat, 3460)
	near("Kurs (latest by date)", h.Kurs, 60)
	near("Varde", h.Varde, 4800)
	near("Orealiserat", h.Orealiserat, 1340)
	if u := p.Innehav[1]; u.HarKurs || u.Varde != 50 {
		t.Errorf("holding without quote: HarKurs=%v Varde=%v, want false, 50 (cost)", u.HarKurs, u.Varde)
	}
	if p.Agare != "Ägaren" {
		t.Errorf("Agare = %q", p.Agare)
	}
}

func TestSwedish(t *testing.T) {
	for _, c := range []struct {
		f    float64
		d    int
		want string
	}{
		{1234567.891, 2, "1 234 567,89"},
		{-1234, 0, "−1 234"},
		{-0.001, 0, "0"},
		{999, 0, "999"},
	} {
		if got := swedish(c.f, c.d); got != c.want {
			t.Errorf("swedish(%v, %d) = %q, want %q", c.f, c.d, got, c.want)
		}
	}
}
