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
	"strconv"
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
CREATE INDEX IF NOT EXISTS submission_slots ON submissions(ws,slot,seq);`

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

type deliveryOp struct {
	Op     string  `json:"op"`
	PR     string  `json:"pr,omitempty"`
	Branch string  `json:"branch,omitempty"`
	Base   *string `json:"base,omitempty"`
	From   *string `json:"from,omitempty"`
	Title  *string `json:"title,omitempty"`
	Body   *string `json:"body,omitempty"`
	Rebase *bool   `json:"rebase,omitempty"`
	Reason string  `json:"reason,omitempty"`
	Images string  `json:"images,omitempty"`
}

type deliverySnapshot struct {
	Finish     *finishSnapshot   `json:"finish,omitempty"`
	Plan       json.RawMessage   `json:"plan,omitempty"`
	Ops        []deliveryOp      `json:"ops"`
	Answers    []json.RawMessage `json:"answers"`
	Submitted  bool              `json:"submitted"`
	Submission string            `json:"submission,omitempty"`
	HTML       string            `json:"html,omitempty"` // for already-held factories
}

// Plans, patch ops for the current build round, and dispositions carry
// forward across builder replacements. Reports belong only to the reporter
// for the delivery being observed.
func (s *Store) delivery(ctx context.Context, ws string, state State, private bool) (deliverySnapshot, error) {
	out := deliverySnapshot{Ops: []deliveryOp{}, Answers: []json.RawMessage{}}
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
	buildPrefix := fmt.Sprintf("op:%d:", cur.Round.Build)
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
		case slot == "plan":
			// A rejected revision is still journaled for exact replay. Leave
			// the factory's settled plan in force until the next submission.
			if nonce != cur.RejectedPlan {
				out.Plan = payload
			}
		case strings.HasPrefix(slot, "op:"):
			if strings.HasPrefix(slot, buildPrefix) {
				var op deliveryOp
				if err := json.Unmarshal(payload, &op); err != nil {
					return out, err
				}
				if op.Op == "close" && !cur.keepsClose(attempt) {
					continue
				}
				out.Ops = append(out.Ops, op)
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
	return json.Marshal(fields)
}

// Only a numbered PR on this branch can retire a plan entry. A branch
// may have several PRs across steers: only the last one counts. Never
// exempt the tip (including a single-PR plan) from pushed-head checks.
func latestPull(prs []trackedPull, branch string) *trackedPull {
	for i := len(prs) - 1; i >= 0; i-- {
		p := &prs[i]
		if p.Branch == branch && p.Number != nil && *p.Number > 0 {
			return p
		}
	}
	return nil
}

type planHeads struct {
	ByBuilder bool
	Layers    []struct{ Branch, Head string }
}

func (plan planHeads) mergedPrefix(prs []trackedPull) int {
	n := 0
	for n < len(plan.Layers)-1 {
		p := latestPull(prs, plan.Layers[n].Branch)
		if p == nil || p.State != "MERGED" {
			break
		}
		n++
	}
	return n
}

// A continuation can omit the merged prefix and optionally append new layers,
// without dropping/replacing surviving PRs or reusing merged branch names.
// Check after replay detection: an acknowledged submission remains valid
// across subsequent merges.
func (cur deliveryState) acceptsPlan(layers []proposedLayer) bool {
	prior := cur.Plan.Layers
	n := cur.Plan.mergedPrefix(cur.PRs)
	// Once the entire stack merges, a steer can start over. Don't let
	// a new layer inherit retirement merely by reusing a branch name.
	// An unchanged single-PR plan still checks and reviews its tip.
	complete := false
	if n > 0 && n == len(prior)-1 {
		p := latestPull(cur.PRs, prior[n].Branch)
		complete = p != nil && p.State == "MERGED"
	}
	if n == 0 || complete {
		if layers[0].Layer != 1 {
			return false
		}
		if len(layers) == 1 && len(prior) == 1 && layers[0].Branch == prior[0].Branch {
			return true
		}
		for _, l := range layers {
			if p := latestPull(cur.PRs, l.Branch); p != nil && p.State == "MERGED" {
				return false
			}
		}
		return true
	}
	firstLayer := layers[0].Layer
	for omitted := 0; omitted <= n; omitted++ {
		if firstLayer != 1 && firstLayer != omitted+1 {
			continue
		}
		suffix := prior[omitted:]
		if len(layers) < len(suffix) || omitted+len(layers) > 8 {
			continue
		}
		match := true
		for i := range suffix {
			if suffix[i].Branch != layers[i].Branch {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		for _, l := range layers[len(suffix):] {
			if p := latestPull(cur.PRs, l.Branch); p != nil && p.State == "MERGED" {
				return false
			}
		}
		return true
	}
	return false
}

type deliveryState struct {
	Agents []StateAgent
	Round  struct {
		Build, Gate, RepairGate, Assignment int
		CloseFloor                          *int
	}
	Plan           planHeads
	RejectedPlan   string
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
	Token       string          `json:"token"`
	Attempt     string          `json:"attempt"`
	Nonce       string          `json:"nonce"`
	Layers      []proposedLayer `json:"layers"`
	Op          *deliveryOp     `json:"op"`
	Answer      *disposition    `json:"answer"`
	Finish      bool            `json:"finish,omitempty"`
	HTML        string          `json:"html"`
	Description string          `json:"description,omitempty"`
	Evidence    []string        `json:"evidence,omitempty"`
}

var (
	validNonce    = regexp.MustCompile(`^[a-zA-Z0-9_-]{20,128}$`)
	planBranch    = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	markdownImage = regexp.MustCompile(`!\[[^\]]*\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	externalImage = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*:|/|#)`)
	fixSHA        = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	unsafeReport  = regexp.MustCompile(`(?i)<script|<link\b|<iframe\b|<meta\b[^>]*http-equiv|@import|\bsrc\s*=\s*["']?(https?:|//)|url\(\s*["']?(https?:|//)|<[^>]*\bhref\s*=\s*["']?[^"'\s#]`)
	prURLRE       = regexp.MustCompile(`^https?://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)/?$`)
	prRefRE       = regexp.MustCompile(`^(?:pr:)?(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))?#([1-9][0-9]*)$`)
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

func checkBodyImages(body string) (bool, error) {
	seen := map[string]bool{}
	for _, m := range markdownImage.FindAllStringSubmatch(body, -1) {
		if externalImage.MatchString(m[1]) {
			continue
		}
		seen[m[1]] = true
		if _, err := checkAttachmentPath(m[1]); err != nil || len(seen) > 20 {
			return false, errors.New("invalid attachment in body")
		}
	}
	return len(seen) > 0, nil
}

func buildOfAttempt(attempt string) (int, bool) {
	first, _, ok := strings.Cut(attempt, ":")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(first)
	return n, err == nil && n >= 0
}

func parsePRSelectorNumber(sel string) (repo string, num int, ok bool) {
	sel = strings.TrimSpace(sel)
	if m := prURLRE.FindStringSubmatch(sel); m != nil {
		n, err := strconv.Atoi(m[2])
		return m[1], n, err == nil && n > 0
	}
	if m := prRefRE.FindStringSubmatch(sel); m != nil {
		n, err := strconv.Atoi(m[2])
		return m[1], n, err == nil && n > 0
	}
	return "", 0, false
}

// resolveActivePR matches a PR selector (URL, pid, #N, owner/repo#N, or branch)
// against active open tracked PRs and pending new draft branches.
func resolveActivePR(prs []trackedPull, pendingOpens map[string]bool, selector string) (*trackedPull, string) {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return nil, ""
	}
	trimmedURL := strings.TrimSuffix(sel, "/")
	wantRepo, wantNum, hasNum := parsePRSelectorNumber(sel)
	for i := len(prs) - 1; i >= 0; i-- {
		p := &prs[i]
		if p.Number == nil || *p.Number <= 0 || p.Retired {
			continue
		}
		st := strings.ToUpper(p.State)
		if st != "" && st != "OPEN" {
			continue
		}
		if p.ID != "" && p.ID == sel {
			return p, ""
		}
		if p.URL != "" && strings.TrimSuffix(p.URL, "/") == trimmedURL {
			return p, ""
		}
		if hasNum && *p.Number == wantNum && (wantRepo == "" || strings.EqualFold(repoName(p.Repo), wantRepo)) {
			return p, ""
		}
	}
	for i := len(prs) - 1; i >= 0; i-- {
		p := &prs[i]
		if p.Number == nil || *p.Number <= 0 || p.Retired {
			continue
		}
		st := strings.ToUpper(p.State)
		if st != "" && st != "OPEN" {
			continue
		}
		if p.Branch == sel {
			return p, ""
		}
	}
	branch := strings.TrimPrefix(sel, "new:")
	if pendingOpens[branch] {
		return nil, branch
	}
	return nil, ""
}

func (cur deliveryState) pendingOpens(prior []deliveryOp) map[string]bool {
	opens := map[string]bool{}
	for _, p := range cur.PRs {
		if p.Number == nil && !p.Retired && p.Branch != "" {
			opens[p.Branch] = true
		}
	}
	for _, op := range prior {
		switch op.Op {
		case "open":
			opens[op.Branch] = true
		case "withdraw":
			delete(opens, op.Branch)
		}
	}
	return opens
}

func (cur deliveryState) validateOp(op deliveryOp, prior []deliveryOp) error {
	opens := cur.pendingOpens(prior)
	activeCount := len(opens)
	openByBranch := map[string]*trackedPull{}
	for i := range cur.PRs {
		p := &cur.PRs[i]
		if p.Number != nil && *p.Number > 0 && !p.Retired {
			st := strings.ToUpper(p.State)
			if st == "" || st == "OPEN" {
				openByBranch[p.Branch] = p
			}
		}
	}
	activeCount += len(openByBranch)

	switch op.Op {
	case "open":
		if p := openByBranch[op.Branch]; p != nil {
			return fmt.Errorf("branch %s already has open pull request #%d; use updatePullRequest instead", op.Branch, *p.Number)
		}
		if p := latestPull(cur.PRs, op.Branch); p != nil && strings.EqualFold(p.State, "MERGED") {
			return fmt.Errorf("branch %s already merged; use a fresh branch name", op.Branch)
		}
		if !opens[op.Branch] && activeCount >= 8 {
			return errors.New("at most 8 active pull requests per workstream")
		}
		return nil
	case "withdraw":
		if p := openByBranch[op.Branch]; p != nil {
			return fmt.Errorf("branch %s is already open as #%d; use closePullRequest to close it", op.Branch, *p.Number)
		}
		if !opens[op.Branch] {
			return fmt.Errorf("no pending planned pull request for branch %s", op.Branch)
		}
		return nil
	case "update":
		pr, pending := resolveActivePR(cur.PRs, opens, op.PR)
		if pr == nil && pending == "" {
			return fmt.Errorf("no active tracked pull request matching %q", op.PR)
		}
		targetBranch := pending
		if pr != nil {
			targetBranch = pr.Branch
		}
		if op.Base != nil && *op.Base == targetBranch {
			return fmt.Errorf("cannot retarget %s onto its own branch", targetBranch)
		}
		if op.From != nil {
			if pr == nil {
				return fmt.Errorf("from is only for updating an existing pull request; push directly to %s for a new draft", targetBranch)
			}
			if *op.From == targetBranch {
				return fmt.Errorf("from staging branch must differ from pull request branch %s", targetBranch)
			}
		}
		return nil
	case "close":
		pr, pending := resolveActivePR(cur.PRs, opens, op.PR)
		if pr == nil && pending != "" {
			return fmt.Errorf("%s has not been opened yet; use withdrawPlannedPr instead", pending)
		}
		if pr == nil {
			return fmt.Errorf("no open tracked pull request matching %q", op.PR)
		}
		return nil
	}
	return errors.New("invalid delivery operation")
}

func (in deliveryInput) value(ws, base string) (string, any, error) {
	bad := errors.New("invalid delivery submission")
	if (in.Finish || in.Description != "" || in.Evidence != nil) && (in.Layers != nil || in.Op != nil || in.Answer != nil) {
		return "", nil, bad
	}
	switch {
	case in.Op != nil && in.Layers == nil && in.Answer == nil && in.HTML == "":
		build, ok := buildOfAttempt(in.Attempt)
		if !ok {
			return "", nil, bad
		}
		op := *in.Op
		switch op.Op {
		case "open":
			op.Branch = strings.TrimSpace(op.Branch)
			if op.Base == nil || op.Title == nil || op.Body == nil || op.From != nil || op.Rebase != nil || op.PR != "" || op.Reason != "" {
				return "", nil, bad
			}
			b := strings.TrimSpace(*op.Base)
			t := strings.TrimSpace(*op.Title)
			op.Base, op.Title = &b, &t
			if !validPlanBranch(op.Branch, base) || !validPlanBranch(b, "") || b == op.Branch || t == "" {
				return "", nil, bad
			}
			hasImg, err := checkBodyImages(*op.Body)
			if err != nil {
				return "", nil, bad
			}
			if hasImg {
				op.Images = in.Nonce
			} else {
				op.Images = ""
			}
		case "withdraw":
			op.Branch = strings.TrimSpace(op.Branch)
			if !validPlanBranch(op.Branch, "") || op.Base != nil || op.From != nil || op.Title != nil || op.Body != nil || op.Rebase != nil || op.PR != "" || op.Reason != "" {
				return "", nil, bad
			}
			op.Images = ""
		case "update":
			op.PR = strings.TrimSpace(op.PR)
			if op.PR == "" || op.Branch != "" || op.Reason != "" {
				return "", nil, bad
			}
			if op.From == nil && op.Base == nil && op.Title == nil && op.Body == nil && op.Rebase == nil {
				return "", nil, bad
			}
			if op.From != nil {
				f := strings.TrimSpace(*op.From)
				op.From = &f
				if !validPlanBranch(f, base) {
					return "", nil, bad
				}
			}
			if op.Base != nil {
				b := strings.TrimSpace(*op.Base)
				op.Base = &b
				if !validPlanBranch(b, "") {
					return "", nil, bad
				}
			}
			if op.Title != nil {
				t := strings.TrimSpace(*op.Title)
				op.Title = &t
				if t == "" {
					return "", nil, bad
				}
			}
			if op.Body != nil {
				hasImg, err := checkBodyImages(*op.Body)
				if err != nil {
					return "", nil, bad
				}
				if hasImg {
					op.Images = in.Nonce
				} else {
					op.Images = ""
				}
			} else {
				op.Images = ""
			}
		case "close":
			op.PR = strings.TrimSpace(op.PR)
			op.Reason = strings.TrimSpace(op.Reason)
			if op.PR == "" || op.Reason == "" || op.Branch != "" || op.Base != nil || op.From != nil || op.Title != nil || op.Body != nil || op.Rebase != nil {
				return "", nil, bad
			}
			op.Images = ""
		default:
			return "", nil, bad
		}
		return fmt.Sprintf("op:%d:%s", build, in.Nonce), op, nil
	case in.Layers != nil && in.Op == nil && in.Answer == nil && in.HTML == "":
		if len(in.Layers) == 0 || len(in.Layers) > 8 {
			return "", nil, bad
		}
		first := in.Layers[0].Layer
		if first < 1 || first > 9-len(in.Layers) {
			return "", nil, bad
		}
		seenBranch := map[string]bool{}
		for i, l := range in.Layers {
			if l.Layer != first+i || !validPlanBranch(l.Branch, base) || seenBranch[l.Branch] || strings.TrimSpace(l.Title) == "" {
				return "", nil, bad
			}
			seenBranch[l.Branch] = true
			if _, err := checkBodyImages(l.Body); err != nil {
				return "", nil, bad
			}
		}
		return "plan", map[string]any{"layers": in.Layers, "byBuilder": true, "images": in.Nonce}, nil
	case in.Answer != nil && in.Layers == nil && in.Op == nil && in.HTML == "":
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
	case in.Layers == nil && in.Op == nil && in.Answer == nil:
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

// Within the current build, a steer invalidates earlier closes; Retry
// advances the assignment without moving that floor.
func (cur deliveryState) keepsClose(attempt string) bool {
	if cur.Round.CloseFloor == nil {
		// Already-held factories don't distinguish steers from retries.
		return attempt == cur.attempt()
	}
	parts := strings.Split(attempt, ":")
	if len(parts) == 2 { // assignment zero has no suffix
		return *cur.Round.CloseFloor == 0
	}
	if len(parts) != 3 {
		return false
	}
	assignment, err := strconv.Atoi(parts[2])
	return err == nil && assignment >= *cur.Round.CloseFloor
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

func readBuildOps(ctx context.Context, tx *sql.Tx, ws string, build int) ([]deliveryOp, error) {
	prefix := fmt.Sprintf("op:%d:%%", build)
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM submissions WHERE ws=? AND slot LIKE ? ORDER BY seq`, ws, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ops []deliveryOp
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var op deliveryOp
		if err := json.Unmarshal(raw, &op); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, rows.Err()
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
	var normalizedOp *deliveryOp
	if !pin {
		base := cur.Workstream.Base
		if base == "" {
			base = "main"
		}
		var v any
		slot, v, err = in.value(ws, base)
		if err != nil || !validNonce.MatchString(in.Nonce) {
			httpError(w, 400, errors.New("invalid delivery submission"))
			return
		}
		if op, ok := v.(deliveryOp); ok {
			normalizedOp = &op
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
	if slot == "plan" && !cur.acceptsPlan(in.Layers) {
		httpError(w, 400, errors.New("start a new plan at 1 with fresh names, or retain the surviving branches of the existing stack in order (optionally appending new layers)"))
		return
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
	if normalizedOp != nil {
		priorOps, err := readBuildOps(ctx, tx, ws, cur.Round.Build)
		if err != nil {
			storeError(w, err)
			return
		}
		if err := cur.validateOp(*normalizedOp, priorOps); err != nil {
			httpError(w, 400, err)
			return
		}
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
	} else if slot == "plan" || normalizedOp != nil {
		var finishing bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM submissions WHERE ws=? AND slot='finish' AND handle=? AND attempt=?)`, ws, h, attempt).Scan(&finishing)
		if err != nil {
			storeError(w, err)
			return
		}
		if finishing {
			httpError(w, 409, errors.New("already finishing with results"))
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
	if normalizedOp != nil {
		kind = normalizedOp.Op
		if normalizedOp.Branch != "" {
			info["branch"] = normalizedOp.Branch
		}
		if normalizedOp.PR != "" {
			info["pr"] = normalizedOp.PR
		}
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
