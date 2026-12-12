package main

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// stockTestDB makes a SQLite database with the tables the stock code uses,
// as whaa2sqlite creates them.
func stockTestDB(t *testing.T) *sql.DB {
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
		`CREATE TABLE "Portföljer" ("PortföljID" INTEGER PRIMARY KEY AUTOINCREMENT, "Namn" VARCHAR(50))`,
		`CREATE TABLE "Aktier" ("AktieID" INTEGER PRIMARY KEY AUTOINCREMENT, "ListID" INTEGER DEFAULT 0, "BranchID" INTEGER DEFAULT 0, "Namn" VARCHAR(50), "Typ" REAL DEFAULT 0, "Tag" VARCHAR(20), "Anteckningar" TEXT, "Svensk" BOOLEAN NOT NULL DEFAULT 1, "LarmUpp" REAL DEFAULT 0, "LarmNer" REAL DEFAULT 0, "Uppdateras" BOOLEAN NOT NULL DEFAULT 0)`,
		`CREATE TABLE "Kurser" ("KursID" INTEGER PRIMARY KEY AUTOINCREMENT, "AktieID" INTEGER DEFAULT 0, "Datum" DATETIME, "Kurs" REAL DEFAULT 0, "Typ" INTEGER DEFAULT 0)`,
		`CREATE TABLE "Affärer" ("AffärsID" INTEGER PRIMARY KEY AUTOINCREMENT, "PortföljID" INTEGER, "AktieID" INTEGER, "Antal" REAL, "Typ" INTEGER)`,
		`CREATE TABLE "Listor" ("ListID" INTEGER PRIMARY KEY AUTOINCREMENT, "Beteckning" VARCHAR(50))`,
		`CREATE TABLE "Branch" ("BranchID" INTEGER PRIMARY KEY AUTOINCREMENT, "Beteckning" VARCHAR(50))`,
		`INSERT INTO "Listor" VALUES (2, 'A-listan')`,
		`INSERT INTO "Branch" VALUES (14, 'Läkemedel')`,
		`INSERT INTO "Portföljer" VALUES (1, 'Min')`,
		`INSERT INTO "Aktier" ("AktieID", "Namn") VALUES (45, 'ASTRA B'), (20, 'Cloetta')`,
		`INSERT INTO "Kurser" ("AktieID", "Kurs") VALUES (45, 100), (20, 50)`,
		// ASTRA B is held; Cloetta was sold, and its dividend row (Typ 2)
		// does not count as a holding.
		`INSERT INTO "Affärer" ("PortföljID", "AktieID", "Antal", "Typ") VALUES (1, 45, 80, 0), (1, 20, 100, 0), (1, 20, 100, 2), (1, 20, -100, 1)`,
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

func TestCreateStock(t *testing.T) {
	db := stockTestDB(t)
	ctx := context.Background()

	f := newStockForm()
	f.Namn, f.Tag, f.Typ, f.ListID, f.BranchID = " Getinge B ", "GETI B", 0, 2, 14
	f.Uppdateras, f.LarmUpp, f.LarmNer = true, "120,50", ""
	if errs, err := f.validate(ctx, db); err != nil || errs != nil {
		t.Fatal(errs, err)
	}
	id, err := createStock(ctx, db, f)
	if err != nil {
		t.Fatal(err)
	}
	var namn, tag string
	var anteckningar sql.NullString
	var listID, branchID int64
	var typ, larmUpp, larmNer float64
	var svensk, uppd bool
	err = db.QueryRow(`SELECT "Namn", "Tag", "Anteckningar", "ListID", "BranchID", "Typ", "LarmUpp", "LarmNer", "Svensk", "Uppdateras" FROM "Aktier" WHERE "AktieID" = ?`, id).
		Scan(&namn, &tag, &anteckningar, &listID, &branchID, &typ, &larmUpp, &larmNer, &svensk, &uppd)
	if err != nil {
		t.Fatal(err)
	}
	if namn != "Getinge B" || tag != "GETI B" || anteckningar.Valid || listID != 2 || branchID != 14 ||
		typ != 0 || larmUpp != 120.5 || larmNer != 0 || !svensk || !uppd {
		t.Errorf("got %q %q %v list %d branch %d typ %v larm %v/%v svensk %v uppd %v",
			namn, tag, anteckningar, listID, branchID, typ, larmUpp, larmNer, svensk, uppd)
	}

	// No list or sector is stored as -1, like the original.
	g := newStockForm()
	g.Namn, g.Typ = "Generalindex", 1
	if errs, err := g.validate(ctx, db); err != nil || errs != nil {
		t.Fatal(errs, err)
	}
	id, err = createStock(ctx, db, g)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT "ListID", "BranchID", "Typ" FROM "Aktier" WHERE "AktieID" = ?`, id).Scan(&listID, &branchID, &typ); err != nil {
		t.Fatal(err)
	}
	if listID != -1 || branchID != -1 || typ != 1 {
		t.Errorf("got list %d branch %d typ %v, want -1 -1 1", listID, branchID, typ)
	}
}

func TestStockFormValidate(t *testing.T) {
	db := stockTestDB(t)
	for _, c := range []struct {
		edit func(*StockForm)
		want string
	}{
		{func(f *StockForm) { f.Namn = "astra b" }, "Du har redan ett värdepapper som heter 'astra b'."},
		{func(f *StockForm) { f.LarmUpp, f.LarmNer = "10", "20" }, "Den övre larmgränsen kan inte vara mindre än den lägre!"},
		{func(f *StockForm) { f.LarmNer = "abc" }, "under noteringen ska vara ett tal"},
		{func(f *StockForm) { f.Tag = strings.Repeat("x", 21) }, "Identifikation får vara högst 20"},
		{func(f *StockForm) { f.Typ = 5 }, "Välj en typ"},
		{func(f *StockForm) { f.ListID = 99 }, "Listan finns inte"},
		{func(f *StockForm) { f.Namn = "" }, "Ange ett namn"},
	} {
		f := newStockForm()
		f.Namn = "Ny"
		c.edit(&f)
		errs, err := f.validate(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		if len(errs) != 1 || !strings.Contains(errs[0], c.want) {
			t.Errorf("got %q, want one error containing %q", errs, c.want)
		}
	}
	// An upper alarm of 0 is off, so a lower alarm alone is fine.
	f := newStockForm()
	f.Namn, f.LarmUpp, f.LarmNer = "Ny", "0", "5"
	if errs, _ := f.validate(context.Background(), db); errs != nil {
		t.Errorf("lower alarm alone: %q", errs)
	}
}

func TestDeleteStock(t *testing.T) {
	db := stockTestDB(t)
	ctx := context.Background()

	// Held (80 shares): refused.
	if err := deleteStock(ctx, db, 45); !errors.Is(err, errStockHeld) {
		t.Errorf("delete ASTRA B: %v, want errStockHeld", err)
	}
	// Sold; the dividend row (Antal 100) does not count.
	stocks, err := loadStocks(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stocks {
		if want := s.ID == 20; s.Raderbar != want {
			t.Errorf("%s: Raderbar = %v, want %v", s.Namn, s.Raderbar, want)
		}
	}

	// It goes with its prices; its transactions stay.
	if err := deleteStock(ctx, db, 20); err != nil {
		t.Fatal(err)
	}
	if err := deleteStock(ctx, db, 20); !errors.Is(err, errNoStock) {
		t.Errorf("second delete: %v, want errNoStock", err)
	}
	count := func(q string) (c int) {
		t.Helper()
		if err := db.QueryRow(q).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return
	}
	if c := count(`SELECT count(*) FROM "Kurser" WHERE "AktieID" = 20`); c != 0 {
		t.Errorf("%d prices left for the deleted stock", c)
	}
	if c := count(`SELECT count(*) FROM "Kurser"`); c != 1 {
		t.Errorf("%d prices left, want 1 (ASTRA B)", c)
	}
	if c := count(`SELECT count(*) FROM "Affärer" WHERE "AktieID" = 20`); c != 3 {
		t.Errorf("%d transactions left for the deleted stock, want 3 (kept, as in the original)", c)
	}
}
