package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Adding a price (Kurser) works the way HEMAKTIE.EXE does it.
//
// The menu Kursnotering > Ny... opens form FormEditValue ("Ny kurs") for the
// security marked in the main window ("Markera en aktie och försök igen."
// when none is). It has a date (StockDate, filled with today's date in
// "Short Date" format) and a price (StockValue).
//   - The save button is enabled only while IsNumeric(price) and the price
//     is not 0 (code at file offset 0xd770). While typing, "," and "." are
//     both taken as the decimal sign (0xd7a2).
//   - Saving a new price (ValueID = 0) calls a routine (0x0c00) that opens
//     the table Kurser, calls AddNew, sets AktieID, Datum and Kurs, and
//     calls Update. Typ is not set, so it gets its default 0 (an ordinary
//     price); Högsta, Lägsta and Volym stay empty. The prices typed in by
//     hand in HEMAKTIE.MDB look exactly like that.
//   - Nothing else is checked: a second price on the same date is stored
//     next to the first.
//   - With the setting JumpNext (HEMAKTIE.INI) on, the save button says
//     "&Spara och hoppa nästa >" and saves and goes on to the next security
//     in the main window's list, which is sorted by name, keeping the date.
//     While no price is typed it says "&Nästa >" and goes on without
//     saving (0xd6b0). After the last security comes the first. With
//     JumpNext off the button only saves, and "Nästa >" does nothing.
//
// Here the date must be a valid date and the price above 0. The original
// accepts any number but 0, and leaves an invalid date to Jet.
//
// Change: double-clicking a price in the list opens the same form with
// ValueID set (0xa178), except for a split or bonus issue: "Du kan inte
// ändra en split eller fondemission." (0xa302). The form reads
//
//	SELECT Aktier.Namn,* FROM Kurser INNER JOIN Aktier ON Kurser.AktieID = Aktier.AktieID WHERE KursID=<id>
//
// says "Du är på väg att ändra en notering för:" with the name, and fills in
// the date and price (0xcf34). Saving calls Edit, sets Datum and Kurs and
// calls Update (0xd5c4); the security cannot be changed. The same checks as
// for a new price apply.
//
// Delete (0x9da6): the program reads the row (SELECT * FROM Kurser WHERE
// KursID=<id>). For a split (Typ 1) it asks "Du är på väg att ta bort en
// split. Om du tar bort denna kan det fortfarande finnas innehav i
// någon/några portföljer som har skapats från denna split.", for anything
// else "Är du säker på att du vill ta bort den markerade kursen?", and then
// runs
//
//	DELETE FROM Kurser WHERE KursID = <id>
//
// Deleting a split or bonus issue leaves the transactions it made in place.
//
// The list of prices (0xa38e) is
//
//	SELECT * FROM Kurser WHERE AktieID = <id> ORDER BY Datum DESC, KursID DESC
//
// where Typ 1 is a split and Typ 2 a bonus issue, shown with Högsta:Lägsta
// as the ratio.

// Values of Kurser.Typ.
const (
	kursNotering     = 0 // ordinary price
	kursSplit        = 1
	kursFondemission = 2
)

// KursForm holds a new price as typed in the form.
type KursForm struct {
	AktieID int64
	Datum   string // yyyy-mm-dd
	Kurs    string // as typed; parsed by validate

	kurs  float64
	datum time.Time
}

func newKursForm(aktie int64) KursForm {
	return KursForm{AktieID: aktie, Datum: time.Now().Format("2006-01-02")}
}

var errNoStockKurs = errors.New("värdepappret finns inte")

// stockName returns the name of a security, or errNoStockKurs.
func stockName(ctx context.Context, db *sql.DB, id int64) (string, error) {
	found, namn := false, ""
	err := queryArgs(ctx, db, `SELECT [Namn] FROM [Aktier] WHERE [AktieID] = ?`, []any{id}, func(v []any) {
		found, namn = true, toString(v[0])
	})
	if err == nil && !found {
		err = errNoStockKurs
	}
	return namn, err
}

// validate trims and checks the form. The security is checked by the caller.
func (f *KursForm) validate() []string {
	var errs []string
	f.Datum, f.Kurs = strings.TrimSpace(f.Datum), strings.TrimSpace(f.Kurs)
	if f.Kurs == "" {
		errs = append(errs, "Ange kursen.")
	} else if k, ok := parseSigned(f.Kurs); !ok || k <= 0 {
		errs = append(errs, "Kursen ska vara ett tal större än 0.")
	} else {
		f.kurs = k
	}
	d, err := time.Parse("2006-01-02", f.Datum)
	if err != nil || d.Year() < 1900 {
		errs = append(errs, "Ange ett datum (åååå-mm-dd).")
	}
	f.datum = d
	return errs
}

// createKurs adds an ordinary price to Kurser and returns its KursID, or 0
// if the driver cannot tell. f must have passed validate.
func createKurs(ctx context.Context, db *sql.DB, f KursForm) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Högsta, Lägsta and Volym are NULL as in the original; SQLite would
	// otherwise fill in whaa2sqlite's DEFAULT 0.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO [Kurser] ([AktieID], [Datum], [Kurs], [Högsta], [Lägsta], [Volym], [Typ]) VALUES (?, ?, ?, NULL, NULL, NULL, ?)`,
		f.AktieID, dateParam(f.datum), f.kurs, kursNotering)
	if err != nil {
		return 0, err
	}
	id := lastID(ctx, tx, res, "Kurser", "KursID", `[AktieID] = ?`, f.AktieID)
	return id, tx.Commit()
}

// nextStock returns the security after id in name order, as the original's
// main list is sorted, going from the last to the first as the original
// does. It returns 0 if there is no other security.
func nextStock(ctx context.Context, db *sql.DB, id int64) (int64, error) {
	l, err := names(ctx, db, "Aktier", "AktieID")
	if err != nil {
		return 0, err
	}
	for i, s := range l {
		if s.ID == id {
			if next := l[(i+1)%len(l)].ID; next != id {
				return next, nil
			}
			break
		}
	}
	return 0, nil
}

// Kurs is one row of Kurser as the price list shows it.
type Kurs struct {
	ID             int64
	Datum          time.Time
	Kurs           float64
	Typ            int64
	Hogsta, Lagsta float64
	Volym          int64
	HarVolym       bool
}

// Beskrivning names what a row that is not an ordinary price is.
func (k Kurs) Beskrivning() string {
	switch k.Typ {
	case kursNotering:
		return ""
	case kursSplit:
		return fmt.Sprintf("Split %s:%s", formatQty(k.Hogsta), formatQty(k.Lagsta))
	case kursFondemission:
		return fmt.Sprintf("Fondemission %s:%s", formatQty(k.Hogsta), formatQty(k.Lagsta))
	}
	return fmt.Sprintf("Typ %d", k.Typ)
}

// StockKurser is a security with its prices, newest first.
type StockKurser struct {
	ID     int64
	Namn   string
	Kurser []Kurs
}

func loadKurser(ctx context.Context, db *sql.DB, id int64) (*StockKurser, error) {
	namn, err := stockName(ctx, db, id)
	if err != nil {
		return nil, err
	}
	s := &StockKurser{ID: id, Namn: namn}
	err = queryArgs(ctx, db, `SELECT [KursID], [Datum], [Kurs], [Typ], [Högsta], [Lägsta], [Volym] FROM [Kurser] WHERE [AktieID] = ?`, []any{id}, func(v []any) {
		k := Kurs{ID: toInt(v[0]), Datum: toTime(v[1]), Typ: toInt(v[3])}
		k.Kurs, _ = toFloat(v[2])
		k.Hogsta, _ = toFloat(v[4])
		k.Lagsta, _ = toFloat(v[5])
		var vol float64
		vol, k.HarVolym = toFloat(v[6])
		k.Volym = int64(vol)
		s.Kurser = append(s.Kurser, k)
	})
	if err != nil {
		return nil, fmt.Errorf("Kurser: %w", err)
	}
	sort.Slice(s.Kurser, func(i, j int) bool {
		a, b := s.Kurser[i], s.Kurser[j]
		if !a.Datum.Equal(b.Datum) {
			return a.Datum.After(b.Datum)
		}
		return a.ID > b.ID
	})
	return s, nil
}

var (
	errNoKurs     = errors.New("kursen finns inte")
	errKursLocked = errors.New("Du kan inte ändra en split eller fondemission.")
)

// KursInfo is one row of Kurser with its security's name.
type KursInfo struct {
	Kurs
	AktieID int64
	Namn    string
}

// kursInfo reads one price, or returns errNoKurs.
func kursInfo(ctx context.Context, db *sql.DB, id int64) (KursInfo, error) {
	var k KursInfo
	found := false
	err := queryArgs(ctx, db, `SELECT [KursID], [AktieID], [Datum], [Kurs], [Typ], [Högsta], [Lägsta] FROM [Kurser] WHERE [KursID] = ?`, []any{id}, func(v []any) {
		found = true
		k.ID, k.AktieID, k.Datum, k.Typ = toInt(v[0]), toInt(v[1]), toTime(v[2]), toInt(v[4])
		k.Kurs.Kurs, _ = toFloat(v[3])
		k.Hogsta, _ = toFloat(v[5])
		k.Lagsta, _ = toFloat(v[6])
	})
	if err != nil {
		return k, err
	}
	if !found {
		return k, errNoKurs
	}
	k.Namn, err = stockName(ctx, db, k.AktieID)
	if errors.Is(err, errNoStockKurs) {
		k.Namn, err = fmt.Sprintf("Okänd (AktieID %d)", k.AktieID), nil
	}
	return k, err
}

// Fraga is the question the original asks before deleting the price.
func (k KursInfo) Fraga() string {
	if k.Typ == kursSplit {
		return "Du är på väg att ta bort en split. Om du tar bort denna kan det fortfarande finnas innehav i någon/några portföljer som har skapats från denna split."
	}
	return "Är du säker på att du vill ta bort den markerade kursen?"
}

// editKursForm fills the form with a price to change.
func editKursForm(k KursInfo) KursForm {
	return KursForm{AktieID: k.AktieID, Datum: formatDate(k.Datum), Kurs: strings.ReplaceAll(strconv.FormatFloat(k.Kurs.Kurs, 'f', -1, 64), ".", ",")}
}

// updateKurs changes the date and price of an ordinary price. f must have
// passed validate.
func updateKurs(ctx context.Context, db *sql.DB, id int64, f KursForm) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var typ any
	switch err := tx.QueryRowContext(ctx, `SELECT [Typ] FROM [Kurser] WHERE [KursID] = ?`, id).Scan(&typ); {
	case errors.Is(err, sql.ErrNoRows):
		return errNoKurs
	case err != nil:
		return err
	}
	if toInt(typ) != kursNotering {
		return errKursLocked
	}
	if _, err := tx.ExecContext(ctx, `UPDATE [Kurser] SET [Datum] = ?, [Kurs] = ? WHERE [KursID] = ?`, dateParam(f.datum), f.kurs, id); err != nil {
		return err
	}
	return tx.Commit()
}

// deleteKurs deletes one row of Kurser.
func deleteKurs(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx, `DELETE FROM [Kurser] WHERE [KursID] = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return errNoKurs
	}
	return nil
}
