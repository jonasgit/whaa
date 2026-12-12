//go:build windows && 386

package main

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/alexbrainman/odbc"
)

// dbFileName is the database file looked for on 32-bit Windows.
const dbFileName = "HEMAKTIE.MDB"

// lockFileName is the lock file the Access driver keeps next to the
// database while it is open (HEMAKTIE.ldb).
func lockFileName(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) + ".ldb"
}

// openDB opens the Access database for reading and writing through the
// (32-bit) Microsoft Access ODBC driver.
func openDB(path string) (*sql.DB, error) {
	dsn := fmt.Sprintf("Driver={Microsoft Access Driver (*.mdb)};Dbq=%s;", path)
	db, err := sql.Open("odbc", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// cp1252High maps bytes 0x80-0x9F of Windows code page 1252 to Unicode.
// Bytes 0xA0-0xFF are the same as Latin-1. Jet 1.x/2.x stores text in the
// Windows ANSI code page, which is 1252 on Swedish systems.
var cp1252High = [32]rune{
	'€', 0x81, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0x8D, 'Ž', 0x8F,
	0x90, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', 0x9D, 'ž', 'Ÿ',
}

// dateParam passes a date to Jet as a DATETIME.
func dateParam(t time.Time) any { return t }

// checkText reports text that code page 1252 cannot hold: the driver would
// store such characters as "?".
func checkText(s string) error {
	for _, r := range s {
		if r < 0x80 || (r >= 0xA0 && r <= 0xFF) {
			continue
		}
		ok := false
		for _, c := range cp1252High {
			if c == r && c >= 0x100 {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("tecknet %q kan inte sparas i databasen", r)
		}
	}
	return nil
}

// decodeText decodes text the ODBC driver returns as 8-bit ANSI characters.
func decodeText(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		switch {
		case c < 0x80:
			sb.WriteByte(c)
		case c < 0xA0:
			sb.WriteRune(cp1252High[c-0x80])
		default:
			sb.WriteRune(rune(c))
		}
	}
	return sb.String()
}
