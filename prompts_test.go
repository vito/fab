package fab

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// heldFake is the fakeGQL's sessions, saying which are held, so the runner
// follows their prompt queues.
type heldFake struct{ *fakeGQL }

func (h heldFake) HeldNames() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var names []string
	for n, open := range h.open {
		if open {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

func (h heldFake) HeldSessions() []HeldRef {
	var out []HeldRef
	for _, n := range h.HeldNames() {
		c, info, _ := h.HeldSession(n)
		out = append(out, HeldRef{Name: n, Client: c, Info: info})
	}
	return out
}

func (h heldFake) HeldSession(name string) (*Client, HolderInfo, bool) {
	if !h.Held(name) {
		return nil, HolderInfo{}, false
	}
	return h.client(name), HolderInfo{Name: name, PromptQueue: PromptQueueQueued}, true
}

// promptEngine is a fake engine with prompt queues, every session opted in.
func promptEngine(t *testing.T) *fakeGQL {
	e := newFakeGQL(t, scriptFactory{})
	e.promptQueues = true
	e.allOptedIn = true
	return e
}

// startPromptRunner starts a runner over e and st with a workstream whose
// session is held (its first step opened it), and returns them.
func startPromptRunner(t *testing.T, e *fakeGQL, st *Store, title string, configure ...func(*Runner)) (*Runner, context.Context, context.CancelFunc, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &Runner{
		Store:              st,
		Factory:            &EngineFactory{Sessions: heldFake{e}},
		Agents:             &EngineAgents{Sessions: heldFake{e}},
		Sessions:           heldFake{e},
		ReportsDir:         t.TempDir(),
		RetryDelay:         10 * time.Millisecond,
		PollInterval:       -1,
		PromptSyncInterval: 20 * time.Millisecond,
	}
	for _, f := range configure {
		f(r)
	}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ws := ""
	if title != "" {
		w, err := r.Create(ctx, Workstream{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		ws = w.ID
		eventually(t, ws+" held", func() bool { return e.Held(ws) })
	}
	return r, ctx, cancel, ws
}

// waitFollowed waits until r follows ws's queue. A prompt can be recorded
// before that: connecting lists what is pending first.
func waitFollowed(t *testing.T, r *Runner, ws string) {
	t.Helper()
	eventually(t, ws+"'s queue followed", func() bool {
		qs := r.PromptQueues()
		return len(qs) == 1 && qs[0].WS == ws && qs[0].State == "queued"
	})
}

func pushApproval(subject, key string) Prompt {
	decisions := []string{"deny", "once", "session"}
	if key != "" {
		decisions = append(decisions, "forever")
	}
	return Prompt{
		Type: "approval", Kind: "git-push", Message: "Allow push?", PersistentKey: key,
		Requester: &PromptRequester{AgentName: "builder", AgentHandle: "B1", Module: "committer"},
		TraceID:   "0af7651916cd43dd8448eb211c80319c", SpanID: "b7ad6b7169203331",
		Approval:  &PromptApproval{Question: "Push to " + subject + "?", Subject: subject, Decisions: decisions},
	}
}

func boolPrompt(msg string) Prompt {
	return Prompt{Type: "boolean", Kind: "prompt", Message: msg, Boolean: &PromptBoolean{Default: true},
		Requester: &PromptRequester{AgentHandle: "B1"}}
}

func recordOf(t *testing.T, st *Store, ws, id string) PromptRecord {
	t.Helper()
	p, err := st.PromptByID(context.Background(), ws, id)
	if err != nil {
		t.Fatalf("prompt %s: %v", id, err)
	}
	return p
}

func waitRecorded(t *testing.T, st *Store, ws, id string) {
	t.Helper()
	eventually(t, "prompt "+id+" recorded", func() bool { _, err := st.PromptByID(context.Background(), ws, id); return err == nil })
}

func waitResolved(t *testing.T, st *Store, ws, id, resolution string) PromptRecord {
	t.Helper()
	eventually(t, "prompt "+id+" "+resolution, func() bool {
		p, err := st.PromptByID(context.Background(), ws, id)
		return err == nil && p.Resolution == resolution
	})
	return recordOf(t, st, ws, id)
}

func ptr[T any](v T) *T { return &v }

// The runner follows a held session's queue: what is pending when it
// subscribes, then each added and removed event; it answers in the engine,
// maps the engine's refusals, and records every resolution in the ledger
// and the feed.
func TestPromptQueueFollowed(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	r, ctx, _, ws := startPromptRunner(t, e, st, "prompts")

	// Asked before fab subscribes, and after.
	p1 := e.ask(ws, pushApproval("https://github.com/vito/fab @ refs/heads/main", ""))
	waitRecorded(t, st, ws, p1)
	waitFollowed(t, r, ws)
	p2 := e.ask(ws, boolPrompt("Proceed?"))
	waitRecorded(t, st, ws, p2)
	if rec := recordOf(t, st, ws, p1); rec.Agent() != "B1" || rec.Approval == nil || rec.TraceID == "" || !rec.Pending() {
		t.Errorf("p1 as recorded: %+v", rec)
	}

	// Canceled by its asker.
	e.cancelPrompt(ws, p2)
	waitResolved(t, st, ws, p2, "canceled")

	// Not an answer: it stays pending, here and in the engine.
	if _, err := r.AnswerPrompt(ctx, ws, p1, PromptAnswer{Boolean: ptr(true)}); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("a boolean for an approval: %v", err)
	}
	if _, err := r.AnswerPrompt(ctx, ws, p1, PromptAnswer{Approval: ptr("forever")}); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("forever, not offered: %v", err)
	}
	if !recordOf(t, st, ws, p1).Pending() || !slices.Contains(e.pendingIn(ws), p1) {
		t.Fatal("a bad answer resolved p1")
	}

	// Answered.
	rec, err := r.AnswerPrompt(ctx, ws, p1, PromptAnswer{Approval: ptr("once")})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Resolution != "answered" || rec.AnsweredBy != "you" || rec.Answer != "once" {
		t.Errorf("answered p1: %+v", rec)
	}
	if a, ok := e.answerOf(ws, p1); !ok || a.Approval == nil || *a.Approval != "once" {
		t.Errorf("engine got %+v, %v", a, ok)
	}
	if _, err := r.AnswerPrompt(ctx, ws, p1, PromptAnswer{Approval: ptr("deny")}); !errors.Is(err, ErrPromptResolved) {
		t.Errorf("answering again: %v", err)
	}
	if _, err := r.AnswerPrompt(ctx, ws, "nope", PromptAnswer{Approval: ptr("deny")}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown prompt: %v", err)
	}

	// Answered elsewhere first: whichever fab sees first, the engine's 409
	// or the removed event, it is no longer pending.
	p3 := e.ask(ws, boolPrompt("Again?"))
	waitRecorded(t, st, ws, p3)
	req, _ := http.NewRequest("POST", e.srv.URL+"/s/"+ws+"/v1/prompts/"+p3, bytes.NewReader([]byte(`{"boolean":false}`)))
	req.SetBasicAuth("tok-"+ws, "")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 204 {
		t.Fatalf("answer elsewhere: %v, %v", resp, err)
	}
	resp.Body.Close()
	if _, err := r.AnswerPrompt(ctx, ws, p3, PromptAnswer{Boolean: ptr(true)}); !errors.Is(err, ErrPromptResolved) {
		t.Errorf("answering one answered elsewhere: %v", err)
	}
	if rec := waitResolved(t, st, ws, p3, "answered"); rec.AnsweredBy != "" {
		t.Errorf("p3 answered by %q", rec.AnsweredBy)
	}

	// The feed tells it all.
	feed, _ := st.Feed(ctx, ws, 0, 1000)
	var types []string
	for _, f := range feed {
		if strings.HasPrefix(f.Type, "prompt.") {
			types = append(types, f.Type)
		}
	}
	if added, removed := count(types, "prompt.added"), count(types, "prompt.removed"); added != 3 || removed != 3 {
		t.Errorf("feed: %v", types)
	}

	// The session ends: its prompts go with it.
	p4 := e.ask(ws, boolPrompt("Still there?"))
	waitRecorded(t, st, ws, p4)
	e.Release(ws)
	if rec := waitResolved(t, st, ws, p4, "gone"); !strings.Contains(rec.Why, "session ended") {
		t.Errorf("p4: %+v", rec)
	}
	eventually(t, "queue forgotten", func() bool { return len(r.PromptQueues()) == 0 })
}

func count(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}

// A broken stream reconnects and resyncs: a prompt asked meanwhile is
// recorded, and one that left the queue meanwhile is resolved. A restarted
// fab does the same.
func TestPromptQueueReconnects(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	_, _, stop, ws := startPromptRunner(t, e, st, "reconnects")
	p1 := e.ask(ws, boolPrompt("one?"))
	waitRecorded(t, st, ws, p1)
	eventually(t, "a stream", func() bool { return e.streams(ws) == 1 })

	e.dropStreams(ws)
	e.cancelPrompt(ws, p1) // no stream sees it
	p2 := e.ask(ws, boolPrompt("two?"))
	if rec := waitResolved(t, st, ws, p1, "gone"); !strings.Contains(rec.Why, "wasn't following") {
		t.Errorf("p1: %+v", rec)
	}
	waitRecorded(t, st, ws, p2)

	// fab restarts; the session, held by its holder, does not.
	stop()
	eventually(t, "no stream", func() bool { return e.streams(ws) == 0 })
	e.cancelPrompt(ws, p2)
	p3 := e.ask(ws, boolPrompt("three?"))
	r2, _, _, _ := startPromptRunner(t, e, st, "")
	waitRecorded(t, st, ws, p3)
	waitResolved(t, st, ws, p2, "gone")
	if p := recordOf(t, st, ws, p3); !p.Pending() {
		t.Errorf("p3: %+v", p)
	}
	_ = r2
}

// A forever grant is fab's to remember: it is sent as forever, kept under
// the prompt's persistent key, and answers each prompt with that key with
// "session", in any workstream, from then on (and the ones pending now).
func TestForeverGrantAutoAnswers(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	r, ctx, _, ws := startPromptRunner(t, e, st, "grants")
	const key = `approval:v2:"git-push":"github.com/vito/agents/committer|committer":"r @ refs/heads/fab/x"`
	other := "other"
	_, _, err := st.CreateWorkstream(ctx, Workstream{Title: other})
	if err != nil {
		t.Fatal(err)
	}
	r.Kick(other)
	eventually(t, "other held", func() bool { return e.Held(other) })

	p1 := e.ask(ws, pushApproval("r @ refs/heads/fab/x", key))
	waitRecorded(t, st, ws, p1)
	pending := e.ask(other, pushApproval("r @ refs/heads/fab/x", key))
	waitRecorded(t, st, other, pending)
	unrelated := e.ask(other, pushApproval("r @ refs/heads/fab/y", key+"y"))
	waitRecorded(t, st, other, unrelated)

	rec, err := r.AnswerPrompt(ctx, ws, p1, PromptAnswer{Approval: ptr("forever")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Answer, "forever") || !strings.Contains(rec.Answer, "remembered") {
		t.Errorf("p1: %+v", rec)
	}
	if a, _ := e.answerOf(ws, p1); a.Approval == nil || *a.Approval != "forever" {
		t.Errorf("engine got %+v for p1", a)
	}
	g, ok, err := st.Grant(ctx, key)
	if err != nil || !ok || g.Decision != "forever" || g.Kind != "git-push" || g.Module != "committer" || g.WS != ws {
		t.Errorf("grant: %+v, %v, %v", g, ok, err)
	}

	// The one pending with the same key, and the next one.
	for _, id := range []string{pending, e.ask(other, pushApproval("r @ refs/heads/fab/x", key))} {
		rec := waitResolved(t, st, other, id, "answered")
		if rec.AnsweredBy != "fab" || !strings.Contains(rec.Why, "forever grant") || rec.Answer != "session" {
			t.Errorf("%s: %+v", id, rec)
		}
		if a, _ := e.answerOf(other, id); a.Approval == nil || *a.Approval != "session" {
			t.Errorf("engine got %+v for %s", a, id)
		}
	}
	if !recordOf(t, st, other, unrelated).Pending() {
		t.Error("a grant answered a prompt with another key")
	}
}

// The demo seeds a prompt of every type, once, and takes their answers.
func TestDemoPrompts(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	r.Prompts = DemoPrompts{}
	r.Rules = &PromptRules{Path: filepath.Join(t.TempDir(), "fab.toml")}
	if err := r.Rules.WriteDefault(); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := SeedDemoPrompts(ctx, r); err != nil {
		t.Fatal(err)
	}
	all, _ := r.Store.Prompts(ctx, PromptQuery{})
	eventually(t, "one prompt auto-answered", func() bool {
		auto, _ := r.Store.Prompts(ctx, PromptQuery{Resolved: true})
		return len(auto) == 1
	})
	auto, _ := r.Store.Prompts(ctx, PromptQuery{Resolved: true})
	if auto[0].AnsweredBy != "fab" || auto[0].Why != "rule fab-branches" {
		t.Errorf("auto-answered by the default rule: %+v", auto)
	}
	ps, _ := r.Store.Prompts(ctx, PromptQuery{Pending: true})
	var types []string
	for _, p := range ps {
		types = append(types, p.Type)
	}
	slices.Sort(types)
	if strings.Join(slices.Compact(types), ",") != "approval,boolean,choice,secret,string" {
		t.Errorf("seeded %v", types)
	}
	if err := SeedDemoPrompts(ctx, r); err != nil {
		t.Fatal(err)
	}
	if again, _ := r.Store.Prompts(ctx, PromptQuery{}); len(again) != len(all) {
		t.Errorf("seeded twice: %d, then %d", len(all), len(again))
	}
	for _, p := range ps {
		if p.Type != "boolean" {
			continue
		}
		rec, err := r.AnswerPrompt(ctx, p.WS, p.ID, PromptAnswer{Boolean: ptr(true)})
		if err != nil || rec.Resolution != "answered" {
			t.Errorf("answer %s: %+v, %v", p.ID, rec, err)
		}
	}
}

// Secrets are sent, never kept.
func TestSecretAnswersAreNotRecorded(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	r, ctx, _, ws := startPromptRunner(t, e, st, "secrets")
	id := e.ask(ws, Prompt{Type: "secret", Kind: "secret", Message: "Token?", Secret: &PromptSecret{}})
	waitRecorded(t, st, ws, id)
	rec, err := r.AnswerPrompt(ctx, ws, id, PromptAnswer{Secret: ptr("hunter2")})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Answer != "(secret)" {
		t.Errorf("recorded %q", rec.Answer)
	}
	if a, _ := e.answerOf(ws, id); a.Secret == nil || *a.Secret != "hunter2" {
		t.Errorf("engine got %+v", a)
	}
	feed, _ := st.Feed(ctx, ws, 0, 1000)
	for _, f := range feed {
		if strings.Contains(string(f.Data), "hunter2") {
			t.Errorf("the secret in the feed: %s", f.Data)
		}
	}
}
