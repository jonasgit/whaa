// Command hemaktie serves a summary of the portfolios in the HEMAKTIE
// database and opens it in the default browser. Portfolios, securities and
// transactions can be created and deleted from the page, transactions
// changed, and prices added, changed and deleted, as in HEMAKTIE.EXE (see
// edit.go, stocks.go, transactions.go and kurser.go).
// Transactions can also be imported from Nordnet (nordnet.go).
//
// 32-bit Windows builds read HEMAKTIE.MDB through the Microsoft Access ODBC
// driver (db_odbc.go); all other builds read HEMAKTIE.sqlite (db_sqlite.go),
// as made by whaa2sqlite.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed templates/*.html
var templateFS embed.FS

func main() {
	dbFlag := flag.String("db", "", "path to "+dbFileName+" (default: next to the program, then the current folder)")
	addr := flag.String("addr", "127.0.0.1:0", "address to listen on (port 0 picks a free port)")
	noBrowser := flag.Bool("no-browser", false, "do not open the default browser")
	flag.Parse()

	path, err := findDB(*dbFlag)
	if err != nil {
		fail(err)
	}
	db, err := openDB(path)
	if err != nil {
		fail(fmt.Errorf("open %s: %w", path, err))
	}
	defer db.Close()

	// Read once before serving, so a broken database is reported here and
	// no browser is opened for it.
	dirErr := checkDirWritable(filepath.Dir(path))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if _, err := loadSummary(ctx, db); err != nil {
		cancel()
		if dirErr != nil {
			// The Access driver cannot open the file at all ("Could not
			// lock file") when it cannot create its lock file.
			fail(fmt.Errorf("read %s: %w\nThe folder %s cannot be written (%v). The database driver keeps a lock file (%s) next to the database: make the folder writable for this user, or move the database to a folder that is.",
				path, err, filepath.Dir(path), dirErr, lockFileName(path)))
		}
		fail(fmt.Errorf("read %s: %w", path, err))
	}
	cancel()

	tmpl := template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html"))
	app := &app{db: db, path: path, tmpl: tmpl, token: newToken(), quit: make(chan struct{})}
	switch err := checkWritable(path); {
	case err != nil:
		app.readOnly = fmt.Sprintf("Databasfilen %s är skrivskyddad, så inga ändringar kan sparas. Ta bort skrivskyddet (Egenskaper, rutan Skrivskyddad) och starta om programmet.", path)
		fmt.Fprintf(os.Stderr, "warning: %s cannot be written (%v): changes will fail. Remove its read-only attribute and restart.\n", path, err)
	case dirErr != nil:
		app.readOnly = fmt.Sprintf("Mappen %s är skrivskyddad, så inga ändringar kan sparas: databasen behöver kunna skapa filen %s där. Gör mappen skrivbar, eller flytta databasen till en mapp som är det, och starta om programmet.", filepath.Dir(path), lockFileName(path))
		fmt.Fprintf(os.Stderr, "warning: the folder %s cannot be written (%v): changes will fail, as the database needs to create %s there. Make the folder writable, or move the database, and restart.\n", filepath.Dir(path), dirErr, lockFileName(path))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", app.serveSummary)
	mux.HandleFunc("POST /avsluta", app.serveQuit)
	mux.HandleFunc("GET /ny", app.serveNew)
	mux.HandleFunc("POST /portfoljer", app.create)
	mux.HandleFunc("GET /portfoljer/{id}/radera", app.serveDelete)
	mux.HandleFunc("POST /portfoljer/{id}/radera", app.delete)
	mux.HandleFunc("GET /aktier", app.serveStocks)
	mux.HandleFunc("GET /aktier/ny", app.serveNewStock)
	mux.HandleFunc("POST /aktier", app.createStock)
	mux.HandleFunc("GET /aktier/{id}/radera", app.serveDeleteStock)
	mux.HandleFunc("POST /aktier/{id}/radera", app.deleteStock)
	mux.HandleFunc("GET /aktier/{id}/kurser", app.serveKurser)
	mux.HandleFunc("GET /aktier/{id}/kurser/ny", app.serveNewKurs)
	mux.HandleFunc("POST /aktier/{id}/kurser", app.createKurs)
	mux.HandleFunc("GET /import", app.serveImport)
	mux.HandleFunc("POST /import", app.previewImport)
	mux.HandleFunc("POST /import/spara", app.saveImport)
	mux.HandleFunc("GET /kurser/{id}/andra", app.serveEditKurs)
	mux.HandleFunc("POST /kurser/{id}/andra", app.editKurs)
	mux.HandleFunc("GET /kurser/{id}/radera", app.serveDeleteKurs)
	mux.HandleFunc("POST /kurser/{id}/radera", app.deleteKurs)
	mux.HandleFunc("GET /portfoljer/{id}/affarer", app.serveTrans)
	mux.HandleFunc("GET /affarer/ny", app.serveNewTrans)
	mux.HandleFunc("POST /affarer", app.createTrans)
	mux.HandleFunc("GET /affarer/{id}/andra", app.serveEditTrans)
	mux.HandleFunc("POST /affarer/{id}/andra", app.editTrans)
	mux.HandleFunc("GET /affarer/{id}/radera", app.serveDeleteTrans)
	mux.HandleFunc("POST /affarer/{id}/radera", app.deleteTrans)
	mux.HandleFunc("GET /portfoljer/{id}/aktier/{aktie}/radera", app.serveDeleteStockTrans)
	mux.HandleFunc("POST /portfoljer/{id}/aktier/{aktie}/radera", app.deleteStockTrans)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fail(err)
	}
	url := "http://" + browserHost(ln.Addr().(*net.TCPAddr)) + "/"
	log.Printf("database %s", path)
	log.Printf("serving %s  (Ctrl+C to stop)", url)

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	if !*noBrowser {
		if err := openBrowser(url); err != nil {
			log.Printf("could not open a browser (%v); open %s yourself", err, url)
		}
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	select {
	case <-stop:
	case <-app.quit:
		log.Printf("stopped from the browser")
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
}

type app struct {
	db    *sql.DB
	path  string
	tmpl  *template.Template
	token string // guards the POST forms against other web sites (CSRF)
	// readOnly says, for the summary page, why changes cannot be saved, or
	// is "" when they can. When the file is read-only the Access driver
	// opens it without complaint, and every change fails ("Could not delete
	// from specified tables", "Operation must use an updateable query").
	readOnly string
	quit     chan struct{} // closed by "Avsluta" to stop the program
	quitOnce sync.Once
}

// serveQuit answers "Avsluta": it says goodbye and stops the program. The
// server finishes this response before it shuts down.
func (a *app) serveQuit(w http.ResponseWriter, r *http.Request) {
	if !a.checkToken(w, r) {
		return
	}
	a.render(w, http.StatusOK, "quit.html", nil)
	a.quitOnce.Do(func() { close(a.quit) })
}

// checkWritable reports whether the database file can be opened for
// writing, without changing it.
func checkWritable(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// checkDirWritable reports whether a file can be created in dir, as the
// database driver must (the Access driver's lock file, SQLite's journal).
func checkDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".hemaktie-check-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

func newToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (a *app) render(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := a.tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("template %s: %v", name, err)
	}
}

func (a *app) serveSummary(w http.ResponseWriter, r *http.Request) {
	sum, err := loadSummary(r.Context(), a.db)
	if err != nil {
		log.Printf("summary: %v", err)
		http.Error(w, "Kunde inte läsa databasen: "+err.Error(), http.StatusInternalServerError)
		return
	}
	sum.DBPath = a.path
	sum.Driver = dbFileName
	sum.ReadOnly = a.readOnly
	sum.Token = a.token
	a.render(w, http.StatusOK, "summary.html", sum)
}

// newPage is the data for new.html.
type newPage struct {
	Token  string
	Errors []string
	Fields []fieldValue
}

type fieldValue struct {
	formField
	Value string
}

func (a *app) newPage(f *PortfolioForm, errs []string) newPage {
	p := newPage{Token: a.token, Errors: errs}
	for _, fld := range portfolioFields {
		p.Fields = append(p.Fields, fieldValue{fld, *fld.get(f)})
	}
	return p
}

func (a *app) serveNew(w http.ResponseWriter, r *http.Request) {
	a.render(w, http.StatusOK, "new.html", a.newPage(&PortfolioForm{}, nil))
}

// checkToken rejects a POST that did not come from one of our own pages.
func (a *app) checkToken(w http.ResponseWriter, r *http.Request) bool {
	if subtle.ConstantTimeCompare([]byte(r.PostFormValue("token")), []byte(a.token)) != 1 {
		http.Error(w, "Ogiltig begäran. Ladda om sidan och försök igen.", http.StatusForbidden)
		return false
	}
	return true
}

func (a *app) create(w http.ResponseWriter, r *http.Request) {
	if !a.checkToken(w, r) {
		return
	}
	var f PortfolioForm
	for _, fld := range portfolioFields {
		*fld.get(&f) = r.PostFormValue(fld.Name)
	}
	if errs := f.validate(); len(errs) > 0 {
		a.render(w, http.StatusUnprocessableEntity, "new.html", a.newPage(&f, errs))
		return
	}
	id, err := createPortfolio(r.Context(), a.db, f)
	if err != nil {
		log.Printf("create portfolio: %v", err)
		a.render(w, http.StatusInternalServerError, "new.html", a.newPage(&f, []string{"Kunde inte spara portföljen: " + err.Error()}))
		return
	}
	log.Printf("created portfolio %d %q", id, f.Namn)
	target := "/"
	if id > 0 {
		target = fmt.Sprintf("/#p%d", id)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return 0, false
	}
	return id, true
}

func (a *app) serveDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	namn, affarer, err := portfolioInfo(r.Context(), a.db, id)
	if errors.Is(err, errNoPortfolio) {
		http.Error(w, "Portföljen finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Kunde inte läsa databasen: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.render(w, http.StatusOK, "delete.html", map[string]any{
		"ID": id, "Namn": namn, "Affarer": affarer, "Token": a.token,
	})
}

func (a *app) delete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !a.checkToken(w, r) {
		return
	}
	err := deletePortfolio(r.Context(), a.db, id)
	if errors.Is(err, errNoPortfolio) {
		http.Error(w, "Portföljen finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("delete portfolio %d: %v", id, err)
		http.Error(w, "Kunde inte radera portföljen: "+err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("deleted portfolio %d", id)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) serveStocks(w http.ResponseWriter, r *http.Request) {
	stocks, err := loadStocks(r.Context(), a.db)
	if err != nil {
		log.Printf("stocks: %v", err)
		http.Error(w, "Kunde inte läsa databasen: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.render(w, http.StatusOK, "stocks.html", map[string]any{"Stocks": stocks, "Driver": dbFileName})
}

func (a *app) renderStockForm(w http.ResponseWriter, r *http.Request, status int, f StockForm, errs []string) {
	listor, branscher, err := loadLookups(r.Context(), a.db)
	if err != nil {
		http.Error(w, "Kunde inte läsa databasen: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.render(w, status, "stock_new.html", map[string]any{
		"Token": a.token, "Errors": errs, "Form": f, "Types": stockTypes,
		"Listor": listor, "Branscher": branscher,
	})
}

func (a *app) serveNewStock(w http.ResponseWriter, r *http.Request) {
	a.renderStockForm(w, r, http.StatusOK, newStockForm(), nil)
}

func (a *app) createStock(w http.ResponseWriter, r *http.Request) {
	if !a.checkToken(w, r) {
		return
	}
	num := func(name string, def int64) int64 {
		n, err := strconv.ParseInt(r.PostFormValue(name), 10, 64)
		if err != nil {
			return def
		}
		return n
	}
	f := StockForm{
		Namn: r.PostFormValue("namn"), Tag: r.PostFormValue("tag"), Anteckningar: r.PostFormValue("anteckningar"),
		Typ: num("typ", -1), ListID: num("lista", -1), BranchID: num("bransch", -1),
		Svensk: r.PostFormValue("svensk") != "", Uppdateras: r.PostFormValue("uppdateras") != "",
		LarmUpp: r.PostFormValue("larmupp"), LarmNer: r.PostFormValue("larmner"),
	}
	errs, err := f.validate(r.Context(), a.db)
	if err != nil {
		errs = []string{"Kunde inte läsa databasen: " + err.Error()}
	}
	if len(errs) > 0 {
		a.renderStockForm(w, r, http.StatusUnprocessableEntity, f, errs)
		return
	}
	id, err := createStock(r.Context(), a.db, f)
	if err != nil {
		log.Printf("create stock: %v", err)
		a.renderStockForm(w, r, http.StatusInternalServerError, f, []string{"Kunde inte spara värdepappret: " + err.Error()})
		return
	}
	log.Printf("created stock %d %q", id, f.Namn)
	target := "/aktier"
	if id > 0 {
		target = fmt.Sprintf("/aktier#a%d", id)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *app) serveDeleteStock(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	stocks, err := loadStocks(r.Context(), a.db)
	if err != nil {
		http.Error(w, "Kunde inte läsa databasen: "+err.Error(), http.StatusInternalServerError)
		return
	}
	for _, s := range stocks {
		if s.ID == id {
			a.render(w, http.StatusOK, "stock_delete.html", map[string]any{"Stock": s, "Token": a.token})
			return
		}
	}
	http.Error(w, "Värdepappret finns inte.", http.StatusNotFound)
}

func (a *app) deleteStock(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !a.checkToken(w, r) {
		return
	}
	switch err := deleteStock(r.Context(), a.db, id); {
	case errors.Is(err, errNoStock):
		http.Error(w, "Värdepappret finns inte.", http.StatusNotFound)
	case errors.Is(err, errStockHeld):
		// Someone added a transaction since the question was shown.
		http.Redirect(w, r, fmt.Sprintf("/aktier/%d/radera", id), http.StatusSeeOther)
	case err != nil:
		log.Printf("delete stock %d: %v", id, err)
		http.Error(w, "Kunde inte radera värdepappret: "+err.Error(), http.StatusInternalServerError)
	default:
		log.Printf("deleted stock %d", id)
		http.Redirect(w, r, "/aktier", http.StatusSeeOther)
	}
}

func (a *app) dbError(w http.ResponseWriter, err error) {
	log.Printf("database: %v", err)
	http.Error(w, "Kunde inte läsa databasen: "+err.Error(), http.StatusInternalServerError)
}

func (a *app) serveTrans(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := loadTrans(r.Context(), a.db, id)
	if errors.Is(err, errNoPortfolio) {
		http.Error(w, "Portföljen finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		a.dbError(w, err)
		return
	}
	a.render(w, http.StatusOK, "trans.html", p)
}

// names reads id and name of every row of a table, sorted by name.
func names(ctx context.Context, db *sql.DB, table, id string) ([]Lookup, error) {
	var l []Lookup
	err := query(ctx, db, fmt.Sprintf(`SELECT [%s], [Namn] FROM [%s]`, id, table), func(v []any) {
		l = append(l, Lookup{toInt(v[0]), toString(v[1])})
	})
	sort.Slice(l, func(i, j int) bool { return strings.ToLower(l[i].Beteckning) < strings.ToLower(l[j].Beteckning) })
	return l, err
}

func (a *app) renderTransForm(w http.ResponseWriter, r *http.Request, status int, f TransForm, errs []string) {
	portf, err := names(r.Context(), a.db, "Portföljer", "PortföljID")
	if err != nil {
		a.dbError(w, err)
		return
	}
	aktier, err := names(r.Context(), a.db, "Aktier", "AktieID")
	if err != nil {
		a.dbError(w, err)
		return
	}
	a.render(w, status, "trans_new.html", map[string]any{
		"Token": a.token, "Errors": errs, "Form": f, "Types": transTypes,
		"Portfoljer": portf, "Aktier": aktier,
	})
}

func formInt(r *http.Request, name string, def int64) int64 {
	n, err := strconv.ParseInt(r.FormValue(name), 10, 64)
	if err != nil {
		return def
	}
	return n
}

func (a *app) serveNewTrans(w http.ResponseWriter, r *http.Request) {
	a.renderTransForm(w, r, http.StatusOK, newTransForm(formInt(r, "portfolj", 0), formInt(r, "aktie", 0)), nil)
}

func (a *app) createTrans(w http.ResponseWriter, r *http.Request) {
	if !a.checkToken(w, r) {
		return
	}
	f := TransForm{
		PortfoljID: formInt(r, "portfolj", 0), AktieID: formInt(r, "aktie", 0), Typ: formInt(r, "typ", -1),
		Antal: r.PostFormValue("antal"), Pris: r.PostFormValue("pris"), Kommission: r.PostFormValue("kommission"),
		Datum: r.PostFormValue("datum"), Anteckningar: r.PostFormValue("anteckningar"),
	}
	errs, err := f.validate(r.Context(), a.db)
	if err != nil {
		errs = []string{"Kunde inte läsa databasen: " + err.Error()}
	}
	if len(errs) > 0 {
		a.renderTransForm(w, r, http.StatusUnprocessableEntity, f, errs)
		return
	}
	id, err := createTrans(r.Context(), a.db, f)
	if err != nil {
		log.Printf("create transaction: %v", err)
		a.renderTransForm(w, r, http.StatusInternalServerError, f, []string{"Kunde inte spara affären: " + err.Error()})
		return
	}
	log.Printf("created transaction %d (portfolio %d, stock %d, %s %s)", id, f.PortfoljID, f.AktieID, transTypeName(f.Typ), f.Antal)
	target := fmt.Sprintf("/portfoljer/%d/affarer#a%d", f.PortfoljID, f.AktieID)
	if id > 0 {
		target = fmt.Sprintf("/portfoljer/%d/affarer#t%d", f.PortfoljID, id)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *app) serveEditTrans(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	f, err := editTransForm(r.Context(), a.db, id)
	if errors.Is(err, errNoTrans) {
		http.Error(w, "Affären finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		a.dbError(w, err)
		return
	}
	a.renderTransForm(w, r, http.StatusOK, f, nil)
}

func (a *app) editTrans(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !a.checkToken(w, r) {
		return
	}
	// The portfolio, security and type cannot be changed, as in the
	// original, so they come from the database and not from the form.
	f, err := editTransForm(r.Context(), a.db, id)
	if errors.Is(err, errNoTrans) {
		http.Error(w, "Affären finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		a.dbError(w, err)
		return
	}
	f.Antal, f.Pris, f.Kommission = r.PostFormValue("antal"), r.PostFormValue("pris"), r.PostFormValue("kommission")
	f.Datum, f.Anteckningar = r.PostFormValue("datum"), r.PostFormValue("anteckningar")
	errs, err := f.validate(r.Context(), a.db)
	if err != nil {
		errs = []string{"Kunde inte läsa databasen: " + err.Error()}
	}
	if len(errs) > 0 {
		a.renderTransForm(w, r, http.StatusUnprocessableEntity, f, errs)
		return
	}
	switch err := updateTrans(r.Context(), a.db, f); {
	case errors.Is(err, errNoTrans):
		http.Error(w, "Affären finns inte.", http.StatusNotFound)
	case err != nil:
		log.Printf("change transaction %d: %v", id, err)
		a.renderTransForm(w, r, http.StatusInternalServerError, f, []string{"Kunde inte spara affären: " + err.Error()})
	default:
		log.Printf("changed transaction %d (%s %s)", id, transTypeName(f.Typ), f.Antal)
		http.Redirect(w, r, fmt.Sprintf("/portfoljer/%d/affarer#t%d", f.PortfoljID, id), http.StatusSeeOther)
	}
}

func (a *app) serveDeleteTrans(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	t, portfolj, err := transInfo(r.Context(), a.db, id)
	if errors.Is(err, errNoTrans) {
		http.Error(w, "Affären finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		a.dbError(w, err)
		return
	}
	a.render(w, http.StatusOK, "trans_delete.html", map[string]any{
		"Trans": t, "Token": a.token,
		"Action": fmt.Sprintf("/affarer/%d/radera", id),
		"Back":   fmt.Sprintf("/portfoljer/%d/affarer#t%d", portfolj, id),
	})
}

func (a *app) deleteTrans(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !a.checkToken(w, r) {
		return
	}
	t, portfolj, err := transInfo(r.Context(), a.db, id)
	if err == nil {
		err = deleteTrans(r.Context(), a.db, id)
	}
	if errors.Is(err, errNoTrans) {
		http.Error(w, "Affären finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("delete transaction %d: %v", id, err)
		http.Error(w, "Kunde inte radera affären: "+err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("deleted transaction %d", id)
	http.Redirect(w, r, fmt.Sprintf("/portfoljer/%d/affarer#a%d", portfolj, t.AktieID), http.StatusSeeOther)
}

// stockTransTarget reads the portfolio and security of a "delete all"
// request and how many transactions it would delete.
func (a *app) stockTransTarget(w http.ResponseWriter, r *http.Request) (p *PortfolioTrans, st *StockTrans, ok bool) {
	pid, ok := pathID(w, r)
	if !ok {
		return nil, nil, false
	}
	aid, err := strconv.ParseInt(r.PathValue("aktie"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return nil, nil, false
	}
	p, err = loadTrans(r.Context(), a.db, pid)
	if errors.Is(err, errNoPortfolio) {
		http.Error(w, "Portföljen finns inte.", http.StatusNotFound)
		return nil, nil, false
	}
	if err != nil {
		a.dbError(w, err)
		return nil, nil, false
	}
	for i := range p.Aktier {
		if p.Aktier[i].AktieID == aid {
			return p, &p.Aktier[i], true
		}
	}
	http.Error(w, "Portföljen har inga affärer i värdepappret.", http.StatusNotFound)
	return nil, nil, false
}

func (a *app) serveDeleteStockTrans(w http.ResponseWriter, r *http.Request) {
	p, st, ok := a.stockTransTarget(w, r)
	if !ok {
		return
	}
	a.render(w, http.StatusOK, "trans_delete.html", map[string]any{
		"Trans": nil, "Aktie": st.Namn, "Antal": len(st.Affarer), "Portfolj": p.Namn, "Token": a.token,
		"Action": fmt.Sprintf("/portfoljer/%d/aktier/%d/radera", p.ID, st.AktieID),
		"Back":   fmt.Sprintf("/portfoljer/%d/affarer#a%d", p.ID, st.AktieID),
	})
}

func (a *app) deleteStockTrans(w http.ResponseWriter, r *http.Request) {
	if !a.checkToken(w, r) {
		return
	}
	p, st, ok := a.stockTransTarget(w, r)
	if !ok {
		return
	}
	n, err := deleteStockTrans(r.Context(), a.db, p.ID, st.AktieID)
	if err != nil {
		log.Printf("delete transactions (portfolio %d, stock %d): %v", p.ID, st.AktieID, err)
		http.Error(w, "Kunde inte radera affärerna: "+err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("deleted %d transactions (portfolio %d, stock %d)", n, p.ID, st.AktieID)
	http.Redirect(w, r, fmt.Sprintf("/portfoljer/%d/affarer", p.ID), http.StatusSeeOther)
}

func (a *app) serveKurser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s, err := loadKurser(r.Context(), a.db, id)
	if errors.Is(err, errNoStockKurs) {
		http.Error(w, "Värdepappret finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		a.dbError(w, err)
		return
	}
	a.render(w, http.StatusOK, "kurser.html", s)
}

// renderKursForm shows the price form: for a new price when kursID is 0,
// else for changing that price.
func (a *app) renderKursForm(w http.ResponseWriter, r *http.Request, status int, kursID int64, f KursForm, errs []string) {
	namn, err := stockName(r.Context(), a.db, f.AktieID)
	if errors.Is(err, errNoStockKurs) {
		http.Error(w, "Värdepappret finns inte.", http.StatusNotFound)
		return
	}
	if err != nil {
		a.dbError(w, err)
		return
	}
	var next int64
	if kursID == 0 {
		if next, err = nextStock(r.Context(), a.db, f.AktieID); err != nil {
			a.dbError(w, err)
			return
		}
	}
	// After "Spara och nästa", name the security whose price was saved.
	saved := ""
	if sid := formInt(r, "sparad", 0); sid > 0 && status == http.StatusOK {
		saved, _ = stockName(r.Context(), a.db, sid)
	}
	a.render(w, status, "kurs_new.html", map[string]any{
		"Token": a.token, "Errors": errs, "Form": f, "Namn": namn, "Next": next, "Saved": saved, "KursID": kursID,
	})
}

func (a *app) serveNewKurs(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	f := newKursForm(id)
	if d, err := time.Parse("2006-01-02", r.FormValue("datum")); err == nil && d.Year() >= 1900 {
		f.Datum = d.Format("2006-01-02") // kept from the previous security
	}
	a.renderKursForm(w, r, http.StatusOK, 0, f, nil)
}

func (a *app) createKurs(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !a.checkToken(w, r) {
		return
	}
	f := KursForm{AktieID: id, Datum: r.PostFormValue("datum"), Kurs: r.PostFormValue("kurs")}
	// "Nästa" with no price goes on to the next security without saving,
	// keeping the date if it is one, as the original's "Nästa >".
	if r.PostFormValue("nasta") != "" && strings.TrimSpace(f.Kurs) == "" {
		next, err := nextStock(r.Context(), a.db, id)
		if err != nil {
			a.dbError(w, err)
			return
		}
		if next == 0 {
			next = id
		}
		target := fmt.Sprintf("/aktier/%d/kurser/ny", next)
		if d, err := time.Parse("2006-01-02", strings.TrimSpace(f.Datum)); err == nil {
			target += "?datum=" + d.Format("2006-01-02")
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	if errs := f.validate(); len(errs) > 0 {
		a.renderKursForm(w, r, http.StatusUnprocessableEntity, 0, f, errs)
		return
	}
	if _, err := stockName(r.Context(), a.db, id); err != nil {
		a.renderKursForm(w, r, http.StatusNotFound, 0, f, nil) // reports the missing security
		return
	}
	kid, err := createKurs(r.Context(), a.db, f)
	if err != nil {
		log.Printf("create price: %v", err)
		a.renderKursForm(w, r, http.StatusInternalServerError, 0, f, []string{"Kunde inte spara kursen: " + err.Error()})
		return
	}
	log.Printf("created price %d (stock %d, %s, %s)", kid, id, f.Datum, f.Kurs)
	target := fmt.Sprintf("/aktier/%d/kurser", id)
	if kid > 0 {
		target = fmt.Sprintf("/aktier/%d/kurser#k%d", id, kid)
	}
	// "Spara och nästa": go on to the next security, keeping the date.
	if r.PostFormValue("nasta") != "" {
		if next, err := nextStock(r.Context(), a.db, id); err == nil && next > 0 {
			target = fmt.Sprintf("/aktier/%d/kurser/ny?datum=%s&sparad=%d", next, f.Datum, id)
		}
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// kursTarget reads the price named in the path.
func (a *app) kursTarget(w http.ResponseWriter, r *http.Request) (KursInfo, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return KursInfo{}, false
	}
	k, err := kursInfo(r.Context(), a.db, id)
	if errors.Is(err, errNoKurs) {
		http.Error(w, "Kursen finns inte.", http.StatusNotFound)
		return k, false
	}
	if err != nil {
		a.dbError(w, err)
		return k, false
	}
	return k, true
}

func (a *app) serveEditKurs(w http.ResponseWriter, r *http.Request) {
	k, ok := a.kursTarget(w, r)
	if !ok {
		return
	}
	if k.Typ != kursNotering {
		http.Error(w, errKursLocked.Error(), http.StatusConflict)
		return
	}
	a.renderKursForm(w, r, http.StatusOK, k.ID, editKursForm(k), nil)
}

func (a *app) editKurs(w http.ResponseWriter, r *http.Request) {
	if !a.checkToken(w, r) {
		return
	}
	k, ok := a.kursTarget(w, r)
	if !ok {
		return
	}
	f := KursForm{AktieID: k.AktieID, Datum: r.PostFormValue("datum"), Kurs: r.PostFormValue("kurs")}
	if errs := f.validate(); len(errs) > 0 {
		a.renderKursForm(w, r, http.StatusUnprocessableEntity, k.ID, f, errs)
		return
	}
	switch err := updateKurs(r.Context(), a.db, k.ID, f); {
	case errors.Is(err, errNoKurs):
		http.Error(w, "Kursen finns inte.", http.StatusNotFound)
	case errors.Is(err, errKursLocked):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		log.Printf("change price %d: %v", k.ID, err)
		a.renderKursForm(w, r, http.StatusInternalServerError, k.ID, f, []string{"Kunde inte spara kursen: " + err.Error()})
	default:
		log.Printf("changed price %d (stock %d, %s, %s)", k.ID, k.AktieID, f.Datum, f.Kurs)
		http.Redirect(w, r, fmt.Sprintf("/aktier/%d/kurser#k%d", k.AktieID, k.ID), http.StatusSeeOther)
	}
}

func (a *app) serveDeleteKurs(w http.ResponseWriter, r *http.Request) {
	k, ok := a.kursTarget(w, r)
	if !ok {
		return
	}
	a.render(w, http.StatusOK, "kurs_delete.html", map[string]any{"Kurs": k, "Token": a.token})
}

func (a *app) deleteKurs(w http.ResponseWriter, r *http.Request) {
	if !a.checkToken(w, r) {
		return
	}
	k, ok := a.kursTarget(w, r)
	if !ok {
		return
	}
	switch err := deleteKurs(r.Context(), a.db, k.ID); {
	case errors.Is(err, errNoKurs):
		http.Error(w, "Kursen finns inte.", http.StatusNotFound)
	case err != nil:
		log.Printf("delete price %d: %v", k.ID, err)
		http.Error(w, "Kunde inte radera kursen: "+err.Error(), http.StatusInternalServerError)
	default:
		log.Printf("deleted price %d (stock %d)", k.ID, k.AktieID)
		http.Redirect(w, r, fmt.Sprintf("/aktier/%d/kurser", k.AktieID), http.StatusSeeOther)
	}
}

func (a *app) renderImport(w http.ResponseWriter, r *http.Request, status int, portfolj int64, errs []string) {
	portf, err := names(r.Context(), a.db, "Portföljer", "PortföljID")
	if err != nil {
		a.dbError(w, err)
		return
	}
	a.render(w, status, "import.html", map[string]any{"Token": a.token, "Errors": errs, "PortfoljID": portfolj, "Portfoljer": portf})
}

func (a *app) serveImport(w http.ResponseWriter, r *http.Request) {
	a.renderImport(w, r, http.StatusOK, formInt(r, "portfolj", 0), nil)
}

// importPlan plans an import of texts into the portfolio named in the
// form, or shows the upload form again with what is wrong.
func (a *app) importPlan(w http.ResponseWriter, r *http.Request, texts []string) (*ImportPlan, bool) {
	portfolj := formInt(r, "portfolj", 0)
	if len(texts) == 0 {
		a.renderImport(w, r, http.StatusUnprocessableEntity, portfolj, []string{"Välj en eller flera filer från Nordnet."})
		return nil, false
	}
	p, err := planImport(r.Context(), a.db, portfolj, texts)
	switch {
	case errors.Is(err, errNoPortfolio):
		a.renderImport(w, r, http.StatusUnprocessableEntity, portfolj, []string{"Välj en portfölj."})
		return nil, false
	case err != nil:
		a.renderImport(w, r, http.StatusUnprocessableEntity, portfolj, []string{"Filen kunde inte läsas: " + err.Error()})
		return nil, false
	}
	return p, true
}

func (a *app) previewImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		a.renderImport(w, r, http.StatusBadRequest, 0, []string{"Filerna kunde inte tas emot: " + err.Error()})
		return
	}
	if !a.checkToken(w, r) {
		return
	}
	var texts, data []string
	for _, fh := range r.MultipartForm.File["filer"] {
		f, err := fh.Open()
		if err == nil {
			var b []byte
			b, err = io.ReadAll(f)
			f.Close()
			if err == nil {
				var t string
				if t, err = decodeExport(b); err == nil {
					texts = append(texts, t)
					data = append(data, base64.StdEncoding.EncodeToString([]byte(t)))
				}
			}
		}
		if err != nil {
			a.renderImport(w, r, http.StatusUnprocessableEntity, formInt(r, "portfolj", 0), []string{fh.Filename + ": " + err.Error()})
			return
		}
	}
	p, ok := a.importPlan(w, r, texts)
	if !ok {
		return
	}
	a.render(w, http.StatusOK, "import_preview.html", map[string]any{"Token": a.token, "Plan": p, "Data": data})
}

func (a *app) saveImport(w http.ResponseWriter, r *http.Request) {
	if !a.checkToken(w, r) {
		return
	}
	var texts []string
	for _, d := range r.PostForm["data"] {
		b, err := base64.StdEncoding.DecodeString(d)
		if err != nil {
			http.Error(w, "Ogiltig begäran.", http.StatusBadRequest)
			return
		}
		texts = append(texts, string(b))
	}
	// Plan again: the database may have changed since the preview.
	p, ok := a.importPlan(w, r, texts)
	if !ok {
		return
	}
	n, err := runImport(r.Context(), a.db, p)
	if err != nil {
		log.Printf("import into portfolio %d: %v", p.PortfoljID, err)
		http.Error(w, "Importen misslyckades, inget sparades: "+err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("imported %d transactions from Nordnet into portfolio %d (%d securities created)", n, p.PortfoljID, len(p.NyaAktier))
	a.render(w, http.StatusOK, "import_done.html", map[string]any{"Plan": p, "Importerade": n})
}

// findDB returns the database to use: the -db flag, else dbFileName next to
// the executable, else in the current folder.
func findDB(flagPath string) (string, error) {
	var candidates []string
	if flagPath != "" {
		candidates = []string{flagPath}
	} else {
		if exe, err := os.Executable(); err == nil {
			if exe, err := filepath.EvalSymlinks(exe); err == nil {
				candidates = append(candidates, filepath.Join(filepath.Dir(exe), dbFileName))
			}
		}
		if wd, err := os.Getwd(); err == nil {
			if c := filepath.Join(wd, dbFileName); len(candidates) == 0 || candidates[0] != c {
				candidates = append(candidates, c)
			}
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && st.Mode().IsRegular() {
			return filepath.Abs(c)
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("%s not found", dbFileName)
	}
	return "", fmt.Errorf("%s not found (looked in: %v)", dbFileName, candidates)
}

// browserHost turns a listen address into one a browser can open.
func browserHost(a *net.TCPAddr) string {
	if a.IP == nil || a.IP.IsUnspecified() {
		return fmt.Sprintf("localhost:%d", a.Port)
	}
	return a.String()
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // reap the launcher
	return nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "hemaktie:", err)
	os.Exit(1)
}
