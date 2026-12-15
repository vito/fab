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

func TestConversationDemo(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	srv, stop := chatServer(t, db, DemoChief{Settle: time.Hour})
	var a, b threadDetail
	call(t, srv, "POST", chats, map[string]string{"text": "   "}, 400, nil)
	call(t, srv, "POST", chats+"/missing/messages", map[string]string{"text": "hello"}, 404, nil)
	call(t, srv, "POST", chats, map[string]string{"text": "first", "model": "specific"}, 202, &a)
	path := chats + "/" + a.Conversation.ID
	if a.Conversation.State != "running" || len(a.Messages) != 1 || a.Messages[0].Blocks[0].Text != "first" {
		t.Fatalf("accepted: %+v", a)
	}
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "busy"}, 409, nil)
	call(t, srv, "POST", path+"/pause", nil, 200, nil)
	chatState(t, srv, path, "paused")
	call(t, srv, "POST", path+"/resume", nil, 200, nil)
	chatState(t, srv, path, "running")
	call(t, srv, "POST", chats, map[string]string{"text": "second"}, 202, &b)
	stop()
	srv, _ = chatServer(t, db, DemoChief{})
	if d := chatState(t, srv, path, "interrupted"); d.Error == "" || len(d.Messages) != 1 {
		t.Fatalf("restart: %+v", d)
	}
	other := chats + "/" + b.Conversation.ID
	chatState(t, srv, other, "interrupted")
	call(t, srv, "POST", path+"/resume", nil, 409, nil)
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "now?"}, 202, nil)
	d := chatState(t, srv, path, "idle")
	if len(d.Messages) != 3 || d.Messages[0].TurnState != "interrupted" || d.Messages[1].TurnState != "idle" || !strings.Contains(d.Messages[2].Text, "first") || d.Conversation.Model != "specific" {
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
