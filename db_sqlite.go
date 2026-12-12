//go:build !(windows && 386)

package main

import (
	"database/sql"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure Go, no cgo: cross-compiles to win64, Windows on ARM, Linux and macOS
)

// dbFileName is the database file looked for on every platform except 32-bit Windows.
const dbFileName = "HEMAKTIE.sqlite"

// lockFileName is the journal SQLite creates next to the database while
// it saves a change.
func lockFileName(path string) string { return filepath.Base(path) + "-journal" }

// openDB opens the SQLite database for reading and writing. It does not
// create a missing file.
func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", sqliteURI(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; avoids SQLITE_BUSY between our own connections
	return db, nil
}

// sqliteURI builds a SQLite URI (file:/abs/path?mode=rw&...) that also
// works for Windows paths such as C:\Data\HEMAKTIE.sqlite.
func sqliteURI(path string) string {
	p := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" && !strings.HasPrefix(p, "/") {
		p = "/" + p // file:/C:/Data/HEMAKTIE.sqlite
	}
	p = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(p)
	return "file:" + p + "?mode=rw&_pragma=busy_timeout(5000)"
}

// dateParam stores a date the way whaa2sqlite does: "2006-01-02 00:00:00".
func dateParam(t time.Time) any { return t.Format("2006-01-02 15:04:05") }

// checkText accepts any text: SQLite stores UTF-8.
func checkText(string) error { return nil }

// decodeText returns SQLite text, which is already UTF-8.
func decodeText(b []byte) string { return string(b) }
