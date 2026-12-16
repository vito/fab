package fab

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"
)

// A grant is installed atomically with the step that spawned the agent.
// Neither it nor report HTML belongs in a public event or a workstream view.
const deliverySchema = `
CREATE TABLE IF NOT EXISTS delivery_grants (
 ws TEXT NOT NULL, handle TEXT NOT NULL, role TEXT NOT NULL, token TEXT NOT NULL UNIQUE,
 PRIMARY KEY(ws,handle)
);
CREATE TABLE IF NOT EXISTS submissions (
 seq INTEGER PRIMARY KEY, ws TEXT NOT NULL, handle TEXT NOT NULL, attempt TEXT NOT NULL,
 nonce TEXT NOT NULL, slot TEXT NOT NULL, payload TEXT NOT NULL,
 UNIQUE(ws,nonce)
);
CREATE INDEX IF NOT EXISTS submission_slots ON submissions(ws,slot,seq);`

// The result travels in state and TASK evidence. Its HTML only travels
// from the private journal to the report store, never in a state projection.
type privateResult struct {
	Summary  string   `json:"summary"`
	Evidence []string `json:"evidence"`
}

type privateSubmission struct {
	NoPR *privateResult `json:"noPR"`
	HTML string         `json:"html"`
}

type deliverySnapshot struct {
	NoPR      *privateResult    `json:"noPR,omitempty"`
	Plan      json.RawMessage   `json:"plan,omitempty"`
	Answers   []json.RawMessage `json:"answers"`
	Submitted bool              `json:"submitted"`
	HTML      string            `json:"html,omitempty"`
}

// Plans and dispositions carry forward across builder replacements. Reports
// belong only to the reporter for the delivery being observed.
func (s *Store) delivery(ctx context.Context, ws string, state State, private bool) (deliverySnapshot, error) {
	out := deliverySnapshot{Answers: []json.RawMessage{}}
	var cur deliveryState
	if err := json.Unmarshal(state, &cur); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT slot,handle,attempt,payload FROM submissions WHERE seq IN
 (SELECT max(seq) FROM submissions WHERE ws=? GROUP BY slot) ORDER BY seq`, ws)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var slot, h, attempt string
		var payload []byte
		if err := rows.Scan(&slot, &h, &attempt, &payload); err != nil {
			return out, err
		}
		if !json.Valid(payload) {
			return out, errors.New("unreadable delivery submission")
		}
		switch slot {
		case "noPR":
			// Unlike a plan, a private finish is a decision for this turn
			// only, not a default for the next builder, retry or steer.
			if private && cur.attempt() == attempt && cur.allows(h, "builder", nil) {
				var sub privateSubmission
				if err := json.Unmarshal(payload, &sub); err != nil {
					return out, err
				}
				out.NoPR, out.HTML = sub.NoPR, sub.HTML
			}
		case "plan":
			out.Plan = payload
		case "report":
			if cur.Report != nil && h == cur.Report.Handle && cur.Report.Status == "writing" && cur.Report.Round == cur.Round.Gate {
				out.Submitted = true
				if private {
					if err := json.Unmarshal(payload, &out.HTML); err != nil {
						return out, err
					}
				}
			}
		default:
			out.Answers = append(out.Answers, payload)
		}
	}
	return out, rows.Err()
}

// StepStarted fences writes until ApplyStep. This snapshot cannot miss a
// submission racing settlement; an early tool call waits for its grant.
func (s *Store) deliveryEvent(ctx context.Context, ev *Event, state State, body json.RawMessage) (json.RawMessage, error) {
	d, err := s.delivery(ctx, ev.WS, state, true)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	if d.NoPR != nil {
		// Also respect explicit dependencies added after the submission.
		x, err := s.NoteIndex(ctx)
		if err != nil {
			return nil, err
		}
		fields["waitingOn"], _ = json.Marshal(x.Blockers(ev.WS))
		// A tick can be ahead of a terminal settlement in the queue. If
		// the session has since gone away, don't lose that observation.
		terminal, err := pendingFailure(ctx, s.db, ev.WS, state)
		if err != nil {
			return nil, err
		}
		if fields["attempt"] != nil {
			// The queued event itself may belong to an older assignment.
			delete(fields, "state")
		}
		if terminal != "" {
			fields["state"], _ = json.Marshal(terminal)
		}
	}
	ev.writer = rand.Text()
	fields["writer"], _ = json.Marshal(ev.writer)
	fields["delivery"], err = json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fields)
}

type deliveryState struct {
	Agents []StateAgent
	Round  struct{ Build, Gate, RepairGate, Revision int }
	Synced int
	Plan   *struct {
		ByBuilder bool
		Layers    []struct{ Head string }
	}
	PRs []struct {
		Number           *int
		URL, State, Head string
	}
	Workstream struct{ Phase string }
	WaitingOn  []string
	Report     *struct {
		Handle, Status string
		Round          int
	}
	LastGate *struct {
		Round  int
		Review *struct{ Findings []struct{ Number int } }
	}
}

// A reused handle may have settled on a previous assignment. Only
// outstanding observations for this builder and attempt fence completion.
func pendingFailure(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, ws string, state State) (string, error) {
	var cur deliveryState
	if err := json.Unmarshal(state, &cur); err != nil {
		return "", err
	}
	for _, a := range cur.Agents {
		if a.Role != "builder" {
			continue
		}
		var terminal string
		err := db.QueryRowContext(ctx, `SELECT json_extract(body,'$.state') FROM events e
			WHERE ws=? AND kind='agent-settled' AND json_extract(body,'$.handle')=?
			AND json_extract(body,'$.attempt')=? AND json_extract(body,'$.state') IN ('FAILED','STOPPED')
			AND NOT EXISTS (SELECT 1 FROM steps WHERE event_seq=e.seq) LIMIT 1`, ws, a.Handle, cur.attempt()).Scan(&terminal)
		if !errors.Is(err, sql.ErrNoRows) {
			return terminal, err
		}
	}
	return "", nil
}

func (cur deliveryState) attempt() string {
	id := fmt.Sprintf("%d:%d", cur.Round.Build, cur.Round.Gate)
	if cur.Round.Revision != 0 {
		id += fmt.Sprintf(":%d", cur.Round.Revision)
	}
	return id
}

// Don't acknowledge a private delivery the factory cannot accept. An
// unpushed fallback placeholder (e.g. after Retry) isn't a PR plan.
func (cur deliveryState) hasPRWork() bool {
	if cur.Round.Gate != 0 || cur.Round.RepairGate != 0 || cur.LastGate != nil || cur.Synced != 0 {
		return true
	}
	for _, p := range cur.PRs {
		if p.Number != nil || p.URL != "" || p.Head != "" || p.State != "" {
			return true
		}
	}
	if p := cur.Plan; p != nil {
		if p.ByBuilder {
			return true
		}
		for _, l := range p.Layers {
			if l.Head != "" {
				return true
			}
		}
	}
	return false
}

func checkUnblocked(ctx context.Context, tx *sql.Tx, ws string) error {
	notes, err := listNotes(ctx, tx, NoteQuery{})
	if err != nil {
		return err
	}
	if ids := BuildNoteIndex(notes, nil, nil).Blockers(ws); len(ids) > 0 {
		return fmt.Errorf("still blocked by %s", strings.Join(ids, ", "))
	}
	return nil
}

type proposedLayer struct {
	Layer  int    `json:"layer"`
	Branch string `json:"branch"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}
type disposition struct {
	Round   int    `json:"round"`
	Finding int    `json:"finding"`
	Status  string `json:"status"`
	Commit  string `json:"commit"`
	Note    string `json:"note"`
}
type deliveryInput struct {
	NoPR    *privateResult  `json:"noPR,omitempty"`
	Token   string          `json:"token"`
	Attempt string          `json:"attempt"`
	Nonce   string          `json:"nonce"`
	Layers  []proposedLayer `json:"layers"`
	Answer  *disposition    `json:"answer"`
	HTML    string          `json:"html"`
}

var (
	validNonce    = regexp.MustCompile(`^[a-zA-Z0-9_-]{20,128}$`)
	planBranch    = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	markdownImage = regexp.MustCompile(`!\[[^\]]*\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	externalImage = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*:|/|#)`)
	fixSHA        = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	unsafeReport  = regexp.MustCompile(`(?i)<script|<link\b|<iframe\b|<meta\b[^>]*http-equiv|@import|\bsrc\s*=\s*["']?(https?:|//)|url\(\s*["']?(https?:|//)|<[^>]*\bhref\s*=\s*["']?[^"'\s#]`)
)

func (in deliveryInput) value(ws string) (string, any, error) {
	bad := errors.New("invalid delivery submission")
	if result := in.NoPR; result != nil {
		valid := func(s string) bool { return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= 1000 }
		if !valid(result.Summary) || len(result.Evidence) == 0 || len(result.Evidence) > 16 || in.Layers != nil || in.Answer != nil {
			return "", nil, bad
		}
		for _, item := range result.Evidence {
			if !valid(item) {
				return "", nil, bad
			}
		}
	}
	switch {
	case in.Layers != nil && in.Answer == nil && in.HTML == "":
		if len(in.Layers) == 0 || len(in.Layers) > 8 {
			return "", nil, bad
		}
		for i, l := range in.Layers {
			b := l.Branch
			prefix := fmt.Sprintf("fab/%s/%d-", ws, i+1)
			if l.Layer != i+1 || !strings.HasPrefix(b, prefix) || b == prefix || !planBranch.MatchString(b) || strings.Contains(b, "..") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") || strings.TrimSpace(l.Title) == "" {
				return "", nil, bad
			}
			seen := map[string]bool{}
			for _, m := range markdownImage.FindAllStringSubmatch(l.Body, -1) {
				if externalImage.MatchString(m[1]) {
					continue
				}
				seen[m[1]] = true
				if _, err := checkAttachmentPath(m[1]); err != nil || len(seen) > 20 {
					return "", nil, bad
				}
			}
		}
		return "plan", map[string]any{"layers": in.Layers, "byBuilder": true, "images": in.Nonce}, nil
	case in.Answer != nil && in.Layers == nil && in.HTML == "":
		a := in.Answer
		if a.Round < 1 || a.Finding < 1 {
			return "", nil, bad
		}
		switch a.Status {
		case "FIXED":
			if !fixSHA.MatchString(a.Commit) {
				return "", nil, bad
			}
		case "DECLINED", "DEFERRED":
			if strings.TrimSpace(a.Note) == "" {
				return "", nil, bad
			}
		default:
			return "", nil, bad
		}
		return fmt.Sprintf("answer:%d:%d", a.Round, a.Finding), a, nil
	case in.Layers == nil && in.Answer == nil:
		lower := strings.ToLower(in.HTML)
		if (!strings.Contains(lower, "<html") && !strings.Contains(lower, "<!doctype")) || unsafeReport.MatchString(in.HTML) || utf8.RuneCountInString(in.HTML) > 400000 {
			return "", nil, bad
		}
		if in.NoPR != nil {
			return "noPR", privateSubmission{in.NoPR, in.HTML}, nil
		}
		return "report", in.HTML, nil
	}
	return "", nil, bad
}

func (cur deliveryState) allows(h, role string, a *disposition) bool {
	if role == "report" {
		r := cur.Report
		return r != nil && r.Handle == h && r.Status == "writing" && r.Round == cur.Round.Gate && (cur.Workstream.Phase == "deliver" || cur.Workstream.Phase == "done")
	}
	if cur.Workstream.Phase != "build" || len(cur.WaitingOn) > 0 {
		return false
	}
	for _, agent := range cur.Agents {
		if agent.Role != role || agent.Handle != h {
			continue
		}
		if a == nil {
			return true
		}
		// lastGate survives delivery and unrelated steers. Only a factory
		// kick-back assigns that review to the current build.
		if cur.Round.RepairGate != a.Round || cur.Round.Gate != a.Round {
			return false
		}
		g := cur.LastGate
		if g != nil && g.Round == a.Round && g.Review != nil {
			for _, f := range g.Review.Findings {
				if f.Number == a.Finding {
					return true
				}
			}
		}
	}
	return false
}

// Pin the attempt before carrying any images. A reused builder gets the
// current build and gate, never authority to revise a historical finding.
func (s *server) submitDelivery(w http.ResponseWriter, r *http.Request) {
	ctx, ws := r.Context(), r.PathValue("ws")
	var in deliveryInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || in.Token == "" {
		httpError(w, 400, errors.New("invalid delivery request"))
		return
	}
	tx, err := s.st.db.BeginTx(ctx, nil)
	if err != nil {
		storeError(w, err)
		return
	}
	defer tx.Rollback()
	var state []byte
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT state, EXISTS(SELECT 1 FROM events e WHERE e.ws=?1 AND step_started_at IS NOT NULL AND NOT EXISTS(SELECT 1 FROM steps WHERE event_seq=e.seq)) FROM workstreams WHERE id=?1`, ws).Scan(&state, &busy)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	var cur deliveryState
	if err == nil {
		err = json.Unmarshal(state, &cur)
	}
	if err != nil {
		storeError(w, err)
		return
	}
	var h, role string
	err = tx.QueryRowContext(ctx, `SELECT handle,role FROM delivery_grants WHERE ws=? AND token=?`, ws, in.Token).Scan(&h, &role)
	conflict := errors.New("stale or invalid delivery attempt")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		storeError(w, err)
		return
	}
	pin := r.PathValue("op") == "attempt"
	var slot string
	var payload []byte
	if !pin {
		var v any
		slot, v, err = in.value(ws)
		if err != nil || !validNonce.MatchString(in.Nonce) {
			httpError(w, 400, errors.New("invalid delivery submission"))
			return
		}
		payload, _ = json.Marshal(v)
		// An exact replay acknowledges the original commit even after another
		// revision or a transition. It can never promote the old revision.
		var same bool
		err = tx.QueryRowContext(ctx, `SELECT handle=? AND attempt=? AND slot=? AND payload=? FROM submissions WHERE ws=? AND nonce=?`, h, in.Attempt, slot, string(payload), ws, in.Nonce).Scan(&same)
		if err == nil {
			if !same {
				httpError(w, 409, conflict)
			} else {
				writeJSON(w, 200, "accepted")
			}
			return
		}
		if !errors.Is(err, sql.ErrNoRows) {
			storeError(w, err)
			return
		}
	}
	if busy {
		httpError(w, 503, errors.New("step in progress"))
		return
	}
	if h == "" || !cur.allows(h, role, in.Answer) {
		httpError(w, 409, conflict)
		return
	}
	attempt := cur.attempt()
	if pin {
		writeJSON(w, 200, attempt)
		return
	}
	if in.Attempt != attempt || (slot == "report") != (role == "report") {
		httpError(w, 409, conflict)
		return
	}
	if slot == "noPR" || slot == "plan" {
		var competing bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM submissions WHERE ws=? AND
			((?='noPR' AND slot='plan') OR (?='plan' AND slot='noPR' AND handle=? AND attempt=?)))`, ws, slot, slot, h, attempt).Scan(&competing)
		if err != nil {
			storeError(w, err)
			return
		}
		if competing || slot == "noPR" && cur.hasPRWork() {
			httpError(w, 409, errors.New("cannot mix a private delivery with a PR plan or review"))
			return
		}
	}
	if slot == "noPR" {
		if err := checkUnblocked(ctx, tx, ws); err != nil {
			httpError(w, 409, err)
			return
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload) VALUES(?,?,?,?,?,?)`, ws, h, attempt, in.Nonce, slot, string(payload))
	kind := strings.Split(slot, ":")[0]
	info := map[string]any{"build": cur.Round.Build, "gate": cur.Round.Gate}
	if a := in.Answer; a != nil {
		info["finding"] = a.Finding
		info["round"] = a.Round
		info["status"] = a.Status
	}
	if kind == "plan" {
		info["count"] = len(in.Layers)
	}
	if err == nil {
		err = addFeed(ctx, tx, ws, "delivery."+kind, info)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		storeError(w, err)
		return
	}
	s.r.publish()
	writeJSON(w, 200, "accepted")
}
