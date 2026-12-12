//go:build !(windows && 386)

package main

import (
	"database/sql"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // pure Go, no cgo: cross-compiles to win64, Windows on ARM, Linux and macOS
)

// dbFileName is the database file looked for on every platform except 32-bit Windows.
const dbFileName = "HEMAKTIE.sqlite"

// openDB opens the SQLite database read-only.
func openDB(path string) (*sql.DB, error) {
	return sql.Open("sqlite", sqliteURI(path))
}

// sqliteURI builds a read-only SQLite URI (file:/abs/path?mode=ro) that also
// works for Windows paths such as C:\Data\HEMAKTIE.sqlite.
func sqliteURI(path string) string {
	p := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" && !strings.HasPrefix(p, "/") {
		p = "/" + p // file:/C:/Data/HEMAKTIE.sqlite
	}
	p = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(p)
	return "file:" + p + "?mode=ro"
}

// decodeText returns SQLite text, which is already UTF-8.
func decodeText(b []byte) string { return string(b) }
