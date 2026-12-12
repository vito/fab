package fab

import (
	"net/http/httptest"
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

func TestAPIPrompts(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	r, _, _, ws := startPromptRunner(t, e, st, "api prompts")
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
