package fab

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRecallOwnerImages(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	u := screenshot(t, 2)
	u.Caption = "Current layout"
	const input = "Check 🍐 /atlas/layout"
	id, err := s.accept(ctx, "", input, "", false, u)
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	x := history.latest()
	x.State = "idle"
	x.Output = []AgentMessage{
		{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", Text: "hidden"}}, Images: []ImageRef{{Caption: "hidden"}}},
		textMessage("ASSISTANT", strings.Repeat("語", excerptSize)+"conclusion"),
	}
	if err := s.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	if _, err := s.accept(ctx, id, "Unrelated", "", false, screenshot(t, 3)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(s, nil))
	defer srv.Close()
	for _, query := range []string{"q=check", "q=conclusion", "path=atlas/layout"} {
		var page conversationResults
		call(t, srv, "GET", chats+"/search?recall=true&"+query, nil, 200, &page)
		if len(page.Hits) != 1 || page.Hits[0].ImageSummary != " · 1 image(s) · 1: Current layout" {
			t.Fatal(page)
		}
	}
	// Offsets count characters. The last character of the owner message
	// still carries its image, but a reply-only page does not.
	n := utf8.RuneCountInString(input)
	for _, offset := range []int{0, n - 1, n, excerptSize} {
		var page struct {
			Images []ImageRef
		}
		call(t, srv, "GET", fmt.Sprintf("%s/excerpt?id=%s&turn=1&offset=%d", chats, id, offset), nil, 200, &page)
		var want []ImageRef
		if offset < n {
			want = x.Images
		}
		if !slices.Equal(page.Images, want) {
			t.Fatalf("offset %d: %v", offset, page.Images)
		}
	}
}

func TestRecallWorkstreamActions(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	const path = "atlas/export"
	if _, _, err := s.CreateWorkstream(ctx, Workstream{ID: path, Title: "Export", Brief: "CSV"}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(s, nil))
	defer srv.Close()
	for _, tc := range []struct{ tool, args, relation string }{
		{"answerQuestion", `{"id":"atlas/export:Q-1"}`, "Answered question"},
		{"answerPrompt", `{"prompt":"atlas/export:private-id","text":"private reply"}`, "Answered prompt"},
		{"prompts", `{"workstream":"/atlas/export"}`, "Inspected"},
		{"note", `{"id":"/atlas/export"}`, "Inspected"},
	} {
		id, err := s.accept(ctx, "", "Go ahead", "", false)
		if err != nil {
			t.Fatal(err)
		}
		x := turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1, Output: []AgentMessage{
			{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "TOOL_CALL", CallID: "1", ToolName: tc.tool, Arguments: json.RawMessage(tc.args)}}},
			{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: "1", Text: "private receipt"}}},
		}}
		if err := s.checkpoint(ctx, x); err != nil {
			t.Fatal(err)
		}
		var detail threadDetail
		call(t, srv, "GET", chats+"/"+id, nil, 200, &detail)
		if len(detail.Related) != 1 || detail.Related[0].Path != path || detail.Related[0].Relation != tc.relation {
			t.Fatalf("%s: %+v", tc.tool, detail.Related)
		}
		var page struct{ Hits []conversationHit }
		call(t, srv, "GET", chats+"/search?path="+path, nil, 200, &page)
		if len(page.Hits) == 0 || page.Hits[0].ID != id || page.Hits[0].Relation != tc.relation || page.Hits[0].After != "Go ahead" {
			t.Fatalf("%s: %+v", tc.tool, page.Hits)
		}
	}
	var private struct{ Hits []conversationHit }
	call(t, srv, "GET", chats+"/search?q=private", nil, 200, &private)
	if len(private.Hits) != 0 {
		t.Fatal(private.Hits)
	}
}

func TestRelatedSpellings(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	for _, id := range []string{"atlas/new_name", "atlas/sample", "atlas/link"} {
		if _, err := s.PutNote(ctx, NoteInput{ID: id, Kind: "DECISION", Text: "Policy"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := (&Runner{Store: s}).MoveScope(ctx, "atlas/new_name", "atlas/final"); err != nil {
		t.Fatal(err)
	}
	x := turn{Input: "Use `/atlas/new_name`, **atlas/final**. Not /atlas/final/missing or ~/atlas/link.\n" +
		"https://docs.example:80/atlas/link?q=/atlas/link\n```sh\n/atlas/sample\n```\n",
		Output: []AgentMessage{textMessage("ASSISTANT", "In /atlas: /atlas/new_name and /atlas/final.")}}
	detail, err := s.discussion(ctx, thread{x}, nil)
	if err != nil {
		t.Fatal(err)
	}
	links := detail.Related
	if len(links) != 2 || links[0].Kind != "scope" || links[1].Path != "atlas/final" || strings.Join(links[1].Mentions, ",") != "/atlas/new_name,atlas/final,/atlas/final" {
		t.Fatal(links)
	}
}

func TestRecallPathLocation(t *testing.T) {
	const path = "atlas/export"
	paths := formerPaths{"old/orders": path}
	long := strings.Repeat("注文", 1600) + " See /old/orders."
	for _, chief := range []bool{false, true} {
		x := turn{Input: long}
		if chief {
			x.Input = "Go ahead 👍"
			x.Output = []AgentMessage{textMessage("ASSISTANT", long)}
		}
		q := conversationSearch{recall: true, path: path, paths: paths}
		ref := x.references(paths, nil, nil)[path]
		got := q.pathHit(x, 0, ref)
		if got.Offset == 0 || got.Match != "/old/orders" || (got.Kind == "chief") != chief {
			t.Fatal(got)
		}
	}
}

func TestRecallConfirmedFollowup(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	for _, path := range []string{"atlas/export", "atlas/private"} {
		if _, err := s.PutNote(ctx, NoteInput{ID: path, Kind: "TASK", Text: "Orders"}); err != nil {
			t.Fatal(err)
		}
	}
	id, err := s.accept(ctx, "", "First", "", false)
	if err != nil {
		t.Fatal(err)
	}
	x := turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1, Followups: []followup{{Text: "uncertain /atlas/private"}}}
	if err := s.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	if _, err := s.accept(ctx, id, "Second", "", false); err != nil {
		t.Fatal(err)
	}
	guide := textMessage("USER", "Check /atlas/export")
	guide.SendState, guide.SendIndex = "confirmed", 1
	x.Number, x.State = 2, "paused"
	x.Followups = []followup{{Text: guide.Text, Ref: "#1"}, {Text: "pending /atlas/private", Ref: "#2"}}
	x.Output = []AgentMessage{
		textMessage("ASSISTANT", strings.Repeat("語", 3000)),
		textMessage("USER", "internal /atlas/private"),
		guide,
		textMessage("ASSISTANT", "Checked /atlas/export"),
	}
	if err := s.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(s, nil))
	defer srv.Close()
	var detail threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &detail)
	if len(detail.Related) != 1 || detail.Related[0].Turn != 2 || detail.Related[0].Path != "atlas/export" {
		t.Fatal(detail.Related)
	}
	search := func(query string) []conversationHit {
		var page conversationResults
		call(t, srv, "GET", chats+"/search?"+query, nil, 200, &page)
		return page.Hits
	}
	if hits := search("q=Check"); len(hits) != 2 || hits[0].Followup != 2 || detail.Messages[hits[0].Message].Text != guide.Text {
		t.Fatal(hits)
	}
	for _, q := range []string{"path=atlas/private", "recall=true&path=atlas/private", "recall=true&q=private", "path=atlas/exp", "recall=true&path=atlas/exp"} {
		if hits := search(q); len(hits) != 0 {
			t.Fatal(q, hits)
		}
	}
	for _, q := range []string{"path=atlas/export", "recall=true&path=atlas/export", "recall=true&q=Check"} {
		hits := search(q)
		if len(hits) != 1 || hits[0].Kind != "user" || hits[0].Turn != 2 || hits[0].Before+hits[0].Match+hits[0].After != guide.Text {
			t.Fatal(q, hits)
		}
		h := hits[0]
		if !strings.HasPrefix(q, "recall") {
			if detail.Messages[h.Message].Text != "Second" {
				t.Fatal(h)
			}
			continue
		}
		if h.Source != "/conversations/"+id+"?turn=2" || h.Offset == 0 || h.Followup != 0 {
			t.Fatal(h)
		}
		var excerpt struct{ Messages []speech }
		call(t, srv, "GET", fmt.Sprintf("%s/excerpt?id=%s&turn=2&offset=%d", chats, id, h.Offset), nil, 200, &excerpt)
		m := excerpt.Messages
		if len(m) != 3 || m[0].Kind != "chief" || m[1] != (speech{"user", guide.Text}) || m[2] != (speech{"chief", "Checked /atlas/export"}) {
			t.Fatal(m)
		}
	}
}

func TestRecallAcrossThreads(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	s, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []NoteInput{{ID: "other/rule", Kind: "DECISION", Text: "Blue"}, {ID: "atlas/read", Kind: "TASK", Text: "Read"}} {
		if _, err := s.PutNote(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.CreateWorkstream(ctx, Workstream{ID: "atlas/export", Title: "Export", Brief: "CSV"}); err != nil {
		t.Fatal(err)
	}
	id, err := s.accept(ctx, "", "Look at /atlas/read. And atlas/reader?", "", false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := (&Runner{Store: s}).changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: NoteInput{ID: "atlas/policy", Kind: "DECISION", Text: "hidden draft"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&Runner{Store: s}).changeProposal(ctx, id, "accept", proposalRequest{Version: p.Version, Note: NoteInput{ID: p.Note.ID}}); err != nil {
		t.Fatal(err)
	}
	x := turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1, Output: []AgentMessage{
		{Role: "ASSISTANT", Blocks: []MessageBlock{
			{Kind: "THINKING", Text: "hidden reasoning", Signature: "hidden signature"},
			{Kind: "TOOL_CALL", CallID: "a", ToolName: "writeNote", Arguments: json.RawMessage(`"{\"id\":\"/other/rule\",\"text\":\"hidden\"}"`)},
			{Kind: "TOOL_CALL", CallID: "b", ToolName: "startWorkstream", Arguments: json.RawMessage(`{}`)},
			{Kind: "TOOL_CALL", CallID: "c", ToolName: "answerNote", Arguments: json.RawMessage(`{"id":"atlas/read"}`)},
		}},
		{Role: "USER", Blocks: []MessageBlock{
			{Kind: "TOOL_RESULT", CallID: "c", Text: "hidden error", Errored: true},
			{Kind: "TOOL_RESULT", CallID: "b", Text: "started atlas/export: Export · repo"},
			{Kind: "TOOL_RESULT", CallID: "a", Text: "noted other/rule (rev 1): DECISION OPEN"},
		}},
	}}
	if err := s.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	if _, err := s.accept(ctx, id, "Another question", "", false); err != nil {
		t.Fatal(err)
	}
	x.Number = 2
	x.Output = []AgentMessage{textMessage("ASSISTANT", strings.Repeat("語", 3000)+"CAFÉ"+strings.Repeat("!", 3000))}
	if err := s.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	for range searchPage {
		if _, err := s.accept(ctx, "", "café second thread", "", false); err != nil {
			t.Fatal(err)
		}
	}
	demo, err := s.accept(ctx, "", "hidden demo /atlas/read", "", true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := httptest.NewServer(Handler(s, nil))
	defer srv.Close()
	var detail threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &detail)
	if len(detail.Related) != 4 || detail.Related[0].Phase != "intake" || detail.Related[0].Relation != "Started workstream" || detail.Related[1].Relation != "Accepted proposal" || detail.Related[2].Relation != "Mentioned" || detail.Related[3].Relation != "Wrote note" {
		t.Fatal(detail.Related)
	}
	type results struct {
		Hits []conversationHit
		More bool
	}
	search := func(query string) results {
		var out results
		call(t, srv, "GET", chats+"/search?"+query, nil, 200, &out)
		return out
	}
	for _, link := range detail.Related {
		got := search("path=" + link.Path)
		if len(got.Hits) != 1 || got.Hits[0].ID != id || got.Hits[0].Turn != 1 || got.Hits[0].Relation != link.Relation {
			t.Fatal(got)
		}
	}
	if err := (&Runner{Store: s}).MoveScope(ctx, "atlas/policy", "other/policy"); err != nil {
		t.Fatal(err)
	}
	call(t, srv, "GET", chats+"/"+id, nil, 200, &detail)
	if detail.Related[2].Path != "other/policy" || len(search("path=other/policy").Hits) != 1 {
		t.Fatal(detail.Related)
	}
	// A finished workstream keeps its phase at its new path.
	if _, err := s.db.Exec(`UPDATE workstreams SET phase='done', state=json_set(state,'$.workstream.phase','done') WHERE id='atlas/export';
		UPDATE notes SET status='DONE' WHERE id='atlas/export'; DELETE FROM events WHERE ws='atlas/export'`); err != nil {
		t.Fatal(err)
	}
	if err := (&Runner{Store: s}).MoveScope(ctx, "atlas/export", "atlas/exported"); err != nil {
		t.Fatal(err)
	}
	call(t, srv, "GET", chats+"/"+id, nil, 200, &detail)
	if link := detail.Related[0]; link.Path != "atlas/exported" || link.Phase != "done" {
		t.Fatal(detail.Related)
	}
	if got := search("recall=true&path=other/policy"); len(got.Hits) != 1 || got.Hits[0].Relation != "Accepted proposal" {
		t.Fatal(got)
	}
	if got := search("recall=true&path=other/rule"); len(got.Hits) != 0 {
		t.Fatal("tool-only path in recall", got)
	}
	if got := search("recall=true&q=hidden"); len(got.Hits) != 0 {
		t.Fatal(got)
	}
	if got := search("recall=true&q=caf%C3%A9"); len(got.Hits) != searchPage || !got.More {
		t.Fatal(got)
	}
	got := search("recall=true&q=caf%C3%A9&offset=10")
	if len(got.Hits) != 1 || got.More {
		t.Fatal(got)
	}
	h := got.Hits[0]
	if h.Source != "/conversations/"+id+"?turn=2" || h.Match != "CAFÉ" || h.Kind != "chief" || h.Title != "" {
		t.Fatal(h)
	}
	var page struct {
		Messages []speech
		Source   string
		Next     int
	}
	call(t, srv, "GET", fmt.Sprintf("%s/excerpt?id=%s&turn=2&offset=%d", chats, id, h.Offset), nil, 200, &page)
	if page.Source != h.Source || page.Next != h.Offset+excerptSize || len(page.Messages) != 1 || page.Messages[0].Kind != "chief" || !strings.Contains(page.Messages[0].Text, "CAFÉ") || utf8.RuneCountInString(page.Messages[0].Text) != excerptSize {
		t.Fatal(page)
	}
	call(t, srv, "GET", chats+"/excerpt?id="+id+"&turn=1", nil, 200, &page)
	if len(page.Messages) != 1 || page.Messages[0] != (speech{"user", detail.Messages[0].Text}) {
		t.Fatal(page)
	}
	call(t, srv, "GET", chats+"/excerpt?id="+demo+"&turn=1", nil, 404, nil)
	call(t, srv, "GET", chats+"/excerpt?id="+id+"&turn=3", nil, 404, nil)
	for _, bad := range []string{"/search", "/search?q=a&path=b", "/search?q=x&offset=-1", "/excerpt?id=x&turn=0"} {
		call(t, srv, "GET", chats+bad, nil, 400, nil)
	}
}
