package main

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func transTestDB(t *testing.T) *sql.DB {
	t.Helper()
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
		`CREATE TABLE "Portföljer" ("PortföljID" INTEGER PRIMARY KEY AUTOINCREMENT, "Namn" VARCHAR(50))`,
		`CREATE TABLE "Aktier" ("AktieID" INTEGER PRIMARY KEY AUTOINCREMENT, "Namn" VARCHAR(50))`,
		`CREATE TABLE "Affärer" ("AffärsID" INTEGER PRIMARY KEY AUTOINCREMENT, "PortföljID" INTEGER DEFAULT 0, "AktieID" INTEGER DEFAULT 0, "Pris" REAL DEFAULT 0, "Antal" REAL DEFAULT 0, "Typ" INTEGER DEFAULT 0, "Kommission" REAL DEFAULT 0, "Datum" DATETIME, "Anteckningar" TEXT, "Realiserad" BOOLEAN NOT NULL DEFAULT 0, "Ikon" INTEGER DEFAULT 0)`,
		`INSERT INTO "Portföljer" VALUES (1, 'Min'), (2, 'Annan')`,
		`INSERT INTO "Aktier" VALUES (10, 'Cloetta'), (11, 'Volvo B')`,
		// Min: 100 Cloetta bought, dividend on 100; 50 Volvo in the other portfolio.
		`INSERT INTO "Affärer" ("PortföljID", "AktieID", "Antal", "Typ", "Pris", "Datum") VALUES
			(1, 10, 100, 0, 80, '1995-01-02 00:00:00'), (1, 10, 100, 2, 2, '1995-05-01 00:00:00'), (2, 11, 50, 0, 100, '1995-01-02 00:00:00')`,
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
	t.Cleanup(func() { db.Close() })
	return db
}

func TestCreateTrans(t *testing.T) {
	db := transTestDB(t)
	ctx := context.Background()

	for _, c := range []struct {
		typ                 int64
		antal, pris, kom    string
		wantAntal, wantPris float64
		wantKom             float64
		wantIkon            int64
	}{
		{typSalj, "40", "95,50", "", -40, 95.5, 0, ikonNer},
		{typKop, "10", "90", "75", 10, 90, 75, ikonUpp},
		{typUtdelning, "70", "2,5", "", 70, 2.5, 0, ikonUtdelning},
		{typSplit, "-35", "", "", -35, 0, 0, ikonNer},
		{typFondemission, "7", "0", "", 7, 0, 0, ikonUpp},
	} {
		f := newTransForm(1, 10)
		f.Typ, f.Antal, f.Pris, f.Kommission, f.Datum = c.typ, c.antal, c.pris, c.kom, "1995-06-01"
		if errs, err := f.validate(ctx, db); err != nil || errs != nil {
			t.Fatalf("%s: %q %v", transTypeName(c.typ), errs, err)
		}
		id, err := createTrans(ctx, db, f)
		if err != nil {
			t.Fatal(err)
		}
		var antal, pris, kom float64
		var typ, ikon, pf, ak int64
		var datum string
		var realiserad bool
		var ant sql.NullString
		if err := db.QueryRow(`SELECT "PortföljID", "AktieID", "Antal", "Pris", "Kommission", "Typ", "Ikon", "Datum" || '', "Realiserad", "Anteckningar" FROM "Affärer" WHERE "AffärsID" = ?`, id).
			Scan(&pf, &ak, &antal, &pris, &kom, &typ, &ikon, &datum, &realiserad, &ant); err != nil {
			t.Fatal(err)
		}
		if pf != 1 || ak != 10 || antal != c.wantAntal || pris != c.wantPris || kom != c.wantKom || typ != c.typ ||
			ikon != c.wantIkon || datum != "1995-06-01 00:00:00" || realiserad || ant.Valid {
			t.Errorf("%s: got portf %d aktie %d antal %v pris %v kom %v typ %d ikon %d datum %q realiserad %v ant %v",
				transTypeName(c.typ), pf, ak, antal, pris, kom, typ, ikon, datum, realiserad, ant)
		}
	}

	// The new rows show up in the summary: 100 - 40 + 10 - 35 + 7 = 42 held.
	sum, err := loadSummary(ctx, db)
	if err == nil {
		for _, p := range sum.Portfolios {
			for _, h := range p.Innehav {
				if p.ID == 1 && h.AktieID == 10 && h.Antal != 42 {
					t.Errorf("summary holding = %v, want 42", h.Antal)
				}
			}
		}
	}
}

func TestTransFormValidate(t *testing.T) {
	db := transTestDB(t)
	for _, c := range []struct {
		edit func(*TransForm)
		want string
	}{
		{func(f *TransForm) { f.Antal = "0" }, "Antalet får inte vara 0!"},
		{func(f *TransForm) { f.Antal = "" }, "Antalet får inte vara 0!"},
		{func(f *TransForm) { f.Antal = "-5" }, "Antal ska vara större än 0"},
		{func(f *TransForm) { f.Antal = "x" }, "Antal ska vara ett tal"},
		{func(f *TransForm) { f.Pris = "-1" }, "Pris per styck"},
		{func(f *TransForm) { f.Kommission = "abc" }, "Omkostnader"},
		{func(f *TransForm) { f.Datum = "1995-13-01" }, "Ange ett datum"},
		{func(f *TransForm) { f.PortfoljID = 99 }, "Välj en portfölj"},
		{func(f *TransForm) { f.AktieID = 99 }, "Välj ett värdepapper"},
		{func(f *TransForm) { f.Typ = 6 }, "Välj typ av affär"},
		// Volvo is held in the other portfolio, not this one.
		{func(f *TransForm) { f.Typ, f.AktieID = typSalj, 11 }, "Du kan inte sälja aktier du inte innehar!"},
		// 100 held; the dividend row (another 100) does not count.
		{func(f *TransForm) { f.Typ, f.Antal = typSalj, "101" }, "Du kan inte sälja fler aktier än du har! (Du har 100.)"},
	} {
		f := newTransForm(1, 10)
		f.Antal = "10"
		c.edit(&f)
		errs, err := f.validate(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		if len(errs) != 1 || !strings.Contains(errs[0], c.want) {
			t.Errorf("got %q, want one error containing %q", errs, c.want)
		}
	}
	f := newTransForm(1, 10)
	f.Typ, f.Antal = typSalj, "100"
	if errs, _ := f.validate(context.Background(), db); errs != nil {
		t.Errorf("selling the whole holding: %q", errs)
	}
}

func TestDeleteTrans(t *testing.T) {
	db := transTestDB(t)
	ctx := context.Background()

	tr, portf, err := transInfo(ctx, db, 1)
	if err != nil || portf != 1 || tr.Aktie != "Cloetta" || tr.Typ != "Köp" {
		t.Fatalf("transInfo = %+v, %d, %v", tr, portf, err)
	}
	if err := deleteTrans(ctx, db, 1); err != nil {
		t.Fatal(err)
	}
	if err := deleteTrans(ctx, db, 1); !errors.Is(err, errNoTrans) {
		t.Errorf("second delete: %v, want errNoTrans", err)
	}
	if _, _, err := transInfo(ctx, db, 1); !errors.Is(err, errNoTrans) {
		t.Errorf("transInfo after delete: %v", err)
	}

	p, err := loadTrans(ctx, db, 1)
	if err != nil || len(p.Aktier) != 1 || len(p.Aktier[0].Affarer) != 1 {
		t.Fatalf("loadTrans = %+v, %v", p, err)
	}

	n, err := deleteStockTrans(ctx, db, 1, 10)
	if err != nil || n != 1 {
		t.Errorf("deleteStockTrans = %d, %v; want 1", n, err)
	}
	var left int
	if err := db.QueryRow(`SELECT count(*) FROM "Affärer"`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d transactions left, want 1 (Volvo in the other portfolio)", left)
	}
}

func TestUpdateTrans(t *testing.T) {
	db := transTestDB(t)
	ctx := context.Background()

	f := newTransForm(1, 10)
	f.Typ, f.Antal, f.Pris, f.Datum, f.Anteckningar = typSalj, "40", "95,5", "1995-06-01", "Nordnet-id: 77\nSÅLT"
	if errs, err := f.validate(ctx, db); err != nil || errs != nil {
		t.Fatal(errs, err)
	}
	id, err := createTrans(ctx, db, f)
	if err != nil {
		t.Fatal(err)
	}

	e, err := editTransForm(ctx, db, id)
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != id || e.PortfoljID != 1 || e.AktieID != 10 || e.Typ != typSalj || e.Antal != "40" || e.Pris != "95,5" || e.Kommission != "0" || e.Datum != "1995-06-01" || e.Anteckningar != "Nordnet-id: 77\nSÅLT" {
		t.Fatalf("form = %+v", e)
	}

	// The sale check leaves out the sale being changed: all 100 can be sold.
	e.Antal = "101"
	if errs, _ := e.validate(ctx, db); len(errs) != 1 || !strings.HasPrefix(errs[0], "Du kan inte sälja fler aktier än du har!") {
		t.Errorf("101: %q", errs)
	}
	e.Antal = "100"
	if errs, err := e.validate(ctx, db); err != nil || errs != nil {
		t.Fatalf("100: %q %v", errs, err)
	}

	// The type cannot be changed: a buy sent in is ignored and the sale is
	// kept. The notes lose the Nordnet line, which is kept.
	e.Typ, e.Antal, e.Kommission, e.Anteckningar = typKop, "5", "9", "köpt igen"
	if errs, err := e.validate(ctx, db); err != nil || errs != nil {
		t.Fatal(errs, err)
	}
	if err := updateTrans(ctx, db, e); err != nil {
		t.Fatal(err)
	}
	var antal, pris, kom float64
	var typ, ikon, pf, ak int64
	var ant string
	if err := db.QueryRow(`SELECT "PortföljID", "AktieID", "Antal", "Pris", "Kommission", "Typ", "Ikon", "Anteckningar" FROM "Affärer" WHERE "AffärsID" = ?`, id).
		Scan(&pf, &ak, &antal, &pris, &kom, &typ, &ikon, &ant); err != nil {
		t.Fatal(err)
	}
	if pf != 1 || ak != 10 || antal != -5 || pris != 95.5 || kom != 9 || typ != typSalj || ikon != transIkon(typSalj, -5) || ant != "Nordnet-id: 77\r\nköpt igen" {
		t.Errorf("row = %d %d %v %v %v %d %d %q", pf, ak, antal, pris, kom, typ, ikon, ant)
	}

	e.ID = 999
	if err := updateTrans(ctx, db, e); !errors.Is(err, errNoTrans) {
		t.Errorf("missing: %v", err)
	}
	if _, err := editTransForm(ctx, db, 999); !errors.Is(err, errNoTrans) {
		t.Errorf("missing form: %v", err)
	}
}
