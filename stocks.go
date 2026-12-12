package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Creating and deleting securities (Aktier) works the way HEMAKTIE.EXE does it.
//
// Create (form "Ny aktie, index eller fond", save code at file offset 0xb9a0
// in HEMAKTIE.EXE):
//   - an empty alarm field counts as 0, and "Den övre larmgränsen kan inte
//     vara mindre än den lägre!" stops the save when the upper alarm is set
//     (not 0) and below the lower one;
//   - "Du har redan ett värdepapper som heter '<namn>'" stops it when another
//     security has the same name (FindFirst "Namn='...'"; Jet compares text
//     without regard to case);
//   - then AddNew sets Namn, BranchID, Tag, ListID, Anteckningar, Typ,
//     Svensk, Uppdateras, LarmUpp and LarmNer, and Update stores the row.
//     BranchID and ListID are -1 when nothing is chosen in the combo box.
//
// Typ is the option group Aktie (0), Index (1), Fond (2), Allemansfond (3)
// and Övrigt (4). The form also edits reminders (Påminnelser) and can add
// rows to Listor and Branch; those are not done here.
//
// Delete (0x9998): the program runs
//
//	SELECT Sum(Antal) as SumOfAntal FROM Affärer WHERE AktieID = <id>
//
// over all portfolios and all transaction types. If the sum is not 0 it says
// "Du har portföljer som innehåller '<namn>'. Du måste ta bort alla innehav
// av detta värdepapper i alla portföljer innan du kan ta bort det." and
// stops. Otherwise it asks "Är du säker på att du vill radera '<namn>'?" and
// runs
//
//	DELETE * FROM Kurser WHERE AktieID = <id>
//	DELETE * FROM Aktier WHERE AktieID = <id>
//
// Transactions (Affärer) and reminders (Påminnelser) of the security are
// left in place. The original runs the two deletes on their own; here they
// share one transaction with the check.
//
// One difference: here the sum leaves out dividend rows (Typ 2), whose Antal
// is the number of shares the dividend was paid on, not a change in the
// holding. The original counts them, so it never lets you delete a security
// that has paid a dividend, even when none of it is held any more.

// stockTypes are the names of Aktier.Typ, in value order.
var stockTypes = []string{"Aktie", "Index", "Fond", "Allemansfond", "Övrigt"}

func stockTypeName(t int64) string {
	if t >= 0 && int(t) < len(stockTypes) {
		return stockTypes[t]
	}
	return fmt.Sprintf("Typ %d", t)
}

// Lookup is a row of Listor or Branch.
type Lookup struct {
	ID         int64
	Beteckning string
}

// StockForm holds a new security as typed in the form.
type StockForm struct {
	Namn, Tag, Anteckningar string
	Typ                     int64
	ListID, BranchID        int64 // -1 = none
	Svensk, Uppdateras      bool
	LarmUpp, LarmNer        string // as typed; parsed by validate

	larmUpp, larmNer float64
}

// newStockForm returns the form's starting values.
func newStockForm() StockForm {
	return StockForm{ListID: -1, BranchID: -1, Svensk: true}
}

// parseAmount reads a number with a decimal comma or point; "" is 0, as in
// the original.
func parseAmount(s string) (float64, bool) {
	s = strings.ReplaceAll(strings.ReplaceAll(s, " ", ""), " ", "")
	if s == "" {
		return 0, true
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return f, true
}

// validate trims and checks the form against the database: name, sizes,
// type, list and sector, alarms, and that the name is not taken.
func (f *StockForm) validate(ctx context.Context, db *sql.DB) ([]string, error) {
	var errs []string
	f.Namn = strings.TrimSpace(f.Namn)
	f.Tag = strings.TrimSpace(f.Tag)
	f.Anteckningar = strings.ReplaceAll(strings.TrimSpace(strings.ReplaceAll(f.Anteckningar, "\r\n", "\n")), "\n", "\r\n")
	f.LarmUpp, f.LarmNer = strings.TrimSpace(f.LarmUpp), strings.TrimSpace(f.LarmNer)

	for _, t := range []struct {
		label, s string
		max      int
	}{{"Namn", f.Namn, 50}, {"Identifikation", f.Tag, 20}, {"Anteckningar", f.Anteckningar, 0}} {
		if t.max > 0 && utf8.RuneCountInString(t.s) > t.max {
			errs = append(errs, fmt.Sprintf("%s får vara högst %d tecken.", t.label, t.max))
		}
		if err := checkText(t.s); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", t.label, err))
		}
	}
	if f.Namn == "" {
		errs = append(errs, "Ange ett namn på värdepappret.")
	}
	if f.Typ < 0 || int(f.Typ) >= len(stockTypes) {
		errs = append(errs, "Välj en typ.")
	}

	var ok bool
	if f.larmUpp, ok = parseAmount(f.LarmUpp); !ok {
		errs = append(errs, "Larmgränsen över noteringen ska vara ett tal.")
	}
	if f.larmNer, ok = parseAmount(f.LarmNer); !ok {
		errs = append(errs, "Larmgränsen under noteringen ska vara ett tal.")
	}
	if f.larmUpp != 0 && f.larmUpp < f.larmNer {
		errs = append(errs, "Den övre larmgränsen kan inte vara mindre än den lägre!")
	}

	listor, branscher, err := loadLookups(ctx, db)
	if err != nil {
		return nil, err
	}
	if f.ListID != -1 && !hasLookup(listor, f.ListID) {
		errs = append(errs, "Listan finns inte.")
	}
	if f.BranchID != -1 && !hasLookup(branscher, f.BranchID) {
		errs = append(errs, "Branschen finns inte.")
	}

	if f.Namn != "" {
		taken := false
		err := query(ctx, db, `SELECT [Namn] FROM [Aktier]`, func(v []any) {
			if strings.EqualFold(strings.TrimSpace(toString(v[0])), f.Namn) {
				taken = true
			}
		})
		if err != nil {
			return nil, err
		}
		if taken {
			errs = append(errs, fmt.Sprintf("Du har redan ett värdepapper som heter '%s'.", f.Namn))
		}
	}
	return errs, nil
}

func hasLookup(l []Lookup, id int64) bool {
	for _, x := range l {
		if x.ID == id {
			return true
		}
	}
	return false
}

// loadLookups reads Listor and Branch, sorted by name.
func loadLookups(ctx context.Context, db *sql.DB) (listor, branscher []Lookup, err error) {
	read := func(table, id string) ([]Lookup, error) {
		var l []Lookup
		err := query(ctx, db, fmt.Sprintf(`SELECT [%s], [Beteckning] FROM [%s]`, id, table), func(v []any) {
			l = append(l, Lookup{toInt(v[0]), toString(v[1])})
		})
		sort.Slice(l, func(i, j int) bool { return strings.ToLower(l[i].Beteckning) < strings.ToLower(l[j].Beteckning) })
		return l, err
	}
	if listor, err = read("Listor", "ListID"); err != nil {
		return nil, nil, fmt.Errorf("Listor: %w", err)
	}
	if branscher, err = read("Branch", "BranchID"); err != nil {
		return nil, nil, fmt.Errorf("Branch: %w", err)
	}
	return listor, branscher, nil
}

// createStock adds a row to Aktier and returns its AktieID, or 0 if the
// driver cannot tell. f must have passed validate.
func createStock(ctx context.Context, db *sql.DB, f StockForm) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO [Aktier] ([Namn], [BranchID], [Tag], [ListID], [Anteckningar], [Typ], [Svensk], [Uppdateras], [LarmUpp], [LarmNer]) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullable(f.Namn), f.BranchID, nullable(f.Tag), f.ListID, nullable(f.Anteckningar),
		float64(f.Typ), f.Svensk, f.Uppdateras, f.larmUpp, f.larmNer)
	if err != nil {
		return 0, err
	}
	id := lastID(ctx, tx, res, "Aktier", "AktieID", `[Namn] = ?`, f.Namn)
	return id, tx.Commit()
}

// lastID returns the counter value of the row just inserted into table, or
// 0 if it cannot be found.
//
// SQLite reports it through LastInsertId. The ODBC driver does not implement
// that, and Jet's @@IDENTITY answers 0 for HEMAKTIE.MDB (a Jet 1.x file,
// opened through the Jet 4.0 ISAM). So the fallback is the highest value of
// the counter column among rows matching where (the values just inserted),
// read in the same transaction: counters only grow, so that is the new row.
func lastID(ctx context.Context, tx *sql.Tx, res sql.Result, table, idCol, where string, args ...any) int64 {
	if id, err := res.LastInsertId(); err == nil && id > 0 {
		return id
	}
	var v any
	if tx.QueryRowContext(ctx, `SELECT @@IDENTITY`).Scan(&v) == nil {
		if id := toInt(v); id > 0 {
			return id
		}
	}
	q := fmt.Sprintf(`SELECT Max([%s]) FROM [%s] WHERE %s`, idCol, table, where)
	if tx.QueryRowContext(ctx, q, args...).Scan(&v) == nil {
		return toInt(v)
	}
	return 0
}

// StockRow is one security on the securities page.
type StockRow struct {
	ID         int64
	Namn, Tag  string
	Typ        string
	Lista      string
	Bransch    string
	Svensk     bool
	Uppdateras bool
	Kurser     int64
	Kurs       float64
	KursDatum  time.Time
	HarKurs    bool
	Innehav    []Holder // portfolios where Sum(Antal) is not 0
	Raderbar   bool     // no portfolio holds it, so it can be deleted
}

// Holder is a portfolio's Sum(Antal) of a security, as the delete check
// counts it (all transactions but dividends).
type Holder struct {
	PortfoljID int64
	Namn       string
	Antal      float64
}

func isZero(f float64) bool { return math.Abs(f) < 1e-9 }

// loadStocks reads every security with what the securities page shows.
func loadStocks(ctx context.Context, db *sql.DB) ([]StockRow, error) {
	listor, branscher, err := loadLookups(ctx, db)
	if err != nil {
		return nil, err
	}
	names := func(l []Lookup) map[int64]string {
		m := map[int64]string{}
		for _, x := range l {
			m[x.ID] = x.Beteckning
		}
		return m
	}
	listNamn, branschNamn := names(listor), names(branscher)

	var rows []*StockRow
	byID := map[int64]*StockRow{}
	err = query(ctx, db, `SELECT [AktieID], [Namn], [Tag], [Typ], [ListID], [BranchID], [Svensk], [Uppdateras] FROM [Aktier]`, func(v []any) {
		s := &StockRow{ID: toInt(v[0]), Namn: toString(v[1]), Tag: strings.TrimSpace(toString(v[2])),
			Typ: stockTypeName(toInt(v[3])), Lista: listNamn[toInt(v[4])], Bransch: branschNamn[toInt(v[5])]}
		s.Svensk, _ = toBoolish(v[6])
		s.Uppdateras, _ = toBoolish(v[7])
		rows = append(rows, s)
		byID[s.ID] = s
	})
	if err != nil {
		return nil, fmt.Errorf("Aktier: %w", err)
	}

	err = query(ctx, db, `SELECT [AktieID], [Datum], [Kurs], [Typ] FROM [Kurser]`, func(v []any) {
		s := byID[toInt(v[0])]
		if s == nil {
			return
		}
		s.Kurser++
		if t := toInt(v[3]); t != 0 {
			return // only ordinary quotes (Typ 0) count as the latest price
		}
		k, ok := toFloat(v[2])
		if d := toTime(v[1]); ok && (!s.HarKurs || !d.Before(s.KursDatum)) {
			s.Kurs, s.KursDatum, s.HarKurs = k, d, true
		}
	})
	if err != nil {
		return nil, fmt.Errorf("Kurser: %w", err)
	}

	portf := map[int64]string{}
	if err := query(ctx, db, `SELECT [PortföljID], [Namn] FROM [Portföljer]`, func(v []any) {
		portf[toInt(v[0])] = toString(v[1])
	}); err != nil {
		return nil, fmt.Errorf("Portföljer: %w", err)
	}
	type key struct{ aktie, portf int64 }
	sums := map[key]float64{}
	if err := query(ctx, db, `SELECT [AktieID], [PortföljID], [Antal] FROM [Affärer] WHERE `+notDividend, func(v []any) {
		a, _ := toFloat(v[2])
		sums[key{toInt(v[0]), toInt(v[1])}] += a
	}); err != nil {
		return nil, fmt.Errorf("Affärer: %w", err)
	}
	for k, sum := range sums {
		s := byID[k.aktie]
		if s == nil || isZero(sum) {
			continue
		}
		namn, ok := portf[k.portf]
		if !ok {
			namn = fmt.Sprintf("Borttagen portfölj (PortföljID %d)", k.portf)
		}
		s.Innehav = append(s.Innehav, Holder{k.portf, namn, sum})
	}

	out := make([]StockRow, 0, len(rows))
	for _, s := range rows {
		sort.Slice(s.Innehav, func(i, j int) bool { return s.Innehav[i].Namn < s.Innehav[j].Namn })
		s.Raderbar = isZero(sumHolders(s.Innehav))
		out = append(out, *s)
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Namn) < strings.ToLower(out[j].Namn) })
	return out, nil
}

func sumHolders(h []Holder) (t float64) {
	for _, x := range h {
		t += x.Antal
	}
	return t
}

// toBoolish reads a Jet Yes/No (true, -1) or SQLite boolean (1).
func toBoolish(v any) (bool, bool) {
	if b, ok := v.(bool); ok {
		return b, true
	}
	f, ok := toFloat(v)
	return ok && f != 0, ok
}

var (
	errNoStock   = errors.New("värdepappret finns inte")
	errStockHeld = errors.New("värdepappret finns i portföljer")
)

// notDividend selects the transactions that change a holding.
const notDividend = `([Typ] <> 2 OR [Typ] IS NULL)` // 2 = typUtdelning

// stockSum is the delete check: Sum(Antal) over the security's transactions
// except dividends. NULL (no transactions) counts as 0.
func stockSum(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id int64) (float64, error) {
	var v any
	if err := q.QueryRowContext(ctx, `SELECT Sum([Antal]) AS SumOfAntal FROM [Affärer] WHERE [AktieID] = ? AND `+notDividend, id).Scan(&v); err != nil {
		return 0, err
	}
	f, _ := toFloat(v)
	return f, nil
}

// deleteStock deletes a security and its prices if no portfolio holds it.
func deleteStock(ctx context.Context, db *sql.DB, id int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n any
	if err := tx.QueryRowContext(ctx, `SELECT Count(*) FROM [Aktier] WHERE [AktieID] = ?`, id).Scan(&n); err != nil {
		return err
	}
	if toInt(n) == 0 {
		return errNoStock
	}
	sum, err := stockSum(ctx, tx, id)
	if err != nil {
		return fmt.Errorf("Affärer: %w", err)
	}
	if !isZero(sum) {
		return errStockHeld
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM [Kurser] WHERE [AktieID] = ?`, id); err != nil {
		return fmt.Errorf("Kurser: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM [Aktier] WHERE [AktieID] = ?`, id); err != nil {
		return fmt.Errorf("Aktier: %w", err)
	}
	return tx.Commit()
}
