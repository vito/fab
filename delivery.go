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
	"slices"
	"strings"
	"unicode/utf8"
)

// A grant is installed atomically with the step that spawned the agent.
// Neither it nor report HTML belongs in a public event or a workstream view.
const deliverySchema = `
CREATE TABLE IF NOT EXISTS final_reports (
 ws TEXT PRIMARY KEY, seq INTEGER NOT NULL UNIQUE, build INTEGER NOT NULL, gate INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS delivery_grants (
 ws TEXT NOT NULL, handle TEXT NOT NULL, role TEXT NOT NULL, token TEXT NOT NULL UNIQUE,
 PRIMARY KEY(ws,handle)
);
CREATE TABLE IF NOT EXISTS submissions (
 seq INTEGER PRIMARY KEY, ws TEXT NOT NULL, handle TEXT NOT NULL, attempt TEXT NOT NULL,
 nonce TEXT NOT NULL, slot TEXT NOT NULL, payload TEXT NOT NULL,
 UNIQUE(ws,nonce)
);
CREATE INDEX IF NOT EXISTS submission_slots ON submissions(ws,slot,seq);
CREATE TABLE IF NOT EXISTS draft_diffs (
 ws TEXT PRIMARY KEY, head TEXT NOT NULL, files TEXT NOT NULL, patch TEXT NOT NULL
);`

// stepGrant holds the grant of a Deliver step itself, which journals the pull
// request it opens as a builder's tools do theirs. It is good for that step.
const stepGrant = "step"

// draftDiff is what a draft fab keeps changes, for the owner to look at while
// no forge shows it. Nothing depends on it: a missing or older one is only
// that. Patch is empty when it is too large to keep.
type draftDiff struct {
	Head  string          `json:"head"`
	Files json.RawMessage `json:"files"` // [{path, kind, added, removed}]
	Patch string          `json:"patch,omitempty"`
	// HasPatch says there is one to ask for. It isn't stored.
	HasPatch bool `json:"hasPatch"`
}

func (s *Store) draftDiff(ctx context.Context, ws string) (*draftDiff, error) {
	d := &draftDiff{}
	var files string
	err := s.db.QueryRowContext(ctx, `SELECT head,files,patch FROM draft_diffs WHERE ws=?`, ws).Scan(&d.Head, &files, &d.Patch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	d.Files = json.RawMessage(files)
	return d, err
}

// Note writes share the builder's grant, not a particular delivery attempt.
func builderNoteScope(ctx context.Context, tx *sql.Tx, token string) (string, error) {
	var ws string
	err := tx.QueryRowContext(ctx, `SELECT ws FROM delivery_grants WHERE token=? AND role='builder'`, token).Scan(&ws)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && ws == "") {
		return "", ErrInvalidNote{"invalid builder writer grant"}
	}
	return ws, err
}

type finishSnapshot struct {
	Submission string   `json:"submission"`
	Evidence   []string `json:"evidence"`
	Terminal   string   `json:"terminal,omitempty"`
	Diagnostic string   `json:"diagnostic,omitempty"`
	Problem    string   `json:"problem,omitempty"`
}

// Each invocation has one slot: the start survives a lost final receipt.
// No arguments for executing a future GitHub mutation are stored here.
type writeReceipt struct {
	Key      string          `json:"key"`
	Kind     string          `json:"kind"`
	Actor    string          `json:"actor"`
	Target   json.RawMessage `json:"target"`
	SHA      string          `json:"sha"`
	Digests  []string        `json:"digests,omitempty"`
	Fields   []string        `json:"fields,omitempty"`
	Uploads  []int           `json:"uploads,omitempty"`
	Rewrite  bool            `json:"rewrite"`
	Observed json.RawMessage `json:"observed"`
	Push     json.RawMessage `json:"push,omitempty"`
	Rejected bool            `json:"rejected,omitempty"`
}

// includeBranches adds every push of a branch with no pull request yet: what
// a later openPullRequest may open. A push to a draft fab keeps is settled in
// the state, which has newer facts.
func readReceipts(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, ws string, after int64, includeBranches bool) ([]json.RawMessage, int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT seq,json_set(payload,'$.attempt',attempt,'$.sequence',seq) FROM submissions
 WHERE seq IN (SELECT max(seq) FROM submissions WHERE ws=? AND slot LIKE 'receipt:%' GROUP BY slot)
 AND (seq>? OR (? AND json_extract(payload,'$.kind')='push' AND json_extract(payload,'$.target.number') IS NULL AND coalesce(json_extract(payload,'$.target.draftKey'),'')=''))
 ORDER BY seq`, ws, after, includeBranches)
	if err != nil {
		return nil, after, err
	}
	defer rows.Close()
	receipts := []json.RawMessage{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&after, &raw); err != nil {
			return nil, after, err
		}
		receipts = append(receipts, raw)
	}
	return receipts, after, rows.Err()
}

type deliverySnapshot struct {
	PRs        []json.RawMessage `json:"prs,omitempty"`
	Finish     *finishSnapshot   `json:"finish,omitempty"`
	Handoff    string            `json:"handoff,omitempty"`
	Receipts   []json.RawMessage `json:"receipts,omitempty"`
	ReceiptSeq int64             `json:"receiptSeq,omitempty"`
	Answers    []json.RawMessage `json:"answers"`
	Submitted  bool              `json:"submitted"`
	Submission string            `json:"submission,omitempty"`
	HTML       string            `json:"html,omitempty"` // for already-held factories
}

func (s *Store) delivery(ctx context.Context, ws string, state State, private bool) (deliverySnapshot, error) {
	out := deliverySnapshot{Answers: []json.RawMessage{}}
	var cur deliveryState
	if err := json.Unmarshal(state, &cur); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT slot,handle,attempt,nonce,payload FROM submissions WHERE seq IN
 (SELECT max(seq) FROM submissions WHERE ws=? GROUP BY slot) ORDER BY seq`, ws)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var slot, h, attempt, nonce string
		var payload []byte
		if err := rows.Scan(&slot, &h, &attempt, &nonce, &payload); err != nil {
			return out, err
		}
		if !json.Valid(payload) {
			return out, errors.New("unreadable delivery submission")
		}
		switch {
		case slot == "plan" || strings.HasPrefix(slot, "op:") || strings.HasPrefix(slot, "receipt:"):
			// Historical plans and operations are inert. Only observations cross the step boundary.
			continue
		case slot == "handoff":
			if private && cur.allows(h, "builder", nil) && attempt == cur.attempt() {
				if err := json.Unmarshal(payload, &out.Handoff); err != nil {
					return out, err
				}
			}
		case slot == "finish":
			if private && cur.allows(h, "builder", nil) && attempt == cur.attempt() {
				var doc reportSubmission
				if err := json.Unmarshal(payload, &doc); err != nil {
					return out, err
				}
				out.Finish = &finishSnapshot{Submission: nonce, Evidence: doc.Evidence}
			}
		case slot == "report":
			if cur.allows(h, "report", nil) && attempt == cur.attempt() {
				out.Submitted = true
				if private {
					out.Submission = nonce
					if payload[0] == '"' {
						if err := json.Unmarshal(payload, &out.HTML); err != nil {
							return out, err
						}
					}
				}
			}
		default:
			out.Answers = append(out.Answers, payload)
		}
	}
	if private || cur.Workstream.Phase == "build" {
		out.Receipts, out.ReceiptSeq, err = readReceipts(ctx, s.db, ws, cur.ReceiptSeq, false)
		if err != nil {
			return out, err
		}
	}
	if !private {
		// The detail page sees only confirmed PRs newer than the last step.
		for _, raw := range out.Receipts {
			var r writeReceipt
			if err := json.Unmarshal(raw, &r); err != nil {
				return out, err
			}
			var pr trackedPull
			if len(r.Observed) > 0 && json.Unmarshal(r.Observed, &pr) == nil && (pr.Number != nil || pr.held()) {
				out.PRs = append(out.PRs, r.Observed)
			}
		}
		out.Receipts = nil
	}
	if err := rows.Err(); err != nil || out.Finish == nil {
		return out, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	return out, checkFinish(ctx, tx, ws, cur, out.Finish)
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
	ev.writer = rand.Text()
	fields["writer"], _ = json.Marshal(ev.writer)
	fields["delivery"], err = json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if state.Phase() == "deliver" {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO delivery_grants(ws,handle,role,token) VALUES(?,?,'deliver',?)
			ON CONFLICT(ws,handle) DO UPDATE SET token=excluded.token`, ev.WS, stepGrant, ev.writer); err != nil {
			return nil, err
		}
	}
	return json.Marshal(fields)
}

type deliveryState struct {
	Agents []StateAgent
	Round  struct {
		Build, Gate, RepairGate, Assignment int
	}
	ReceiptSeq     int64
	PRs            []trackedPull
	Questions      []json.RawMessage
	ResultEvidence []string
	Workstream     struct{ Phase, Base, Repo string }
	WaitingOn      []string
	Report         *struct {
		Handle, Status string
		Round          int
	}
	LastGate *struct {
		Round  int
		Review *struct{ Findings []struct{ Number int } }
	}
}

type disposition struct {
	Round   int    `json:"round"`
	Finding int    `json:"finding"`
	Status  string `json:"status"`
	Commit  string `json:"commit"`
	Note    string `json:"note"`
}
type deliveryInput struct {
	Token       string        `json:"token"`
	Attempt     string        `json:"attempt"`
	Nonce       string        `json:"nonce"`
	Receipt     *writeReceipt `json:"receipt,omitempty"`
	Answer      *disposition  `json:"answer"`
	Finish      bool          `json:"finish,omitempty"`
	Handoff     string        `json:"handoff,omitempty"`
	HTML        string        `json:"html"`
	Description string        `json:"description,omitempty"`
	Evidence    []string      `json:"evidence,omitempty"`
	Diff        *draftDiff    `json:"diff,omitempty"`
}

const maxDraftPatch = 1 << 20

var (
	validNonce   = regexp.MustCompile(`^[a-zA-Z0-9_-]{20,128}$`)
	planBranch   = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	fixSHA       = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	unsafeReport = regexp.MustCompile(`(?i)<script|<link\b|<iframe\b|<meta\b[^>]*http-equiv|@import|\bsrc\s*=\s*["']?(https?:|//)|url\(\s*["']?(https?:|//)|<[^>]*\bhref\s*=\s*["']?[^"'\s#]`)
)

func deliveryBranch(ws, branch string, layer int) bool {
	prefix := fmt.Sprintf("fab/%s/%d-", ws, layer)
	return strings.HasPrefix(branch, prefix) && branch != prefix && planBranch.MatchString(branch) && !strings.Contains(branch, "..") && !strings.HasSuffix(branch, "/") && !strings.HasSuffix(branch, ".lock")
}

func validPlanBranch(branch, base string) bool {
	if branch == "" || (base != "" && branch == base) {
		return false
	}
	return planBranch.MatchString(branch) &&
		!strings.HasPrefix(branch, "/") && !strings.HasPrefix(branch, ".") && !strings.HasPrefix(branch, "-") &&
		!strings.HasSuffix(branch, "/") && !strings.HasSuffix(branch, ".") && !strings.HasSuffix(branch, ".lock") &&
		!strings.Contains(branch, "..") && !strings.Contains(branch, "//") && !strings.Contains(branch, "/.") && !strings.Contains(branch, ".lock/")
}

func (in deliveryInput) value() (string, any, error) {
	bad := errors.New("invalid delivery submission")
	if in.Handoff != "" {
		if strings.TrimSpace(in.Handoff) == "" || len(in.Handoff) > 8192 || in.Finish || in.HTML != "" || in.Description != "" || in.Evidence != nil || in.Receipt != nil || in.Answer != nil {
			return "", nil, bad
		}
		return "handoff", in.Handoff, nil
	}
	if (in.Finish || in.Description != "" || in.Evidence != nil) && (in.Receipt != nil || in.Answer != nil) {
		return "", nil, bad
	}
	switch {
	case in.Receipt != nil && in.Answer == nil && in.HTML == "":
		r := in.Receipt
		if !validNonce.MatchString(r.Key) || r.Actor == "" || len(r.Target) == 0 || !slices.Contains([]string{"push", "update", "open", "close", "draft"}, r.Kind) {
			return "", nil, bad
		}
		return "receipt:" + r.Key, r, nil
	case in.Answer != nil && in.Receipt == nil && in.HTML == "":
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
	case in.Receipt == nil && in.Answer == nil:
		lower := strings.ToLower(in.HTML)
		if (!strings.Contains(lower, "<html") && !strings.Contains(lower, "<!doctype")) || unsafeReport.MatchString(in.HTML) || utf8.RuneCountInString(in.HTML) > 400000 {
			return "", nil, bad
		}
		if !in.Finish && in.Description == "" && in.Evidence == nil {
			return "report", in.HTML, nil // held tools; keep exact replay of their journal entries
		}
		if strings.TrimSpace(in.Description) == "" || len(in.Description) > 8192 || len(in.Evidence) == 0 || len(in.Evidence) > 32 {
			return "", nil, bad
		}
		for _, item := range in.Evidence {
			if seq, _ := parseCitation(item); (seq != 0 && !in.Finish) || strings.TrimSpace(item) == "" || len(item) > 2048 {
				return "", nil, bad
			}
		}
		slot := "report"
		if in.Finish {
			slot = "finish"
		}
		return slot, reportSubmission{in.HTML, in.Description, in.Evidence}, nil
	}
	return "", nil, bad
}

func (cur deliveryState) attempt() string {
	id := fmt.Sprintf("%d:%d", cur.Round.Build, cur.Round.Gate)
	if cur.Round.Assignment != 0 {
		id += fmt.Sprintf(":%d", cur.Round.Assignment)
	}
	return id
}

func (cur deliveryState) allows(h, role string, a *disposition) bool {
	if role == "report" {
		r := cur.Report
		return r != nil && r.Handle == h && r.Status == "writing" && r.Round == cur.Round.Gate && (cur.Workstream.Phase == "deliver" || cur.Workstream.Phase == "done")
	}
	if role == "deliver" {
		return h == stepGrant && a == nil && cur.Workstream.Phase == "deliver"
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
	if r.PathValue("op") == "diff" {
		if d := in.Diff; d == nil || role != "builder" || !cur.allows(h, role, nil) || !json.Valid(d.Files) || len(d.Patch) > maxDraftPatch {
			err = conflict
		} else if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO draft_diffs(ws,head,files,patch) VALUES(?,?,?,?)`, ws, d.Head, string(d.Files), d.Patch); err == nil {
			err = tx.Commit()
		}
		if err != nil {
			httpError(w, 409, err)
			return
		}
		s.r.publish()
		writeJSON(w, 200, "accepted")
		return
	}
	inventory := r.PathValue("op") == "inventory"
	pin := inventory || r.PathValue("op") == "attempt"
	var slot string
	var payload []byte
	if !pin {
		var v any
		slot, v, err = in.value()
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
	// A step's own grant works only during it, everyone else's only between.
	// Anything but the open it is for comes from the agent the step spawned
	// with the same token, whose own grant comes when the step ends.
	opens := role == "deliver" && in.Receipt != nil && in.Receipt.Kind == "open"
	if busy && !opens {
		httpError(w, 503, errors.New("step in progress"))
		return
	}
	if h == "" || !cur.allows(h, role, in.Answer) || role == "deliver" && !busy {
		httpError(w, 409, conflict)
		return
	}
	attempt := cur.attempt()
	if inventory {
		if role != "builder" {
			httpError(w, 409, conflict)
			return
		}
		var view struct {
			PRs []json.RawMessage `json:"prs"`
		}
		if err = json.Unmarshal(state, &view); err != nil {
			storeError(w, err)
			return
		}
		receipts, _, err := readReceipts(ctx, tx, ws, cur.ReceiptSeq, true)
		if err != nil {
			storeError(w, err)
			return
		}
		raw, _ := json.Marshal(map[string]any{"prs": append([]json.RawMessage{}, view.PRs...), "attempt": attempt, "receipts": receipts})
		writeJSON(w, 200, string(raw))
		return
	}
	if pin {
		writeJSON(w, 200, attempt)
		return
	}
	if in.Attempt != attempt || (slot == "report") != (role == "report") {
		httpError(w, 409, conflict)
		return
	}
	if in.Finish {
		f := &finishSnapshot{Evidence: in.Evidence}
		if err := checkFinish(ctx, tx, ws, cur, f); err != nil {
			storeError(w, err)
			return
		}
		if f.Problem != "" {
			httpError(w, 409, errors.New(f.Problem))
			return
		}
		if f.Terminal != "" {
			httpError(w, 409, conflict)
			return
		}
	} else if role == "builder" {
		var finishing bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM submissions WHERE ws=? AND slot IN ('finish','handoff') AND handle=? AND attempt=?)`, ws, h, attempt).Scan(&finishing)
		if err != nil {
			storeError(w, err)
			return
		}
		if finishing {
			httpError(w, 409, errors.New("already submitted, or finishing with results"))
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
	if in.Receipt != nil {
		info["operation"] = in.Receipt.Kind
		info["rejected"] = in.Receipt.Rejected
		confirmed := func(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }
		info["confirmed"] = confirmed(in.Receipt.Observed) || confirmed(in.Receipt.Push)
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
