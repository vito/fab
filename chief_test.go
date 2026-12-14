package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	for _, mode := range []string{"live", "lost", "unconfirmed", "before resume"} {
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
			var resumed atomic.Bool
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
					if resumed.Load() {
						reply = `,{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"done"}]}`
					}
					fmt.Fprintf(w, `{"data":{"agent":{"messages":[{"role":"USER","content":[{"kind":"TEXT","text":"check"}]}%s]}}}`, reply)
				case q.Query == resumeQuery && mode == "live" && !resumed.Swap(true):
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
			} else {
				chatState(t, srv, url, "interrupted")
			}
			eventually(t, "retired", sessions.released.Load)
		})
	}
}

func TestChiefParkedReads(t *testing.T) {
	var reads atomic.Int32
	var finished atomic.Bool
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Query string }
		json.NewDecoder(r.Body).Decode(&q)
		if q.Query == chiefMessages {
			reads.Add(1)
			fmt.Fprint(w, `{"data":{"agent":{"messages":[{"role":"USER","content":[{"kind":"TEXT","text":"check"}]}]}}}`)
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
	for range 3 {
		if state, _, err := c.observe(t.Context()); err != nil || state != "paused" {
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
		if !strings.Contains(q.Query, "factory: custom(fab:") {
			t.Errorf("wrong module: %s", q.Query)
		}
		fmt.Fprint(w, `{"data":{"factory":{"chief":"seed"}}}`)
	}))
	defer engine.Close()
	f := &EngineFactory{Module: "custom", FabPort: 7070, Sessions: recordedSession{&Client{BaseURL: engine.URL}}}
	c := EngineChief{Factory: f}
	if _, handle, err := c.open(t.Context(), thread{{Input: "hello", threadSummary: threadSummary{State: "running"}}}, false); err != nil || handle != "seed" {
		t.Fatal(handle, err)
	}
}

func TestPrivateWrappedCalls(t *testing.T) {
	var messages []engineMessage
	if err := json.Unmarshal([]byte(`[
 {"role":"USER","content":[{"kind":"TEXT","text":"ok"}]},
 {"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","toolName":"answerPrompt","callId":"a","arguments":{"answer":"PRIVATE"}},{"kind":"TOOL_CALL","toolName":"Timeout","callId":"b","arguments":"{\"tool\":\"Timeout\",\"arguments\":{\"tool\":\"answerPrompt\",\"arguments\":{\"answer\":\"PRIVATE\"}}}"}]},
 {"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"a","text":"PRIVATE"},{"kind":"TOOL_RESULT","callId":"b","text":"PRIVATE"}]}]`), &messages); err != nil {
		t.Fatal(err)
	}
	out, err := publicOutput(messages, "ok")
	raw, _ := json.Marshal(out)
	if err != nil || len(out) != 2 || len(out[1].Blocks) != 2 || strings.Contains(string(raw), "PRIVATE") {
		t.Fatal(string(raw), err)
	}
	if privateCall("Timeout", json.RawMessage(`{"tool":"needs"}`)) {
		t.Fatal("non-private target")
	}
}

func TestChiefPublicOutput(t *testing.T) {
	var messages []engineMessage
	if err := json.Unmarshal([]byte(`[
 {"role":"SYSTEM","content":[{"kind":"TEXT","text":"private system"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"ok"}]},
 {"role":"ASSISTANT","content":[{"kind":"THINKING","text":"private thoughts"},{"kind":"TEXT","text":"checking"},{"kind":"TOOL_CALL","callId":"a","toolName":"read","arguments":"{}"},{"kind":"TOOL_CALL","callId":"b","toolName":"answerPrompt","arguments":"private answer"}]},
 {"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"a","errored":true,"text":"no file"}]},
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
	if len(out) != 2 || strings.Contains(string(raw), "private") || len(r) != 6 || r[1].Blocks[1].CallID != "a" || !r[2].Blocks[0].Errored || r[3].Blocks[0].CallID != "b" || r[5].Text != "next" {
		t.Fatal(string(raw))
	}
}

func TestChiefQueueProjection(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	w, _, err := st.CreateWorkstream(ctx, Workstream{Title: "Example", Brief: "Testing", Repo: "vito/fab"})
	if err != nil {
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
		}
	}
}

func TestChiefPrompt(t *testing.T) {
	ctx := t.Context()
	srv, r := apiServer(t)
	ws := chiefPrefix + "thread-1"
	p := Prompt{ID: "1", Message: "private question", Type: "approval", PersistentKey: "private key", Approval: &PromptApproval{Subject: "private subject", Decisions: []string{"once", "session", "forever"}}}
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
	if _, err := r.Store.ResolvePrompt(ctx, ws, p.ID, "answered", "you", "private answer", ""); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := r.Store.db.QueryRow(`SELECT payload||answer||persistent_key FROM prompts WHERE ws=?`, ws).Scan(&raw); err != nil || strings.Contains(raw, "private") {
		t.Fatal(raw, err)
	}
}
