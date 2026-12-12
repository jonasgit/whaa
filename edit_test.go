package main

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestCreateDeletePortfolio adds a portfolio the way HEMAKTIE.EXE does and
// deletes it together with its transactions, leaving other portfolios alone.
func TestCreateDeletePortfolio(t *testing.T) {
	if dbFileName != "HEMAKTIE.sqlite" {
		t.Skip("needs the SQLite build")
	}
	path := filepath.Join(t.TempDir(), "HEMAKTIE.sqlite")
	w, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		// as made by whaa2sqlite
		`CREATE TABLE "Portföljer" ("PortföljID" INTEGER PRIMARY KEY AUTOINCREMENT, "Namn" VARCHAR(50), "Datum" DATETIME, "Ägare" VARCHAR(50), "Adress" VARCHAR(50), "Postadress" VARCHAR(50), "Kommun" VARCHAR(30), "Nummer" VARCHAR(50), "Ikon" INTEGER DEFAULT 0, "Anteckningar" TEXT)`,
		`CREATE TABLE "Affärer" ("AffärsID" INTEGER PRIMARY KEY AUTOINCREMENT, "PortföljID" INTEGER, "AktieID" INTEGER, "Pris" REAL, "Antal" REAL, "Typ" INTEGER, "Kommission" REAL, "Datum" DATETIME)`,
		`INSERT INTO "Portföljer" ("PortföljID", "Namn", "Ikon") VALUES (61, 'Kvar', 2)`,
		`INSERT INTO "Affärer" ("PortföljID", "AktieID", "Antal") VALUES (61, 1, 10)`,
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
	ctx := context.Background()

	f := PortfolioForm{Namn: "  Farmors aktier ", Agare: "Lisa", Adress: "Gatan 1\nc/o Olsson"}
	if errs := f.validate(); errs != nil {
		t.Fatal(errs)
	}
	id, err := createPortfolio(ctx, db, f)
	if err != nil {
		t.Fatal(err)
	}
	if id != 62 {
		t.Errorf("new PortföljID = %d, want 62", id)
	}
	var namn, adress string
	var kommun, datum, anteckningar sql.NullString
	var ikon int
	err = db.QueryRow(`SELECT "Namn", "Adress", "Kommun", "Datum", "Anteckningar", "Ikon" FROM "Portföljer" WHERE "PortföljID" = ?`, id).
		Scan(&namn, &adress, &kommun, &datum, &anteckningar, &ikon)
	if err != nil {
		t.Fatal(err)
	}
	if namn != "Farmors aktier" || adress != "Gatan 1\r\nc/o Olsson" || ikon != 0 {
		t.Errorf("got Namn %q, Adress %q, Ikon %d", namn, adress, ikon)
	}
	if kommun.Valid || datum.Valid || anteckningar.Valid {
		t.Errorf("empty fields should be NULL: Kommun %v, Datum %v, Anteckningar %v", kommun, datum, anteckningar)
	}

	for _, a := range []int{1, 2, 3} {
		if _, err := db.Exec(`INSERT INTO "Affärer" ("PortföljID", "AktieID", "Antal") VALUES (?, ?, 5)`, id, a); err != nil {
			t.Fatal(err)
		}
	}
	n, aff, err := portfolioInfo(ctx, db, id)
	if err != nil || n != "Farmors aktier" || aff != 3 {
		t.Errorf("portfolioInfo = %q, %d, %v", n, aff, err)
	}

	if err := deletePortfolio(ctx, db, id); err != nil {
		t.Fatal(err)
	}
	if err := deletePortfolio(ctx, db, id); err != errNoPortfolio {
		t.Errorf("second delete: %v, want errNoPortfolio", err)
	}
	count := func(q string) (c int) {
		t.Helper()
		if err := db.QueryRow(q).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return
	}
	if c := count(`SELECT count(*) FROM "Portföljer"`); c != 1 {
		t.Errorf("%d portfolios left, want 1", c)
	}
	if c := count(`SELECT count(*) FROM "Affärer" WHERE "PortföljID" = 61`); c != 1 {
		t.Errorf("other portfolio has %d transactions, want 1", c)
	}
	if c := count(`SELECT count(*) FROM "Affärer"`); c != 1 {
		t.Errorf("%d transactions left, want 1", c)
	}
}

func TestPortfolioFormValidate(t *testing.T) {
	f := PortfolioForm{Namn: " ", Kommun: strings.Repeat("ö", 31)}
	errs := f.validate()
	if len(errs) != 2 {
		t.Fatalf("got %q, want an error for Kommun and one for the missing name", errs)
	}
	f = PortfolioForm{Namn: strings.Repeat("å", 50)}
	if errs := f.validate(); errs != nil {
		t.Errorf("50 characters should fit Namn: %q", errs)
	}
}

// noID is a result without LastInsertId, like the ODBC driver's.
type noID struct{}

func (noID) LastInsertId() (int64, error) { return 0, errors.New("not implemented") }
func (noID) RowsAffected() (int64, error) { return 1, nil }

// TestLastIDFallback covers the path the ODBC driver takes: no
// LastInsertId, so the new row's counter is read back with Max().
func TestLastIDFallback(t *testing.T) {
	if dbFileName != "HEMAKTIE.sqlite" {
		t.Skip("needs the SQLite build")
	}
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "HEMAKTIE.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE "Portföljer" ("PortföljID" INTEGER PRIMARY KEY AUTOINCREMENT, "Namn" TEXT);
		INSERT INTO "Portföljer" VALUES (70, 'Senare'), (5, 'Ny')`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO "Portföljer" ("PortföljID", "Namn") VALUES (71, 'Ny')`); err != nil {
		t.Fatal(err)
	}
	// SQLite has no @@IDENTITY, so this also checks that a failing
	// @@IDENTITY falls through to Max().
	if id := lastID(ctx, tx, noID{}, "Portföljer", "PortföljID", `[Namn] = ?`, "Ny"); id != 71 {
		t.Errorf("lastID = %d, want 71", id)
	}
}
