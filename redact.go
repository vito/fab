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
// and the factory carries it on: into the brief, and quoted ("> " on each
// line) in the steer it sends a builder and in a new builder's task. When
// the note is deleted, every form of it is redacted from fab.db to say
// only which note was answered, and stays so: a redaction is kept, so
// what is written later from a copy taken before (a step that was running,
// an agent's conversation saved again from the engine) is redacted as it
// is written.
//
// A redaction keeps no content: where a form starts (its needle, the text
// up to the note's id), its length, its sha256, and what replaces it.

const redactionsSchema = `
CREATE TABLE IF NOT EXISTS redactions (
	sum         TEXT PRIMARY KEY,     -- sha256 of the form, hex
	needle      TEXT NOT NULL,        -- how the form starts, up to the note's id
	len         INTEGER NOT NULL,     -- the form's length, in bytes
	replacement TEXT NOT NULL
);
`

// redaction is one form of a relayed answer to redact.
type redaction struct {
	sum, needle, replacement string
	len                      int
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

// quotedLines is text as the factory quotes it (factory/rules.dang's
// quoted): trimmed, each line prefixed "> ".
func quotedLines(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}
	return strings.Join(lines, "\n")
}

// redactionsOf are the forms of q's message to redact: as relayed, and
// quoted; each raw (a plain column) and inside a JSON string, as Go
// escapes it with and without HTML escaping.
func redactionsOf(q DeleteQuote) []redaction {
	to := redactedAnswer(q.Note)
	pairs := [][2]string{
		{q.text, to},
		{strings.TrimSpace(q.text), to},
		{quotedLines(q.text), "> " + to},
	}
	enc := func(s string, html bool) string {
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(html)
		e.Encode(s)
		out := strings.TrimSuffix(b.String(), "\n")
		return out[1 : len(out)-1]
	}
	var rs []redaction
	seen := map[string]bool{}
	head := "note " + q.Note
	for _, p := range pairs {
		for _, form := range [][2]string{{p[0], p[1]}, {enc(p[0], true), enc(p[1], true)}, {enc(p[0], false), enc(p[1], false)}} {
			i := strings.Index(form[0], head)
			if form[0] == "" || i < 0 || seen[form[0]] {
				continue
			}
			seen[form[0]] = true
			sum := sha256.Sum256([]byte(form[0]))
			rs = append(rs, redaction{sum: hex.EncodeToString(sum[:]), needle: form[0][:i+len(head)], len: len(form[0]), replacement: form[1]})
		}
	}
	return rs
}

func loadRedactions(ctx context.Context, q queryer) ([]redaction, error) {
	rows, err := q.QueryContext(ctx, `SELECT sum, needle, len, replacement FROM redactions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rs []redaction
	for rows.Next() {
		var r redaction
		if err := rows.Scan(&r.sum, &r.needle, &r.len, &r.replacement); err != nil {
			return nil, err
		}
		rs = append(rs, r)
	}
	return rs, rows.Err()
}

// scrub redacts every form of rs in s.
func scrub(s string, rs []redaction) string {
	for _, r := range rs {
		for start := 0; start < len(s); {
			i := strings.Index(s[start:], r.needle)
			if i < 0 {
				break
			}
			i += start
			if end := i + r.len; end <= len(s) {
				if sum := sha256.Sum256([]byte(s[i:end])); hex.EncodeToString(sum[:]) == r.sum {
					s = s[:i] + r.replacement + s[end:]
					start = i + len(r.replacement)
					continue
				}
			}
			start = i + 1
		}
	}
	return s
}

// addRedactions records rs, so scrubRows redacts them now and later.
func addRedactions(ctx context.Context, tx *sql.Tx, rs []redaction) error {
	for _, r := range rs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO redactions (sum, needle, len, replacement) VALUES (?, ?, ?, ?)`,
			r.sum, r.needle, r.len, r.replacement); err != nil {
			return err
		}
	}
	return nil
}

// scrubRows redacts what every recorded redaction names from fab.db's rows
// (ws's only, unless ws is ""). Every write that can bring a relayed
// answer back (a step, a saved conversation) calls it in its transaction.
func scrubRows(ctx context.Context, tx *sql.Tx, ws string) error {
	rs, err := loadRedactions(ctx, tx)
	if err != nil || len(rs) == 0 {
		return err
	}
	needles := map[string]bool{}
	for _, r := range rs {
		needles[r.needle] = true
	}
	for _, c := range redactCols {
		for needle := range needles {
			q := `SELECT rowid, ` + c.col + ` FROM ` + c.table + ` WHERE instr(` + c.col + `, ?1) > 0`
			args := []any{needle}
			if ws != "" {
				q += ` AND ` + c.ws + ` = ?2`
				args = append(args, ws)
			}
			rows, err := tx.QueryContext(ctx, q, args...)
			if err != nil {
				return fmt.Errorf("redact %s.%s: %w", c.table, c.col, err)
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
			for _, r := range found {
				if out := scrub(r.text, rs); out != r.text {
					if _, err := tx.ExecContext(ctx, `UPDATE `+c.table+` SET `+c.col+` = ? WHERE rowid = ?`, out, r.id); err != nil {
						return fmt.Errorf("redact %s.%s: %w", c.table, c.col, err)
					}
				}
			}
		}
	}
	return nil
}
