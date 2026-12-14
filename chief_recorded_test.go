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
	service := Handler(queue, &Runner{Store: queue})
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/needs" {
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
			held, _, _, err := HoldSessionQueued(ctx, "test", DefaultSessionCommand, ".", "")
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
			if err := held.Client.Query(ctx, `query($h:String!){agent(handle:$h){seed{tools model} messages{role content{kind callId text toolName arguments errored}}}}`, map[string]any{"h": h}, &d); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(d.Agent.Seed.Tools, "startWorkstream") || strings.Contains(d.Agent.Seed.Tools, "planPullRequests") || !strings.HasPrefix(d.Agent.Seed.Model, "recording/") {
				t.Fatal("wrong chief tools or model")
			}
			msgs := d.Agent.Messages
			if i == 0 {
				msgs = append(msgs, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"check-1","toolName":"needs","arguments":"{\"limit\":2}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"check-1","text":"result"}]}`))
			} else {
				raw, _ := json.Marshal(msgs)
				if strings.Contains(string(raw), "PRIVATE_") {
					t.Fatal("private approval reached replay")
				}
				for _, want := range []string{"Fresh prompt!", "approval-1", "check-1", "list please", "reply 0", "what happened?"} {
					if !strings.Contains(string(raw), want) {
						t.Fatalf("missing %s in reconstructed seed", want)
					}
				}
				if len(history[0].Output) != 3 || history[0].Output[1].Blocks[0].Errored || history[0].Output[1].Blocks[0].Text == "" {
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
			x := history.latest()
			x.State, x.Output = state, out
			if err := st.checkpoint(ctx, x); err != nil {
				t.Fatal(err)
			}
		}()
	}
	if calls.Load() != 1 {
		t.Fatalf("tool ran %d times", calls.Load())
	}
}
