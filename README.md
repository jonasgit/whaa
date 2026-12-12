# hemaktie

A small web server that shows a summary of the portfolios in the HEMAKTIE
database (from HEMAKTIE.EXE) and opens it in the default browser. Portfolios,
securities and transactions can also be created and deleted, transactions
changed, and prices added, changed and deleted, as in HEMAKTIE.EXE.

| build | reads | driver |
|---|---|---|
| Windows 32-bit (`GOOS=windows GOARCH=386`) | `HEMAKTIE.MDB` | Microsoft Access ODBC driver, through `github.com/alexbrainman/odbc` |
| Windows 64-bit, Windows on ARM, Linux, macOS | `HEMAKTIE.sqlite` | `modernc.org/sqlite` (pure Go) |

The choice is made at compile time with build tags (`db_odbc.go` /
`db_sqlite.go`). No build needs cgo.

`HEMAKTIE.sqlite` is the file made by `../whaa2sqlite`
(`whaa2sqlite HEMAKTIE.MDB HEMAKTIE.sqlite`). The table and column names are
the same in both files (see `../HEMAKTIE/schema.jet`), so one set of queries
serves both.

The MDB is a Jet 1.x file. Only the old 32-bit Jet 4.0 driver,
"Microsoft Access Driver (\*.mdb)", which comes with Windows, can open it;
the ACE driver and 64-bit drivers can't. That is why only the 32-bit Windows
build reads the MDB.

## Build

    ./make.sh          all targets into dist/ (from Linux or macOS)
    make               the Windows targets into dist\ (on Windows)
    ./make.sh test     run the tests

## Use

Put the program next to the database (or start it from the database's
folder) and run it. It looks for the file next to the executable, then in the
current folder. If the file is found it starts a server on a free local port
and opens the summary in the default browser; if not, it prints where it
looked and exits with status 1. Stop it with **Avsluta** at the top of the
summary page, or with Ctrl+C. Reload the page to
re-read the database.

| option | meaning |
|---|---|
| `-db PATH` | use this database file |
| `-addr HOST:PORT` | listen address (default `127.0.0.1:0`, a free port) |
| `-no-browser` | do not open a browser |

## What is shown

For every portfolio (`Portföljer`): owner, current holdings, cost basis,
market value, unrealised and realised gains, dividends and brokerage, plus
totals over all portfolios. Each holding shows quantity, average cost (GAV),
latest price and its date.

How the transactions in `Affärer` are counted (Typ codes from the field
description in the MDB):

| Typ | meaning | effect |
|---|---|---|
| 0 | Köp | +Antal shares, cost += Antal × Pris + Kommission |
| 1 | Sälj (Antal is negative) | realised = \|Antal\| × Pris − Kommission − average cost × \|Antal\| |
| 2 | Utdelning | dividend Antal × Pris; holdings unchanged (as in HEMAKTIE.EXE, which sums Antal with Typ ≠ 2) |
| 3 | Split | +Antal shares at no cost |
| 4 | Fondemission | +Antal shares at no cost |
| 5 | Nyemission | like a buy |

Costs use the average-cost method (genomsnittsmetoden). The price is the
latest `Kurser` row with `Typ = 0` for the security; a holding with no
price is valued at its cost and marked "ingen kurs".

Text from the MDB arrives from the ODBC driver as code page 1252 and is
decoded to UTF-8, so å, ä and ö show correctly.

## License

MIT; see [LICENSE](LICENSE).

## Creating and deleting portfolios

The database is opened for writing. Make a copy before you change it, and
do not run HEMAKTIE.EXE on the same file at the same time.

If the file is read-only (for example with the Read-only attribute set, as
after copying it from a CD), the Access driver still opens it, but every
change fails ("Could not delete from specified tables", "Operation must use
an updateable query"). The program checks this at startup, warns on the
console and says so at the top of the summary page. Remove the attribute
and restart the program.

The folder must be writable too: the Access driver keeps a lock file
(`HEMAKTIE.ldb`) next to the database, and SQLite a journal
(`HEMAKTIE.sqlite-journal`) while it saves. In a folder it cannot write to,
the 32-bit Windows build cannot open the database at all ("Could not lock
file") and says why; the other builds can read it, and warn as for a
read-only file. Make the folder writable for the user running the program,
or move the database to a folder that is.

**Ny portfölj** (top of the page) asks for the same fields as the portfolio
form in HEMAKTIE.EXE: name, owner, address, postal address, municipality,
personal ID number and notes. As in the original, empty fields are stored
as NULL, `Datum` is left empty and `Ikon` is 0 (the default icon). The
lengths are limited to the column sizes in `schema.jet`. The name is
required. (HEMAKTIE.EXE accepts an empty name.)

**Radera** (on each portfolio) asks first, using the same question as
HEMAKTIE.EXE, then deletes the portfolio and all its transactions:

    DELETE FROM Affärer WHERE PortföljID = ?
    DELETE FROM Portföljer WHERE PortföljID = ?

Here both statements run in one transaction.

## Creating and deleting securities

**Värdepapper** (top of the page) lists every security (`Aktier`): type,
list, sector, number of prices, latest price and the portfolios that hold
it.

**Nytt värdepapper** has the fields of the form "Ny aktie, index eller fond"
in HEMAKTIE.EXE: name, type (Aktie, Index, Fond, Allemansfond, Övrigt =
`Typ` 0–4), sector and list (or none, stored as -1), "marknadsnoterad i
Sverige" (`Svensk`), "hämtas elektroniskt" (`Uppdateras`), the identifier
for electronic updates (`Tag`), price alarms and notes. As in the original:

- an empty alarm is stored as 0, and an upper alarm (if not 0) below the
  lower one is refused;
- a name that another security already has (ignoring case) is refused.

Reminders (`Påminnelser`) and adding new lists or sectors, which the
original's form also does, are not supported.

**Radera** works like HEMAKTIE.EXE: if `Sum(Antal)` over the security's
transactions in all portfolios is not 0, it is refused ("Du har portföljer som
innehåller …"). Otherwise it asks, then deletes the security and its prices:

    DELETE FROM Kurser WHERE AktieID = ?
    DELETE FROM Aktier WHERE AktieID = ?

Its transactions and reminders are left, as in the original.

One difference: the sum here leaves out dividend rows (`Typ` 2), where
`Antal` is the number of shares the dividend was paid on. HEMAKTIE.EXE counts
them, so it never deletes a security that has paid a dividend, even after it
has all been sold.

## Creating, changing and deleting transactions

**Affärer** (on each portfolio) lists the portfolio's transactions
(`Affärer`) per security, oldest first.

**Ny affär** has the fields of the transaction form in HEMAKTIE.EXE:
type (Köp, Sälj, Utdelning, Split, Fondemission, Nyemission = `Typ` 0–5),
security, portfolio, number, price per share, costs (`Kommission`), date
and notes. As in the original:

- "Antalet får inte vara 0!" refuses a number of 0;
- a sale is typed as a positive number and stored negative, and is refused
  when the portfolio holds none of the security, or fewer than are sold;
- an empty price or cost is stored as 0;
- `Ikon` is 23 (buy and most others), 24 (sale, or a split that lowers the
  number of shares) or 25 (dividend); `Realiserad` is not set.

Here the number must also be above 0, except for a split, and the date is
required. The holding a sale is checked against leaves out dividend rows,
like the delete check for securities (HEMAKTIE.EXE counts them).

**Ändra** on a transaction works like double-clicking it in HEMAKTIE.EXE:
the same form, filled in, with the portfolio, security and type locked
(they cannot be changed, as in the original). The same checks apply as for
a new transaction, and number, price, costs, date and notes are saved
(with `Ikon` set again). Unlike the original, a sale's number
is shown as a positive number, and the sale check leaves out the
transaction being changed (the original counts its old number in the
holding). A `Nordnet-id:` line in the notes is kept even if it is removed
in the form, so the transaction is still recognised when importing again.

**Radera** on a transaction, or **Radera alla** on a security in the
portfolio, asks with the original's question and then runs

    DELETE FROM Affärer WHERE AffärsID = ?
    DELETE FROM Affärer WHERE PortföljID = ? AND AktieID = ?

Neither checks anything first, as in the original, so a holding can go
negative.

## Adding, changing and deleting prices

**Kurser** (the number in the Kurser column on the Värdepapper page) lists
a security's prices (`Kurser`), newest first. Splits (`Typ` 1) and bonus
issues (`Typ` 2) are shown with their ratio.

**Ny kurs** (on each security, and on its price list) works like the form
"Ny kurs" that HEMAKTIE.EXE opens from Kursnotering > Ny...: a date,
today's date to start with, and a price. As in the original:

- a decimal comma or point is accepted, and a price of 0 is refused;
- the row gets `AktieID`, `Datum`, `Kurs` and `Typ` 0 (an ordinary price);
  `Högsta`, `Lägsta` and `Volym` are left empty (NULL);
- a second price on the same date is not refused;
- **Spara och nästa ›** saves and opens the form for the next security in
  name order, keeping the date (the original's "Spara och hoppa nästa >",
  shown when its setting JumpNext is on). While no price is typed the
  button says **Nästa ›** and goes on to the next security without saving.
  After the last security comes the first, as in the original.

Here the price must be above 0 and the date valid. The original takes any
number except 0 and does not check the date. The newest price (by date)
becomes the latest price on the summary and the Värdepapper page.

**Ändra** on a price in the list works like double-clicking it in the
original: the same form, saying "Du är på väg att ändra en notering för:",
changes the date and price only (`UPDATE … SET Datum, Kurs`), with the same
checks. A split or bonus issue cannot be changed ("Du kan inte ändra en
split eller fondemission.").

**Radera** asks the original's question, "Är du säker på att du vill ta
bort den markerade kursen?" or, for a split, the warning that holdings made
by the split may remain, and then runs

    DELETE FROM Kurser WHERE KursID = ?

As in the original, the transactions a split or bonus issue made are left.

The original also asks "Vill du spara värdet?" when its form is closed with
unsaved changes, and checks the price alarms after a save; neither is done
here.

## Importing from Nordnet

**Importera från Nordnet** (top of the summary, and on each portfolio's
Affärer page) reads one or more exports of "Transaktioner och notor" from
Nordnet (the UTF-16, tab-separated CSV files Nordnet makes) into a chosen
portfolio. HEMAKTIE.EXE has no import; the transactions are stored as its
transaction form stores them. Nothing is saved until the preview has been
confirmed, and then everything is saved in one database transaction.

Each imported transaction starts its notes with `Nordnet-id: <Id>`. A row
whose Id is already in the database, in any portfolio, is not imported
again, so a newer export of the same history can be imported and only the
new rows are added. A transaction typed in by hand counts as already
imported when the chosen portfolio has one with the same security, type,
date, number and price.

| Nordnet | becomes |
|---|---|
| KÖPT, SÅLT | Köp, Sälj; Kurs is the price and Total Avgift the costs |
| UTDELNING | Utdelning, Kurs per share; the tax rows with the same Verifikationsnummer (PRELSKATT UTD, KÄLLSKATT) are written in the notes |
| SPLIT UTTAG VP + SPLIT INLÄGG VP | one Split with the difference in number of shares |
| TECKNING INLÄGG VP | Nyemission at the subscription price |
| other INLÄGG rows (INLÄGG VP, OMVANDLING, BYTE, TILLDELNING, EM) | Köp at Nordnet's Inköpsvärde per share, or 0 when it has none (shown in the preview) |
| other UTTAG rows | Sälj at Kurs; BYTE UTTAG VP at the Inköpsvärde of its BYTE INLÄGG VP, so the cost moves to the new security |
| TECKNING LIKVID, cash rows, cancelled rows | not imported |

Amounts in another currency are converted to kronor with the row's
Referensvalutakurs (or Växlingskurs), and the original price and rate go
in the notes. The date is Affärsdag.

A security is found by its ISIN in `Tag`, or by name, ignoring case. One
that is not found is created as an Aktie named as in Nordnet, with the
ISIN as `Tag` and "marknadsnoterad i Sverige" set for SE ISINs. A security
whose ISIN changes (as at a split) keeps its name, so it stays the same
security.

The holding is not checked as with the transaction form, so a sale of
shares bought before the export's history is imported too.
