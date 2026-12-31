package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// Only a whole evidence entry is a link. seq is AUTOINCREMENT: moving a
// scope preserves it, deleting and recreating the same path never does.
// Keep the local revision visible and check it, even though seq suffices.
var noteCitation = regexp.MustCompile(`^note:([1-9][0-9]*)@([1-9][0-9]*)(:image:([1-9][0-9]*))?$`)

func citation(seq int64, rev int) string { return fmt.Sprintf("note:%d@%d", seq, rev) }

type noteLink struct {
	Ref   string `json:"ref"`
	ID    string `json:"id"` // empty when unavailable
	Kind  string `json:"kind,omitempty"`
	Rev   int    `json:"rev"`
	Image int    `json:"image,omitempty"`
}

func parseCitation(ref string) (int64, noteLink) {
	m := noteCitation.FindStringSubmatch(ref)
	if m == nil {
		return 0, noteLink{}
	}
	seq, seqErr := strconv.ParseInt(m[1], 10, 64)
	rev, revErr := strconv.Atoi(m[2])
	image, imageErr := strconv.Atoi(m[4])
	if seqErr != nil || revErr != nil || (m[4] != "" && imageErr != nil) {
		return 0, noteLink{}
	}
	return seq, noteLink{Ref: ref, Rev: rev, Image: image}
}

// Resolve labels in one indexed join, including for history and cards. The
// path is a display value, never part of the lookup or persisted evidence.
func (s *Store) attachLinks(ctx context.Context, notes ...*Note) error {
	wanted := map[int64][]*noteLink{}
	for _, n := range notes {
		n.EvidenceURLs = evidenceURLs(n.Evidence)
		for _, ev := range n.Evidence {
			if seq, link := parseCitation(ev); seq != 0 {
				n.Links = append(n.Links, &link)
				wanted[seq] = append(wanted[seq], &link)
			}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	seqs := make([]int64, 0, len(wanted))
	for seq := range wanted {
		seqs = append(seqs, seq)
	}
	data, _ := json.Marshal(seqs)
	rows, err := s.db.QueryContext(ctx, `SELECT r.seq,r.id,r.rev,json_extract(r.record,'$.kind') FROM json_each(?) w
		CROSS JOIN note_revisions r ON r.seq=w.value`, string(data))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var id, kind string
		var rev int
		if err := rows.Scan(&seq, &id, &rev, &kind); err != nil {
			return err
		}
		for _, link := range wanted[seq] {
			if link.Rev == rev {
				link.ID, link.Kind = id, kind
			}
		}
	}
	return rows.Err()
}

// evidenceURLs links the entries that are pull requests on a forge fab
// knows. A URL needs none: it is its own link.
func evidenceURLs(evidence []string) map[string]string {
	var urls map[string]string
	for _, ev := range evidence {
		if name, _, ok := cutPullNumber(ev); !ok || name == "" || strings.Contains(ev, "://") {
			continue
		}
		if repo, n, ok := parsePRSelectorNumber(ev); ok {
			if urls == nil {
				urls = map[string]string{}
			}
			urls[ev] = forgeOf(repo).PullURL(repo, n)
		}
	}
	return urls
}

// An explicit revision is a stored snapshot, not today's blocking graph or
// today's answer. Read it and its immediate predecessor in the same query.
func (s *server) getRevision(w http.ResponseWriter, r *http.Request, revisions []string) {
	ctx, id := r.Context(), r.PathValue("id")
	seq, link := parseCitation(id)
	where, key := "n.seq", any(seq)
	if len(revisions) > 0 {
		rev, err := strconv.Atoi(revisions[0])
		if err != nil || rev < 1 || len(revisions) != 1 || seq != 0 {
			httpError(w, 400, errors.New("supply one positive revision or a citation, not both"))
			return
		}
		where, key, link.Rev = "n.id", id, rev
	} else if seq == 0 {
		httpError(w, 400, errors.New("invalid note citation"))
		return
	}
	var raw, prior []byte
	err := s.st.db.QueryRowContext(ctx, `SELECT n.seq,n.record,p.record FROM note_revisions n
		LEFT JOIN note_revisions p ON p.id=n.id AND p.rev=n.rev-1
		WHERE `+where+`=? AND n.rev=?`, key, link.Rev).Scan(&seq, &raw, &prior)
	if errors.Is(err, sql.ErrNoRows) {
		httpError(w, 404, errors.New("note revision unavailable"))
		return
	}
	var v NoteView
	var prev Note
	if err == nil {
		err = json.Unmarshal(raw, &v.Note)
	}
	if err == nil && prior != nil {
		err = json.Unmarshal(prior, &prev)
	}
	if err != nil {
		storeError(w, err)
		return
	}
	if link.Image != 0 {
		var available bool
		if link.Image <= len(v.Images) {
			err := s.st.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM private_images WHERE id=?)`, v.Images[link.Image-1].ID).Scan(&available)
			if err != nil {
				storeError(w, err)
				return
			}
		}
		if !available {
			httpError(w, 404, fmt.Errorf("image %d unavailable on revision %d", link.Image, link.Rev))
			return
		}
	}
	v.BlockedBy, v.Context = nonNil(v.BlockedBy), nonNil(v.Context)
	v.Scope = ScopeOf(v.ID)
	revision := citation(seq, v.Rev)
	v.Citation = revision
	if link.Image != 0 {
		v.Citation = link.Ref
	}
	v.withPrevious(prev)
	if err := s.st.attachLinks(ctx, &v.Note); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"note": v, "pinned": true, "image": link.Image, "revisionCitation": revision})
}
