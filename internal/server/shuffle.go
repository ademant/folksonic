package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// maxSeed bounds the seed parameter.
const maxSeed = 64

// seedParam reads seed (#286): with one, a random list has an order that depends
// only on the seed and the IDs, so that it can be paged. It reports false after
// answering an error.
func seedParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	seed := queryFirst(r, "seed")
	if len(seed) > maxSeed {
		writeError(w, 10, "seed is longer than 64 characters")
		return "", false
	}
	return seed, true
}

// shuffled is shuffledIDs as a JSON list, for a query.
func shuffled(ids []string, seed string, size, offset int64) string {
	b, _ := json.Marshal(shuffledIDs(ids, seed, size, offset)) // strings always encode
	return string(b)
}

// shuffledIDs returns one page of ids in the order of seed. Each ID has its place
// by a hash of its own, so adding or removing one leaves the order of the others.
func shuffledIDs(ids []string, seed string, size, offset int64) []string {
	type keyed struct {
		key uint64
		id  string
	}
	list := make([]keyed, len(ids))
	for i, id := range ids {
		sum := sha256.Sum256([]byte(seed + "\x00" + id))
		list[i] = keyed{binary.BigEndian.Uint64(sum[:]), id}
	}
	slices.SortFunc(list, func(a, b keyed) int {
		return cmp.Or(cmp.Compare(a.key, b.key), strings.Compare(a.id, b.id))
	})
	part := pageSlice(list, page{size: size, offset: offset, set: true})
	out := make([]string, len(part))
	for i, k := range part {
		out[i] = k.id
	}
	return out
}

// repoStrings reads the first column of a query.
func repoStrings(ctx context.Context, db *sql.DB, q string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
