package fab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type recordedSession struct{ c *Client }

func (s recordedSession) Session(context.Context, string) (*Client, error) { return s.c, nil }
func (s recordedSession) Release(string)                                   {}

// Run only inside the disposable checkout of the recorded-chief check.
// The two turns share nothing in Dagger: even the system prompt changes.
func TestRecordedChief(t *testing.T) {
	if os.Getenv("FAB_RECORDED_CHIEF") != "1" {
		t.Skip("run fab-dev/recorded-chief")
	}
	ctx := t.Context()
	queue, err := OpenStore(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer queue.Close()
	if _, err := queue.AddPrompt(ctx, "work", Prompt{ID: "approval-1", Type: "approval", Message: "PRIVATE_QUESTION", Approval: &PromptApproval{Subject: "PRIVATE_SUBJECT"}}); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Store: queue}
	if _, _, err := queue.CreateWorkstream(ctx, Workstream{ID: "work", Title: "Example", Repo: "vito/fab"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.PutNote(ctx, NoteInput{ID: "work/oops", Kind: "QUESTION", Text: "PRIVATE_RELAY_Q"}); err != nil {
		t.Fatal(err)
	}
	if _, relay, err := runner.AnswerNote(ctx, "work/oops", "PRIVATE_RELAY_A"); err != nil || len(relay.Steered) != 1 {
		t.Fatal(relay, err)
	}
	if _, err := queue.AddPrompt(ctx, "work", Prompt{ID: "closed", Type: "approval", Message: "PRIVATE_CARD"}); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.ResolvePrompt(ctx, "work", "closed", "answered", "you", "PRIVATE_ANSWER", ""); err != nil {
		t.Fatal(err)
	}
	service := Handler(queue, runner)
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || (r.URL.Path != "/v1/needs" && r.URL.Path != "/v1/prompts" && r.URL.Path != "/v1/workstreams/work/events") {
			http.Error(w, "unexpected", 400)
			return
		}
		calls.Add(1)
		service.ServeHTTP(w, r)
	}))
	defer api.Close()
	db := filepath.Join(t.TempDir(), "fab.db")
	var id string
	for i, input := range []string{"list please", "what happened?"} {
		if i == 1 {
			preview, err := runner.PreviewDelete(ctx, "note", "work/oops")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runner.Delete(ctx, "note", "work/oops", DeleteOptions{Token: preview.Token}); err != nil {
				t.Fatal(err)
			}
			path := "factory/chief.dang"
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(src), "This is a persistent", "Fresh prompt! This is a persistent", 1)), 0644); err != nil {
				t.Fatal(err)
			}
		}
		func() {
			st, err := OpenStore(db)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			id, err = st.accept(ctx, id, input, "recording/W10=", false)
			if err != nil {
				t.Fatal(err)
			}
			history, err := st.thread(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			held, _, _, err := HoldSessionQueued(ctx, "test", DefaultSessionCommand, ".", filepath.Join(t.TempDir(), "session.log"))
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			f := &EngineFactory{Sessions: recordedSession{held.Client}, FabPort: api.Listener.Addr().(*net.TCPAddr).Port, FabHost: "127.0.0.1"}
			runtime := EngineChief{Factory: f, Store: st}
			_, h, err := runtime.open(ctx, history, false)
			if err != nil {
				t.Fatal(err)
			}
			var d struct {
				Agent struct {
					Messages []json.RawMessage
					Seed     struct{ Tools, Model string }
				}
			}
			if err := held.Client.Query(ctx, `query($h:String!){agent(handle:$h){seed{tools model} messages{role content{kind callId text toolName arguments errored signature}}}}`, map[string]any{"h": h}, &d); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(d.Agent.Seed.Tools, "startWorkstream") || strings.Contains(d.Agent.Seed.Tools, "planPullRequests") || !strings.HasPrefix(d.Agent.Seed.Model, "recording/") {
				t.Fatal("wrong chief tools or model")
			}
			msgs := d.Agent.Messages
			if i == 0 {
				msgs = append(msgs, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"THINKING","text":"synthetic summary","signature":"opaque-A+/="},{"kind":"TEXT","text":"checking","signature":"opaque-B"},{"kind":"THINKING","text":"second summary","signature":"opaque-C"},{"kind":"TOOL_CALL","signature":"opaque-D","callId":"check-1","toolName":"needs","arguments":"{\"limit\":2}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"check-1","text":"result"}]}`))
				msgs = append(msgs, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"check-2","toolName":"events","arguments":"{\"workstream\":\"work\"}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"check-2","text":"result"}]}`))
				msgs = append(msgs, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"check-3","toolName":"prompts","arguments":"{\"workstream\":\"work\"}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"check-3","text":"result"}]}`))
			} else {
				raw, _ := json.Marshal(msgs)
				var seed []engineMessage
				if err := json.Unmarshal(raw, &seed); err != nil {
					t.Fatal(err)
				}
				replayed, err := publicOutput(seed, "list please")
				if err != nil || len(replayed) != 7 {
					t.Fatal("incomplete replay", err)
				}
				for _, m := range []AgentMessage{history[0].Output[0], replayed[0]} {
					if m.Text != "checking" || len(m.Blocks) != 4 || m.Blocks[0].Text != "synthetic summary" || m.Blocks[2].Text != "second summary" {
						t.Fatal("signed message shape", m)
					}
					for j, kind := range []string{"THINKING", "TEXT", "THINKING", "TOOL_CALL"} {
						if m.Blocks[j].Kind != kind || m.Blocks[j].Signature != []string{"opaque-A+/=", "opaque-B", "opaque-C", "opaque-D"}[j] {
							t.Fatalf("lost kind or signature at %d", j)
						}
					}
				}
				if !strings.Contains(replayed[5].Blocks[0].Text, "approval-1") || !strings.Contains(string(replayed[4].Blocks[0].Arguments), "workstream") {
					t.Fatal("lost prompts listing or filter")
				}
				if strings.Contains(string(raw), "PRIVATE_") {
					t.Fatal("private approval reached replay")
				}
				for _, want := range []string{"Fresh prompt!", "approval-1", "private prompt approval-1", "private prompt closed", "note relay omitted", "check-1", "list please", "reply 0", "what happened?"} {
					if !strings.Contains(string(raw), want) {
						t.Fatalf("missing %s in reconstructed seed", want)
					}
				}
				if len(history[0].Output) != 7 || history[0].Output[1].Blocks[0].Errored || history[0].Output[1].Blocks[0].Text == "" {
					t.Fatalf("tool exchange: %+v", history[0])
				}
			}
			msgs = append(msgs, json.RawMessage(fmt.Sprintf(`{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"reply %d"}]}`, i)))
			raw, _ := json.Marshal(msgs)
			history[i].Model = "recording/" + base64.StdEncoding.EncodeToString(raw)
			c, h, err := runtime.open(ctx, history, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.control(ctx, false); err != nil {
				t.Fatal(err)
			}
			wait, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			if err := held.Client.Query(wait, `query($h:String!){agent(handle:$h){wait}}`, map[string]any{"h": h}, nil); err != nil {
				t.Fatal(err)
			}
			state, out, err := c.observe(ctx)
			if err != nil || state != "idle" || len(out) == 0 || out[len(out)-1].Text != fmt.Sprintf("reply %d", i) {
				var why struct{ Agent struct{ Error string } }
				held.Client.Query(ctx, `query($h:String!){agent(handle:$h){error}}`, map[string]any{"h": h}, &why)
				t.Fatalf("%s %v %+v: %s", state, err, out, why.Agent.Error)
			}
			if i == 1 && (len(out) != 1 || len(out[0].Blocks) != 1 || out[0].Blocks[0].Kind != "TEXT") {
				t.Fatal("unexpected blocks on plain model reply")
			}
			x := history.latest()
			x.State, x.Output = state, out
			if err := st.checkpoint(ctx, x); err != nil {
				t.Fatal(err)
			}
		}()
	}
	if calls.Load() != 3 {
		t.Fatalf("tool ran %d times", calls.Load())
	}
}
