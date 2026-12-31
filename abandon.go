package fab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

var (
	errAbandoned      = errors.New("this workstream was abandoned and cannot be restarted")
	errPreviewAbandon = errors.New("review Abandon on the workstream first: the preview is missing or has changed")
)

// The old answer endpoint (including option letters and annotations) must
// not offer a back door around review of a stack or blocking questions.
func abandons(q Question, answer string) bool {
	first, _, _ := strings.Cut(strings.TrimSpace(answer), "\n")
	a := strings.TrimSpace(first)
	switch q.Kind {
	case "dispatch-lost", "changed":
		// Require the explicit option, but allow a note on the next line.
		return a == "Abandon"
	case "failed":
		return strings.EqualFold(a, "b") || strings.EqualFold(a, "Abandon")
	case "pr-closed", "gate-cap", "unlinked":
		if strings.EqualFold(a, "Abandon") || strings.EqualFold(a, "Stop") {
			return true
		}
		for i, opt := range q.Options {
			if strings.EqualFold(a, string(rune('A'+i))) {
				return opt == "Abandon" || opt == "Stop"
			}
		}
	}
	return false
}

func blockingIndex(ctx context.Context, tx *sql.Tx, wss []Workstream) (*NoteIndex, error) {
	// Read only the fields needed for ownership and blocking, inside the
	// caller's transaction (including explicit dependencies outside ws).
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,status,blocking,blocked_by FROM notes WHERE kind IN ('TASK','QUESTION')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var notes []Note
	for rows.Next() {
		var n Note
		var deps []byte
		if err := rows.Scan(&n.ID, &n.Kind, &n.Status, &n.Blocking, &deps); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(deps, &n.BlockedBy); err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return BuildNoteIndex(notes, wss, nil), nil
}

type abandonPreview struct {
	Shared        []string     `json:"shared"`
	Token         string       `json:"token"`
	Pulls         []DeletePull `json:"pulls"`
	Questions     []string     `json:"questions"`
	unresolved    []string
	allowed       map[string]bool
	headRepos     map[string]string
	forkHeadRepos []string
}

// Limit retirement to questions belonging directly to this TASK. In
// particular, neither child TASKs nor explicit dependencies are ours.
func abandonQuestions(ctx context.Context, tx *sql.Tx, ws string, shared *[]string) ([]Note, error) {
	x, err := blockingIndex(ctx, tx, nil)
	if err != nil {
		return nil, err
	}
	owned := map[string]bool{}
	var ids []string
	for id, n := range x.Notes {
		if n.NeedsAnswer() {
			if task, ok := x.EnclosingTask(id); ok && task.ID == ws {
				owned[id] = true
				ids = append(ids, id)
			}
		}
	}
	// A chain of obsolete questions should retire together. Seed only
	// from surviving dependents and keep their full prerequisite chains.
	keep := map[string]bool{}
	var preserve func(string)
	preserve = func(id string) {
		if !owned[id] || keep[id] {
			return
		}
		keep[id] = true
		for _, prerequisite := range x.Blockers(id) {
			preserve(prerequisite)
		}
	}
	for _, id := range ids {
		for _, other := range x.Blocks(id) {
			if other != ws && !owned[other] {
				preserve(id)
			}
		}
	}
	slices.Sort(ids)
	*shared = []string{}
	var notes []Note
	for _, id := range ids {
		if keep[id] {
			dependents := slices.DeleteFunc(slices.Clone(x.Blocks(id)), func(other string) bool {
				return other == ws || owned[other] && !keep[other]
			})
			*shared = append(*shared, id+" → "+strings.Join(dependents, ", "))
			continue
		}
		n, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, id))
		if err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	return notes, nil
}

// Share one branch listing between numbered receipts, placeholders and
// unresolved creates in a single check. Never reuse it across a close.
type deliveryLookup func(headRepo, branch string) ([]DeletePull, error)

func (r *Runner) deliveryLookup(ctx context.Context, w Workstream) deliveryLookup {
	seen := make(map[string][]DeletePull)
	return func(headRepo, branch string) ([]DeletePull, error) {
		forge, err := r.forge(deliveryRepo(w.Repo))
		if err != nil {
			return nil, fmt.Errorf("cannot verify delivery PRs: %w", err)
		}
		key := repoName(headRepo) + ":" + branch
		if prs, ok := seen[key]; ok {
			return prs, nil
		}
		prs, err := previewPulls(ctx, forge, w.ID, deliveryRepo(w.Repo), headRepo, branch)
		if err == nil {
			seen[key] = prs
		}
		return prs, err
	}
}

// Unlike deletion we never enumerate a branch prefix. Require both a
// numbered delivery record and our own layer in the target repository;
// then match that exact PR, not another PR with the same head name.
func (lookup deliveryLookup) numbered(pr DeletePull) (DeletePull, error) {
	prs, err := lookup(pr.HeadRepo, pr.Branch)
	if err != nil {
		return pr, err
	}
	for _, live := range prs {
		if live.Number == pr.Number && (live.State == "OPEN" || live.State == "CLOSED" || live.State == "MERGED") {
			return live, nil
		}
	}
	return pr, fmt.Errorf("cannot verify %s#%d on %s", pr.Repo, pr.Number, pr.Branch)
}

// Older receipts may omit the layer. The numbered first segment,
// not the basename, distinguishes a delivery branch from a child scope.
func deliveryLayer(ws, branch string) bool {
	for i := 1; i <= 8; i++ {
		if deliveryBranch(ws, branch, i) {
			return true
		}
	}
	return false
}

// Match the factory's repoSlug, even for a padded API submission.
func deliveryRepo(repo string) string { return repoName(strings.TrimSpace(repo)) }

// Old holders did not persist unresolved creates. A later tick can write
// an empty list, and a steer can even remove the original placeholders.
// Recover candidate branches from accepted delivery failures, never close
// authority: only the current ledger's numbered receipts can grant that.
func legacyDeliveryPulls(ctx context.Context, tx *sql.Tx, ws string) ([]trackedPull, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT json_extract(result,'$.state.prs') FROM steps
		WHERE ws=? AND error='' AND json_valid(result)
		AND json_extract(result,'$.state.workstream.phase')='failed'
		AND json_extract(result,'$.state.failure.phase')='deliver'
		AND json_extract(result,'$.state.unresolvedOpens') IS NULL
		AND json_type(result,'$.state.prs')='array'`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pulls []trackedPull
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var prs []trackedPull
		if err := json.Unmarshal(raw, &prs); err != nil {
			return nil, err
		}
		pulls = append(pulls, prs...)
	}
	return pulls, rows.Err()
}

func (r *Runner) planAbandon(ctx context.Context, w Workstream, state State) (abandonPreview, error) {
	p := abandonPreview{Pulls: []DeletePull{}, Questions: []string{}}
	var st struct {
		PRs             []trackedPull  `json:"prs"`
		UnresolvedOpens []string       `json:"unresolvedOpens"`
		Questions       []QuestionSpec `json:"questions"`
	}
	if err := json.Unmarshal(state, &st); err != nil {
		return p, err
	}
	cap := slices.ContainsFunc(st.Questions, func(q QuestionSpec) bool { return q.Kind == "gate-cap" })
	if w.Phase != "deliver" && w.Phase != "failed" && !(w.Phase == "build" && len(w.WaitingOn) > 0) && !(w.Phase == "gate" && cap) {
		return p, fmt.Errorf("cannot abandon during %s", w.Phase)
	}
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	qs, err := abandonQuestions(ctx, tx, w.ID, &p.Shared)
	if err != nil {
		tx.Rollback()
		return p, err
	}
	legacy, err := legacyDeliveryPulls(ctx, tx, w.ID)
	tx.Rollback()
	if err != nil {
		return p, err
	}
	for _, q := range qs {
		p.Questions = append(p.Questions, q.ID)
	}
	repo := deliveryRepo(w.Repo)
	lookup := r.deliveryLookup(ctx, w)
	if st.UnresolvedOpens == nil && w.Phase == "failed" {
		legacy = append(legacy, st.PRs...)
	}
	inScope := func(t trackedPull) bool {
		return !t.Retired && t.isOwned(w.ID) && t.isCreatedBranch(w.ID) && (t.Repo == "" || strings.EqualFold(deliveryRepo(t.Repo), repo))
	}
	p.allowed = map[string]bool{}
	p.headRepos = map[string]string{}
	excluded := map[string]bool{}
	for _, t := range st.PRs {
		if hr := deliveryRepo(t.HeadRepo); hr != "" && !strings.EqualFold(hr, repo) && !slices.Contains(p.forkHeadRepos, hr) {
			p.forkHeadRepos = append(p.forkHeadRepos, hr)
		}
		if inScope(t) {
			p.allowed[t.Branch] = true
			if hr := deliveryRepo(t.HeadRepo); hr != "" && !strings.EqualFold(hr, repo) {
				p.headRepos[t.Branch] = hr
			}
		} else if t.Ownership != "" || t.CreatedBranch != nil {
			excluded[t.Branch] = true
		}
	}
	for _, b := range st.UnresolvedOpens {
		if !excluded[b] {
			if validPlanBranch(b, "") {
				p.allowed[b] = true
			}
			p.unresolved = append(p.unresolved, b)
		}
	}
	for _, t := range st.PRs {
		if !inScope(t) {
			continue
		}
		if t.Number == nil {
			p.unresolved = append(p.unresolved, t.Branch)
			continue
		}
		dp := DeletePull{WS: w.ID, Repo: repo, Number: *t.Number, Branch: t.Branch}
		if hr := deliveryRepo(t.HeadRepo); hr != "" && !strings.EqualFold(hr, repo) {
			dp.HeadRepo = hr
		}
		pr, err := lookup.numbered(dp)
		if err != nil {
			return p, err
		}
		p.Pulls = append(p.Pulls, pr)
	}
	for _, t := range legacy {
		if !inScope(t) || excluded[t.Branch] {
			continue
		}
		// A held factory could discover a merge and create a replacement
		// before failing to read it, leaving even the merge unrecorded.
		if t.Number == nil || t.State == "CLOSED" || t.State == "MERGED" || !slices.ContainsFunc(p.Pulls, func(pr DeletePull) bool {
			return pr.Branch == t.Branch && pr.Number == *t.Number && pr.State == "OPEN"
		}) {
			p.allowed[t.Branch] = true
			if hr := deliveryRepo(t.HeadRepo); hr != "" && !strings.EqualFold(hr, repo) {
				p.headRepos[t.Branch] = hr
			}
			p.unresolved = append(p.unresolved, t.Branch)
		}
	}
	slices.Sort(p.unresolved)
	p.unresolved = slices.Compact(p.unresolved)
	if err := lookup.checkUnresolved(w, p); err != nil {
		return p, err
	}
	p.Token = abandonToken(w, state, p, qs)
	return p, nil
}

// A branch alone never authorizes a close. Refuse an unaccounted-for
// draft even if the branch already has a receipt for an earlier PR.
func (lookup deliveryLookup) checkUnresolved(w Workstream, p abandonPreview) error {
	repo := deliveryRepo(w.Repo)
	for _, branch := range p.unresolved {
		if !p.allowed[branch] && !deliveryLayer(w.ID, branch) && !ownBranch(w.ID, branch) {
			return fmt.Errorf("cannot verify unresolved delivery branch %s", branch)
		}
		checkHeadRepos := []string{p.headRepos[branch]}
		if p.headRepos[branch] == "" && len(p.forkHeadRepos) > 0 {
			checkHeadRepos = append(checkHeadRepos, p.forkHeadRepos...)
		}
		for _, hr := range checkHeadRepos {
			matches, err := lookup(hr, branch)
			if err != nil {
				return err
			}
			for _, match := range matches {
				if match.State == "CLOSED" || match.State == "MERGED" || slices.Contains(p.Pulls, match) {
					continue
				}
				return fmt.Errorf("cannot confirm ownership of %s#%d on %s; check it on %s before abandoning", repo, match.Number, branch, forgeOf(repo).Name())
			}
		}
	}
	return nil
}

func abandonToken(w Workstream, state State, p abandonPreview, qs []Note) string {
	data, _ := json.Marshal([]any{"abandon", w.ID, w.CreatedAt, state, p.Pulls, p.Shared, qs})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Synchronous and exclusive like upgrade. Never enqueue an unverified
// abandon for replay after a crash. Preview again after partial success:
// only drafts still open will require confirmation and a close call.
func (r *Runner) abandon(ctx context.Context, ws string, o abandonOptions) (err error) {
	r.deleteMu.RLock()
	defer r.deleteMu.RUnlock()
	use := r.sessionLock(ws)
	// A previous attempt may still be releasing its housekeeping session.
	for deadline := time.Now().Add(time.Second); !use.TryLock(); {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return errors.New("workstream busy; try again when idle")
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer use.Unlock()
	w, raw, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return err
	}
	if w.Phase == "abandoned" {
		return errAbandoned
	}
	if pending, err := r.Store.PendingEvents(ctx, ws); err != nil {
		return err
	} else if len(pending) != 0 {
		return errors.New("pending event; try again when idle")
	}
	if prompts, err := r.Store.Prompts(ctx, PromptQuery{WS: ws, Pending: true}); err != nil {
		return err
	} else if len(prompts) != 0 {
		return errors.New("resolve pending prompts first")
	}
	state := State(raw)
	// Direct messages can restart a settled builder without changing
	// waitingOn. Hold the session lock from this live check through commit.
	if r.SessionHeld(ctx, ws) {
		var ended map[string]bool
		if hs, ok := r.Sessions.(heldSessioner); ok {
			if _, info, held := hs.HeldSession(ws); held && info.Name == ws {
				ended, err = r.endedTraces(ctx, ws, info)
				if err != nil {
					return err
				}
			}
		}
		for _, agent := range state.Agents() {
			if agent.Role != "builder" {
				continue
			}
			// Upgrading a session retains the old handle for history, not
			// a live agent in the replacement holder. Unknown is not released.
			row, err := r.Store.Agent(ctx, agent.Handle)
			if err != nil {
				return fmt.Errorf("cannot verify builder record: %w", err)
			}
			if row.State == "RELEASED" || (!row.Waiting && ended[row.TraceID]) {
				continue
			}
			live, err := r.Agents.State(ctx, agent.Handle)
			if err != nil {
				return fmt.Errorf("cannot check builder: %w", err)
			}
			if live != "IDLE" && live != "STOPPED" && !(w.Phase == "failed" && live == "FAILED") {
				return fmt.Errorf("builder is %s; wait for an empty mailbox and idle builder before abandoning", live)
			}
		}
	}
	p, err := r.planAbandon(ctx, w, state)
	if err != nil {
		return err
	}
	if p.Token != o.Token || o.DeleteBranches {
		return errPreviewAbandon
	}
	if o.Question != "" {
		qs, err := r.Store.Questions(ctx, ws, true)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(qs, func(q Question) bool {
			return q.Key == o.Question && (o.Expected == nil || q.Instance == *o.Expected) && abandons(q, o.Answer)
		}) {
			return errPreviewAbandon
		}
	} else if o.Answer != "" {
		return errPreviewAbandon
	}
	for _, pr := range p.Pulls {
		if pr.State == "OPEN" && !pr.Closable {
			return fmt.Errorf("%s#%d is open; close it before abandoning", pr.Repo, pr.Number)
		}
	}
	r.sessionUsed(ws)
	defer r.Kick(ws) // release idle sessions, including after a failed close
	ctx = WithHousekeeping(ctx)
	session := ws
	m, err := r.Factory.Machine(ctx, session)
	if err != nil {
		return err
	}
	if !m.Allows(w.Phase, "abandoned") {
		// A held session can predate this edge, and parked builds cannot
		// upgrade. Ask the installed rules in isolation without replacing
		// the builder. Numeric branch segments are reserved from WS paths.
		if r.Sessions == nil {
			return errors.New("factory does not support abandonment")
		}
		session = "0-abandon/" + ws
		defer r.Sessions.Release(session)
		m, err = r.Factory.Machine(ctx, session)
		if err != nil {
			return err
		}
		if !m.Allows(w.Phase, "abandoned") {
			return errors.New("upgrade the installed factory before abandoning")
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	var closed []int
	defer func() {
		if err != nil && len(closed) > 0 {
			err = fmt.Errorf("closed %s; not abandoned: %w. Preview again to retry", joinNumbers(closed), err)
		}
	}()
	// Recheck just before each close, including later layers of a stack.
	for _, pr := range p.Pulls {
		if !o.CloseDraftPRs || !pr.Closable {
			continue
		}
		live, err := r.deliveryLookup(ctx, w).numbered(pr)
		if err != nil {
			return err
		}
		if live != pr {
			return errPreviewAbandon
		}
		if err := r.closeDraft(ctx, live); err != nil {
			return fmt.Errorf("closing #%d: %w", pr.Number, err)
		}
		closed = append(closed, pr.Number)
	}
	retired := slices.Clone(p.Pulls)
	after := r.deliveryLookup(ctx, w)
	for i, pr := range retired {
		live, err := after.numbered(pr)
		if err != nil {
			return err
		}
		// Without cleanup, only the exact drafts reviewed may remain open.
		if !o.CloseDraftPRs && live != pr {
			return errPreviewAbandon
		}
		if o.CloseDraftPRs && live.State == "OPEN" {
			return fmt.Errorf("#%d is still open", pr.Number)
		}
		retired[i] = live
	}
	final := p
	final.Pulls = retired
	if err := after.checkUnresolved(w, final); err != nil {
		return err
	}
	body := map[string]any{"kind": "abandon", "retired": retired}
	if o.Question != "" {
		body["question"], body["answer"] = o.Question, o.Answer
	}
	event, _ := json.Marshal(body)
	result, err := r.Factory.Step(ctx, session, state, event)
	if err != nil {
		return err
	}
	var res StepResult
	if err := json.Unmarshal(result, &res); err != nil {
		return err
	}
	if err := Validate(state, res, m); err != nil {
		return err
	}
	if res.State.Phase() != "abandoned" || res.Again || len(res.Waits)+len(res.Sends)+len(res.State.QuestionIDs()) != 0 {
		return errors.New("factory did not retire this workstream")
	}
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events e WHERE ws=? AND NOT EXISTS (SELECT 1 FROM steps s WHERE s.event_seq=e.seq))`, ws).Scan(&busy); err != nil {
		return err
	}
	qs, err := abandonQuestions(ctx, tx, ws, &p.Shared)
	if err != nil {
		return err
	}
	if busy || abandonToken(w, state, p, qs) != p.Token {
		return errPreviewAbandon
	}
	for _, q := range qs {
		q.Status = "DROPPED"
		if _, err := putNote(ctx, tx, q, "note.recorded"); err != nil {
			return err
		}
	}
	var ev Event
	if o.Question == "" {
		ev, err = appendEvent(ctx, tx, ws, body)
	} else {
		_, ev, err = answerQuestion(ctx, tx, ws, o.Question, o.Answer, o.Expected, body)
	}
	if err != nil {
		return err
	}
	if err := r.Store.applyStep(ctx, tx, ev, result, res, nil); err != nil {
		return err
	}
	r.unwatch(ws, nil)
	r.publish()
	return nil
}

type abandonOptions struct {
	DeleteOptions
	Expected *int64 `json:"expected"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

func (s *server) abandon(w http.ResponseWriter, req *http.Request) {
	ctx, ws := req.Context(), req.PathValue("ws")
	if req.Method == http.MethodPost {
		var o abandonOptions
		if !readBody(w, req, &o) {
			return
		}
		if err := s.r.abandon(ctx, ws, o); err != nil {
			httpError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"abandoned": true})
		return
	}
	stream, raw, err := s.st.Workstream(ctx, ws)
	if err != nil {
		storeError(w, err)
		return
	}
	p, err := s.r.planAbandon(ctx, stream, State(raw))
	if err != nil {
		httpError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
