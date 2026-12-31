package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type listedThread struct {
	threadSummary
	Sidebar *sidebar
}

func (f *watchFixture) listed() []listedThread {
	f.Helper()
	var out struct{ Conversations []listedThread }
	call(f.T, f.srv, "GET", chats, nil, 200, &out)
	return out.Conversations
}

func (f *watchFixture) row(id string) listedThread {
	f.Helper()
	list := f.listed()
	i := slices.IndexFunc(list, func(c listedThread) bool { return c.ID == id })
	if i < 0 || list[i].Sidebar == nil {
		f.Fatalf("%s isn't listed with its sidebar: %+v", id, list)
	}
	return list[i]
}

func (f *watchFixture) dismiss(id, key string, through *throughUpdate) {
	f.Helper()
	if through == nil {
		f.Fatal("nothing to dismiss")
	}
	call(f.T, f.srv, "POST", chats+"/"+id+"/updates/dismiss", dismissRequest{key, *through}, 200, nil)
}

func (f *watchFixture) undo(id, key string) {
	f.Helper()
	call(f.T, f.srv, "POST", chats+"/"+id+"/updates/undo", map[string]string{"key": key}, 200, nil)
}

// wake has fab start a turn over ws, as a watch that stopped would.
func (f *watchFixture) wake(id, ws, key string) {
	f.Helper()
	if err := addWake(context.Background(), f.r.Store.db, id, 0, wakeItem{Kind: "watch", WS: ws, Phase: "done", Outcome: &watchOutcome{Reached: "done"}, key: key}); err != nil {
		f.Fatal(err)
	}
	f.r.kickWakes()
}

func workStates(s *sidebar) map[string]string {
	out := map[string]string{}
	for _, w := range s.Work {
		out[w.WS] = w.State
	}
	return out
}

func updateCount(s *sidebar) int { return len(s.Updates) }

// lines are the updates as listed: the turn, and what it told of each, in
// any order.
func lines(s *sidebar) []string {
	out := []string{}
	for _, u := range s.Updates {
		var told []string
		for _, item := range u.Items {
			told = append(told, strings.TrimSpace(item.WS+" "+item.Outcome))
		}
		slices.Sort(told)
		line := fmt.Sprintf("%d %s", u.Turn, strings.Join(told, ", "))
		if u.State != "idle" {
			line += " (" + u.State + ")"
		}
		out = append(out, line)
	}
	return out
}

func (f *watchFixture) lists(id, what string, want ...string) *sidebar {
	f.Helper()
	s := f.row(id).Sidebar
	if got := lines(s); !slices.Equal(got, want) {
		f.Fatalf("%s:\n%s\nwant\n%s\nwith %+v", what, strings.Join(got, "\n"), strings.Join(want, "\n"), s.Work)
	}
	return s
}

func idea(turn int, path string) proposalRequest {
	return proposalRequest{Turn: turn, Note: NoteInput{ID: path, Kind: "TASK", Text: "Idea", Labels: []string{"repo:sample/atlas"}}}
}

// The owner relies on this: after a night away the list has a line for each
// turn of it, in order, and dismissing it clears those and nothing else.
func TestSidebarOvernight(t *testing.T) {
	const turns, starts = 19, 10
	db := filepath.Join(t.TempDir(), "fab.db")
	started := 0
	play := func(p *playedTurn) string {
		if p.n > 1 && started < starts {
			started++
			p.post("/v1/workstreams", map[string]any{"path": fmt.Sprintf("lantern/w%02d", started), "title": "W", "repo": "sample/atlas", "brief": "b"}, "it is next")
		}
		return "It went well."
	}
	f := openWatchFixture(t, db, play)
	var d threadDetail
	call(t, f.srv, "POST", chats, map[string]any{"text": "Work through this tonight", "keepGoing": true}, 202, &d)
	id := d.Conversation.ID
	f.ended(id, 1)
	if s := f.row(id).Sidebar; s.Updates != nil || s.Through != nil || s.Need != nil || len(s.Work) != 0 {
		t.Fatalf("the owner's own turn is news: %+v", s)
	}
	var want []string
	for n := 2; n <= turns+1; n++ {
		f.wake(id, "lantern/w01", fmt.Sprintf("watch/%d", n))
		f.ended(id, n)
		want = append(want, fmt.Sprintf("%d lantern/w01 done", n))
	}
	for i := range starts {
		ws := fmt.Sprintf("lantern/w%02d", i+1)
		f.settled(ws)
		switch {
		case i < 4:
			f.do(ws, played{To: []string{"gate", "deliver", "done"}, Set: map[string]any{"prs": []any{pull(i, "MERGED", false, "owned")}}})
		case i < 6:
			f.do(ws, played{To: []string{"gate", "done"}})
		case i < 7:
			f.do(ws, mergeWait(1, "gate", "deliver"))
		case i < 8:
			f.do(ws, played{To: []string{"gate"}})
		case i < 9:
			f.question(ws, QuestionSpec{ID: "Q-1", Kind: "changed", Text: "Someone pushed. Review it?", Options: []string{"Review"}})
		}
	}
	c := f.row(id)
	s := f.lists(id, "the night", want...)
	if s.Since == nil || s.Since.Why != "wrote" || s.Since.At == "" {
		t.Fatalf("%+v", s.Since)
	}
	if !slices.IsSortedFunc(s.Updates, func(a, b sidebarUpdate) int { return strings.Compare(a.At, b.At) }) || s.Updates[0].At == "" {
		t.Errorf("out of order: %+v", s.Updates)
	}
	// What the chief started, and none of the turns was told of.
	states := workStates(s)
	for ws, state := range map[string]string{"lantern/w04": "merged", "lantern/w05": "done", "lantern/w07": "merge", "lantern/w08": "review", "lantern/w09": "question", "lantern/w10": "running"} {
		if states[ws] != state {
			t.Errorf("%s: %q, want %q", ws, states[ws], state)
		}
	}
	if len(states) != starts-1 || len(s.Work) != starts-1 {
		t.Errorf("%d workstreams on %d lines", len(states), len(s.Work))
	}
	if n := s.Need; n == nil || n.Kind != "answer" || n.Text != "Someone pushed. Review it?" {
		t.Errorf("%+v", n)
	}

	// Reading, reloading and a restart clear nothing. Dismissing does, and
	// changes nothing else.
	f.stop()
	f = openWatchFixture(t, db, play)
	c = f.row(id)
	if updateCount(c.Sidebar) != turns {
		t.Fatal("forgotten in a restart")
	}
	through := *c.Sidebar.Through
	f.dismiss(id, "tab-1", &through)
	after := f.row(id)
	if after.Sidebar.Updates != nil || after.Sidebar.Through != nil || len(after.Sidebar.Work) != 0 {
		t.Fatalf("%+v", after.Sidebar)
	}
	if after.Sidebar.Need == nil || *after.Sidebar.Need != *c.Sidebar.Need {
		t.Errorf("dismissing took what needs him: %+v", after.Sidebar.Need)
	}
	if !after.KeepGoing || after.UpdatedAt != c.UpdatedAt || after.Pinned != c.Pinned || after.State != c.State {
		t.Errorf("dismissing changed %+v to %+v", c.threadSummary, after.threadSummary)
	}
	f.undo(id, "tab-1")
	if n := updateCount(f.row(id).Sidebar); n != turns {
		t.Fatalf("%d after undo", n)
	}
	f.dismiss(id, "tab-2", &through)
	f.stop()
	f = openWatchFixture(t, db, play)
	if s := f.row(id).Sidebar; s.Updates != nil {
		t.Fatal("back after a restart")
	}
	// Later news is all there is, and says since when. That w07 waits for
	// the merge is where it stands, not what the turn was told.
	f.wake(id, "lantern/w07", "watch/later")
	f.ended(id, turns+2)
	s = f.lists(id, "later news", fmt.Sprintf("%d lantern/w07 done", turns+2))
	if s.Since.Why != "dismissed" || len(s.Work) != 1 || s.Work[0].WS != "lantern/w07" || s.Work[0].State != "merge" {
		t.Fatalf("%+v", s)
	}
	// Undoing the old dismissal brings the rest back; the owner writing
	// clears it all.
	f.undo(id, "tab-2")
	if n := updateCount(f.row(id).Sidebar); n != turns+1 {
		t.Errorf("%d", n)
	}
	f.say(id, "Thanks")
	f.ended(id, turns+3)
	if s := f.row(id).Sidebar; s.Updates != nil || s.Through != nil {
		t.Errorf("%+v", s)
	}
}

// Tabs race: what one hasn't seen survives its dismissal, a dismissal that
// reaches further isn't undone by another's, and either may arrive twice or
// in the wrong order.
func TestDismissalsRace(t *testing.T) {
	var p *playedTurn
	hold := false
	f := newWatchFixture(t, func(q *playedTurn) string {
		p = q
		if hold {
			return ""
		}
		return fmt.Sprintf("Reply %d.", q.n)
	})
	f.start("a/x")
	id := f.say("", "go")
	f.ended(id, 1)
	news := func(n int) {
		t.Helper()
		f.wake(id, "a/x", fmt.Sprintf("watch/%d", n))
		f.ended(id, n)
	}
	expect := func(what string, want int) {
		t.Helper()
		if got := updateCount(f.row(id).Sidebar); got != want {
			t.Fatalf("%s: %d updates, want %d", what, got, want)
		}
	}
	news(2)
	old := *f.row(id).Sidebar.Through
	news(3)
	f.dismiss(id, "a", &old)
	f.dismiss(id, "a", &old)
	expect("one arrived after the page was drawn", 1)
	newer := *f.row(id).Sidebar.Through
	f.dismiss(id, "b", &newer)
	f.undo(id, "a")
	expect("a stale undo", 0)
	f.dismiss(id, "c", &old)
	expect("a stale dismissal", 0)
	f.undo(id, "b")
	expect("undo falls back to the older one", 1)
	f.undo(id, "early")
	f.dismiss(id, "early", &newer)
	expect("undone before it arrived", 1)

	// A turn still running isn't an update yet, nor cleared by dismissing.
	hold = true
	f.wake(id, "a/x", "watch/4")
	eventually(t, "the turn to begin", func() bool { return p.n == 4 && f.thread(id).latest().Handle != "" })
	expect("mid-turn", 1)
	ahead := newer
	ahead.Turn, ahead.Ended = 9, "9999"
	call(t, f.srv, "POST", chats+"/"+id+"/updates/dismiss", dismissRequest{"ahead", ahead}, 400, nil)
	f.dismiss(id, "d", &newer)
	// Joining in is not starting a turn.
	f.say(id, "also this")
	p.set("idle", textMessage("ASSISTANT", "Both done."))
	f.ended(id, 4)
	expect("the turn that was running", 1)
	f.lists(id, "joined", "4 a/x done")

	// Neither the chief nor a builder dismisses, or is told.
	for _, h := range []string{"X-Fab-Persistent", "X-Fab-Client", "X-Fab-Writer"} {
		for method, path := range map[string]string{"POST": chats + "/" + id + "/updates/dismiss", "GET": chats} {
			raw, _ := json.Marshal(dismissRequest{"chief", newer})
			req, _ := http.NewRequest(method, f.srv.URL+path, strings.NewReader(string(raw)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(h, "chief")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if method == "POST" && resp.StatusCode != 403 || method == "GET" && (resp.StatusCode != 200 || strings.Contains(string(body), `"sidebar"`)) {
				t.Errorf("%s %s: %d %s", h, method, resp.StatusCode, body)
			}
		}
	}
	call(t, f.srv, "POST", chats+"/nobody/updates/undo", map[string]string{"key": "x"}, 404, nil)
	call(t, f.srv, "POST", chats+"/"+id+"/updates/dismiss", map[string]any{}, 400, nil)

	// Organizing isn't news, and an archived conversation keeps its boundary.
	before := f.row(id)
	call(t, f.srv, "POST", chats+"/"+id+"/organize", map[string]bool{"archived": true}, 200, nil)
	if c := f.row(id); !c.Archived || updateCount(c.Sidebar) != 1 || c.UpdatedAt != before.UpdatedAt {
		t.Errorf("%+v", c)
	}
	f.dismiss(id, "e", f.row(id).Sidebar.Through)
	call(t, f.srv, "POST", chats+"/"+id+"/organize", map[string]bool{"archived": false}, 200, nil)
	expect("restored", 0)
}

// A turn that failed is an update that told the chief nothing. Resumed, it
// is news again when it ends.
func TestSidebarFailedTurn(t *testing.T) {
	fail := true
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 3 && fail {
			return "FAIL"
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "go")
	f.ended(id, 1)
	for n := 2; n <= 3; n++ {
		f.wake(id, "a/x", fmt.Sprintf("watch/%d", n))
		f.ended(id, n)
	}
	s := f.lists(id, "a failure", "2 a/x done", "3 a/x done (failed)")
	if s.Need == nil || s.Need.Kind != "failed" {
		t.Fatalf("%+v", s.Need)
	}
	f.dismiss(id, "k", s.Through)
	if s := f.row(id).Sidebar; s.Need == nil || s.Need.Kind != "failed" || s.Updates != nil {
		t.Fatalf("the failure went with the updates: %+v", s)
	}
	fail = false
	x := f.thread(id).latest()
	if err := f.r.Store.retryTurn(context.Background(), x, true); err != nil {
		t.Fatal(err)
	}
	if s := f.row(id).Sidebar; s.Updates != nil || s.Need != nil {
		t.Fatalf("%+v", s)
	}
	x = f.thread(id).latest()
	x.State, x.Output = "idle", []AgentMessage{textMessage("ASSISTANT", "Recovered.")}
	if err := f.r.Store.checkpoint(context.Background(), x); err != nil {
		t.Fatal(err)
	}
	if s := f.lists(id, "recovered", "3 a/x done"); s.Need != nil {
		t.Fatalf("%+v", s.Need)
	}
}

var merged = played{To: []string{"done"}, Reason: "merged", Set: map[string]any{"prs": []any{pull(1, "MERGED", false, "owned")}}}

// A step that recovers, then the same pull request waiting again and again,
// then merged: each says what had happened then, and only the wait there is
// now asks for a merge. A step that gets stuck meanwhile doesn't end it.
func TestSidebarRepeatedWait(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	f.refuse("a/x", "a hiccup")
	f.refuse("a/x", "a hiccup")
	f.ended(id, 2)
	if s := f.lists(id, "stuck", "2 a/x step stuck"); workStates(s)["a/x"] != "" {
		t.Fatalf("said twice: %+v", s.Work)
	}
	f.play("a/x", played{})
	f.cleared("a/x")
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	f.ended(id, 3)
	if s := f.lists(id, "waiting", "2 a/x step stuck", "3 a/x to merge"); len(s.Work) != 0 {
		t.Fatalf("said twice: %+v", s.Work)
	}
	once := func(what string, want ...string) {
		t.Helper()
		if s := f.lists(id, what, want...); len(s.Work) != 0 || s.Need != nil {
			t.Fatalf("%s: said twice: %+v %+v", what, s.Work, s.Need)
		}
	}
	f.refuse("a/x", "a hiccup")
	f.refuse("a/x", "a hiccup")
	f.ended(id, 4)
	once("stuck while waiting", "2 a/x step stuck", "3 a/x to merge", "4 a/x step stuck")
	f.play("a/x", played{})
	f.cleared("a/x")
	once("still waiting", "2 a/x step stuck", "3 a/x to merge", "4 a/x step stuck")

	// Out of the wait and back, with the same review and pull request.
	f.do("a/x", played{To: []string{"build"}})
	if s := f.lists(id, "building again", "2 a/x step stuck", "3 a/x review passed", "4 a/x step stuck"); workStates(s)["a/x"] != "running" {
		t.Fatalf("%+v", s.Work)
	}
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	f.ended(id, 5)
	once("a new wait", "2 a/x step stuck", "3 a/x review passed", "4 a/x step stuck", "5 a/x to merge")
	f.do("a/x", played{To: []string{"build"}})
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	f.ended(id, 6)
	once("told again", "2 a/x step stuck", "3 a/x review passed", "4 a/x step stuck", "5 a/x to merge", "6 a/x no change")
	f.refuse("a/x", "a timeout")
	f.refuse("a/x", "a timeout")
	f.ended(id, 7)
	once("stuck after that", "2 a/x step stuck", "3 a/x review passed", "4 a/x step stuck", "5 a/x to merge", "6 a/x no change", "7 a/x step stuck")
	f.play("a/x", played{})
	f.cleared("a/x")
	f.do("a/x", merged)
	f.ended(id, 8)
	once("merged", "2 a/x step stuck", "3 a/x review passed", "4 a/x step stuck", "5 a/x review passed", "6 a/x no change", "7 a/x step stuck", "8 a/x merged")
}

// The same failure, back after steps that worked, stopped the work again:
// that is news, as of when it came back.
func TestSidebarStuckAgain(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	f.refuse("a/x", "a hiccup")
	f.refuse("a/x", "a hiccup")
	f.ended(id, 2)
	f.play("a/x", played{})
	f.cleared("a/x")
	f.do("a/x", played{To: []string{"gate"}})
	f.do("a/x", played{To: []string{"build"}})
	worked := now()
	f.refuse("a/x", "a hiccup")
	f.refuse("a/x", "a hiccup")
	f.ended(id, 3)
	s := f.lists(id, "stuck again", "2 a/x step stuck", "3 a/x step stuck")
	if len(s.Work) != 0 {
		t.Errorf("said twice: %+v", s.Work)
	}
	if first, again := s.Updates[0].Items[0].At, s.Updates[1].Items[0].At; first == "" || first >= worked || again <= worked || again > s.Updates[1].At {
		t.Errorf("stuck at %s and %s, with work until %s", first, again, worked)
	}
}

// A wait for the merge that no longer stands is history, never advice: not
// after a push, nor a closed pull request, nor in a turn that stopped. What
// else happened stays.
func TestSidebarStaleAdvice(t *testing.T) {
	fail := false
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
			p.watch("a/y", "see it through")
		}
		if fail {
			return "FAIL"
		}
		return "Everything passed. a/x is ready to merge."
	})
	f.start("a/x")
	f.start("a/y")
	id := f.say("", "see both through")
	f.ended(id, 1)
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	f.ended(id, 2)
	f.do("a/y", played{To: []string{"gate", "done"}})
	f.ended(id, 3)
	f.lists(id, "waiting", "2 a/x to merge", "3 a/y done")
	f.refuse("a/x", "a hiccup")
	f.refuse("a/x", "a hiccup")
	f.ended(id, 4)
	f.play("a/x", played{})
	f.cleared("a/x")
	f.lists(id, "stuck for a while", "2 a/x to merge", "3 a/y done", "4 a/x step stuck")
	q := f.question("a/x", QuestionSpec{ID: "Q-1", Kind: "changed", Text: "Someone pushed. Review it?", Options: []string{"Review"}})
	// At once, before the chief has heard of it.
	f.lists(id, "pushed", "2 a/x review passed", "3 a/y done", "4 a/x step stuck")
	f.ended(id, 5)
	if s := f.lists(id, "pushed", "2 a/x review passed", "3 a/y done", "4 a/x step stuck", "5 a/x PR changed"); s.Need == nil || len(s.Work) != 0 {
		t.Fatalf("%+v %+v", s.Need, s.Work)
	}
	f.answer(q, "Review")
	f.question("a/x", QuestionSpec{ID: "Q-2", Kind: "pr-closed", Text: "It was closed. Reopen it?", Options: []string{"Reopen"}})
	f.ended(id, 6)
	f.lists(id, "closed", "2 a/x review passed", "3 a/y done", "4 a/x step stuck", "5 a/x PR changed", "6 a/x PR closed")

	// The turn told of a new wait fails: the old line doesn't take it on.
	fail = true
	f.do("a/x", played{To: []string{"build"}})
	wait := mergeWait(2, "gate", "deliver")
	wait.Set["prs"] = []any{pull(2, "OPEN", false, "owned")}
	f.do("a/x", wait)
	f.ended(id, 7)
	s := f.row(id).Sidebar
	if got := lines(s); got[0] != "2 a/x review passed" || !strings.HasSuffix(got[5], "(failed)") || strings.Contains(got[5], "to merge") {
		t.Errorf("%q", got)
	}
	if workStates(s)["a/x"] != "merge" {
		t.Errorf("the wait there is now isn't listed: %+v", s.Work)
	}
}

// Work that got stuck, passed and merged between proposals: a line for each
// of its three turns, whatever it came to, and an order to put them all in.
func TestSidebarOneWorkstream(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		propose := func(path string) { p.post(chats+"/"+p.id+"/proposals", idea(p.n, path), "") }
		switch p.n {
		case 1:
			p.watch("a/harbour", "see it through")
			propose("ideas/one")
			propose("ideas/two")
		case 3:
			propose("ideas/three")
		}
		return "ok"
	})
	f.start("a/harbour")
	id := f.say("", "see it through")
	f.ended(id, 1)
	q := f.question("a/harbour", QuestionSpec{ID: "Q-1", Kind: "gate-cap", Text: "Still blocked. Go on?", Options: []string{"Keep fixing"}})
	f.ended(id, 2)
	f.answer(q, "Keep fixing")
	f.do("a/harbour", mergeWait(1, "gate", "deliver"))
	f.ended(id, 3)
	f.do("a/harbour", merged)
	f.ended(id, 4)
	s := f.lists(id, "all of it", "2 a/harbour repair limit", "3 a/harbour review passed", "4 a/harbour merged")
	if len(s.Work) != 0 || len(s.Proposals) != 3 || s.Need != nil {
		t.Fatalf("%+v", s)
	}
	var order []string
	at := map[string]string{}
	for _, p := range s.Proposals {
		order, at[p.Path] = append(order, p.Path), p.At
	}
	for _, u := range s.Updates {
		what := u.Items[0].Outcome
		order, at[what] = append(order, what), u.At
		if u.Items[0].At == "" || u.Items[0].At > u.At {
			t.Errorf("told of it before it happened: %+v", u.Items[0])
		}
	}
	slices.SortFunc(order, func(a, b string) int { return strings.Compare(at[a], at[b]) })
	if want := []string{"ideas/one", "ideas/two", "repair limit", "ideas/three", "review passed", "merged"}; !slices.Equal(order, want) {
		t.Errorf("%q, want %q", order, want)
	}
	f.dismiss(id, "k", s.Through)
	if s := f.row(id).Sidebar; s.Updates != nil || len(s.Proposals) != 3 {
		t.Errorf("%+v", s)
	}
}

// A turn told of several things is one update that lists each once.
func TestSidebarBatchedTurn(t *testing.T) {
	var p *playedTurn
	hold := false
	f := newWatchFixture(t, func(q *playedTurn) string {
		p = q
		if q.n == 1 {
			q.watch("a/x", "see it through")
			q.watch("a/y", "see it through")
		}
		if hold {
			return ""
		}
		return "ok"
	})
	f.start("a/x")
	f.start("a/y")
	id := f.say("", "see both through")
	f.ended(id, 1)
	hold = true
	f.keepGoing(id, true)
	eventually(t, "the turn to begin", func() bool { return p.n == 2 && f.thread(id).latest().Handle != "" })
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	f.do("a/y", played{To: []string{"gate", "done"}})
	hold = false
	p.set("idle", textMessage("ASSISTANT", "On it."))
	f.ended(id, 3)
	f.lists(id, "batched", "2 switched on", "3 a/x to merge, a/y done")
	f.do("a/x", merged)
	f.ended(id, 4)
	s := f.lists(id, "one of them went on", "2 switched on", "3 a/x review passed, a/y done", "4 a/x merged")
	f.dismiss(id, "k", s.Through)
	f.lists(id, "dismissed")
}

// A draft left in fab never waits for a merge: not when the owner is told of
// it, nor where the work stands now, until a forge shows its pull request.
func TestSidebarLeftInFab(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
			p.post("/v1/workstreams", map[string]any{"path": "a/y", "title": "Y", "repo": "sample/atlas", "brief": "b"}, "")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "see it through")
	f.ended(id, 1)
	f.settled("a/y")
	held := mergeWait(1, "gate", "deliver")
	held.Set["publication"] = "Leave as draft"
	held.Set["prs"] = []any{map[string]any{"draftKey": "D", "inHouse": true, "branch": "b1", "state": "OPEN", "draft": true, "ownership": "owned"}}
	f.do("a/y", held)
	f.do("a/x", held)
	f.ended(id, 2)
	s := f.lists(id, "left in fab", "2 a/x left in fab")
	if states := workStates(s); len(states) != 1 || states["a/y"] != "draft" || s.Need != nil {
		t.Fatalf("%+v %+v", s.Work, s.Need)
	}
	f.do("a/x", played{To: []string{"build"}})
	f.do("a/x", mergeWait(2, "gate", "deliver"))
	f.ended(id, 3)
	f.lists(id, "opened after all", "2 a/x left in fab", "3 a/x to merge")
}

// What an event says had happened is no more than it knows.
func TestWakeOutcomes(t *testing.T) {
	handoff := func(review string) wakeItem {
		return wakeItem{Kind: "watch", Outcome: &watchOutcome{Reached: "handoff", Review: review}}
	}
	ended := func(states ...string) wakeItem {
		o := &watchOutcome{Reached: "done"}
		for _, s := range states {
			o.PRs = append(o.PRs, outcomePull{State: s})
		}
		return wakeItem{Kind: "watch", Outcome: o}
	}
	for i, c := range []struct {
		item wakeItem
		want string
	}{
		{handoff("Gate round 2: PASS."), "review passed"},
		{handoff("Gate round 1: PASS. Work submitted after that verdict hasn't been reviewed."), "awaited merge"},
		{handoff("Gate round 3: BLOCK."), "awaited merge"},
		{handoff(""), "awaited merge"},
		{wakeItem{Kind: "watch", Outcome: &watchOutcome{Reached: "handoff", Review: "Gate round 3: BLOCK.", Held: true}}, "left in fab"},
		{ended(), "done"},
		{ended("MERGED", "MERGED"), "merged"},
		{ended("MERGED", "OPEN"), "done"},
		{wakeItem{Outcome: &watchOutcome{Reached: "stopped"}}, "abandoned"},
		{wakeItem{Kind: "question", Ask: "gate-incomplete"}, "no verdict"},
		{wakeItem{Kind: "note", Text: "A flag or a field?"}, "question"},
		{wakeItem{Kind: "error"}, "step stuck"},
		{wakeItem{Kind: "on"}, "switched on"},
		{wakeItem{}, "update"},
	} {
		if got := c.item.then(); got != c.want {
			t.Errorf("%d: %q, want %q", i, got, c.want)
		}
	}
}

// A step fab can't get past isn't work under way; one it may still is.
func TestSidebarStuckWork(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	f.wake(id, "a/x", "watch/2")
	f.ended(id, 2)
	is := func(what, want string) {
		t.Helper()
		if w := f.row(id).Sidebar.Work; len(w) != 1 || w[0].State != want || w[0].At == "" {
			t.Fatalf("%s: %+v, want %s", what, w, want)
		}
	}
	f.refuse("a/x", "a hiccup")
	is("refused once", "running")
	f.refuse("a/x", "a hiccup")
	is("refused again", "failed")
	f.ended(id, 3)
	f.play("a/x", played{})
	f.cleared("a/x")
	is("a step that worked", "running")
}

// Whose work it is decides what needs him, not whether there is news of it:
// started here, by the chief or from a proposal, or steered from here.
func TestSidebarNeedsUnwatched(t *testing.T) {
	var p *playedTurn
	hold := false
	f := newWatchFixture(t, func(q *playedTurn) string {
		p = q
		switch q.input {
		case "start both":
			for _, ws := range []string{"a/x", "a/z"} {
				q.post("/v1/workstreams", map[string]any{"path": ws, "title": "X", "repo": "sample/atlas", "brief": "b"}, "")
			}
		case "see a/x through":
			q.watch("a/x", "see it through")
		}
		if hold {
			return ""
		}
		return "ok"
	})
	id := f.say("", "start both")
	f.ended(id, 1)
	f.settled("a/x")
	f.settled("a/z")
	f.start("a/other")
	other := f.say("", "hello")
	f.ended(other, 1)
	need := func(what string, want string) {
		t.Helper()
		got := ""
		if n := f.row(id).Sidebar.Need; n != nil {
			got = n.Text
		}
		if got != want {
			t.Fatalf("%s: need %q, want %q", what, got, want)
		}
		if n := f.row(other).Sidebar.Need; n != nil {
			t.Fatalf("%s: another conversation needs him too: %+v", what, n)
		}
	}
	f.question("a/other", QuestionSpec{ID: "Q-1", Kind: "failed", Text: "Not from here?", Options: []string{"Retry"}})
	need("nothing asked here", "")
	q := f.question("a/x", QuestionSpec{ID: "Q-1", Kind: "failed", Text: "Retry the push?", Options: []string{"Retry", "Abandon"}})
	need("without updates", "Retry the push?")
	f.wake(id, "a/other", "watch/2")
	f.ended(id, 2)
	need("with others", "Retry the push?")
	f.dismiss(id, "k", f.row(id).Sidebar.Through)
	need("dismissed", "Retry the push?")
	f.say(id, "Thanks")
	f.ended(id, 3)
	need("the owner wrote", "Retry the push?")
	f.answer(q, "Retry")
	need("answered", "")

	running := func(id string, n int) {
		t.Helper()
		eventually(t, "the turn to begin", func() bool { return p.id == id && p.n == n && f.thread(id).latest().Handle != "" })
	}
	finish := func(id string, n int) {
		t.Helper()
		p.set("idle", textMessage("ASSISTANT", "That one is yours."))
		f.ended(id, n)
	}
	ask := func(ws, id, kind, text string) string {
		t.Helper()
		return f.question(ws, QuestionSpec{ID: id, Kind: kind, Text: text, Options: []string{"Retry", "Leave it"}})
	}
	hold = true
	f.keepGoing(id, true)
	running(id, 4)
	q = ask("a/x", "Q-2", "failed", "Retry the build?")
	need("its chief works, but doesn't watch a/x", "Retry the build?")
	finish(id, 4)
	f.keepGoing(id, false)
	f.answer(q, "Retry")

	// Another conversation's chief can answer for a/x, and only for that.
	hold = false
	watcher := f.say("", "see a/x through")
	f.ended(watcher, 1)
	f.keepGoing(watcher, true)
	f.ended(watcher, 2)
	both := func(what, here, there string) {
		t.Helper()
		need(what, here)
		got := ""
		if n := f.row(watcher).Sidebar.Need; n != nil {
			got = n.Text
		}
		if got != there {
			t.Fatalf("%s: the watching conversation needs %q, want %q", what, got, there)
		}
	}
	hold = true
	q = ask("a/x", "Q-3", "failed", "Retry the merge?")
	running(watcher, 3)
	both("the watching chief is on it", "", "")
	z := ask("a/z", "Q-1", "failed", "Retry a/z?")
	both("something else asks", "Retry a/z?", "")
	f.answer(z, "Retry")
	finish(watcher, 3)
	both("the watching chief left it", "Retry the merge?", "Retry the merge?")
	f.answer(q, "Retry")
	both("answered", "", "")
	ask("a/x", "Q-4", "changed", "Someone pushed. Keep it?")
	running(watcher, 4)
	both("only the owner can say", "Someone pushed. Keep it?", "Someone pushed. Keep it?")
	finish(watcher, 4)
}

// What still needs him and what else happened are told apart, however few
// workstreams there are: neither hides the other.
func TestSidebarNewsBesideNeed(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		switch p.n {
		case 1:
			p.watch("a/x", "see it through")
			p.watch("a/y", "see it through")
		case 6:
			p.post("/v1/workstreams", map[string]any{"path": "a/new", "title": "New", "repo": "sample/atlas", "brief": "b"}, "it can go on")
		}
		return "ok"
	})
	f.start("a/x")
	f.start("a/y")
	id := f.say("", "see both through")
	f.ended(id, 1)
	says := func(what, need string, want ...string) *sidebar {
		t.Helper()
		s := f.lists(id, what, want...)
		got := ""
		if s.Need != nil {
			got = s.Need.Text
		}
		if got != need {
			t.Fatalf("%s: need %q, want %q", what, got, need)
		}
		return s
	}
	ask := func(id, text string) string {
		t.Helper()
		return f.question("a/x", QuestionSpec{ID: id, Kind: "failed", Text: text, Options: []string{"Retry", "Leave it"}})
	}
	q := ask("Q-1", "Retry the push?")
	f.ended(id, 2)
	says("only the question", "Retry the push?", "2 a/x failed")
	f.do("a/y", played{To: []string{"gate", "done"}})
	f.ended(id, 3)
	says("other news after it", "Retry the push?", "2 a/x failed", "3 a/y done")
	f.answer(q, "Retry")
	if s := says("answered", "", "2 a/x failed", "3 a/y done"); workStates(s)["a/x"] != "running" || len(s.Work) != 1 {
		t.Fatalf("%+v", s.Work)
	}
	q = ask("Q-2", "Retry the build?")
	f.ended(id, 4)
	says("other news before it", "Retry the build?", "2 a/x failed", "3 a/y done", "4 a/x failed")

	f.dismiss(id, "k", f.row(id).Sidebar.Through)
	if s := f.row(id).Sidebar; s.Updates != nil || s.Need == nil || s.Need.Text != "Retry the build?" {
		t.Fatalf("dismissed: %+v", s)
	}
	f.answer(q, "Retry")
	f.keepGoing(id, true)
	f.ended(id, 5)
	ask("Q-3", "Retry the merge?")
	f.ended(id, 6)
	f.settled("a/new")
	if s := says("what the chief did about it", "Retry the merge?", "5 switched on", "6 a/x failed"); workStates(s)["a/new"] != "running" || len(s.Work) != 1 {
		t.Fatalf("%+v", s.Work)
	}
}

// A need is the owner's while it is live, whatever he has dismissed. Under
// Keep going a workstream's question is the chief's to try first.
func TestSidebarNeeds(t *testing.T) {
	var p *playedTurn
	hold := false
	f := newWatchFixture(t, func(q *playedTurn) string {
		p = q
		if q.n == 1 {
			q.watch("a/x", "see it through")
		}
		if hold {
			return ""
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	need := func(what, kind, text string) {
		t.Helper()
		n := f.row(id).Sidebar.Need
		if kind == "" && n == nil {
			return
		}
		if n == nil || n.Kind != kind || !strings.Contains(n.Text, text) {
			t.Fatalf("%s: %+v, want %s %q", what, n, kind, text)
		}
	}
	need("nothing asked", "", "")
	q := f.question("a/x", QuestionSpec{ID: "Q-1", Kind: "failed", Text: "Retry the push?", Options: []string{"Retry", "Abandon"}})
	f.ended(id, 2)
	need("asked", "answer", "Retry the push?")
	f.dismiss(id, "k", f.row(id).Sidebar.Through)
	need("dismissed", "answer", "Retry the push?")
	hold = true
	f.keepGoing(id, true)
	eventually(t, "the turn to begin", func() bool { return p.n == 3 && f.thread(id).latest().Handle != "" })
	need("the chief is on it", "", "")
	p.set("idle", textMessage("ASSISTANT", "That one is yours."))
	f.ended(id, 3)
	need("the chief left it", "answer", "Retry the push?")
	f.answer(q, "Retry")
	need("answered", "", "")

	hold = false
	f.builderAsks("a/x/shape", "A flag or a field?", "A flag", "A field")
	need("its builder is still working", "", "")
	f.parks("a/x", "a/x/shape")
	need("its builder waits", "answer", "A flag or a field?")

	// A prompt says only that there is one.
	other := f.say("", "hello")
	f.ended(other, 1)
	ctx := t.Context()
	if _, err := f.r.Store.db.ExecContext(ctx, `UPDATE conversation_turns SET state='waiting' WHERE id=?`, other); err != nil {
		t.Fatal(err)
	}
	ask := pushApproval("main", "")
	ask.ID = "ask"
	if _, err := f.r.Store.AddPrompt(ctx, fmt.Sprintf("%s%s-1", chiefPrefix, other), ask); err != nil {
		t.Fatal(err)
	}
	if n := f.row(other).Sidebar.Need; n == nil || n.Kind != "permission" || n.Text != "" {
		t.Fatalf("%+v", n)
	}

	// Its first choice isn't what a question asks.
	if text := asks("## Push\n\nIt failed. Should fab:\n- retry it\n- leave it"); text != "It failed. Should fab:" {
		t.Errorf("%q", text)
	}
}

// Proposals stay listed by name until each is decided, updates or none.
func TestSidebarProposals(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	play := func(p *playedTurn) string { return "ok" }
	f := openWatchFixture(t, db, play)
	many := map[int]string{}
	for _, n := range []int{0, 1, 4, 5, 12} {
		id, err := f.r.Store.accept(ctx, "", fmt.Sprintf("%d proposals", n), "", false)
		if err != nil {
			t.Fatal(err)
		}
		many[n] = id
		for i := range n {
			call(t, f.srv, "POST", chats+"/"+id+"/proposals", idea(1, fmt.Sprintf("ideas/n%d-%02d", n, i)), 200, nil)
		}
	}
	for n, want := range map[int]int{0: 0, 1: 1, 4: 4, 5: 3, 12: 3} {
		c := f.row(many[n])
		if len(c.Sidebar.Proposals) != want || c.Pending != n || c.Sidebar.Updates != nil || c.Sidebar.Through != nil {
			t.Fatalf("%d: %+v pending %d", n, c.Sidebar, c.Pending)
		}
		for i, p := range c.Sidebar.Proposals {
			if p.Slot != n-1-i || p.Path != fmt.Sprintf("ideas/n%d-%02d", n, n-1-i) || p.At == "" {
				t.Errorf("%d: line %d is %+v", n, i, p)
			}
		}
	}

	id := many[4]
	d := f.detail(id)
	names := func() []string {
		t.Helper()
		var out []string
		for _, p := range f.row(id).Sidebar.Proposals {
			out = append(out, p.Path)
		}
		return out
	}
	// The chief's revision makes it newest; the owner's edit doesn't.
	change := func(action string, i int, edit func(*proposalRequest)) proposal {
		t.Helper()
		x := d.Proposals[i]
		req := proposalRequest{Turn: 1, Version: x.Version, Note: NoteInput{ID: x.Note.ID, Kind: "TASK", Text: x.Note.Text, Labels: x.Note.Labels}}
		if edit != nil {
			edit(&req)
		}
		p, err := f.r.changeProposal(ctx, id, action, req)
		if err != nil {
			t.Fatal(action, err)
		}
		d = f.detail(id)
		return p
	}
	change("edit", 0, func(r *proposalRequest) { r.Note.Text = "My words" })
	if got := names(); got[0] != "ideas/n4-03" || got[3] != "ideas/n4-00" {
		t.Errorf("after the owner's edit: %q", got)
	}
	change("propose", 1, func(r *proposalRequest) { r.Note.Text = "Better" })
	if got := names(); got[0] != "ideas/n4-01" || len(got) != 4 {
		t.Errorf("after a revision: %q", got)
	}
	ps, err := f.r.Store.proposals(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	setMoveVersions(ps)
	d.Proposals[2].Version = ps[2].MoveVersion
	change("move", 2, func(r *proposalRequest) {
		r.Note = NoteInput{ID: "ideas/n4-02"}
		r.To, r.Reason = "ideas/moved", "belongs there"
	})
	if got := names(); len(got) != 4 || !slices.Contains(got, "ideas/moved") || slices.Contains(got, "ideas/n4-02") {
		t.Errorf("after a move: %q", got)
	}
	change("withdraw", 3, func(r *proposalRequest) { r.Note, r.Reason = NoteInput{ID: "ideas/n4-03"}, "Superseded" })
	change("dismiss", 2, nil)
	if got := names(); !slices.Equal(got, []string{"ideas/n4-01", "ideas/n4-00"}) {
		t.Errorf("after withdrawing one and dismissing one: %q", got)
	}

	// Accepting starts nothing, nor does a start that fails.
	p := change("accept", 1, nil)
	if s := f.row(id).Sidebar; len(s.Proposals) != 1 || len(s.Work) != 0 {
		t.Fatalf("%+v", s)
	}
	call(t, f.srv, "POST", "/v1/workstreams", map[string]string{"path": "ideas/n4-01", "acceptedVersion": "stale"}, 409, nil)
	if s := f.row(id).Sidebar; len(s.Work) != 0 || s.Through != nil {
		t.Fatalf("%+v", s)
	}
	call(t, f.srv, "POST", "/v1/workstreams", map[string]string{"path": "ideas/n4-01", "acceptedVersion": p.Version}, 201, nil)
	f.settled("ideas/n4-01")
	s := f.row(id).Sidebar
	if len(s.Proposals) != 1 || len(s.Work) != 1 || s.Work[0].WS != "ideas/n4-01" || s.Work[0].State != "running" || s.Through == nil {
		t.Fatalf("%+v", s)
	}
	f.dismiss(id, "k", s.Through)
	if s := f.row(id).Sidebar; len(s.Proposals) != 1 || len(s.Work) != 0 || s.Through != nil {
		t.Fatalf("dismissing took a proposal, or left the start: %+v", s)
	}
	f.question("ideas/n4-01", QuestionSpec{ID: "Q-1", Kind: "failed", Text: "Retry the push?", Options: []string{"Retry"}})
	if n := f.row(id).Sidebar.Need; n == nil || n.Text != "Retry the push?" {
		t.Errorf("what it started needs him: %+v", n)
	}

	// One from before versions were kept has no time, and none is made up.
	if _, err := f.r.Store.db.ExecContext(ctx, `DELETE FROM proposal_versions WHERE proposal=(SELECT max(seq) FROM conversation_proposals WHERE conversation=?)`, many[12]); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f = openWatchFixture(t, db, play)
	list := f.row(many[12]).Sidebar.Proposals
	if len(list) != 3 || slices.ContainsFunc(list, func(p sidebarProposal) bool { return p.At == "" || p.Slot == 11 }) {
		t.Errorf("%+v", list)
	}
	if _, err := f.r.Store.db.ExecContext(ctx, `DELETE FROM proposal_versions`); err != nil {
		t.Fatal(err)
	}
	if list := f.row(many[1]).Sidebar.Proposals; len(list) != 1 || list[0].At != "" {
		t.Errorf("%+v", list)
	}
}

// Turns from before fab kept updates, or what each was told, are listed as
// they would have been.
func TestMigrateUpdates(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	play := func(p *playedTurn) string { return fmt.Sprintf("Reply %d.", p.n) }
	f := openWatchFixture(t, db, play)
	f.start("a/x")
	id := f.say("", "go")
	f.ended(id, 1)
	for n := 2; n <= 3; n++ {
		f.wake(id, "a/x", fmt.Sprintf("watch/%d", n))
		f.ended(id, n)
	}
	want, _ := json.Marshal(f.lists(id, "as they ended", "2 a/x done", "3 a/x done"))
	for what, sql := range map[string]string{
		"none kept": `DROP TABLE conversation_updates`,
		"with a summary of the reply": `
			ALTER TABLE conversation_updates ADD COLUMN text TEXT NOT NULL DEFAULT '';
			ALTER TABLE conversation_updates ADD COLUMN next TEXT NOT NULL DEFAULT '';
			ALTER TABLE conversation_updates ADD COLUMN joined INTEGER NOT NULL DEFAULT 0;
			UPDATE conversation_updates SET text='Reply.',items='[{"kind":"watch","workstream":"a/x","label":"finished","phase":"done"}]'`,
	} {
		if _, err := f.r.Store.db.Exec(sql); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			f.stop()
			f = openWatchFixture(t, db, play)
			if got, _ := json.Marshal(f.row(id).Sidebar); string(got) != string(want) {
				t.Fatalf("%s: %s\nwant %s", what, got, want)
			}
		}
	}
	f.wake(id, "a/x", "watch/4")
	f.ended(id, 4)
	f.lists(id, "a new one", "2 a/x done", "3 a/x done", "4 a/x done")
}

// The list is read whole on every change. A long night in every one of many
// conversations is still a few queries, and a few bytes a line.
func TestSidebarBusyList(t *testing.T) {
	const threads, turns = 40, 60
	f := newWatchFixture(t, func(p *playedTurn) string { return "ok" })
	f.start("a/x")
	ctx := t.Context()
	st := f.r.Store
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := f.say("", "go")
	f.ended(id, 1)
	f.wake(id, "a/x", "watch/2")
	f.ended(id, 2)
	// Its second turn, with a reply as long as they get, over and over.
	exec(`UPDATE conversation_turns SET output=json_array(json_object('role','ASSISTANT','blocks',json_array(json_object('kind','TEXT','text',?)))) WHERE turn=2`, strings.Repeat("private ", 5000))
	columns := func(table string, set map[string]string) (string, string) {
		var names, values []string
		if err := each(ctx, st.db, func(rows *sql.Rows) error {
			var name string
			err := rows.Scan(&name)
			names = append(names, name)
			if v, ok := set[name]; ok {
				name = v
			}
			values = append(values, name)
			return err
		}, `SELECT name FROM pragma_table_info(?)`, table); err != nil {
			t.Fatal(err)
		}
		return strings.Join(names, ","), strings.Join(values, ",")
	}
	copies := `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) `
	more := func(table, key string) {
		names, values := columns(table, map[string]string{"turn": "turn+n.i"})
		exec(copies+`INSERT INTO `+table+`(`+names+`) SELECT `+values+` FROM `+table+`,n WHERE turn=2`, turns-1)
		names, values = columns(table, map[string]string{key: key + "||'-'||n.i"})
		exec(copies+`INSERT INTO `+table+`(`+names+`) SELECT `+values+` FROM `+table+`,n`, threads-1)
	}
	more("conversation_turns", "id")
	more("conversation_updates", "conversation")

	list, err := st.threads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.sidebars(ctx, list)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rows)
	total := 0
	for _, s := range rows {
		total += updateCount(s)
	}
	if total != threads*turns {
		t.Fatalf("%d updates, want %d", total, threads*turns)
	}
	if perLine := len(raw) / total; perLine > 200 || strings.Contains(string(raw), "private") {
		t.Errorf("%d bytes a line", perLine)
	}
	began := time.Now()
	const reads = 5
	for range reads {
		if _, err := st.sidebars(ctx, list); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d updates: %d bytes, %s a read", total, len(raw), time.Since(began)/reads)
}
