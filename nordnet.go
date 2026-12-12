package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// Importing transactions from Nordnet ("Transaktioner och notor", exported
// as a UTF-16 tab-separated file). HEMAKTIE.EXE has no import; this follows
// how its own forms store transactions (transactions.go).
//
// Every imported transaction gets "Nordnet-id: <Id>" as the first line of
// Anteckningar. A row whose Id is already in Affärer (in any portfolio) is
// not imported again, so an updated export can be imported again and only
// the new rows are added. A transaction typed in by hand (without an Id)
// counts as the same when it is in the chosen portfolio and has the same
// security, type, date, number and price.
//
// How Nordnet's transaction types become HEMAKTIE's (Affärer.Typ):
//
//	KÖPT                               Köp, Kurs and Total Avgift as price and costs
//	SÅLT                               Sälj
//	UTDELNING                          Utdelning, Kurs per share; the tax rows with the
//	                                   same Verifikationsnummer (PRELSKATT UTD, KÄLLSKATT)
//	                                   are noted in Anteckningar
//	SPLIT UTTAG VP + SPLIT INLÄGG VP   one Split with the difference in number
//	TECKNING INLÄGG VP                 Nyemission at the subscription price
//	other ... INLÄGG ...               Köp at Inköpsvärde per share (0 if Nordnet has none)
//	other ... UTTAG ...                Sälj at Kurs; BYTE UTTAG VP at the Inköpsvärde of the
//	                                   BYTE INLÄGG VP with the same Verifikationsnummer, so
//	                                   the cost moves to the new security
//	TECKNING LIKVID, cash rows         not imported
//
// Amounts in another currency are converted to kronor with the row's
// Referensvalutakurs (or Växlingskurs). Securities are found by Aktier.Tag
// (the ISIN) or by name, ignoring case; a security that is not found is
// created as an Aktie with the ISIN as Tag.

// nnRow is one row of a Nordnet export.
type nnRow struct {
	ID, Depa, Typ, Namn, ISIN, Text, Verif, Makulerad string
	Datum                                             time.Time
	Antal, Kurs, Avgift, Belopp, Inkop                float64
	HarInkop                                          bool
	Valuta, AvgiftValuta, InkopValuta                 string
	Valutakurs                                        float64
	line                                              int
}

// decodeExport turns the bytes of an export into text: UTF-16 with a byte
// order mark, as Nordnet writes it, or UTF-8.
func decodeExport(b []byte) (string, error) {
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		le := b[0] == 0xFF
		b = b[2:]
		if len(b)%2 != 0 {
			return "", errors.New("filen är inte hel (UTF-16 med udda antal byte)")
		}
		u := make([]uint16, len(b)/2)
		for i := range u {
			if le {
				u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
			} else {
				u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
			}
		}
		return string(utf16.Decode(u)), nil
	}
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(b) {
		return "", errors.New("filen är varken UTF-16 eller UTF-8")
	}
	return string(b), nil
}

// parseExport reads the rows of an export (as text).
func parseExport(text string) ([]nnRow, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = '\t'
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	recs, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return nil, errors.New("filen är tom")
	}
	head := recs[0]
	col := map[string]int{}
	for i, h := range head {
		h = strings.TrimSpace(h)
		if _, dup := col[h]; !dup {
			col[h] = i
		}
	}
	for _, need := range []string{"Id", "Affärsdag", "Transaktionstyp", "Värdepapper", "Antal", "Kurs"} {
		if _, ok := col[need]; !ok {
			return nil, fmt.Errorf("kolumnen %q saknas – är det en export av Transaktioner och notor från Nordnet?", need)
		}
	}
	// The currency columns are all called Valuta; each follows its amount.
	valutaAfter := func(name string) int {
		if i, ok := col[name]; ok && i+1 < len(head) && strings.TrimSpace(head[i+1]) == "Valuta" {
			return i + 1
		}
		return -1
	}
	iValuta, iAvgiftValuta, iInkopValuta := valutaAfter("Belopp"), valutaAfter("Total Avgift"), valutaAfter("Inköpsvärde")

	var rows []nnRow
	var errs []string
	for n, rec := range recs[1:] {
		line := n + 2
		get := func(i int) string {
			if i >= 0 && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		field := func(name string) string {
			if i, ok := col[name]; ok {
				return get(i)
			}
			return ""
		}
		num := func(name string) (float64, bool) {
			s := field(name)
			if s == "" {
				return 0, false
			}
			f, ok := parseSigned(s)
			if !ok {
				errs = append(errs, fmt.Sprintf("rad %d: %s %q är inget tal", line, name, s))
			}
			return f, ok
		}
		if strings.Join(rec, "") == "" {
			continue
		}
		x := nnRow{
			ID: field("Id"), Depa: field("Depå"), Typ: strings.ToUpper(field("Transaktionstyp")),
			Namn: field("Värdepapper"), ISIN: strings.ToUpper(field("ISIN")), Text: field("Transaktionstext"),
			Verif: field("Verifikationsnummer"), Makulerad: field("Makuleringsdatum"),
			Valuta: strings.ToUpper(get(iValuta)), AvgiftValuta: strings.ToUpper(get(iAvgiftValuta)),
			InkopValuta: strings.ToUpper(get(iInkopValuta)), line: line,
		}
		if x.ID == "" {
			errs = append(errs, fmt.Sprintf("rad %d: Id saknas", line))
			continue
		}
		d := field("Affärsdag")
		if d == "" {
			d = field("Bokföringsdag")
		}
		t, err := time.Parse("2006-01-02", d)
		if err != nil {
			errs = append(errs, fmt.Sprintf("rad %d: datumet %q kan inte läsas", line, d))
			continue
		}
		x.Datum = t
		x.Antal, _ = num("Antal")
		x.Antal = math.Abs(x.Antal)
		x.Kurs, _ = num("Kurs")
		x.Avgift, _ = num("Total Avgift")
		x.Belopp, _ = num("Belopp")
		x.Inkop, x.HarInkop = num("Inköpsvärde")
		if v, ok := num("Referensvalutakurs"); ok && v > 0 {
			x.Valutakurs = v
		} else if v, ok := num("Växlingskurs"); ok && v > 0 {
			x.Valutakurs = v
		}
		rows = append(rows, x)
	}
	if len(errs) > 0 {
		if len(errs) > 10 {
			errs = append(errs[:10], fmt.Sprintf("och %d fel till", len(errs)-10))
		}
		return nil, errors.New(strings.Join(errs, "; "))
	}
	return rows, nil
}

// Import statuses.
const (
	importNy     = "ny"     // will be imported
	importFinns  = "finns"  // already in the database
	importHoppar = "hoppar" // not a transaction HEMAKTIE can hold
	importFel    = "fel"    // cannot be imported
)

// ImportItem is one transaction to import, made from one or more rows.
type ImportItem struct {
	IDs          []string
	Datum        time.Time
	NordnetTyp   string
	Namn, ISIN   string
	Typ          int64
	Antal        float64 // as stored: negative for a sale
	Pris         float64 // in kronor
	Kommission   float64 // in kronor
	Anteckningar string
	Status, Info string

	AktieID   int64  // 0 while the security is to be created
	aktieKey  string // the security's key among the new ones
	Existing  int64  // AffärsID of the transaction it matched
	PortfoljI int64  // portfolio of that transaction
}

func (it ImportItem) TypNamn() string {
	if it.Status == importHoppar || it.Status == importFel {
		return ""
	}
	return transTypeName(it.Typ)
}

// ImportPlan is what an import will do.
type ImportPlan struct {
	PortfoljID int64
	Portfolj   string
	Items      []ImportItem
	NyaAktier  []string // names of securities to create
	Antal      map[string]int

	newStocks map[string]*newStock // by key
}

type newStock struct {
	Namn, ISIN string
	id         int64
}

// mapRows turns export rows into transactions, before looking at the
// database.
func mapRows(rows []nnRow) []ImportItem {
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].Datum.Equal(rows[j].Datum) {
			return rows[i].Datum.Before(rows[j].Datum)
		}
		a, _ := strconv.ParseInt(rows[i].ID, 10, 64)
		b, _ := strconv.ParseInt(rows[j].ID, 10, 64)
		return a < b
	})
	byVerif := map[string][]*nnRow{}
	for i := range rows {
		if v := rows[i].Verif; v != "" {
			byVerif[v] = append(byVerif[v], &rows[i])
		}
	}
	seen := map[string]bool{}
	done := map[*nnRow]bool{}
	var items []ImportItem

	for i := range rows {
		x := &rows[i]
		if done[x] {
			continue
		}
		done[x] = true
		it := ImportItem{IDs: []string{x.ID}, Datum: x.Datum, NordnetTyp: x.Typ, Namn: x.Namn, ISIN: x.ISIN}
		skip := func(info string) {
			it.Status, it.Info = importHoppar, info
			items = append(items, it)
		}
		if seen[x.ID] {
			continue // the same row in two files
		}
		seen[x.ID] = true
		if x.Makulerad != "" {
			skip("makulerad " + x.Makulerad)
			continue
		}
		if x.Namn == "" {
			skip("ingen affär i ett värdepapper")
			continue
		}
		fx := func(valuta string) (float64, bool) {
			if valuta == "" || valuta == "SEK" {
				return 1, true
			}
			return x.Valutakurs, x.Valutakurs > 0
		}
		kursFx, ok1 := fx(x.Valuta)
		avgFx, ok2 := fx(x.AvgiftValuta)
		if !ok1 || !ok2 {
			it.Status, it.Info = importFel, "valutakurs saknas för "+x.Valuta
			items = append(items, it)
			continue
		}
		var notes []string
		if x.Valuta != "" && x.Valuta != "SEK" {
			notes = append(notes, fmt.Sprintf("Kurs %s %s, valutakurs %s", swedish4(x.Kurs), x.Valuta, swedish4(x.Valutakurs)))
		}
		partners := func(pred func(*nnRow) bool) []*nnRow {
			var l []*nnRow
			for _, y := range byVerif[x.Verif] {
				if y != x && !done[y] && pred(y) {
					l = append(l, y)
				}
			}
			return l
		}
		inkopPerStyck := func(y *nnRow) float64 {
			if !y.HarInkop || y.Antal == 0 {
				return 0
			}
			f, ok := fx(y.InkopValuta)
			if !ok {
				f = 1
			}
			return y.Inkop * f / y.Antal
		}
		in := strings.Contains(x.Typ, "INLÄGG")
		out := strings.Contains(x.Typ, "UTTAG") || x.Typ == "TECKNING UT RÄTTER"

		switch {
		case x.Typ == "KÖPT":
			it.Typ, it.Antal, it.Pris, it.Kommission = typKop, x.Antal, x.Kurs*kursFx, x.Avgift*avgFx
		case x.Typ == "SÅLT":
			it.Typ, it.Antal, it.Pris, it.Kommission = typSalj, -x.Antal, x.Kurs*kursFx, x.Avgift*avgFx
		case x.Typ == "UTDELNING":
			it.Typ, it.Antal, it.Pris = typUtdelning, x.Antal, x.Kurs*kursFx
			if x.Kurs == 0 && x.Antal != 0 {
				it.Pris = x.Belopp * kursFx / x.Antal
			}
			for _, y := range partners(func(y *nnRow) bool { return strings.Contains(y.Typ, "SKATT") }) {
				done[y], seen[y.ID] = true, true
				it.IDs = append(it.IDs, y.ID)
				label := map[string]string{"PRELSKATT UTD": "Preliminärskatt", "KÄLLSKATT": "Källskatt"}[y.Typ]
				if label == "" {
					label = y.Typ
				}
				notes = append(notes, fmt.Sprintf("%s %s %s", label, swedish4(y.Belopp), y.Valuta))
			}
		case strings.Contains(x.Typ, "SKATT"):
			skip("skatt utan utdelning")
			continue
		case strings.HasPrefix(x.Typ, "SPLIT"):
			other := partners(func(y *nnRow) bool { return strings.HasPrefix(y.Typ, "SPLIT") })
			if len(other) != 1 {
				it.Status, it.Info = importFel, "splitens andra rad saknas"
				items = append(items, it)
				continue
			}
			y := other[0]
			done[y], seen[y.ID] = true, true
			it.IDs = append(it.IDs, y.ID)
			ut, inl := x, y
			if strings.Contains(x.Typ, "INLÄGG") {
				ut, inl = y, x
			}
			it.Namn, it.ISIN = inl.Namn, inl.ISIN
			it.NordnetTyp = "SPLIT"
			it.Typ, it.Antal = typSplit, inl.Antal-ut.Antal
			if it.Antal == 0 {
				skip("split utan ändrat antal")
				continue
			}
		case x.Typ == "TECKNING LIKVID":
			skip("betalning för teckningen (se TECKNING INLÄGG VP)")
			continue
		case x.Typ == "TECKNING INLÄGG VP":
			it.Typ, it.Antal, it.Pris = typNyemission, x.Antal, x.Kurs*kursFx
			if x.Kurs == 0 {
				it.Pris = inkopPerStyck(x)
			}
		case in:
			it.Typ, it.Antal, it.Pris = typKop, x.Antal, inkopPerStyck(x)
			if !x.HarInkop && x.Kurs > 0 {
				it.Pris = x.Kurs * kursFx
			}
			if it.Pris == 0 && !strings.HasPrefix(x.Typ, "TILLDELNING") {
				it.Info = "inget anskaffningsvärde"
			}
		case out:
			it.Typ, it.Antal, it.Pris = typSalj, -x.Antal, x.Kurs*kursFx
			if x.Kurs == 0 && x.Antal != 0 && strings.HasPrefix(x.Typ, "BYTE") {
				// A swap (BTA for shares): sell at the cost of what was taken in.
				for _, y := range partners(func(y *nnRow) bool { return strings.Contains(y.Typ, "INLÄGG") }) {
					if y.HarInkop {
						it.Pris = y.Inkop / x.Antal
						if f, ok := fx(y.InkopValuta); ok {
							it.Pris *= f
						}
					}
				}
			}
		default:
			skip("ingen affär i ett värdepapper")
			continue
		}
		if it.Antal == 0 {
			skip("antalet är 0")
			continue
		}
		if x.Depa != "" {
			notes = append([]string{"Depå " + x.Depa}, notes...)
		}
		if x.Text != "" {
			notes = append(notes, x.Text)
		}
		ids := append([]string(nil), it.IDs...)
		sort.Strings(ids)
		it.Anteckningar = "Nordnet-id: " + strings.Join(ids, ", ") + "\r\n" + it.NordnetTyp
		if len(notes) > 0 {
			it.Anteckningar += ". " + strings.Join(notes, ". ")
		}
		it.Status = importNy
		items = append(items, it)
	}
	return items
}

// swedish4 formats an amount from the export, with up to 4 decimals.
func swedish4(f float64) string {
	s := strings.TrimRight(strings.TrimRight(strconv.FormatFloat(f, 'f', 4, 64), "0"), ".")
	return strings.ReplaceAll(strings.ReplaceAll(s, "-", "−"), ".", ",")
}

var nordnetIDs = regexp.MustCompile(`Nordnet-id: *([0-9][0-9, ]*)`)

// planImport reads the exports and checks every transaction against the
// database.
func planImport(ctx context.Context, db *sql.DB, portfolj int64, texts []string) (*ImportPlan, error) {
	namn, _, err := portfolioInfo(ctx, db, portfolj)
	if err != nil {
		return nil, err
	}
	var rows []nnRow
	for i, t := range texts {
		r, err := parseExport(t)
		if err != nil {
			if len(texts) > 1 {
				return nil, fmt.Errorf("fil %d: %w", i+1, err)
			}
			return nil, err
		}
		rows = append(rows, r...)
	}
	p := &ImportPlan{PortfoljID: portfolj, Portfolj: namn, Antal: map[string]int{}, newStocks: map[string]*newStock{}}
	p.Items = mapRows(rows)

	// Securities: by ISIN in Tag, then by name.
	byTag, byName := map[string]int64{}, map[string]int64{}
	if err := query(ctx, db, `SELECT [AktieID], [Namn], [Tag] FROM [Aktier]`, func(v []any) {
		id := toInt(v[0])
		if n := strings.ToLower(strings.TrimSpace(toString(v[1]))); n != "" {
			if _, dup := byName[n]; !dup {
				byName[n] = id
			}
		}
		if t := strings.ToUpper(strings.TrimSpace(toString(v[2]))); t != "" {
			if _, dup := byTag[t]; !dup {
				byTag[t] = id
			}
		}
	}); err != nil {
		return nil, fmt.Errorf("Aktier: %w", err)
	}
	newByISIN := map[string]string{}

	// Transactions already in the database.
	type existing struct {
		id, portfolj, aktie, typ int64
		antal, pris              float64
		datum                    time.Time
		used                     bool
	}
	tagged := map[string]*existing{}
	var untagged []*existing
	if err := query(ctx, db, `SELECT [AffärsID], [PortföljID], [AktieID], [Typ], [Antal], [Pris], [Datum], [Anteckningar] FROM [Affärer]`, func(v []any) {
		e := &existing{id: toInt(v[0]), portfolj: toInt(v[1]), aktie: toInt(v[2]), typ: toInt(v[3]), datum: toTime(v[6])}
		e.antal, _ = toFloat(v[4])
		e.pris, _ = toFloat(v[5])
		if m := nordnetIDs.FindStringSubmatch(toString(v[7])); m != nil {
			for _, id := range strings.Split(m[1], ",") {
				if id = strings.TrimSpace(id); id != "" {
					tagged[id] = e
				}
			}
			return
		}
		if e.portfolj == portfolj {
			untagged = append(untagged, e)
		}
	}); err != nil {
		return nil, fmt.Errorf("Affärer: %w", err)
	}

	for i := range p.Items {
		it := &p.Items[i]
		if it.Status != importNy {
			p.Antal[it.Status]++
			continue
		}
		// Already imported?
		for _, id := range it.IDs {
			if e := tagged[id]; e != nil {
				it.Status, it.Existing, it.PortfoljI = importFinns, e.id, e.portfolj
				break
			}
		}
		// Which security?
		name := strings.TrimSpace(it.Namn)
		if utf8.RuneCountInString(name) > 50 {
			name = string([]rune(name)[:50])
		}
		key := strings.ToLower(name)
		switch {
		case it.ISIN != "" && byTag[it.ISIN] != 0:
			it.AktieID = byTag[it.ISIN]
		case byName[key] != 0:
			it.AktieID = byName[key]
		case it.ISIN != "" && newByISIN[it.ISIN] != "":
			it.aktieKey = newByISIN[it.ISIN]
		default:
			if err := checkText(name); err != nil {
				it.Status, it.Info = importFel, "namnet: "+err.Error()
				break
			}
			it.aktieKey = key
			if p.newStocks[key] == nil && it.Status == importNy {
				p.newStocks[key] = &newStock{Namn: name, ISIN: it.ISIN}
				p.NyaAktier = append(p.NyaAktier, name)
			}
			if it.ISIN != "" {
				newByISIN[it.ISIN] = key
			}
		}
		// Typed in by hand?
		if it.Status == importNy && it.AktieID != 0 {
			for _, e := range untagged {
				if !e.used && e.aktie == it.AktieID && e.typ == it.Typ && sameDay(e.datum, it.Datum) &&
					math.Abs(e.antal-it.Antal) < 1e-6 && math.Abs(e.pris-it.Pris) < 0.01 {
					e.used = true
					it.Status, it.Existing, it.PortfoljI, it.Info = importFinns, e.id, e.portfolj, "inlagd utan Nordnet-id"
					break
				}
			}
		}
		p.Antal[it.Status]++
	}
	return p, nil
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// runImport stores the new securities and transactions of a plan in one
// database transaction and returns how many transactions were added.
func runImport(ctx context.Context, db *sql.DB, p *ImportPlan) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for i := range p.Items {
		it := &p.Items[i]
		if it.Status != importNy {
			continue
		}
		if it.AktieID == 0 {
			s := p.newStocks[it.aktieKey]
			if s == nil {
				return 0, fmt.Errorf("värdepappret %q saknas", it.Namn)
			}
			if s.id == 0 {
				svensk := strings.HasPrefix(s.ISIN, "SE")
				res, err := tx.ExecContext(ctx,
					`INSERT INTO [Aktier] ([Namn], [BranchID], [Tag], [ListID], [Typ], [Svensk], [Uppdateras], [LarmUpp], [LarmNer]) VALUES (?, -1, ?, -1, 0, ?, ?, 0, 0)`,
					s.Namn, nullable(s.ISIN), svensk, false)
				if err != nil {
					return 0, fmt.Errorf("Aktier: %w", err)
				}
				if s.id = lastID(ctx, tx, res, "Aktier", "AktieID", `[Namn] = ?`, s.Namn); s.id == 0 {
					return 0, fmt.Errorf("kunde inte läsa AktieID för %q", s.Namn)
				}
			}
			it.AktieID = s.id
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO [Affärer] ([PortföljID], [AktieID], [Antal], [Pris], [Kommission], [Datum], [Anteckningar], [Typ], [Ikon]) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.PortfoljID, it.AktieID, it.Antal, round4(it.Pris), round4(it.Kommission), dateParam(it.Datum), it.Anteckningar,
			it.Typ, transIkon(it.Typ, it.Antal))
		if err != nil {
			return 0, fmt.Errorf("Affärer: %w", err)
		}
		n++
	}
	return n, tx.Commit()
}

// round4 rounds to the 4 decimals of a Jet Currency column.
func round4(f float64) float64 { return math.Round(f*10000) / 10000 }
