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
	"slices"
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
		t.Skip("run `dagger check fab-dev/chief/test --fab-dev-chief-case=recorded`")
	}
	t.Run("interrupt", func(t *testing.T) { runRecordedChief(t, true) })
	t.Run("replay", func(t *testing.T) { runRecordedChief(t, false) })
	t.Run("route", testChiefRoute)
	t.Run("seed", testChiefSeed)
}

// Seed real chiefs, but never start one: the routes are to hosted models.
type seededChief struct{ EngineChief }

func (c seededChief) open(ctx context.Context, t thread, attach bool) (chiefTurn, chiefSeed, error) {
	_, seed, err := c.EngineChief.open(ctx, t, attach)
	return &demoTurn{reply: "Done", clock: &DemoClock{}}, seed, err
}

// Each turn opens its own session, under the engine config of the moment.
type configuredSessions struct {
	t   *testing.T
	env []string
}

func (s *configuredSessions) Release(string) {}
func (s *configuredSessions) Session(ctx context.Context, name string) (*Client, error) {
	held, _, _, err := HoldSessionQueuedEnv(ctx, "test", DefaultSessionCommand, ".", filepath.Join(s.t.TempDir(), "session.log"), s.env)
	if err != nil {
		return nil, err
	}
	s.t.Cleanup(func() { held.Close() })
	return held.Client, nil
}

// A conversation started on the default keeps the model it got, even once
// the engine's default is another provider's, until the owner changes it.
func testChiefRoute(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	api := httptest.NewServer(Handler(st, &Runner{Store: st}))
	defer api.Close()
	sessions := &configuredSessions{t: t}
	f := &EngineFactory{Sessions: sessions, FabPort: api.Listener.Addr().(*net.TCPAddr).Port, FabHost: "127.0.0.1"}
	srv, _ := chatServer(t, db, seededChief{EngineChief{Factory: f, Store: st}})
	path := chats
	// Send under this config, then check what every turn so far ran with.
	turn := func(env []string, ran ...modelChoice) {
		t.Helper()
		sessions.env = env
		var d threadDetail
		if len(ran) == 1 {
			call(t, srv, "POST", chats, map[string]string{"text": "hello"}, 202, &d)
			path = chats + "/" + d.Conversation.ID
		} else {
			call(t, srv, "POST", path+"/messages", map[string]string{"text": "hello"}, 202, nil)
		}
		eventuallyWithin(t, time.Minute, "seeded turn", func() bool {
			d = threadDetail{}
			call(t, srv, "GET", path, nil, 200, &d)
			return d.Conversation.State != "running"
		})
		h, err := st.thread(t.Context(), d.Conversation.ID)
		if err != nil || len(h) != len(ran) || d.Conversation.State != "idle" || d.Conversation.modelChoice != ran[len(ran)-1] {
			t.Fatalf("%d turns: %+v %s %v", len(h), d.Conversation, d.Error, err)
		}
		for i, want := range ran {
			if h[i].modelChoice != want {
				t.Fatalf("turn %d of %d ran with %+v, want %+v", i+1, len(h), h[i].modelChoice, want)
			}
		}
	}
	claude := []string{"ANTHROPIC_API_KEY=unused", "ANTHROPIC_MODEL=claude-sonnet-4-5"}
	gemini := []string{"GEMINI_API_KEY=unused", "GEMINI_MODEL=gemini-2.5-pro"}
	// The two configs do have different defaults.
	turn(gemini, modelChoice{Model: "gemini-2.5-pro", Provider: "google"})
	pinned := modelChoice{Model: "claude-sonnet-4-5", Provider: "anthropic"}
	turn(claude, pinned)
	turn(gemini, pinned, pinned)
	next := modelChoice{Model: "gpt-5", Provider: "openrouter", Effort: "low"}
	call(t, srv, "POST", path+"/model", next, 200, nil)
	turn(gemini, pinned, pinned, next)
	// The menu leaves a native provider to be inferred. That settles too.
	call(t, srv, "POST", path+"/model", modelChoice{Model: "claude-sonnet-4-5"}, 200, nil)
	turn(claude, pinned, pinned, next, pinned)
}

func runRecordedChief(t *testing.T, interrupt bool) {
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
	question := "Which format?"
	answer := "CSV\n" + strings.Repeat("Include totals. ", 15) + "End of answer."
	if _, err := runner.PutNote(ctx, NoteInput{ID: "work/oops", Kind: "QUESTION", Text: question}); err != nil {
		t.Fatal(err)
	}
	if _, relay, err := runner.AnswerNote(ctx, "work/oops", answer); err != nil || len(relay.Steered) != 1 {
		t.Fatal(relay, err)
	}
	if _, err := queue.AddPrompt(ctx, "work", Prompt{ID: "closed", Type: "approval", Message: "PRIVATE_CARD"}); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.ResolvePrompt(ctx, "work", "closed", "answered", "you", "PRIVATE_ANSWER", ""); err != nil {
		t.Fatal(err)
	}
	service := Handler(queue, runner)
	var drafts atomic.Pointer[Store]
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/images/") || strings.HasSuffix(r.URL.Path, "/seed") || r.URL.Path == "/v1/brief" || strings.HasSuffix(r.URL.Path, "/proposals") || strings.HasSuffix(r.URL.Path, "/proposals/withdraw") || strings.HasSuffix(r.URL.Path, "/proposals/move") {
			st := drafts.Load()
			Handler(st, &Runner{Store: st}).ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" || (r.URL.Path != "/v1/needs" && r.URL.Path != "/v1/prompts" && r.URL.Path != "/v1/workstreams/work/events" && r.URL.Path != "/v1/notes/work/oops") {
			http.Error(w, "unexpected", 400)
			return
		}
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			case <-time.After(15 * time.Second):
				return
			}
		}
		service.ServeHTTP(w, r)
	}))
	defer api.Close()
	db := filepath.Join(t.TempDir(), "fab.db")
	const pending = "atlas/gate/review-existing-pr"
	const stored = "atlas/retry"
	preserved := "\n\nOwner: retain this table.\n\n| Case | Result |\n| --- | --- |" + strings.Repeat("\n| Empty | OK |", 12)
	longNote := "Retry" + strings.Repeat(" for a while", 150) + preserved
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
			drafts.Store(st)
			var uploads []ImageUpload
			var choice modelChoice
			if i == 0 {
				uploads = []ImageUpload{screenshot(t, 3)}
				// Inspect the route on both seeds, including after reopening
				// the database. Only the recording below is ever started.
				choice = modelChoice{Model: "gpt-5", Provider: "openrouter", Effort: "low"}
			}
			id, err = st.acceptTurn(ctx, id, input, newTurn{modelChoice: choice}, false, uploads...)
			if err != nil {
				t.Fatal(err)
			}
			history, err := st.thread(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			var info HolderInfo
			env, stop := receiveChief(HoldOptions{Name: history.latest().session()}, &info)
			defer stop()
			held, _, _, err := HoldSessionQueuedEnv(ctx, "test", DefaultSessionCommand, ".", filepath.Join(t.TempDir(), "session.log"), env)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			f := &EngineFactory{Sessions: recordedSession{held.Client}, FabPort: api.Listener.Addr().(*net.TCPAddr).Port, FabHost: "127.0.0.1"}
			runtime := EngineChief{Factory: f, Store: st}
			_, seed, err := runtime.open(ctx, history, false)
			if err != nil {
				t.Fatal(err)
			}
			h := seed.handle
			var d struct {
				Agent struct {
					Messages []json.RawMessage
					Seed     struct{ Tools, Model, Provider, ReasoningEffort string }
				}
			}
			if err := held.Client.Query(ctx, `query($h:String!){agent(handle:$h){seed{tools model provider reasoningEffort} messages{role content{kind callId text toolName arguments errored signature mimeType data}}}}`, map[string]any{"h": h}, &d); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(d.Agent.Seed.Tools, "startWorkstream") || strings.Contains(d.Agent.Seed.Tools, "openPullRequest") || strings.Contains(d.Agent.Seed.Tools, "planPullRequests") {
				t.Fatal("wrong chief tools")
			}
			if seed := d.Agent.Seed; seed.Model != "gpt-5" || seed.Provider != "openrouter" || seed.ReasoningEffort != "low" {
				t.Fatalf("turn %d got %q via %q, effort %q", i+1, seed.Model, seed.Provider, seed.ReasoningEffort)
			}
			msgs := d.Agent.Messages
			imageData := base64.StdEncoding.EncodeToString(screenshot(t, 3).Data)
			encoded, _ := json.Marshal(msgs)
			if !strings.Contains(string(encoded), imageData) {
				t.Fatal("missing chat screenshot")
			}

			if i == 0 {
				msgs = append(msgs, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"THINKING","text":"synthetic summary","signature":"opaque-A+/="},{"kind":"TEXT","text":"checking","signature":"opaque-B"},{"kind":"THINKING","text":"second summary","signature":"opaque-C"},{"kind":"TOOL_CALL","signature":"opaque-D","callId":"check-1","toolName":"needs","arguments":"{\"limit\":2}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"check-1","text":"result"}]}`))
				msgs = append(msgs, json.RawMessage(`{"role":"USER","content":[{"kind":"TEXT","text":"include events"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TEXT","text":"and prompts"}]}`))
				msgs = append(msgs, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"check-2","toolName":"events","arguments":"{\"workstream\":\"work\"}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"check-2","text":"result"}]}`))
				msgs = append(msgs, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"check-3","toolName":"prompts","arguments":"{\"workstream\":\"work\"}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"check-3","text":"result"}]}`))
				msgs = append(msgs, json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"check-4","toolName":"readNote","arguments":"{\"id\":\"/work/oops\"}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"check-4","text":"result"}]}`))
				old, err := (&Runner{Store: st}).changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: NoteInput{ID: "atlas/csv", Kind: "TASK", Text: "Export CSV"}})
				if err != nil {
					t.Fatal(err)
				}
				_, err = (&Runner{Store: st}).changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: NoteInput{ID: "atlas/factory/flexible-lifecycle", Kind: "TASK", Text: "Review existing PR"}})
				if err != nil {
					t.Fatal(err)
				}
				var drafts []proposal
				call(t, api, "GET", chats+"/"+id+"/proposals", nil, 200, &drafts)
				msgs = append(msgs,
					json.RawMessage(fmt.Sprintf(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"relocate","toolName":"moveNoteProposal","arguments":"{\"id\":\"/atlas/factory/flexible-lifecycle\",\"to\":\"/atlas/gate/review-existing-pr\",\"moveVersion\":\"%s\",\"reason\":\"Review belongs under gate\"}"}]}`, drafts[1].MoveVersion)),
					json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"relocate","text":"result"}]}`),
					json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"draft","toolName":"proposeNote","arguments":"{\"id\":\"/atlas/export\",\"kind\":\"TASK\",\"text\":\"Export\",\"by\":\"USER\",\"imageIds\":[\"`+history[0].Images[0].ID+`\"],\"captions\":[\"Source screenshot\"]}"}]}`), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"draft","text":"result"}]}`),
					json.RawMessage(fmt.Sprintf(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"withdraw","toolName":"withdrawNoteProposal","arguments":"{\"id\":\"/atlas/csv\",\"version\":\"%s\",\"reason\":\"Covered by atlas/export\"}"}]}`, old.Version)),
					json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"withdraw","text":"result"}]}`))
			} else {
				raw, _ := json.Marshal(msgs)
				var seed []engineMessage
				if err := json.Unmarshal(raw, &seed); err != nil {
					t.Fatal(err)
				}
				replayed, err := publicOutput(seed, "list please")
				if err != nil || len(replayed) != 15 {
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
				// Deleted between turns: replay the original call and result, not another read.
				if replayed[6].Blocks[0].ToolName != "readNote" || !strings.Contains(replayed[7].Blocks[0].Text, "QUESTION OPEN by AGENT: "+question) {
					t.Fatal("lost note call or revision history")
				}
				ps, err := st.proposals(ctx, id)
				if err != nil || len(ps) != 3 || !strings.Contains(replayed[9].Blocks[0].Text, ps[1].Version) || ps[2].Note.ID != "atlas/export" || !strings.Contains(string(raw), ps[2].Version) {
					t.Fatalf("proposal missing after restart: %v %v %s", ps, err, replayed[9].Blocks[0].Text)
				}
				msgs = append(msgs,
					json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"list","toolName":"noteProposals","arguments":"{}"}]}`),
					json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"list","text":"result"}]}`))
				// A fresh chief refining the draft omits by. It must not overwrite
				// the first turn's explicit owner attribution with a tool default.
				msgs = append(msgs, json.RawMessage(fmt.Sprintf(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"refine","toolName":"proposeNote","arguments":"{\"id\":\"/atlas/export\",\"kind\":\"TASK\",\"text\":\"Revised\",\"version\":\"%s\"}"}]}`, ps[2].Version)), json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"refine","text":"result"}]}`))
				putNotes(t, &Runner{Store: st}, NoteInput{ID: "atlas/old", Kind: "TASK", Text: "Rename"}, NoteInput{ID: "atlas/temp", Kind: "DECISION", Text: "Temporary"})
				msgs = append(msgs,
					json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"rename","toolName":"proposeNoteMove","arguments":"{\"id\":\"/atlas/old\",\"to\":\"/atlas/new\",\"reason\":\"Clearer\"}"}]}`),
					json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"rename","text":"result"}]}`),
					json.RawMessage(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"remove","toolName":"proposeNoteDeletion","arguments":"{\"id\":\"/atlas/temp\",\"reason\":\"Obsolete\"}"}]}`),
					json.RawMessage(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"remove","text":"result"}]}`))
				// Record only the anchors against two distinct sources. Use the
				// versions the scoped reads will see, including an owner change.
				r := &Runner{Store: st}
				owner, err := r.changeProposal(ctx, id, "edit", proposalRequest{Version: ps[1].Version,
					Note: NoteInput{ID: pending, Kind: "TASK", Text: "Review existing PR" + preserved}})
				if err != nil {
					t.Fatal(err)
				}
				putNotes(t, r, NoteInput{ID: stored, Kind: "TASK", Text: longNote})
				n, _, err := st.Note(ctx, stored)
				if err != nil {
					t.Fatal(err)
				}
				add := func(tool, call string, args any) {
					b, err := json.Marshal(args)
					if err != nil {
						t.Fatal(err)
					}
					msgs = append(msgs,
						json.RawMessage(fmt.Sprintf(`{"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":%q,"toolName":%q,"arguments":%q}]}`, call, tool, b)),
						json.RawMessage(fmt.Sprintf(`{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":%q,"text":"result"}]}`, call)))
				}
				add("noteProposals", "scope", map[string]string{"id": pending})
				add("editNoteProposal", "local", map[string]any{"id": pending, "version": owner.Version,
					"edits": [][]string{{"existing PR", "open PR"}, {"| Case |", "Add a case.\n\n| Case |"}}})
				add("noteProposals", "current", map[string]string{"id": stored})
				var first proposalPage
				call(t, api, "GET", chats+"/"+id+"/proposals?id="+stored, nil, 200, &first)
				add("noteProposals", "tail", map[string]any{"id": stored, "offset": first.NextOffset})
				add("editNoteProposal", "amend", map[string]any{"id": stored, "version": "", "baseCitation": n.Citation,
					"edits": [][]string{{"Retry", "Retry twice"}}})
				if strings.Contains(string(raw), "PRIVATE_") {
					t.Fatal("private approval reached replay")
				}
				events := replayed[3].Blocks[0].Text
				for _, want := range []string{
					"note.recorded: work/oops QUESTION OPEN by AGENT: " + question,
					"note.answered: work/oops DECISION OPEN by USER: " + answer,
					"steer: The owner answered note work/oops.\nQuestion: " + question + "\nAnswer: " + answer,
				} {
					if !strings.Contains(events, want) {
						t.Fatalf("missing %q in replayed events: %s", want, events)
					}
				}
				for _, want := range []string{"Fresh prompt!", "approval-1", "private prompt approval-1", "private prompt closed", "check-1", "list please", "reply 0", "what happened?"} {
					if !strings.Contains(string(raw), want) {
						t.Fatalf("missing %s in reconstructed seed", want)
					}
				}
				if !strings.Contains(string(raw), "include events") || !strings.Contains(string(raw), "and prompts") {
					t.Fatal("missing follow-ups in reconstructed seed")
				}
				if len(history[0].Output) != 17 || history[0].Output[1].Blocks[0].Errored || history[0].Output[1].Blocks[0].Text == "" {
					t.Fatalf("tool exchange: %+v", history[0])
				}
			}
			msgs = append(msgs, json.RawMessage(fmt.Sprintf(`{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"reply %d"}]}`, i)))
			raw, _ := json.Marshal(msgs)
			history[i].modelChoice = modelChoice{Model: "recording/" + base64.StdEncoding.EncodeToString(raw)}
			c, seed, err := runtime.open(ctx, history, false)
			if err != nil {
				t.Fatal(err)
			}
			h = seed.handle
			if _, ok := info.display(ctx, "POST", h); !ok {
				t.Fatal("receiver unavailable")
			}
			if err := c.control(ctx, startChief); err != nil {
				t.Fatal(err)
			}
			wait, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			if i == 0 {
				select {
				case <-started:
				case <-wait.Done():
					t.Fatal("tool did not start")
				}
				if interrupt {
					// Don't release the tool until Dagger has paused the turn.
					pause, stopPause := context.WithTimeout(wait, 5*time.Second)
					defer stopPause()
					if state, _, err := c.observe(pause); err != nil || state != "running" {
						t.Fatal("blocked tool", state, err)
					}
					checkInterruptedChief(t, pause, wait, st, history.latest(), held.Client, h, release)
					return
				}
				deadline := time.Now().Add(5 * time.Second)
				for {
					frame, ok := info.display(ctx, "GET", h)
					if ok && frame.Step == 1 && frame.Tools == 1 && len(frame.Blocks) == 3 && frame.Blocks[0] == (displayBlock{"THINKING", "synthetic summary"}) && frame.Blocks[1] == (displayBlock{"TEXT", "checking"}) && frame.Blocks[2] == (displayBlock{"THINKING", "second summary"}) {
						t.Log("received reasoning, response and tool count before tool returned")
						break
					}
					if time.Now().After(deadline) {
						close(release)
						t.Fatalf("missing live display: %+v", frame)
					}
					time.Sleep(50 * time.Millisecond)
				}
				for _, text := range []string{"include events", "and prompts"} {
					ref := c.send(wait, text)
					if ref == "" {
						close(release)
						t.Fatal("no mailbox ref while tool blocked")
					}
					history[i].Followups = append(history[i].Followups, followup{Text: text, Ref: ref})
				}
				close(release)
			}
			if err := held.Client.Query(wait, `query($h:String!){agent(handle:$h){wait}}`, map[string]any{"h": h}, nil); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				frame, ok := info.display(ctx, "GET", h)
				if ok && frame.Step == []int{8, 10}[i] && len(frame.Blocks) == 1 && frame.Blocks[0].Text == fmt.Sprintf("reply %d", i) {
					t.Logf("recorded display: %+v", frame)
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("missing recorded display: %+v", frame)
				}
				time.Sleep(50 * time.Millisecond)
			}
			state, out, err := c.observe(ctx, history[i].Followups...)
			if err != nil || state != "idle" || len(out) == 0 || out[len(out)-1].Text != fmt.Sprintf("reply %d", i) {
				var why struct{ Agent struct{ Error string } }
				held.Client.Query(ctx, `query($h:String!){agent(handle:$h){error}}`, map[string]any{"h": h}, &why)
				t.Fatalf("%s %v %+v: %s", state, err, out, why.Agent.Error)
			}
			if i == 1 {
				ps, err := st.proposals(ctx, id)
				if err != nil || len(ps) != 6 || len(ps[2].Note.Images) != 1 || ps[2].Note.Text != "Revised" || ps[2].Note.By != "USER" ||
					ps[3].Move == nil || ps[3].Move.To != "atlas/new" || ps[4].Operation != "deletion" || ps[4].Note.ID != "atlas/temp" {
					t.Fatalf("proposal refinement and operations: %v %v", ps, err)
				}
				if len(out) != 19 || len(out[18].Blocks) != 1 || out[18].Blocks[0].Kind != "TEXT" {
					t.Fatal("unexpected blocks on plain model reply")
				}
				page := func(index int) proposalPage {
					var p proposalPage
					if err := json.Unmarshal([]byte(out[index].Blocks[0].Text), &p); err != nil {
						t.Fatal("scoped read", err)
					}
					return p
				}
				draft, first, tail := page(9), page(13), page(15)
				if draft.ID != pending || draft.Text != "Review existing PR"+preserved || draft.BaseCitation != "" || first.ID != stored || first.NextOffset == 0 || first.Text+tail.Text != longNote || first.BaseCitation == "" || first.BaseCitation != tail.BaseCitation {
					t.Fatal("wrong source or truncated chief read")
				}
				for index, draft := range map[int]proposal{10: ps[1], 16: ps[5]} {
					call, result := out[index].Blocks[0], out[index+1].Blocks[0]
					t.Logf("%s %s → %s", call.ToolName, call.Arguments, result.Text)
					if call.ToolName != "editNoteProposal" || len(call.Arguments) > 300 || !strings.Contains(string(call.Arguments), "edits") || result.Errored || len(result.Text) > 200 || !strings.Contains(result.Text, draft.Version) {
						t.Fatal("expected only local edits and a version receipt")
					}
				}
				n, hist, err := st.Note(ctx, stored)
				if err != nil || len(hist) != 1 || n.Text != longNote || ps[5].Note.Text != strings.Replace(longNote, "Retry", "Retry twice", 1) || ps[1].Note.Text != "Review open PR"+strings.Replace(preserved, "| Case |", "Add a case.\n\n| Case |", 1) {
					t.Fatal("unexpected pending edits or stored note", err)
				}
				var listed []proposal
				if err := json.Unmarshal([]byte(out[1].Blocks[0].Text), &listed); err != nil || len(listed) != 3 || listed[0].State != "withdrawn" ||
					listed[0].Withdrawal != "Covered by atlas/export" || listed[0].Note.Text != "Export CSV" || listed[2].State != "pending" ||
					listed[1].Note.ID != "atlas/gate/review-existing-pr" || listed[1].MoveVersion == "" || listed[1].State != "pending" {
					t.Fatalf("next chief's noteProposals: %v %v", listed, err)
				}
			}
			x := history.latest()
			x.State, x.Output = state, out
			for j, f := range x.Followups {
				if len(out) <= j+2 || out[j+2].Ref != f.Ref || out[j+2].Text != f.Text || out[j+2].SendState != "confirmed" {
					t.Fatalf("missing mailbox entry %v at %d of %d", f, j+2, len(out))
				}
			}
			if err := st.checkpoint(ctx, x); err != nil {
				t.Fatal(err)
			}
			if i == 1 {
				ps, err := st.proposals(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := (&Runner{Store: st}).changeProposal(ctx, id, "accept", proposalRequest{Version: ps[2].Version, Note: NoteInput{ID: "atlas/export"}}); err != nil {
					t.Fatal(err)
				}
				if _, err := st.db.Exec(`DELETE FROM conversation_proposals; DELETE FROM conversation_turns;`); err != nil {
					t.Fatal(err)
				}
				verifyImageBuilder(t, st, f, held.Client, imageData)
			}
		}()
		if interrupt {
			break // Only the replay case needs a second turn.
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("tool ran %d times", calls.Load())
	}
}

// Attach the worker to the blocked tool. Send identical follow-ups on
// either side of the interrupt so a discarded receipt can't claim a retry.
func checkInterruptedChief(t *testing.T, pause, wait context.Context, st *Store, x turn, client *Client, h string, release chan struct{}) {
	id := x.ID
	sessions := &adoptedChief{name: x.session(), client: client}
	runtime := EngineChief{Factory: &EngineFactory{Sessions: sessions}, Store: st}
	x.Handle = h
	if err := st.checkpoint(wait, x); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithCancel(wait)
	r := &Runner{Store: st, Chief: runtime, ctx: wait}
	r.watchChief(thread{x}, recoverChief)
	worker, _ := r.chiefs.Load(id)
	defer func() { cancel(); <-worker.(*chiefWorker).done }()
	send := func(pausedTurn int) {
		t.Helper()
		for _, text := range []string{"include events", "and prompts"} {
			if _, err := r.sendChief(pause, id, text, newTurn{}, pausedTurn); err != nil {
				t.Fatal(err)
			}
		}
	}
	send(0)
	if err := r.controlChief(pause, id, true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "pause during tool call", func() bool {
		h, err := st.thread(pause, id)
		return err == nil && h.latest().State == "paused"
	})
	close(release)
	send(1)
	check := func(state, delivery string) {
		t.Helper()
		h, err := st.thread(wait, id)
		if err != nil || len(h) != 1 || h.latest().State != state {
			t.Fatal(state, err, h)
		}
		var n int
		for _, m := range h.detail().Messages {
			if m.SendIndex == 0 {
				continue
			}
			n++
			want := delivery
			if n <= 2 {
				want = "interrupted"
			}
			if m.SendIndex != n || m.SendState != want || m.Ref == "" {
				t.Fatalf("send %d: want %s, got %+v", n, want, m)
			}
		}
		if n != 4 {
			t.Fatalf("got %d sends", n)
		}
	}
	check("paused", "pending")
	if err := r.controlChief(wait, id, false); err != nil {
		t.Fatal(err)
	}
	eventuallyWithin(t, time.Minute, "resumed reply", func() bool {
		h, err := st.thread(wait, id)
		if err != nil || h.latest().State != "idle" {
			return false
		}
		out := h.latest().Output
		return len(out) > 0 && out[len(out)-1].Text == "reply 0"
	})
	check("idle", "confirmed")
}

// Even after deleting the source, a real builder gets the screenshot with
// its very first task, before the empty recording can issue any tool call.
func verifyImageBuilder(t *testing.T, st *Store, f *EngineFactory, client *Client, data string) {
	ctx := t.Context()
	w, _, err := st.CreateWorkstream(ctx, Workstream{ID: "atlas/export", Title: "Revised", Repo: "vito/fab", Base: "main",
		Models: modelSettings{Build: modelChoice{Model: "recording/W10="}}})
	if err != nil {
		t.Fatal(err)
	}
	_, state, err := st.Workstream(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := f.Step(ctx, w.ID, State(state), json.RawMessage(`{"kind":"created","delivery":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	var result StepResult
	if err := json.Unmarshal(raw, &result); err != nil || len(result.State.Agents()) == 0 {
		t.Fatalf("builder not started: %s", raw)
	}
	type message struct {
		Role    string
		Content []struct{ Kind, Text, Data string }
	}
	var d struct {
		Agent struct{ Messages []message }
	}
	// The step returns once the task is in the builder's mailbox. Its turn
	// may start after that.
	opening := -1
	eventuallyWithin(t, time.Minute, "builder's opening task", func() bool {
		if err := client.Query(ctx, `query($h:String!){agent(handle:$h){messages{role content{kind text data}}}}`, map[string]any{"h": result.State.Agents()[0].Handle}, &d); err != nil {
			t.Fatal(err)
		}
		opening = slices.IndexFunc(d.Agent.Messages, func(m message) bool { return m.Role == "USER" })
		return opening >= 0
	})
	var text string
	for _, block := range d.Agent.Messages[opening].Content {
		text += block.Text
		if block.Kind == "IMAGE" && block.Data == data && strings.Contains(text, "Source screenshot") && strings.Contains(text, "atlas/export") {
			return
		}
	}
	t.Fatal("missing image in builder's opening task")
}
