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
	Policy             int      `json:"policy,omitempty"`
	Round              int      `json:"round"`
	Head               string   `json:"head"`
	Labels             []string `json:"labels"`
	Base               string   `json:"base"`
	Branches           []string `json:"branches,omitempty"`
	Boundaries         []string `json:"boundaries,omitempty"`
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
	Run     string            `json:"run"`
	Started time.Time         `json:"started"`
	Frozen  bool              `json:"frozen"`
	Sealed  bool              `json:"sealed"`
	Entries []submission      `json:"entries"`
	Handles map[string]string `json:"handles,omitempty"`
	// Coordinator-only snapshot of agent outcomes and any Jev judgments.
	// Like step results, the runner preserves but never interprets these.
	Outcome json.RawMessage `json:"outcome,omitempty"`
}

type submission struct {
	Actor string    `json:"actor"`
	At    time.Time `json:"at"`
	ReviewCall
}

type ReviewCall struct {
	Kind    string     `json:"kind"`
	Finding *discovery `json:"finding,omitempty"`
	Ruling  *ruling    `json:"ruling,omitempty"`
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
	if len(in.Branches) == 0 {
		in.Branches = nil
	}
	if len(in.Boundaries) == 0 {
		in.Boundaries = nil
	}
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
	body, _ := json.Marshal(j)
	keys, _ := json.Marshal(g)
	// A transport retry with the same private nonce gets the original
	// capabilities, never a fresh set or a reset journal.
	var saved string
	err := s.st.db.QueryRowContext(r.Context(), `INSERT INTO reviews(ws,nonce,run,grants,journal)
		SELECT id,?1,?2,?3,?4 FROM workstreams WHERE id=?5 AND
		(substr(?1,1,5)!='held-' OR EXISTS(SELECT 1 FROM held_steps WHERE ws=?5 AND nonce=?1))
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
	writeJSON(w, 200, json.RawMessage(saved))
}

func (s *server) recordReview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token               string          `json:"token"`
		Outcome             json.RawMessage `json:"outcome"`
		Handle, Name, State string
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
	ws := r.PathValue("ws")
	var nonce string
	var trace sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT grants,journal,r.nonce,h.trace FROM reviews r LEFT JOIN held_steps h ON r.ws=h.ws AND r.nonce=h.nonce WHERE r.ws=? AND r.run=?`, ws, r.PathValue("run")).Scan(&keys, &body, &nonce, &trace)
	if err == nil && strings.HasPrefix(nonce, "held-") && !trace.Valid {
		httpError(w, 409, errors.New("review no longer assigned"))
		return
	}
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
	if in.Kind == "seal" && in.Token == g.Coordinator && !j.Sealed {
		j.Outcome = in.Outcome
	}
	register := in.Kind == "register"
	if register {
		finder := strings.HasPrefix(in.Name, "finder-") && slices.Contains(j.Labels, strings.TrimPrefix(in.Name, "finder-"))
		editor := in.Name == "editor" && !j.Jev
		if !trace.Valid || in.Token != g.Coordinator || in.Handle == "" || j.Sealed || !(finder && !j.Frozen || editor && j.Frozen) {
			httpError(w, 409, errors.New("invalid reviewer registration"))
			return
		}
		if h := j.Handles[in.Name]; h != "" {
			if h != in.Handle {
				httpError(w, 409, errors.New("review role already assigned"))
				return
			}
			writeJSON(w, 200, "registered")
			return
		}
		if j.Handles == nil {
			j.Handles = map[string]string{}
		}
		j.Handles[in.Name] = in.Handle
		a := StepAgent{Handle: in.Handle, Name: fmt.Sprintf("r%d/%s", j.Round, in.Name), Role: "gate"}
		t := now()
		_, err = tx.ExecContext(ctx, `INSERT INTO agents(handle,ws,role,name,state,waiting,trace_id,created_at,updated_at,review_run)
			VALUES(?,?,?,?,?,1,?,?,?,?)`, a.Handle, ws, a.Role, a.Name, in.State, trace.String, t, t, j.Run)
		if err == nil {
			err = addFeed(WithTrace(ctx, trace.String, ""), tx, ws, "agent.added", a)
		}
		if err != nil {
			storeError(w, err)
			return
		}
	} else if err := j.record(g, in.Token, in.ReviewCall); err != nil {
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
	if register {
		if s.r != nil {
			s.r.publish()
			if attempt, err := s.st.currentAttempt(ctx, ws); err == nil {
				s.r.watch(ws, in.Handle, attempt)
			}
		}
		writeJSON(w, 200, "registered")
	} else if in.Token == g.Coordinator {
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
	closed := j.Sealed || (actor == "editor") != j.Frozen
	for _, e := range j.Entries {
		if e.Actor != actor {
			continue
		}
		if reflect.DeepEqual(e.ReviewCall, call) {
			return nil
		}
		if e.Kind == "complete" {
			closed = true
		}
		if e.Ruling != nil && call.Ruling != nil {
			for _, n := range call.Ruling.Findings {
				if slices.Contains(e.Ruling.Findings, n) {
					return errors.New("already ruled on that finding")
				}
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
	default:
		return invalid
	}
	j.Entries = append(j.Entries, submission{actor, time.Now().UTC(), call})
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
