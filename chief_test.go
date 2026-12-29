package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// Only the existing session may be used during recovery. No new seed,
// send, or automatic resume, even without a receipt.
type adoptedChief struct {
	name     string
	client   *Client
	released atomic.Bool
}

func (s *adoptedChief) HeldNames() []string { return []string{s.name} }
func (s *adoptedChief) HeldSession(name string) (*Client, HolderInfo, bool) {
	return s.client, HolderInfo{}, name == s.name && s.client != nil
}
func (s *adoptedChief) Session(context.Context, string) (*Client, error) {
	panic("unexpected session start")
}
func (s *adoptedChief) Release(name string) {
	if name == s.name {
		s.released.Store(true)
	}
}

func TestChiefReattach(t *testing.T) {
	for _, mode := range []string{"live", "lost", "unconfirmed", "before resume", "failed"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path := filepath.Join(t.TempDir(), "fab.db")
			st, err := OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			id, err := st.accept(ctx, "", "check", "model", false)
			if err != nil {
				t.Fatal(err)
			}
			history, err := st.thread(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			x := history.latest()
			if mode != "unconfirmed" {
				x.Handle = "known"
			}
			if err := st.checkpoint(ctx, x); err != nil {
				t.Fatal(err)
			}
			st.Close()
			st, err = OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var resumed, refused atomic.Bool
			var reads atomic.Int32
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var q struct {
					Query     string
					Variables struct{ H string }
				}
				json.NewDecoder(r.Body).Decode(&q)
				if mode == "unconfirmed" || q.Variables.H != "known" {
					t.Errorf("unexpected query: %+v", q)
				}
				switch {
				case strings.Contains(q.Query, " state "):
					state := "PAUSED"
					if mode == "failed" {
						state = "FAILED"
					}
					if mode == "live" && reads.Load() == 0 {
						state = "RUNNING"
					}
					if resumed.Load() || mode == "before resume" {
						state = "IDLE"
					}
					fmt.Fprintf(w, `{"data":{"agent":{"state":%q}}}`, state)
				case q.Query == chiefMessages:
					if reads.Add(1) == 1 && mode == "live" {
						http.Error(w, "temporary error", 503)
						return
					}
					reply := ""
					if mode == "failed" {
						reply = `,{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","toolName":"brief","callId":"1"}]},
							{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"1","text":"saved"}]}`
					}
					if resumed.Load() {
						reply += `,{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"done"}]}`
					}
					fmt.Fprintf(w, `{"data":{"agent":{"messages":[{"role":"USER","content":[{"kind":"TEXT","text":"check"}]}%s]}}}`, reply)
				case strings.Contains(q.Query, " error "):
					fmt.Fprint(w, `{"data":{"agent":{"error":"stream error: stream ID 39; INTERNAL_ERROR; received from peer\nprovider details"}}}`)
				case q.Query == resumeQuery && mode == "failed" && !refused.Swap(true):
					fmt.Fprint(w, `{"errors":[{"message":"acquire resumed agent client scope: refused"}]}`)
				case q.Query == resumeQuery && (mode == "live" || mode == "failed") && !resumed.Swap(true):
					fmt.Fprint(w, `{"data":{}}`)
				default:
					t.Errorf("unexpected write %s", q.Query)
				}
			}))
			defer engine.Close()
			sessions := &adoptedChief{name: x.session()}
			if mode != "lost" {
				sessions.client = &Client{BaseURL: engine.URL}
			}
			runner := &Runner{Store: st, Sessions: sessions, PollInterval: -1, Chief: EngineChief{Store: st, Factory: &EngineFactory{Sessions: sessions}}}
			if err := runner.Start(ctx); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(Handler(st, runner))
			defer srv.Close()
			url := chats + "/" + id
			if mode == "live" {
				// No service tunnel on restart. Reject new inputs but
				// observe, resume and retire the existing holder.
				call(t, srv, "POST", chats, map[string]string{"text": "new"}, 503, nil)
				chatState(t, srv, url, "paused")
				if reads.Load() != 2 || sessions.released.Load() {
					t.Fatal("did not recover from transient read failure")
				}
				if resumed.Load() {
					t.Fatal("resumed on restart")
				}
				call(t, srv, "POST", url+"/resume", nil, 200, nil)
				if d := chatState(t, srv, url, "idle"); len(d.Messages) != 2 || d.Messages[1].Text != "done" {
					t.Fatal(d)
				}
			} else if mode == "failed" {
				d := chatState(t, srv, url, "failed")
				if d.Error != "stream error: stream ID 39; INTERNAL_ERROR; received from peer\nprovider details" || sessions.released.Load() {
					t.Fatal(d)
				}
				call(t, srv, "POST", url+"/retry", map[string]string{"failedAt": "stale"}, 409, nil)
				retry := map[string]string{"failedAt": d.Conversation.UpdatedAt}
				call(t, srv, "POST", url+"/retry", retry, 202, nil)
				denied := chatState(t, srv, url, "failed")
				if !strings.Contains(denied.Error, "acquire resumed agent client scope: refused") || !strings.HasSuffix(denied.Error, d.Error) || resumed.Load() {
					t.Fatal(denied)
				}
				call(t, srv, "POST", url+"/retry", retry, 409, nil)
				retry["failedAt"] = denied.Conversation.UpdatedAt
				call(t, srv, "POST", url+"/retry", retry, 202, nil)
				call(t, srv, "POST", url+"/retry", retry, 409, nil)
				if d := chatState(t, srv, url, "idle"); d.Error != "" || len(d.Messages) != 4 || d.Messages[2].Blocks[0].Text != "saved" || d.Messages[3].Text != "done" {
					t.Fatal(d)
				}
			} else {
				chatState(t, srv, url, "interrupted")
			}
			eventually(t, "retired", sessions.released.Load)
		})
	}
}

func TestFailedChiefRetention(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.accept(ctx, "", "check", "", false)
	if err != nil {
		t.Fatal(err)
	}
	x := turn{threadSummary: threadSummary{ID: id, State: "failed"}, Number: 1, Handle: "held"}
	sessions := &adoptedChief{name: x.session()}
	r := &Runner{Store: st, Sessions: sessions, ctx: ctx}
	req := proposalRequest{Turn: 1, Note: NoteInput{ID: "/atlas/export", Kind: "TASK", Text: "Export"}}
	p, err := r.changeProposal(ctx, id, "propose", req)
	if err != nil {
		t.Fatal(err)
	}
	fail := func() turn {
		t.Helper()
		if err := st.checkpoint(ctx, x); err != nil {
			t.Fatal(err)
		}
		h, err := st.thread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return h.latest()
	}
	first := fail()
	if err := st.retryTurn(ctx, first, true); err != nil {
		t.Fatal(err)
	}
	second := fail()
	r.releaseFailedChief(id, 1, first.LastFailedAt)
	if sessions.released.Load() {
		t.Fatal("first timer released a later failure")
	}
	req.Version = p.Version
	if _, err := r.changeProposal(ctx, id, "dismiss", req); err != nil {
		t.Fatal(err)
	}
	list, err := st.threads(ctx)
	if err != nil || list[0].UpdatedAt <= second.LastFailedAt || list[0].LastFailedAt != second.LastFailedAt {
		t.Fatalf("recovery after review: %+v %v", list, err)
	}
	r.releaseFailedChief(id, 1, second.LastFailedAt)
	if !sessions.released.Load() {
		t.Fatal("proposal review prevented holder expiry")
	}
}

func TestRetryWithoutHolderKeepsCorrection(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.accept(ctx, "", "Start the export workstream", "", true)
	if err != nil {
		t.Fatal(err)
	}
	correction := textMessage("USER", "Actually do not start it")
	correction.SendIndex, correction.SendState = 1, "confirmed"
	x := turn{threadSummary: threadSummary{ID: id, State: "failed"}, Number: 1, Handle: "gone",
		Output: []AgentMessage{correction}, Followups: []followup{{Text: correction.Text}, {Text: "unconfirmed"}}}
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: st, Chief: DemoChief{}, ctx: ctx}
	srv := httptest.NewServer(Handler(st, r))
	defer srv.Close()
	url := chats + "/" + id
	d := chatState(t, srv, url, "failed")
	call(t, srv, "POST", url+"/retry", map[string]string{"failedAt": d.Conversation.UpdatedAt}, 202, nil)
	chatState(t, srv, url, "idle")
	history, err := st.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	seed := history.replay()
	if len(seed) != 5 || seed[1].Text != correction.Text || seed[3].Role != "USER" ||
		!strings.Contains(seed[3].Text, "corrections and cancellations") || strings.Contains(seed[3].Text, seed[0].Text) {
		t.Fatalf("retry reordered or lost instructions: %+v", seed)
	}
}

// The retained agent of a failed turn has the old model. Choosing another
// must not let Retry resume it, even though its session is still held.
func TestChooseModelAfterFailure(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	first := modelChoice{Model: "example", Provider: "local", Effort: "low"}
	id, err := st.acceptTurn(ctx, "", "check", newTurn{modelChoice: first}, true)
	if err != nil {
		t.Fatal(err)
	}
	x := turn{threadSummary: threadSummary{ID: id, State: "failed"}, Number: 1, Handle: "held"}
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	sessions := &adoptedChief{name: x.session(), client: &Client{}}
	r := &Runner{Store: st, Sessions: sessions, Chief: DemoChief{}, ctx: ctx}
	srv := httptest.NewServer(Handler(st, r))
	defer srv.Close()
	url := chats + "/" + id
	failed := chatState(t, srv, url, "failed")

	call(t, srv, "POST", url+"/model", first, 200, nil)
	if h, err := st.thread(ctx, id); err != nil || h.latest().Handle != "held" || sessions.released.Load() {
		t.Fatal("saving the same choice dropped the failed step", h, err)
	}
	next := modelChoice{Model: "gpt-5", Provider: "openrouter"}
	call(t, srv, "POST", url+"/model", next, 200, nil)
	if h, err := st.thread(ctx, id); err != nil || h.latest().Handle != "" || !sessions.released.Load() {
		t.Fatal("kept the agent with the old model", h, err)
	}
	call(t, srv, "POST", url+"/retry", map[string]string{"failedAt": failed.Conversation.UpdatedAt}, 202, nil)
	d := chatState(t, srv, url, "idle")
	h, err := st.thread(ctx, id)
	if err != nil || len(h) != 2 || h[0].modelChoice != first || h[1].modelChoice != next || d.Conversation.modelChoice != next {
		t.Fatal(d, h, err)
	}
}

type launchFailure struct{ DemoChief }

func (c launchFailure) open(ctx context.Context, t thread, attach bool) (chiefTurn, chiefSeed, error) {
	if len(t) == 1 {
		return nil, chiefSeed{}, fmt.Errorf("cannot query field <chief> on module")
	}
	return c.DemoChief.open(ctx, t, attach)
}

type stalledRelease struct {
	NoSessions
	started, unblock chan struct{}
}

func (s stalledRelease) Release(name string) {
	if strings.HasSuffix(name, "-1") {
		close(s.started)
		<-s.unblock
	}
}

func TestChiefRetryLaunch(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sessions := stalledRelease{started: make(chan struct{}), unblock: make(chan struct{})}
	defer close(sessions.unblock)
	r := &Runner{Store: st, Chief: launchFailure{}, Sessions: sessions, ctx: t.Context()}
	srv := httptest.NewServer(Handler(st, r))
	defer srv.Close()
	var accepted threadDetail
	call(t, srv, "POST", chats, map[string]any{"text": "check", "model": "example", "provider": "local", "effort": "low", "uploads": []ImageUpload{screenshot(t, 3)}}, 202, &accepted)
	url := chats + "/" + accepted.Conversation.ID
	failed := chatState(t, srv, url, "failed")
	if failed.Error != "cannot query field <chief> on module" {
		t.Fatal(failed)
	}
	eventually(t, "launch holder releasing", func() bool {
		select {
		case <-sessions.started:
			return true
		default:
			return false
		}
	})
	retry := map[string]string{"failedAt": failed.Conversation.UpdatedAt}
	call(t, srv, "POST", url+"/retry", retry, 202, nil)
	d := chatState(t, srv, url, "idle")
	if d.Error != "" || d.Conversation.modelChoice != (modelChoice{Model: "example", Provider: "local", Effort: "low"}) ||
		len(d.Messages) != 3 || d.Messages[0].TurnState != "failed" ||
		d.Messages[1].Text != "check" || len(d.Messages[1].Images) != 1 || d.Messages[1].Images[0].ID != d.Messages[0].Images[0].ID {
		t.Fatal(d)
	}
	call(t, srv, "POST", url+"/retry", retry, 409, nil)
}

// While a step runs, accept a send even if the preceding reply wins
// the race. A transient IDLE with that reply must not retire the holder.
func TestChiefSendAtCompletion(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.accept(ctx, "", "repeat", "", false)
	if err != nil {
		t.Fatal(err)
	}
	x := turn{threadSummary: threadSummary{ID: id, State: "running"}, Number: 1, Handle: "live"}
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var sends, idle atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Query     string
			Variables struct{ H, M, ID string }
		}
		json.NewDecoder(r.Body).Decode(&q)
		switch {
		case strings.Contains(q.Query, " state "):
			state := "RUNNING"
			if sends.Load() > 0 {
				idle.Add(1)
				state = "IDLE"
			}
			fmt.Fprintf(w, `{"data":{"agent":{"state":%q}}}`, state)
		case q.Query == chiefMessages:
			msgs := `{"role":"USER","content":[{"kind":"TEXT","text":"repeat"}]}`
			if idle.Load() >= 1 {
				msgs += `,{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"first reply"}]}`
			}
			if idle.Load() >= 2 {
				msgs += `,{"role":"USER","content":[{"kind":"TEXT","text":"repeat"}]},{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"next reply"}]}`
			}
			fmt.Fprintf(w, `{"data":{"agent":{"messages":[%s]}}}`, msgs)
		case strings.Contains(q.Query, "send(message:") && q.Variables.H == "live" && q.Variables.M == "repeat":
			h, err := st.thread(ctx, id)
			if err != nil || len(h.latest().Followups) != 1 || h.latest().Followups[0].Text != "repeat" {
				t.Error("send before durable intent")
			}
			sends.Add(1)
			fmt.Fprint(w, `{"data":{"agent":{"send":"msg"}}}`)
		case q.Variables.ID == "msg" && !strings.Contains(q.Query, "delivery"):
			fmt.Fprint(w, `{"data":{"node":{"ref":"#7"}}}`)
		default:
			t.Errorf("unexpected query %s", q.Query)
		}
	}))
	defer engine.Close()
	sessions := &adoptedChief{name: x.session(), client: &Client{BaseURL: engine.URL}}
	srv, stop := chatServer(t, path, EngineChief{Factory: &EngineFactory{FabPort: 7070, Sessions: sessions}, Store: st})
	url := chats + "/" + id
	call(t, srv, "POST", url+"/messages", map[string]string{"text": "repeat"}, 202, nil)
	d := chatState(t, srv, url, "idle")
	stop()
	if sends.Load() != 1 || len(d.Messages) != 4 || d.Messages[1].Text != "first reply" || d.Messages[2].SendState != "confirmed" || d.Messages[2].Ref != "#7" || d.Messages[3].Text != "next reply" {
		t.Fatal(d)
	}
}

func TestChiefQueueRestoreAndWaitingReads(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ws := chiefPrefix + "restore"
	p := Prompt{ID: "card", Type: "boolean", Message: "question", Boolean: &PromptBoolean{}}
	if _, err := st.AddPrompt(ctx, ws, p); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err = OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var lists, reads atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/query" {
			var q struct{ Query string }
			json.NewDecoder(r.Body).Decode(&q)
			if q.Query == chiefMessages {
				reads.Add(1)
				fmt.Fprint(w, `{"data":{"agent":{"messages":[{"role":"USER","content":[{"kind":"TEXT","text":"check"}]}]}}}`)
				return
			}
			fmt.Fprint(w, `{"data":{"agent":{"state":"RUNNING"}}}`)
			return
		}
		if r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if lists.Add(1) == 1 {
			http.Error(w, "transient", 503)
			return
		}
		writeJSON(w, 200, map[string]any{"prompts": []Prompt{p}})
	}))
	defer engine.Close()
	c := &engineTurn{client: &Client{BaseURL: engine.URL}, store: st, name: ws, input: "check"}
	r := &Runner{Store: st, Prompts: DemoPrompts{}}
	done := make(chan struct{})
	go func() { defer close(done); r.followPromptQueue(ctx, ws, c.client, HolderInfo{}) }()
	defer func() { cancel(); <-done }()
	eventually(t, "private card restored", func() bool { card, err := st.PromptByID(ctx, ws, p.ID); return err == nil && card.Message == p.Message })
	if lists.Load() != 2 {
		t.Fatal("expected one retry")
	}
	for range 3 {
		if state, _, err := c.observe(ctx); err != nil || state != "waiting" {
			t.Fatal(state, err)
		}
	}
	if reads.Load() != 1 {
		t.Fatal("downloaded blocked history again")
	}
	yes := true
	if _, err := r.AnswerPrompt(ctx, ws, p.ID, PromptAnswer{Boolean: &yes}); err != nil {
		t.Fatal(err)
	}
	if state, _, err := c.observe(ctx); err != nil || state != "running" || reads.Load() != 2 {
		t.Fatal("did not refresh after resolution", state, err)
	}
}

func TestChiefParkedReads(t *testing.T) {
	var reads, sends atomic.Int32
	var finished atomic.Bool
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Query string }
		json.NewDecoder(r.Body).Decode(&q)
		if q.Query == chiefMessages {
			reads.Add(1)
			fmt.Fprint(w, `{"data":{"agent":{"messages":[{"role":"USER","content":[{"kind":"TEXT","text":"check"}]}]}}}`)
			return
		}
		if strings.Contains(q.Query, "send(message:") {
			sends.Add(1)
			fmt.Fprint(w, `{"data":{"agent":{"send":"msg"}}}`)
			return
		}
		if strings.Contains(q.Query, "on AgentMessage") {
			fmt.Fprintf(w, `{"data":{"node":{"ref":"#%d"}}}`, sends.Load())
			return
		}
		state := "PAUSED"
		if finished.Load() {
			state = "FAILED"
		}
		fmt.Fprintf(w, `{"data":{"agent":{"state":%q}}}`, state)
	}))
	defer engine.Close()
	c := &engineTurn{client: &Client{BaseURL: engine.URL}, input: "check"}
	if state, _, err := c.observe(t.Context()); err != nil || state != "paused" {
		t.Fatal(state, err)
	}
	var queued []followup
	for i := range 3 {
		ref := c.send(t.Context(), "wait")
		if ref != fmt.Sprintf("#%d", i+1) {
			t.Fatal(ref)
		}
		queued = append(queued, followup{Text: "wait", Ref: ref})
		if state, _, err := c.observe(t.Context(), queued...); err != nil || state != "paused" {
			t.Fatal(state, err)
		}
	}
	if reads.Load() != 1 || chiefPollInterval("paused") <= chiefPollInterval("running") {
		t.Fatal("parked agent polled in full")
	}
	finished.Store(true)
	if state, _, err := c.observe(t.Context()); err != nil || state != "failed" || reads.Load() != 2 {
		t.Fatal("missing settled read", state, err)
	}
}

func TestChiefModule(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Query string }
		json.NewDecoder(r.Body).Decode(&q)
		if strings.Contains(q.Query, "host { service") {
			fmt.Fprint(w, `{"data":{"host":{"service":{"id":"svc"}}}}`)
			return
		}
		if q.Query == chiefRoute {
			fmt.Fprint(w, `{"data":{"agent":{"seed":{"model":"example","provider":"local"}}}}`)
			return
		}
		if !strings.Contains(q.Query, "factory: custom(fab:") {
			t.Errorf("wrong module: %s", q.Query)
		}
		fmt.Fprint(w, `{"data":{"factory":{"chief":"seed"}}}`)
	}))
	defer engine.Close()
	f := &EngineFactory{Module: "custom", FabPort: 7070, Sessions: recordedSession{&Client{BaseURL: engine.URL}}}
	c := EngineChief{Factory: f}
	if _, seed, err := c.open(t.Context(), thread{{Input: "hello", threadSummary: threadSummary{State: "running"}}}, false); err != nil || seed != (chiefSeed{"seed", "example", "local"}) {
		t.Fatal(seed, err)
	}
}

func TestChiefToolData(t *testing.T) {
	var messages []engineMessage
	if err := json.Unmarshal([]byte(`[
 {"role":"USER","content":[{"kind":"TEXT","text":"ok"}]},
 {"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","toolName":"prompts","callId":"a","arguments":"{\"workstream\":\"sample\"}"},{"kind":"TOOL_CALL","toolName":"Timeout","callId":"b","arguments":"{\"tool\":\"secretStatus\"}"}]},
 {"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"a","text":"No pending prompts"},{"kind":"TOOL_RESULT","callId":"b","text":"not configured"}]}]`), &messages); err != nil {
		t.Fatal(err)
	}
	out, err := publicOutput(messages, "ok")
	raw, _ := json.Marshal(out)
	if err != nil || len(out) != 2 || len(out[1].Blocks) != 2 || !strings.Contains(string(raw), "sample") || !strings.Contains(string(raw), "secretStatus") || out[1].Blocks[0].Text != "No pending prompts" || out[1].Blocks[1].Text != "not configured" {
		t.Fatal(string(raw), err)
	}
}

func TestChiefInterruptReceipts(t *testing.T) {
	x := turn{threadSummary: threadSummary{State: "running"}, Input: "start", Followups: []followup{
		{Text: "same", Ref: "#1"}, {Text: "same", Ref: "#2"}, {Text: "lost"},
	}}
	x.markOutstanding("", "requested")
	for _, m := range x.outstanding() {
		if m.SendState != "uncertain" {
			t.Fatal("no acknowledgement yet", m)
		}
	}
	// The first send drained just before the interrupt. A later send
	// arrives while the step is still unwinding and must stay pending.
	var messages []engineMessage
	if err := json.Unmarshal([]byte(`[
 {"role":"USER","content":[{"kind":"TEXT","text":"start"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"same"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"same"}]}
 ]`), &messages); err != nil {
		t.Fatal(err)
	}
	c := engineTurn{input: x.Input}
	var err error
	x.Output, err = c.project(messages[:2], x.Followups)
	if err != nil {
		t.Fatal(err)
	}
	x.Followups = append(x.Followups, followup{Text: "same", Ref: "#3", After: 1})
	x.State = "paused"
	x.markOutstanding("requested", "interrupted")
	d := thread{x}.detail().Messages
	if len(d) != 5 || d[1].SendState != "confirmed" || d[2].SendState != "interrupted" || d[3].SendState != "uncertain" || d[4].SendState != "pending" {
		t.Fatal(d)
	}
	x.State = "idle"
	x.Output, err = c.project(messages, x.Followups)
	if err != nil || len(x.Output) != 2 || x.Output[0].Ref != "#1" || x.Output[1].Ref != "#3" || len((thread{x}).replay()) != 3 {
		t.Fatal(err, x)
	}
}

func TestChiefMissingAttemptAndIdenticalRetry(t *testing.T) {
	var messages []engineMessage
	if err := json.Unmarshal([]byte(`[
 {"role":"USER","content":[{"kind":"TEXT","text":"start"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"include totals"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"exclude tests"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"OK"}]}
 ]`), &messages); err != nil {
		t.Fatal(err)
	}
	x := turn{threadSummary: threadSummary{State: "idle"}, Input: "start", Followups: []followup{
		{Text: "include totals"}, {Text: "include totals", Ref: "#1"}, {Text: "exclude tests", Ref: "#2"},
	}}
	c := engineTurn{input: x.Input}
	var err error
	x.Output, err = c.project(messages, x.Followups)
	if err != nil {
		t.Fatal(err)
	}
	h := thread{x}
	d := h.detail().Messages
	if len(d) != 5 || d[1].SendState != "uncertain" || d[2].Ref != "#1" || d[2].SendState != "confirmed" || d[3].Ref != "#2" || d[3].SendState != "confirmed" {
		t.Fatal(d)
	}
	if r := h.replay(); len(r) != 4 || r[1].Text != "include totals" || r[2].Text != "exclude tests" || r[3].Text != "OK" {
		t.Fatal(r)
	}
	// A retry submitted after the first confirmation cannot claim it.
	x.Followups[1].After = 1
	if out, err := c.project(messages[:2], x.Followups); err != nil || len(out) != 1 || out[0].SendIndex != 1 {
		t.Fatal(out, err)
	}
	// When both attempts arrived, retain both in the dialogue.
	messages = slices.Insert(messages, 1, messages[1])
	if out, err := c.project(messages, x.Followups); err != nil || len(out) != 4 || out[0].SendIndex != 1 || out[1].Ref != "#1" || out[2].Ref != "#2" {
		t.Fatal(out, err)
	}
}

func TestChiefFollowupProjection(t *testing.T) {
	var messages []engineMessage
	if err := json.Unmarshal([]byte(`[
 {"role":"USER","content":[{"kind":"TEXT","text":"same"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"earlier"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"same"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"checking"}]},
 {"role":"SUMMARY","content":[{"kind":"TEXT","text":"same"}]},
 {"role":"USER","origin":{"kind":"EVENT","ref":"#1"},"content":[{"kind":"TEXT","text":"injected"}]},
 {"role":"USER","origin":{"kind":"USER","ref":"#2"},"content":[{"kind":"TEXT","text":"same"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"same"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"done"}]}
 ]`), &messages); err != nil {
		t.Fatal(err)
	}
	c := engineTurn{input: "same", priorInputs: 1}
	x := turn{threadSummary: threadSummary{State: "idle"}, Input: c.input, Followups: []followup{
		{Text: "same"}, {Text: "same", Ref: "#2"}, {Text: "same", Ref: "#3"},
	}}
	out, err := c.project(messages, x.Followups)
	if err != nil || len(out) != 5 || out[0].Text != "checking" || out[1].Role != summaryRole || out[2].Ref != "#2" || out[3].Ref != "#3" || out[4].Text != "done" {
		t.Fatal(out, err)
	}
	x.Output = out
	h := thread{x}
	visible := h.detail().Messages
	if len(visible) != 7 || visible[3].SendState != "uncertain" || visible[4].SendIndex != 2 || len(h.replay()) != 6 {
		t.Fatal(visible, h.replay())
	}
}

func TestChiefPublicOutput(t *testing.T) {
	var messages []engineMessage
	if err := json.Unmarshal([]byte(`[
 {"role":"SYSTEM","content":[{"kind":"TEXT","text":"private system"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"ok"}]},
 {"role":"ASSISTANT","content":[{"kind":"THINKING","text":"synthetic summary","signature":"signed"},{"kind":"TEXT","text":"checking"},{"kind":"TOOL_CALL","callId":"a","toolName":"note","arguments":"{\"id\":\"work/missing\"}"},{"kind":"TOOL_CALL","callId":"b","toolName":"answerPrompt","arguments":"{}"}]},
 {"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"a","errored":true,"text":"not found"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"private injected"}]}
 ]`), &messages); err != nil {
		t.Fatal(err)
	}
	out, err := publicOutput(messages, "ok")
	if err != nil {
		t.Fatal(err)
	}
	history := thread{{threadSummary: threadSummary{State: "interrupted"}, Input: "ok", Output: out}, {threadSummary: threadSummary{State: "running"}, Input: "next"}}
	r := history.replay()
	raw, _ := json.Marshal(r)
	if len(out) != 2 || strings.Contains(string(raw), "private") || len(r) != 6 || r[1].Text != "checking" || r[1].Blocks[0].Signature != "signed" || r[1].Blocks[2].CallID != "a" || !r[2].Blocks[0].Errored || r[3].Blocks[0].CallID != "b" || r[5].Text != "next" {
		t.Fatal(string(raw))
	}
	// A chief read from before the rename is history, not a new tool call.
	if call := r[1].Blocks[2]; call.ToolName != "note" || string(call.Arguments) != string(messages[2].Content[2].Arguments) {
		t.Fatalf("rewritten historical call: %+v", call)
	}
}

func TestChiefQueueProjection(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	w, ev, err := st.CreateWorkstream(ctx, Workstream{Title: "Example", Brief: "Testing", Repo: "vito/fab"})
	if err != nil {
		t.Fatal(err)
	}
	const relay = "The owner answered note example/q.\nQuestion: Format?\nAnswer: CSV\nWith totals."
	state := InitialState(w)
	state["workstream"].(map[string]any)["brief"] = "Testing\n" + relay + "\nLater steer."
	state["gates"] = []any{map[string]any{"report": "Evidence:\n" + relay + "\nNext finding."}}
	raw, _ := json.Marshal(state)
	if err := st.ApplyStep(ctx, ev, raw, StepResult{State: State(raw)}, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.AddFeed(ctx, w.ID, "agent.sent", map[string]string{"text": relay + "\nLater message."}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"pending-card", "closed-card"} {
		if _, err := st.AddPrompt(ctx, w.ID, Prompt{ID: id, Type: "approval", Message: "PRIVATE_QUESTION", Title: "PRIVATE_TITLE", Approval: &PromptApproval{Subject: "PRIVATE_SUBJECT"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.ResolvePrompt(ctx, w.ID, "closed-card", "answered", "you", "PRIVATE_ANSWER", ""); err != nil {
		t.Fatal(err)
	}
	h := Handler(st, &Runner{Store: st})
	for _, path := range []string{"/v1/needs", "/v1/prompts", "/v1/workstreams/" + w.ID, "/v1/workstreams/" + w.ID + "/events"} {
		for _, persistent := range []bool{false, true} {
			req := httptest.NewRequest("GET", path, nil)
			if persistent {
				req.Header.Set("X-Fab-Client", "chief")
				req.Header.Set("X-Fab-Persistent", "1")
			}
			resp := httptest.NewRecorder()
			h.ServeHTTP(resp, req)
			body := resp.Body.String()
			if resp.Code != 200 || !strings.Contains(body, "pending-card") || strings.Contains(body, "PRIVATE_") == persistent {
				t.Fatalf("%s persistent=%t: %s", path, persistent, body)
			}
			if strings.HasPrefix(path, "/v1/workstreams/") {
				message, _ := json.Marshal(relay + "\nLater message.")
				if !strings.Contains(body, string(message)) {
					t.Errorf("%s persistent=%t: incomplete message", path, persistent)
				}
				if path == "/v1/workstreams/"+w.ID && !strings.Contains(body, string(raw)) {
					t.Errorf("persistent=%t: incomplete brief or gate report: %s", persistent, body)
				}
			}
		}
	}
}

func TestChiefPrompt(t *testing.T) {
	ctx := t.Context()
	srv, r := apiServer(t)
	ws := chiefPrefix + "thread-1"
	p := Prompt{ID: "1", Message: "private question", Type: "approval", PersistentKey: "private key", Approval: &PromptApproval{Subject: "private subject", Decisions: []string{"once", "session", "forever"}}}
	p.TraceID, p.SpanID = "0af7651916cd43dd8448eb211c80319c", "b7ad6b7169203331"
	if err := r.Store.PutGrant(ctx, PromptGrant{Key: p.PersistentKey, Decision: "forever"}); err != nil {
		t.Fatal(err)
	}
	if _, _, yes := r.autoAnswer(ctx, ws, p); yes {
		t.Fatal("automatic grant")
	}
	r.promptAdded(ctx, ws, p)
	var needs struct{ Needs []Need }
	call(t, srv, "GET", "/v1/needs", nil, 200, &needs)
	if len(needs.Needs) != 1 || needs.Needs[0].Prompt.Message != p.Message {
		t.Fatal(needs)
	}
	if card := needs.Needs[0].Prompt; card.TraceID != "" || card.SpanID != "" {
		t.Fatal("private prompt included Cloud IDs")
	}
	if _, err := r.Store.ResolvePrompt(ctx, ws, p.ID, "answered", "you", "private answer", ""); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := r.Store.db.QueryRow(`SELECT payload||answer||persistent_key FROM prompts WHERE ws=?`, ws).Scan(&raw); err != nil || strings.Contains(raw, "private") {
		t.Fatal(raw, err)
	}
}
