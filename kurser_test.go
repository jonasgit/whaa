package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func kursTestDB(t *testing.T) *sql.DB {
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
		`CREATE TABLE "Aktier" ("AktieID" INTEGER PRIMARY KEY AUTOINCREMENT, "Namn" VARCHAR(50))`,
		`CREATE TABLE "Kurser" ("KursID" INTEGER PRIMARY KEY AUTOINCREMENT, "AktieID" INTEGER DEFAULT 0, "Datum" DATETIME, "Kurs" REAL DEFAULT 0, "Högsta" REAL DEFAULT 0, "Lägsta" REAL DEFAULT 0, "Volym" INTEGER DEFAULT 0, "Typ" INTEGER DEFAULT 0)`,
		`INSERT INTO "Aktier" VALUES (10, 'Volvo B'), (11, 'astra A'), (12, 'Cloetta')`,
		`INSERT INTO "Kurser" VALUES (1, 10, '1995-06-01 00:00:00', 100, 0, 0, 2500, 0), (2, 10, '1995-06-16 00:00:00', 0, 4, 1, 0, 1)`,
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

func TestCreateKurs(t *testing.T) {
	db := kursTestDB(t)
	ctx := context.Background()

	f := newKursForm(10)
	f.Datum, f.Kurs = "1995-06-20", " 98,50 "
	if errs := f.validate(); errs != nil {
		t.Fatal(errs)
	}
	id, err := createKurs(ctx, db, f)
	if err != nil {
		t.Fatal(err)
	}
	var aktie, typ int64
	var kurs float64
	var datum string
	var hog, lag, vol sql.NullFloat64
	if err := db.QueryRow(`SELECT "AktieID", "Datum" || '', "Kurs", "Högsta", "Lägsta", "Volym", "Typ" FROM "Kurser" WHERE "KursID" = ?`, id).
		Scan(&aktie, &datum, &kurs, &hog, &lag, &vol, &typ); err != nil {
		t.Fatal(err)
	}
	if aktie != 10 || datum != "1995-06-20 00:00:00" || kurs != 98.5 || typ != 0 || hog.Valid || lag.Valid || vol.Valid {
		t.Errorf("row = %d %q %v %v %v %v %d", aktie, datum, kurs, hog, lag, vol, typ)
	}

	// A second price on the same date is stored too, as in the original.
	if _, err := createKurs(ctx, db, f); err != nil {
		t.Fatal(err)
	}

	s, err := loadKurser(ctx, db, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, k := range s.Kurser {
		got = append(got, k.ID)
	}
	if want := []int64{id + 1, id, 2, 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v (newest first)", got, want)
	}
	if b := s.Kurser[2].Beskrivning(); b != "Split 4:1" {
		t.Errorf("split = %q", b)
	}
	if !s.Kurser[3].HarVolym || s.Kurser[3].Volym != 2500 || s.Kurser[3].Beskrivning() != "" {
		t.Errorf("price row = %+v", s.Kurser[3])
	}

	if _, err := loadKurser(ctx, db, 99); !errors.Is(err, errNoStockKurs) {
		t.Errorf("missing stock: %v", err)
	}
}

func TestKursFormValidate(t *testing.T) {
	for _, c := range []struct {
		datum, kurs string
		ok          bool
	}{
		{"1995-06-20", "12", true},
		{"1995-06-20", "12.5", true},
		{"1995-06-20", "1 234,5", true},
		{"1995-06-20", "", false},
		{"1995-06-20", "0", false},
		{"1995-06-20", "-3", false},
		{"1995-06-20", "abc", false},
		{"", "12", false},
		{"1995-02-30", "12", false},
	} {
		f := KursForm{AktieID: 1, Datum: c.datum, Kurs: c.kurs}
		if errs := f.validate(); (errs == nil) != c.ok {
			t.Errorf("%q %q: %q", c.datum, c.kurs, errs)
		}
	}
}

func TestNextStock(t *testing.T) {
	db := kursTestDB(t)
	ctx := context.Background()
	// Name order, ignoring case: astra A (11), Cloetta (12), Volvo B (10),
	// and then the first again.
	for id, want := range map[int64]int64{11: 12, 12: 10, 10: 11, 99: 0} {
		if got, err := nextStock(ctx, db, id); err != nil || got != want {
			t.Errorf("after %d: %d %v, want %d", id, got, err, want)
		}
	}
}

func TestUpdateKurs(t *testing.T) {
	db := kursTestDB(t)
	ctx := context.Background()

	k, err := kursInfo(ctx, db, 1)
	if err != nil {
		t.Fatal(err)
	}
	f := editKursForm(k)
	if f.AktieID != 10 || f.Datum != "1995-06-01" || f.Kurs != "100" || k.Namn != "Volvo B" {
		t.Fatalf("form = %+v, name %q", f, k.Namn)
	}
	f.Datum, f.Kurs = "1995-06-02", "101,25"
	if errs := f.validate(); errs != nil {
		t.Fatal(errs)
	}
	if err := updateKurs(ctx, db, 1, f); err != nil {
		t.Fatal(err)
	}
	var datum string
	var kurs, vol float64
	var aktie, typ int64
	if err := db.QueryRow(`SELECT "AktieID", "Datum" || '', "Kurs", "Volym", "Typ" FROM "Kurser" WHERE "KursID" = 1`).Scan(&aktie, &datum, &kurs, &vol, &typ); err != nil {
		t.Fatal(err)
	}
	// Only Datum and Kurs change, as with the original's Edit/Update.
	if aktie != 10 || datum != "1995-06-02 00:00:00" || kurs != 101.25 || vol != 2500 || typ != 0 {
		t.Errorf("row = %d %q %v %v %d", aktie, datum, kurs, vol, typ)
	}

	// A split cannot be changed.
	if err := updateKurs(ctx, db, 2, f); !errors.Is(err, errKursLocked) {
		t.Errorf("split: %v", err)
	}
	if err := updateKurs(ctx, db, 99, f); !errors.Is(err, errNoKurs) {
		t.Errorf("missing: %v", err)
	}
}

func TestDeleteKurs(t *testing.T) {
	db := kursTestDB(t)
	ctx := context.Background()

	split, err := kursInfo(ctx, db, 2)
	if err != nil {
		t.Fatal(err)
	}
	price, err := kursInfo(ctx, db, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(split.Fraga(), "Du är på väg att ta bort en split.") || price.Fraga() != "Är du säker på att du vill ta bort den markerade kursen?" {
		t.Errorf("questions: %q / %q", split.Fraga(), price.Fraga())
	}

	for _, id := range []int64{2, 1} {
		if err := deleteKurs(ctx, db, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := deleteKurs(ctx, db, 1); !errors.Is(err, errNoKurs) {
		t.Errorf("again: %v", err)
	}
	if _, err := kursInfo(ctx, db, 1); !errors.Is(err, errNoKurs) {
		t.Errorf("info: %v", err)
	}
}

func TestCreateKursNext(t *testing.T) {
	db := kursTestDB(t)
	a := &app{db: db, tmpl: template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")), token: "t"}
	post := func(stock int64, v url.Values) *httptest.ResponseRecorder {
		v.Set("token", "t")
		r := httptest.NewRequest("POST", fmt.Sprintf("/aktier/%d/kurser", stock), strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.SetPathValue("id", fmt.Sprint(stock))
		w := httptest.NewRecorder()
		a.createKurs(w, r)
		return w
	}
	count := func() (n int) {
		if err := db.QueryRow(`SELECT COUNT(*) FROM "Kurser"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// "Nästa" with no price: on to the next security, nothing saved; after
	// the last security (Volvo B) comes the first (astra A).
	w := post(10, url.Values{"datum": {"1995-07-03"}, "kurs": {" "}, "nasta": {"1"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/aktier/11/kurser/ny?datum=1995-07-03" || count() != 2 {
		t.Errorf("skip: %d %q, %d rows", w.Code, w.Header().Get("Location"), count())
	}
	// With a price it saves and goes on.
	w = post(11, url.Values{"datum": {"1995-07-03"}, "kurs": {"12,5"}, "nasta": {"1"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/aktier/12/kurser/ny?datum=1995-07-03&sparad=11" || count() != 3 {
		t.Errorf("save and next: %d %q, %d rows", w.Code, w.Header().Get("Location"), count())
	}
	// "Spara" with no price is refused as before.
	if w = post(11, url.Values{"datum": {"1995-07-03"}, "kurs": {""}}); w.Code != http.StatusUnprocessableEntity || count() != 3 {
		t.Errorf("save without price: %d, %d rows", w.Code, count())
	}
	// The form names the button after the price.
	r := httptest.NewRequest("GET", "/aktier/12/kurser/ny", nil)
	r.SetPathValue("id", "12")
	w = httptest.NewRecorder()
	a.serveNewKurs(w, r)
	if body := w.Body.String(); !strings.Contains(body, "formnovalidate>Nästa ›</button>") {
		t.Errorf("form: %s", body)
	}
}
