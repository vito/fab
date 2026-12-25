package fab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The card-to-rule round trip over the API: preview, save, listed, and
// the next prompt like it answered by the rule.
func TestAPIAlwaysAllow(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	path := filepath.Join(t.TempDir(), "fab.toml")
	rules := &PromptRules{Path: path}
	if err := rules.WriteDefault(); err != nil {
		t.Fatal(err)
	}
	r, _, _, ws := startPromptRunner(t, e, st, "api rules", func(r *Runner) { r.Rules = rules })
	srv := httptest.NewServer(Handler(st, r))
	t.Cleanup(srv.Close)

	id := e.ask(ws, pushApproval("https://github.com/vito/fab @ refs/tags/v1", ""))
	force := e.ask(ws, approvalBy("git-force-push", "r @ refs/heads/x", "committer", "", "", true))
	waitRecorded(t, st, ws, force)
	rulePath := "/v1/prompts/" + ws + "/" + id + "/rule"

	var preview struct {
		Rule  PromptRule
		TOML  string
		Path  string
		Saved bool
	}
	call(t, srv, "POST", rulePath, map[string]any{}, 200, &preview)
	if preview.Saved || preview.Path != path || !strings.Contains(preview.TOML, `subject = "https://github.com/vito/fab @ refs/tags/v1"`) {
		t.Errorf("preview: %+v", preview)
	}
	call(t, srv, "POST", "/v1/prompts/"+ws+"/"+force+"/rule", map[string]any{}, 400, nil)
	call(t, srv, "POST", rulePath, map[string]any{"scope": "function"}, 400, nil) // pushApproval names no function

	var saved struct {
		Rule   PromptRule
		Saved  bool
		Prompt PromptRecord
	}
	call(t, srv, "POST", rulePath, map[string]any{"save": true}, 200, &saved)
	if !saved.Saved || saved.Prompt.Resolution != "answered" || saved.Prompt.Answer != "session" {
		t.Errorf("saved: %+v", saved)
	}
	call(t, srv, "POST", rulePath, map[string]any{"save": true}, 409, nil)
	data, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(data), DefaultFabTOML) || !strings.Contains(string(data), `name = "`+saved.Rule.Name+`"`) {
		t.Errorf("fab.toml:\n%s", data)
	}
	var listed struct {
		Rules []PromptRule
		Error string
	}
	call(t, srv, "GET", "/v1/prompt-rules", nil, 200, &listed)
	if len(listed.Rules) != 2 || listed.Rules[1].Name != saved.Rule.Name || listed.Error != "" {
		t.Errorf("rules: %+v", listed)
	}
	next := e.ask(ws, pushApproval("https://github.com/vito/fab @ refs/tags/v1", ""))
	if rec := waitResolved(t, st, ws, next, "answered"); rec.Why != "rule "+saved.Rule.Name {
		t.Errorf("next: %+v", rec)
	}
}

// Forever grants can be seen and forgotten; a forgotten one is asked again.
func TestAPIGrants(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	r, ctx, _, ws := startPromptRunner(t, e, st, "api grants")
	srv := httptest.NewServer(Handler(st, r))
	t.Cleanup(srv.Close)
	const key = "approval:v2:k"
	if err := st.PutGrant(ctx, PromptGrant{Key: key, Decision: "forever", Kind: "git-push", Subject: "r @ x", Module: "committer", WS: ws}); err != nil {
		t.Fatal(err)
	}
	var list struct{ Grants []PromptGrant }
	call(t, srv, "GET", "/v1/prompt-grants", nil, 200, &list)
	if len(list.Grants) != 1 || list.Grants[0].Key != key || list.Grants[0].Subject != "r @ x" {
		t.Errorf("grants: %+v", list.Grants)
	}
	call(t, srv, "POST", "/v1/prompt-grants/forget", map[string]string{"persistentKey": key}, 200, nil)
	call(t, srv, "POST", "/v1/prompt-grants/forget", map[string]string{"persistentKey": key}, 404, nil)
	call(t, srv, "GET", "/v1/prompt-grants", nil, 200, &list)
	if len(list.Grants) != 0 {
		t.Errorf("after forgetting: %+v", list.Grants)
	}
	id := e.ask(ws, pushApproval("r @ x", key))
	waitRecorded(t, st, ws, id)
	time.Sleep(100 * time.Millisecond)
	if !recordOf(t, st, ws, id).Pending() {
		t.Error("a forgotten grant answered")
	}
}

// A conversation shows the live prompts of its own latest session, and
// only to the owner's UI. IDs can repeat across sessions. Nothing asked or
// answered is stored.
func TestConversationPrompts(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	r, ctx, _, ws := startPromptRunner(t, e, st, "unrelated")
	srv := httptest.NewServer(Handler(st, r))
	t.Cleanup(srv.Close)
	const private = "SENTINEL"

	start := func(id string) turn {
		t.Helper()
		id, err := st.accept(ctx, id, "Export the orders", "", false)
		if err != nil {
			t.Fatal(err)
		}
		h, err := st.thread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Sessions.Session(ctx, h.latest().session()); err != nil {
			t.Fatal(err)
		}
		return h.latest()
	}
	ask := func(session string, p Prompt) {
		t.Helper()
		e.ask(session, p)
		waitRecorded(t, st, session, p.ID)
	}
	cards := func(x turn) chiefCards {
		t.Helper()
		var out chiefCards
		call(t, srv, "GET", chats+"/"+x.ID+"/prompts", nil, 200, &out)
		return out
	}
	answer := func(session, id string, body any, status int) {
		t.Helper()
		call(t, srv, "POST", "/v1/prompts/"+url.PathEscape(session)+"/"+id, body, status, nil)
	}

	a, b := start(""), start("")
	if got := cards(a); got.Turn != 1 || got.Restoring || got.Prompts == nil || len(got.Prompts) != 0 {
		t.Fatalf("before a prompt: %+v", got)
	}
	approval := pushApproval(private+" subject", private+" key")
	approval.ID = "same"
	other := boolPrompt("another conversation")
	other.ID = "same"
	ask(a.session(), approval)
	ask(b.session(), other)
	ask(ws, other)
	got := cards(a)
	if len(got.Prompts) != 1 {
		t.Fatalf("cards: %+v", got)
	}
	card := got.Prompts[0]
	if card.WS != a.session() || card.Approval.Subject != approval.Approval.Subject || card.Requester.Module != "committer" || strings.Join(card.Approval.Decisions, " ") != "deny once session" {
		t.Errorf("card: %+v", card)
	}
	if card.TraceID != "" || card.SpanID != "" || card.PersistentKey != "" {
		t.Errorf("card links out or can be remembered: %+v", card)
	}
	for header, value := range map[string]string{"X-Fab-Client": "chief", "X-Fab-Persistent": "1"} {
		req, _ := http.NewRequest("GET", srv.URL+chats+"/"+a.ID+"/prompts", nil)
		req.Header.Set(header, value)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("%s read its own prompts: %s", header, resp.Status)
		}
	}
	call(t, srv, "GET", chats+"/missing/prompts", nil, 404, nil)
	call(t, srv, "GET", chats+"/demo-other/prompts", nil, 404, nil)

	// A bad answer leaves it pending. One answer reaches one session.
	answer(a.session(), "same", map[string]any{"approval": "forever"}, 400)
	answer(a.session(), "same", map[string]any{"boolean": true}, 400)
	if len(cards(a).Prompts) != 1 {
		t.Fatal("a bad answer resolved it")
	}
	answer(a.session(), "same", map[string]any{"approval": "deny"}, 200)
	answer(a.session(), "same", map[string]any{"approval": "once"}, 409)
	if got, ok := e.answerOf(a.session(), "same"); !ok || *got.Approval != "deny" {
		t.Errorf("a got %+v", got)
	}
	for _, session := range []string{b.session(), ws} {
		if _, ok := e.answerOf(session, "same"); ok {
			t.Errorf("%s got the answer too", session)
		}
	}
	if len(cards(a).Prompts) != 0 || len(cards(b).Prompts) != 1 {
		t.Errorf("after the answer: %+v, %+v", cards(a), cards(b))
	}
	e.cancelPrompt(b.session(), "same")
	eventually(t, "canceled card gone", func() bool { return len(cards(b).Prompts) == 0 })

	// Oldest first. After a restart one is only a tombstone at first.
	secret := Prompt{ID: "secret", Type: "secret", Message: private + " question", Secret: &PromptSecret{}, CreatedAt: time.Now().Add(-time.Minute)}
	choice := Prompt{ID: "choice", Type: "choice", Message: private + " question", Choice: &PromptChoice{AllowOther: true, AllowNotes: true}}
	text := Prompt{ID: "text", Type: "string", Message: private + " question", String: &PromptString{}}
	ask(a.session(), choice)
	ask(a.session(), secret)
	if got := cards(a); len(got.Prompts) != 2 || got.Prompts[0].ID != "secret" || got.Prompts[1].ID != "choice" {
		t.Fatalf("two cards: %+v", got)
	}
	st.chiefPrompts.Delete(promptKey(a.session(), "secret"))
	if got := cards(a); !got.Restoring || len(got.Prompts) != 1 || got.Prompts[0].ID != "choice" {
		t.Fatalf("offered a tombstone: %+v", got)
	}
	answer(a.session(), "secret", map[string]any{"secret": private}, 502)
	r.promptAdded(ctx, a.session(), secret)
	if got := cards(a); got.Restoring || len(got.Prompts) != 2 {
		t.Fatalf("not restored: %+v", got)
	}
	ask(a.session(), text)
	answer(a.session(), "secret", map[string]any{"secret": private}, 200)
	answer(a.session(), "choice", map[string]any{"choice": map[string]string{"other": private, "notes": private}}, 200)
	answer(a.session(), "text", map[string]any{"string": private}, 200)
	if got, _ := e.answerOf(a.session(), "secret"); got.Secret == nil || *got.Secret != private {
		t.Error("the session did not get the secret")
	}

	// An earlier turn's leftovers belong to no card, nor does a turn that
	// ended wait on anything.
	ask(a.session(), Prompt{ID: "late", Type: "string", Message: private, String: &PromptString{}})
	a.State = "idle"
	a.Output = []AgentMessage{textMessage("ASSISTANT", "Exported.")}
	if err := st.checkpoint(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got := cards(a); len(got.Prompts) != 0 {
		t.Errorf("a finished turn waits: %+v", got)
	}
	next := start(a.ID)
	if got := cards(next); got.Turn != 2 || got.Restoring || len(got.Prompts) != 0 {
		t.Errorf("an earlier turn's prompt: %+v", got)
	}

	// Not in what the chief replays, nor anywhere in the ledger.
	h, err := st.thread(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(h.replay()); strings.Contains(string(raw), private) {
		t.Errorf("replay: %s", raw)
	}
	tables, err := st.strings(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND sql NOT LIKE 'CREATE VIRTUAL%'`)
	if err != nil || len(tables) < 5 {
		t.Fatal(tables, err)
	}
	for _, table := range tables {
		columns, err := st.strings(ctx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for _, column := range columns {
			var n int
			if err := st.db.QueryRow(fmt.Sprintf(`SELECT count(*) FROM %q WHERE instr(CAST(%q AS TEXT), ?)`, table, column), private).Scan(&n); err != nil {
				t.Fatal(table, column, err)
			}
			if n > 0 {
				t.Errorf("%s.%s stores a private prompt or answer", table, column)
			}
		}
	}
}

func TestAPIPrompts(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	r, _, _, ws := startPromptRunner(t, e, st, "api prompts")
	waitFollowed(t, r, ws)
	srv := httptest.NewServer(Handler(st, r))
	t.Cleanup(srv.Close)

	yes := e.ask(ws, boolPrompt("Proceed?"))
	pick := e.ask(ws, Prompt{Type: "choice", Kind: "prompt", Message: "Which?", Choice: &PromptChoice{
		Choices: []PromptChoiceOption{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}, AllowNotes: true}})
	waitRecorded(t, st, ws, pick)

	var list struct{ Prompts []PromptRecord }
	call(t, srv, "GET", "/v1/prompts", nil, 200, &list)
	if len(list.Prompts) != 2 || list.Prompts[0].ID != yes || list.Prompts[0].WS != ws || list.Prompts[0].Boolean == nil {
		t.Errorf("pending: %+v", list.Prompts)
	}
	call(t, srv, "GET", "/v1/prompts?ws=nope", nil, 200, &list)
	if len(list.Prompts) != 0 {
		t.Errorf("?ws=nope: %+v", list.Prompts)
	}

	var queues struct{ Queues []PromptQueueStatus }
	call(t, srv, "GET", "/v1/prompt-queues", nil, 200, &queues)
	if len(queues.Queues) != 1 || queues.Queues[0].State != "queued" {
		t.Errorf("queues: %+v", queues.Queues)
	}

	var wss struct{ Workstreams []WorkstreamSummary }
	call(t, srv, "GET", "/v1/workstreams", nil, 200, &wss)
	if len(wss.Workstreams) != 1 || wss.Workstreams[0].Prompts != 2 {
		t.Errorf("workstreams: %+v", wss.Workstreams)
	}

	path := "/v1/prompts/" + ws + "/"
	call(t, srv, "POST", path+yes, map[string]any{"string": "yes"}, 400, nil)
	call(t, srv, "POST", path+yes, map[string]any{"boolean": true, "string": "x"}, 400, nil)
	call(t, srv, "POST", path+"nope", map[string]any{"boolean": true}, 404, nil)
	call(t, srv, "POST", "/v1/prompts/nope/"+yes, map[string]any{"boolean": true}, 404, nil)
	var answered struct{ Prompt PromptRecord }
	call(t, srv, "POST", path+yes, map[string]any{"boolean": true}, 200, &answered)
	if answered.Prompt.Resolution != "answered" || answered.Prompt.Answer != "yes" || answered.Prompt.AnsweredBy != "you" {
		t.Errorf("answered: %+v", answered.Prompt)
	}
	call(t, srv, "POST", path+yes, map[string]any{"boolean": false}, 409, nil)
	call(t, srv, "POST", path+pick, map[string]any{"choice": map[string]string{"id": "b", "notes": "because"}}, 200, &answered)
	if answered.Prompt.Answer != "B (notes: because)" {
		t.Errorf("choice: %+v", answered.Prompt)
	}
	if a, _ := e.answerOf(ws, pick); a.Choice == nil || a.Choice.ID != "b" || a.Choice.Notes != "because" {
		t.Errorf("engine got %+v", a)
	}

	call(t, srv, "GET", "/v1/prompts?resolved=1&ws="+ws, nil, 200, &list)
	if len(list.Prompts) != 2 || list.Prompts[0].ID != pick {
		t.Errorf("resolved: %+v", list.Prompts)
	}
	var d wsDetail
	call(t, srv, "GET", "/v1/workstreams/"+ws, nil, 200, &d)
	added, removed := 0, 0
	for _, f := range d.Log {
		switch f.Type {
		case "prompt.added":
			added++
		case "prompt.removed":
			removed++
		}
	}
	if added != 2 || removed != 2 {
		t.Errorf("log: %d added, %d removed", added, removed)
	}
}
