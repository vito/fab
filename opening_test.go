package fab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func openPath(id string) string { return "/v1/questions/" + url.PathEscape(id) + "/open" }

// readyToOpen has ws ask to open its draft on someone else's project.
func (f *watchFixture) readyToOpen(ws, qid string, over map[string]any) (string, Question) {
	f.Helper()
	p := map[string]any{"repo": "forge.test/~team/deep/repo", "headRepo": "forge.test/~tester/repo", "branch": "b", "base": "trunk", "head": "h1",
		"title": "Go deep", "body": "Prose", "draft": true, "state": "OPEN", "inHouse": true, "draftKey": "KEY", "ownership": "owned"}
	for k, v := range over {
		p[k] = v
	}
	f.do(ws, played{Set: map[string]any{"prs": []any{map[string]any{"number": 1, "state": "MERGED", "title": "Before"}, p}},
		Ask: &QuestionSpec{ID: qid, Kind: "opening", Text: "Ready to open on ~team/deep/repo\n\nReview passed.", Options: []string{}, Design: true}})
	return ws + ":" + qid, f.asked(ws, qid)
}

// asked is the open question as Needs you shows it.
func (f *watchFixture) asked(ws, qid string) Question {
	f.Helper()
	var out struct{ Needs []Need }
	call(f.T, f.srv, "GET", "/v1/needs", nil, 200, &out)
	for _, nd := range out.Needs {
		if nd.ID == ws+":"+qid {
			return *nd.Question
		}
	}
	f.Fatalf("%s:%s isn't asked", ws, qid)
	return Question{}
}

func asShown(q Question, note string) openingInput {
	return openingInput{Instance: q.Instance, Revision: q.Opening.Revision, Note: note, Title: q.Opening.Title, Body: q.Opening.Body}
}

func (f *watchFixture) lastAnswer(ws string) map[string]any {
	f.Helper()
	var raw string
	if err := f.r.Store.db.QueryRow(`SELECT body FROM events WHERE ws=? AND kind='answered' ORDER BY seq DESC LIMIT 1`, ws).Scan(&raw); err != nil {
		f.Fatal(err)
	}
	var out map[string]any
	json.Unmarshal([]byte(raw), &out)
	return out
}

func TestOpenPull(t *testing.T) {
	f := newWatchFixture(t, func(*playedTurn) string { return "ok" })
	f.start("a/x")
	id, q := f.readyToOpen("a/x", "Q-1", nil)
	if d := q.Opening; d == nil || d.Name != "~team/deep/repo" || d.Title != "Go deep" || d.Body != "Prose" || d.Note != "" || d.Head != "h1" || d.Base != "trunk" {
		t.Fatalf("%+v", d)
	}
	var page struct{ Questions []Question }
	call(t, f.srv, "GET", wsURL("a/x"), nil, 200, &page)
	if o := page.Questions[0].Opening; o == nil || *o != *q.Opening {
		t.Errorf("the workstream's page shows %+v", o)
	}

	// Nothing but the form, and no text he didn't see.
	call(t, f.srv, "POST", "/v1/questions/"+url.PathEscape(id)+"/answer", map[string]string{"answer": "Open pull request"}, 403, nil)
	stale := asShown(q, "Hello")
	stale.Revision = "x"
	call(t, f.srv, "POST", openPath(id), stale, 409, nil)
	stale = asShown(q, "Hello")
	stale.Instance++
	call(t, f.srv, "POST", openPath(id), stale, 409, nil)
	untitled := asShown(q, "Hello")
	untitled.Title = " "
	call(t, f.srv, "POST", openPath(id), untitled, 400, nil)
	call(t, f.srv, "POST", openPath("a/x:Q-9"), asShown(q, ""), 404, nil)

	// The draft changes under the form.
	for what, over := range map[string]map[string]any{
		"title": {"title": "Go deeper"}, "body": {"body": "More prose"}, "head": {"head": "h2"}, "base": {"base": "main"}, "note": {"ownerNote": "Before"}, "fork": {"headRepo": "forge.test/~other/repo"},
	} {
		p := map[string]any{"repo": "forge.test/~team/deep/repo", "headRepo": "forge.test/~tester/repo", "base": "trunk", "head": "h1", "title": "Go deep", "body": "Prose", "state": "OPEN", "draftKey": "KEY"}
		for k, v := range over {
			p[k] = v
		}
		f.do("a/x", played{Set: map[string]any{"prs": []any{p}}})
		call(t, f.srv, "POST", openPath(id), asShown(q, "Hello"), 409, nil)
		if now := f.asked("a/x", "Q-1"); now.Opening == nil || now.Opening.Revision == q.Opening.Revision {
			t.Errorf("a new %s goes unnoticed", what)
		}
	}
	if len(f.told("a/x")) != 0 {
		t.Fatal("something opened:", f.told("a/x"))
	}

	// His steer goes first, or it would take the text with it.
	id, q = f.readyToOpen("a/x", "Q-2", nil)
	if _, err := f.r.Store.AppendEvent(context.Background(), "a/x", map[string]any{"kind": "steer", "text": "not yet"}); err != nil {
		t.Fatal(err)
	}
	call(t, f.srv, "POST", openPath(id), asShown(q, "Hello"), 409, nil)
	f.r.Kick("a/x")
	f.settled("a/x")

	id, q = f.readyToOpen("a/x", "Q-3", map[string]any{"ownerNote": "Hello from before"})
	if q.Opening.Note != "Hello from before" {
		t.Errorf("%+v", q.Opening)
	}
	in := asShown(q, "\r\n\n  Hello!\r\n\r\n- Sam \n\n")
	in.Title, in.Body = " Go deepest ", "Prose\r\nand more"
	call(t, f.srv, "POST", openPath(id), in, 200, nil)
	got := f.lastAnswer("a/x")
	if o, _ := got["opening"].(map[string]any); got["answer"] != "Open pull request" || o["note"] != "  Hello!\n\n- Sam " || o["title"] != "Go deepest" || o["body"] != "Prose\nand more" {
		t.Errorf("%v", got)
	}
	call(t, f.srv, "POST", openPath(id), in, 409, nil)
	f.settled("a/x")

	id, q = f.readyToOpen("a/x", "Q-4", nil)
	call(t, f.srv, "POST", openPath(id), asShown(q, " \n "), 200, nil)
	got = f.lastAnswer("a/x")
	if o, _ := got["opening"].(map[string]any); got["answer"] != "Open without a note" || o["note"] != "" {
		t.Errorf("%v", got)
	}
}

// Whatever a chief or builder was asked, and whether Keep going is on.
func TestOnlyTheOwnerOpens(t *testing.T) {
	for _, on := range []bool{false, true} {
		var turn *playedTurn
		f := newWatchFixture(t, func(p *playedTurn) string {
			p.watch("a/x", "see it through")
			turn = p
			return "ok"
		})
		f.start("a/x")
		id := f.say("", "see it through")
		f.ended(id, 1)
		n := 1
		if on {
			f.keepGoing(id, true)
			n++
			f.ended(id, n)
		}
		f.do("a/x", played{To: []string{"gate", "deliver"}})
		question, q := f.readyToOpen("a/x", "Q-1", nil)
		n++
		has(t, "event", f.ended(id, n).Input, "Deliver · waiting for the owner to open the pull request", "Ready to open on ~team/deep/repo", "The owner opens it in fab's UI")
		if s := f.row(id).Sidebar; !strings.Contains(strings.Join(lines(s), "\n"), "a/x ready to open") {
			t.Errorf("%q", lines(s))
		}
		answer := "/v1/questions/" + url.PathEscape(question) + "/answer"
		f.chief.play = func(p *playedTurn) string { turn = p; return "" }
		f.say(id, "open it")
		n++
		eventually(t, "the turn to begin", func() bool { return turn.n == n && f.thread(id).latest().Handle != "" })
		for _, reason := range []string{"", "it is ready"} {
			for path, body := range map[string]any{openPath(question): asShown(q, "Hi"), answer: map[string]string{"answer": "Open pull request"}} {
				if status, out := turn.post(path, body, reason); status != 403 || !strings.Contains(out, "only the owner") {
					t.Errorf("Keep going %v, %s, %q: %d %s", on, path, reason, status, out)
				}
			}
		}
		for _, h := range []string{"X-Fab-Persistent", "X-Fab-Client", "X-Fab-Writer"} {
			raw, _ := json.Marshal(asShown(q, "Hi"))
			req, _ := http.NewRequest("POST", f.srv.URL+openPath(question), strings.NewReader(string(raw)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(h, "1")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 403 {
				t.Errorf("%s: %d", h, resp.StatusCode)
			}
		}
		if len(f.told("a/x")) != 0 {
			t.Error("something opened:", f.told("a/x"))
		}
		call(t, f.srv, "POST", openPath(question), asShown(q, "Hi"), 200, nil)
	}
}
