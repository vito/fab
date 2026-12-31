package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// playedFactory does what a "played" event (or a steer) from the test says,
// in JSON, and keeps anything else it is told in state.told. An event's
// refuse is the error its step answers with, and state.refuse an answer's.
type playedFactory struct{}

type played struct {
	To     []string       `json:"to,omitempty"` // phases, in order
	Reason string         `json:"reason,omitempty"`
	Set    map[string]any `json:"set,omitempty"`
	Ask    *QuestionSpec  `json:"ask,omitempty"`
}

func (playedFactory) Machine(context.Context, string) (Machine, error) { return demoMachine, nil }

func (playedFactory) Step(_ context.Context, _ string, state State, event json.RawMessage) (json.RawMessage, error) {
	var s map[string]any
	var ev struct {
		Kind, Text, By, Answer, Refuse string
		Automatic                      json.RawMessage
	}
	json.Unmarshal(state, &s)
	json.Unmarshal(event, &ev)
	if why, _ := s["refuse"].(string); ev.Kind == "answered" {
		ev.Refuse = why
	}
	s["automatic"] = ev.Automatic
	if ev.Refuse != "" {
		return nil, GraphQLErrors{{Message: ev.Refuse}}
	}
	w := s["workstream"].(map[string]any)
	var res StepResult
	move := func(to, reason string) {
		res.Transitions = append(res.Transitions, Transition{w["phase"].(string), to, reason})
		w["phase"] = to
		if to == "done" {
			s["report"] = map[string]any{"status": "due"} // follows in its own time
		}
	}
	hear := func(text string) {
		told, _ := s["told"].([]any)
		s["told"] = append(told, ev.Kind+" by "+ev.By+": "+text)
		s["questions"] = []any{}
		delete(s, "waitingOn")
		if w["phase"] == "failed" || w["phase"] == "done" {
			move("build", "resumed")
		}
	}
	var do played
	switch {
	case ev.Kind == "created":
		move("build", "started")
	case ev.Kind == "answered":
		hear(ev.Answer)
	case ev.Kind == "steer" && json.Unmarshal([]byte(ev.Text), &do) != nil:
		hear(ev.Text)
	case ev.Kind == "played":
		json.Unmarshal([]byte(ev.Text), &do)
		fallthrough
	case ev.Kind == "steer":
		for k, v := range do.Set {
			s[k] = v
		}
		for _, to := range do.To {
			move(to, do.Reason)
		}
		if do.Ask != nil {
			s["questions"] = []any{map[string]any{"id": do.Ask.ID, "kind": do.Ask.Kind, "text": do.Ask.Text, "options": do.Ask.Options}}
			res.Questions = []QuestionSpec{*do.Ask}
		}
	}
	res.State, _ = json.Marshal(s)
	return json.Marshal(res)
}

// playedChief runs the test's script for each turn, as the model's tool
// calls would: through the API, naming the turn. A script returns its reply,
// or "" to stay running until settle.
type playedChief struct {
	mu     sync.Mutex
	play   func(*playedTurn) string
	opened []thread
	turns  map[string]*playedTurn // latest, by conversation
	srv    *httptest.Server
	off    bool
}

type playedTurn struct {
	*testing.T
	chief *playedChief
	id    string
	n     int
	input string

	mu    sync.Mutex
	state string
	out   []AgentMessage
}

func (c *playedChief) canStart() bool { return !c.off }
func (c *playedChief) open(_ context.Context, h thread, attach bool) (chiefTurn, chiefSeed, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	x := h.latest()
	if attach {
		return nil, chiefSeed{}, fmt.Errorf("gone")
	}
	c.opened = append(c.opened, h)
	t := &playedTurn{chief: c, id: x.ID, n: x.Number, input: x.Input, state: "running"}
	if c.turns == nil {
		c.turns = map[string]*playedTurn{}
	}
	c.turns[x.ID] = t
	return t, chiefSeed{handle: "played"}, nil
}
func (p *playedTurn) observe(context.Context, ...followup) (string, []AgentMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, slices.Clone(p.out), nil
}
func (p *playedTurn) control(_ context.Context, action chiefAction) error {
	switch action {
	case startChief:
		if reply := p.chief.play(p); reply == "FAIL" {
			p.set("failed")
		} else if reply != "" {
			p.set("idle", textMessage("ASSISTANT", reply))
		}
	case pauseChief:
		p.set("paused")
	case resumeChief:
		p.set("running")
	}
	return nil
}
func (p *playedTurn) send(_ context.Context, text string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := textMessage("USER", text)
	m.SendIndex = 1
	m.Ref, m.SendState = "#1", "confirmed"
	p.out = append(p.out, m)
	return "#1"
}
func (p *playedTurn) set(state string, out ...AgentMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state, p.out = state, append(p.out, out...)
}

// post is a tool call. Its reason is ownDecision, "" for none.
func (p *playedTurn) post(path string, body any, reason string) (int, string) {
	return p.postAs(p.n, path, body, reason)
}

func (p *playedTurn) postAs(turn int, path string, body any, reason string) (int, string) {
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", p.chief.srv.URL+path, bytes.NewReader(raw))
	for k, v := range map[string]string{"Content-Type": "application/json", "X-Fab-Client": "chief", "X-Fab-Persistent": "1",
		"X-Fab-Turn": fmt.Sprintf("%s/%d", p.id, turn), "X-Fab-Decision": url.PathEscape(reason)} {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func (p *playedTurn) watch(ws, reason string) (int, string) {
	return p.post(chats+"/"+p.id+"/watches", watchRequest{Turn: p.n, Workstream: ws, Reason: reason}, "")
}

type watchFixture struct {
	*testing.T
	r     *Runner
	chief *playedChief
	srv   *httptest.Server
	stop  func()
}

func openWatchFixture(t *testing.T, db string, play func(*playedTurn) string) *watchFixture {
	t.Helper()
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	f := &watchFixture{T: t, chief: &playedChief{play: play}}
	f.r = &Runner{Store: st, Chief: f.chief, Factory: playedFactory{}, Agents: watchedAgents{&DemoAgents{}}, Sessions: NoSessions{}, PollInterval: -1}
	ctx, cancel := context.WithCancel(context.Background())
	f.srv = httptest.NewServer(Handler(st, f.r))
	f.chief.srv = f.srv
	if err := f.r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f.stop = sync.OnceFunc(func() {
		cancel()
		f.r.chiefs.Range(func(_, v any) bool { <-v.(*chiefWorker).done; return true })
		f.srv.Close()
		f.r.Stop(time.Second)
		st.Close()
	})
	t.Cleanup(f.stop)
	return f
}

func newWatchFixture(t *testing.T, play func(*playedTurn) string) *watchFixture {
	return openWatchFixture(t, filepath.Join(t.TempDir(), "fab.db"), play)
}

func (f *watchFixture) start(ws string) {
	f.Helper()
	if _, err := f.r.Create(context.Background(), Workstream{ID: ws, Title: "Work on " + ws, Repo: "sample/atlas", Brief: "Do it."}); err != nil {
		f.Fatal(err)
	}
	f.settled(ws)
}

func (f *watchFixture) settled(ws string) {
	f.Helper()
	eventually(f.T, ws+" settled", func() bool {
		if w, _, _ := f.r.Store.Workstream(context.Background(), ws); w.Error != "" {
			f.Fatal(w.Error)
		}
		evs, err := f.r.Store.PendingEvents(context.Background(), ws)
		return err == nil && len(evs) == 0
	})
}

// play has ws take a step of its own: nobody steered it.
func (f *watchFixture) play(ws string, step played) {
	f.Helper()
	raw, _ := json.Marshal(step)
	if _, err := f.r.Store.AppendEvent(context.Background(), ws, map[string]any{"kind": "played", "text": string(raw)}); err != nil {
		f.Fatal(err)
	}
	f.r.Kick(ws)
}

func (f *watchFixture) do(ws string, step played) {
	f.Helper()
	f.play(ws, step)
	f.settled(ws)
	if w, _, _ := f.r.Store.Workstream(context.Background(), ws); w.Error != "" {
		f.Fatal(w.Error)
	}
}

func (f *watchFixture) say(id, text string) string {
	f.Helper()
	path := chats
	if id != "" {
		path += "/" + id + "/messages"
	}
	var d threadDetail
	call(f.T, f.srv, "POST", path, map[string]string{"text": text}, 202, &d)
	return d.Conversation.ID
}

func (f *watchFixture) keepGoing(id string, on bool) {
	f.Helper()
	call(f.T, f.srv, "POST", chats+"/"+id+"/keep-going", map[string]bool{"on": on}, 200, nil)
}

func (f *watchFixture) thread(id string) thread {
	f.Helper()
	h, err := f.r.Store.thread(context.Background(), id)
	if err != nil {
		f.Fatal(err)
	}
	return h
}

// ended waits for turn n to end and returns it. Turns only grow.
func (f *watchFixture) ended(id string, n int) turn {
	f.Helper()
	var x turn
	eventually(f.T, fmt.Sprintf("turn %d", n), func() bool {
		h := f.thread(id)
		if len(h) < n {
			return false
		}
		x = h[n-1]
		return !x.active()
	})
	return x
}

// quiet shows that no turn after n begins, past the time one would take.
func (f *watchFixture) quiet(id string, n int) {
	f.Helper()
	f.r.kickWakes()
	time.Sleep(500 * time.Millisecond)
	if h := f.thread(id); len(h) != n {
		f.Fatalf("%d turns, want %d; the last: %s", len(h), n, h.latest().Input)
	}
}

func (f *watchFixture) told(ws string) []string {
	f.Helper()
	_, st, err := f.r.Store.Workstream(context.Background(), ws)
	if err != nil {
		f.Fatal(err)
	}
	var s struct{ Told []string }
	json.Unmarshal(st, &s)
	return s.Told
}

func has(t *testing.T, what, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, text)
		}
	}
}

func pull(n int, state string, draft bool, ownership string) map[string]any {
	return map[string]any{"number": n, "url": fmt.Sprintf("https://github.com/o/r/pull/%d", n), "title": fmt.Sprintf("Change %d", n),
		"branch": fmt.Sprintf("b%d", n), "state": state, "draft": draft, "ownership": ownership}
}

// What a chief learns for each way a workstream's route can end.
func TestWatchOutcomes(t *testing.T) {
	gates := func(build, round int, verdict string) []any {
		return []any{map[string]any{"build": build, "round": round, "verdict": verdict}}
	}
	round := func(build, gate int) map[string]int { return map[string]int{"build": build, "gate": gate} }
	all := []string{"build", "gate", "deliver"}
	for _, c := range []struct {
		name, phase, reached string // how it ended, or handoff once it awaits the merge
		stages               []string
		set                  map[string]any
		want                 []string
		never                string
	}{
		{"build only", "done", "done", []string{"build"},
			map[string]any{"round": round(1, 0), "publication": "Not reviewed", "prs": []any{pull(1, "OPEN", true, "owned")}},
			[]string{"Not reviewed: no gate round ran.", "open draft, owned by this workstream"}, "PASS"},
		{"review only, blocked", "done", "done", []string{"gate"},
			map[string]any{"round": round(0, 1), "gates": gates(0, 1, "BLOCK"), "prs": []any{pull(2, "OPEN", false, "external")}},
			[]string{"Gate round 1: BLOCK.", "someone else's; fab didn't mark it ready"}, "PASS"},
		{"repair round", "build", "", []string{"build", "gate"},
			map[string]any{"round": round(2, 1), "gates": gates(1, 1, "BLOCK")}, nil, ""},
		{"reviewed after repair", "done", "done", []string{"build", "gate"},
			map[string]any{"round": round(2, 2), "gates": append(gates(1, 1, "BLOCK"), gates(2, 2, "PASS")...)},
			[]string{"Gate round 2: PASS."}, "BLOCK"},
		{"finished with findings", "done", "done", []string{"build", "gate"},
			map[string]any{"round": round(3, 3), "gates": gates(3, 3, "BLOCK")}, []string{"Gate round 3: BLOCK."}, "PASS"},
		{"finished without a verdict", "done", "done", []string{"build", "gate"},
			map[string]any{"round": round(1, 1)}, []string{"Not reviewed: gate round 1 reached no verdict."}, "PASS"},
		{"no verdict on the repair", "done", "done", []string{"build", "gate"},
			map[string]any{"round": round(2, 2), "gates": gates(1, 1, "PASS")},
			[]string{"Gate round 1: PASS. Round 2 after it reached no verdict, so the final change has none."}, ""},
		{"gate switched off after a review", "done", "done", []string{"build"},
			map[string]any{"round": round(2, 1), "gates": gates(1, 1, "PASS")},
			[]string{"Gate round 1: PASS. Work submitted after that verdict hasn't been reviewed."}, ""},
		{"entering deliver", "deliver", "", all,
			map[string]any{"round": round(1, 1), "synced": 0, "gates": gates(1, 1, "PASS"), "prs": []any{pull(1, "OPEN", true, "owned")}}, nil, ""},
		{"deliver asks", "deliver", "", all,
			map[string]any{"round": round(1, 1), "synced": 1, "prs": []any{pull(1, "OPEN", false, "owned")}, "questions": []any{map[string]any{"id": "Q-1"}}}, nil, ""},
		{"handed off", "deliver", "handoff", all,
			map[string]any{"round": round(1, 1), "synced": 1, "gates": gates(1, 1, "PASS"), "prs": []any{pull(1, "OPEN", false, "owned"), pull(2, "OPEN", false, "external")}},
			[]string{"wait for the owner to merge them", "nothing about CI", "Gate round 1: PASS.", "pull/1 (open, owned", "pull/2 (open, someone else's"}, "Merged"},
		{"one layer merged", "deliver", "handoff", all,
			map[string]any{"round": round(1, 1), "synced": 1, "gates": gates(1, 1, "PASS"), "prs": []any{pull(1, "MERGED", false, "owned"), pull(2, "OPEN", false, "owned")}},
			[]string{"pull/1 (merged", "pull/2 (open"}, "Outcome: Done"},
		{"later round not delivered yet", "deliver", "", all,
			map[string]any{"round": round(2, 2), "synced": 1, "prs": []any{pull(1, "OPEN", false, "owned")}}, nil, ""},
		{"accepted despite a BLOCK", "deliver", "handoff", all,
			map[string]any{"round": round(1, 1), "synced": 1, "gates": gates(1, 1, "BLOCK"), "publication": "Leave as draft", "prs": []any{pull(1, "OPEN", true, "owned")}},
			[]string{"BLOCK. Decided despite the BLOCK: Leave as draft."}, "PASS"},
		{"left in fab", "deliver", "handoff", all,
			map[string]any{"round": round(1, 1), "synced": 1, "gates": gates(1, 1, "BLOCK"), "publication": "Leave as draft", "prs": []any{map[string]any{"draftKey": "D", "inHouse": true, "branch": "b1", "state": "OPEN", "draft": true, "ownership": "owned"}}},
			[]string{"Its draft stays in fab", "Pull requests: none", "Leave as draft."}, "merge them"},
		{"external only", "done", "done", all,
			map[string]any{"round": round(1, 1), "synced": 1, "gates": gates(1, 1, "PASS"), "prs": []any{pull(2, "OPEN", true, "external")}},
			[]string{"open draft, someone else's; fab didn't mark it ready"}, "merged"},
		{"private finish", "done", "done", all,
			map[string]any{"round": round(1, 0), "publication": "Private results", "resultEvidence": []string{"note:42@3"}},
			[]string{"Pull requests: none", "Result: note:42@3", "Not reviewed"}, "PASS"},
		{"abandoned", "abandoned", "stopped", all, map[string]any{"round": round(1, 0)}, []string{"Abandoned, not completed."}, "Done"},
		{"failed", "failed", "", all, map[string]any{"round": round(1, 0), "questions": []any{map[string]any{"id": "Q-1"}}}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := map[string]any{"workstream": map[string]any{"id": "x", "phase": c.phase, "stages": c.stages}, "questions": []any{}}
			for k, v := range c.set {
				s[k] = v
			}
			raw, _ := json.Marshal(s)
			got := howEnded("x", c.phase, raw)
			if awaitsMerge(c.phase, raw) {
				got += "handoff"
			}
			if got != c.reached {
				t.Errorf("reached %q, want %q", got, c.reached)
			}
			if c.want == nil {
				return
			}
			text := outcomeOf("x", got, "why", now(), raw).text()
			has(t, "outcome", text, c.want...)
			has(t, "outcome", text, "Stages it ran with: "+strings.Join(c.stages, ", "))
			if c.never != "" && strings.Contains(text, c.never) {
				t.Errorf("claims %q:\n%s", c.never, text)
			}
		})
	}
}

// One watch, one event, whatever the workstream does afterwards.
func TestWatchWakesOnce(t *testing.T) {
	var receipt string
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			_, receipt = p.watch("atlas/restack", "check whether the review can start")
		}
		return "ok"
	})
	f.start("atlas/restack")
	id := f.say("", "Is the review ready?")
	f.ended(id, 1)
	var open watchReceipt
	json.Unmarshal([]byte(receipt), &open)
	if open.Watch == nil || open.Watch.WS != "atlas/restack" {
		t.Fatal(receipt)
	}
	f.quiet(id, 1)
	call(t, f.srv, "POST", chats+"/"+id+"/organize", map[string]bool{"archived": true}, 200, nil)
	f.do("atlas/restack", played{To: []string{"gate", "done"}, Reason: "the builder submitted 2 PRs; Gate is off", Set: map[string]any{
		"round": map[string]int{"build": 1}, "prs": []any{pull(1, "OPEN", true, "owned")}}})
	x := f.ended(id, 2)
	has(t, "event", x.Input, eventHeader, "check whether the review can start", "the builder submitted 2 PRs; Gate is off", "Not reviewed", "open draft",
		"Keep going is off", "latest message in this conversation is in turn 1")
	if x.Event == nil || x.Event.KeepGoing || len(x.Event.Items) != 1 || x.Event.Items[0].Outcome.Reached != "done" {
		t.Fatalf("%+v", x.Event)
	}
	var d threadDetail
	call(t, f.srv, "GET", chats+"/"+id, nil, 200, &d)
	if !d.Conversation.Automatic || !d.Conversation.Archived || d.Conversation.Watching != 0 || len(d.Watches) != 1 || d.Watches[0].Ended != "met" || d.Watches[0].Delivered != 2 {
		t.Fatalf("%+v %+v", d.Conversation, d.Watches)
	}
	i := slices.IndexFunc(d.Messages, func(m AgentMessage) bool { return m.Event != nil })
	if i < 0 || d.Messages[i].Event.Items[0].WS != "atlas/restack" {
		t.Fatal("the event isn't told apart from the owner's messages")
	}
	call(t, f.srv, "POST", fmt.Sprintf("%s/%s/watches/%d/cancel", chats, id, d.Watches[0].ID), nil, 409, nil)

	f.do("atlas/restack", played{To: []string{"build"}})
	f.do("atlas/restack", played{To: []string{"gate", "done"}})
	f.quiet(id, 2)
}

func TestWatchAlreadyMet(t *testing.T) {
	var status int
	var receipt string
	f := newWatchFixture(t, func(p *playedTurn) string {
		status, receipt = p.watch("a/x", "check before the merge")
		return "ok"
	})
	f.start("a/x")
	f.do("a/x", played{To: []string{"abandoned"}, Reason: "abandoned by the owner"})
	id := f.say("", "look")
	f.ended(id, 1)
	if status != 200 || strings.Contains(receipt, `"watch"`) {
		t.Fatal(status, receipt)
	}
	has(t, "receipt", receipt, "Abandoned, not completed.")
	f.quiet(id, 1)
}

// Every completion that races a registration is told exactly once: in the
// receipt, or by an event.
func TestWatchRacesCompletion(t *testing.T) {
	const n = 12
	var mu sync.Mutex
	outcomes := 0
	begin := make(chan struct{})
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n > 1 {
			return "ok"
		}
		<-begin
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				time.Sleep(time.Duration(i) * 2 * time.Millisecond)
				status, _ := p.watch(fmt.Sprintf("race/w%d", i), "look")
				mu.Lock()
				defer mu.Unlock()
				if status == 200 {
					outcomes++
				}
			})
		}
		wg.Wait()
		return "ok"
	})
	for i := range n {
		f.start(fmt.Sprintf("race/w%d", i))
	}
	id := f.say("", "watch them all")
	close(begin)
	raw, _ := json.Marshal(played{To: []string{"gate", "done"}})
	for i := range n {
		if _, err := f.r.Steer(context.Background(), fmt.Sprintf("race/w%d", i), string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range n {
		f.settled(fmt.Sprintf("race/w%d", i))
	}
	f.ended(id, 1)
	eventually(t, "every completion told once", func() bool {
		told := 0
		for _, x := range f.thread(id) {
			if x.Event != nil {
				told += len(x.Event.Items)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		return told+outcomes == n
	})
	ws, err := f.r.Store.watches(context.Background(), id)
	if err != nil || len(ws)+outcomes != n {
		t.Fatal(len(ws), outcomes, err)
	}
}

// A busy or paused conversation keeps its events for one later turn. None
// interrupts, overtakes the pause or runs beside the turn.
func TestWatchWaitsItsTurn(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n > 1 {
			return "ok"
		}
		for _, ws := range []string{"a/one", "a/two", "a/three"} {
			p.watch(ws, "report on "+ws)
		}
		return ""
	})
	for _, ws := range []string{"a/one", "a/two", "a/three"} {
		f.start(ws)
	}
	id := f.say("", "watch these")
	turn := func() *playedTurn {
		f.chief.mu.Lock()
		defer f.chief.mu.Unlock()
		return f.chief.turns[id]
	}
	eventually(t, "3 watches", func() bool { ws, _ := f.r.Store.watches(context.Background(), id); return len(ws) == 3 })
	f.do("a/one", played{To: []string{"gate", "done"}})
	f.quiet(id, 1)
	call(t, f.srv, "POST", chats+"/"+id+"/pause", nil, 200, nil)
	f.do("a/two", played{To: []string{"gate", "done"}})
	f.quiet(id, 1)
	// Reopened before it was told: what triggered it stays apart from now.
	f.do("a/two", played{To: []string{"build"}})
	// Cancelling before the event is taken withdraws it.
	f.do("a/three", played{To: []string{"gate", "done"}})
	ws, _ := f.r.Store.watches(context.Background(), id)
	call(t, f.srv, "POST", fmt.Sprintf("%s/%s/watches/%d/cancel", chats, id, ws[2].ID), nil, 200, nil)
	call(t, f.srv, "POST", chats+"/"+id+"/resume", nil, 200, nil)
	f.quiet(id, 1)
	turn().set("idle", textMessage("ASSISTANT", "watching"))
	x := f.ended(id, 2)
	if len(x.Event.Items) != 2 {
		t.Fatalf("%+v", x.Event)
	}
	has(t, "event", x.Input, "a/one", "a/two", "Since then it has moved on: it is in build now.")
	if strings.Contains(x.Input, "a/three") {
		t.Error("told a cancelled watch")
	}
	f.quiet(id, 2)
}

// An owner's message and a completion at once: two turns, in some order.
func TestWatchBesideOwner(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "look")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "watch it")
	f.ended(id, 1)
	raw, _ := json.Marshal(played{To: []string{"gate", "done"}})
	f.r.Steer(context.Background(), "a/x", string(raw))
	// Land around the wake loop's own delay.
	time.Sleep(200 * time.Millisecond)
	f.say(id, "also, how is it going?")
	eventually(t, "both told", func() bool {
		events, mine := 0, 0
		for _, x := range f.thread(id) {
			switch {
			case x.Event != nil:
				events++
			case x.Input == "also, how is it going?" || len(x.Followups) > 0:
				mine++
			}
			if x.Event != nil && len(x.Followups) > 0 {
				mine++
			}
		}
		return events == 1 && mine == 1
	})
}

// The fulfilment is in fab.db with the outcome, so nothing else has to
// survive until the turn; and a turn whose agent never began is begun.
func TestWatchSurvivesRestart(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	play := func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "look")
		}
		return "ok"
	}
	f := openWatchFixture(t, db, play)
	f.start("a/x")
	id := f.say("", "watch it")
	f.ended(id, 1)
	f.chief.off = true // nothing can launch
	f.do("a/x", played{To: []string{"gate", "done"}})
	f.quiet(id, 1)
	f.stop()

	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.acceptWakes(context.Background(), id); !ok || err != nil {
		t.Fatal(ok, err) // the event is spent, and fab stops before launching
	}
	st.Close()
	f = openWatchFixture(t, db, play)
	x := f.ended(id, 2)
	if x.State != "idle" || x.Event == nil {
		t.Fatalf("%+v", x)
	}
	f.quiet(id, 2)
	f.stop()

	// Once its agent may have begun, it is never run again by itself.
	st, _ = OpenStore(db)
	if _, err := st.db.Exec(`UPDATE conversation_turns SET state='running', handle='played' WHERE turn=2`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	f = openWatchFixture(t, db, play)
	if x := f.ended(id, 2); x.State != "interrupted" || len(f.chief.opened) != 0 {
		t.Fatalf("%+v", x)
	}
	f.quiet(id, 2)
}

func TestWatchOfDeleted(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		p.watch("a/x", "look")
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "watch it")
	f.ended(id, 1)
	tx, err := f.r.Store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := endWatches(context.Background(), tx, `["a/x"]`); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	ws, err := f.r.Store.watches(context.Background(), id)
	if err != nil || ws[0].Ended != "deleted" {
		t.Fatal(ws, err)
	}
	call(t, f.srv, "POST", fmt.Sprintf("%s/%s/watches/%d/cancel", chats, id, ws[0].ID), nil, 409, nil)
	f.quiet(id, 1)
}
