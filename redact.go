package fab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// Redacting a deleted note's relayed answers. Answering a note relays
// "The owner answered note <id>.\nQuestion: …\nAnswer: …" (DeleteQuote),
// and the factory carries it on: into the brief ("Steer from the owner:
// <it>"), and quoted ("> " on each line) in the steer it sends a builder,
// in a new builder's task and in its quoted brief. When the note is
// deleted, the message is redacted from fab.db to say only which note was
// answered, wherever it sits and however its lines are quoted, and it
// stays so: the redaction is kept, so what is written later from a copy
// taken before (a step that was running, an agent's conversation saved
// again from the engine) is redacted as it is written.
//
// A redaction keeps no content. Its first line names only the note (and
// a workstream it held up), so it is kept as is, to find the message by;
// the lines after it (the question and the answer) are kept as their
// lengths and sha256s, for each way fab.db stores them (raw, or in a JSON
// string with or without HTML escaping).

const redactionsSchema = `
CREATE TABLE IF NOT EXISTS answer_redactions (
	key         TEXT PRIMARY KEY,
	ws          TEXT NOT NULL,     -- where it was relayed ('': anywhere)
	note        TEXT NOT NULL,
	first       TEXT NOT NULL,     -- its first line, naming the note
	lines       TEXT NOT NULL,     -- the rest, by encoding: [{len, sum}]
	replacement TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS answer_redactions_ws ON answer_redactions (ws);
`

// lineSum is a line of a relayed answer, as stored: its length and sha256.
type lineSum struct {
	Len int    `json:"len"`
	Sum string `json:"sum"`
}

// redaction is a relayed answer to redact.
type redaction struct {
	key, ws, note, first, replacement string
	lines                             map[string][]lineSum // by encoding name
}

// redactEncoding is a way fab.db stores text: its newline and the tokens
// a quoted line starts with.
type redactEncoding struct {
	name, nl string
	quote    []string
	enc      func(string) string
}

func jsonEscaped(html bool) func(string) string {
	return func(s string) string {
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(html)
		e.Encode(s)
		out := strings.TrimSuffix(b.String(), "\n")
		return out[1 : len(out)-1]
	}
}

var redactEncodings = []redactEncoding{
	{name: "raw", nl: "\n", quote: []string{">", " "}, enc: func(s string) string { return s }},
	{name: "json", nl: `\n`, quote: []string{">", " "}, enc: jsonEscaped(false)},
	{name: "jsonhtml", nl: `\n`, quote: []string{`\u003e`, " "}, enc: jsonEscaped(true)},
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// redactionsOf is q's message to redact, in each workstream it can be
// found in: where it was relayed, and where the agent it was sent to is.
func redactionsOf(q DeleteQuote) []redaction {
	var rs []redaction
	seen := map[string]bool{}
	wss := []string{q.WS}
	if q.agentWS != "" && q.agentWS != q.WS {
		wss = append(wss, q.agentWS)
	}
	for _, ws := range wss {
		for _, text := range []string{strings.TrimSpace(q.text), q.text} {
			lines := strings.Split(text, "\n")
			first := lines[0]
			if !strings.Contains(first, "note "+q.Note) {
				continue
			}
			sums := map[string][]lineSum{}
			for _, e := range redactEncodings {
				ls := []lineSum{}
				for _, l := range lines[1:] {
					l = e.enc(l)
					ls = append(ls, lineSum{Len: len(l), Sum: sha(l)})
				}
				sums[e.name] = ls
			}
			raw, _ := json.Marshal(sums)
			key := sha(ws + "\x00" + first + "\x00" + string(raw))
			if seen[key] {
				continue
			}
			seen[key] = true
			rs = append(rs, redaction{key: key, ws: ws, note: q.Note, first: first, lines: sums, replacement: redactedAnswer(q.Note)})
		}
	}
	return rs
}

// match is where the message r names ends in s, if it starts at i: its
// first line, then each line after a newline, every one prefixed alike
// (with nothing, "> ", "> > ", ...), in one of the encodings.
func (r redaction) match(s string, i int) (int, bool) {
	start := i + len(r.first)
	for _, e := range redactEncodings {
		pos, prefix, ok := start, "", true
		for k, l := range r.lines[e.name] {
			if !strings.HasPrefix(s[pos:], e.nl) {
				ok = false
				break
			}
			pos += len(e.nl)
			if k == 0 {
				// The second line ("Question: …") says how lines are quoted.
				j := pos
				for more := true; more; {
					more = false
					for _, tok := range e.quote {
						if strings.HasPrefix(s[j:], tok) {
							j += len(tok)
							more = true
							break
						}
					}
				}
				prefix, pos = s[pos:j], j
			} else if strings.HasPrefix(s[pos:], prefix) {
				pos += len(prefix)
			} else if strings.HasPrefix(s[pos:], strings.TrimRight(prefix, " ")) && l.Len == 0 {
				// An empty line quoted with its trailing space trimmed.
				pos += len(strings.TrimRight(prefix, " "))
			} else {
				ok = false
				break
			}
			if pos+l.Len > len(s) || sha(s[pos:pos+l.Len]) != l.Sum {
				ok = false
				break
			}
			pos += l.Len
		}
		if ok {
			return pos, true
		}
	}
	return 0, false
}

// scrub redacts every message of rs in s.
func scrub(s string, rs []redaction) string {
	for _, r := range rs {
		for start := 0; start < len(s); {
			i := strings.Index(s[start:], r.first)
			if i < 0 {
				break
			}
			i += start
			if end, ok := r.match(s, i); ok {
				s = s[:i] + r.replacement + s[end:]
				start = i + len(r.replacement)
				continue
			}
			start = i + 1
		}
	}
	return s
}

// loadRedactions are the redactions that apply to ws's rows ("" for all).
func loadRedactions(ctx context.Context, q queryer, ws string) ([]redaction, error) {
	query := `SELECT key, ws, note, first, lines, replacement FROM answer_redactions`
	var args []any
	if ws != "" {
		query += ` WHERE ws = ? OR ws = ''`
		args = append(args, ws)
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rs []redaction
	for rows.Next() {
		var r redaction
		var lines string
		if err := rows.Scan(&r.key, &r.ws, &r.note, &r.first, &lines, &r.replacement); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(lines), &r.lines); err != nil {
			return nil, fmt.Errorf("redaction %s: %w", r.key, err)
		}
		rs = append(rs, r)
	}
	return rs, rows.Err()
}

// addRedactions records rs, then redacts them from every row of the
// workstreams they name (and all rows, for one that names none).
func addRedactions(ctx context.Context, tx *sql.Tx, rs []redaction) error {
	wss := map[string][]redaction{}
	for _, r := range rs {
		raw, _ := json.Marshal(r.lines)
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO answer_redactions (key, ws, note, first, lines, replacement) VALUES (?, ?, ?, ?, ?, ?)`,
			r.key, r.ws, r.note, r.first, string(raw), r.replacement); err != nil {
			return err
		}
		wss[r.ws] = append(wss[r.ws], r)
	}
	for ws, rs := range wss {
		for _, c := range redactCols {
			for _, r := range rs {
				where, args := `instr(`+c.col+`, ?) > 0`, []any{r.first}
				if ws != "" {
					where += ` AND ` + c.ws + ` = ?`
					args = append(args, ws)
				}
				if err := scrubWhere(ctx, tx, []redaction{r}, c.table, c.col, where, args...); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// redactCols are the columns of fab.db a relayed answer can land in, and
// the column naming each row's workstream.
var redactCols = []struct{ table, col, ws string }{
	{"events", "body", "ws"},
	{"steps", "result", "ws"},
	{"workstreams", "state", "id"},
	{"workstreams", "brief", "id"},
	{"feed", "data", "ws"},
	{"agents", "conversation", "ws"},
}

// scrubWhere redacts rs from table.col in the rows where selects.
func scrubWhere(ctx context.Context, tx *sql.Tx, rs []redaction, table, col, where string, args ...any) error {
	rows, err := tx.QueryContext(ctx, `SELECT rowid, `+col+` FROM `+table+` WHERE `+col+` IS NOT NULL AND `+where, args...)
	if err != nil {
		return fmt.Errorf("redact %s.%s: %w", table, col, err)
	}
	type row struct {
		id   int64
		text string
	}
	var found []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.text); err != nil {
			rows.Close()
			return err
		}
		found = append(found, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range found {
		if out := scrub(r.text, rs); out != r.text {
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET `+col+` = ? WHERE rowid = ?`, out, r.id); err != nil {
				return fmt.Errorf("redact %s.%s: %w", table, col, err)
			}
		}
	}
	return nil
}

// writeMark is where a transaction's writes to ws begin, so scrubWritten
// can redact only them: nothing to do (and nothing read) if no redaction
// applies to ws.
type writeMark struct {
	ws          string
	rs          []redaction
	feed, event int64
}

func markWrites(ctx context.Context, tx *sql.Tx, ws string) (writeMark, error) {
	m := writeMark{ws: ws}
	rs, err := loadRedactions(ctx, tx, ws)
	if err != nil || len(rs) == 0 {
		return m, err
	}
	m.rs = rs
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(seq), 0) FROM feed`).Scan(&m.feed); err != nil {
		return m, err
	}
	err = tx.QueryRowContext(ctx, `SELECT coalesce(max(seq), 0) FROM events`).Scan(&m.event)
	return m, err
}

// scrubWritten redacts what the transaction wrote since m: its feed
// entries and events, the step of eventSeq, and the workstream's row. A
// step that began before a note's deletion still carries its relayed
// answer.
func (m writeMark) scrubWritten(ctx context.Context, tx *sql.Tx, eventSeq int64) error {
	if len(m.rs) == 0 {
		return nil
	}
	for _, w := range []struct {
		table, col, where string
		args              []any
	}{
		{"feed", "data", `seq > ?`, []any{m.feed}},
		{"events", "body", `seq > ?`, []any{m.event}},
		{"steps", "result", `event_seq = ?`, []any{eventSeq}},
		{"workstreams", "state", `id = ?`, []any{m.ws}},
		{"workstreams", "brief", `id = ?`, []any{m.ws}},
	} {
		if err := scrubWhere(ctx, tx, m.rs, w.table, w.col, w.where, w.args...); err != nil {
			return err
		}
	}
	return nil
}
