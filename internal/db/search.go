package db

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/tsirysndr/tinysonic/internal/translit"
)

// ftsTable is a search index. Its last column, latin, has the Latin spelling of
// the others where that differs (#266). Triggers cannot call Go, so whoever writes
// a name also writes the latin column of its table.
type ftsTable struct {
	table string
	cols  []string
}

var ftsTables = []ftsTable{
	{"songs", []string{"title", "artist", "album", "genre"}},
	{"albums", []string{"title", "artist"}},
	{"artists", []string{"name"}},
}

// values lists the indexed values of a row, each with the prefix ref.
func (f ftsTable) values(ref string) string {
	out := []string{ref + "id"}
	for _, c := range append(f.cols[:len(f.cols):len(f.cols)], "latin") {
		if c == "genre" || c == "latin" {
			out = append(out, "COALESCE("+ref+c+", '')")
		} else {
			out = append(out, ref+c)
		}
	}
	return strings.Join(out, ", ")
}

func (f ftsTable) insert() string {
	return "INSERT INTO " + f.table + "_fts (id, " + strings.Join(f.cols, ", ") + ", latin) "
}

// migrateSearchLatin adds the Latin spellings and builds the indexes again. The
// update triggers now fire on the indexed columns only: for artists and albums
// any update did, so the change feed's own update left two entries per row.
func migrateSearchLatin(tx *sql.Tx) error {
	for _, f := range ftsTables {
		if err := addColumn(tx, f.table, "latin TEXT"); err != nil {
			return err
		}
		fts := f.table + "_fts"
		for _, q := range []string{
			"DROP TRIGGER IF EXISTS " + f.table + "_ai",
			"DROP TRIGGER IF EXISTS " + f.table + "_au",
			"DROP TABLE IF EXISTS " + fts,
			"CREATE VIRTUAL TABLE " + fts + " USING fts5(id UNINDEXED, " + strings.Join(f.cols, ", ") + ", latin, tokenize = 'unicode61 remove_diacritics 2')",
		} {
			if _, err := tx.Exec(q); err != nil {
				return fmt.Errorf("%s: %w", fts, err)
			}
		}
		if err := fillLatin(tx, f); err != nil {
			return err
		}
		for _, q := range []string{
			f.insert() + "SELECT " + f.values("") + " FROM " + f.table,
			"CREATE TRIGGER " + f.table + "_ai AFTER INSERT ON " + f.table + " BEGIN " + f.insert() + "VALUES (" + f.values("NEW.") + "); END",
			"CREATE TRIGGER " + f.table + "_au AFTER UPDATE OF id, " + strings.Join(f.cols, ", ") + ", latin ON " + f.table +
				" BEGIN DELETE FROM " + fts + " WHERE id = OLD.id; " + f.insert() + "VALUES (" + f.values("NEW.") + "); END",
		} {
			if _, err := tx.Exec(q); err != nil {
				return fmt.Errorf("%s: %w", fts, err)
			}
		}
	}
	return nil
}

func fillLatin(tx *sql.Tx, f ftsTable) error {
	rows, err := tx.Query("SELECT " + f.values("") + " FROM " + f.table)
	if err != nil {
		return err
	}
	defer rows.Close()
	latin := map[string]string{}
	for rows.Next() {
		row := make([]string, len(f.cols)+2)
		dest := make([]any, len(row))
		for i := range row {
			dest[i] = &row[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		if l := translit.Index(row[1 : len(row)-1]...); l != "" {
			latin[row[0]] = l
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, l := range latin {
		if _, err := tx.Exec("UPDATE "+f.table+" SET latin = ? WHERE id = ?", l, id); err != nil {
			return err
		}
	}
	return nil
}
