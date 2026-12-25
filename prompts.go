package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

// The runner's side of the prompt queue (promptqueue.go): for each held
// workstream session it follows the session's queue, records the prompts
// in the ledger (and the feed, for the UI), answers what it may answer
// itself (autoAnswer), and forwards your answers to the engine.
//
// Following a queue: subscribe to its events, then list what is pending,
// which is the truth as of the subscription: prompts recorded as pending
// that it lacks went while fab wasn't looking. Then every event. On a
// broken stream, the same again, with backoff. Holders outlive fab, and so
// do their queues: a restarted fab picks them up where they are.

// PromptAnswerer answers a workstream's queued prompts. The default is the
// workstream's held engine session; the demo has its own.
type PromptAnswerer interface {
	AnswerPrompt(ctx context.Context, ws, id string, a PromptAnswer) error
}

// PromptQueueStatus is how fab follows a held session's prompt queue.
type PromptQueueStatus struct {
	WS string `json:"ws"`
	// State is "queued" (followed: its prompts come to fab), "connecting",
	// "reconnecting", or "unavailable" (not queued: Detail says why).
	State  string    `json:"state"`
	Detail string    `json:"detail,omitempty"`
	Since  time.Time `json:"since"`
}

// ErrPromptResolved is an answer to a prompt that is no longer pending:
// answered, canceled, or gone with its session.
var ErrPromptResolved = errors.New("the prompt is no longer pending")

// errSessionGone is a prompt whose session is not held any more.
var errSessionGone = errors.New("its session is not held any more")

// promptWatch follows one held session's queue.
type promptWatch struct {
	client *Client
	cancel context.CancelFunc
}

// inflight is an answer fab is sending: the queue's "removed" event for it
// is the answer's to record.
type inflight struct {
	removed string // the reason a removed event gave meanwhile
}

type promptState struct {
	mu        sync.Mutex
	watches   map[string]*promptWatch
	status    map[string]PromptQueueStatus
	answering map[string]*inflight // ws + "\x00" + id
}

func promptKey(ws, id string) string { return ws + "\x00" + id }

// SetPromptQueueStatus records how ws's prompt queue is followed.
func (r *Runner) SetPromptQueueStatus(ws, state, detail string) {
	r.prompts.mu.Lock()
	if r.prompts.status == nil {
		r.prompts.status = map[string]PromptQueueStatus{}
	}
	cur, ok := r.prompts.status[ws]
	changed := !ok || cur.State != state || cur.Detail != detail
	if changed {
		r.prompts.status[ws] = PromptQueueStatus{WS: ws, State: state, Detail: detail, Since: time.Now().UTC()}
	}
	r.prompts.mu.Unlock()
	if changed {
		r.publish()
	}
}

func (r *Runner) dropPromptQueueStatus(ws string) {
	r.prompts.mu.Lock()
	delete(r.prompts.status, ws)
	r.prompts.mu.Unlock()
}

// PromptQueues is how each held session's prompt queue is followed, by
// workstream.
func (r *Runner) PromptQueues() []PromptQueueStatus {
	r.prompts.mu.Lock()
	defer r.prompts.mu.Unlock()
	out := []PromptQueueStatus{}
	for _, s := range r.prompts.status {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b PromptQueueStatus) int { return strings.Compare(a.WS, b.WS) })
	return out
}

func (r *Runner) promptSyncInterval() time.Duration {
	if r.PromptSyncInterval == 0 {
		return 2 * time.Second
	}
	return r.PromptSyncInterval
}

// followPromptQueues keeps a watcher on every held session's queue until
// r.ctx ends.
func (r *Runner) followPromptQueues(ps heldSessionLister) {
	t := time.NewTicker(r.promptSyncInterval())
	defer t.Stop()
	for {
		r.syncPromptWatches(ps)
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
		}
	}
}

// watchRules answers the prompts already waiting that fab.toml's rules
// answer, whenever it changes (and first thing), until r.ctx ends.
func (r *Runner) watchRules() {
	t := time.NewTicker(r.promptSyncInterval())
	defer t.Stop()
	last := 0
	for {
		if _, gen, _ := r.Rules.read(); gen != last {
			last = gen
			r.applyAutoAnswers(r.ctx, PromptQuery{})
		}
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
		}
	}
}

// syncPromptWatches starts a watcher for each held session that has none
// (or whose session changed), stops those of sessions no longer held, and
// marks their pending prompts gone: a queued prompt does not outlive its
// session.
func (r *Runner) syncPromptWatches(ps heldSessionLister) {
	held := map[string]bool{}
	for _, ref := range ps.HeldSessions() {
		name, c, info := ref.Name, ref.Client, ref.Info
		if name == "control" {
			continue
		}
		held[name] = true
		r.prompts.mu.Lock()
		w := r.prompts.watches[name]
		same := w != nil && w.client.BaseURL == c.BaseURL && w.client.Token == c.Token
		if !same {
			if w != nil {
				w.cancel()
			}
			if r.prompts.watches == nil {
				r.prompts.watches = map[string]*promptWatch{}
			}
			ctx, cancel := context.WithCancel(r.ctx)
			r.prompts.watches[name] = &promptWatch{client: c, cancel: cancel}
			go r.followPromptQueue(ctx, name, c, info)
		}
		r.prompts.mu.Unlock()
	}
	r.prompts.mu.Lock()
	var gone []string
	for name, w := range r.prompts.watches {
		if !held[name] {
			w.cancel()
			delete(r.prompts.watches, name)
			gone = append(gone, name)
		}
	}
	r.prompts.mu.Unlock()
	for _, name := range gone {
		r.dropPromptQueueStatus(name)
	}
	if r.ctx.Err() != nil {
		return
	}
	pending, err := r.Store.PendingPromptWorkstreams(r.ctx)
	if err != nil {
		return
	}
	for _, ws := range pending {
		if !held[ws] {
			r.endPrompts(r.ctx, ws, nil, "its session ended")
		}
	}
	if len(gone) > 0 {
		r.publish()
	}
}

// endPrompts marks ws's pending prompts gone, but those in keep.
func (r *Runner) endPrompts(ctx context.Context, ws string, keep map[string]bool, why string) {
	ps, err := r.Store.Prompts(ctx, PromptQuery{WS: ws, Pending: true})
	if err != nil {
		return
	}
	changed := false
	for _, p := range ps {
		if keep[p.ID] {
			continue
		}
		r.prompts.mu.Lock()
		_, busy := r.prompts.answering[promptKey(ws, p.ID)]
		r.prompts.mu.Unlock()
		if busy {
			continue // its answer records how it went
		}
		if ok, _ := r.Store.ResolvePrompt(ctx, ws, p.ID, "gone", "", "", why); ok {
			changed = true
		}
	}
	if changed {
		r.publish()
	}
}

// followPromptQueue follows ws's queue in c until ctx ends.
func (r *Runner) followPromptQueue(ctx context.Context, ws string, c *Client, info HolderInfo) {
	backoff := time.Second
	state := "connecting"
	for {
		r.SetPromptQueueStatus(ws, state, "")
		var connected time.Time
		err := c.PromptStream(ctx, func() {
			connected = time.Now()
			// A chief's pending card in SQLite is only a tombstone.
			// Even a healthy stream won't re-emit a preexisting card.
			for delay := time.Second; ; delay = min(2*delay, 30*time.Second) {
				lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				ps, err := c.Prompts(lctx)
				cancel()
				if err == nil {
					r.reconcilePrompts(ctx, ws, ps)
					break
				}
				if !strings.HasPrefix(ws, chiefPrefix) {
					log.Printf("%s: prompt queue: list: %v", ws, err)
					break
				}
				r.SetPromptQueueStatus(ws, "reconnecting", "retrying prompt list")
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
			}
			r.SetPromptQueueStatus(ws, "queued", "")
		}, func(name string, data []byte) {
			r.promptEvent(ctx, ws, name, data)
		})
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, ErrNoPromptQueue) || errors.Is(err, ErrPromptQueueRefused) {
			// The session will not grow a queue: it opted in or not as it
			// opened. Say why, and look again now and then (a reopened
			// session is a new watcher).
			detail := err.Error()
			if info.PromptQueue != "" && info.PromptQueue != PromptQueueQueued {
				detail = info.PromptQueue
			} else if errors.Is(err, ErrPromptQueueRefused) && info.PromptQueue == "" {
				detail = "the session was opened without " + PromptQueueFlag + " (held since before fab asked for it): its prompts fail as before, until it is reopened"
			}
			r.SetPromptQueueStatus(ws, "unavailable", detail)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Minute):
			}
			continue
		}
		if !connected.IsZero() && time.Since(connected) > 30*time.Second {
			backoff = time.Second
		}
		log.Printf("%s: prompt queue: %v (reconnecting in %s)", ws, err, backoff)
		state = "reconnecting"
		r.SetPromptQueueStatus(ws, state, err.Error())
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// reconcilePrompts takes ps as what ws's queue holds: each is recorded, and
// any other recorded as pending went while fab wasn't following.
func (r *Runner) reconcilePrompts(ctx context.Context, ws string, ps []Prompt) {
	keep := map[string]bool{}
	for _, p := range ps {
		keep[p.ID] = true
		r.promptAdded(ctx, ws, p)
	}
	r.endPrompts(ctx, ws, keep, "it left the queue while fab wasn't following")
}

func (r *Runner) promptEvent(ctx context.Context, ws, name string, data []byte) {
	switch name {
	case "added":
		var p Prompt
		if err := json.Unmarshal(data, &p); err != nil || p.ID == "" {
			log.Printf("%s: prompt queue: bad added event: %v", ws, err)
			return
		}
		r.promptAdded(ctx, ws, p)
	case "removed":
		var d struct{ ID, Reason string }
		if err := json.Unmarshal(data, &d); err != nil || d.ID == "" {
			log.Printf("%s: prompt queue: bad removed event: %v", ws, err)
			return
		}
		r.promptRemoved(ctx, ws, d.ID, d.Reason)
	}
}

// promptAdded records p, and answers it if fab may (autoAnswer).
func (r *Runner) promptAdded(ctx context.Context, ws string, p Prompt) {
	added, err := r.Store.AddPrompt(ctx, ws, p)
	if err != nil {
		log.Printf("%s: record prompt %s: %v", ws, p.ID, err)
		return
	}
	if !added {
		if strings.HasPrefix(ws, chiefPrefix) {
			r.publish() // the queue restored a pending card after restart
		}
		return
	}
	r.publish()
	if a, why, ok := r.autoAnswer(ctx, ws, p); ok {
		go func() {
			if _, err := r.answerPrompt(ctx, ws, p.ID, a, "fab", why); err != nil {
				log.Printf("%s: auto-answer prompt %s (%s): %v", ws, p.ID, why, err)
			}
		}()
	}
}

func (r *Runner) promptRemoved(ctx context.Context, ws, id, reason string) {
	if reason == "" {
		reason = "canceled"
	}
	r.prompts.mu.Lock()
	if fl := r.prompts.answering[promptKey(ws, id)]; fl != nil {
		fl.removed = reason
		r.prompts.mu.Unlock()
		return // the answer records it
	}
	r.prompts.mu.Unlock()
	why := ""
	if reason == "answered" {
		why = "answered outside fab"
	} else if reason == "canceled" {
		why = "its asker stopped waiting"
	}
	if ok, err := r.Store.ResolvePrompt(ctx, ws, id, reason, "", "", why); err != nil {
		log.Printf("%s: resolve prompt %s: %v", ws, id, err)
	} else if ok {
		r.publish()
	}
}

// autoAnswer is the answer fab gives p itself, if any, and why: for an
// approval a forever grant covers (the engine was told "forever" once, and
// asks again in each new session), "session"; else the answer of the first
// of fab.toml's rules that matches (see rules.go). Never for a string,
// secret or choice prompt: those are agents' questions for the owner.
func (r *Runner) autoAnswer(ctx context.Context, ws string, p Prompt) (PromptAnswer, string, bool) {
	if strings.HasPrefix(ws, chiefPrefix) || (p.Type != "approval" && p.Type != "boolean") {
		return PromptAnswer{}, "", false
	}
	if p.Type == "approval" && p.PersistentKey != "" && p.Approval != nil && slices.Contains(p.Approval.Decisions, "session") {
		g, ok, err := r.Store.Grant(ctx, p.PersistentKey)
		if err == nil && ok && g.Decision == "forever" {
			why := "a forever grant fab remembers"
			if g.WS != "" {
				why += fmt.Sprintf(" (given in %s, %s)", g.WS, g.GrantedAt.Format("2006-01-02"))
			}
			session := "session"
			return PromptAnswer{Approval: &session}, why, true
		}
	}
	rules, _ := r.Rules.Rules() // a broken fab.toml has none: every prompt is a card
	if len(rules) == 0 {
		return PromptAnswer{}, "", false
	}
	vars := ruleVars{WS: ws}
	if w, _, err := r.Store.Workstream(ctx, ws); err == nil {
		vars.Repo = repoName(w.Repo)
	}
	for _, rule := range rules {
		if a, ok := rule.Match(vars, p); ok {
			return a, "rule " + rule.Name, true
		}
	}
	return PromptAnswer{}, "", false
}

// applyAutoAnswers answers the pending prompts fab may answer now (after a
// rule was added, say), in every workstream.
func (r *Runner) applyAutoAnswers(ctx context.Context, q PromptQuery) {
	q.Pending = true
	ps, err := r.Store.Prompts(ctx, q)
	if err != nil {
		return
	}
	for _, p := range ps {
		if a, why, ok := r.autoAnswer(ctx, p.WS, p.Prompt); ok {
			go func() {
				if _, err := r.answerPrompt(ctx, p.WS, p.ID, a, "fab", why); err != nil {
					log.Printf("%s: auto-answer prompt %s (%s): %v", p.WS, p.ID, why, err)
				}
			}()
		}
	}
}

// AlwaysAllowed is what "Always allow this" did, or would do.
type AlwaysAllowed struct {
	Rule   PromptRule   `json:"rule"`
	TOML   string       `json:"toml"`  // the block it appends
	Path   string       `json:"path"`  // to this fab.toml
	Scope  string       `json:"scope"` // how it is scoped (RuleScopes)
	Saved  bool         `json:"saved"` // it is in fab.toml now
	Prompt PromptRecord `json:"prompt"`
}

// AlwaysAllow is "Always allow this" on an approval card: the rule it
// would write to fab.toml (scoped per RuleFor; "" for DefaultRuleScope)
// and the block it would append; with save, it appends it (unless fab.toml
// has the same rule already), answers the prompt "session", and answers
// the pending prompts the rule covers too.
func (r *Runner) AlwaysAllow(ctx context.Context, ws, id, scope string, save bool) (AlwaysAllowed, error) {
	var out AlwaysAllowed
	if strings.HasPrefix(ws, chiefPrefix) {
		return out, fmt.Errorf("%w: chief approvals are for this turn only", ErrBadAnswer)
	}
	rec, err := r.Store.PromptByID(ctx, ws, id)
	if err != nil {
		return out, err
	}
	out.Prompt = rec
	if scope == "" {
		scope = DefaultRuleScope(rec.Prompt)
	}
	out.Scope = scope
	if out.Rule, err = RuleFor(rec.Prompt, scope); err != nil {
		return out, err
	}
	comment := fmt.Sprintf("Added by fab (\"Always allow this\", %s): answered %s prompt %s in workstream %s.",
		time.Now().UTC().Format("2006-01-02 15:04 MST"), rec.Kind, id, ws)
	out.TOML = out.Rule.TOML(comment)
	if r.Rules != nil {
		out.Path = r.Rules.Path
	}
	if !save {
		return out, nil
	}
	if r.Rules == nil {
		return out, errors.New("fab has no fab.toml to write rules to")
	}
	if !rec.Pending() {
		return out, fmt.Errorf("%w: it was %s", ErrPromptResolved, rec.Resolution)
	}
	session := "session"
	// Written once this answer has the prompt: the rules watcher would
	// otherwise answer it by the new rule first, and yours would fail.
	out.Prompt, err = r.answerPromptAfter(context.WithoutCancel(ctx), ws, id, PromptAnswer{Approval: &session}, "you", "and wrote rule "+out.Rule.Name+" to fab.toml", func() error {
		if rules, _ := r.Rules.Rules(); !hasRule(rules, out.Rule) {
			if err := r.Rules.Append(out.Rule, comment); err != nil {
				return err
			}
			log.Printf("%s: wrote rule %q to %s", ws, out.Rule.Name, r.Rules.Path)
		}
		out.Saved = true
		return nil
	})
	if !out.Saved {
		return out, err
	}
	if err != nil {
		err = fmt.Errorf("wrote rule %s to %s, but answering this prompt: %w", out.Rule.Name, r.Rules.Path, err)
	}
	r.applyAutoAnswers(context.WithoutCancel(r.ctxOr(ctx)), PromptQuery{})
	return out, err
}

// ctxOr is the runner's context once it started, else ctx.
func (r *Runner) ctxOr(ctx context.Context) context.Context {
	if r.ctx != nil {
		return r.ctx
	}
	return ctx
}

// AnswerPrompt is your answer to ws's prompt id: sent to the engine and
// recorded. A "forever" approval is remembered by fab under the prompt's
// persistent key, and answers the prompts it covers from then on.
func (r *Runner) AnswerPrompt(ctx context.Context, ws, id string, a PromptAnswer) (PromptRecord, error) {
	// Once sent, it is recorded, even if you stop waiting.
	return r.answerPrompt(context.WithoutCancel(ctx), ws, id, a, "you", "")
}

// answerPrompt sends a to the engine for ws's prompt id and records it as
// answered by by, for why. ErrNotFound is a prompt fab never saw;
// ErrPromptResolved one no longer pending (recorded as such); ErrBadAnswer
// an answer that does not answer it (it stays pending).
func (r *Runner) answerPrompt(ctx context.Context, ws, id string, a PromptAnswer, by, why string) (PromptRecord, error) {
	return r.answerPromptAfter(ctx, ws, id, a, by, why, nil)
}

// answerPromptAfter is answerPrompt, running before (if any) once no other
// answer can take the prompt; its error keeps the prompt pending.
func (r *Runner) answerPromptAfter(ctx context.Context, ws, id string, a PromptAnswer, by, why string, before func() error) (PromptRecord, error) {
	use := r.sessionLock(ws)
	use.RLock()
	defer use.RUnlock()
	rec, err := r.Store.PromptByID(ctx, ws, id)
	if err != nil {
		return rec, err
	}
	if !rec.Pending() {
		return rec, fmt.Errorf("%w: it was %s", ErrPromptResolved, rec.Resolution)
	}
	if strings.HasPrefix(ws, chiefPrefix) {
		if _, ok := r.Store.chiefPrompts.Load(promptKey(ws, id)); !ok {
			return rec, errSessionGone
		}
	}
	if err := a.Check(rec.Prompt); err != nil {
		return rec, err
	}
	key := promptKey(ws, id)
	r.prompts.mu.Lock()
	if r.prompts.answering == nil {
		r.prompts.answering = map[string]*inflight{}
	}
	if r.prompts.answering[key] != nil {
		r.prompts.mu.Unlock()
		return rec, fmt.Errorf("%w: it is being answered", ErrPromptResolved)
	}
	fl := &inflight{}
	r.prompts.answering[key] = fl
	r.prompts.mu.Unlock()
	defer func() {
		r.prompts.mu.Lock()
		delete(r.prompts.answering, key)
		r.prompts.mu.Unlock()
	}()

	if before != nil {
		if err := before(); err != nil {
			return rec, err
		}
	}
	err = r.sendAnswer(ctx, ws, id, a)
	resolve := func(resolution, by, answer, why string) {
		if ok, rerr := r.Store.ResolvePrompt(ctx, ws, id, resolution, by, answer, why); rerr != nil {
			log.Printf("%s: resolve prompt %s: %v", ws, id, rerr)
		} else if ok {
			r.publish()
		}
	}
	removed := func() string {
		r.prompts.mu.Lock()
		defer r.prompts.mu.Unlock()
		return fl.removed
	}
	var refused *PromptAnswerError
	switch {
	case err == nil:
		answer := a.Summary(rec.Prompt)
		forever := a.Approval != nil && *a.Approval == "forever" && rec.PersistentKey != ""
		if forever {
			g := PromptGrant{Key: rec.PersistentKey, Decision: "forever", Kind: rec.Kind, Module: rec.Module(), WS: ws, PromptID: id}
			if rec.Approval != nil {
				g.Subject = rec.Approval.Subject
			}
			if gerr := r.Store.PutGrant(ctx, g); gerr != nil {
				log.Printf("%s: remember forever grant of prompt %s: %v", ws, id, gerr)
			} else {
				answer += " (remembered by fab)"
			}
		}
		resolve("answered", by, answer, why)
		if forever {
			r.applyGrant(ctx, rec.PersistentKey)
		}
	case errors.As(err, &refused) && refused.Status == 400:
		return rec, fmt.Errorf("%w: %s", ErrBadAnswer, refused.Message)
	case errors.As(err, &refused) && (refused.Status == 404 || refused.Status == 409):
		reason := removed()
		if reason == "" {
			switch {
			case strings.Contains(refused.Message, "canceled"):
				reason = "canceled"
			case strings.Contains(refused.Message, "answered"):
				reason = "answered"
			default:
				reason = "gone"
			}
		}
		resolve(reason, "", "", "the engine: "+refused.Message)
		return rec, fmt.Errorf("%w: %s", ErrPromptResolved, refused.Message)
	case errors.Is(err, errSessionGone):
		resolve("gone", "", "", "its session ended")
		return rec, fmt.Errorf("%w: %v", ErrPromptResolved, err)
	default:
		if reason := removed(); reason != "" {
			// It left the queue while the answer was on its way.
			resolve(reason, "", "", "")
			return rec, fmt.Errorf("%w: it was %s", ErrPromptResolved, reason)
		}
		return rec, err
	}
	return r.Store.PromptByID(ctx, ws, id)
}

// sendAnswer answers in the engine: by r.Prompts if set, else in ws's held
// session.
func (r *Runner) sendAnswer(ctx context.Context, ws, id string, a PromptAnswer) error {
	if r.Prompts != nil {
		return r.Prompts.AnswerPrompt(ctx, ws, id, a)
	}
	hs, ok := r.Sessions.(heldSessioner)
	if !ok {
		return errSessionGone
	}
	c, _, held := hs.HeldSession(ws)
	if !held {
		return errSessionGone
	}
	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.AnswerPrompt(actx, id, a)
}

// applyGrant answers the pending prompts a new forever grant covers, in
// every workstream.
func (r *Runner) applyGrant(ctx context.Context, key string) {
	r.applyAutoAnswers(ctx, PromptQuery{Key: key})
}
