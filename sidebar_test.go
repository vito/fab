package fab

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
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

func updateCount(s *sidebar) int {
	if s.Updates == nil {
		return 0
	}
	return s.Updates.Count
}

// The owner relies on this: after a night away the list tells the whole of
// it, however little the last thing was, and dismissing it clears that much
// and nothing else.
func TestSidebarOvernight(t *testing.T) {
	const turns, starts, notes = 19, 10, 36
	db := filepath.Join(t.TempDir(), "fab.db")
	started, noted := 0, 0
	play := func(p *playedTurn) string {
		if p.n == 1 {
			return "On it."
		}
		if started < starts {
			started++
			p.post("/v1/workstreams", map[string]any{"path": fmt.Sprintf("lantern/w%02d", started), "title": "W", "repo": "sample/atlas", "brief": "b"}, "it is next")
		}
		for range 2 {
			if noted < notes {
				noted++
				p.post("/v1/notes", map[string]any{"id": fmt.Sprintf("lantern/n%02d", noted), "kind": "TASK", "text": "x", "by": "AGENT"}, "it follows")
			}
		}
		if p.n == 20 {
			return "The small cleanup is done.\n\n**Next:** look over the open pull request.\n\n- a list"
		}
		return fmt.Sprintf("Turn %d went well. More follows.", p.n)
	}
	f := openWatchFixture(t, db, play)
	var d threadDetail
	call(t, f.srv, "POST", chats, map[string]any{"text": "Work through this tonight", "keepGoing": true}, 202, &d)
	id := d.Conversation.ID
	f.ended(id, 1)
	if s := f.row(id).Sidebar; s.Updates != nil || s.Through != nil || s.Need != nil || len(s.Work) != 0 {
		t.Fatalf("the owner's own turn is news: %+v", s)
	}
	for n := 2; n <= turns+1; n++ {
		f.wake(id, "lantern/w01", fmt.Sprintf("watch/%d", n))
		f.ended(id, n)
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
	u := c.Sidebar.Updates
	if u == nil || u.Count != turns || u.First != 2 || u.Since.Why != "wrote" || u.Since.At == "" || u.Actions["startWorkstream"] != starts || u.Actions["writeNote"] != notes {
		t.Fatalf("%+v", u)
	}
	if u.Text != "The small cleanup is done." || u.Next != "Look over the open pull request." || u.Latest.WS != "lantern/w01" {
		t.Errorf("%+v", u)
	}
	if len(u.Recent) != 4 || u.Recent[0].Turn != 20 || u.Recent[3].Turn != 17 || u.Recent[1].Text != "Turn 19 went well. More follows." {
		t.Errorf("%+v", u.Recent)
	}
	states := workStates(c.Sidebar)
	want := map[string]string{"lantern/w01": "merged", "lantern/w04": "merged", "lantern/w05": "done", "lantern/w07": "merge", "lantern/w08": "review", "lantern/w09": "question", "lantern/w10": "running"}
	for ws, state := range want {
		if states[ws] != state {
			t.Errorf("%s: %q, want %q", ws, states[ws], state)
		}
	}
	if len(states) != starts || len(c.Sidebar.Work) != starts {
		t.Errorf("%d workstreams on %d lines", len(states), len(c.Sidebar.Work))
	}
	if n := c.Sidebar.Need; n == nil || n.Kind != "answer" || n.Text != "Someone pushed. Review it?" {
		t.Errorf("%+v", n)
	}

	// Reading, reloading and a restart clear nothing. Dismissing does, and
	// changes nothing else.
	f.stop()
	f = openWatchFixture(t, db, play)
	c = f.row(id)
	if c.Sidebar.Updates.Count != turns {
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
	// Later news is all there is, and says since when.
	f.wake(id, "lantern/w07", "watch/later")
	f.ended(id, turns+2)
	s := f.row(id).Sidebar
	if s.Updates == nil || s.Updates.Count != 1 || s.Updates.First != turns+2 || s.Updates.Since.Why != "dismissed" || len(s.Work) != 1 || s.Work[0].WS != "lantern/w07" {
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
	if u := f.row(id).Sidebar.Updates; u.Text != "Both done." || u.First != 4 {
		t.Errorf("%+v", u)
	}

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

// A turn that failed is an update but no conclusion: the row keeps what was
// last concluded. Resumed, it is news again when it ends.
func TestSidebarFailedTurn(t *testing.T) {
	fail := true
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 3 && fail {
			return "FAIL"
		}
		return fmt.Sprintf("Reply %d.", p.n)
	})
	f.start("a/x")
	id := f.say("", "go")
	f.ended(id, 1)
	for n := 2; n <= 3; n++ {
		f.wake(id, "a/x", fmt.Sprintf("watch/%d", n))
		f.ended(id, n)
	}
	s := f.row(id).Sidebar
	if s.Need == nil || s.Need.Kind != "failed" || s.Updates.Count != 2 || s.Updates.Latest.State != "failed" || s.Updates.Text != "Reply 2." || s.Updates.Recent[0].Text != "" {
		t.Fatalf("%+v %+v", s.Need, s.Updates)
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
	if s := f.row(id).Sidebar; s.Need != nil || s.Updates == nil || s.Updates.Count != 1 || s.Updates.Text != "Recovered." {
		t.Fatalf("%+v", s)
	}
}

// A step that recovers, then the same pull request waiting twice, then
// merged: the wait is told once, and the merge is told.
func TestSidebarRepeatedWait(t *testing.T) {
	reply := map[int]string{1: "Watching.", 2: "The gate step failed and is being retried.", 3: "Review passed. It is waiting for your merge.",
		4: "Nothing has changed.", 5: "It merged. Nothing is left."}
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		return reply[p.n]
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	f.refuse("a/x", "a hiccup")
	f.refuse("a/x", "a hiccup")
	f.ended(id, 2)
	f.play("a/x", played{})
	f.cleared("a/x")
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	f.ended(id, 3)
	if s := f.row(id).Sidebar; workStates(s)["a/x"] != "merge" || s.Updates.Text != reply[3] || s.Updates.Again != 0 {
		t.Fatalf("%+v", s)
	}
	// Out of the wait and back, with the same review and pull request.
	f.do("a/x", played{To: []string{"build"}})
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	f.ended(id, 4)
	s := f.row(id).Sidebar
	if s.Updates.Text != reply[3] || s.Updates.Again != 1 || s.Updates.Count != 3 || len(s.Work) != 1 {
		t.Fatalf("%+v %+v", s.Updates, s.Work)
	}
	f.do("a/x", played{To: []string{"done"}, Reason: "merged", Set: map[string]any{"prs": []any{pull(1, "MERGED", false, "owned")}}})
	f.ended(id, 5)
	s = f.row(id).Sidebar
	if s.Updates.Text != reply[5] || s.Updates.Again != 0 || workStates(s)["a/x"] != "merged" || s.Need != nil {
		t.Fatalf("%+v %+v", s.Updates, s.Work)
	}
}

// A reply that can't be summed up still outdates the one before it, a retry
// is no repeat of the turn that failed, and neither is switching Keep going.
func TestSidebarLatestReply(t *testing.T) {
	reply := map[int]string{}
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		return cmp.Or(reply[p.n], "ok")
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	says := func(n int, text, about string, again int) {
		t.Helper()
		f.ended(id, n)
		if u := f.row(id).Sidebar.Updates; u.Text != text || u.Latest.Label != about || u.Again != again {
			t.Fatalf("turn %d: %+v", n, u)
		}
	}
	reply[2] = "Review passed. It is waiting for your merge."
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	says(2, reply[2], "was waiting for your merge", 0)
	reply[3] = "## Still\n\n- waiting"
	f.do("a/x", played{To: []string{"build"}})
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	says(3, reply[2], "was waiting for your merge", 1)

	// Another pull request: the turn fails, and its retry concludes.
	reply[4], reply[5] = "FAIL", "Review found a risk."
	f.do("a/x", played{To: []string{"build"}})
	wait := mergeWait(2, "gate", "deliver")
	wait.Set["prs"] = []any{pull(2, "OPEN", false, "owned")}
	f.do("a/x", wait)
	says(4, reply[2], "was waiting for your merge", 1)
	call(t, f.srv, "POST", chats+"/"+id+"/retry", map[string]any{"failedAt": f.detail(id).Conversation.UpdatedAt}, 202, nil)
	says(5, reply[5], "was waiting for your merge", 0)

	reply[6] = "## Merged\n\n- the export"
	f.do("a/x", played{To: []string{"done"}, Reason: "merged", Set: map[string]any{"prs": []any{pull(1, "MERGED", false, "owned")}}})
	says(6, "", "", 0)
	if u := f.row(id).Sidebar.Updates; u.Latest.WS != "a/x" || u.Latest.Phase != "done" {
		t.Fatalf("%+v", u)
	}

	reply[7], reply[8] = "I take on a/x.", "And now a/y."
	f.keepGoing(id, true)
	says(7, reply[7], "Keep going enabled", 0)
	f.keepGoing(id, false)
	f.keepGoing(id, true)
	says(8, reply[8], "Keep going enabled", 0)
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
// workstreams there are: neither hides the other, nor says it again.
func TestSidebarNewsBesideNeed(t *testing.T) {
	reply := map[int]string{1: "Watching both.", 2: "The push of a/x failed.", 3: "The export merged.", 4: "Now its build failed.",
		5: "I’ll carry on.", 6: "I started a/new meanwhile."}
	f := newWatchFixture(t, func(p *playedTurn) string {
		switch p.n {
		case 1:
			p.watch("a/x", "see it through")
			p.watch("a/y", "see it through")
		case 6:
			p.post("/v1/workstreams", map[string]any{"path": "a/new", "title": "New", "repo": "sample/atlas", "brief": "b"}, "it can go on")
		}
		return reply[p.n]
	})
	f.start("a/x")
	f.start("a/y")
	id := f.say("", "see both through")
	f.ended(id, 1)
	says := func(what, need, text string, told bool, count int) {
		t.Helper()
		s := f.row(id).Sidebar
		got := ""
		if s.Need != nil {
			got = s.Need.Text
		}
		if u := s.Updates; got != need || u == nil || u.Text != text || u.Told != told || u.Count != count || u.Again != 0 {
			t.Fatalf("%s: need %q, %+v", what, got, u)
		}
	}
	ask := func(id, text string) string {
		t.Helper()
		return f.question("a/x", QuestionSpec{ID: id, Kind: "failed", Text: text, Options: []string{"Retry", "Leave it"}})
	}
	q := ask("Q-1", "Retry the push?")
	f.ended(id, 2)
	says("only the question", "Retry the push?", reply[2], true, 1)
	f.do("a/y", played{To: []string{"gate", "done"}})
	f.ended(id, 3)
	says("other news after it", "Retry the push?", reply[3], false, 2)
	f.answer(q, "Retry")
	says("answered", "", reply[3], false, 2)
	q = ask("Q-2", "Retry the build?")
	f.ended(id, 4)
	says("other news before it", "Retry the build?", reply[3], false, 3)

	f.dismiss(id, "k", f.row(id).Sidebar.Through)
	if s := f.row(id).Sidebar; s.Updates != nil || s.Need == nil || s.Need.Text != "Retry the build?" {
		t.Fatalf("dismissed: %+v", s)
	}
	f.answer(q, "Retry")
	f.keepGoing(id, true)
	f.ended(id, 5)
	ask("Q-3", "Retry the merge?")
	f.ended(id, 6)
	says("what the chief did about it is news", "Retry the merge?", reply[6], false, 2)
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
			call(t, f.srv, "POST", chats+"/"+id+"/proposals", proposalRequest{Turn: 1, Note: NoteInput{ID: fmt.Sprintf("ideas/n%d-%02d", n, i), Kind: "TASK", Text: "Idea", Labels: []string{"repo:sample/atlas"}}}, 200, nil)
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

// Turns from before fab kept updates are listed as they would have been.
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
	want, _ := json.Marshal(f.row(id).Sidebar)
	if _, err := f.r.Store.db.Exec(`DROP TABLE conversation_updates`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.stop()
		f = openWatchFixture(t, db, play)
		if got, _ := json.Marshal(f.row(id).Sidebar); string(got) != string(want) {
			t.Fatalf("%s\nwant %s", got, want)
		}
	}
}

func TestGist(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("Ten words of it are here to fill the line. ", 12))
	for _, c := range []struct{ reply, text, next string }{
		{"Done. It *works*.", "Done. It works.", ""},
		{"## Status\n\n- one\n- two\n\nThe [parser](https://x.example/a_b) keeps `a_b` and __all__.\n\nMore.", "The parser keeps a_b and __all__.", ""},
		{"```\ncode\n\nstill code\n```\n\nAfter it.", "After it.", ""},
		{"First\nline.\n\n**Next:** answer the two *questions*.\n\nNext: not this.", "First line.", "Answer the two questions."},
		{"**Recommendation**: merge it", "", "Merge it"},
		{"| a | b |\n|---|---|\n\n> quoted\n\n1. one", "", ""},
		{"", "", ""},
		{"Two things happened.\n- Tiles merged\n- Storage merged", "Two things happened.", ""},
		{"Wrapped, since\n2025. Then more.", "Wrapped, since 2025. Then more.", ""},
		{"Done.\n\n**Next steps:**\n- merge the battery\n  change\n- Try the trial build", "Done.", "Merge the battery change"},
		{"Done.\n\nNext steps:\n\n1. [ ] merge it\n2. rest\n\nMore.", "Done.", "Merge it"},
		{"**Next:** merge it.\n- a detail", "", "Merge it."},
		{"Next:\n\n| a |\n\nAfter it.", "After it.", ""},
		{"Two things happened:\n- Tiles merged\n- Storage merged", "Two things happened: Tiles merged", ""},
		{"Here’s where things stand:\n1. Tiles merged\n2. Storage failed", "Here’s where things stand: Tiles merged", ""},
		{"**Two things happened:**\n\n- [x] #201 *merged*\n  overnight\n- rest\n\nMore.\n\nNext: look.", "Two things happened: #201 merged overnight", "Look."},
		{"The export merged. It changed:\n\n| a | b |", "The export merged.", ""},
		{"Results:\n\n| a |\n\nAll merged.", "All merged.", ""},
		{"Results:\n- ![shot](x.png)\n- ok", "", ""},
		{"Results:\n- Tiles:\n  - merged", "", ""},
		{"Still open:\n\n**Next steps:**\n- merge it\n- try it", "", "Merge it"},
	} {
		if text, next := gist(c.reply); text != c.text || next != c.next {
			t.Errorf("%q: %q, %q", c.reply, text, next)
		}
	}
	if text, _ := gist(long); !strings.HasSuffix(text, "line.") || utf8.RuneCountInString(text) > maxGist {
		t.Errorf("%q", text)
	}
	if text, _ := gist("Two things happened:\n- " + strings.Repeat("word ", 80)); !strings.HasPrefix(text, "Two things happened: word") || !strings.HasSuffix(text, "word…") || utf8.RuneCountInString(text) > maxGist+1 {
		t.Errorf("%q", text)
	}
	if text, _ := gist(strings.Repeat("é", 400)); utf8.RuneCountInString(text) != maxGist+1 || !utf8.ValidString(text) {
		t.Errorf("%q", text)
	}
	if text, _ := gist(strings.Repeat("word, ", 80)); !strings.HasSuffix(text, "word…") {
		t.Errorf("%q", text)
	}
}

// What the chief thinks, or asks of its tools, is never listed.
func TestLastReply(t *testing.T) {
	out := []AgentMessage{textMessage("ASSISTANT", "Public."), textMessage("USER", "a question"),
		{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "THINKING", Text: "private"}}}}
	if got := lastReply(out); got != "Public." {
		t.Errorf("%q", got)
	}
}
