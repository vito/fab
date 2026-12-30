package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
)

// Every text or field a draft has had, for the owner to compare. The draft
// itself stays in conversation_proposals. Outcomes aren't versions: they
// change nothing the owner reads.
const proposalVersionsSchema = `
CREATE TABLE IF NOT EXISTS proposal_versions (
	seq INTEGER PRIMARY KEY,
	proposal INTEGER NOT NULL, -- conversation_proposals.seq
	version TEXT NOT NULL,
	author TEXT NOT NULL, -- chief or owner; empty if unknown
	at TEXT NOT NULL,     -- empty if unknown
	record TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS versions_of ON proposal_versions(proposal,seq);
CREATE TABLE IF NOT EXISTS proposal_seen (
	proposal INTEGER PRIMARY KEY,
	seen INTEGER NOT NULL -- proposal_versions.seq
);
`

const (
	byChief = "chief"
	byOwner = "owner"
)

type draftContent struct {
	Note   Note          `json:"note"`
	Steer  *steerContent `json:"steer,omitempty"`
	To     string        `json:"to,omitempty"` // a move's destination
	Reason string        `json:"reason,omitempty"`
}

type draftVersion struct {
	Version string `json:"version"`
	Author  string `json:"author,omitempty"`
	At      string `json:"at,omitempty"`
	draftContent
}

func (p proposal) content() draftContent {
	c := draftContent{Note: p.Note, Reason: p.Reason}
	if p.Move != nil {
		c.To = p.Move.To
	}
	if p.Steer != nil {
		c.Steer = &steerContent{p.Steer.Text, p.Steer.Images}
	}
	return c
}

// A draft from before versions were kept has at most one comparison. Say
// what it can tell, without guessing when, or by whom, anything was written.
func (p proposal) legacyVersions() []draftVersion {
	var out []draftVersion
	before := p.content()
	switch {
	case p.Steer != nil && p.Steer.Previous != nil:
		before.Steer = p.Steer.Previous
		out = append(out, draftVersion{draftContent: before})
	case p.Steer == nil && p.Previous != nil:
		before.Note = *p.Previous
		out = append(out, draftVersion{draftContent: before})
	}
	author := byChief
	if p.OwnerEdit && p.ChiefAnchor != "" { // else the chief moved it since
		author = byOwner
	}
	return append(out, draftVersion{Version: p.Version, Author: author, draftContent: p.content()})
}

// keepLegacyVersions gives p rows before one is added or marked as seen.
func keepLegacyVersions(ctx context.Context, tx *sql.Tx, seq int64, p proposal) error {
	var kept bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM proposal_versions WHERE proposal=?)`, seq).Scan(&kept); err != nil || kept {
		return err
	}
	for _, v := range p.legacyVersions() {
		if err := addVersion(ctx, tx, seq, v); err != nil {
			return err
		}
	}
	return nil
}

func addVersion(ctx context.Context, tx *sql.Tx, seq int64, v draftVersion) error {
	data, err := json.Marshal(v.draftContent)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO proposal_versions(proposal,version,author,at,record) VALUES(?,?,?,?,?)`, seq, v.Version, v.Author, v.At, string(data))
	return err
}

// proposalAt finds a draft by its position in the conversation.
func proposalAt(ctx context.Context, tx *sql.Tx, id string, slot int) (seq int64, p proposal, err error) {
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT seq,record FROM conversation_proposals WHERE conversation=? ORDER BY seq LIMIT 1 OFFSET ?`, id, max(slot, 0)).Scan(&seq, &raw)
	if errors.Is(err, sql.ErrNoRows) || slot < 0 {
		return 0, p, ErrNotFound
	}
	if err == nil {
		err = unmarshalProposal([]byte(raw), &p)
	}
	return seq, p, err
}

// draftVersions lists what the draft at slot has said, oldest first.
func (s *Store) draftVersions(ctx context.Context, id string, slot int) ([]draftVersion, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	seq, p, err := proposalAt(ctx, tx, id, slot)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT version,author,at,record FROM proposal_versions WHERE proposal=? ORDER BY seq`, seq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []draftVersion
	for rows.Next() {
		var v draftVersion
		var raw string
		if err := rows.Scan(&v.Version, &v.Author, &v.At, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &v.draftContent); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		out = p.legacyVersions()
	}
	for i := range out {
		normalizeStoredNote(&out[i].Note)
	}
	return out, nil
}

// markSeen records that the owner had this version of a draft in front of
// him. Another tab showing an older one can't take that back.
func (s *Store) markSeen(ctx context.Context, id string, slot int, version string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	seq, p, err := proposalAt(ctx, tx, id, slot)
	if err != nil {
		return err
	}
	if err := keepLegacyVersions(ctx, tx, seq, p); err != nil {
		return err
	}
	var seen int64
	err = tx.QueryRowContext(ctx, `SELECT seq FROM proposal_versions WHERE proposal=? AND version=?`, seq, version).Scan(&seen)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO proposal_seen VALUES(?,?) ON CONFLICT(proposal) DO UPDATE SET seen=max(seen,excluded.seen)`, seq, seen); err != nil {
		return err
	}
	return tx.Commit()
}

// draftHistory is what a conversation's detail says about earlier versions.
// The rest is fetched only when the owner opens it.
type draftHistory struct {
	Edits    int           `json:"edits"`
	EditedAt string        `json:"editedAt,omitempty"` // empty if never, or unknown
	Seen     string        `json:"seen,omitempty"`     // the version the owner last had open
	SeenText *draftContent `json:"seenContent,omitempty"`

	receipts []string // versions, oldest first
}

// draftHistories follows the order of proposals.
func (s *Store) draftHistories(ctx context.Context, id string, ps []proposal) ([]draftHistory, error) {
	out := make([]draftHistory, len(ps))
	for i, p := range ps {
		out[i].Edits = len(p.legacyVersions()) - 1
	}
	rows, err := s.db.QueryContext(ctx, `WITH slots AS (SELECT seq,pending,row_number() OVER (ORDER BY seq)-1 AS slot FROM conversation_proposals WHERE conversation=?)
		SELECT p.slot,v.version,v.at,s.seen IS NOT NULL,
			CASE WHEN s.seen IS NOT NULL AND p.pending AND v.seq<(SELECT max(seq) FROM proposal_versions WHERE proposal=p.seq) THEN v.record ELSE '' END
		FROM slots p JOIN proposal_versions v ON v.proposal=p.seq LEFT JOIN proposal_seen s ON s.proposal=p.seq AND s.seen=v.seq ORDER BY v.seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var slot int
		var version, at, raw string
		var seen bool
		if err := rows.Scan(&slot, &version, &at, &seen, &raw); err != nil {
			return nil, err
		}
		if slot >= len(out) {
			continue // drafted since ps was read
		}
		h := &out[slot]
		h.receipts = append(h.receipts, version)
		h.Edits = len(h.receipts) - 1
		if h.Edits > 0 {
			h.EditedAt = at
		}
		if seen {
			h.Seen = version
		}
		if raw != "" {
			h.SeenText = &draftContent{}
			if err := json.Unmarshal([]byte(raw), h.SeenText); err != nil {
				return nil, err
			}
			normalizeStoredNote(&h.SeenText.Note)
		}
	}
	return out, rows.Err()
}

func (s *server) listDraftVersions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	slot, err := strconv.Atoi(r.PathValue("slot"))
	if err != nil || !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	list, err := s.st.draftVersions(r.Context(), id, slot)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": slices.Clip(list)})
}

func (s *server) seenDraft(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	if !ownerNoteAction(w, r) {
		return
	}
	var in struct {
		Slot    int
		Version string
	}
	if !readBody(w, r, &in) {
		return
	}
	if err := s.st.markSeen(r.Context(), id, in.Slot, in.Version); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"seen": in.Version})
}
