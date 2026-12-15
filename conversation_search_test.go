package fab

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestConversationSearch(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.accept(ctx, "", "First   discussion", "hidden-model", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.accept(ctx, "", "hidden-demo", "", true); err != nil {
		t.Fatal(err)
	}
	x := turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1}
	x.Output = []AgentMessage{
		textMessage("SYSTEM", "hidden-system"),
		{Role: "ASSISTANT", Text: "hidden-aggregate", Blocks: []MessageBlock{
			{Kind: "THINKING", Text: "Trace [ä]", Signature: "hidden-signature"},
			{Kind: "TEXT", Text: strings.Repeat("🍐", 90) + "[Ä]" + strings.Repeat("界", 90)},
			{Kind: "TOOL_CALL", CallID: "hidden-id", ToolName: "lookup", Arguments: json.RawMessage(`"{\"q\":\"[Ä]\"}"`)},
		}},
		{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: "hidden-id", Text: "[Ä] found"}}},
	}
	x.Followups = []followup{{Text: "first guidance"}}
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	if _, err := st.accept(ctx, id, "Ask about [ä]", "", false); err != nil {
		t.Fatal(err)
	}
	x.Number, x.State, x.Handle = 2, "paused", "hidden-handle"
	x.Output = nil
	x.Followups = []followup{{Text: "second guidance", Ref: "#1"}}
	for range conversationPage + 1 {
		x.Output = append(x.Output, textMessage("ASSISTANT", "another block"))
	}
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(st, nil))
	defer srv.Close()
	search := func(q, opts string, kinds ...string) []conversationHit {
		t.Helper()
		var got conversationResults
		call(t, srv, "GET", chats+"/search?q="+url.QueryEscape(q)+opts, nil, 200, &got)
		if got.More || got.Hits == nil || len(got.Hits) != len(kinds) {
			t.Fatalf("%q: %+v", q, got)
		}
		for i, h := range got.Hits {
			if h.ID != id || h.Title != "First discussion" || h.Kind != kinds[i] || !strings.EqualFold(h.Match, strings.TrimSpace(q)) {
				t.Fatalf("%q: %+v", q, h)
			}
		}
		return got.Hits
	}
	search("First discussion", "", "title")
	if h := search("second guidance", "", "user")[0]; h.Followup != 2 {
		t.Fatal(h)
	}
	hits := search(" [ä] ", "", "chief", "user")
	h := hits[0]
	if h.Message != 2 || h.Block != 1 || hits[1].Message != 5 || hits[1].Followup != 0 || h.Before != "…"+strings.Repeat("🍐", 40) || h.After != strings.Repeat("界", 60)+"…" {
		t.Fatal(hits)
	}
	const activity = "&activity=true"
	search("hidden", activity)
	search("lookup", "")
	search("lookup", activity, "tool")
	hits = search("[ä]", activity, "reasoning", "chief", "arguments", "result", "user")
	if hits[2].Before != `{"q":"` || hits[3].Message != 3 {
		t.Fatal(hits)
	}
	var page conversationResults
	call(t, srv, "GET", chats+"/search?q=another", nil, 200, &page)
	if !page.More || len(page.Hits) != conversationPage {
		t.Fatal(page)
	}
	search("another", "&offset="+strconv.Itoa(conversationPage), "chief")
	for _, q := range []string{"", "a&offset=-1", strings.Repeat("a", 257)} {
		call(t, srv, "GET", chats+"/search?q="+q, nil, 400, nil)
	}
	if err := st.renameThread(ctx, id, "Owner-only title"); err != nil {
		t.Fatal(err)
	}
	search("Owner-only", "&recall=true")
	for _, private := range []string{"hidden", "Trace", "lookup", "found"} {
		search(private, "&recall=true")
	}
	var excerpt struct{ Messages []speech }
	call(t, srv, "GET", chats+"/excerpt?id="+id+"&turn=1", nil, 200, &excerpt)
	if len(excerpt.Messages) != 2 || excerpt.Messages[1] != (speech{"chief", strings.Repeat("🍐", 90) + "[Ä]" + strings.Repeat("界", 90)}) {
		t.Fatal(excerpt)
	}
	for name, value := range map[string]string{"X-Fab-Persistent": "1", "X-Fab-Client": "chief"} {
		for _, opts := range []string{"", activity, "&recall=true" + activity, "&recall=true"} {
			req := httptest.NewRequest("GET", chats+"/search?q=first"+opts, nil)
			req.Header.Set(name, value)
			res := httptest.NewRecorder()
			Handler(st, nil).ServeHTTP(res, req)
			if opts != "&recall=true" {
				if res.Code != 403 {
					t.Fatalf("%s %s: %d", name, opts, res.Code)
				}
				continue
			}
			var got conversationResults
			if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got.Hits) != 1 || got.Hits[0].Title != "" || got.Hits[0].Source != "/conversations/"+id+"?turn=1" {
				t.Fatalf("%s: %s", name, res.Body)
			}
		}
	}
}
