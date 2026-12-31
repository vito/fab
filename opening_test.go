package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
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
	return openingInput{Instance: q.Instance, Revision: q.Opening.Revision, Automatic: q.Opening.Automatic,
		openingText: openingText{Note: note, Title: q.Opening.Title, Body: q.Opening.Body}}
}

// opensUnasked checks where Settings says that fab opens without asking.
func (f *watchFixture) opensUnasked(want ...automaticRepo) {
	f.Helper()
	var out struct{ AutomaticOpening []automaticRepo }
	call(f.T, f.srv, "GET", "/v1/settings", nil, 200, &out)
	if out.AutomaticOpening == nil || !slices.Equal(out.AutomaticOpening, want) {
		f.Errorf("%+v, want %+v", out.AutomaticOpening, want)
	}
}

// askAgain is Ask again in Settings, or with header someone else's try at it.
func (f *watchFixture) askAgain(repo, header string, want int) {
	f.Helper()
	raw, _ := json.Marshal(map[string]string{"repo": repo})
	req, _ := http.NewRequest("DELETE", f.srv.URL+"/v1/settings/automatic-opening", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if header != "" {
		req.Header.Set(header, "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != want {
		f.Errorf("%s: %d", header, resp.StatusCode)
	}
}

// refuses submits a form whose step is then refused.
func (f *watchFixture) refuses(ws, id string, in openingInput) {
	f.Helper()
	call(f.T, f.srv, "POST", openPath(id), in, 200, nil)
	eventually(f.T, "the refusal", func() bool {
		evs, err := f.r.Store.PendingEvents(context.Background(), ws)
		w, _, _ := f.r.Store.Workstream(context.Background(), ws)
		return err == nil && len(evs) == 0 && w.Error == stepFailed+"no engine"
	})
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

// The step that should have put his text in the draft was refused. Whoever
// opens the form next, in whatever browser, finds it there.
func TestOpeningRefused(t *testing.T) {
	f := newWatchFixture(t, func(*playedTurn) string { return "ok" })
	f.start("a/x")
	id, q := f.readyToOpen("a/x", "Q-1", nil)
	f.do("a/x", played{Set: map[string]any{"refuse": "no engine"}})
	drafts := func() []trackedPull {
		t.Helper()
		_, state, err := f.r.Store.Workstream(context.Background(), "a/x")
		var s struct{ PRs []trackedPull }
		if err == nil {
			err = json.Unmarshal(state, &s)
		}
		if err != nil || len(s.PRs) != 2 || s.PRs[0].Title != "Before" || s.PRs[0].OwnerNote != "" {
			t.Fatalf("%v: %s", err, state)
		}
		return s.PRs
	}
	f.refuses("a/x", id, asShown(q, "Hi!"))
	q = f.asked("a/x", "Q-1")
	if d := q.Opening; d.Note != "Hi!" || d.Title != "Go deep" || d.Body != "Prose" || drafts()[1].OwnerEdited {
		t.Errorf("%+v", d)
	}
	in := asShown(q, "Hello!\n\n- \"Sam\"")
	in.Title, in.Body = "Go my way", "My prose\nand more"
	f.refuses("a/x", id, in)
	same := func(d *openingDraft) {
		t.Helper()
		if d.Note != in.Note || d.Title != in.Title || d.Body != in.Body || !drafts()[1].OwnerEdited {
			t.Errorf("%+v", d)
		}
	}
	same(f.asked("a/x", "Q-1").Opening)

	// He steers instead, and fab asks again after another review.
	raw, _ := json.Marshal(played{To: []string{"gate"}, Set: map[string]any{"refuse": ""}})
	call(t, f.srv, "POST", wsURL("a/x")+"/steer", map[string]string{"text": string(raw)}, 202, nil)
	f.cleared("a/x")
	f.do("a/x", played{To: []string{"deliver"}, Ask: &QuestionSpec{ID: "Q-2", Kind: "opening", Text: "Ready to open", Options: []string{}, Design: true}})
	same(f.asked("a/x", "Q-2").Opening)
}

// Another workstream on the open pull request protects his words as well.
func TestSeededPullIsGuarded(t *testing.T) {
	withForge(t, testForgeRefs{})
	_, r := apiServer(t)
	r.Forges = []Forge{testForgeHost{}}
	seed := func(id string) trackedPull {
		t.Helper()
		w := Workstream{ID: id, Title: "Deep", PRs: []string{testRepo + "#7"}}
		if err := r.resolveSeedPRs(t.Context(), &w); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.Store.CreateWorkstream(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		_, raw, err := r.Store.Workstream(t.Context(), id)
		var st struct{ PRs []trackedPull }
		if err == nil {
			err = json.Unmarshal(raw, &st)
		}
		if err != nil || len(st.PRs) != 1 {
			t.Fatalf("%v: %s", err, raw)
		}
		return st.PRs[0]
	}
	record := func(id, repo string, number int, guard pullGuard) {
		t.Helper()
		state, _ := json.Marshal(map[string]any{"prs": []trackedPull{{Repo: repo, Number: &number, DraftKey: "KEY", pullGuard: guard}}})
		if _, err := r.Store.db.Exec(`INSERT INTO workstreams(id,title,phase,state,created_at,updated_at) VALUES(?,?,'done',?,?,?)`, id, id, string(state), now(), now()); err != nil {
			t.Fatal(err)
		}
	}
	record("b/number", testRepo, 8, pullGuard{OwnerNote: "Another number"})
	record("b/repo", "forge.test/~team/other", 7, pullGuard{OwnerNote: "Another project"})
	if p := seed("a/plain"); p.pullGuard != (pullGuard{}) {
		t.Errorf("%+v", p.pullGuard)
	}
	his := pullGuard{OwnerNote: "Hello!", Written: "xxh3:1", OwnerEdited: true}
	record("b/his", strings.Replace(testRepo, "~team", "~Team", 1), 7, his)
	if p := seed("a/second"); p.pullGuard != his || p.DraftKey != "" {
		t.Errorf("%+v", p)
	}
}

// Only the form's checkbox lets later ones open unasked, for that repository,
// until he turns it off in Settings.
func TestAutomaticOpening(t *testing.T) {
	f := newWatchFixture(t, func(*playedTurn) string { return "ok" })
	f.start("a/x")
	// What the factory is told as it takes a step.
	told := func(want string) {
		t.Helper()
		f.do("a/x", played{})
		_, st, err := f.r.Store.Workstream(context.Background(), "a/x")
		var s struct{ Automatic json.RawMessage }
		if json.Unmarshal(st, &s); err != nil || string(s.Automatic) != want {
			t.Errorf("told %s, want %s (%v)", s.Automatic, want, err)
		}
	}
	open := func(qid, repo, repoID string, automatic bool) {
		t.Helper()
		f.do("a/x", played{Set: map[string]any{"repoId": repoID}})
		id, q := f.readyToOpen("a/x", qid, map[string]any{"repo": repo})
		if q.Opening.Automatic {
			t.Error(qid, "shows it on, and it isn't for that repository")
		}
		in := asShown(q, "Hello")
		in.Automatic, in.Revision = automatic, "stale"
		call(t, f.srv, "POST", openPath(id), in, 409, nil)
		in.Revision = q.Opening.Revision
		call(t, f.srv, "POST", openPath(id), in, 200, nil)
		f.settled("a/x")
	}
	f.do("a/x", played{To: []string{"gate", "deliver"}})
	deep, other := "forge.test/~team/deep/repo", "forge.test/~team/other/repo"
	open("Q-1", deep, "did:one", false)
	f.opensUnasked()
	told("null")
	open("Q-2", deep, "did:one", true)
	f.opensUnasked(automaticRepo{deep, "did:one"})
	told(`[{"repo":"` + deep + `","id":"did:one"}]`)
	// Another project took the name, and he chose again. One without IDs.
	open("Q-3", deep, "did:two", true)
	open("Q-4", other, "", true)
	f.opensUnasked(automaticRepo{deep, "did:two"}, automaticRepo{other, ""})

	for _, h := range []string{"X-Fab-Persistent", "X-Fab-Client", "X-Fab-Writer"} {
		f.askAgain(deep, h, 403)
	}
	f.askAgain(strings.ToUpper(deep), "", 200)
	f.opensUnasked(automaticRepo{other, ""})
	f.askAgain(other, "", 200)
	f.opensUnasked()
	told("null")
}

// The form's box shows the setting as it is, and a submit saves what it showed.
func TestAutomaticOpeningIsShown(t *testing.T) {
	f := newWatchFixture(t, func(*playedTurn) string { return "ok" })
	deep := automaticRepo{Repo: "forge.test/~team/deep/repo"}
	f.start("a/x")
	f.start("b/y")
	ida, a := f.readyToOpen("a/x", "Q-1", nil)
	idb, b := f.readyToOpen("b/y", "Q-1", map[string]any{"repo": "forge.test/~Team/deep/repo"})
	if a.Opening.Automatic || b.Opening.Automatic {
		t.Error("on before he chose it")
	}
	submit := func(q Question, automatic bool) {
		t.Helper()
		in := asShown(q, "Hi!")
		in.Automatic = automatic
		f.refuses("a/x", ida, in)
	}
	turnedAway := func(q Question, why error) {
		t.Helper()
		var said struct{ Error string }
		call(t, f.srv, "POST", openPath(idb), asShown(q, "Hello"), 409, &said)
		if said.Error != why.Error() {
			t.Errorf("%q", said.Error)
		}
	}

	// Ticked, but the step is refused. The form that comes back has it on.
	f.do("a/x", played{Set: map[string]any{"refuse": "no engine"}})
	submit(a, true)
	f.opensUnasked(deep)
	if a = f.asked("a/x", "Q-1"); !a.Opening.Automatic || a.Opening.Note != "Hi!" {
		t.Errorf("%+v", a.Opening)
	}
	// Another one loaded before that showed it off, and doesn't turn it off.
	turnedAway(b, errOpeningSetting)
	f.opensUnasked(deep)
	if b = f.asked("b/y", "Q-1"); !b.Opening.Automatic {
		t.Error("the second form doesn't show it")
	}

	// Unticked, it is off.
	submit(a, false)
	f.opensUnasked()
	if a = f.asked("a/x", "Q-1"); a.Opening.Automatic {
		t.Error("unticked, and still shown")
	}

	// Turned off in Settings, it isn't turned on by a form from before.
	submit(a, true)
	b = f.asked("b/y", "Q-1")
	f.askAgain(deep.Repo, "", 200)
	turnedAway(b, errOpeningSetting)
	f.opensUnasked()
	if b = f.asked("b/y", "Q-1"); b.Opening.Automatic {
		t.Error("the second form still shows it")
	}

	// If the draft changed, that is what he has to look at.
	f.do("b/y", played{Set: map[string]any{"prs": []any{map[string]any{"repo": deep.Repo, "head": "h2", "title": "Go deep", "state": "OPEN", "draftKey": "KEY"}}}})
	turnedAway(b, errOpeningChanged)
	if len(f.told("b/y")) != 0 {
		t.Error("something opened:", f.told("b/y"))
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
		always := asShown(q, "Hi")
		always.Automatic = true
		f.chief.play = func(p *playedTurn) string { turn = p; return "" }
		f.say(id, "open it")
		n++
		eventually(t, "the turn to begin", func() bool { return turn.n == n && f.thread(id).latest().Handle != "" })
		for _, reason := range []string{"", "it is ready"} {
			for path, body := range map[string]any{openPath(question): always, answer: map[string]string{"answer": "Open pull request"}} {
				if status, out := turn.post(path, body, reason); status != 403 || !strings.Contains(out, "only the owner") {
					t.Errorf("Keep going %v, %s, %q: %d %s", on, path, reason, status, out)
				}
			}
		}
		for _, h := range []string{"X-Fab-Persistent", "X-Fab-Client", "X-Fab-Writer"} {
			raw, _ := json.Marshal(always)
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
		if repos, err := automaticRepos(context.Background(), f.r.Store.db); err != nil || len(repos) > 0 {
			t.Errorf("turned on for %v (%v)", repos, err)
		}
		call(t, f.srv, "POST", openPath(question), asShown(q, "Hi"), 200, nil)
	}
}
