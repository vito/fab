package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// The prompts the engine queued in workstream sessions, as fab saw them,
// and how each was resolved; and the forever grants fab remembers for the
// engine, which only grants them for a session.
const promptsSchema = `
CREATE TABLE IF NOT EXISTS prompts (
	ws             TEXT NOT NULL,
	id             TEXT NOT NULL,             -- the engine's prompt ID
	type           TEXT NOT NULL,
	kind           TEXT NOT NULL DEFAULT '',
	agent          TEXT NOT NULL DEFAULT '',  -- the requester's agent handle
	persistent_key TEXT NOT NULL DEFAULT '',
	payload        TEXT NOT NULL,             -- the prompt JSON, as the engine served it
	created_at     TEXT NOT NULL,             -- the engine's
	seen_at        TEXT NOT NULL,
	resolved_at    TEXT,
	resolution     TEXT NOT NULL DEFAULT '',  -- answered, canceled, or gone (its session ended)
	answered_by    TEXT NOT NULL DEFAULT '',  -- you, fab (a grant or rule), or '' (outside fab)
	answer         TEXT NOT NULL DEFAULT '',  -- what was answered; never a secret
	why            TEXT NOT NULL DEFAULT '',  -- the grant or rule that answered, or why it went
	PRIMARY KEY (ws, id)
);
CREATE INDEX IF NOT EXISTS prompts_pending ON prompts (resolved_at, created_at);
CREATE TABLE IF NOT EXISTS prompt_grants (
	persistent_key TEXT PRIMARY KEY,          -- the engine's key for what was granted
	decision       TEXT NOT NULL,             -- forever
	kind           TEXT NOT NULL DEFAULT '',
	subject        TEXT NOT NULL DEFAULT '',
	module         TEXT NOT NULL DEFAULT '',
	ws             TEXT NOT NULL DEFAULT '',  -- where it was granted
	prompt_id      TEXT NOT NULL DEFAULT '',
	granted_at     TEXT NOT NULL
);
`

// PromptRecord is a queued prompt as fab recorded it: the engine's prompt,
// its workstream, and how it was resolved, if it was.
type PromptRecord struct {
	Prompt
	WS         string     `json:"ws"`
	SeenAt     time.Time  `json:"seenAt"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
	Resolution string     `json:"resolution,omitempty"`
	AnsweredBy string     `json:"answeredBy,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	Why        string     `json:"why,omitempty"`
}

// Pending reports whether the prompt still waits for an answer.
func (p PromptRecord) Pending() bool { return p.ResolvedAt == nil }

// PromptGrant is a forever grant fab remembers.
type PromptGrant struct {
	Key       string    `json:"persistentKey"`
	Decision  string    `json:"decision"`
	Kind      string    `json:"kind,omitempty"`
	Subject   string    `json:"subject,omitempty"`
	Module    string    `json:"module,omitempty"`
	WS        string    `json:"ws,omitempty"`
	PromptID  string    `json:"promptId,omitempty"`
	GrantedAt time.Time `json:"grantedAt"`
}

// promptFeed is a prompt as the feed tells of it.
func promptFeed(p Prompt) map[string]any {
	d := map[string]any{"id": p.ID, "type": p.Type, "kind": p.Kind, "title": p.Title, "message": truncate(p.Message, 300)}
	if r := p.Requester; r != nil {
		d["agent"], d["agentName"], d["module"], d["function"] = r.AgentHandle, r.AgentName, r.Module, r.Function
	}
	if a := p.Approval; a != nil {
		d["subject"], d["danger"] = a.Subject, a.Danger
	}
	return d
}

// AddPrompt records a prompt the engine queued in ws's session, with a
// prompt.added feed entry; added is false if it was recorded already.
func (s *Store) AddPrompt(ctx context.Context, ws string, p Prompt) (added bool, err error) {
	// A chief may ask a private question. Keep only a tombstone in
	// SQLite and the feed. The queue supplies the card again on restart.
	if strings.HasPrefix(ws, chiefPrefix) {
		p.PersistentKey = ""
		if p.Approval != nil {
			a := *p.Approval
			a.Decisions = slices.DeleteFunc(slices.Clone(a.Decisions), func(d string) bool { return d == "forever" })
			p.Approval = &a
		}
		s.chiefPrompts.Store(promptKey(ws, p.ID), p)
		p = Prompt{ID: p.ID, CreatedAt: p.CreatedAt, Type: p.Type, Message: "Private chief prompt"}
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return false, err
	}
	created := p.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `INSERT INTO prompts (ws, id, type, kind, agent, persistent_key, payload, created_at, seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (ws, id) DO NOTHING`,
		ws, p.ID, p.Type, p.Kind, p.Agent(), p.PersistentKey, string(payload), created.UTC().Format(timeFormat), now())
	if err != nil {
		return false, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return false, nil
	}
	// Where it was asked: the span that asked it, in its session's trace.
	if err := addFeed(WithTrace(ctx, p.TraceID, p.SpanID), tx, ws, "prompt.added", promptFeed(p)); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ResolvePrompt records how ws's prompt id left the queue, with a
// prompt.removed feed entry. The first resolution stands: resolved is false
// if it had one (or is unknown).
func (s *Store) ResolvePrompt(ctx context.Context, ws, id, resolution, by, answer, why string) (resolved bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var typ, kind, agent, payload string
	err = tx.QueryRowContext(ctx, `SELECT type, kind, agent, payload FROM prompts WHERE ws = ? AND id = ? AND resolved_at IS NULL`, ws, id).Scan(&typ, &kind, &agent, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if strings.HasPrefix(ws, chiefPrefix) {
		answer, why = "", ""
		defer s.chiefPrompts.Delete(promptKey(ws, id))
	}
	if _, err := tx.ExecContext(ctx, `UPDATE prompts SET resolved_at = ?, resolution = ?, answered_by = ?, answer = ?, why = ? WHERE ws = ? AND id = ?`,
		now(), resolution, by, answer, why, ws, id); err != nil {
		return false, err
	}
	// The answer lands where the prompt was asked.
	var at Prompt
	json.Unmarshal([]byte(payload), &at)
	if err := addFeed(WithTrace(ctx, at.TraceID, at.SpanID), tx, ws, "prompt.removed", map[string]any{
		"id": id, "type": typ, "kind": kind, "agent": agent,
		"reason": resolution, "by": by, "answer": answer, "why": why,
	}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

const promptCols = `ws, payload, seen_at, resolved_at, resolution, answered_by, answer, why`

func (s *Store) scanPrompt(sc interface{ Scan(...any) error }) (PromptRecord, error) {
	var p PromptRecord
	var payload, seen string
	var resolved sql.NullString
	if err := sc.Scan(&p.WS, &payload, &seen, &resolved, &p.Resolution, &p.AnsweredBy, &p.Answer, &p.Why); err != nil {
		return p, err
	}
	if err := json.Unmarshal([]byte(payload), &p.Prompt); err != nil {
		return p, err
	}
	p.SeenAt = parseT(seen)
	p.ResolvedAt = parseTime(resolved)
	if p.Pending() && strings.HasPrefix(p.WS, chiefPrefix) {
		if live, ok := s.chiefPrompts.Load(promptKey(p.WS, p.ID)); ok {
			p.Prompt = live.(Prompt)
		}
	}
	return p, nil
}

// PromptQuery filters Prompts.
type PromptQuery struct {
	WS       string // of this workstream, if set
	Pending  bool   // pending ones only
	Key      string // with this persistent key, if set
	Limit    int    // at most, newest kept (0: no limit)
	Resolved bool   // resolved ones only (newest first)
}

// Prompts lists recorded prompts: pending ones oldest first, resolved ones
// newest first.
func (s *Store) Prompts(ctx context.Context, q PromptQuery) ([]PromptRecord, error) {
	order := `created_at, id`
	if q.Resolved {
		order = `resolved_at DESC, id`
	}
	limit := q.Limit
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+promptCols+` FROM prompts
		WHERE (?1 = '' OR ws = ?1) AND (?2 = 0 OR resolved_at IS NULL) AND (?3 = '' OR persistent_key = ?3) AND (?4 = 0 OR resolved_at IS NOT NULL)
		ORDER BY `+order+` LIMIT ?5`, q.WS, q.Pending, q.Key, q.Resolved, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PromptRecord{}
	for rows.Next() {
		p, err := s.scanPrompt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// chiefCards are the prompts a conversation's latest turn waits on, oldest
// first. Restoring says that some are only a tombstone, until the queue
// supplies the card again after a restart.
type chiefCards struct {
	Turn      int            `json:"turn"`
	Restoring bool           `json:"restoring"`
	Prompts   []PromptRecord `json:"prompts"`
}

func (s *Store) chiefCards(ctx context.Context, id string) (chiefCards, error) {
	out := chiefCards{Prompts: []PromptRecord{}}
	x := turn{threadSummary: threadSummary{ID: id}}
	err := s.db.QueryRowContext(ctx, `SELECT turn,state FROM conversation_turns WHERE id=? ORDER BY turn DESC LIMIT 1`, id).Scan(&x.Number, &x.State)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrNotFound
	} else if err != nil {
		return out, err
	}
	out.Turn = x.Number
	if !x.active() {
		return out, nil
	}
	ps, err := s.Prompts(ctx, PromptQuery{WS: x.session(), Pending: true})
	for _, p := range ps {
		live, ok := s.chiefPrompts.Load(promptKey(p.WS, p.ID))
		if !ok {
			out.Restoring = true
			continue
		}
		p.Prompt = live.(Prompt)
		out.Prompts = append(out.Prompts, p)
	}
	return out, err
}

// PromptByID is one recorded prompt.
func (s *Store) PromptByID(ctx context.Context, ws, id string) (PromptRecord, error) {
	p, err := s.scanPrompt(s.db.QueryRowContext(ctx, `SELECT `+promptCols+` FROM prompts WHERE ws = ? AND id = ?`, ws, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// PendingPromptWorkstreams lists the workstreams with prompts recorded as
// pending.
func (s *Store) PendingPromptWorkstreams(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT DISTINCT ws FROM prompts WHERE resolved_at IS NULL ORDER BY ws`)
}

// PutGrant remembers a forever grant.
func (s *Store) PutGrant(ctx context.Context, g PromptGrant) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO prompt_grants (persistent_key, decision, kind, subject, module, ws, prompt_id, granted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (persistent_key) DO UPDATE SET
			decision = excluded.decision, kind = excluded.kind, subject = excluded.subject, module = excluded.module,
			ws = excluded.ws, prompt_id = excluded.prompt_id, granted_at = excluded.granted_at`,
		g.Key, g.Decision, g.Kind, g.Subject, g.Module, g.WS, g.PromptID, now())
	return err
}

// Grants lists the forever grants fab remembers, newest first.
func (s *Store) Grants(ctx context.Context) ([]PromptGrant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT persistent_key, decision, kind, subject, module, ws, prompt_id, granted_at FROM prompt_grants ORDER BY granted_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PromptGrant{}
	for rows.Next() {
		var g PromptGrant
		var at string
		if err := rows.Scan(&g.Key, &g.Decision, &g.Kind, &g.Subject, &g.Module, &g.WS, &g.PromptID, &at); err != nil {
			return nil, err
		}
		g.GrantedAt = parseT(at)
		out = append(out, g)
	}
	return out, rows.Err()
}

// ForgetGrant forgets the forever grant under key: its prompts are asked
// again. ErrNotFound if there is none.
func (s *Store) ForgetGrant(ctx context.Context, key string) error {
	r, err := s.db.ExecContext(ctx, `DELETE FROM prompt_grants WHERE persistent_key = ?`, key)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Grant is the forever grant remembered under key, if any.
func (s *Store) Grant(ctx context.Context, key string) (PromptGrant, bool, error) {
	var g PromptGrant
	var at string
	err := s.db.QueryRowContext(ctx, `SELECT persistent_key, decision, kind, subject, module, ws, prompt_id, granted_at FROM prompt_grants WHERE persistent_key = ?`, key).
		Scan(&g.Key, &g.Decision, &g.Kind, &g.Subject, &g.Module, &g.WS, &g.PromptID, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return g, false, nil
	} else if err != nil {
		return g, false, err
	}
	g.GrantedAt = parseT(at)
	return g, true, nil
}
