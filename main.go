// Command hemaktie serves a summary of the portfolios in the HEMAKTIE
// database and opens it in the default browser.
//
// 32-bit Windows builds read HEMAKTIE.MDB through the Microsoft Access ODBC
// driver (db_odbc.go); all other builds read HEMAKTIE.sqlite (db_sqlite.go),
// as made by whaa2sqlite.
package main

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"time"
)

//go:embed templates/summary.html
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if _, err := loadSummary(ctx, db); err != nil {
		cancel()
		fail(fmt.Errorf("read %s: %w", path, err))
	}
	cancel()

	tmpl := template.Must(template.New("summary.html").Funcs(funcs).ParseFS(templateFS, "templates/summary.html"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		serveSummary(w, r, db, path, tmpl)
	})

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
	<-stop
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
}

func serveSummary(w http.ResponseWriter, r *http.Request, db *sql.DB, path string, tmpl *template.Template) {
	sum, err := loadSummary(r.Context(), db)
	if err != nil {
		log.Printf("summary: %v", err)
		http.Error(w, "Kunde inte läsa databasen: "+err.Error(), http.StatusInternalServerError)
		return
	}
	sum.DBPath = path
	sum.Driver = dbFileName
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := tmpl.Execute(w, sum); err != nil {
		log.Printf("template: %v", err)
	}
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
