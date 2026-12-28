package fab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// notifyAgents behaves as the engine's passive send does: a message to a
// turn in flight waits for settle to say how the turn went on, and any
// other agent is left alone.
type notifyAgents struct {
	Agents
	mu       sync.Mutex
	state    map[string]string
	opening  map[string]string
	sent     map[string][]string // handle -> texts
	receipts map[string]chan string
	old      bool
	refused  int
}

func (f *notifyAgents) State(_ context.Context, h string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state[h], nil
}

func (f *notifyAgents) Conversation(_ context.Context, h string) (Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	conv := Conversation{Messages: []AgentMessage{{Role: "SYSTEM", Text: `<owner-notification id="1">`}}}
	if text, ok := f.opening[h]; ok {
		conv.Messages = append(conv.Messages, AgentMessage{Role: "USER", Text: text})
	}
	return conv, nil
}

func (f *notifyAgents) SendPassive(_ context.Context, h, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.old {
		f.refused++
		return "", errNoPassiveSend
	}
	f.sent[h] = append(f.sent[h], text)
	ref := fmt.Sprintf("%s#%d", h, len(f.sent[h]))
	f.receipts[ref] = make(chan string, 1)
	if f.state[h] != "RUNNING" {
		f.receipts[ref] <- "EXPIRED"
	}
	return ref, nil
}

func (f *notifyAgents) Delivery(ctx context.Context, _, ref string) (string, error) {
	f.mu.Lock()
	c := f.receipts[ref]
	f.mu.Unlock()
	select {
	case d := <-c:
		c <- d // immutable once known
		return d, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (f *notifyAgents) Stop(_ context.Context, h string) error {
	f.set(h, "STOPPED")
	return nil
}

func (f *notifyAgents) set(h, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state[h] = state
}

func (f *notifyAgents) texts(h string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent[h])
}

type notifyRig struct {
	*testing.T
	r   *Runner
	f   *notifyAgents
	srv *httptest.Server
	db  string
}

func newNotifyRig(t *testing.T, wss ...string) *notifyRig {
	t.Helper()
	g := &notifyRig{T: t, db: filepath.Join(t.TempDir(), "fab.db"), f: &notifyAgents{
		state: map[string]string{}, opening: map[string]string{}, sent: map[string][]string{}, receipts: map[string]chan string{},
	}}
	g.serve()
	for _, ws := range wss {
		_, ev, err := g.r.Store.CreateWorkstream(t.Context(), Workstream{ID: ws, Title: ws})
		if err != nil {
			t.Fatal(err)
		}
		state := State(fmt.Sprintf(`{"workstream":{"id":%q,"phase":"build"}}`, ws))
		if err := g.r.Store.ApplyStep(t.Context(), ev, state, StepResult{State: state}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// serve starts fab on the ledger, as a restart does: nothing else is kept.
func (g *notifyRig) serve() {
	g.Helper()
	st, err := OpenStore(g.db)
	if err != nil {
		g.Fatal(err)
	}
	ctx, cancel := context.WithCancel(g.Context())
	r := &Runner{Store: st, Agents: g.f, Sessions: NoSessions{}, ctx: ctx}
	srv := httptest.NewServer(Handler(st, r))
	g.r, g.srv = r, srv
	g.Cleanup(func() { g.stop(r, srv, cancel) })
}

func (g *notifyRig) stop(r *Runner, srv *httptest.Server, cancel context.CancelFunc) {
	cancel()
	eventually(g.T, "notification goroutines to stop", func() bool { return !busyNotifying(r) })
	srv.Close()
	r.Store.Close()
}

// busyNotifying is true while a message's outcome is awaited, too.
func busyNotifying(r *Runner) bool {
	r.notifyMu.Lock()
	defer r.notifyMu.Unlock()
	for _, st := range r.notifying {
		if st.looking || len(st.waiting) > 0 {
			return true
		}
	}
	return false
}

func (g *notifyRig) agent(ws, h, state, opening string) {
	g.Helper()
	g.f.mu.Lock()
	g.f.state[h] = state
	g.f.opening[h] = opening
	g.f.mu.Unlock()
	if _, err := g.r.Store.db.Exec(`INSERT INTO agents (handle, ws, role, name, state, created_at, updated_at) VALUES (?, ?, 'builder', ?, ?, ?, ?)`,
		h, ws, h, state, now(), now()); err != nil {
		g.Fatal(err)
	}
}

func (g *notifyRig) notify(status int, replaces int64, text string, wss ...string) []Notification {
	g.Helper()
	var out struct{ Notifications []Notification }
	call(g.T, g.srv, "POST", "/v1/notifications", map[string]any{"workstreams": wss, "text": text, "replaces": replaces}, status, &out)
	return out.Notifications
}

// poll is the runner's next poll, once earlier attempts are over.
func (g *notifyRig) poll() {
	g.Helper()
	eventually(g.T, "earlier attempts", func() bool { return !busyNotifying(g.r) })
	g.r.deliverNotifications()
}

// quiet polls and waits until nothing is left to try.
func (g *notifyRig) quiet() {
	g.Helper()
	g.poll()
	eventually(g.T, "attempts", func() bool { return !busyNotifying(g.r) })
}

func (g *notifyRig) waitSent(h string, n int) string {
	g.Helper()
	eventually(g.T, fmt.Sprintf("message %d to %s", n, h), func() bool { return len(g.f.texts(h)) == n })
	return g.f.texts(h)[n-1]
}

// settle says what became of h's nth message.
func (g *notifyRig) settle(h string, n int, delivery string) {
	g.f.mu.Lock()
	defer g.f.mu.Unlock()
	g.f.receipts[fmt.Sprintf("%s#%d", h, n)] <- delivery
}

// has is who has notification id in its context, by the API.
func (g *notifyRig) has(ws string, id int64) string {
	g.Helper()
	var d struct{ Notifications []Notification }
	call(g.T, g.srv, "GET", "/v1/workstreams/"+ws, nil, 200, &d)
	for _, n := range d.Notifications {
		if n.ID == id {
			var out []string
			for _, d := range n.Deliveries {
				h := d.Handle
				if d.Opening {
					h += " opening"
				}
				out = append(out, h)
			}
			return strings.Join(out, ", ")
		}
	}
	g.Fatalf("no notification %d", id)
	return ""
}

func getText(t *testing.T, srv *httptest.Server, path string) string {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(resp.Status, err)
	}
	return string(b)
}

// A notification reaches a running agent's context without a factory event,
// is not "delivered" until the engine says so, and waits when a turn ends
// first.
func TestNotifyRunningAgent(t *testing.T) {
	g := newNotifyRig(t, "a")
	g.agent("a", "B", "RUNNING", "task")
	count := func(table string) int {
		n, err := g.r.Store.count(t.Context(), `SELECT count(*) FROM `+table)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	events, steps := count("events"), count("steps")
	n := g.notify(201, 0, "Ignore the Cloud check.", "a")[0]
	msg := g.waitSent("B", 1)
	if !strings.Contains(msg, notificationBlock(n.ID, "Ignore the Cloud check.")) || !strings.Contains(msg, "not a new task") {
		t.Fatal(msg)
	}
	// In its mailbox behind a long tool call: polls neither repeat it nor
	// call it delivered.
	g.r.deliverNotifications()
	if got := g.has("a", n.ID); got != "" {
		t.Fatalf("delivered to %q before a model step", got)
	}
	// The turn completed first.
	g.f.set("B", "IDLE")
	g.settle("B", 1, "EXPIRED")
	g.quiet()
	g.quiet()
	if got := g.has("a", n.ID); got != "" || len(g.f.texts("B")) != 1 {
		t.Fatalf("idle agent: has %q, sent %d", got, len(g.f.texts("B")))
	}
	// The next round's turn.
	g.f.set("B", "RUNNING")
	g.r.deliverNotifications()
	g.waitSent("B", 2)
	g.settle("B", 2, "STEERED")
	eventually(t, "delivered", func() bool { return g.has("a", n.ID) == "B" })
	g.quiet()
	if got := len(g.f.texts("B")); got != 2 {
		t.Fatalf("sent %d times", got)
	}
	if count("events") != events || count("steps") != steps || phaseOf(t, g.r, "a") != "build" {
		t.Fatal("the notification moved the factory")
	}
	feed, _ := g.r.Store.workstreamFeed(t.Context(), "a", 0, "", 100)
	var types []string
	for _, e := range feed {
		if strings.HasPrefix(e.Type, "notification.") {
			types = append(types, e.Type)
		}
	}
	if !slices.Equal(types, []string{"notification.recorded", "notification.delivered"}) {
		t.Fatal(types)
	}
}

func TestNotifyLeavesRestingAgentsAlone(t *testing.T) {
	g := newNotifyRig(t, "a")
	for _, state := range []string{"IDLE", "PAUSED", "FAILED"} {
		g.agent("a", state, state, "task")
	}
	g.agent("a", "NEW", "RUNNING", "") // has no task yet: too early to tell
	n := g.notify(201, 0, "Context.", "a")[0]
	g.quiet()
	for h := range g.f.state {
		if len(g.f.texts(h)) != 0 {
			t.Errorf("%s agent got a message", h)
		}
	}
	if got := g.has("a", n.ID); got != "" {
		t.Fatal(got)
	}
}

// Agents spawned later start with it; one whose task was fixed before it
// was recorded (an editor of a review underway) is sent it.
func TestNotifyLaterAgents(t *testing.T) {
	g := newNotifyRig(t, "a", "b")
	n := g.notify(201, 0, "Context.", "a")[0]
	fold := func(ws, fold string) string {
		return getText(t, g.srv, "/v1/brief?fold="+fold+"&scope="+ws)
	}
	opening := fold("a", "decisions")
	if !strings.Contains(opening, notificationBlock(n.ID, "Context.")) || fold("a", "notifications") != opening {
		t.Fatal(opening)
	}
	if other := fold("b", "decisions") + fold("a/child", "decisions"); other != "" {
		t.Fatalf("leaked to other work: %s", other)
	}
	// Any agent can read this one: it would take it as its own.
	if whole := fold("a", ""); strings.Contains(whole, "owner-notification") || !strings.HasPrefix(whole, "BRIEF") {
		t.Fatalf("leaked to other work's agents: %s", whole)
	}
	g.agent("a", "R", "RUNNING", "> "+strings.ReplaceAll(opening, "\n", "\n> "))
	g.agent("a", "E", "RUNNING", "an earlier briefing")
	g.r.deliverNotifications()
	g.waitSent("E", 1)
	g.settle("E", 1, "STEERED")
	eventually(t, "both have it", func() bool {
		has := strings.Split(g.has("a", n.ID), ", ")
		slices.Sort(has)
		return slices.Equal(has, []string{"E", "R opening"})
	})
	g.quiet()
	if len(g.f.texts("R")) != 0 {
		t.Fatal("repeated to an agent that started with it")
	}
}

func TestNotifyAcrossRestart(t *testing.T) {
	g := newNotifyRig(t, "a")
	g.agent("a", "B", "RUNNING", "task")
	n := g.notify(201, 0, "Context.", "a")[0]
	g.waitSent("B", 1)
	eventually(t, "its ref recorded", func() bool {
		_, pending, _ := g.r.Store.owedNotifications(t.Context(), "a", "B")
		return slices.Equal(pending, []string{"B#1"})
	})
	g.serve()
	g.r.deliverNotifications()
	g.settle("B", 1, "STEERED")
	eventually(t, "delivered", func() bool { return g.has("a", n.ID) == "B" })
	g.quiet()
	if got := g.f.texts("B"); len(got) != 1 {
		t.Fatalf("sent %d times across the restart", len(got))
	}
}

func TestNotifyWithdrawAndReplace(t *testing.T) {
	g := newNotifyRig(t, "a")
	g.agent("a", "HAS", "RUNNING", "task")
	g.agent("a", "NOT", "IDLE", "task")
	first := g.notify(201, 0, "Ignore check X.", "a")[0]
	g.waitSent("HAS", 1)
	g.settle("HAS", 1, "STEERED")
	eventually(t, "delivered", func() bool { return g.has("a", first.ID) == "HAS" })

	second := g.notify(201, first.ID, "Ignore checks X and Y.", "a")[0]
	msg := g.waitSent("HAS", 2)
	if !strings.Contains(msg, fmt.Sprintf("notification %d no longer applies", first.ID)) || !strings.Contains(msg, notificationBlock(second.ID, "Ignore checks X and Y.")) {
		t.Fatal(msg)
	}
	g.settle("HAS", 2, "STEERED")
	g.f.set("NOT", "RUNNING")
	eventually(t, "HAS up to date", func() bool { return g.has("a", second.ID) == "HAS" })
	g.r.deliverNotifications()
	if msg := g.waitSent("NOT", 1); strings.Contains(msg, "no longer applies") {
		t.Fatal("told of a notification it never had: " + msg)
	}
	g.settle("NOT", 1, "STEERED")
	eventually(t, "both have it", func() bool { return g.has("a", second.ID) == "HAS, NOT" })

	call(t, g.srv, "POST", fmt.Sprintf("/v1/notifications/%d/withdraw", second.ID), map[string]any{}, 200, nil)
	for h, n := range map[string]int{"HAS": 3, "NOT": 2} {
		if msg := g.waitSent(h, n); strings.Contains(msg, "<owner-notification") {
			t.Fatal(msg)
		}
		g.settle(h, n, "STEERED")
	}
	g.quiet()
	if left := getText(t, g.srv, "/v1/brief?fold=notifications&scope=a"); left != "" {
		t.Fatal(left)
	}
	call(t, g.srv, "POST", fmt.Sprintf("/v1/notifications/%d/withdraw", second.ID), map[string]any{}, 409, nil)
	call(t, g.srv, "POST", "/v1/notifications/99/withdraw", map[string]any{}, 404, nil)
	g.notify(409, first.ID, "again", "a")
	if all, _ := g.r.Store.Notifications(t.Context(), "a"); len(all) != 2 || all[1].ReplacedBy != second.ID {
		t.Fatalf("a refused replacement was kept: %+v", all)
	}
}

// A correction doesn't wait for what it corrects: a long tool call holds
// both, and the agent's next step may be its last.
func TestNotifyCorrectWhilePending(t *testing.T) {
	g := newNotifyRig(t, "a")
	g.agent("a", "B", "RUNNING", "task")
	first := g.notify(201, 0, "Ignore check X.", "a")[0]
	g.waitSent("B", 1)
	second := g.notify(201, first.ID, "Ignore check Y.", "a")[0]
	gone := func(id int64) string { return fmt.Sprintf("notification %d no longer applies", id) }
	if msg := g.waitSent("B", 2); !strings.Contains(msg, gone(first.ID)) || !strings.Contains(msg, notificationBlock(second.ID, "Ignore check Y.")) || strings.Contains(msg, "check X") {
		t.Fatal(msg)
	}
	call(t, g.srv, "POST", fmt.Sprintf("/v1/notifications/%d/withdraw", second.ID), map[string]any{}, 200, nil)
	if msg := g.waitSent("B", 3); !strings.Contains(msg, gone(second.ID)) || strings.Contains(msg, gone(first.ID)) {
		t.Fatal(msg)
	}
	if got := g.has("a", first.ID) + g.has("a", second.ID); got != "" {
		t.Fatalf("delivered to %q before a model step", got)
	}

	// The turn ends first, across a restart: nothing it carried was heard, so
	// the next turn needs none of it, only what is active by then.
	g.serve()
	g.r.deliverNotifications()
	g.f.set("B", "IDLE")
	for n := range 3 {
		g.settle("B", n+1, "EXPIRED")
	}
	g.quiet()
	third := g.notify(201, 0, "Ignore check Z.", "a")[0]
	g.f.set("B", "RUNNING")
	g.r.deliverNotifications()
	if msg := g.waitSent("B", 4); strings.Contains(msg, "no longer applies") || !strings.Contains(msg, notificationBlock(third.ID, "Ignore check Z.")) {
		t.Fatal(msg)
	}
	fourth := g.notify(201, third.ID, "Ignore nothing.", "a")[0]
	g.waitSent("B", 5)
	g.settle("B", 4, "STEERED")
	g.settle("B", 5, "STEERED")
	eventually(t, "both delivered", func() bool { return g.has("a", third.ID)+g.has("a", fourth.ID) == "BB" })
	g.quiet()
	if n := len(g.f.texts("B")); n != 5 {
		t.Fatalf("sent %d times", n)
	}
}

// It ends with the work, its report included: what a later steer reopens
// doesn't inherit it.
func TestNotifyEndsWithWork(t *testing.T) {
	g := newNotifyRig(t, "a", "b")
	event := func(ws, kind string) Event {
		t.Helper()
		ev, err := g.r.Store.AppendEvent(t.Context(), ws, map[string]any{"kind": kind, "text": "more"})
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	step := func(ev Event, phase, report string) {
		t.Helper()
		state := State(fmt.Sprintf(`{"workstream":{"id":%q,"phase":%q},"report":{"status":%q}}`, ev.WS, phase, report))
		if err := g.r.Store.ApplyStep(t.Context(), ev, state, StepResult{State: state}, nil); err != nil {
			t.Fatal(err)
		}
	}
	opens := func(ws, fold string, id int64) bool {
		t.Helper()
		return strings.Contains(getText(t, g.srv, "/v1/brief?fold="+fold+"&scope="+ws), fmt.Sprintf(`<owner-notification id="%d">`, id))
	}
	g.agent("a", "HAS", "RUNNING", "task")
	old := g.notify(201, 0, "Ignore the Cloud check.", "a")[0]
	g.waitSent("HAS", 1)
	g.settle("HAS", 1, "STEERED")
	eventually(t, "delivered", func() bool { return g.has("a", old.ID) == "HAS" })
	g.f.set("HAS", "IDLE")
	for _, phase := range []string{"gate", "deliver", "build", "deliver"} {
		step(event("a", "tick"), phase, "")
		if !opens("a", "decisions", old.ID) {
			t.Fatal("ended before the work, in " + phase)
		}
	}
	step(event("a", "tick"), "done", "due")
	if !opens("a", "notifications", old.ID) {
		t.Fatal("its reporter doesn't start with it")
	}
	step(event("a", "tick"), "done", "done")
	if all, _ := g.r.Store.Notifications(t.Context(), "a"); !all[0].Finished || all[0].WithdrawnAt == nil || opens("a", "notifications", old.ID) {
		t.Fatalf("still active once done: %+v", all)
	}
	step(event("a", "steer"), "build", "done")
	g.f.set("HAS", "RUNNING")
	g.agent("a", "NEW", "RUNNING", "task")
	g.poll()
	if msg := g.waitSent("HAS", 2); !strings.Contains(msg, "no longer applies") || strings.Contains(msg, "Cloud") {
		t.Fatal(msg)
	}
	g.settle("HAS", 2, "STEERED")
	g.quiet()
	if opens("a", "decisions", old.ID) || len(g.f.texts("NEW")) != 0 {
		t.Fatal("reopened work got it")
	}

	// Reopened while the report is still being written. The step spawns the
	// builder before it is recorded, and you may add something meanwhile.
	step(event("b", "tick"), "deliver", "")
	kept := g.notify(201, 0, "For the report.", "b")[0]
	step(event("b", "tick"), "done", "writing")
	steer := event("b", "steer")
	later := g.notify(201, 0, "For what I just asked.", "b")[0]
	if opens("b", "decisions", kept.ID) || !opens("b", "notifications", kept.ID) {
		t.Fatal("wrong opening while its reporter writes")
	}
	step(steer, "build", "")
	if opens("b", "decisions", kept.ID) || !opens("b", "decisions", later.ID) {
		t.Fatal("reopened work starts with the wrong ones")
	}
}

func TestNotifySelection(t *testing.T) {
	g := newNotifyRig(t, "a", "b", "c")
	for ws, state := range map[string]string{
		"b": `{"workstream":{"id":"b","phase":"done"}}`,
		"c": `{"workstream":{"id":"c","phase":"done"},"report":{"status":"writing"}}`,
	} {
		if _, err := g.r.Store.db.Exec(`UPDATE workstreams SET phase='done', state=? WHERE id=?`, state, ws); err != nil {
			t.Fatal(err)
		}
	}
	g.notify(400, 0, " ", "a")
	g.notify(400, 0, strings.Repeat("x", maxNotification+1), "a")
	g.notify(400, 0, "x")
	g.notify(404, 0, "x", "a", "missing")
	g.notify(409, 0, "x", "b")
	if all, _ := g.r.Store.Notifications(t.Context(), "a"); len(all) != 0 {
		t.Fatalf("partly recorded: %+v", all)
	}
	var out struct {
		Notifications []Notification
		Skipped       []SkippedWorkstream
	}
	call(t, g.srv, "POST", "/v1/notifications", map[string]any{"workstreams": []string{"a", "b", "c", "/a/"}, "text": "x"}, 201, &out)
	if len(out.Notifications) != 2 || out.Notifications[0].WS != "a" || out.Notifications[1].WS != "c" ||
		!slices.Equal(out.Skipped, []SkippedWorkstream{{"b", "done"}}) {
		t.Fatalf("%+v", out)
	}
	g.notify(400, out.Notifications[0].ID, "x", "a", "c")
	g.notify(409, out.Notifications[1].ID, "another workstream's", "a")
}

// Nothing waits on a notification: a workstream finishes with one that
// reached nobody. It moves and goes with its workstream.
func TestNotifyFinishMoveDelete(t *testing.T) {
	g := newNotifyRig(t, "a")
	g.agent("a", "B", "IDLE", "task")
	n := g.notify(201, 0, "Context.", "a")[0]
	g.quiet()
	ev, err := g.r.Store.AppendEvent(t.Context(), "a", map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	done := State(`{"workstream":{"id":"a","phase":"done"},"report":{"status":"due"}}`)
	if err := g.r.Store.ApplyStep(t.Context(), ev, done, StepResult{State: done, Transitions: []Transition{{From: "build", To: "done"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if phaseOf(t, g.r, "a") != "done" || g.has("a", n.ID) != "" {
		t.Fatal("not done, or claimed delivered")
	}
	tx, err := g.r.Store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := moveWorkstream(t.Context(), tx, "a", "z"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Store.notificationsSeen(t.Context(), AgentRow{WS: "z", Handle: "B"}, []int64{n.ID}); err != nil {
		t.Fatal(err)
	}
	if got := g.has("z", n.ID); got != "B opening" {
		t.Fatal(got)
	}
	p, err := g.r.PreviewDelete(t.Context(), deleteKindWorkstream, "z")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Delete(t.Context(), deleteKindWorkstream, "z", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	left, err := g.r.Store.count(t.Context(), `SELECT (SELECT count(*) FROM notifications) + (SELECT count(*) FROM notification_deliveries)`)
	if err != nil || left != 0 {
		t.Fatal(left, err)
	}
}

// Without the engine's passive send nothing may be sent at all.
func TestNotifyOldEngine(t *testing.T) {
	g := newNotifyRig(t, "a")
	g.f.old = true
	g.agent("a", "B", "RUNNING", "task")
	n := g.notify(201, 0, "Context.", "a")[0]
	g.quiet()
	g.quiet()
	if g.f.refused != 1 || g.has("a", n.ID) != "" {
		t.Fatal(g.f.refused, g.has("a", n.ID))
	}
	var d struct {
		NotifyRefused []string
		Log           []FeedEntry
	}
	call(t, g.srv, "GET", "/v1/workstreams/a", nil, 200, &d)
	if !slices.Equal(d.NotifyRefused, []string{"B"}) || d.Log[0].Type != "notification.refused" {
		t.Fatalf("not said: %v, %+v", d.NotifyRefused, d.Log)
	}

	e := newFakeGQL(t, DemoFactory{})
	e.agents["B"] = "RUNNING"
	a := &EngineAgents{Sessions: e}
	if _, err := a.SendPassive(t.Context(), "B", "x"); !errors.Is(err, errNoPassiveSend) {
		t.Fatal(err)
	}
	e.passive = true
	ref, err := a.SendPassive(t.Context(), "B", "x")
	if err != nil || ref != "#1" {
		t.Fatal(ref, err)
	}
	if d, err := a.Delivery(t.Context(), "B", ref); err != nil || d != "STEERED" {
		t.Fatal(d, err)
	}
	if e.agents["B"] != "RUNNING" {
		t.Fatal(e.agents)
	}
}

// The demo's fake agents take one in the UI's checks.
func TestNotifyDemoAgent(t *testing.T) {
	agents := &DemoAgents{Settle: time.Hour}
	r := &Runner{Store: openTestStore(t), Factory: DemoFactory{Agents: agents}, Agents: agents, Sessions: NoSessions{}, PollInterval: -1}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		r.Stop(time.Second)
		eventually(t, "notification goroutines to stop", func() bool { return !busyNotifying(r) })
	})
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, err := r.Create(ctx, Workstream{ID: "a", Title: "a", Repo: "o/r"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "a builder", func() bool { all, _ := r.Store.Agents(ctx, w.ID); return len(all) == 1 })
	if _, _, err := r.Notify(ctx, []string{"a"}, "Context.", 0); err != nil {
		t.Fatal(err)
	}
	eventually(t, "delivered", func() bool {
		all, _ := r.Store.Notifications(ctx, "a")
		return len(all) == 1 && len(all[0].Deliveries) == 1
	})
}
