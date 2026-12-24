package fab

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"
)

// The in-flight journal is independent of step results: a finder can
// disappear (or a step be interrupted) after a successful tool call.
// Only the factory's committed state identifies the authoritative run.
const reviewsSchema = `
CREATE TABLE IF NOT EXISTS reviews (
    ws TEXT NOT NULL,
    nonce TEXT NOT NULL,
    run TEXT NOT NULL UNIQUE,
    grants TEXT NOT NULL,
    journal TEXT NOT NULL,
    PRIMARY KEY(ws, nonce)
);`

type reviewSubject struct {
	CarryFrom          string   `json:"carryFrom,omitempty"`
	Policy             int      `json:"policy,omitempty"`
	Round              int      `json:"round"`
	Head               string   `json:"head"`
	Labels             []string `json:"labels"`
	Base               string   `json:"base"`
	Since              string   `json:"since"`
	PriorRound         int      `json:"priorRound"`
	MaxRounds          int      `json:"maxRounds,omitempty"`
	PreviousNumbers    []int    `json:"previousNumbers"`
	PreviousFork       string   `json:"previousFork,omitempty"`
	PreviousBlockers   []int    `json:"previousBlockers,omitempty"`
	PreviousAdvisories []int    `json:"previousAdvisories,omitempty"`
	PreexistingNumbers []int    `json:"preexistingNumbers"`
	EmptyRange         bool     `json:"emptyRange"`
	Jev                bool     `json:"jev"`
}

type grants struct {
	Run         string   `json:"run"`
	Coordinator string   `json:"coordinator"`
	Editor      string   `json:"editor"`
	Finders     []string `json:"finders"`
}

type journal struct {
	reviewSubject
	Run     string       `json:"run"`
	Started time.Time    `json:"started"`
	Frozen  bool         `json:"frozen"`
	Sealed  bool         `json:"sealed"`
	Entries []submission `json:"entries"`
	// Coordinator-only snapshot of agent outcomes and any Jev judgments.
	// Like step results, the runner preserves but never interprets these.
	Outcome json.RawMessage `json:"outcome,omitempty"`
}

type reviewOrigin struct {
	Run      string `json:"run"`
	Round    int    `json:"round"`
	Position int    `json:"position"`
}

type submission struct {
	Actor  string        `json:"actor"`
	At     time.Time     `json:"at"`
	Origin *reviewOrigin `json:"origin,omitempty"`
	ReviewCall
}

// Snapshot the factory-selected run as a prefix of the new journal. Never
// copy completion or rulings. Each source retains its original address even
// through multiple retries, so the new journal alone suffices for replay.
func (j *journal) inherit(old journal) {
	for i, e := range old.Entries {
		if e.Finding == nil {
			continue
		}
		if e.Origin == nil {
			e.Origin = &reviewOrigin{Run: old.Run, Round: old.Round, Position: i + 1}
		}
		j.Entries = append(j.Entries, e)
	}
}

type ReviewCall struct {
	Kind             string     `json:"kind"`
	Finding          *discovery `json:"finding,omitempty"`
	Ruling           *ruling    `json:"ruling,omitempty"`
	ExpectedFindings *int       `json:"expectedFindings,omitempty"`
}

type discovery struct {
	Layer          int    `json:"layer,omitempty"`
	Claim          string `json:"claim"`
	Worth          string `json:"worth"`
	Severity       string `json:"severity"`
	Fix            string `json:"fix"`
	FixKind        string `json:"fixKind"`
	Reproduction   string `json:"reproduction"`
	CausedByChange bool   `json:"causedByChange"`
	Previous       int    `json:"previous"`
	Regression     string `json:"regression"`
	Locations      []struct {
		Path     string `json:"path"`
		Line     int    `json:"line"`
		Evidence string `json:"evidence"`
	} `json:"locations"`
	// The finder's summary for the pull request, kept apart from its
	// private claim. The factory screens it again before publishing.
	Public *publicSummary `json:"public,omitempty"`
}

type publicSummary struct {
	Claim    string `json:"claim"`
	Impact   string `json:"impact"`
	Observed string `json:"observed"`
	Expected string `json:"expected"`
}

type ruling struct {
	Findings       []int  `json:"findings"`
	Lead           int    `json:"lead"` // zero for dismissal
	Severity       string `json:"severity"`
	CausedByChange bool   `json:"causedByChange"`
	Decision       string `json:"decision"`
	Why            string `json:"why"`
}

func (s *server) startReview(w http.ResponseWriter, r *http.Request) {
	ws := r.PathValue("ws")
	var in struct {
		Nonce string `json:"nonce"`
		reviewSubject
	}
	if !readBody(w, r, &in) {
		return
	}
	if len(in.Nonce) < 20 || in.Head == "" || in.Round < 1 || (len(in.Labels) == 0) != in.EmptyRange || len(in.Labels) > 6 {
		httpError(w, 400, errors.New("invalid review subject"))
		return
	}
	g := grants{Run: rand.Text(), Coordinator: rand.Text(), Editor: rand.Text(), Finders: []string{}}
	if in.PreviousNumbers == nil {
		in.PreviousNumbers = []int{}
	}
	if len(in.PreviousBlockers) == 0 {
		in.PreviousBlockers = nil // omitempty: match the stored subject on retry
	}
	if len(in.PreviousAdvisories) == 0 {
		in.PreviousAdvisories = nil
	}
	if in.PreexistingNumbers == nil {
		in.PreexistingNumbers = []int{}
	}
	for i, label := range in.Labels {
		if label == "" || label == "editor" || slices.Contains(in.Labels[:i], label) {
			httpError(w, 400, errors.New("invalid finder labels"))
			return
		}
		g.Finders = append(g.Finders, rand.Text())
	}
	j := journal{reviewSubject: in.reviewSubject, Run: g.Run, Started: time.Now().UTC(), Entries: []submission{}}
	ctx := r.Context()
	tx, err := s.st.db.BeginTx(ctx, nil)
	if err != nil {
		storeError(w, err)
		return
	}
	defer tx.Rollback()
	if j.CarryFrom != "" {
		old, err := reviewJournal(ctx, tx, ws, j.CarryFrom)
		if err != nil {
			storeError(w, err)
			return
		}
		// The target's tip may have advanced since. Carried findings are
		// evidence to recheck at the same head, not a verdict on a range.
		if old.Run == "" || old.Head != j.Head || old.Since != j.Since || old.PriorRound != j.PriorRound {
			httpError(w, 409, errors.New("missing or mismatched source review"))
			return
		}
		// A coordinator can be interrupted before freeze. Exclude late
		// writes atomically with taking this snapshot, without certifying it.
		if !old.Frozen {
			old.Frozen = true
			frozen, _ := json.Marshal(old)
			if _, err := tx.ExecContext(ctx, `UPDATE reviews SET journal=? WHERE run=?`, string(frozen), old.Run); err != nil {
				storeError(w, err)
				return
			}
		}
		j.inherit(old)
	}
	body, _ := json.Marshal(j)
	keys, _ := json.Marshal(g)
	// A transport retry with the same private nonce gets the original
	// capabilities, never a fresh set or a reset journal.
	var saved string
	err = tx.QueryRowContext(ctx, `INSERT INTO reviews(ws,nonce,run,grants,journal)
		SELECT id,?,?,?,? FROM workstreams WHERE id=?
		ON CONFLICT(ws,nonce) DO UPDATE SET nonce=excluded.nonce RETURNING grants,journal`, in.Nonce, g.Run, string(keys), string(body), ws).Scan(&saved, &body)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		storeError(w, err)
		return
	}
	// Decode into fresh storage: j shares the request's slices, and a
	// field omitted from the original subject must keep its zero value.
	var original reviewSubject
	if err = json.Unmarshal(body, &original); err != nil {
		storeError(w, err)
		return
	}
	if !reflect.DeepEqual(original, in.reviewSubject) {
		httpError(w, 409, errors.New("nonce already used"))
		return
	}
	if err := tx.Commit(); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, json.RawMessage(saved))
}

func (s *server) recordReview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token   string          `json:"token"`
		Outcome json.RawMessage `json:"outcome"`
		ReviewCall
	}
	if !readBody(w, r, &in) {
		return
	}
	ctx := r.Context()
	tx, err := s.st.db.BeginTx(ctx, nil)
	if err != nil {
		storeError(w, err)
		return
	}
	defer tx.Rollback()
	var body, keys []byte
	var g grants
	var j journal
	err = tx.QueryRowContext(ctx, `SELECT grants,journal FROM reviews WHERE ws=? AND run=?`, r.PathValue("ws"), r.PathValue("run")).Scan(&keys, &body)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(keys, &g)
	}
	if err == nil {
		err = json.Unmarshal(body, &j)
	}
	if err != nil {
		storeError(w, err)
		return
	}
	if in.Kind == "candidates" && in.Token == g.Coordinator {
		writeJSON(w, 200, slices.DeleteFunc(j.Entries, func(e submission) bool { return e.Origin == nil }))
		return
	}
	if in.Kind == "seal" && in.Token == g.Coordinator && !j.Sealed {
		j.Outcome = in.Outcome
	}
	if err := j.record(g, in.Token, in.ReviewCall); err != nil {
		httpError(w, 409, err)
		return
	}
	body, err = json.Marshal(j)
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE reviews SET journal=? WHERE run=?`, string(body), g.Run)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		storeError(w, err)
		return
	}
	if in.Token == g.Coordinator {
		writeJSON(w, 200, j)
	} else {
		writeJSON(w, 200, "recorded")
	}
}

// A capability identifies one writer. Only the coordinator sees peers'
// entries. Freeze before numbering the editor's input; seal before tally.
func (j *journal) record(g grants, token string, call ReviewCall) error {
	invalid := errors.New("invalid review operation for this role or phase")
	if token == g.Coordinator {
		switch call.Kind {
		case "freeze":
			j.Frozen = true
		case "seal":
			j.Frozen = true
			j.Sealed = true
		default:
			return invalid
		}
		return nil
	}
	actor := "editor"
	if i := slices.Index(g.Finders, token); i >= 0 {
		actor = j.Labels[i]
	} else if token != g.Editor {
		return invalid
	}
	// A distinct wire operation makes older runners reject the request
	// rather than ignore the count. Keep the journal's completion marker.
	if call.Kind == "attest" {
		call.Kind = "complete"
	}
	if call.Kind != "complete" && call.ExpectedFindings != nil {
		return invalid
	}
	closed := j.Sealed || (actor == "editor") != j.Frozen
	accepted := 0
	ruled := make(map[int]bool)
	for _, e := range j.Entries {
		if e.Origin != nil || e.Actor != actor {
			continue
		}
		if reflect.DeepEqual(e.ReviewCall, call) {
			return nil
		}
		switch e.Kind {
		case "complete":
			closed = true
		case "finding":
			accepted++
		case "ruling":
			for _, n := range e.Ruling.Findings {
				ruled[n] = true
			}
		}
	}
	if closed {
		return invalid
	}
	switch call.Kind {
	case "complete":
		if call.Finding != nil || call.Ruling != nil {
			return invalid
		}
		if call.ExpectedFindings == nil {
			return errors.New("completion requires expectedFindings, including zero for a clean review")
		}
		// Count distinct journal entries before citation screening. For the
		// editor, a merged ruling covers several numbered inputs.
		if actor == "editor" {
			accepted = len(ruled)
			for n := range ruled {
				if n < 1 || n > *call.ExpectedFindings {
					return errors.New("ruling outside the expected finding numbers")
				}
			}
		}
		if accepted != *call.ExpectedFindings {
			return fmt.Errorf("expected %d findings, recorded %d; correct missing submissions before completing", *call.ExpectedFindings, accepted)
		}
	case "finding":
		f := call.Finding
		if actor == "editor" || call.Ruling != nil || f == nil || len(f.Locations) == 0 || len(f.Locations) > 5 || strings.TrimSpace(f.Claim) == "" {
			return invalid
		}
	case "ruling":
		d := call.Ruling
		if actor != "editor" || call.Finding != nil || d == nil || len(d.Findings) == 0 || strings.TrimSpace(d.Why) == "" || (d.Lead == 0 && len(d.Findings) != 1) || (d.Lead != 0 && !slices.Contains(d.Findings, d.Lead)) {
			return invalid
		}
		for _, n := range d.Findings {
			if ruled[n] {
				return errors.New("already ruled on that finding")
			}
		}
	default:
		return invalid
	}
	j.Entries = append(j.Entries, submission{Actor: actor, At: time.Now().UTC(), ReviewCall: call})
	return nil
}

func (s *server) reviews(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.db.QueryContext(r.Context(), `SELECT journal FROM reviews WHERE ws=? ORDER BY rowid`, r.PathValue("ws"))
	if err != nil {
		storeError(w, err)
		return
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			storeError(w, err)
			return
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, out)
}
