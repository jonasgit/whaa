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
)

// Creating and deleting transactions (Affärer) works the way HEMAKTIE.EXE
// does it.
//
// Create (form FormEditTrans, save code at file offset 0xefa0 in
// HEMAKTIE.EXE): the form has a portfolio, a security, the transaction type
// (Köp, Sälj, Utdelning, Split, Fondemission, Nyemission = Typ 0-5), Antal,
// "Pris per styck", "Omkostnader" (Kommission), Datum and Anteckningar.
//   - "Antalet får inte vara 0!" stops the save when Antal is 0.
//   - For a sale it runs
//     SELECT Sum(Antal) as SumOfAntal FROM Affärer WHERE AktieID=<a> AND PortföljID=<p>
//     and stops with "Du kan inte sälja aktier du inte innehar!" when the sum
//     is empty or not above 0, and with "Du kan inte sälja fler aktier än du
//     har!" when Antal is above it.
//   - An empty price or brokerage counts as 0.
//   - AddNew sets PortföljID, AktieID, Antal (negative for a sale), Pris,
//     Kommission, Datum, Anteckningar, Typ and Ikon (the picture in the
//     original's lists: 23 for a buy and most other types, 24 for a sale or a
//     split that lowers the number of shares, 25 for a dividend). Realiserad
//     is not set.
//
// One difference: the sale check here leaves out dividend rows (Typ 2), whose
// Antal is the number of shares the dividend was paid on, as the delete check
// for securities does (stocks.go).
//
// Delete: "Är du säker på att du vill ta bort markerad affär?" (0x9cb3), then
//
//	DELETE FROM Affärer WHERE AffärsID = <id>
//
// or, for all of one security's transactions in a portfolio, "Är du säker
// på att du vill radera alla affärer för aktien '<namn>'?" (0x96b4), then
//
//	DELETE FROM Affärer WHERE PortföljID = <p> AND AktieID = <a>
//
// Neither checks anything first: a holding may go negative.

// transTypes are the names of Affärer.Typ, in value order.
var transTypes = []string{"Köp", "Sälj", "Utdelning", "Split", "Fondemission", "Nyemission"}

func transTypeName(t int64) string {
	if t >= 0 && int(t) < len(transTypes) {
		return transTypes[t]
	}
	return fmt.Sprintf("Typ %d", t)
}

// Values of Affärer.Ikon that HEMAKTIE.EXE stores.
const (
	ikonUpp       = 23 // buy, bonus issue, new issue, split
	ikonNer       = 24 // sale, split that lowers the number of shares
	ikonUtdelning = 25
)

func transIkon(typ int64, antal float64) int64 {
	switch {
	case typ == typSalj, typ == typSplit && antal < 0:
		return ikonNer
	case typ == typUtdelning:
		return ikonUtdelning
	}
	return ikonUpp
}

// TransForm holds a new transaction as typed in the form.
type TransForm struct {
	PortfoljID, AktieID     int64
	Typ                     int64
	Antal, Pris, Kommission string // as typed; parsed by validate
	Datum                   string // yyyy-mm-dd
	Anteckningar            string

	antal, pris, kommission float64
	datum                   time.Time
}

func newTransForm(portfolj, aktie int64) TransForm {
	return TransForm{PortfoljID: portfolj, AktieID: aktie, Typ: typKop, Datum: time.Now().Format("2006-01-02")}
}

// parseSigned reads a number with a decimal comma or point; "" is 0.
func parseSigned(s string) (float64, bool) {
	s = strings.NewReplacer(" ", "", " ", "", " ", "", "−", "-").Replace(s)
	if s == "" {
		return 0, true
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// validate trims and checks the form against the database.
func (f *TransForm) validate(ctx context.Context, db *sql.DB) ([]string, error) {
	var errs []string
	f.Antal, f.Pris, f.Kommission, f.Datum = strings.TrimSpace(f.Antal), strings.TrimSpace(f.Pris), strings.TrimSpace(f.Kommission), strings.TrimSpace(f.Datum)
	f.Anteckningar = strings.ReplaceAll(strings.TrimSpace(strings.ReplaceAll(f.Anteckningar, "\r\n", "\n")), "\n", "\r\n")
	if err := checkText(f.Anteckningar); err != nil {
		errs = append(errs, "Anteckningar: "+err.Error())
	}

	found := false
	if err := queryArgs(ctx, db, `SELECT [PortföljID] FROM [Portföljer] WHERE [PortföljID] = ?`, []any{f.PortfoljID}, func([]any) { found = true }); err != nil {
		return nil, err
	}
	if !found {
		errs = append(errs, "Välj en portfölj.")
	}
	found = false
	if err := queryArgs(ctx, db, `SELECT [AktieID] FROM [Aktier] WHERE [AktieID] = ?`, []any{f.AktieID}, func([]any) { found = true }); err != nil {
		return nil, err
	}
	if !found {
		errs = append(errs, "Välj ett värdepapper.")
	}
	if f.Typ < 0 || int(f.Typ) >= len(transTypes) {
		errs = append(errs, "Välj typ av affär.")
	}

	var ok bool
	if f.antal, ok = parseSigned(f.Antal); !ok {
		errs = append(errs, "Antal ska vara ett tal.")
	} else if f.antal == 0 {
		errs = append(errs, "Antalet får inte vara 0!")
	} else if f.antal < 0 && f.Typ != typSplit {
		// Only a split can lower the number of shares; a sale is typed
		// as a positive number and stored negative.
		errs = append(errs, "Antal ska vara större än 0.")
	}
	if f.pris, ok = parseSigned(f.Pris); !ok || f.pris < 0 {
		errs = append(errs, "Pris per styck ska vara ett tal, 0 eller större.")
	}
	if f.kommission, ok = parseSigned(f.Kommission); !ok || f.kommission < 0 {
		errs = append(errs, "Omkostnader ska vara ett tal, 0 eller större.")
	}
	d, err := time.Parse("2006-01-02", f.Datum)
	if err != nil || d.Year() < 1900 {
		errs = append(errs, "Ange ett datum (åååå-mm-dd).")
	}
	f.datum = d

	if len(errs) == 0 && f.Typ == typSalj {
		held, err := holding(ctx, db, f.PortfoljID, f.AktieID)
		if err != nil {
			return nil, err
		}
		switch {
		case held <= 1e-9:
			errs = append(errs, "Du kan inte sälja aktier du inte innehar!")
		case f.antal > held+1e-9:
			errs = append(errs, fmt.Sprintf("Du kan inte sälja fler aktier än du har! (Du har %s.)", formatQty(held)))
		}
	}
	return errs, nil
}

// holding is Sum(Antal) of a security in a portfolio, dividends left out.
func holding(ctx context.Context, db *sql.DB, portfolj, aktie int64) (float64, error) {
	var v any
	err := db.QueryRowContext(ctx, `SELECT Sum([Antal]) AS SumOfAntal FROM [Affärer] WHERE [AktieID] = ? AND [PortföljID] = ? AND `+notDividend, aktie, portfolj).Scan(&v)
	f, _ := toFloat(v)
	return f, err
}

// createTrans adds a row to Affärer and returns its AffärsID, or 0 if the
// driver cannot tell. f must have passed validate.
func createTrans(ctx context.Context, db *sql.DB, f TransForm) (int64, error) {
	antal := f.antal
	if f.Typ == typSalj {
		antal = -antal
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO [Affärer] ([PortföljID], [AktieID], [Antal], [Pris], [Kommission], [Datum], [Anteckningar], [Typ], [Ikon]) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.PortfoljID, f.AktieID, antal, f.pris, f.kommission, dateParam(f.datum), nullable(f.Anteckningar),
		f.Typ, transIkon(f.Typ, antal))
	if err != nil {
		return 0, err
	}
	id := lastID(ctx, tx, res, "Affärer", "AffärsID", `[PortföljID] = ? AND [AktieID] = ?`, f.PortfoljID, f.AktieID)
	return id, tx.Commit()
}

// Trans is one row of Affärer as the transactions page shows it.
type Trans struct {
	ID         int64
	AktieID    int64
	Aktie      string
	Typ        string
	Antal      float64
	Pris       float64
	Kommission float64
	Datum      time.Time
	Anteckning string
}

// Belopp is what the transaction cost (negative) or brought in (positive).
func (t Trans) Belopp() float64 {
	switch t.Typ {
	case "Split", "Fondemission":
		return -t.Kommission
	}
	return -t.Antal*t.Pris - t.Kommission
}

// StockTrans is a portfolio's transactions in one security.
type StockTrans struct {
	AktieID int64
	Namn    string
	Antal   float64 // holding, dividends left out
	Affarer []Trans
}

// PortfolioTrans is everything the transactions page shows.
type PortfolioTrans struct {
	ID     int64
	Namn   string
	Aktier []StockTrans
	Antal  int
}

// loadTrans reads a portfolio's transactions, grouped by security and
// sorted by date.
func loadTrans(ctx context.Context, db *sql.DB, portfolj int64) (*PortfolioTrans, error) {
	namn, _, err := portfolioInfo(ctx, db, portfolj)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	if err := query(ctx, db, `SELECT [AktieID], [Namn] FROM [Aktier]`, func(v []any) {
		names[toInt(v[0])] = toString(v[1])
	}); err != nil {
		return nil, fmt.Errorf("Aktier: %w", err)
	}
	p := &PortfolioTrans{ID: portfolj, Namn: namn}
	byStock := map[int64]*StockTrans{}
	err = queryArgs(ctx, db,
		`SELECT [AffärsID], [AktieID], [Typ], [Antal], [Pris], [Kommission], [Datum], [Anteckningar] FROM [Affärer] WHERE [PortföljID] = ?`,
		[]any{portfolj}, func(v []any) {
			t := Trans{ID: toInt(v[0]), AktieID: toInt(v[1]), Typ: transTypeName(toInt(v[2])), Datum: toTime(v[6]), Anteckning: toString(v[7])}
			t.Antal, _ = toFloat(v[3])
			t.Pris, _ = toFloat(v[4])
			t.Kommission, _ = toFloat(v[5])
			s := byStock[t.AktieID]
			if s == nil {
				s = &StockTrans{AktieID: t.AktieID, Namn: names[t.AktieID]}
				if s.Namn == "" {
					s.Namn = fmt.Sprintf("Okänd (AktieID %d)", t.AktieID)
				}
				byStock[t.AktieID] = s
			}
			t.Aktie = s.Namn
			if toInt(v[2]) != typUtdelning {
				s.Antal += t.Antal
			}
			s.Affarer = append(s.Affarer, t)
			p.Antal++
		})
	if err != nil {
		return nil, fmt.Errorf("Affärer: %w", err)
	}
	for _, s := range byStock {
		sort.SliceStable(s.Affarer, func(i, j int) bool {
			a, b := s.Affarer[i], s.Affarer[j]
			if !a.Datum.Equal(b.Datum) {
				return a.Datum.Before(b.Datum)
			}
			return a.ID < b.ID
		})
		if isZero(s.Antal) {
			s.Antal = 0
		}
		p.Aktier = append(p.Aktier, *s)
	}
	sort.Slice(p.Aktier, func(i, j int) bool { return strings.ToLower(p.Aktier[i].Namn) < strings.ToLower(p.Aktier[j].Namn) })
	return p, nil
}

var errNoTrans = errors.New("affären finns inte")

// transInfo returns one transaction with its portfolio, or errNoTrans.
func transInfo(ctx context.Context, db *sql.DB, id int64) (Trans, int64, error) {
	var t Trans
	var portfolj int64
	found := false
	err := queryArgs(ctx, db,
		`SELECT [AffärsID], [AktieID], [Typ], [Antal], [Pris], [Kommission], [Datum], [PortföljID] FROM [Affärer] WHERE [AffärsID] = ?`,
		[]any{id}, func(v []any) {
			found = true
			t = Trans{ID: toInt(v[0]), AktieID: toInt(v[1]), Typ: transTypeName(toInt(v[2])), Datum: toTime(v[6])}
			t.Antal, _ = toFloat(v[3])
			t.Pris, _ = toFloat(v[4])
			t.Kommission, _ = toFloat(v[5])
			portfolj = toInt(v[7])
		})
	if err != nil {
		return t, 0, err
	}
	if !found {
		return t, 0, errNoTrans
	}
	_ = queryArgs(ctx, db, `SELECT [Namn] FROM [Aktier] WHERE [AktieID] = ?`, []any{t.AktieID}, func(v []any) { t.Aktie = toString(v[0]) })
	return t, portfolj, nil
}

// deleteTrans deletes one transaction.
func deleteTrans(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx, `DELETE FROM [Affärer] WHERE [AffärsID] = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return errNoTrans
	}
	return nil
}

// deleteStockTrans deletes all of a security's transactions in a portfolio
// and returns how many there were.
func deleteStockTrans(ctx context.Context, db *sql.DB, portfolj, aktie int64) (int64, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM [Affärer] WHERE [PortföljID] = ? AND [AktieID] = ?`, portfolj, aktie)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
