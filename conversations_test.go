package fab

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const chats = "/v1/conversations"

func (s *Store) accept(ctx context.Context, id, text, model string, demo bool, uploads ...ImageUpload) (string, error) {
	return s.acceptTurn(ctx, id, text, newTurn{modelChoice: modelChoice{Model: model}}, demo, uploads...)
}

func chatServer(t *testing.T, db string, c chiefRuntime) (*httptest.Server, func()) {
	t.Helper()
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	r := &Runner{Store: st, Chief: c, PollInterval: -1}
	if err := r.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(st, r))
	stop := func() {
		srv.Close()
		cancel()
		r.chiefs.Range(func(_, v any) bool { <-v.(*chiefWorker).done; return true })
		st.Close()
	}
	t.Cleanup(stop)
	return srv, stop
}

func chatState(t *testing.T, srv *httptest.Server, path, state string) threadDetail {
	t.Helper()
	var d threadDetail
	eventually(t, path+" "+state, func() bool {
		d = threadDetail{}
		call(t, srv, "GET", path, nil, 200, &d)
		return d.Conversation.State == state
	})
	return d
}

func TestConversationSignatures(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.accept(ctx, "", "first", "", false)
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	x := h.latest()
	x.State = "idle"
	x.Output = []AgentMessage{{Role: "ASSISTANT", Text: "reply", Blocks: []MessageBlock{
		{Kind: "THINKING", Text: "synthetic summary", Signature: "opaque+/="},
		{Kind: "TEXT", Text: "reply", Signature: "other"},
	}}}
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	st.Close()
	srv, stop := chatServer(t, db, nil)
	var d threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
	stop()
	msg := d.Messages[1]
	if msg.Text != "reply" || len(msg.Blocks) != 2 || msg.Blocks[0].Kind != "THINKING" || msg.Blocks[0].Text != "synthetic summary" || msg.Blocks[0].Signature != "" || msg.Blocks[1].Signature != "" {
		t.Fatal(msg)
	}
	st, err = OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, err = st.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_ = h.detail()
	blocks := h.latest().Output[0].Blocks
	if blocks[0].Signature != "opaque+/=" || blocks[1].Signature != "other" {
		t.Fatal("lost signatures")
	}
}

func TestConversationDemoCannotTakeOverRealTurn(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.accept(ctx, "", "owner input", "", false)
	if err != nil {
		t.Fatal(err)
	}
	history, err := st.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	x := history.latest()
	x.State, x.Handle = "paused", "live"
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	srv, stop := chatServer(t, db, DemoChief{})
	call(t, srv, "GET", chats+"/"+id, nil, 404, nil)
	call(t, srv, "POST", chats+"/"+id+"/messages", map[string]string{"text": "demo"}, 404, nil)
	call(t, srv, "POST", chats+"/"+id+"/rename", map[string]string{"title": "demo"}, 404, nil)
	call(t, srv, "POST", chats+"/"+id+"/organize", map[string]bool{"pinned": true}, 404, nil)
	var d threadDetail
	call(t, srv, "POST", chats, map[string]string{"text": "demo"}, 202, &d)
	chatState(t, srv, chats+"/"+d.Conversation.ID, "idle")
	stop()
	if _, err := st.accept(ctx, d.Conversation.ID, "real input", "", false); err != ErrNotFound {
		t.Fatalf("real send to demo: %v", err)
	}
	if h, err := st.thread(ctx, id); err != nil || h.latest().Handle != "live" || h.latest().State != "paused" {
		t.Fatalf("demo modified real turn: %+v %v", h, err)
	}
}

// Signal when command() is selecting on the worker, before handoff.
type handoffContext struct {
	context.Context
	waiting chan struct{}
}

func (c handoffContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestChiefRetirementBeforeSend(t *testing.T) {
	for _, state := range []string{"interrupted", "idle"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			id, err := st.accept(ctx, "", "start", "", true)
			if err != nil {
				t.Fatal(err)
			}
			r := &Runner{ctx: ctx, Store: st, Chief: DemoChief{}}
			w := &chiefWorker{done: make(chan struct{})}
			r.chiefs.Store(id, w)
			sending := handoffContext{ctx, make(chan struct{}, 1)}
			result := make(chan error, 1)
			go func() {
				_, err := r.sendChief(sending, id, "follow-up", newTurn{}, 0)
				result <- err
			}()
			<-sending.waiting
			x := turn{threadSummary: threadSummary{ID: id, State: state}, Number: 1}
			if err := st.checkpoint(ctx, x); err != nil {
				t.Fatal(err)
			}
			w.publishCursor(1, x)
			r.chiefs.Delete(id)
			close(w.done)
			err = <-result
			if state == "interrupted" && err != errBusy || state == "idle" && err != nil {
				t.Fatal(state, err)
			}
			r.chiefs.Range(func(_, v any) bool { <-v.(*chiefWorker).done; return true })
			h, err := st.thread(ctx, id)
			if err != nil || state == "interrupted" && len(h) != 1 || state == "idle" && len(h) != 2 {
				t.Fatal(state, h, err)
			}
		})
	}
}

func TestUnconfirmedFollowups(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	srv, stop := chatServer(t, db, DemoChief{Settle: time.Hour})
	var d threadDetail
	call(t, srv, "POST", chats, map[string]string{"text": "start"}, 202, &d)
	id := d.Conversation.ID
	url := chats + "/" + id
	call(t, srv, "POST", url+"/pause", nil, 200, nil)
	call(t, srv, "POST", url+"/messages", map[string]string{"text": "pending"}, 202, nil)
	stop()

	// Simulate shutdown after committing another intent, before its ref.
	ctx := t.Context()
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, err := st.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	x := h.latest()
	x.Followups = append(x.Followups, followup{Text: "lost"})
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	srv, _ = chatServer(t, db, DemoChief{})
	d = chatState(t, srv, url, "interrupted")
	call(t, srv, "POST", url+"/messages", map[string]any{"text": "queue only", "pausedTurn": 1}, 409, nil)
	if len(d.Messages) != 3 || d.Messages[1].Ref != "#1" || d.Messages[1].SendState != "uncertain" || d.Messages[2].SendState != "uncertain" {
		t.Fatal(d)
	}
	call(t, srv, "POST", url+"/messages", map[string]string{"text": "continue"}, 202, nil)
	d = chatState(t, srv, url, "idle")
	h, err = st.thread(ctx, id)
	if err != nil || len(d.Messages) != 5 || d.Messages[2].Text != "lost" || len(h.replay()) != 4 {
		t.Fatal(err, d, h.replay())
	}
}

func TestConversationOrganization(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	srv, stop := chatServer(t, db, DemoChief{})
	var d threadDetail
	call(t, srv, "POST", chats, map[string]string{"text": "first"}, 202, &d)
	path := chats + "/" + d.Conversation.ID
	before := chatState(t, srv, path, "idle")
	pin := map[string]bool{"pinned": true}
	call(t, srv, "POST", chats+"/demo-missing/organize", pin, 404, nil)
	call(t, srv, "POST", path+"/organize", map[string]bool{}, 400, nil)
	call(t, srv, "POST", path+"/organize", pin, 200, nil)
	call(t, srv, "POST", path+"/organize", map[string]bool{"archived": true}, 200, nil)
	stop()

	srv, _ = chatServer(t, db, DemoChief{})
	before.Conversation.Pinned, before.Conversation.Archived = true, true
	if after := chatState(t, srv, path, "idle"); !reflect.DeepEqual(before, after) {
		t.Fatalf("want %+v after reopen, got %+v", before, after)
	}
	var list struct{ Conversations []threadSummary }
	call(t, srv, "GET", chats, nil, 200, &list)
	if len(list.Conversations) != 1 || list.Conversations[0] != before.Conversation {
		t.Fatal(list)
	}
	var saved threadSettings
	call(t, srv, "POST", path+"/organize", map[string]bool{"archived": false}, 200, &saved)
	if !saved.Pinned || saved.Archived {
		t.Fatal(saved)
	}
	call(t, srv, "POST", path+"/organize", map[string]bool{"pinned": false}, 200, nil)
	before.Conversation.threadSettings = threadSettings{}
	if after := chatState(t, srv, path, "idle"); !reflect.DeepEqual(before, after) {
		t.Fatalf("round trip changed conversation: %+v", after)
	}
}

func TestOrganizeRunningConversation(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, _ := chatServer(t, db, DemoChief{Settle: time.Hour})
	var d threadDetail
	call(t, srv, "POST", chats, map[string]string{"text": "explore"}, 202, &d)
	path := chats + "/" + d.Conversation.ID
	// Starting records the model and the handle. Compare only after that.
	eventually(t, "started", func() bool {
		h, err := st.thread(t.Context(), d.Conversation.ID)
		return err == nil && h.latest().Handle != ""
	})
	req := proposalRequest{Turn: 1, Note: NoteInput{ID: "/atlas/export", Kind: "TASK", Text: "Export"}}
	call(t, srv, "POST", path+"/proposals", req, 200, nil)
	before := chatState(t, srv, path, "running")
	call(t, srv, "POST", path+"/organize", map[string]bool{"archived": true}, 200, nil)
	before.Conversation.Archived = true
	if after := chatState(t, srv, path, "running"); !reflect.DeepEqual(before, after) {
		t.Fatalf("archive changed live conversation: %+v", after)
	}
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "follow-up"}, 202, nil)
	after := chatState(t, srv, path, "running")
	if !after.Conversation.Archived || after.Conversation.Pending != 1 || len(after.Messages) != 2 {
		t.Fatal(after)
	}
}

func TestConversationRename(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	srv, stop := chatServer(t, db, DemoChief{})
	var d threadDetail
	call(t, srv, "POST", chats, map[string]string{"text": "first"}, 202, &d)
	path := chats + "/" + d.Conversation.ID
	chatState(t, srv, path, "idle")
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "second"}, 202, nil)
	before := chatState(t, srv, path, "idle")

	in := map[string]string{"title": "  Export review  "}
	call(t, srv, "POST", chats+"/demo-missing/rename", in, 404, nil)
	var saved struct{ Title string }
	call(t, srv, "POST", path+"/rename", in, 200, &saved)
	if saved.Title != "Export review" {
		t.Fatal(saved)
	}
	call(t, srv, "POST", path+"/rename", map[string]string{"title": " \t\n"}, 400, nil)
	stop()

	srv, _ = chatServer(t, db, DemoChief{})
	before.Conversation.Title = saved.Title
	after := chatState(t, srv, path, "idle")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("want %+v after reopen, got %+v", before, after)
	}
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "third"}, 202, nil)
	after = chatState(t, srv, path, "idle")
	var list struct{ Conversations []threadSummary }
	call(t, srv, "GET", chats, nil, 200, &list)
	if after.Conversation.Title != saved.Title || len(list.Conversations) != 1 || list.Conversations[0] != after.Conversation {
		t.Fatalf("after reply: %+v, list: %+v", after, list)
	}
}

func TestConversationModel(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, stop := chatServer(t, db, DemoChief{})
	pinned := modelChoice{Model: "claude-opus-4-6", Provider: "anthropic"}
	var d threadDetail
	call(t, srv, "POST", chats, map[string]string{"text": "first"}, 202, &d)
	id := d.Conversation.ID
	path := chats + "/" + id
	// What each turn ran with, then what the next one will.
	check := func(current modelChoice, ran ...modelChoice) {
		t.Helper()
		d := chatState(t, srv, path, "idle")
		var list struct{ Conversations []threadSummary }
		call(t, srv, "GET", chats, nil, 200, &list)
		h, err := st.thread(ctx, id)
		if err != nil || d.Conversation.modelChoice != current || list.Conversations[0] != d.Conversation || len(h) != len(ran) {
			t.Fatalf("want %+v: detail %+v, list %+v, %d turns, %v", current, d.Conversation, list, len(h), err)
		}
		for i, want := range ran {
			if h[i].modelChoice != want {
				t.Fatalf("turn %d ran with %+v, want %+v", i+1, h[i].modelChoice, want)
			}
		}
	}
	send := func() {
		t.Helper()
		call(t, srv, "POST", path+"/messages", map[string]string{"text": "next"}, 202, nil)
		chatState(t, srv, path, "idle")
	}
	check(pinned, pinned)
	send()
	check(pinned, pinned, pinned)

	call(t, srv, "POST", chats+"/demo-missing/model", pinned, 404, nil)
	for _, bad := range []modelChoice{{}, {Effort: "high"}, {Provider: "openai"}, {Model: "gpt-5", Provider: "nope"}, {Model: "gpt-4.1", Effort: "high"}} {
		call(t, srv, "POST", path+"/model", bad, 400, nil)
	}
	check(pinned, pinned, pinned)

	other := modelChoice{Model: "gpt-5", Provider: "openrouter", Effort: "high"}
	var saved modelChoice
	call(t, srv, "POST", path+"/model", other, 200, &saved)
	if saved != other {
		t.Fatal(saved)
	}
	check(other, pinned, pinned)
	stop()
	srv, _ = chatServer(t, db, DemoChief{})
	check(other, pinned, pinned)
	send()
	check(other, pinned, pinned, other)
	// Default effort is a choice too, not a fall back to the last turn's.
	reset := modelChoice{Model: "gpt-5", Provider: "openrouter"}
	call(t, srv, "POST", path+"/model", reset, 200, nil)
	check(reset, pinned, pinned, other)
	send()
	check(reset, pinned, pinned, other, reset)
}

func TestConversationModelBeforePinning(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Turns from before routes were recorded only say "default".
	id, err := st.accept(ctx, "", "old", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.checkpoint(ctx, turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1}); err != nil {
		t.Fatal(err)
	}
	srv, _ := chatServer(t, db, DemoChief{Settle: time.Hour})
	path := chats + "/" + id
	call(t, srv, "POST", path+"/model", modelChoice{Effort: "high"}, 200, nil)
	if d := chatState(t, srv, path, "idle"); d.Conversation.modelChoice != (modelChoice{Effort: "high"}) {
		t.Fatal(d)
	}
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "new"}, 202, nil)
	want := modelChoice{Model: "claude-opus-4-6", Provider: "anthropic", Effort: "high"}
	eventually(t, "pinned while running", func() bool {
		d := chatState(t, srv, path, "running")
		return d.Conversation.modelChoice == want
	})
	call(t, srv, "POST", path+"/model", modelChoice{Model: "gpt-5"}, 409, nil)
	call(t, srv, "POST", path+"/pause", nil, 200, nil)
	call(t, srv, "POST", path+"/model", modelChoice{Model: "gpt-5"}, 409, nil)
	h, err := st.thread(ctx, id)
	if err != nil || h[0].modelChoice != (modelChoice{}) || h[1].modelChoice != want || h[1].Current != want {
		t.Fatal(h, err)
	}
}

func TestConversationDemo(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	srv, stop := chatServer(t, db, DemoChief{Settle: time.Hour})
	var a, b threadDetail
	call(t, srv, "POST", chats, map[string]string{"text": "   "}, 400, nil)
	call(t, srv, "POST", chats+"/missing/messages", map[string]string{"text": "hello"}, 404, nil)
	call(t, srv, "POST", chats, map[string]string{"text": "bad", "provider": "openrouter"}, 400, nil)
	call(t, srv, "POST", chats, map[string]string{"text": "bad", "effort": "huge"}, 400, nil)
	call(t, srv, "POST", chats, map[string]string{"text": "first", "model": "specific", "provider": "openrouter", "effort": "none"}, 202, &a)
	path := chats + "/" + a.Conversation.ID
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "override", "effort": "high"}, 400, nil)
	if a.Conversation.State != "running" || len(a.Messages) != 1 || a.Messages[0].Blocks[0].Text != "first" {
		t.Fatalf("accepted: %+v", a)
	}
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "first"}, 202, nil)
	call(t, srv, "POST", path+"/pause", nil, 200, nil)
	call(t, srv, "POST", path+"/messages", map[string]any{"text": "wrong turn", "pausedTurn": 2}, 409, nil)
	for _, text := range []string{"second", "third"} {
		call(t, srv, "POST", path+"/messages", map[string]any{"text": text, "pausedTurn": 1}, 202, nil)
	}
	during := chatState(t, srv, path, "paused")
	if len(during.Messages) != 4 || during.Messages[1].SendState != "confirmed" || during.Messages[2].Ref != "#2" || during.Messages[2].SendState != "pending" || during.Messages[3].Ref != "#3" || during.Messages[3].SendState != "pending" {
		t.Fatal(during)
	}
	call(t, srv, "POST", path+"/resume", nil, 200, nil)
	call(t, srv, "POST", path+"/messages", map[string]any{"text": "stale pause", "pausedTurn": 1}, 409, nil)
	after := chatState(t, srv, path, "running")
	if len(after.Messages) != 4 || after.Messages[2].Text != "second" || after.Messages[2].SendState != "confirmed" || after.Messages[3].Text != "third" || after.Messages[3].SendState != "confirmed" {
		t.Fatal(after)
	}
	call(t, srv, "POST", chats, map[string]string{"text": "second"}, 202, &b)
	stop()
	srv, _ = chatServer(t, db, DemoChief{})
	if d := chatState(t, srv, path, "interrupted"); d.Error == "" || len(d.Messages) != 4 || d.Messages[3].Ref != "#3" {
		t.Fatalf("restart: %+v", d)
	}
	other := chats + "/" + b.Conversation.ID
	chatState(t, srv, other, "interrupted")
	call(t, srv, "POST", path+"/resume", nil, 409, nil)
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "now?"}, 202, nil)
	d := chatState(t, srv, path, "idle")
	if len(d.Messages) != 6 || d.Messages[0].TurnState != "interrupted" || d.Messages[4].TurnState != "idle" || !strings.Contains(d.Messages[5].Text, "first") ||
		d.Conversation.modelChoice != (modelChoice{Model: "specific", Provider: "openrouter", Effort: "none"}) {
		t.Fatalf("continued: %+v", d)
	}
	if d := chatState(t, srv, other, "interrupted"); len(d.Messages) != 1 || d.Messages[0].Text != "second" {
		t.Fatalf("other: %+v", d)
	}
	var list struct{ Conversations []threadSummary }
	call(t, srv, "GET", chats, nil, 200, &list)
	if len(list.Conversations) != 2 || list.Conversations[0] != d.Conversation {
		t.Fatalf("list: %+v", list)
	}
}
