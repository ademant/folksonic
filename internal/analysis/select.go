package analysis

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tsirysndr/tinysonic/internal/config"
)

// Run is one tool call for one track: the group and the features to ask for.
type Run struct {
	Group    *Group
	Features []string
}

// Task is the work for one track.
type Task struct {
	SongID     string
	Path       string
	DurationMs int64
	Runs       []Run
	// Outdated: every feature has a result, and some are of an older version.
	Outdated bool
}

// Selection picks tracks and features for a job.
type Selection struct {
	// IDs limits the job to these songs; nil means every song.
	IDs []string
	// Features limits the job to these features; nil means all assigned.
	Features []string
	// Pending selects only features that have no result from their tool yet, or
	// one of an older version (#276). Failed runs count as results, so they are
	// not retried every scan.
	// Otherwise the tools run again regardless of earlier results.
	Pending bool
	// MissingBPM selects songs without any BPM for the bpm feature, the
	// library page's "calculate missing" button. Earlier failures are retried.
	MissingBPM bool
	// Tool selects the tasks of this one tool, whether the server runs it or
	// not (an export for an offline run). Empty selects the tools this server
	// runs itself, and never an offline-only tool.
	Tool string
}

// Select returns the tasks for sel, ordered by song id. Those that only replace
// outdated results come last.
func (p *Plan) Select(ctx context.Context, db *sql.DB, sel Selection) ([]Task, error) {
	byID := map[string]*Task{}
	var order []string
	for _, g := range p.Groups {
		if (sel.Tool != "" && g.Tool != sel.Tool) || (sel.Tool == "" && g.offline) {
			continue
		}
		features := g.Features
		if sel.Features != nil {
			features = slices.DeleteFunc(slices.Clone(features), func(f string) bool { return !slices.Contains(sel.Features, f) })
		}
		if len(features) == 0 {
			continue
		}
		where, args := p.condition(g, features, sel)
		done := "0"
		if sel.Pending {
			var doneArgs []any
			done, doneArgs = results(g, features, false)
			args = append(append(doneArgs, len(features)), args...)
			done = "(" + done + " >= ? OR " + bpmDone(g) + ")"
		}
		q := "SELECT id, path, duration_ms, " + done + " FROM songs s WHERE (" + where + ")"
		if sel.IDs != nil {
			ids, _ := json.Marshal(sel.IDs)
			q += " AND s.id IN (SELECT value FROM json_each(?))"
			args = append(args, string(ids))
		}
		rows, err := db.QueryContext(ctx, q+" ORDER BY id", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var t Task
			if err := rows.Scan(&t.SongID, &t.Path, &t.DurationMs, &t.Outdated); err != nil {
				rows.Close()
				return nil, err
			}
			if byID[t.SongID] == nil {
				byID[t.SongID] = &t
				order = append(order, t.SongID)
			}
			byID[t.SongID].Outdated = byID[t.SongID].Outdated && t.Outdated
			byID[t.SongID].Runs = append(byID[t.SongID].Runs, Run{Group: g, Features: features})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(order, func(a, b string) int {
		if byID[a].Outdated != byID[b].Outdated {
			if byID[b].Outdated {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	out := make([]Task, len(order))
	for i, id := range order {
		out[i] = *byID[id]
	}
	return out, nil
}

// condition is the SQL selecting the songs group g must run for.
func (p *Plan) condition(g *Group, features []string, sel Selection) (string, []any) {
	builtin := g.Tool == config.ToolBuiltin
	switch {
	case sel.MissingBPM && slices.Contains(features, "bpm"):
		return "s.bpm IS NULL", nil
	case builtin && sel.Pending:
		// The estimator never replaces a BPM that is already there, except its own
		// of an older version.
		return "(s.bpm IS NULL AND NOT EXISTS (SELECT 1 FROM analysis a WHERE a.song_id = s.id AND a.feature = 'bpm' AND a.tool = 'builtin' AND a.result_version >= ?))" +
			" OR (s.bpm_source = 'calc' AND COALESCE((SELECT result_version FROM analysis a WHERE a.song_id = s.id AND a.feature = 'bpm' AND a.tool = 'builtin'), 1) < ?)", []any{g.resultVersion, g.resultVersion}
	case builtin:
		return "s.bpm IS NULL OR s.bpm_source = 'calc'", nil
	case sel.Pending:
		count, args := results(g, features, true)
		return count + " < ?", append(args, len(features))
	default:
		return "1", nil
	}
}

// results counts the features of a song that have a result of g's tool, or with
// current one of its current version.
func results(g *Group, features []string, current bool) (string, []any) {
	args := []any{g.Tool}
	for _, f := range features {
		args = append(args, f)
	}
	q := "(SELECT COUNT(*) FROM analysis a WHERE a.song_id = s.id AND a.tool = ? AND a.feature IN (" +
		strings.TrimSuffix(strings.Repeat("?,", len(features)), ",") + ")"
	if current {
		q += " AND a.result_version >= ?"
		args = append(args, g.resultVersion)
	}
	return q + ")", args
}

// bpmDone: a song with a calculated BPM has a result even if it is older than the
// record of results.
func bpmDone(g *Group) string {
	if g.Tool == config.ToolBuiltin {
		return "s.bpm_source IS 'calc'"
	}
	return "0"
}

// PendingFeatures returns the assigned features of one song that have no
// current result from their tool.
func (p *Plan) PendingFeatures(ctx context.Context, db *sql.DB, songID string) ([]string, error) {
	tasks, err := p.Select(ctx, db, Selection{IDs: []string{songID}, Pending: true})
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	var out []string
	for _, r := range tasks[0].Runs {
		for _, f := range r.Features {
			var n int
			if err := db.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM analysis WHERE song_id = ? AND feature = ? AND tool = ? AND result_version >= ?",
				songID, f, r.Group.Tool, r.Group.resultVersion).Scan(&n); err != nil {
				return nil, err
			}
			if n == 0 {
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// Open counts the songs that wait for an offline-only tool, which this server does
// not run: those with a missing result, and those with only outdated ones.
func (p *Plan) Open(ctx context.Context, db *sql.DB) (missing, outdated int, err error) {
	g := p.group(OfflineTool)
	if g == nil || !g.offline {
		return 0, 0, nil
	}
	tasks, err := p.Select(ctx, db, Selection{Pending: true, Tool: OfflineTool})
	for _, t := range tasks {
		if t.Outdated {
			outdated++
		} else {
			missing++
		}
	}
	return missing, outdated, err
}
