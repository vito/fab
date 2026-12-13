package fab

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func apiServer(t *testing.T) (*httptest.Server, *Runner) {
	t.Helper()
	srv, r, _ := apiServerWith(t)
	return srv, r
}

func apiServerWith(t *testing.T) (*httptest.Server, *Runner, *fakeGQL) {
	t.Helper()
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	return srv, r, e
}

func call(t *testing.T, srv *httptest.Server, method, path string, body any, wantStatus int, dest any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, srv.URL+path, rd)
	if method != "GET" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: %s: %s", method, path, resp.Status, raw)
	}
	if dest != nil {
		if err := json.Unmarshal(raw, dest); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, raw)
		}
	}
}

type wsDetail struct {
	Workstream Workstream      `json:"workstream"`
	Session    string          `json:"session"`
	State      json.RawMessage `json:"state"`
	Agents     []AgentRow      `json:"agents"`
	Questions  []Question      `json:"questions"`
	Reports    []Report        `json:"reports"`
	Log        []FeedEntry     `json:"log"`
}

func TestAPIWorkstreamLifecycle(t *testing.T) {
	srv, r, e := apiServerWith(t)

	call(t, srv, "POST", "/v1/workstreams", map[string]string{"brief": "no title"}, 400, nil)
	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Agent dir", "brief": "list agents", "repo": "vito/dagger"}, 201, &created)
	id := created.Workstream.ID
	if id != "agent-dir" || created.Workstream.Base != "main" {
		t.Fatalf("created %+v", created.Workstream)
	}

	var d wsDetail
	eventually(t, "a question", func() bool {
		call(t, srv, "GET", "/v1/workstreams/"+id, nil, 200, &d)
		return d.Workstream.Phase == "gate" && len(d.Questions) == 1
	})
	// No per-stage reports: the final one comes with delivery.
	if len(d.Agents) != 2 || len(d.Reports) != 0 || len(d.Log) == 0 {
		t.Fatalf("detail %+v", d)
	}
	call(t, srv, "GET", "/r/agent-dir/..%2Ffab.db", nil, 404, nil)

	var list struct{ Workstreams []WorkstreamSummary }
	call(t, srv, "GET", "/v1/workstreams", nil, 200, &list)
	if len(list.Workstreams) != 1 || list.Workstreams[0].OpenQuestions != 1 || len(list.Workstreams[0].Agents) != 2 ||
		len(list.Workstreams[0].PRs) != 1 || !strings.Contains(string(list.Workstreams[0].Round), `"gate":1`) {
		t.Fatalf("list %+v", list)
	}
	var open struct{ Questions []Question }
	call(t, srv, "GET", "/v1/questions?open=1", nil, 200, &open)
	if len(open.Questions) != 1 {
		t.Fatalf("open questions %+v", open)
	}

	call(t, srv, "POST", "/v1/workstreams/nope/steer", map[string]string{"text": "x"}, 404, nil)
	call(t, srv, "POST", "/v1/questions/agent-dir:Q-99/answer", map[string]string{"answer": "x"}, 404, nil)
	call(t, srv, "POST", "/v1/questions/Q-1/answer", map[string]string{"answer": "x"}, 404, nil)
	if open.Questions[0].ID != "agent-dir:Q-1" {
		t.Fatalf("question id %q", open.Questions[0].ID)
	}
	call(t, srv, "POST", "/v1/questions/"+open.Questions[0].ID+"/answer", map[string]string{"answer": ""}, 400, nil)
	call(t, srv, "POST", "/v1/questions/"+open.Questions[0].ID+"/answer", map[string]string{"answer": "Deliver anyway"}, 200, nil)
	call(t, srv, "POST", "/v1/questions/"+open.Questions[0].ID+"/answer", map[string]string{"answer": "again"}, 409, nil)
	// Delivered waits on the merge; a tick sees the demo owner merged it.
	eventually(t, "delivering", func() bool {
		call(t, srv, "GET", "/v1/workstreams/"+id, nil, 200, &d)
		return d.Workstream.Phase == "deliver" && strings.Contains(string(d.State), `"state":"OPEN"`)
	})
	// The final report, served from /r/ as a page that may not run scripts.
	if len(d.Reports) != 1 || d.Reports[0].URL != "/r/agent-dir/report.html" {
		t.Fatalf("reports %+v", d.Reports)
	}
	resp, err := http.Get(srv.URL + d.Reports[0].URL)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET report: %v %v", err, resp.Status)
	}
	resp.Body.Close()
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'none'") {
		t.Errorf("report CSP %q", csp)
	}
	call(t, srv, "POST", "/v1/workstreams/"+id+"/tick", nil, 202, nil)
	eventually(t, "done", func() bool {
		call(t, srv, "GET", "/v1/workstreams/"+id, nil, 200, &d)
		return d.Workstream.Phase == "done"
	})

	// A steer reopens a done workstream: a fresh builder, round 2, and a
	// new pull request beside the merged one.
	call(t, srv, "POST", "/v1/workstreams/"+id+"/steer", map[string]string{"text": "use tabs"}, 202, nil)
	eventually(t, "delivering again", func() bool {
		call(t, srv, "GET", "/v1/workstreams/"+id, nil, 200, &d)
		return d.Workstream.Phase == "deliver" && len(d.Agents) == 4 && strings.Count(string(d.State), `"number"`) == 2
	})
	notes := 0
	for _, e := range d.Log {
		if e.Type == "note" && strings.Contains(string(e.Data), "use tabs") {
			notes++
		}
	}
	if notes != 1 {
		t.Errorf("steer note not in log")
	}

	h := d.Agents[0].Handle
	var sent SendResult
	call(t, srv, "POST", "/v1/agents/"+h+"/send", map[string]string{"text": "hi"}, 200, &sent)
	if sent.Ref != "#1" || sent.Delivery != "STARTED" || sent.Resumed || e.callsTo("control", "{ resume }") != 0 || e.callsTo("control", "ref delivery") != 1 {
		t.Errorf("plain send: %+v", sent)
	}
	call(t, srv, "POST", "/v1/agents/unknown/send", map[string]string{"text": "hi"}, 404, nil)
	var agent struct {
		Agent         AgentRow
		Live          map[string]string
		Messages      []AgentMessage
		LastReply     string
		TokenUsage    *TokenUsage
		MessagesError string
	}
	call(t, srv, "GET", "/v1/agents/"+h, nil, 200, &agent)
	if agent.Live["state"] != "IDLE" || len(agent.Messages) != 2 || agent.MessagesError != "" {
		t.Fatalf("agent %+v", agent)
	}
	m := agent.Messages[1]
	if m.Role != "ASSISTANT" || m.Text != "pushed" || m.Blocks[0].ToolName != "push" || m.TokenUsage.TotalTokens != 15 ||
		agent.LastReply != "pushed" || agent.TokenUsage.TotalTokens != 15 {
		t.Errorf("conversation %+v", agent)
	}

	// On an engine without Agent.messages, and with no copy kept, the API
	// says "not yet".
	e.mu.Lock()
	e.noMessages = true
	e.mu.Unlock()
	if _, err := r.Store.db.Exec(`UPDATE agents SET conversation = NULL WHERE handle = ?`, h); err != nil {
		t.Fatal(err)
	}
	agent.Messages, agent.MessagesError = nil, ""
	call(t, srv, "GET", "/v1/agents/"+h, nil, 200, &agent)
	if agent.Messages != nil || !strings.HasPrefix(agent.MessagesError, "not yet") {
		t.Errorf("without Agent.messages: %+v", agent)
	}
}

// The detail says whether the session is held, as the runner holds it: a
// failed workstream asking to retry keeps it (the live run's UI said
// "released" there); abandoning releases it.
func TestAPISessionHeld(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{NoToken: true})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "live", "repo": "vito/fab"}, 201, &created)
	id := created.Workstream.ID
	var d wsDetail
	eventually(t, "failed asking to retry", func() bool {
		call(t, srv, "GET", "/v1/workstreams/"+id, nil, 200, &d)
		return d.Workstream.Phase == "failed" && len(d.Questions) == 1
	})
	if d.Session != "held" {
		t.Errorf("failed asking to retry: session %q, want held", d.Session)
	}
	call(t, srv, "POST", "/v1/questions/"+d.Questions[0].ID+"/answer", map[string]string{"answer": "B"}, 200, nil)
	eventually(t, "abandoned, released", func() bool {
		call(t, srv, "GET", "/v1/workstreams/"+id, nil, 200, &d)
		return d.Session == "released"
	})
}

// A production gate waits inside Step, not via StepResult.Waits. Hold
// its reply until the owner has controlled the registered finder.
type synchronousGate struct {
	DemoFactory
	keys  chan string
	reply chan struct{}
}

func (g synchronousGate) Step(ctx context.Context, ws string, state State, event json.RawMessage) (json.RawMessage, error) {
	if state.Phase() != "gate" {
		return g.DemoFactory.Step(ctx, ws, state, event)
	}
	var p struct{ GateKey string }
	raw, _ := provenanceOf(ctx)
	json.Unmarshal(raw, &p)
	g.keys <- p.GateKey
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-g.reply:
		return json.Marshal(StepResult{State: state, Agents: []StepAgent{{Handle: "finder", Name: "r1/finder-general", Role: "gate"}}})
	}
}

func TestControlDuringSynchronousGate(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	g := synchronousGate{keys: make(chan string, 1), reply: make(chan struct{})}
	r.Factory = g
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	w, err := r.Create(ctx, Workstream{Title: "Review", Repo: "vito/fab", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "gate step running", func() bool { return len(g.keys) > 0 })
	path := "/v1/workstreams/" + w.ID + "/gate-agents"
	body := map[string]string{"handle": "finder", "name": "r1/finder-general"}
	call(t, srv, "POST", path, body, 409, nil)
	body["key"] = <-g.keys
	call(t, srv, "POST", path, body, 200, nil)
	// A child not listed in the completed result must not be credited.
	call(t, srv, "POST", path, map[string]string{"key": body["key"], "handle": "aborted", "name": body["name"]}, 200, nil)
	if a, _ := r.Store.Agent(ctx, "finder"); !strings.HasPrefix(a.Name, "attempt-") {
		t.Fatalf("premature round attribution: %+v", a)
	}
	call(t, srv, "POST", "/v1/agents/finder/pause", nil, 200, nil)
	if a, _ := r.Store.Agent(ctx, "finder"); a.State != "PAUSED" || a.Waiting || a.Role != "gate" || a.WS != w.ID {
		t.Fatalf("registered finder: %+v", a)
	}
	var sent SendResult
	call(t, srv, "POST", "/v1/agents/finder/send", map[string]any{"text": "finish now", "resume": true}, 200, &sent)
	if sent.Delivery != "QUEUED" || !sent.Resumed {
		t.Fatalf("finder: %+v", sent)
	}
	close(g.reply)
	eventually(t, "gate step finished", func() bool { return lenGateKeys(r) == 0 })
	call(t, srv, "POST", path, body, 409, nil)
	if a, _ := r.Store.Agent(ctx, "finder"); a.Name != "r1/finder-general" {
		t.Fatalf("completed finder: %+v", a)
	}
	if a, _ := r.Store.Agent(ctx, "aborted"); !strings.HasPrefix(a.Name, "attempt-") {
		t.Fatalf("attributed aborted finder: %+v", a)
	}
}

func lenGateKeys(r *Runner) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.gateKeys)
}

// Interrupt two running agents in the real runner loop. A plain send to
// the gate waits for Resume; the awaited reporter gets Send & resume.
// Both must consume the guidance once and settle the original wait.
func TestAPIResumeAwaitedAgents(t *testing.T) {
	d := &DemoAgents{Settle: 300 * time.Millisecond}
	e := newFakeGQL(t, DemoFactory{Agents: d, Reporter: true})
	r, ctx := newTestRunner(t, e)
	r.Agents = d
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	w, err := r.Create(ctx, Workstream{Title: "Resume", Repo: "vito/fab", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	interrupt := func(handle, phase string, combined bool) {
		t.Helper()
		path := "/v1/agents/" + handle
		eventually(t, "waiting on "+handle, func() bool {
			a, err := r.Store.Agent(ctx, handle)
			return err == nil && a.Waiting
		})
		if state, _ := d.State(ctx, handle); state != "RUNNING" {
			t.Fatalf("before interrupt: %s", state)
		}
		call(t, srv, "POST", path+"/pause", nil, 200, nil)
		const guidance = "Skip the running trace and finish from the summary."
		consumed := func() int {
			conv, _ := d.Conversation(ctx, handle)
			n := 0
			for _, m := range conv.Messages {
				if m.Text == guidance {
					n++
				}
			}
			return n
		}
		var sent SendResult
		call(t, srv, "POST", path+"/send", map[string]any{"text": guidance, "resume": combined}, 200, &sent)
		if sent.Ref != "#1" || sent.Delivery != "QUEUED" || sent.Resumed != combined || sent.ResumeError != "" {
			t.Fatalf("send: %+v", sent)
		}
		if !combined {
			if a, _ := r.Store.Agent(ctx, handle); a.State != "PAUSED" || !a.Waiting || consumed() != 0 {
				t.Fatalf("plain send disturbed the pause: %+v", a)
			}
			// A stale tab's second Pause must not discard the pending mail.
			call(t, srv, "POST", path+"/pause", nil, 200, nil)
			call(t, srv, "POST", path+"/resume", nil, 200, nil)
		}
		if a, _ := r.Store.Agent(ctx, handle); a.State != "RUNNING" || !a.Waiting || phaseOf(t, r, w.ID) != phase {
			t.Fatalf("not running in %s on the same wait: %+v", phase, a)
		}
		eventually(t, handle+" settled", func() bool { a, _ := r.Store.Agent(ctx, handle); return !a.Waiting })
		if n := consumed(); n != 1 {
			t.Fatalf("%s consumed guidance %d times", handle, n)
		}
	}
	interrupt("DEMO-resume-gate-2", "gate", false)
	eventually(t, "gate question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	if _, err := r.Answer(ctx, w.ID+":Q-1", "B"); err != nil {
		t.Fatal(err)
	}
	interrupt("DEMO-resume-report-3", "deliver", true)
	eventually(t, "report saved", func() bool { reports, _ := r.Store.Reports(ctx, w.ID); return len(reports) == 1 })
	if agents, _ := r.Store.Agents(ctx, w.ID); len(agents) != 3 || phaseOf(t, r, w.ID) != "deliver" {
		t.Fatalf("unexpected rebuild: %+v", agents)
	}
}

// The engine suspends mailbox draining before its canceled turn unwinds.
// A second interrupt here would delete the message from DemoAgents.queued.
type slowInterrupt struct {
	*DemoAgents
	unwinding bool
}

func (a *slowInterrupt) State(ctx context.Context, handle string) (string, error) {
	state, err := a.DemoAgents.State(ctx, handle)
	if state == "PAUSED" && a.unwinding {
		return "RUNNING", nil
	}
	return state, err
}

func TestPauseWhileInterruptUnwinds(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	a := &slowInterrupt{DemoAgents: &DemoAgents{Settle: time.Hour}, unwinding: true}
	r.Agents = a
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, err := r.Create(ctx, Workstream{Title: "Interrupt", Repo: "vito/fab", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	const h = "DEMO-interrupt-builder-1"
	eventually(t, "builder", func() bool { row, err := r.Store.Agent(ctx, h); return err == nil && row.Waiting })
	if st, err := r.PauseAgent(ctx, h); st != "RUNNING" || err != nil {
		t.Fatalf("interrupt: %q %v", st, err)
	}
	if sent, err := r.Send(ctx, h, "corrective input", false); err != nil || sent.Delivery != "QUEUED" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	if st, err := r.PauseAgent(ctx, h); st != "RUNNING" || err != nil {
		t.Fatalf("second pause: %q %v", st, err)
	}
	a.unwinding = false
	srv := httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	var state struct{ State string }
	call(t, srv, "GET", "/v1/agents/"+h+"/state", nil, 200, &state)
	if state.State != "PAUSED" {
		t.Fatal(state)
	}
	if _, err := r.ResumeAgent(ctx, h); err != nil {
		t.Fatal(err)
	}
	conv, _ := a.Conversation(ctx, h)
	if len(conv.Messages) != 3 || conv.Messages[2].Text != "corrective input" {
		t.Fatalf("lost guidance: %+v", conv)
	}
	if st, err := r.PauseAgent(ctx, h); st != "PAUSED" || err != nil {
		t.Fatalf("new pause: %q %v", st, err)
	}
	feed, _ := r.Store.Feed(ctx, w.ID, 0, 100)
	n := 0
	for _, f := range feed {
		if f.Type == "agent.paused" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("want two distinct interrupts, got %d", n)
	}
}

func TestControlAfterDisconnect(t *testing.T) {
	_, r, e := apiServerWith(t)
	ctx := context.Background()
	w, err := r.Create(ctx, Workstream{Title: "Disconnected", Repo: "vito/fab", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "gate question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	const h = "DEMO-disconnected-gate-2"
	for _, fail := range []bool{false, true} {
		if _, err := r.PauseAgent(ctx, h); err != nil {
			t.Fatal(err)
		}
		req, disconnect := context.WithCancel(ctx)
		defer disconnect()
		e.mu.Lock()
		e.failResume, e.onReceipt = fail, disconnect
		e.mu.Unlock()
		result, err := r.Send(req, h, "finish now", true)
		if err != nil || req.Err() == nil || result.Resumed == fail || (result.ResumeError != "") != fail {
			t.Fatalf("disconnect: %+v, %v", result, err)
		}
	}
	feed, _ := r.Store.Feed(ctx, w.ID, 0, 100)
	var events []string
	for _, f := range feed {
		if strings.Contains(string(f.Data), `"by":"you"`) {
			events = append(events, f.Type)
		}
	}
	if got := strings.Join(events, " "); got != "agent.paused agent.sent agent.resumed agent.paused agent.sent agent.resume-failed" {
		t.Fatalf("disconnect feed: %s", got)
	}
}

func TestDeleteDrainsAgentActions(t *testing.T) {
	for _, combined := range []bool{false, true} {
		_, r, e := apiServerWith(t)
		ctx := context.Background()
		w, err := r.Create(ctx, Workstream{Title: "Deleting", Repo: "vito/fab", Base: "main"})
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, "gate question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
		const h = "DEMO-deleting-gate-2"
		if _, err := r.PauseAgent(ctx, h); err != nil {
			t.Fatal(err)
		}
		p, err := r.PreviewDelete(ctx, "workstream", w.ID)
		if err != nil {
			t.Fatal(err)
		}
		hold := make(chan struct{})
		e.mu.Lock()
		e.onReceipt = func() {
			select {
			case <-hold:
			case <-time.After(4 * time.Second):
			}
		}
		e.mu.Unlock()
		sent := make(chan error, 1)
		go func() {
			_, err := r.Send(ctx, h, "deleted text", combined)
			sent <- err
		}()
		eventually(t, "reading receipt", func() bool { return e.callsTo("control", "ref delivery") == 1 })
		deleted := make(chan error, 1)
		go func() {
			_, err := r.Delete(ctx, "workstream", w.ID, DeleteOptions{Token: p.Token})
			deleted <- err
		}()
		eventually(t, "deletion started", func() bool { return r.isDeleting(w.ID) })
		if _, err := r.StopAgent(ctx, "DEMO-deleting-builder-1"); err != errAgentBusy || e.callsTo("control", "stop(kill:") != 0 {
			t.Fatalf("control during deletion: %v", err)
		}
		close(hold)
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		if err := <-deleted; err != nil {
			t.Fatal(err)
		}
		if state, _ := r.Agents.State(ctx, h); state != "STOPPED" {
			t.Fatalf("agent left %s", state)
		}
		if feed, err := r.Store.Feed(ctx, w.ID, 0, 100); err != nil || len(feed) != 1 || feed[0].Type != "deleted" {
			t.Fatalf("feed after deletion: %+v %v", feed, err)
		}
	}
}

func TestAPIResumeFailures(t *testing.T) {
	srv, r, e := apiServerWith(t)
	ctx := context.Background()
	w, err := r.Create(ctx, Workstream{Title: "Retry", Repo: "vito/fab", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "gate question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	const h = "DEMO-retry-gate-2"
	const path = "/v1/agents/" + h
	input := map[string]any{"text": "finish now", "resume": true}
	call(t, srv, "POST", "/v1/agents/unknown/resume", nil, 404, nil)
	call(t, srv, "POST", path+"/pause", nil, 200, nil)
	// The ledger still says PAUSED. Don't let a stale page retry or restart.
	for _, state := range []string{"FAILED", "STOPPED", "RUNNING", "IDLE"} {
		e.mu.Lock()
		e.agents[h] = state
		e.mu.Unlock()
		call(t, srv, "POST", path+"/resume", nil, 409, nil)
		call(t, srv, "POST", path+"/send", input, 409, nil)
	}
	e.mu.Lock()
	e.agents[h], e.failResume = "PAUSED", true
	e.mu.Unlock()
	var sent SendResult
	call(t, srv, "POST", path+"/send", input, 200, &sent)
	if sent.Ref != "#1" || sent.Delivery != "QUEUED" || sent.Resumed || !strings.Contains(sent.ResumeError, "retry Resume without sending again") {
		t.Fatalf("partial failure: %+v", sent)
	}
	e.mu.Lock()
	e.failResume = false
	e.mu.Unlock()
	var res struct{ State string }
	call(t, srv, "POST", path+"/resume", nil, 200, &res)
	if res.State != "IDLE" || e.callsTo("control", "{ resume }") != 2 || e.callsTo("control", "send(") != 1 {
		t.Fatalf("retry state %s, calls %+v", res.State, e.calls)
	}
	feed, _ := r.Store.Feed(ctx, w.ID, 0, 100)
	var events []string
	for _, f := range feed {
		if strings.Contains(string(f.Data), `"by":"you"`) && strings.Contains(string(f.Data), h) {
			events = append(events, f.Type)
			if f.Type == "agent.sent" && !strings.Contains(string(f.Data), `"delivery":"QUEUED"`) {
				t.Errorf("missing delivery: %s", f.Data)
			}
		}
	}
	if got := strings.Join(events, " "); got != "agent.paused agent.sent agent.resume-failed agent.resumed" {
		t.Errorf("feed: %s", got)
	}

	// An interrupt that discarded the message is not an unknown outcome.
	e.mu.Lock()
	e.discardMail = true
	e.mu.Unlock()
	var discarded SendResult
	call(t, srv, "POST", path+"/send", map[string]string{"text": "lost"}, 200, &discarded)
	if discarded.Ref != "#1" || !strings.Contains(discarded.DeliveryError, "before consuming") {
		t.Fatalf("discarded: %+v", discarded)
	}
	e.mu.Lock()
	e.discardMail = false
	e.mu.Unlock()

	// An unreadable receipt doesn't undo acceptance. A state change during
	// that read must still guard the second half of Send & resume.
	call(t, srv, "POST", path+"/pause", nil, 200, nil)
	e.mu.Lock()
	e.failReceipt = true
	e.mu.Unlock()
	var unknown SendResult
	call(t, srv, "POST", path+"/send", input, 200, &unknown)
	if unknown.Ref != "#1" || unknown.DeliveryError != "" || unknown.Delivery != "" || !unknown.Resumed || e.callsTo("control", "{ resume }") != 3 {
		t.Errorf("delivery resolver timed out: %+v", unknown)
	}
	call(t, srv, "POST", path+"/pause", nil, 200, nil)
	e.mu.Lock()
	e.afterSend = "STOPPED"
	e.mu.Unlock()
	var changed SendResult
	call(t, srv, "POST", path+"/send", input, 200, &changed)
	if changed.Ref != "#1" || changed.DeliveryError != "" || changed.Delivery != "" || changed.Resumed || !strings.Contains(changed.ResumeError, "STOPPED") || e.callsTo("control", "{ resume }") != 3 {
		t.Errorf("stopped during send: %+v", changed)
	}
}

// Pause and Stop reach the engine as pause(interrupt: true) and
// stop(kill: true), are logged as yours, and record the state they leave
// the agent in. Stopping the builder the workstream waits on fails it
// with a retry question; Retry starts a new builder.
func TestAPIPauseAndStop(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	const h = "DEMO-pause-me-builder-1"
	settle := make(chan struct{})
	r.Agents = &blockingAgents{Agents: r.Agents, block: map[string]chan struct{}{h: settle}}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Pause me", "repo": "vito/fab"}, 201, &created)
	id := created.Workstream.ID
	eventually(t, "waiting on the builder", func() bool { a, err := r.Store.Agent(ctx, h); return err == nil && a.Waiting })

	var res struct{ State string }
	call(t, srv, "POST", "/v1/agents/"+h+"/pause", map[string]string{}, 200, &res)
	if a, _ := r.Store.Agent(ctx, h); res.State != "PAUSED" || a.State != "PAUSED" || !a.Waiting {
		t.Errorf("paused: answered %q, recorded %+v", res.State, a)
	}
	if e.callsTo("control", "pause(interrupt: true)") != 1 {
		t.Errorf("pause calls: %+v", e.calls)
	}
	if phaseOf(t, r, id) != "build" {
		t.Errorf("a pause moved the workstream to %s", phaseOf(t, r, id))
	}

	call(t, srv, "POST", "/v1/agents/"+h+"/stop", map[string]string{}, 200, &res)
	if res.State != "STOPPED" || e.callsTo("control", "stop(kill: true)") != 1 {
		t.Errorf("stopped: answered %q; calls %+v", res.State, e.calls)
	}
	close(settle) // its wait returns, as the engine's does once it stops
	var d wsDetail
	eventually(t, "failed asking to retry", func() bool {
		call(t, srv, "GET", "/v1/workstreams/"+id, nil, 200, &d)
		return d.Workstream.Phase == "failed" && len(d.Questions) == 1 && d.Questions[0].Open()
	})
	if q := d.Questions[0]; q.Kind != "failed" || !strings.Contains(q.Text, "STOPPED") {
		t.Errorf("question %+v", q)
	}
	var paused, stopped bool
	for _, f := range d.Log {
		paused = paused || f.Type == "agent.paused" && strings.Contains(string(f.Data), `"by":"you"`) && strings.Contains(string(f.Data), h)
		stopped = stopped || f.Type == "agent.stopped" && strings.Contains(string(f.Data), `"by":"you"`) && strings.Contains(string(f.Data), h)
	}
	if !paused || !stopped {
		t.Errorf("logged paused %v, stopped %v", paused, stopped)
	}

	call(t, srv, "POST", "/v1/questions/"+d.Questions[0].ID+"/answer", map[string]string{"answer": "Retry"}, 200, nil)
	eventually(t, "a new builder", func() bool {
		_, err := r.Store.Agent(ctx, "DEMO-pause-me-builder-2")
		return err == nil
	})

	call(t, srv, "POST", "/v1/agents/nope/pause", map[string]string{}, 404, nil)
	call(t, srv, "POST", "/v1/agents/nope/stop", map[string]string{}, 404, nil)
	// The engine's refusal (its session is gone, say) is the answer.
	e.lose(h)
	var bad struct{ Error string }
	call(t, srv, "POST", "/v1/agents/"+h+"/pause", map[string]string{}, 502, &bad)
	if !strings.Contains(bad.Error, "no live agent") {
		t.Errorf("error %q", bad.Error)
	}
}

// Another web page can't write: no CORS-simple content types, no foreign
// origins.
func TestAPIRefusesCrossSiteWrites(t *testing.T) {
	srv, _ := apiServer(t)
	for _, tc := range []struct {
		ct, origin string
		want       int
	}{
		{"text/plain", "", 415},
		{"application/x-www-form-urlencoded", "", 415},
		{"", "", 415},
		{"application/json", "https://evil.example", 403},
		{"application/json", srv.URL, 201},
		{"application/json", "", 201},
	} {
		req, _ := http.NewRequest("POST", srv.URL+"/v1/workstreams", strings.NewReader(`{"title":"x"}`))
		if tc.ct != "" {
			req.Header.Set("Content-Type", tc.ct)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("Content-Type %q Origin %q: %s, want %d", tc.ct, tc.origin, resp.Status, tc.want)
		}
	}
}

// DNS rebinding: a page on attacker.example that re-resolves its name to
// fab's address sends Host and Origin attacker.example, so only a Host
// allowlist stops it, for reads as well as writes.
func TestAPIRefusesRebinding(t *testing.T) {
	_, r := apiServer(t)
	srv := httptest.NewServer(AllowHosts(Handler(r.Store, r), []string{"fab.tail2c9e.ts.net"}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		method, path, host string
		want               int
	}{
		{"GET", "/v1/workstreams", "attacker.example:7070", 403},
		{"POST", "/v1/workstreams", "attacker.example:7070", 403},
		{"GET", "/", "attacker.example", 403},
		{"GET", "/v1/workstreams", "localhost:7070", 200},
		{"GET", "/v1/workstreams", "127.0.0.1:7070", 200},
		{"GET", "/v1/workstreams", "[::1]:7070", 200},
		{"GET", "/v1/workstreams", "100.64.1.2:7070", 200},
		{"GET", "/v1/workstreams", "FAB.tail2c9e.ts.net", 200},
		{"POST", "/v1/workstreams", "localhost:7070", 201},
	} {
		req, _ := http.NewRequest(tc.method, srv.URL+tc.path, strings.NewReader(`{"title":"x"}`))
		req.Host = tc.host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+tc.host)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s Host %s: %s, want %d", tc.method, tc.path, tc.host, resp.Status, tc.want)
		}
	}
}

func TestAPIEvents(t *testing.T) {
	srv, r := apiServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// From now: only what happens after connecting.
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Scan() // retry:
	if _, err := r.Create(ctx, Workstream{Title: "Live"}); err != nil {
		t.Fatal(err)
	}
	var lastID string
	types := map[string]bool{}
	for sc.Scan() && !types["transition"] {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "id: "); ok {
			lastID = v
		}
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			types[v] = true
		}
	}
	for _, want := range []string{"workstream.created", "event", "step", "transition"} {
		if !types[want] {
			t.Errorf("no %s event; got %v", want, types)
		}
	}
	cancel()

	// Resuming from a cursor replays only what came after it.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	req, _ = http.NewRequestWithContext(ctx2, "GET", srv.URL+"/v1/events", nil)
	req.Header.Set("Last-Event-ID", lastID)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	sc = bufio.NewScanner(resp2.Body)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "id: "); ok {
			got, _ := strconv.Atoi(v)
			last, _ := strconv.Atoi(lastID)
			if got <= last {
				t.Errorf("replayed %s at cursor %s", v, lastID)
			}
			break
		}
	}
}
