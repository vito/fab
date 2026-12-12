package fab

import (
	"net/http/httptest"
	"testing"
)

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
