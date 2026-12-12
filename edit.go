package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Creating and deleting portfolios works the way HEMAKTIE.EXE does it.
//
// Create (portfolio form, code at file offset 0xc860 in HEMAKTIE.EXE): the
// program opens Portföljer as a recordset, calls AddNew, copies the form's
// text boxes into Namn, Kommun, Ägare, Adress, Postadress, Nummer and
// Anteckningar, sets Ikon from the icon picker (0 unless one is chosen),
// calls Update and reads back the new PortföljID. It does not set Datum, and
// it leaves empty text boxes as NULL.
//
// Delete (0x9812): after the question "Du är på väg att radera portföljen
// '<namn>' (och alla eventuella affärer i den)." it runs
//
//	DELETE * FROM Affärer WHERE PortföljID = <id>
//	DELETE * FROM Portföljer WHERE PortföljID = <id>
//
// Nothing else refers to a portfolio, so nothing else is deleted. The
// original runs the two statements on their own; here they share one
// transaction.

// PortfolioForm holds the fields of a new portfolio as typed in the form.
type PortfolioForm struct {
	Namn, Agare, Adress, Postadress, Kommun, Nummer, Anteckningar string
}

// formField describes one text column of Portföljer: its form name, label
// and size (TEXT(n) in schema.jet; 0 = MEMO).
type formField struct {
	Name, Label string
	Max         int
	Multiline   bool
	get         func(*PortfolioForm) *string
}

var portfolioFields = []formField{
	{"namn", "Portföljens namn", 50, false, func(f *PortfolioForm) *string { return &f.Namn }},
	{"agare", "Ägare", 50, false, func(f *PortfolioForm) *string { return &f.Agare }},
	{"adress", "Adress", 50, true, func(f *PortfolioForm) *string { return &f.Adress }},
	{"postadress", "Postadress", 50, false, func(f *PortfolioForm) *string { return &f.Postadress }},
	{"kommun", "Kommun", 30, false, func(f *PortfolioForm) *string { return &f.Kommun }},
	{"nummer", "Personnummer", 50, false, func(f *PortfolioForm) *string { return &f.Nummer }},
	{"anteckningar", "Anteckningar", 0, true, func(f *PortfolioForm) *string { return &f.Anteckningar }},
}

// validate trims the fields and returns what is wrong with them, in Swedish.
func (f *PortfolioForm) validate() []string {
	var errs []string
	for _, fld := range portfolioFields {
		p := fld.get(f)
		*p = strings.TrimSpace(strings.ReplaceAll(*p, "\r\n", "\n"))
		*p = strings.ReplaceAll(*p, "\n", "\r\n") // Jet text uses CRLF, like the original's text boxes
		if fld.Max > 0 && utf8.RuneCountInString(*p) > fld.Max {
			errs = append(errs, fmt.Sprintf("%s får vara högst %d tecken.", fld.Label, fld.Max))
		}
		if err := checkText(*p); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", fld.Label, err))
		}
	}
	if f.Namn == "" {
		errs = append(errs, "Ange ett namn på portföljen.")
	}
	return errs
}

// nullable turns "" into NULL, as an empty text box is stored by the original.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// createPortfolio adds a row to Portföljer and returns its PortföljID, or 0
// if the driver cannot tell.
func createPortfolio(ctx context.Context, db *sql.DB, f PortfolioForm) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO [Portföljer] ([Namn], [Ägare], [Adress], [Postadress], [Kommun], [Nummer], [Ikon], [Anteckningar]) VALUES (?, ?, ?, ?, ?, ?, 0, ?)`,
		nullable(f.Namn), nullable(f.Agare), nullable(f.Adress), nullable(f.Postadress),
		nullable(f.Kommun), nullable(f.Nummer), nullable(f.Anteckningar))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		// The ODBC driver does not implement LastInsertId; Jet answers
		// @@IDENTITY on the same connection.
		var v any
		if tx.QueryRowContext(ctx, `SELECT @@IDENTITY`).Scan(&v) == nil {
			id = toInt(v)
		} else {
			id = 0
		}
	}
	return id, tx.Commit()
}

var errNoPortfolio = errors.New("portföljen finns inte")

// portfolioInfo returns the name of a portfolio and how many transactions it has.
func portfolioInfo(ctx context.Context, db *sql.DB, id int64) (namn string, affarer int64, err error) {
	found := false
	err = queryArgs(ctx, db, `SELECT [Namn] FROM [Portföljer] WHERE [PortföljID] = ?`, []any{id}, func(v []any) {
		found, namn = true, toString(v[0])
	})
	if err != nil {
		return "", 0, err
	}
	if !found {
		return "", 0, errNoPortfolio
	}
	err = queryArgs(ctx, db, `SELECT Count(*) FROM [Affärer] WHERE [PortföljID] = ?`, []any{id}, func(v []any) {
		affarer = toInt(v[0])
	})
	return namn, affarer, err
}

// deletePortfolio deletes a portfolio and all its transactions.
func deletePortfolio(ctx context.Context, db *sql.DB, id int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM [Affärer] WHERE [PortföljID] = ?`, id); err != nil {
		return fmt.Errorf("Affärer: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM [Portföljer] WHERE [PortföljID] = ?`, id)
	if err != nil {
		return fmt.Errorf("Portföljer: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return errNoPortfolio
	}
	return tx.Commit()
}
