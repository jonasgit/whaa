package main

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

const nnHead = "Id\tBokföringsdag\tAffärsdag\tLikviddag\tDepå\tTransaktionstyp\tVärdepapper\tISIN\tAntal\tKurs\tRänta\tTotal Avgift\tValuta\tBelopp\tValuta\tInköpsvärde\tValuta\tResultat\tValuta\tTotalt antal\tSaldo\tVäxlingskurs\tTransaktionstext\tMakuleringsdatum\tNotanummer\tVerifikationsnummer\tCourtage\tValuta\tReferensvalutakurs\tInitial låneränta"

// nnLine builds a row from the columns that matter here.
func nnLine(id, dag, typ, namn, isin, antal, kurs, avgift, valuta, belopp, inkop, text, verif, ref string) string {
	return strings.Join([]string{id, dag, dag, dag, "1234567", typ, namn, isin, antal, kurs, "", avgift, valuta, belopp, valuta,
		inkop, "SEK", "", "", "", "", "", text, "", "", verif, avgift, valuta, ref, ""}, "\t")
}

func nnFile(lines ...string) string { return nnHead + "\r\n" + strings.Join(lines, "\r\n") + "\r\n" }

func utf16le(s string) []byte {
	b := []byte{0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}

var nnSample = nnFile(
	nnLine("10", "2020-01-10", "KÖPT", "Exempel B", "SE0000000001", "100", "50,5", "39", "SEK", "-5089", "5089", "", "900", ""),
	nnLine("11", "2020-02-03", "INLÄGG VP", "Exempel B", "SE0000000001", "20", "0", "", "SEK", "0", "", "TRANSFER FROM BANK", "901", ""),
	nnLine("12", "2020-03-02", "UTDELNING", "Exempel B", "SE0000000001", "120", "2", "", "SEK", "240", "", "Utdelning 2 SEK/aktie", "902", ""),
	nnLine("13", "2020-03-02", "PRELSKATT UTD", "Exempel B", "SE0000000001", "120", "", "", "SEK", "-72", "", "Utdelning 2 SEK/aktie", "902", ""),
	nnLine("14", "2020-04-01", "SPLIT UTTAG VP", "Exempel B", "SE0000000001", "120", "0", "", "SEK", "0", "", "Split 2:1", "903", ""),
	nnLine("15", "2020-04-01", "SPLIT INLÄGG VP", "Exempel B", "SE0000000002", "240", "", "", "SEK", "0", "", "Split 2:1", "903", ""),
	nnLine("16", "2020-05-04", "SÅLT", "Exempel B", "SE0000000002", "40", "30", "19", "SEK", "1181", "", "", "904", ""),
	nnLine("17", "2020-06-01", "KÖPT", "Utland Inc", "US0000000001", "10", "20", "1", "USD", "-201", "201", "", "905", "9,5"),
	nnLine("18", "2020-06-02", "INSÄTTNING", "", "", "", "", "", "SEK", "1000", "", "", "906", ""),
	nnLine("19", "2020-07-01", "TECKNING INLÄGG VP", "Exempel BTA", "SE0000000003", "10", "25", "", "SEK", "-250", "250", "Teckning", "907", ""),
	nnLine("20", "2020-07-01", "TECKNING LIKVID", "Exempel BTA", "SE0000000003", "10", "25", "", "SEK", "-250", "", "Teckning", "908", ""),
	nnLine("21", "2020-08-01", "BYTE UTTAG VP", "Exempel BTA", "SE0000000003", "10", "0", "", "SEK", "0", "", "Byte", "909", ""),
	nnLine("22", "2020-08-01", "BYTE INLÄGG VP", "Exempel B", "SE0000000002", "10", "0", "", "SEK", "0", "250", "Byte", "909", ""),
)

func TestDecodeExport(t *testing.T) {
	for _, b := range [][]byte{utf16le(nnSample), []byte("\xEF\xBB\xBF" + nnSample), []byte(nnSample)} {
		s, err := decodeExport(b)
		if err != nil || s != nnSample {
			t.Fatalf("decode: %v", err)
		}
	}
	if _, err := parseExport("a\tb\r\n1\t2\r\n"); err == nil || !strings.Contains(err.Error(), "Id") {
		t.Errorf("wrong file: %v", err)
	}
}

func TestMapRows(t *testing.T) {
	rows, err := parseExport(nnSample)
	if err != nil {
		t.Fatal(err)
	}
	items := mapRows(rows)
	type want struct {
		status           string
		typ              int64
		antal, pris, kom float64
		ids, note, inf   string
	}
	wants := []want{
		{importNy, typKop, 100, 50.5, 39, "10", "", ""},
		{importNy, typKop, 20, 0, 0, "11", "TRANSFER FROM BANK", "inget anskaffningsvärde"},
		{importNy, typUtdelning, 120, 2, 0, "12,13", "Preliminärskatt −72 SEK", ""},
		{importNy, typSplit, 120, 0, 0, "14,15", "Split 2:1", ""},
		{importNy, typSalj, -40, 30, 19, "16", "", ""},
		{importNy, typKop, 10, 190, 9.5, "17", "Kurs 20 USD, valutakurs 9,5", ""},
		{importHoppar, 0, 0, 0, 0, "18", "", "ingen affär i ett värdepapper"},
		{importNy, typNyemission, 10, 25, 0, "19", "", ""},
		{importHoppar, 0, 0, 0, 0, "20", "", "betalning för teckningen (se TECKNING INLÄGG VP)"},
		{importNy, typSalj, -10, 25, 0, "21", "", ""}, // the BTA's cost moves to the shares
		{importNy, typKop, 10, 25, 0, "22", "", ""},
	}
	if len(items) != len(wants) {
		t.Fatalf("%d items, want %d", len(items), len(wants))
	}
	for i, w := range wants {
		it := items[i]
		if it.Status != w.status || it.Info != w.inf || strings.Join(it.IDs, ",") != w.ids {
			t.Errorf("%d: %s %q %v, want %s %q %s", i, it.Status, it.Info, it.IDs, w.status, w.inf, w.ids)
			continue
		}
		if it.Status != importNy {
			continue
		}
		if it.Typ != w.typ || math.Abs(it.Antal-w.antal) > 1e-9 || math.Abs(it.Pris-w.pris) > 1e-9 || math.Abs(it.Kommission-w.kom) > 1e-9 {
			t.Errorf("%d: %s %v à %v + %v, want %s %v à %v + %v", i, transTypeName(it.Typ), it.Antal, it.Pris, it.Kommission, transTypeName(w.typ), w.antal, w.pris, w.kom)
		}
		if !strings.HasPrefix(it.Anteckningar, "Nordnet-id: "+strings.ReplaceAll(w.ids, ",", ", ")+"\r\n") || !strings.Contains(it.Anteckningar, w.note) {
			t.Errorf("%d: notes %q", i, it.Anteckningar)
		}
	}
}

func importTestDB(t *testing.T) *sql.DB {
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
		`CREATE TABLE "Aktier" ("AktieID" INTEGER PRIMARY KEY AUTOINCREMENT, "ListID" INTEGER DEFAULT 0, "BranchID" INTEGER DEFAULT 0, "Namn" VARCHAR(50), "Typ" REAL DEFAULT 0, "Tag" VARCHAR(20), "Anteckningar" TEXT, "Svensk" BOOLEAN NOT NULL DEFAULT 0, "LarmUpp" REAL DEFAULT 0, "LarmNer" REAL DEFAULT 0, "Uppdateras" BOOLEAN NOT NULL DEFAULT 0)`,
		`CREATE TABLE "Affärer" ("AffärsID" INTEGER PRIMARY KEY AUTOINCREMENT, "PortföljID" INTEGER DEFAULT 0, "AktieID" INTEGER DEFAULT 0, "Pris" REAL DEFAULT 0, "Antal" REAL DEFAULT 0, "Typ" INTEGER DEFAULT 0, "Kommission" REAL DEFAULT 0, "Datum" DATETIME, "Anteckningar" TEXT, "Realiserad" BOOLEAN NOT NULL DEFAULT 0, "Ikon" INTEGER DEFAULT 0)`,
		`INSERT INTO "Portföljer" VALUES (1, 'Depå'), (2, 'Annan')`,
		// Utland Inc exists under another name with the ISIN as Tag.
		`INSERT INTO "Aktier" ("AktieID", "Namn", "Tag") VALUES (5, 'UTLAND', 'US0000000001')`,
		// The first buy was typed in by hand.
		`INSERT INTO "Affärer" ("PortföljID", "AktieID", "Antal", "Typ", "Pris", "Datum") VALUES (1, 6, 100, 0, 50.5, '2020-01-10 00:00:00')`,
		`INSERT INTO "Aktier" ("AktieID", "Namn") VALUES (6, 'exempel b')`,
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

func TestImport(t *testing.T) {
	db := importTestDB(t)
	ctx := context.Background()
	lines := strings.Split(strings.TrimSpace(nnSample), "\r\n")
	older := strings.Join(lines[:8], "\r\n") + "\r\n" // up to the split's second row

	p, err := planImport(ctx, db, 1, []string{older})
	if err != nil {
		t.Fatal(err)
	}
	if p.Antal[importNy] != 4 || p.Antal[importFinns] != 1 || len(p.NyaAktier) != 0 {
		t.Fatalf("first plan: %v %v", p.Antal, p.NyaAktier)
	}
	if it := p.Items[0]; it.Status != importFinns || it.Info != "inlagd utan Nordnet-id" {
		t.Errorf("hand-typed buy: %+v", it)
	}
	if n, err := runImport(ctx, db, p); err != nil || n != 4 {
		t.Fatalf("first import: %d %v", n, err)
	}

	// The updated export: only what is new is imported; Exempel BTA is
	// created.
	p, err = planImport(ctx, db, 1, []string{nnSample})
	if err != nil {
		t.Fatal(err)
	}
	if p.Antal[importNy] != 4 || p.Antal[importFinns] != 5 || p.Antal[importHoppar] != 2 || strings.Join(p.NyaAktier, ",") != "Exempel BTA" {
		t.Fatalf("second plan: %v %v", p.Antal, p.NyaAktier)
	}
	if n, err := runImport(ctx, db, p); err != nil || n != 4 {
		t.Fatalf("second import: %d %v", n, err)
	}
	if p, _ = planImport(ctx, db, 1, []string{nnSample}); p.Antal[importNy] != 0 {
		t.Errorf("third plan: %v", p.Antal)
	}
	// Nordnet ids are found in every portfolio; a transaction typed in by
	// hand only in the portfolio imported into.
	if p, _ = planImport(ctx, db, 2, []string{nnSample}); p.Antal[importNy] != 1 || p.Items[0].Status != importNy {
		t.Errorf("other portfolio: %v", p.Antal)
	}

	var tag sql.NullString
	var svensk bool
	if err := db.QueryRow(`SELECT "Tag", "Svensk" FROM "Aktier" WHERE "Namn" = 'Exempel BTA'`).Scan(&tag, &svensk); err != nil || tag.String != "SE0000000003" || !svensk {
		t.Errorf("new security: %v %v %v", tag, svensk, err)
	}
	var aktie int64
	var pris, kom float64
	if err := db.QueryRow(`SELECT "AktieID", "Pris", "Kommission" FROM "Affärer" WHERE "Anteckningar" LIKE 'Nordnet-id: 17%'`).Scan(&aktie, &pris, &kom); err != nil || aktie != 5 || pris != 190 || kom != 9.5 {
		t.Errorf("USD buy: %d %v %v %v", aktie, pris, kom, err)
	}
	var antal float64
	if err := db.QueryRow(`SELECT Sum("Antal") FROM "Affärer" WHERE "AktieID" = 6 AND "Typ" <> 2`).Scan(&antal); err != nil || antal != 210 {
		t.Errorf("Exempel B holding: %v %v", antal, err)
	}
}
