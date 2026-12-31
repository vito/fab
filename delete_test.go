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

// The note owns its revisions and feed entries, not messages that have
// already reached a workstream, nor copies written by a later step.
func TestDeleteNoteKeepsRelayedAnswers(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := &Runner{Store: st}
	w, created, err := st.CreateWorkstream(ctx, Workstream{ID: "keep", Title: "Keep"})
	if err != nil {
		t.Fatal(err)
	}
	initial, _ := json.Marshal(InitialState(w))
	if err := st.ApplyStep(ctx, created, initial, StepResult{State: initial, Agents: []StepAgent{{Handle: "builder"}}}, nil); err != nil {
		t.Fatal(err)
	}
	const id = "keep/format"
	putNotes(t, r, NoteInput{ID: id, Kind: "QUESTION", Text: "Which format?"})
	if _, relay, err := r.AnswerNote(ctx, id, "CSV"); err != nil || len(relay.Steered) != 1 {
		t.Fatal(relay, err)
	}
	events, err := st.PendingEvents(ctx, w.ID)
	if err != nil || len(events) != 1 || events[0].Kind != "steer" {
		t.Fatal(events, err)
	}
	const msg = "The owner answered note keep/format.\nQuestion: Which format?\nAnswer: CSV"
	state := InitialState(w)
	state["workstream"].(map[string]any)["brief"] = "Keep\n" + msg + "\nLater steer."
	state["gates"] = []any{map[string]any{"report": "Review\n" + msg + "\nLater finding."}}
	raw, _ := json.Marshal(state)
	quoted := "> " + strings.ReplaceAll(msg, "\n", "\n> ") + "\nKeep going."
	result := StepResult{State: raw, Sends: []SendSpec{{Agent: "builder", Message: quoted}}}
	step, _ := json.Marshal(result)
	conv := Conversation{Messages: []AgentMessage{{Role: "USER", Text: quoted}}}
	save := func(ev Event) {
		t.Helper()
		if err := st.ApplyStep(ctx, ev, step, result, nil); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveConversation(ctx, "builder", conv); err != nil {
			t.Fatal(err)
		}
	}
	save(events[0])
	p, err := r.PreviewDelete(ctx, "note", id)
	if err != nil || p.Counts.Revisions != 2 || p.Counts.Feed != 2 || p.HistoryNotice == "" {
		t.Fatal(p, err)
	}
	// Another copy outside the set does not invalidate confirmation.
	if err := st.AddFeed(ctx, "", "agent.sent", map[string]string{"text": msg}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Delete(ctx, "note", id, DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Note(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("note: %v", err)
	}
	check := func(ev Event) {
		t.Helper()
		var body, stored string
		if err := st.db.QueryRowContext(ctx, `SELECT e.body, s.result FROM events e JOIN steps s ON s.event_seq = e.seq WHERE e.seq = ?`, ev.Seq).Scan(&body, &stored); err != nil {
			t.Fatal(err)
		}
		if body != string(ev.Body) || stored != string(step) {
			t.Errorf("changed event or step: %s %s", body, stored)
		}
		if _, got, err := st.Workstream(ctx, w.ID); err != nil || string(got) != string(raw) {
			t.Errorf("changed state: %s, %v", got, err)
		}
		if got, _, err := st.StoredConversation(ctx, "builder"); err != nil || got == nil || len(got.Messages) != 1 || got.Messages[0].Text != quoted {
			t.Errorf("changed conversation: %+v, %v", got, err)
		}
	}
	check(events[0])
	if n, err := st.count(ctx, `SELECT count(*) FROM feed WHERE type IN ('note.recorded','note.answered') AND json_extract(data,'$.id') = ?`, id); err != nil || n != 0 {
		t.Errorf("note feed: %d, %v", n, err)
	}
	if n, err := st.count(ctx, `SELECT count(*) FROM feed WHERE type = 'agent.sent' AND json_extract(data,'$.text') IN (?, ?)`, msg, quoted); err != nil || n != 2 {
		t.Errorf("sent messages: %d, %v", n, err)
	}
	tick, err := st.AppendEvent(ctx, w.ID, map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	save(tick)
	check(tick)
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

func TestDeleteRefusedForRecreatedNote(t *testing.T) {
	ctx := t.Context()
	r := &Runner{Store: openTestStore(t)}
	if _, _, err := r.Store.CreateWorkstream(ctx, Workstream{ID: "work", Title: "Work"}); err != nil {
		t.Fatal(err)
	}
	const id = "work/q"
	q := NoteInput{ID: id, Kind: "QUESTION", Text: "Format?"}
	putNotes(t, r, q, NoteInput{ID: id, Kind: "QUESTION", Text: "Export format?"})
	p, err := r.PreviewDelete(ctx, "note", id)
	if err != nil || p.Counts.Revisions != 2 {
		t.Fatal(p, err)
	}
	if _, err := r.Delete(ctx, "note", id, DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}

	// The path, revision number and count match, but the revisions don't.
	putNotes(t, r, q)
	if _, relay, err := r.AnswerNote(ctx, id, "CSV"); err != nil || len(relay.Steered) != 1 {
		t.Fatal(relay, err)
	}
	_, err = r.Delete(ctx, "note", id, DeleteOptions{Token: p.Token})
	var changed *ErrDeleteChanged
	if !errors.As(err, &changed) || changed.Preview.Token == p.Token || changed.Preview.Counts.Revisions != 2 {
		t.Fatalf("retry with original token: %v", err)
	}
	if n, history, err := r.Store.Note(ctx, id); err != nil || n.Text != "CSV" || n.Rev != 2 || len(history) != 2 {
		t.Fatalf("replacement: %+v, history: %+v, err: %v", n, history, err)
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

func TestDeleteCleansUpContext(t *testing.T) {
	ctx := t.Context()
	_, r, _ := apiServerWith(t)
	putNotes(t, r,
		NoteInput{ID: "dagger/target", Kind: "TASK", Text: "Target task"},
		NoteInput{ID: "dagger/ns/a", Kind: "DECISION", By: "USER", Text: "NS decision A"},
		NoteInput{ID: "dagger/ns/b", Kind: "DECISION", By: "USER", Text: "NS decision B"},
		NoteInput{ID: "dagger/solo/only", Kind: "DECISION", By: "USER", Text: "Only decision in solo"},
		NoteInput{ID: "dagger/keep", Kind: "TASK", Text: "Keep"},
		NoteInput{ID: "dang/work", Kind: "TASK", Text: "Dang work",
			BlockedBy: []string{"dagger/target"},
			Context:   []string{"dagger/ns", "dagger/solo", "dagger/keep"}},
		NoteInput{ID: "dang/peer", Kind: "TASK", Text: "Peer",
			Context: []string{"dagger/target", "dagger/keep"}},
	)

	// Deleting one of two notes in namespace dagger/ns keeps dagger/ns intact.
	p, err := r.PreviewDelete(ctx, "note", "dagger/ns/a")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Context) != 0 {
		t.Fatalf("expected no context drop while dagger/ns/b survives, got %+v", p.Context)
	}
	if _, err := r.Delete(ctx, "note", "dagger/ns/a", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}

	// Deleting the last note in namespace dagger/solo empties the namespace and drops it from dang/work.
	p, err = r.PreviewDelete(ctx, "note", "dagger/solo/only")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Context) != 1 || p.Context[0].ID != "dang/work" || !slices.Equal(p.Context[0].Drops, []string{"dagger/solo"}) || p.Counts.References != 1 {
		t.Fatalf("solo namespace preview: context=%+v refs=%d", p.Context, p.Counts.References)
	}
	if _, err := r.Delete(ctx, "note", "dagger/solo/only", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	work, hist, err := r.Store.Note(ctx, "dang/work")
	if err != nil || !slices.Equal(work.Context, []string{"dagger/ns", "dagger/keep"}) || len(hist) != 2 {
		t.Fatalf("after solo delete: context=%v revs=%d err=%v", work.Context, len(hist), err)
	}

	// Deleting note dagger/target cleans up blockedBy on dang/work AND context on dang/peer.
	p, err = r.PreviewDelete(ctx, "note", "dagger/target")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.BlockedBy) != 1 || p.BlockedBy[0].ID != "dang/work" ||
		len(p.Context) != 1 || p.Context[0].ID != "dang/peer" || !slices.Equal(p.Context[0].Drops, []string{"dagger/target"}) {
		t.Fatalf("target preview: blockedBy=%+v context=%+v", p.BlockedBy, p.Context)
	}
	if _, err := r.Delete(ctx, "note", "dagger/target", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	peer, _, err := r.Store.Note(ctx, "dang/peer")
	if err != nil || !slices.Equal(peer.Context, []string{"dagger/keep"}) {
		t.Fatalf("after target delete: peer.Context=%v err=%v", peer.Context, err)
	}

	// Deleting scope dagger/ns cleans up incoming namespace context on dang/work.
	p, err = r.PreviewDelete(ctx, "scope", "dagger/ns")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Context) != 1 || p.Context[0].ID != "dang/work" || !slices.Equal(p.Context[0].Drops, []string{"dagger/ns"}) {
		t.Fatalf("scope preview: context=%+v", p.Context)
	}
	if _, err := r.Delete(ctx, "scope", "dagger/ns", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	work, _, err = r.Store.Note(ctx, "dang/work")
	if err != nil || !slices.Equal(work.Context, []string{"dagger/keep"}) {
		t.Fatalf("after scope delete: work.Context=%v err=%v", work.Context, err)
	}

	// Deleting one scope that drops BOTH blockedBy and context from the same note
	// records a single revision removing both edges.
	putNotes(t, r,
		NoteInput{ID: "combo/wait", Kind: "TASK", Text: "Blocker"},
		NoteInput{ID: "combo/ns/dec", Kind: "DECISION", By: "USER", Text: "Shared"},
		NoteInput{ID: "dang/both", Kind: "TASK", Text: "Both", BlockedBy: []string{"combo/wait"}, Context: []string{"combo/ns"}},
	)
	p, err = r.PreviewDelete(ctx, "scope", "combo")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.BlockedBy) != 1 || len(p.Context) != 1 || p.Counts.References != 2 {
		t.Fatalf("combo preview: blockedBy=%+v context=%+v refs=%d", p.BlockedBy, p.Context, p.Counts.References)
	}
	if _, err := r.Delete(ctx, "scope", "combo", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	both, bothHist, err := r.Store.Note(ctx, "dang/both")
	if err != nil || len(both.BlockedBy) != 0 || len(both.Context) != 0 || len(bothHist) != 2 {
		t.Fatalf("after combo delete: blockedBy=%v context=%v revs=%d err=%v", both.BlockedBy, both.Context, len(bothHist), err)
	}
}

// fakeGitHub is GitHub with branches and pull requests, recording what is
// done to them.
type fakeGitHub struct {
	unusedForge
	mu       sync.Mutex
	branches map[string]bool       // repo:branch
	pulls    map[string]ForgePull // repo#number
	calls    []string
	// failPulls makes Pulls fail, as gh does on a 502 or a timeout;
	// reads counts the reads.
	failPulls bool
	reads     int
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

func (g *fakeGitHub) Pulls(_ context.Context, repo, branch string) ([]ForgePull, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reads++
	if g.failPulls {
		return nil, fmt.Errorf("gh pr list --head %s: HTTP 502", branch)
	}
	// Match real `gh pr list --head`: "<owner>:<branch>" syntax is not supported.
	if strings.Contains(branch, ":") {
		return []ForgePull{}, nil
	}
	out := []ForgePull{}
	for k, p := range g.pulls {
		if strings.HasPrefix(k, repo+"#") && p.Branch == branch {
			out = append(out, p)
		}
	}
	return out, nil
}

func (g *fakeGitHub) ClosePull(_ context.Context, repo string, n int) error {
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

// Nothing happens on GitHub without the owner's opt-in; with it, open
// drafts close and branches go, but never one with an open non-draft or a
// merged pull request.
func TestDeleteGitHub(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	newGitHub := func() *fakeGitHub {
		g := &fakeGitHub{branches: map[string]bool{}, pulls: map[string]ForgePull{}}
		for _, b := range []string{"fab/gh/1-draft", "fab/gh/2-ready", "fab/gh/3-merged", "fab/gh/4-bare", "fab/gh/child/1-x", "fab/ghost/1-y"} {
			g.branches["vito/fab:"+b] = true
		}
		g.pulls["vito/fab#1"] = ForgePull{Number: 1, State: "OPEN", Draft: true, Branch: "fab/gh/1-draft"}
		g.pulls["vito/fab#2"] = ForgePull{Number: 2, State: "OPEN", Branch: "fab/gh/2-ready"}
		g.pulls["vito/fab#3"] = ForgePull{Number: 3, State: "MERGED", Branch: "fab/gh/3-merged"}
		g.pulls["vito/fab#4"] = ForgePull{Number: 4, State: "OPEN", Draft: true, Branch: "fab/gh/child/1-x"}
		return g
	}
	var previewReads int // what the preview read of GitHub
	runWith := func(o DeleteOptions, failPulls bool) (*fakeGitHub, DeletePreview, DeleteResult) {
		t.Helper()
		g := newGitHub()
		g.failPulls = failPulls
		r.Forges = []Forge{g}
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

// Delete previews and cleanup exclude PRs and branches with ownership:"external"
// or createdBranch:false (even under fab/<ws>/), while including owned records
// with createdBranch:true on arbitrary branch names.
func TestDeleteGitHubOwnership(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	if _, err := r.Create(ctx, Workstream{ID: "own", Title: "Own", Repo: "https://github.com/vito/fab"}); err != nil {
		t.Fatal(err)
	}
	g := &fakeGitHub{
		branches: map[string]bool{
			"vito/fab:feature/owned-custom": true,
			"vito/fab:fab/own/1-external":   true,
			"vito/fab:fab/own/2-shared":     true,
			"vito/fab:fab/own/3-legacy":     true,
		},
		pulls: map[string]ForgePull{
			"vito/fab#10": {Number: 10, State: "OPEN", Draft: true, Branch: "feature/owned-custom"},
			"vito/fab#11": {Number: 11, State: "OPEN", Draft: true, Branch: "fab/own/1-external"},
			"vito/fab#12": {Number: 12, State: "OPEN", Draft: true, Branch: "fab/own/2-shared"},
			"vito/fab#13": {Number: 13, State: "OPEN", Draft: true, Branch: "fab/own/3-legacy"},
		},
	}
	prsJSON := `[
		{"id":"pr:vito/fab#10","repo":"vito/fab","headRepo":"vito/fab","branch":"feature/owned-custom","number":10,"state":"OPEN","draft":true,"ownership":"owned","descriptionPolicy":"managed","createdBranch":true},
		{"id":"pr:vito/fab#11","repo":"vito/fab","headRepo":"vito/fab","branch":"fab/own/1-external","number":11,"state":"OPEN","draft":true,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false},
		{"id":"pr:vito/fab#12","repo":"vito/fab","headRepo":"vito/fab","branch":"fab/own/2-shared","number":12,"state":"OPEN","draft":true,"ownership":"owned","descriptionPolicy":"managed","createdBranch":false},
		{"repo":"vito/fab","branch":"fab/own/3-legacy","number":13,"state":"OPEN","draft":true}
	]`
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.prs',json(?)) WHERE id='own'`, prsJSON); err != nil {
		t.Fatal(err)
	}

	// Offline preview (r.GitHub == nil) also excludes external and createdBranch:false.
	r.Forges = nil
	offline, err := r.PreviewDelete(ctx, "workstream", "own")
	if err != nil {
		t.Fatal(err)
	}
	var offNums []int
	for _, pr := range offline.GitHub.Pulls {
		offNums = append(offNums, pr.Number)
	}
	slices.Sort(offNums)
	if !slices.Equal(offNums, []int{10, 13}) {
		t.Fatalf("offline delete preview pulls = %v, want [10 13]", offNums)
	}

	// Online preview & deletion.
	r.Forges = []Forge{g}
	p, err := r.PreviewDelete(ctx, "workstream", "own")
	if err != nil {
		t.Fatal(err)
	}
	var pullNums []int
	for _, pr := range p.GitHub.Pulls {
		pullNums = append(pullNums, pr.Number)
	}
	slices.Sort(pullNums)
	if !slices.Equal(pullNums, []int{10, 13}) {
		t.Fatalf("delete preview pulls = %v, want [10 13]", pullNums)
	}
	var branchNames []string
	for _, b := range p.GitHub.Branches {
		branchNames = append(branchNames, b.Name)
	}
	slices.Sort(branchNames)
	if !slices.Equal(branchNames, []string{"fab/own/3-legacy", "feature/owned-custom"}) {
		t.Fatalf("delete preview branches = %v, want [fab/own/3-legacy feature/owned-custom]", branchNames)
	}
	res, err := r.Delete(ctx, "workstream", "own", DeleteOptions{Token: p.Token, CloseDraftPRs: true, DeleteBranches: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", res.Errors)
	}
	slices.Sort(g.calls)
	wantCalls := []string{"close vito/fab#10", "close vito/fab#13", "delete fab/own/3-legacy", "delete feature/owned-custom"}
	if !slices.Equal(g.calls, wantCalls) {
		t.Fatalf("github calls = %v, want %v", g.calls, wantCalls)
	}
	if !g.branches["vito/fab:fab/own/1-external"] || !g.branches["vito/fab:fab/own/2-shared"] {
		t.Fatalf("excluded branches were deleted: %+v", g.branches)
	}
}

func TestDeleteCrossForkOwnedPR(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	w, err := r.Create(ctx, Workstream{ID: "xfork", Title: "Cross-fork prereq", Repo: "dagger/dagger"})
	if err != nil {
		t.Fatal(err)
	}
	g := &fakeGitHub{
		branches: map[string]bool{
			"vito/dagger:fab/xfork/prereq":              true,
			"vito/dagger:fab/xfork/unused":             true,
			"vito/dagger:fix-inline-module-receiver":    true,
			"other/dagger:fab/xfork/prereq":             true,
		},
		pulls: map[string]ForgePull{
			"dagger/dagger#15600": {Number: 15600, Branch: "fab/xfork/prereq", State: "OPEN", Draft: true, Fork: true, HeadRepo: "vito/dagger"},
			"dagger/dagger#15601": {Number: 15601, Branch: "fab/xfork/prereq", State: "OPEN", Draft: true, Fork: true, HeadRepo: "other/dagger"},
			"dagger/dagger#15602": {Number: 15602, Branch: "fab/xfork/prereq", State: "OPEN", Draft: true, Fork: false, HeadRepo: "dagger/dagger"},
			"dagger/dagger#15509": {Number: 15509, Branch: "fix-inline-module-receiver", State: "OPEN", Draft: false, Fork: true, HeadRepo: "vito/dagger"},
		},
	}
	prsJSON := `[
		{"id":"pr:dagger/dagger#15600","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fab/xfork/prereq","number":15600,"state":"OPEN","draft":true,"ownership":"owned","descriptionPolicy":"managed","createdBranch":true},
		{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-inline-module-receiver","number":15509,"state":"OPEN","draft":false,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false}
	]`
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.prs',json(?)) WHERE id=?`, prsJSON, w.ID); err != nil {
		t.Fatal(err)
	}
	r.Forges = []Forge{g}
	p, err := r.PreviewDelete(ctx, "workstream", w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.GitHub.Pulls) != 1 || p.GitHub.Pulls[0].Number != 15600 || p.GitHub.Pulls[0].HeadRepo != "vito/dagger" {
		t.Fatalf("delete preview pulls = %+v, want only #15600 from vito/dagger", p.GitHub.Pulls)
	}
	var bNames []string
	for _, b := range p.GitHub.Branches {
		if b.Repo != "vito/dagger" || !b.Deletable {
			t.Fatalf("unexpected branch entry: %+v", b)
		}
		bNames = append(bNames, b.Name)
	}
	slices.Sort(bNames)
	if !slices.Equal(bNames, []string{"fab/xfork/prereq", "fab/xfork/unused"}) {
		t.Fatalf("delete preview branches = %v, want owned prereq and orphaned fork branch", bNames)
	}
	res, err := r.Delete(ctx, "workstream", w.ID, DeleteOptions{Token: p.Token, CloseDraftPRs: true, DeleteBranches: true})
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("delete failed: %v %+v", err, res.Errors)
	}
	if g.branches["vito/dagger:fab/xfork/prereq"] || g.branches["vito/dagger:fab/xfork/unused"] {
		t.Fatalf("owned fork branches were not deleted from vito/dagger: %+v", g.branches)
	}
	if !g.branches["vito/dagger:fix-inline-module-receiver"] || !g.branches["other/dagger:fab/xfork/prereq"] {
		t.Fatalf("unrelated or external fork branch was deleted: %+v", g.branches)
	}
	slices.Sort(g.calls)
	if !slices.Equal(g.calls, []string{"close dagger/dagger#15600", "delete fab/xfork/prereq", "delete fab/xfork/unused"}) {
		t.Fatalf("unexpected github calls: %v", g.calls)
	}
}

// On a project the owner can't push to, only the branches on his fork are
// offered: before a draft is recorded, while fab keeps it, and once its pull
// request is closed.
func TestDeleteOthersProject(t *testing.T) {
	const branch = "fab/theirs/fix"
	draft := `{"repo":"other/lib","headRepo":"owner/renamed","branch":"` + branch + `","draftKey":"K","ownership":"owned","createdBranch":true,`
	for name, prs := range map[string]string{
		"pushed": `[]`,
		"kept":   `[` + draft + `"inHouse":true,"draft":true,"state":"OPEN"}]`,
		"closed": `[` + draft + `"number":7,"state":"CLOSED"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
			w, err := r.Create(ctx, Workstream{ID: "theirs", Title: "Theirs", Repo: "other/lib"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.ownerFork','owner/renamed','$.prs',json(?)) WHERE id=?`, prs, w.ID); err != nil {
				t.Fatal(err)
			}
			g := &fakeGitHub{branches: map[string]bool{"owner/renamed:" + branch: true, "other/lib:" + branch: true}, pulls: map[string]ForgePull{}}
			if name == "closed" {
				g.pulls["other/lib#7"] = ForgePull{Number: 7, State: "CLOSED", Branch: branch, Fork: true, HeadRepo: "owner/renamed"}
			}
			r.Forges = []Forge{g}
			p, err := r.PreviewDelete(ctx, "workstream", w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if b := p.GitHub.Branches; len(b) != 1 || b[0].Repo != "owner/renamed" || !b[0].Deletable {
				t.Fatalf("branches = %+v, want only the fork's", b)
			}
			res, err := r.Delete(ctx, "workstream", w.ID, DeleteOptions{Token: p.Token, CloseDraftPRs: true, DeleteBranches: true})
			if err != nil || len(res.Errors) != 0 {
				t.Fatalf("delete failed: %v %+v", err, res.Errors)
			}
			if g.branches["owner/renamed:"+branch] || !g.branches["other/lib:"+branch] {
				t.Fatalf("left %+v, want only other/lib's", g.branches)
			}
		})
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
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/fix-typo"}, nil, true},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/1-x", "git@github.com:o/r @ refs/heads/fab/fab/junk/2-y"}, nil, true},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/fix-typo", "git@github.com:o/r @ refs/heads/fab/fab/junk/docs"}, nil, true},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/1-x", "https://github.com/o/r @ refs/heads/main"}, nil, false},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/fix-typo", "https://github.com/o/r @ refs/heads/main"}, nil, false},
		{[]string{"https://github.com/{repo} @ refs/heads/fab/{ws}/*"}, nil, false},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/*"}, nil, true},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/*"}, []string{"fab/junk/child"}, false},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/child/1-x"}, nil, false},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/child/fix-typo"}, nil, false},
		{[]string{"https://github.com/o/r @ refs/heads/fab/fab/junk/child/fix-typo"}, []string{"fab/junk/child"}, false},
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
	more, _ = filepath.Glob("forge/*.dang")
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
	// The notes module uses call for text, callback.request directly for
	// private uploads and downloads (writeNote and noteFile).
	src, _ := os.ReadFile(filepath.Join("notes", "main.dang"))
	calls := regexp.MustCompile(`call\([^,]+,\s*"([A-Z]+)",\s*"([^"?]+)`).FindAllStringSubmatch(string(src), -1)
	var got []string
	for _, c := range calls {
		got = append(got, c[1]+" "+c[2])
	}
	if want := []string{"POST /v1/notes", "GET /v1/brief", "GET /v1/notes/"}; !slices.Equal(got, want) {
		t.Errorf("the notes module calls %v, want %v", got, want)
	}
}
