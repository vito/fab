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

// Install only in the disposable checkout. Use a Dang continuation tool
// rather than DangEval's wall-clock-dependent result: a recording checks
// every prompt, including the result Dagger appends after losing the call.
const recordedRewrite = `
  rewrite(llm: LLM!): LLM! {
    let summary = get("/summary")
    let chat = llm
    chat = chat.withoutMessageHistory.withPrompt(summary)
    let prefix = chat.messages.{{role, content.{{kind, text}}}}
    let count = chat.tools.split("\n").filter { line => line.hasPrefix("## ") }.length
    let result = "[continued via tool rewrite]\nContinuing from the returned conversation.\nToolset unchanged (" + JSON.encode(count) + " tools).\nConversation history replaced: " + JSON.encode(llm.messages.{{role}}.length) + " messages -> " + JSON.encode(prefix.length) + " messages."
    let tail = [{{role: "USER", content: [{{kind: "TEXT", text: result}}]}}, {{role: "ASSISTANT", content: [{{kind: "TEXT", text: "finished"}}]}}]
    chat.withModel("recording/" + (JSON.encode(prefix).trimSuffix("]") + "," + JSON.encode(tail).trimPrefix("[")).toBase64)
  }
`

func recordedContinuation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	const path = "fabapi/main.dang"
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(source), "type Fab {", "type Fab {"+recordedRewrite, 1)), 0644); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(t.TempDir(), "fab.db")
	var id string
	var writes atomic.Int32
	for i, input := range []string{"draft oranges", "next request"} {
		if i == 1 {
			if err := os.WriteFile(path, source, 0644); err != nil {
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
			service := Handler(st, &Runner{Store: st})
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/summary" {
					// Agent.messages exposes only the latest committed step.
					// Ensure the worker observed the action before erasing it.
					for ctx.Err() == nil && req.Context().Err() == nil {
						h, err := st.thread(ctx, id)
						if err == nil && len(h.latest().Output) == 2 {
							fmt.Fprint(w, "context only")
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
					return
				}
				if req.Method == "POST" && strings.HasSuffix(req.URL.Path, "/proposals") {
					writes.Add(1)
				}
				service.ServeHTTP(w, req)
			}))
			defer api.Close()
			held, _, _, err := HoldSessionQueuedEnv(ctx, "test", DefaultSessionCommand, ".", filepath.Join(t.TempDir(), "session.log"), nil)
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
			var data struct {
				Agent struct {
					Seed struct {
						Tools    string
						Messages []json.RawMessage
					}
				}
			}
			if err := held.Client.Query(ctx, `query($h:String!){agent(handle:$h){seed{tools messages{role content{kind text}}}}}`, map[string]any{"h": h}, &data); err != nil {
				t.Fatal(err)
			}
			seed := data.Agent.Seed
			if i == 1 {
				var dialogue []string
				for _, raw := range seed.Messages {
					var m engineMessage
					if err := json.Unmarshal(raw, &m); err != nil {
						t.Fatal(err)
					}
					if m.Role != "SYSTEM" {
						dialogue = append(dialogue, m.Role+":"+m.Content[0].Text)
					}
				}
				if strings.Contains(seed.Tools, "## rewrite") || len(dialogue) != 4 || dialogue[0] != "USER:context only" || !strings.HasPrefix(dialogue[1], "USER:[continued via tool rewrite]") || dialogue[2] != "ASSISTANT:finished" || dialogue[3] != "USER:next request" {
					t.Fatalf("wrong next seed: %q", dialogue)
				}
				var detail threadDetail
				call(t, api, "GET", chats+"/"+id, nil, 200, &detail)
				if len(detail.Messages) != 5 || detail.Messages[0].Text != "draft oranges" || detail.Messages[1].Blocks[1].ToolName != "proposeNote" || detail.Messages[3].Text != "finished" || len(detail.Proposals) != 1 {
					t.Fatal(detail)
				}
				var page struct{ Hits []conversationHit }
				call(t, api, "GET", chats+"/search?q=oranges", nil, 200, &page)
				if len(page.Hits) == 0 || writes.Load() != 1 {
					t.Fatal(page, writes.Load())
				}
			}
			var msgs []json.RawMessage
			if i == 1 {
				msgs = append(seed.Messages, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"continued"}]}`))
			} else {
				msgs = append(seed.Messages,
					json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"drafting"},{"kind":"TOOL_CALL","callId":"draft","toolName":"proposeNote","arguments":"{\"id\":\"/fruit\",\"kind\":\"TASK\",\"text\":\"Fruit\"}"}]}`),
					json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"draft","text":"result"}]}`),
					json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"drop","toolName":"rewrite","arguments":"{}"}]}`))
			}
			raw, _ := json.Marshal(msgs)
			history[i].Model = "recording/" + base64.StdEncoding.EncodeToString(raw)
			w := &chiefWorker{}
			w.run(&Runner{Store: st, Chief: runtime, ctx: ctx}, history, startChief)
			got, err := st.thread(ctx, id)
			if err != nil || got.latest().State != "idle" || writes.Load() != 1 {
				t.Fatalf("ended %v, %d writes: %+v", err, writes.Load(), got)
			}
			if i == 1 && (got[i].ModelContext != nil || len(got[i].Output) != 1 || got[i].Output[0].Text != "continued") {
				t.Fatalf("expected ordinary append after replacement: %+v", got[i])
			}
		}()
	}
}
