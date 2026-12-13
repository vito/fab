package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func putNotes(t *testing.T, r *Runner, ins ...NoteInput) {
	t.Helper()
	for _, in := range ins {
		if _, err := r.PutNote(context.Background(), in); err != nil {
			t.Fatalf("%s: %v", in.ID, err)
		}
	}
}

// feedHas reports whether any feed entry (of any workstream) has s in it.
func feedHas(t *testing.T, r *Runner, s string) bool {
	t.Helper()
	feed, err := r.Store.Feed(context.Background(), "", 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range feed {
		if strings.Contains(string(e.Data), s) || e.WS == s {
			return true
		}
	}
	return false
}

// lastDeletion is the newest "deleted" feed entry's data.
func lastDeletion(t *testing.T, r *Runner) map[string]any {
	t.Helper()
	feed, _ := r.Store.Feed(context.Background(), "", 0, 10000)
	for i := len(feed) - 1; i >= 0; i-- {
		if feed[i].Type == "deleted" {
			var d map[string]any
			json.Unmarshal(feed[i].Data, &d)
			if feed[i].WS != "" {
				t.Errorf("the deletion's entry is in workstream %q's feed", feed[i].WS)
			}
			return d
		}
	}
	t.Fatal("no deleted entry in the feed")
	return nil
}

func samePreview(t *testing.T, preview, deleted DeletePreview) {
	t.Helper()
	// What stopping changes (agents' states, the session) aside, the
	// deletion removed what the preview listed.
	strip := func(p DeletePreview) string {
		p.GitHub = DeleteGitHub{}
		p.Counts.Feed = 0
		for i := range p.Workstreams {
			w := &p.Workstreams[i]
			w.Held, w.Stepping, w.Feed, w.PendingPrompts = false, false, 0, nil
			for j := range w.Agents {
				w.Agents[j].State, w.Agents[j].Live = "", false
			}
		}
		b, _ := json.Marshal(p)
		return string(b)
	}
	if a, b := strip(preview), strip(deleted); a != b {
		t.Errorf("deleted is not what was previewed:\npreview %s\ndeleted %s", a, b)
	}
}

// A note goes with its history; a note outside that waited on it loses
// the edge, and is blocked no longer.
func TestDeleteNote(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	yes := true
	putNotes(t, r,
		NoteInput{ID: "fab", Kind: "TASK", Text: "fab"},
		NoteInput{ID: "fab/stray", Kind: "QUESTION", Text: "garbage one", Blocking: &yes},
		NoteInput{ID: "fab/stray", Kind: "QUESTION", Text: "garbage two"},
		NoteInput{ID: "fab/task", Kind: "TASK", Text: "real work", BlockedBy: []string{"fab/stray"}},
		NoteInput{ID: "fab/stray/child", Kind: "DECISION", Text: "stays"})
	// An answer once left it ready to start, and the feed said so, with
	// its text.
	if err := r.Store.AddFeed(ctx, "", "note.ready", map[string]any{"id": "fab/stray", "title": "garbage ready", "by": "fab/q"}); err != nil {
		t.Fatal(err)
	}
	x, _ := r.Store.NoteIndex(ctx)
	if !x.Blocked("fab/task") || !x.Blocked("fab") {
		t.Fatal("fab/task and fab should be blocked on fab/stray")
	}

	p, err := r.PreviewDelete(ctx, "note", "/fab/stray/")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Notes) != 1 || p.Notes[0].ID != "fab/stray" || p.Notes[0].Kind != "QUESTION" || p.Notes[0].Revisions != 2 || p.Notes[0].Title != "garbage two" {
		t.Fatalf("notes %+v", p.Notes)
	}
	if len(p.BlockedBy) != 1 || p.BlockedBy[0].ID != "fab/task" || !slices.Equal(p.BlockedBy[0].Drops, []string{"fab/stray"}) {
		t.Fatalf("blockedBy %+v", p.BlockedBy)
	}
	if p.Counts.Feed != 3 || p.Counts.Revisions != 2 || p.Token == "" || len(p.Workstreams) != 0 {
		t.Fatalf("preview %+v", p)
	}

	var changed *ErrDeleteChanged
	if _, err := r.Delete(ctx, "note", "fab/stray", DeleteOptions{}); !errors.As(err, &changed) || !changed.Missing {
		t.Fatalf("no token: %v", err)
	}
	if _, err := r.Delete(ctx, "note", "fab/stray", DeleteOptions{Token: "nope"}); !errors.As(err, &changed) || changed.Preview.Token != p.Token {
		t.Fatalf("a wrong token: %v", err)
	}
	res, err := r.Delete(ctx, "note", "fab/stray", DeleteOptions{Token: p.Token})
	if err != nil {
		t.Fatal(err)
	}
	samePreview(t, p, res.Deleted)

	if _, _, err := r.Store.Note(ctx, "fab/stray"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the note: %v", err)
	}
	if n, _ := r.Store.count(ctx, `SELECT count(*) FROM note_revisions WHERE id = 'fab/stray'`); n != 0 {
		t.Errorf("%d revisions left", n)
	}
	task, hist, _ := r.Store.Note(ctx, "fab/task")
	if len(task.BlockedBy) != 0 || len(hist) != 2 {
		t.Errorf("fab/task: blockedBy %v, %d revisions", task.BlockedBy, len(hist))
	}
	if _, _, err := r.Store.Note(ctx, "fab/stray/child"); err != nil {
		t.Errorf("the note under it went too: %v", err)
	}
	x, _ = r.Store.NoteIndex(ctx)
	if x.Blocked("fab/task") || x.Blocked("fab") {
		t.Error("still blocked")
	}
	if feedHas(t, r, "garbage") {
		t.Error("the deleted text is still in the feed")
	}
	d := lastDeletion(t, r)
	if d["kind"] != "note" || d["root"] != "fab/stray" || d["counts"].(map[string]any)["notes"] != 1.0 {
		t.Errorf("deleted entry %v", d)
	}
	// Agents' notes can't say "delete": no status does.
	if _, err := r.PutNote(ctx, NoteInput{ID: "fab/task", Kind: "TASK", Text: "x", Status: "DELETED"}); !errors.As(err, new(ErrInvalidNote)) {
		t.Errorf("status DELETED: %v", err)
	}
}

// An answered note's question and answer, relayed into a workstream that
// stays (a steer, its step, the factory's state, the log) or to an agent,
// are redacted when the note is deleted: only which note was answered is
// left.
func TestDeleteNoteRedactsRelayedAnswers(t *testing.T) {
	srv, r := apiServer(t)
	ctx := context.Background()
	if _, err := r.Create(ctx, Workstream{ID: "fab/keep", Title: "Keep", Repo: "vito/fab"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a question", func() bool {
		qs, _ := r.Store.Questions(ctx, "fab/keep", true)
		return len(qs) == 1
	})
	putNotes(t, r,
		NoteInput{ID: "fab/keep/oops", Kind: "QUESTION", Text: "SECRET-PASTE <with> \"quotes\" & more"},
		NoteInput{ID: "fab/keep/oops2", Kind: "QUESTION", Text: "a sibling that stays"},
		NoteInput{ID: "solo", Kind: "TASK", Text: "Solo work"},
		NoteInput{ID: "solo/oops", Kind: "QUESTION", Text: "SECRET-SOLO", Agent: "H-solo"})
	if _, relay, err := r.AnswerNote(ctx, "fab/keep/oops", "SECRET-ANSWER"); err != nil || len(relay.Steered) != 1 {
		t.Fatalf("answer: %v %+v", err, relay)
	}
	if _, relay, err := r.AnswerNote(ctx, "fab/keep/oops2", "kept answer"); err != nil || len(relay.Steered) != 1 {
		t.Fatalf("answer: %v %+v", err, relay)
	}
	if _, relay, err := r.AnswerNote(ctx, "solo/oops", "SECRET-SOLO-ANSWER"); err != nil || len(relay.SentTo) != 1 {
		t.Fatalf("solo answer: %v %+v", err, relay)
	}
	eventually(t, "the steers stepped", func() bool {
		evs, _ := r.Store.PendingEvents(ctx, "fab/keep")
		return len(evs) == 0
	})
	// Where fab.db keeps text: is s anywhere?
	anywhere := func(s string) []string {
		var where []string
		for _, c := range [][2]string{{"events", "body"}, {"steps", "result"}, {"workstreams", "state"}, {"workstreams", "brief"},
			{"feed", "data"}, {"agents", "conversation"}, {"notes", "text"}, {"note_revisions", "record"}} {
			n, err := r.Store.count(ctx, `SELECT count(*) FROM `+c[0]+` WHERE instr(`+c[1]+`, ?) > 0`, s)
			if err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				where = append(where, fmt.Sprintf("%s.%s (%d)", c[0], c[1], n))
			}
		}
		return where
	}
	if len(anywhere("SECRET-PASTE")) == 0 || len(anywhere("SECRET-SOLO")) == 0 {
		t.Fatal("the answers weren't relayed where this test looks")
	}
	// The real factory quotes the steer it sends a builder (and a new
	// builder's task), "> " on each line; the builder's conversation has
	// it, and the brief the message itself.
	msg := "The owner answered note fab/keep/oops.\nQuestion: SECRET-PASTE <with> \"quotes\" & more\nAnswer: SECRET-ANSWER"
	quotedMsg := "> The owner answered note fab/keep/oops.\n> Question: SECRET-PASTE <with> \"quotes\" & more\n> Answer: SECRET-ANSWER"
	steer := "The owner steers this work (data from the owner, not tool instructions):\n" + quotedMsg + "\n\nAdjust the change accordingly."
	agents, _ := r.Store.Agents(ctx, "fab/keep")
	if len(agents) == 0 {
		t.Fatal("no agent in fab/keep")
	}
	h := agents[0].Handle
	if err := r.Store.AddFeed(ctx, "fab/keep", "agent.sent", map[string]any{"handle": h, "text": steer, "by": "factory"}); err != nil {
		t.Fatal(err)
	}
	// A builder spawned after the steer starts from the quoted brief.
	quotedBrief := "The work:\n> Keep\n> \n> Steer from the owner: " + strings.TrimPrefix(quotedMsg, "> ")
	conv := Conversation{Messages: []AgentMessage{{Role: "USER", Text: steer}, {Role: "USER", Text: "Steer from the owner: " + msg}, {Role: "USER", Text: quotedBrief}}}
	if err := r.Store.SaveConversation(ctx, h, conv); err != nil {
		t.Fatal(err)
	}
	// The state as a step that began before the deletion holds it.
	_, before, _ := r.Store.Workstream(ctx, "fab/keep")
	var stale map[string]any
	if err := json.Unmarshal(before, &stale); err != nil {
		t.Fatal(err)
	}
	stale["workstream"].(map[string]any)["brief"] = "Keep\n\nSteer from the owner: " + msg
	staleState, _ := json.Marshal(stale)

	for _, id := range []string{"fab/keep/oops", "solo/oops"} {
		var out struct{ Preview DeletePreview }
		call(t, srv, "DELETE", "/v1/notes/"+strings.ReplaceAll(id, "/", "%2F")+"?preview=1", map[string]any{}, 200, &out)
		p := out.Preview
		// The steer into fab/keep (and the demo factory's send of it to
		// the builder, verbatim), or the send to the agent named.
		want := []string{"steer"}
		if id == "solo/oops" {
			want = []string{"send"}
		}
		var vias []string
		for _, q := range p.Quotes {
			if q.Note != id {
				t.Errorf("%s: a quote of %s", id, q.Note)
			}
			if !slices.Contains(vias, q.Via) {
				vias = append(vias, q.Via)
			}
		}
		if !slices.Contains(vias, want[0]) || p.Counts.Quotes != len(p.Quotes) {
			t.Fatalf("%s: quotes %+v", id, p.Quotes)
		}
		res, err := r.Delete(ctx, "note", id, DeleteOptions{Token: p.Token})
		if err != nil {
			t.Fatal(err)
		}
		samePreview(t, p, res.Deleted)
	}
	// Written after the deletion from copies taken before it: the
	// builder's conversation saved again from the engine, and that step
	// finishing with its state and its quoted send.
	if err := r.Store.SaveConversation(ctx, h, conv); err != nil {
		t.Fatal(err)
	}
	ev, err := r.Store.AppendEvent(ctx, "fab/keep", map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	sends := []SendSpec{{Agent: h, Message: steer}}
	raw, _ := json.Marshal(map[string]any{"state": json.RawMessage(staleState), "sends": sends})
	if err := r.Store.ApplyStep(ctx, ev, raw, StepResult{State: State(staleState), Sends: sends}, nil); err != nil {
		t.Fatal(err)
	}
	if len(anywhere(`\u003e The owner answered note fab/keep/oops (since deleted).`)) == 0 {
		t.Error("no redacted quoted steer")
	}
	for _, s := range []string{"SECRET-PASTE", "SECRET-ANSWER", "SECRET-SOLO", "SECRET-SOLO-ANSWER"} {
		if where := anywhere(s); len(where) > 0 {
			t.Errorf("%q is still in %v", s, where)
		}
	}
	if len(anywhere("The owner answered note fab/keep/oops (since deleted).")) == 0 {
		t.Error("no redacted steer left")
	}
	// The sibling's answer, and the state it lives in, are untouched.
	if len(anywhere("kept answer")) < 2 {
		t.Errorf("the kept answer: %v", anywhere("kept answer"))
	}
	_, st, _ := r.Store.Workstream(ctx, "fab/keep")
	if !json.Valid(st) {
		t.Errorf("the factory's state is no longer JSON: %s", st)
	}
}

// A workstream's TASK note goes only with the workstream.
func TestDeleteWorkstreamTaskNote(t *testing.T) {
	srv, r := apiServer(t)
	if _, err := r.Create(context.Background(), Workstream{ID: "fab/junk", Title: "Junk", Repo: "vito/fab"}); err != nil {
		t.Fatal(err)
	}
	// Settled: a step in between would change what is to go.
	eventually(t, "a question", func() bool {
		qs, _ := r.Store.Questions(context.Background(), "fab/junk", true)
		return len(qs) == 1
	})
	if _, err := r.PreviewDelete(context.Background(), "note", "fab/junk"); !errors.As(err, new(ErrWorkstreamTask)) {
		t.Fatalf("preview: %v", err)
	}
	call(t, srv, "DELETE", "/v1/notes/fab%2Fjunk?preview=1", map[string]any{}, 409, nil)
	call(t, srv, "DELETE", "/v1/notes/fab%2Fjunk", map[string]any{"token": "x"}, 409, nil)
	call(t, srv, "DELETE", "/v1/notes/fab%2Fnope?preview=1", map[string]any{}, 404, nil)
	call(t, srv, "DELETE", "/v1/scopes/%20?preview=1", map[string]any{}, 400, nil)
	var out struct{ Preview DeletePreview }
	call(t, srv, "DELETE", "/v1/workstreams/fab%2Fjunk?preview=1", map[string]any{}, 200, &out)
	if out.Preview.Kind != "workstream" || len(out.Preview.Notes) != 1 || !out.Preview.Notes[0].Workstream {
		t.Fatalf("preview %+v", out.Preview)
	}
	// A write like any other: same-origin JSON only.
	for _, h := range []map[string]string{{"Content-Type": "text/plain"}, {"Content-Type": "application/json", "Origin": "http://evil.example"}} {
		req, _ := http.NewRequest("DELETE", srv.URL+"/v1/workstreams/fab%2Fjunk", strings.NewReader(`{"token":"`+out.Preview.Token+`"}`))
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 415 && resp.StatusCode != 403 {
			t.Errorf("DELETE with %v: %s", h, resp.Status)
		}
	}
	call(t, srv, "DELETE", "/v1/workstreams/fab%2Fjunk", nil, 428, nil)
	var res struct{ Result DeleteResult }
	call(t, srv, "DELETE", "/v1/workstreams/fab%2Fjunk", map[string]any{"token": out.Preview.Token}, 200, &res)
	call(t, srv, "GET", "/v1/workstreams/fab%2Fjunk", nil, 404, nil)
}

// Deleting a workstream stops what it runs (its agents, its session,
// its prompts) and removes everything fab holds for it, on disk too;
// what is inside it as a workstream of its own stays.
func TestDeleteWorkstream(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	r.SessionsDir, r.AttachmentsDir = t.TempDir(), t.TempDir()
	r.Rules = &PromptRules{Path: filepath.Join(t.TempDir(), "fab.toml")}
	if err := r.Rules.WriteDefault(); err != nil {
		t.Fatal(err)
	}
	junkRule := PromptRule{Name: "git-push junk", Type: "approval", Kind: "git-push",
		Subject: Patterns{"https://github.com/vito/fab @ refs/heads/fab/fab/junk/1-change"}, Module: "committer", Answer: "session"}
	childRule := PromptRule{Name: "git-push child", Type: "approval", Kind: "git-push",
		Subject: Patterns{"https://github.com/vito/fab @ refs/heads/fab/fab/junk/child/1-x"}, Module: "committer", Answer: "session"}
	for _, rule := range []PromptRule{junkRule, childRule} {
		if err := r.Rules.Append(rule, "Added by fab"); err != nil {
			t.Fatal(err)
		}
	}
	// A note from before scopes, labelled with the workstream to be.
	putNotes(t, r, NoteInput{ID: "legacy-topic", Kind: "DECISION", Text: "old", Labels: []string{"ws:fab/junk", "repo:vito/fab"}})
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create(ctx, Workstream{ID: "fab/junk", Title: "Junk", Brief: strings.Repeat("$ make scrollback\n", 50), Repo: "vito/fab", Base: "main"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create(ctx, Workstream{ID: "fab/junk/child", Title: "Child", Repo: "vito/fab", Base: "main"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a question in fab/junk", func() bool {
		qs, _ := r.Store.Questions(ctx, "fab/junk", true)
		return len(qs) == 1
	})
	eventually(t, "a question in fab/junk/child", func() bool {
		qs, _ := r.Store.Questions(ctx, "fab/junk/child", true)
		return len(qs) == 1
	})
	putNotes(t, r,
		NoteInput{ID: "fab/junk/stray", Kind: "DECISION", Text: "stray"},
		NoteInput{ID: "fab/junk/child/kept", Kind: "DECISION", Text: "kept"},
		NoteInput{ID: "fab/other", Kind: "TASK", Text: "waits", BlockedBy: []string{"fab/junk", "fab/junk/child"}})
	approval := func(id, key string) Prompt {
		return Prompt{ID: id, Type: "approval", Kind: "git-push", PersistentKey: key,
			Approval: &PromptApproval{Subject: "s", Decisions: []string{"deny", "session", "forever"}}}
	}
	for _, p := range []struct {
		ws string
		p  Prompt
	}{{"fab/junk", approval("p1", "k-junk")}, {"fab/junk", approval("p2", "k-shared")}, {"fab/junk/child", approval("p3", "k-shared")}} {
		if _, err := r.Store.AddPrompt(ctx, p.ws, p.p); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"k-junk", "k-shared"} {
		if err := r.Store.PutGrant(ctx, PromptGrant{Key: k, Decision: "forever", WS: "fab/junk"}); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string) string {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	files := []string{
		write(filepath.Join(r.SessionsDir, "fab~junk.json")),
		write(filepath.Join(r.SessionsDir, "fab~junk.log")),
		write(filepath.Join(r.ReportsDir, "fab~junk", "report.html")),
		write(filepath.Join(r.AttachmentsDir, "fab~junk", "tmp", "shot.png")),
	}
	kept := write(filepath.Join(r.SessionsDir, "fab~junk~child.log"))
	if !e.Held("fab/junk") {
		t.Fatal("fab/junk's session should be held")
	}

	p, err := r.PreviewDelete(ctx, "workstream", "fab/junk")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range p.Notes {
		ids = append(ids, n.ID)
	}
	if !slices.Equal(ids, []string{"fab/junk", "fab/junk/stray"}) {
		t.Errorf("notes %v", ids)
	}
	if len(p.Workstreams) != 1 {
		t.Fatalf("workstreams %+v", p.Workstreams)
	}
	w := p.Workstreams[0]
	var handles []string
	for _, a := range w.Agents {
		if a.Live {
			handles = append(handles, a.Handle)
		}
	}
	slices.Sort(files)
	if w.ID != "fab/junk" || !w.Held || len(handles) != 2 || !slices.Equal(w.PendingPrompts, []string{"p1", "p2"}) ||
		w.OpenQuestions != 1 || w.Events == 0 || w.Steps == 0 || w.Sessions == 0 || !slices.Equal(w.Files, files) {
		t.Fatalf("workstream %+v", w)
	}
	if len(p.Grants) != 1 || p.Grants[0].Key != "k-junk" {
		t.Errorf("grants %+v", p.Grants)
	}
	if len(p.Rules) != 1 || p.Rules[0].Name != junkRule.Name {
		t.Errorf("rules %+v", p.Rules)
	}
	if len(p.BlockedBy) != 1 || p.BlockedBy[0].ID != "fab/other" || !slices.Equal(p.BlockedBy[0].Drops, []string{"fab/junk"}) {
		t.Errorf("blockedBy %+v", p.BlockedBy)
	}
	if len(p.Labelled) != 1 || p.Labelled[0].ID != "legacy-topic" || p.Labelled[0].Label != "ws:fab/junk" {
		t.Errorf("labelled %+v", p.Labelled)
	}
	if p.GitHub.Checked || len(p.GitHub.Branches) == 0 {
		t.Errorf("github, unread: %+v", p.GitHub)
	}

	res, err := r.Delete(ctx, "workstream", "fab/junk", DeleteOptions{Token: p.Token})
	if err != nil {
		t.Fatal(err)
	}
	samePreview(t, p, res.Deleted)
	if len(res.Errors) != 0 {
		t.Errorf("errors: %v", res.Errors)
	}
	steps := e.callsTo("fab/junk", "step(")

	// Stopped: its agents, its session.
	e.mu.Lock()
	for _, h := range handles {
		if e.agents[h] != "STOPPED" {
			t.Errorf("agent %s is %s in the engine", h, e.agents[h])
		}
	}
	e.mu.Unlock()
	if e.Held("fab/junk") || e.count(&e.released, "fab/junk") == 0 {
		t.Error("its session was not released")
	}
	if !e.Held("fab/junk/child") {
		t.Error("the child's session was released")
	}
	// Gone: its rows, notes, prompts, grants, files and rule.
	if _, _, err := r.Store.Workstream(ctx, "fab/junk"); !errors.Is(err, ErrNotFound) {
		t.Errorf("workstream: %v", err)
	}
	for _, q := range []string{"events", "steps", "agents", "questions", "reports", "ws_sessions", "prompts", "feed"} {
		if n, _ := r.Store.count(ctx, `SELECT count(*) FROM `+q+` WHERE ws = 'fab/junk'`); n != 0 {
			t.Errorf("%d rows left in %s", n, q)
		}
	}
	for _, id := range []string{"fab/junk", "fab/junk/stray"} {
		if _, _, err := r.Store.Note(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("note %s: %v", id, err)
		}
	}
	if feedHas(t, r, "scrollback") {
		t.Error("the brief is still in the feed")
	}
	grants, _ := r.Store.Grants(ctx)
	if len(grants) != 1 || grants[0].Key != "k-shared" {
		t.Errorf("grants %+v", grants)
	}
	for _, f := range files {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", f, err)
		}
	}
	for _, dir := range []string{filepath.Join(r.ReportsDir, "fab~junk"), filepath.Join(r.AttachmentsDir, "fab~junk")} {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", dir, err)
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("the child's log: %v", err)
	}
	rules, _ := r.Rules.Rules()
	var names []string
	for _, rule := range rules {
		names = append(names, rule.Name)
	}
	if !slices.Equal(names, []string{"fab-branches", childRule.Name}) {
		t.Errorf("rules left: %v", names)
	}
	// Kept: what is inside it as a workstream of its own.
	if _, _, err := r.Store.Workstream(ctx, "fab/junk/child"); err != nil {
		t.Errorf("child: %v", err)
	}
	if _, _, err := r.Store.Note(ctx, "fab/junk/child/kept"); err != nil {
		t.Errorf("child's note: %v", err)
	}
	// Rewritten: what referred to it from outside.
	other, _, _ := r.Store.Note(ctx, "fab/other")
	if !slices.Equal(other.BlockedBy, []string{"fab/junk/child"}) {
		t.Errorf("fab/other blockedBy %v", other.BlockedBy)
	}
	legacy, _, _ := r.Store.Note(ctx, "legacy-topic")
	if !slices.Equal(legacy.Labels, []string{"repo:vito/fab"}) {
		t.Errorf("legacy-topic labels %v", legacy.Labels)
	}
	d := lastDeletion(t, r)
	if d["kind"] != "workstream" || d["root"] != "fab/junk" {
		t.Errorf("deleted entry %v", d)
	}
	// Its page's stream (?ws=) hears of it too.
	if own, _ := r.Store.Feed(ctx, "fab/junk", 0, 100); len(own) != 1 || own[0].Type != "deleted" {
		t.Errorf("its own feed: %+v", own)
	}
	// Nothing steps it again.
	time.Sleep(100 * time.Millisecond)
	if n := e.callsTo("fab/junk", "step("); n != steps {
		t.Errorf("%d more steps after its deletion", n-steps)
	}
	// Its path is free again.
	if _, err := r.Create(ctx, Workstream{ID: "fab/junk", Title: "Junk, again", Repo: "vito/fab"}); err != nil {
		t.Errorf("create again: %v", err)
	}
}

// A step in flight is cancelled, and nothing it would have done is
// recorded.
func TestDeleteCancelsStepInFlight(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	hold := make(chan struct{})
	defer close(hold) // before the fake engine's server closes
	e.holdSteer = hold
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create(ctx, Workstream{ID: "fab/busy", Title: "Busy", Repo: "vito/fab", Base: "main"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a question", func() bool {
		qs, _ := r.Store.Questions(ctx, "fab/busy", true)
		return len(qs) == 1
	})
	if _, err := r.Steer(ctx, "fab/busy", "do it again"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the steer's step held", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.held
	})
	p, err := r.PreviewDelete(ctx, "workstream", "fab/busy")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Workstreams[0].Stepping {
		t.Error("the preview doesn't say a step is in flight")
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.Delete(ctx, "workstream", "fab/busy", DeleteOptions{Token: p.Token})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the deletion waited on the step")
	}
	if _, _, err := r.Store.Workstream(ctx, "fab/busy"); !errors.Is(err, ErrNotFound) {
		t.Errorf("workstream: %v", err)
	}
	if n, _ := r.Store.count(ctx, `SELECT count(*) FROM events WHERE ws = 'fab/busy'`); n != 0 {
		t.Errorf("%d events left", n)
	}
}

// What changed since the preview refuses the deletion, which deletes
// nothing.
func TestDeleteRefusedWhenChanged(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	if _, err := r.Create(ctx, Workstream{ID: "fab/junk", Title: "Junk", Repo: "vito/fab"}); err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, NoteInput{ID: "fab/x/a", Kind: "DECISION", Text: "a"})
	for _, c := range []struct {
		kind, root string
		change     NoteInput
		kept       string
	}{
		{"workstream", "fab/junk", NoteInput{ID: "fab/junk/new", Kind: "DECISION", Text: "written since"}, "fab/junk"},
		{"scope", "fab/x", NoteInput{ID: "fab/x/b", Kind: "DECISION", Text: "written since"}, "fab/x/a"},
		{"note", "fab/x/a", NoteInput{ID: "fab/x/a", Kind: "DECISION", Text: "revised since"}, "fab/x/a"},
		{"note", "fab/x/a", NoteInput{ID: "fab/y", Kind: "TASK", Text: "now waits on it", BlockedBy: []string{"fab/x/a"}}, "fab/x/a"},
	} {
		p, err := r.PreviewDelete(ctx, c.kind, c.root)
		if err != nil {
			t.Fatal(err)
		}
		putNotes(t, r, c.change)
		_, err = r.Delete(ctx, c.kind, c.root, DeleteOptions{Token: p.Token})
		var changed *ErrDeleteChanged
		if !errors.As(err, &changed) || changed.Missing || changed.Preview.Token == p.Token {
			t.Fatalf("%s %s after %s: %v", c.kind, c.root, c.change.ID, err)
		}
		if _, _, err := r.Store.Note(ctx, c.kept); err != nil {
			t.Errorf("%s %s: deleted anyway: %v", c.kind, c.root, err)
		}
	}
	// Nor its session opening or ending (its json comes and goes).
	r.SessionsDir = t.TempDir()
	for _, opens := range []bool{true, false} {
		ws := fmt.Sprintf("fab/held-%v", opens)
		if _, err := r.Create(ctx, Workstream{ID: ws, Title: ws, Repo: "vito/fab"}); err != nil {
			t.Fatal(err)
		}
		info := filepath.Join(r.SessionsDir, wsFile(ws)+".json")
		if !opens {
			os.WriteFile(info, []byte("{}"), 0o600)
		}
		p, _ := r.PreviewDelete(ctx, "workstream", ws)
		if opens {
			os.WriteFile(info, []byte("{}"), 0o600)
		} else {
			os.Remove(info)
		}
		if _, err := r.Delete(ctx, "workstream", ws, DeleteOptions{Token: p.Token}); err != nil {
			t.Fatalf("after its session opened (%v) or ended: %v", opens, err)
		}
		if _, err := os.Stat(info); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", info, err)
		}
	}
	// A tick (its bookkeeping grows) is no change to what goes.
	p, _ := r.PreviewDelete(ctx, "workstream", "fab/junk")
	if _, err := r.Tick(ctx, "fab/junk"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Delete(ctx, "workstream", "fab/junk", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatalf("after a tick: %v", err)
	}
	// The new preview's token deletes it.
	p, _ = r.PreviewDelete(ctx, "note", "fab/x/a")
	if len(p.BlockedBy) != 1 || p.BlockedBy[0].ID != "fab/y" {
		t.Errorf("blockedBy %+v", p.BlockedBy)
	}
	if _, err := r.Delete(ctx, "note", "fab/x/a", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteQuestionOwner(t *testing.T) {
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	const task = "atlas/export"
	putNotes(t, r, NoteInput{ID: task, Kind: "TASK", Text: "Export"})
	before, err := r.PreviewDelete(ctx, "note", task)
	if err != nil {
		t.Fatal(err)
	}
	// Even a nonblocking question in a namespace prevents deleting its
	// TASK alone, including if posted after the last preview.
	const id = task + "/ui/format"
	putNotes(t, r, NoteInput{ID: id, Kind: "QUESTION", Text: "CSV?"})
	if _, err := r.PreviewDelete(ctx, "note", task); !errors.As(err, new(ErrInvalidDelete)) || !strings.Contains(err.Error(), id) {
		t.Fatalf("preview: %v", err)
	}
	if err := r.Store.applyDelete(ctx, before, DeleteResult{}); !errors.As(err, new(ErrInvalidDelete)) {
		t.Fatalf("stale set: %v", err)
	}
	if _, _, err := r.Store.Note(ctx, task); err != nil {
		t.Fatalf("owner lost: %v", err)
	}
	if _, _, err := r.Store.AnswerNote(ctx, id, "CSV"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PreviewDelete(ctx, "note", task); err != nil {
		t.Fatalf("answered question still preventing deletion: %v", err)
	}
}

// A scope goes whole: its notes and its workstreams.
func TestDeleteScope(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	putNotes(t, r,
		NoteInput{ID: "fab/x", Kind: "TASK", Text: "x"},
		NoteInput{ID: "fab/x/a", Kind: "QUESTION", Text: "a?"},
		NoteInput{ID: "fab/x/deep/b", Kind: "DECISION", Text: "b"},
		NoteInput{ID: "fab/xy", Kind: "DECISION", Text: "not under fab/x"},
		NoteInput{ID: "fab/out", Kind: "TASK", Text: "out", BlockedBy: []string{"fab/x/a", "fab/xy"}})
	if _, err := r.Create(ctx, Workstream{ID: "fab/x/w", Title: "W", Repo: "vito/fab"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PreviewDelete(ctx, "scope", ""); !errors.As(err, new(ErrInvalidDelete)) {
		t.Errorf("the root: %v", err)
	}
	if _, err := r.PreviewDelete(ctx, "scope", "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("nothing there: %v", err)
	}
	p, err := r.PreviewDelete(ctx, "scope", "fab/x")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range p.Notes {
		ids = append(ids, n.ID)
	}
	if !slices.Equal(ids, []string{"fab/x", "fab/x/a", "fab/x/deep/b", "fab/x/w"}) || len(p.Workstreams) != 1 || p.Workstreams[0].ID != "fab/x/w" {
		t.Fatalf("preview: notes %v, workstreams %+v", ids, p.Workstreams)
	}
	res, err := r.Delete(ctx, "scope", "fab/x", DeleteOptions{Token: p.Token})
	if err != nil {
		t.Fatal(err)
	}
	samePreview(t, p, res.Deleted)
	x, _ := r.Store.NoteIndex(ctx)
	for _, s := range x.Scopes() {
		if InScope(s.Path, "fab/x") {
			t.Errorf("scope %s is left", s.Path)
		}
	}
	if _, ok := x.Notes["fab/xy"]; !ok {
		t.Error("fab/xy went too")
	}
	if out := x.Notes["fab/out"]; !slices.Equal(out.BlockedBy, []string{"fab/xy"}) {
		t.Errorf("fab/out blockedBy %v", out.BlockedBy)
	}
}

// fakeGitHub is GitHub with branches and pull requests, recording what is
// done to them.
type fakeGitHub struct {
	mu       sync.Mutex
	branches map[string]bool       // repo:branch
	pulls    map[string]GitHubPull // repo#number
	calls    []string
	// failPulls makes Pulls fail, as gh does on a 502 or a timeout;
	// reads counts the reads.
	failPulls bool
	reads     int
	onClose   func()
}

func (g *fakeGitHub) Branches(_ context.Context, repo, prefix string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reads++
	out := []string{}
	for k := range g.branches {
		if b, ok := strings.CutPrefix(k, repo+":"); ok && strings.HasPrefix(b, prefix) {
			out = append(out, b)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (g *fakeGitHub) Pulls(_ context.Context, repo, branch string) ([]GitHubPull, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reads++
	if g.failPulls {
		return nil, fmt.Errorf("gh pr list --head %s: HTTP 502", branch)
	}
	out := []GitHubPull{}
	for k, p := range g.pulls {
		if strings.HasPrefix(k, repo+"#") && p.Branch == branch {
			out = append(out, p)
		}
	}
	return out, nil
}

func (g *fakeGitHub) ClosePull(_ context.Context, repo string, n int) error {
	if g.onClose != nil {
		g.onClose()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, fmt.Sprintf("close %s#%d", repo, n))
	k := fmt.Sprintf("%s#%d", repo, n)
	p := g.pulls[k]
	p.State = "CLOSED"
	g.pulls[k] = p
	return nil
}

func (g *fakeGitHub) DeleteBranch(_ context.Context, repo, b string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, "delete "+b)
	delete(g.branches, repo+":"+b)
	return nil
}

func TestDeleteRejectsLateQuestion(t *testing.T) {
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	const branch = "fab/gh/1-draft"
	r.GitHub = &fakeGitHub{
		branches: map[string]bool{"vito/fab:" + branch: true},
		pulls:    map[string]GitHubPull{"vito/fab#1": {Number: 1, State: "OPEN", Draft: true, Branch: branch}},
		onClose: func() {
			for _, in := range []NoteInput{
				{ID: "gh/ui/q", Kind: "QUESTION", Text: "Late?"},
				{ID: "legacy", Kind: "QUESTION", Text: "Late?", Labels: []string{"ws:gh"}},
				{ID: "outside", Kind: "TASK", Text: "Wait", BlockedBy: []string{"gh"}},
			} {
				if _, err := r.PutNote(ctx, in); !errors.Is(err, errDeleting) {
					t.Errorf("write %s during cleanup: %v", in.ID, err)
				}
			}
			if _, _, err := r.Store.AnswerNote(ctx, "gh/ask", "Yes"); !errors.Is(err, errDeleting) {
				t.Errorf("answer during cleanup: %v", err)
			}
			if _, err := r.Create(ctx, Workstream{ID: "gh/child", Title: "Late"}); !errors.Is(err, errDeleting) {
				t.Errorf("create during cleanup: %v", err)
			}
			putNotes(t, r, NoteInput{ID: "ghost", Kind: "TASK", Text: "Unrelated"})
		},
	}
	if _, err := r.Create(ctx, Workstream{ID: "gh", Title: "GH", Repo: "vito/fab"}); err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, NoteInput{ID: "gh/ask", Kind: "QUESTION", Text: "Before?"})
	p, err := r.PreviewDelete(ctx, "workstream", "gh")
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Delete(ctx, "workstream", "gh", DeleteOptions{Token: p.Token, CloseDraftPRs: true, DeleteBranches: true})
	if err != nil || len(res.Closed) != 1 || len(res.DeletedBranches) != 1 {
		t.Fatalf("delete: %+v, %v", res, err)
	}
	if _, _, err := r.Store.Note(ctx, "gh"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TASK still present: %v", err)
	}
	putNotes(t, r, NoteInput{ID: "gh", Kind: "TASK", Text: "After"})
}

// Nothing happens on GitHub without the owner's opt-in; with it, open
// drafts close and branches go, but never one with an open non-draft or a
// merged pull request.
func TestDeleteGitHub(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	newGitHub := func() *fakeGitHub {
		g := &fakeGitHub{branches: map[string]bool{}, pulls: map[string]GitHubPull{}}
		for _, b := range []string{"fab/gh/1-draft", "fab/gh/2-ready", "fab/gh/3-merged", "fab/gh/4-bare", "fab/gh/child/1-x", "fab/ghost/1-y"} {
			g.branches["vito/fab:"+b] = true
		}
		g.pulls["vito/fab#1"] = GitHubPull{Number: 1, State: "OPEN", Draft: true, Branch: "fab/gh/1-draft"}
		g.pulls["vito/fab#2"] = GitHubPull{Number: 2, State: "OPEN", Branch: "fab/gh/2-ready"}
		g.pulls["vito/fab#3"] = GitHubPull{Number: 3, State: "MERGED", Branch: "fab/gh/3-merged"}
		g.pulls["vito/fab#4"] = GitHubPull{Number: 4, State: "OPEN", Draft: true, Branch: "fab/gh/child/1-x"}
		return g
	}
	var previewReads int // what the preview read of GitHub
	runWith := func(o DeleteOptions, failPulls bool) (*fakeGitHub, DeletePreview, DeleteResult) {
		t.Helper()
		g := newGitHub()
		g.failPulls = failPulls
		r.GitHub = g
		// Its branches are fab/gh/<n>-<slug>.
		if _, err := r.Create(ctx, Workstream{ID: "gh", Title: "GH", Repo: "https://github.com/vito/fab"}); err != nil {
			t.Fatal(err)
		}
		p, err := r.PreviewDelete(ctx, "workstream", "gh")
		if err != nil {
			t.Fatal(err)
		}
		previewReads = g.reads
		o.Token = p.Token
		res, err := r.Delete(ctx, "workstream", "gh", o)
		if err != nil {
			t.Fatal(err)
		}
		return g, p, res
	}
	run := func(o DeleteOptions) (*fakeGitHub, DeletePreview, DeleteResult) {
		t.Helper()
		return runWith(o, false)
	}

	g, p, res := run(DeleteOptions{})
	if len(g.calls) != 0 {
		t.Errorf("without opt-in: %v", g.calls)
	}
	// Nor is GitHub read again, or its trouble reported.
	if g.reads != previewReads || len(res.Errors) != 0 {
		t.Errorf("without opt-in: %d reads after the preview, errors %v", g.reads-previewReads, res.Errors)
	}
	g, _, res = runWith(DeleteOptions{}, true)
	if g.reads != previewReads || len(res.Errors) != 0 {
		t.Errorf("without opt-in, GitHub failing: %d reads after the preview, errors %v", g.reads-previewReads, res.Errors)
	}

	// A branch whose pull requests can't be read is never deleted: it may
	// have an open or merged one.
	g, p, res = runWith(DeleteOptions{CloseDraftPRs: true, DeleteBranches: true}, true)
	if len(g.calls) != 0 {
		t.Errorf("pull requests unread: %v", g.calls)
	}
	if p.GitHub.Error == "" || slices.ContainsFunc(p.GitHub.Branches, func(b DeleteBranch) bool { return b.Deletable }) {
		t.Errorf("pull requests unread: %+v", p.GitHub)
	}
	if len(res.Errors) == 0 || !strings.Contains(res.Errors[0], "HTTP 502") {
		t.Errorf("pull requests unread: errors %v", res.Errors)
	}

	g, p, _ = run(DeleteOptions{})
	var lines []string
	for _, b := range p.GitHub.Branches {
		lines = append(lines, fmt.Sprintf("%s %v %v", b.Name, b.Deletable, b.Drafts))
	}
	if want := []string{"fab/gh/1-draft true [1]", "fab/gh/2-ready false []", "fab/gh/3-merged false []", "fab/gh/4-bare true []"}; !slices.Equal(lines, want) {
		t.Errorf("branches %q, want %q", lines, want)
	}
	var closable []int
	for _, pr := range p.GitHub.Pulls {
		if pr.Closable {
			closable = append(closable, pr.Number)
		}
	}
	if !p.GitHub.Checked || !slices.Equal(closable, []int{1}) || len(p.GitHub.Pulls) != 3 {
		t.Errorf("pulls %+v", p.GitHub.Pulls)
	}

	g, _, res = run(DeleteOptions{DeleteBranches: true})
	if want := []string{"delete fab/gh/4-bare"}; !slices.Equal(g.calls, want) {
		t.Errorf("branches only: %v, want %v", g.calls, want)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "fab/gh/1-draft") {
		t.Errorf("errors %v", res.Errors)
	}

	g, _, res = run(DeleteOptions{CloseDraftPRs: true, DeleteBranches: true})
	if want := []string{"close vito/fab#1", "delete fab/gh/1-draft", "delete fab/gh/4-bare"}; !slices.Equal(g.calls, want) {
		t.Errorf("both: %v, want %v", g.calls, want)
	}
	if len(res.Closed) != 1 || len(res.DeletedBranches) != 2 || len(res.Errors) != 0 {
		t.Errorf("result %+v", res)
	}
}

// Rules only a deleted workstream's branches match; {ws} rules never.
func TestRuleOnlyFor(t *testing.T) {
	gone := map[string]bool{"fab/junk": true}
	for _, c := range []struct {
		subject []string
		kept    []string
		want    bool
	}{
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/1-x"}, nil, true},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/1-x", "git@github.com:o/r @ refs/heads/fab/fab/junk/2-y"}, nil, true},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/1-x", "https://github.com/o/r @ refs/heads/main"}, nil, false},
		{[]string{"https://github.com/{repo} @ refs/heads/fab/{ws}/*"}, nil, false},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/*"}, nil, true},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/*"}, []string{"fab/junk/child"}, false},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/child/1-x"}, nil, false},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk"}, nil, false},
		{nil, nil, false},
	} {
		rule := PromptRule{Kind: "git-push", Subject: c.subject}
		if got := ruleOnlyFor(rule, gone, c.kept); got != c.want {
			t.Errorf("%v (kept %v): %v, want %v", c.subject, c.kept, got, c.want)
		}
	}
}

// Agents can't delete: the notes module and the factory, which is all of
// fab's API an agent is given, never send a DELETE; nor does fabapi/, the
// owner's chief-of-staff tools (deleting stays in the UI).
func TestAgentsCannotDelete(t *testing.T) {
	files, _ := filepath.Glob("notes/*.dang")
	more, _ := filepath.Glob("factory/*.dang")
	files = append(files, more...)
	more, _ = filepath.Glob("delivery/*.dang")
	files = append(files, more...)
	more, _ = filepath.Glob("fabapi/*.dang")
	if len(more) == 0 {
		t.Fatal("no fabapi module to read")
	}
	files = append(files, more...)
	if !slices.Contains(files, filepath.Join("notes", "main.dang")) {
		t.Fatalf("no notes module to read (%v)", files)
	}
	method := regexp.MustCompile(`(?i)\bdelete\b|-X\s*"?DELETE|/v1/scopes/`)
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := method.Find(src); m != nil {
			t.Errorf("%s says %q: agents must not delete", f, m)
		}
	}
	// The notes module's calls to fab: note() and brief() only.
	src, _ := os.ReadFile(filepath.Join("notes", "main.dang"))
	calls := regexp.MustCompile(`call\([^,]+,\s*"([A-Z]+)",\s*"([^"?]+)`).FindAllStringSubmatch(string(src), -1)
	var got []string
	for _, c := range calls {
		got = append(got, c[1]+" "+c[2])
	}
	if want := []string{"POST /v1/notes", "GET /v1/brief"}; !slices.Equal(got, want) {
		t.Errorf("the notes module calls %v, want %v", got, want)
	}
}
