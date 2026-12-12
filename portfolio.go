package main

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Transaction types in Affärer.Typ (from the field description in HEMAKTIE.MDB).
const (
	typKop          = 0 // buy (Antal > 0)
	typSalj         = 1 // sell (Antal < 0)
	typUtdelning    = 2 // dividend: Pris per share × Antal shares; not a change in holdings
	typSplit        = 3 // split: Antal extra shares, no cost
	typFondemission = 4 // bonus issue: Antal extra shares, no cost
	typNyemission   = 5 // new issue: like a buy
)

// Holding is one security in a portfolio.
type Holding struct {
	AktieID     int64
	Namn        string
	Tag         string
	Antal       float64
	Anskaffat   float64 // cost basis of the shares still held (incl. brokerage)
	GAV         float64 // average cost per share
	Kurs        float64
	KursDatum   time.Time
	HarKurs     bool
	Varde       float64 // market value (cost basis when no price is known)
	Orealiserat float64
	Realiserat  float64
	Utdelning   float64
}

// UnrealisedPct is the unrealised gain in percent of the cost basis.
func (h Holding) UnrealisedPct() float64 { return pct(h.Orealiserat, h.Anskaffat) }

// Portfolio is the summary of one row in Portföljer.
type Portfolio struct {
	ID          int64
	Namn        string
	Agare       string
	Startdatum  time.Time
	Anteckning  string
	Innehav     []Holding // current holdings (Antal != 0)
	Avslutade   int       // securities that were traded but are no longer held
	Anskaffat   float64
	Varde       float64
	Orealiserat float64
	Realiserat  float64
	Utdelning   float64
	Kommission  float64
	Affarer     int
	SenastAffar time.Time
}

func (p Portfolio) UnrealisedPct() float64 { return pct(p.Orealiserat, p.Anskaffat) }

// TotalResult is realised + unrealised gains + dividends.
func (p Portfolio) TotalResult() float64 { return p.Orealiserat + p.Realiserat + p.Utdelning }

// Summary is everything the page shows.
type Summary struct {
	DBPath     string
	Driver     string
	ReadOnly   bool   // the database file cannot be written
	Token      string // for the "Avsluta" form
	Generated  time.Time
	Portfolios []Portfolio
	Total      Portfolio
}

type stock struct {
	namn, tag string
}

type quote struct {
	kurs  float64
	datum time.Time
}

// loadSummary reads the database and computes a summary per portfolio.
// The SQL is kept to plain SELECTs with [bracketed] identifiers so the same
// statements run on Jet (ODBC) and SQLite.
func loadSummary(ctx context.Context, db *sql.DB) (*Summary, error) {
	stocks := map[int64]stock{}
	err := query(ctx, db, `SELECT [AktieID], [Namn], [Tag] FROM [Aktier]`, func(v []any) {
		stocks[toInt(v[0])] = stock{namn: toString(v[1]), tag: strings.TrimSpace(toString(v[2]))}
	})
	if err != nil {
		return nil, fmt.Errorf("Aktier: %w", err)
	}

	// Latest closing price per security (Kurser.Typ = 0 are ordinary quotes).
	quotes := map[int64]quote{}
	err = query(ctx, db, `SELECT [AktieID], [Datum], [Kurs], [KursID] FROM [Kurser] WHERE [Typ] = 0 OR [Typ] IS NULL`, func(v []any) {
		k, ok := toFloat(v[2])
		if !ok {
			return
		}
		id, d := toInt(v[0]), toTime(v[1])
		if q, seen := quotes[id]; !seen || !d.Before(q.datum) {
			quotes[id] = quote{kurs: k, datum: d}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("Kurser: %w", err)
	}

	var portfolios []*Portfolio
	byID := map[int64]*Portfolio{}
	err = query(ctx, db, `SELECT [PortföljID], [Namn], [Ägare], [Datum], [Anteckningar] FROM [Portföljer]`, func(v []any) {
		p := &Portfolio{ID: toInt(v[0]), Namn: toString(v[1]), Agare: toString(v[2]), Startdatum: toTime(v[3]), Anteckning: toString(v[4])}
		portfolios = append(portfolios, p)
		byID[p.ID] = p
	})
	if err != nil {
		return nil, fmt.Errorf("Portföljer: %w", err)
	}

	type key struct{ portfolj, aktie int64 }
	type tx struct {
		typ         int64
		antal, pris float64
		kommission  float64
		datum       time.Time
		id          int64
	}
	txs := map[key][]tx{}
	err = query(ctx, db, `SELECT [PortföljID], [AktieID], [Typ], [Antal], [Pris], [Kommission], [Datum], [AffärsID] FROM [Affärer]`, func(v []any) {
		antal, _ := toFloat(v[3])
		pris, _ := toFloat(v[4])
		kom, _ := toFloat(v[5])
		k := key{toInt(v[0]), toInt(v[1])}
		txs[k] = append(txs[k], tx{typ: toInt(v[2]), antal: antal, pris: pris, kommission: kom, datum: toTime(v[6]), id: toInt(v[7])})
	})
	if err != nil {
		return nil, fmt.Errorf("Affärer: %w", err)
	}

	for k, list := range txs {
		p := byID[k.portfolj]
		if p == nil {
			continue // transaction for a deleted portfolio
		}
		sort.Slice(list, func(i, j int) bool {
			if !list[i].datum.Equal(list[j].datum) {
				return list[i].datum.Before(list[j].datum)
			}
			return list[i].id < list[j].id
		})

		s := stocks[k.aktie]
		h := Holding{AktieID: k.aktie, Namn: s.namn, Tag: s.tag}
		if h.Namn == "" {
			h.Namn = fmt.Sprintf("Okänd (AktieID %d)", k.aktie)
		}
		// Average-cost method (genomsnittsmetoden), as used for Swedish tax.
		for _, t := range list {
			p.Affarer++
			p.Kommission += t.kommission
			if t.datum.After(p.SenastAffar) {
				p.SenastAffar = t.datum
			}
			switch t.typ {
			case typUtdelning:
				h.Utdelning += t.antal*t.pris - t.kommission
			case typSalj:
				n := math.Abs(t.antal)
				avg := 0.0
				if h.Antal > 0 {
					avg = h.Anskaffat / h.Antal
				}
				h.Realiserat += n*t.pris - t.kommission - avg*n
				h.Anskaffat -= avg * n
				h.Antal -= n
			default: // köp, split, fondemission, nyemission
				h.Antal += t.antal
				h.Anskaffat += t.antal*t.pris + t.kommission
			}
			if math.Abs(h.Antal) < 1e-9 {
				h.Antal, h.Anskaffat = 0, 0
			}
		}

		p.Realiserat += h.Realiserat
		p.Utdelning += h.Utdelning
		if h.Antal == 0 {
			p.Avslutade++
			continue
		}
		h.GAV = h.Anskaffat / h.Antal
		if q, ok := quotes[k.aktie]; ok {
			h.Kurs, h.KursDatum, h.HarKurs = q.kurs, q.datum, true
			h.Varde = h.Antal * q.kurs
		} else {
			h.Varde = h.Anskaffat
		}
		h.Orealiserat = h.Varde - h.Anskaffat
		p.Innehav = append(p.Innehav, h)
		p.Anskaffat += h.Anskaffat
		p.Varde += h.Varde
		p.Orealiserat += h.Orealiserat
	}

	sum := &Summary{Generated: time.Now()}
	sum.Total.Namn = "Totalt"
	for _, p := range portfolios {
		sort.Slice(p.Innehav, func(i, j int) bool { return p.Innehav[i].Varde > p.Innehav[j].Varde })
		sum.Portfolios = append(sum.Portfolios, *p)
		t := &sum.Total
		t.Anskaffat += p.Anskaffat
		t.Varde += p.Varde
		t.Orealiserat += p.Orealiserat
		t.Realiserat += p.Realiserat
		t.Utdelning += p.Utdelning
		t.Kommission += p.Kommission
		t.Affarer += p.Affarer
	}
	sort.SliceStable(sum.Portfolios, func(i, j int) bool {
		return strings.ToLower(sum.Portfolios[i].Namn) < strings.ToLower(sum.Portfolios[j].Namn)
	})
	return sum, nil
}

// query runs a SELECT and calls fn with the raw values of every row.
func query(ctx context.Context, db *sql.DB, q string, fn func([]any)) error {
	return queryArgs(ctx, db, q, nil, fn)
}

// queryArgs is query with ? parameters.
func queryArgs(ctx context.Context, db *sql.DB, q string, args []any, fn func([]any)) error {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		fn(vals)
	}
	return rows.Err()
}

// The helpers below accept whatever the driver returns: ODBC gives Currency
// columns as []byte decimals and dates as time.Time; SQLite may give text,
// integers or reals for any column, and "" for empty CSV cells.

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case int16:
		return float64(x), true
	case int8:
		return float64(x), true
	case uint8:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case []byte:
		return parseFloat(string(x))
	case string:
		return parseFloat(x)
	}
	return 0, false
}

func parseFloat(s string) (float64, bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", ".")
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func toInt(v any) int64 {
	f, _ := toFloat(v)
	return int64(math.Round(f))
}

func toString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return decodeText(x)
	case time.Time:
		return x.Format("2006-01-02")
	}
	return fmt.Sprint(v)
}

func toTime(v any) time.Time {
	switch x := v.(type) {
	case time.Time:
		return x
	case string, []byte:
		s := strings.TrimSpace(toString(x))
		for _, layout := range []string{"2006-01-02", "2006-01-02 15:04:05", time.RFC3339, "2006-01-02T15:04:05", "1/2/2006", "1/2/2006 15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

func pct(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return 100 * a / b
}
