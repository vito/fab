package fab

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPaths(t *testing.T) {
	for _, p := range []string{"fab", "fab/intake", "fab/intake/triage-box", "dagger/v0.19.1/x_y"} {
		if err := ValidPath(p); err != nil {
			t.Errorf("ValidPath(%q): %v", p, err)
		}
	}
	for _, p := range []string{"", "Fab", "fab//x", "fab/x/", "/fab", "fab/-x", "fab/x--y", "fab/x y", "fab/../x", "fab/.x", "Q-18"} {
		if ValidPath(p) == nil {
			t.Errorf("ValidPath(%q) accepted it", p)
		}
	}
	if err := ValidWorkstreamPath("fab/notes/dogfood"); err != nil {
		t.Error(err)
	}
	// A branch of fab/x is fab/fab/x/1-core: a child named like it clashes.
	if ValidWorkstreamPath("fab/x/1-core") == nil || ValidWorkstreamPath("fab/2-x") == nil {
		t.Error("a workstream segment like a branch's was accepted")
	}
	if ValidWorkstreamPath("fab/v2/x") != nil || ValidWorkstreamPath("fab/2024") != nil {
		t.Error("digits without a dash are fine")
	}
	if ScopeOf("fab/intake/repo-discovery") != "fab/intake" || ScopeOf("fab") != "" {
		t.Error("ScopeOf")
	}
	if !InScope("fab/a/b", "fab/a") || !InScope("fab/a", "fab/a") || InScope("fab/ab", "fab/a") || !InScope("x", "") {
		t.Error("InScope")
	}
	if got := Ancestors("fab/a/b"); !slices.Equal(got, []string{"fab/a", "fab"}) {
		t.Errorf("Ancestors: %v", got)
	}
	if wsFile("fab/a/b") != "fab~a~b" || wsFromFile("fab~a~b") != "fab/a/b" || wsFile("legacy-id") != "legacy-id" {
		t.Error("wsFile")
	}
}

// at makes a note created at minute m.
func at(m int) time.Time { return time.Date(2026, 1, 1, 0, m, 0, 0, time.UTC) }

func q(id string, blocking bool, m int, blockedBy ...string) Note {
	return Note{ID: id, Kind: "QUESTION", Status: "OPEN", Text: id, Blocking: blocking, BlockedBy: blockedBy, CreatedAt: at(m)}
}

func task(id string, blockedBy ...string) Note {
	return Note{ID: id, Kind: "TASK", Status: "OPEN", Text: id, BlockedBy: blockedBy}
}

func TestExplicitWaits(t *testing.T) {
	notes := []Note{task("w"), q("w/q", true, 1), q("w/parked", false, 2)}
	for _, phase := range []string{"done", "abandoned", "failed"} {
		x := BuildNoteIndex(notes, []Workstream{{ID: "w", Phase: phase}}, []AgentRow{{WS: "w", State: "IDLE"}})
		if needs, other := x.Needs(nil, nil); len(needs) != 0 || len(other) != 2 {
			t.Errorf("%s with idle agent: %v, %v", phase, needs, other)
		}
		if phase == "failed" {
			retry := Question{ID: "w:retry", Kind: "failed", WS: "w"}
			needs, _ := x.Needs([]Question{retry}, nil)
			if len(needs) != 1 || needs[0].ID != retry.ID {
				t.Errorf("missing retry: %v", needs)
			}
		}
	}
	x := BuildNoteIndex(notes, []Workstream{{ID: "w", Phase: "build", WaitingOn: []string{"w/parked"}}}, nil)
	if needs, _ := x.Needs(nil, nil); len(needs) != 2 {
		t.Errorf("missing explicit factory wait: %v", needs)
	}
}

func TestBlockingQuestions(t *testing.T) {
	closed := q("w/old", true, 1)
	closed.Status = "DROPPED"
	x := BuildNoteIndex([]Note{
		task("w", "elsewhere/q"), q("elsewhere/q", true, 2),
		closed, q("w/design", true, 3), q("w/nested/scope", true, 4),
		q("w/optional", false, 5), task("w/sub"), q("w/sub/q", true, 6),
	}, nil, nil)
	if got := x.BlockingQuestions("w"); !slices.Equal(got, []string{"w/design", "w/nested/scope"}) {
		t.Fatalf("blocking questions: %v", got)
	}
}

func TestLeverage(t *testing.T) {
	notes := []Note{
		task("fab"),
		task("fab/intake"),
		task("fab/intake/triage-box"), // a workstream, its builder idle on the question
		task("fab/notes"),             // a workstream, its builder running
		task("fab/ui", "fab/intake/triage-box"),
		// Blocks triage-box (idle, 3) and through it fab/ui (1).
		q("fab/intake/triage-box/shape", true, 5),
		// Blocks fab/intake (1) only: its nearest enclosing TASK.
		q("fab/intake/naming", true, 1),
		// Not blocking: nothing waits on it.
		q("fab/intake/triage-box/nit", false, 0),
		// A follow-on question waits on a question elsewhere: 1 + its own.
		q("fab/notes/follow", true, 2, "fab/intake/naming"),
		// A question in a namespace blocks the nearest TASK above it.
		q("fab/notes/deep/er/q", true, 3),
		// A cycle between two questions.
		q("loop/a", false, 6, "loop/b"),
		q("loop/b", false, 7, "loop/a"),
		// Resolved blockers hold nothing up.
		{ID: "fab/ui/done-q", Kind: "DECISION", Status: "OPEN", Text: "x", By: "USER"},
		{ID: "fab/old", Kind: "TASK", Status: "DONE", Text: "x", Evidence: []string{"#1"}},
		task("fab/later", "fab/old", "fab/ui/done-q"),
	}
	wss := []Workstream{{ID: "fab/intake/triage-box"}, {ID: "fab/notes"}}
	agents := []AgentRow{
		{Handle: "b1", WS: "fab/intake/triage-box", State: "IDLE"},
		{Handle: "b2", WS: "fab/notes", State: "IDLE"},
		{Handle: "b3", WS: "fab/notes", State: "RUNNING"},
	}
	x := BuildNoteIndex(notes, wss, agents)

	if !x.Idle["fab/intake/triage-box"] || x.Idle["fab/notes"] {
		t.Errorf("idle: %v (a workstream with a running agent is not idle)", x.Idle)
	}
	for id, want := range map[string]int{
		"fab/intake/triage-box/shape": WeightIdleWorkstream + WeightTask,        // triage-box, then fab/ui
		"fab/intake/naming":           WeightTask + WeightQuestion + WeightTask, // fab/intake; follow, and what it blocks: fab/notes
		"fab/notes/follow":            WeightTask,                               // fab/notes (running: not idle)
		"fab/notes/deep/er/q":         WeightTask,                               // fab/notes, through the namespace
		"fab/intake/triage-box/nit":   0,
		"loop/a":                      WeightQuestion, // loop/b, and not itself again
		"loop/b":                      WeightQuestion,
	} {
		if got := x.Leverage(id); got != want {
			t.Errorf("leverage(%s) = %d, want %d (waiting: %v)", id, got, want, x.Waiting(id))
		}
	}
	if !x.Blocked("fab/intake/triage-box") || !x.Blocked("fab/ui") || !x.Blocked("fab/intake") || x.Blocked("fab") {
		t.Error("blocked, derived")
	}
	if x.Blocked("fab/later") {
		t.Errorf("fab/later is held up by resolved notes: %v", x.Blockers("fab/later"))
	}
	if got := x.Blockers("fab/notes"); !slices.Equal(got, []string{"fab/notes/deep/er/q", "fab/notes/follow"}) {
		t.Errorf("blockers of fab/notes: %v", got)
	}
	// A factory question or prompt holds its workstream up outright.
	if got := x.LeverageOnTask("fab/intake/triage-box"); got != WeightIdleWorkstream+WeightTask {
		t.Errorf("leverage on triage-box: %d", got)
	}

	// Needs-you: leverage, then age.
	qs := []Question{{ID: "fab/notes:Q-1", WS: "fab/notes", Key: "Q-1", AskedAt: at(0)}}
	// A prompt an agent asked holds that agent: its workstream weighs as
	// one with an agent idle and waiting, though another agent runs there.
	prompts := []PromptRecord{{Prompt: Prompt{ID: "p1", Requester: &PromptRequester{AgentHandle: "b3"}, CreatedAt: at(9)}, WS: "fab/notes"}}
	needs, other := x.Needs(qs, prompts)
	if p := needs[2]; p.ID != "fab/notes:p1" || p.Leverage != WeightIdleWorkstream || !slices.Equal(p.Idle, []string{"fab/notes"}) {
		t.Errorf("a prompt's need: %+v", p)
	}
	var order []string
	for _, nd := range needs {
		order = append(order, nd.ID)
	}
	if needs[0].ID != "fab/intake/triage-box/shape" || needs[0].Leverage != 4 || !slices.Equal(needs[0].Idle, []string{"fab/intake/triage-box"}) {
		t.Errorf("first need: %+v", needs[0])
	}
	if needs[1].ID != "fab/intake/naming" || needs[1].Leverage != 3 || needs[1].Waiting != 3 {
		t.Errorf("second need: %+v", needs[1])
	}
	if len(other) != 3 || other[0].ID != "loop/a" || other[1].ID != "loop/b" || other[2].ID != "fab/intake/triage-box/nit" {
		t.Errorf("other open questions: %+v", other)
	}
	// Ties go to the oldest.
	ones := []string{}
	for _, nd := range needs {
		if nd.Leverage == 1 {
			ones = append(ones, nd.ID)
		}
	}
	if !slices.Equal(ones, []string{"fab/notes:Q-1", "fab/notes/follow", "fab/notes/deep/er/q"}) {
		t.Errorf("ties by age: %v (all: %v)", ones, order)
	}

	// The scopes tree: parents first, namespaces included, counts.
	sc := x.Scopes()
	paths := []string{}
	byPath := map[string]ScopeNode{}
	for _, s := range sc {
		paths = append(paths, s.Path)
		byPath[s.Path] = s
	}
	if i, j := slices.Index(paths, "fab/notes"), slices.Index(paths, "fab/notes/deep"); i < 0 || j != i+1 {
		t.Errorf("tree order: %v", paths)
	}
	if n := byPath["fab/notes/deep"]; n.Kind != "" || n.Questions != 1 {
		t.Errorf("a namespace: %+v", n)
	}
	if n := byPath["fab/intake"]; n.Questions != 3 || n.Blocking != 2 || n.Workstreams != 1 || n.Leverage != 4 || !n.Blocked {
		t.Errorf("fab/intake: %+v", n)
	}
}

func TestReady(t *testing.T) {
	old := func(n Note, m int, labels ...string) Note {
		n.CreatedAt, n.Labels = at(m), labels
		return n
	}
	notes := []Note{
		// Ready: fab/plain holds up fab/after; fab/titled nothing.
		old(task("fab/plain"), 1, "repo:vito/fab"),
		old(Note{ID: "fab/titled", Kind: "TASK", Status: "OPEN", Text: "Titled work\n\nThe body,\nkept."}, 0, "repo:vito/fab", "repo:vito/agents", "repo:vito/fab"),
		// Blocked: by a blocking question inside it, and by an open TASK.
		old(task("fab/held"), 2),
		q("fab/held/why", true, 3),
		old(task("fab/after", "fab/plain"), 4),
		// Ready, and what waits on it: fab/later (a TASK, 1), the
		// follow-on question (1), and through it fab/deep (1).
		old(task("fab/first"), 9),
		old(task("fab/later", "fab/first"), 5),
		q("fab/q-after", false, 6, "fab/first"),
		old(task("fab/deep", "fab/q-after"), 7),
		// A workstream at its path already: not ready, though open.
		old(task("fab/started"), 8),
		// Resolved: DONE and DROPPED.
		{ID: "fab/done", Kind: "TASK", Status: "DONE", Text: "x", Evidence: []string{"#1"}},
		{ID: "fab/dropped", Kind: "TASK", Status: "DROPPED", Text: "x"},
		// Not TASKs.
		q("fab/open-q", false, 0),
		{ID: "fab/decided", Kind: "DECISION", Status: "OPEN", Text: "x", By: "USER"},
		// Elsewhere, but fab's work (blocked on it) waits on it.
		old(task("dagger/engine"), 10),
		old(task("fab/needs-engine", "dagger/engine"), 11),
		old(task("dagger/unrelated"), 12),
		// Umbrellas: an open TASK under it, or a live workstream (with
		// no note of its own), leaves it out; its child is the work.
		old(task("umb"), 13),
		old(task("umb/mid/child"), 14),
		old(task("live"), 15),
		// A done workstream (its TASK DONE) and a question under it
		// don't make one.
		old(task("finished"), 16),
		{ID: "finished/run", Kind: "TASK", Status: "DONE", Text: "x", Evidence: []string{"#3"}},
		old(task("asks"), 17),
		q("asks/how", false, 18),
		// Underway in a pull request already.
		old(task("fab/in-pr"), 19, "pr:vito/fab#7", "repo:vito/fab"),
		// Work under a TASK that waits on it (directly or through each
		// other) is its follow-up, not its children's work: then is ready.
		old(task("then"), 20),
		old(task("then/polish", "then"), 21),
		old(task("then/after", "then/polish"), 22),
		// Follow-up and other work under it: an umbrella still.
		old(task("mixed"), 23),
		old(task("mixed/polish", "mixed"), 24),
		old(task("mixed/other"), 25),
	}
	wss := []Workstream{{ID: "fab/started", Phase: "build"}, {ID: "live/run", Phase: "gate"}, {ID: "finished/run", Phase: "done"}}
	x := BuildNoteIndex(notes, wss, nil)
	for id, want := range map[string]bool{
		"fab/plain": true, "fab/titled": true, "fab/first": true, "dagger/engine": true,
		"fab/held": false, "fab/after": false, "fab/later": false, "fab/deep": false, "fab/needs-engine": false,
		"fab/started": false, "fab/done": false, "fab/dropped": false,
		"fab/open-q": false, "fab/decided": false, "fab/nope": false,
		"umb": false, "umb/mid/child": true, "live": false, "finished": true, "asks": true, "fab/in-pr": false,
		"then": true, "then/polish": false, "then/after": false,
		"mixed": false, "mixed/polish": false, "mixed/other": true,
	} {
		if got := x.Ready(id); got != want {
			t.Errorf("Ready(%s) = %v, want %v (blockers %v)", id, got, want, x.Blockers(id))
		}
	}
	ids := func(rs []ReadyTask) []string {
		out := []string{}
		for _, r := range rs {
			out = append(out, r.ID)
		}
		return out
	}
	all := x.ReadyTasks("")
	// By leverage (fab/first 3: fab/later, fab/q-after, fab/deep; then 2:
	// then/polish, then/after; then 1 each: fab/plain holds up fab/after,
	// dagger/engine fab/needs-engine), then oldest first.
	if want := []string{"fab/first", "then", "fab/plain", "dagger/engine", "fab/titled", "dagger/unrelated", "umb/mid/child", "finished", "asks", "mixed/other"}; !slices.Equal(ids(all), want) {
		t.Errorf("ready: %v, want %v", ids(all), want)
	}
	byID := map[string]ReadyTask{}
	for _, r := range all {
		byID[r.ID] = r
	}
	if f := byID["fab/first"]; f.Leverage != 3 || f.Waiting != 3 || !slices.Equal(f.Unblocks, []string{"fab/later", "fab/q-after"}) {
		t.Errorf("fab/first: %+v", f)
	}
	_, waits := x.dependencies("fab/first")
	if len(waits) != 3 || waits[0].Via != "" || waits[1].Kind != "QUESTION" || waits[2].ID != "fab/deep" || waits[2].Via != "fab/q-after" || waits[2].ViaKind != "QUESTION" {
		t.Errorf("waits: %+v", waits)
	}
	if r := byID["fab/titled"]; r.Title != "Titled work" || r.Brief != "The body,\nkept." || !slices.Equal(r.Repos, []string{"vito/fab", "vito/agents"}) || r.Scope != "fab" {
		t.Errorf("fab/titled: %+v", r)
	}
	if r := byID["fab/plain"]; r.Title != "fab/plain" || r.Brief != "" || r.Leverage != WeightTask || !slices.Equal(r.Unblocks, []string{"fab/after"}) || !slices.Equal(r.Repos, []string{"vito/fab"}) {
		t.Errorf("fab/plain: %+v", r)
	}
	if r := byID["dagger/unrelated"]; r.Leverage != 0 || r.Unblocks == nil || len(r.Unblocks) != 0 || r.Repos == nil {
		t.Errorf("dagger/unrelated: %+v", r)
	}
	// A scope: its subtree, and ready work elsewhere that it waits on.
	if got, want := ids(x.ReadyTasks("fab")), []string{"fab/first", "fab/plain", "dagger/engine", "fab/titled"}; !slices.Equal(got, want) {
		t.Errorf("ready in fab: %v, want %v", got, want)
	}
	if got := ids(x.ReadyTasks("dagger/unrelated")); !slices.Equal(got, []string{"dagger/unrelated"}) {
		t.Errorf("ready in dagger/unrelated: %v", got)
	}

	// Answering the blocking question readies fab/held; finishing
	// fab/plain readies fab/after.
	notes[3] = Note{ID: "fab/held/why", Kind: "DECISION", Status: "OPEN", Text: "because", By: "USER"}
	notes[0].Status, notes[0].Evidence = "DONE", []string{"#2"}
	x = BuildNoteIndex(notes, wss, nil)
	if !x.Ready("fab/held") || !x.Ready("fab/after") || x.Ready("fab/plain") {
		t.Errorf("after the answer: held %v, after %v, plain %v", x.Ready("fab/held"), x.Ready("fab/after"), x.Ready("fab/plain"))
	}
	// Once the work under an umbrella is resolved, it is ready itself.
	notes[slices.IndexFunc(notes, func(n Note) bool { return n.ID == "umb/mid/child" })].Status = "DROPPED"
	x = BuildNoteIndex(notes, wss, nil)
	if !x.Ready("umb") {
		t.Errorf("umb, its child dropped: not ready")
	}
}

func TestNoteRules(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	put := func(in NoteInput) error { _, err := st.PutNote(ctx, in); return err }
	yes := true
	if err := put(NoteInput{ID: "fab/x", Kind: "TASK", Text: "x", Blocking: &yes}); err == nil {
		t.Error("blocking on a TASK")
	}
	// BLOCKED is derived; a notes module from before scopes still offers
	// it, and it is taken as OPEN.
	if err := put(NoteInput{ID: "fab/old-blocked", Kind: "TASK", Text: "x", Status: "BLOCKED"}); err != nil {
		t.Error(err)
	} else if n, _, _ := st.Note(ctx, "fab/old-blocked"); n.Status != "OPEN" {
		t.Errorf("BLOCKED written as %s", n.Status)
	}
	if err := put(NoteInput{ID: "Fab/X", Kind: "TASK", Text: "x"}); err == nil {
		t.Error("a new id that is not a path")
	}
	if err := put(NoteInput{ID: "fab/x", Kind: "TASK", Text: "x", BlockedBy: []string{"fab/nope"}}); err == nil {
		t.Error("blockedBy a note that doesn't exist")
	}
	if err := put(NoteInput{ID: "fab/y", Kind: "TASK", Text: "y"}); err != nil {
		t.Fatal(err)
	}
	if err := put(NoteInput{ID: "fab/x", Kind: "DECISION", Text: "x", BlockedBy: []string{"fab/y"}}); err == nil {
		t.Error("a DECISION blockedBy")
	}
	if err := put(NoteInput{ID: "fab/x", Kind: "TASK", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := put(NoteInput{ID: "fab/x/q", Kind: "QUESTION", Text: "q?", Blocking: &yes, BlockedBy: []string{"fab/y"}}); err != nil {
		t.Fatal(err)
	}
	// A revision leaving them out keeps them.
	if err := put(NoteInput{ID: "fab/x/q", Kind: "QUESTION", Text: "q, better?"}); err != nil {
		t.Fatal(err)
	}
	n, hist, err := st.Note(ctx, "fab/x/q")
	if err != nil {
		t.Fatal(err)
	}
	if !n.Blocking || !slices.Equal(n.BlockedBy, []string{"fab/y"}) || len(hist) != 2 {
		t.Errorf("revision lost blocking or blockedBy: %+v", n)
	}
	if !strings.Contains(n.Receipt(), "blocking fab/x") || !strings.Contains(n.Receipt(), "blocked by fab/y") {
		t.Errorf("receipt %q", n.Receipt())
	}
	// The owner's answer is a DECISION: never blocking, never blocked.
	_, d, err := st.AnswerNote(ctx, "fab/x/q", "yes")
	if err != nil {
		t.Fatal(err)
	}
	if d.Blocking || len(d.BlockedBy) != 0 {
		t.Errorf("decision %+v", d)
	}
}

func TestBriefScopes(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	yes, no := true, false
	for _, in := range []NoteInput{
		{ID: "fab", Kind: "TASK", Text: "fab, the factory"},
		{ID: "fab/constraint", Kind: "DECISION", By: "USER", Text: "Engine only, no SDK"},
		{ID: "fab/open-root-q", Kind: "QUESTION", Text: "Rename fab?", Blocking: &no},
		{ID: "fab/intake", Kind: "TASK", Text: "Intake"},
		{ID: "fab/intake/decided", Kind: "DECISION", By: "USER", Text: "Triage in a box"},
		{ID: "fab/intake/sibling-task", Kind: "TASK", Text: "Sibling work"},
		{ID: "fab/intake/sibling-q", Kind: "QUESTION", Text: "A sibling's question?"},
		{ID: "fab/intake/triage-box", Kind: "TASK", Text: "The triage box\n\nBuild it."},
		{ID: "fab/intake/triage-box/shape", Kind: "QUESTION", Text: "Which shape?", Options: []string{"box", "list"}, Recommended: "box", Blocking: &yes},
		{ID: "fab/intake/triage-box/reading", Kind: "DECISION", Text: "Rows are keyed by id"},
		{ID: "fab/intake/triage-box/sub", Kind: "TASK", Text: "Split off"},
		{ID: "dagger/root-constraint", Kind: "DECISION", By: "USER", Text: "Not a constraint of fab"},
		{ID: "dagger/engine", Kind: "TASK", Text: "Engine work"},
		{ID: "dagger/engine/api", Kind: "QUESTION", Text: "Which API?", Blocking: &yes},
		{ID: "dagger/engine/contract", Kind: "DECISION", By: "USER", Text: "Engine wire contract"},
	} {
		if _, err := st.PutNote(ctx, in); err != nil {
			t.Fatalf("%s: %v", in.ID, err)
		}
	}
	// triage-box's sub-task waits on the engine work elsewhere.
	if _, err := st.PutNote(ctx, NoteInput{ID: "fab/intake/triage-box/sub", Kind: "TASK", Text: "Split off", BlockedBy: []string{"dagger/engine"}}); err != nil {
		t.Fatal(err)
	}
	brief, err := st.Brief(ctx, BriefQuery{Scope: "fab/intake/triage-box"})
	if err != nil {
		t.Fatal(err)
	}
	// dagger/engine/api unblocks more (the engine work, and through it
	// sub), so it ranks first, though it lives elsewhere.
	// Direct child decisions of blockedBy targets fold one hop without
	// pulling in dagger's ancestor constraint.
	// Ids read as the notes module takes them here: relative inside the
	// scope, "/"-led outside it.
	order := []string{"BRIEF · fab/intake/triage-box", "BLOCKED on shape",
		"OPEN QUESTIONS", "? /dagger/engine/api  Which API?   · blocks /dagger/engine (leverage 2)",
		"? shape  Which shape?  A box · B list · rec A · blocks /fab/intake/triage-box (leverage 1)", "WAITING ON", "⧗ /dagger/engine", "CONSTRAINTS", "! /fab/constraint", "! /fab/intake/decided",
		"OWNER DECISIONS", "○ /dagger/engine/contract  Engine wire contract · you",
		"OPEN TASKS", "□ sub  Split off", "blocked by /dagger/engine", "AGENT'S READING", "~ reading"}
	at := 0
	for _, want := range order {
		i := strings.Index(brief[at:], want)
		if i < 0 {
			t.Fatalf("brief lacks %q after offset %d:\n%s", want, at, brief)
		}
		at += i
	}
	for _, not := range []string{"sibling", "Rename fab", "Not a constraint", "Build it.", "Intake"} {
		if strings.Contains(brief, not) {
			t.Errorf("brief has %q:\n%s", not, brief)
		}
	}
	// The decisions fold a builder starts with: the scope's decisions,
	// its ancestors' constraints, and one-hop direct child decisions of
	// blockedBy targets, nothing asked, no tasks.
	decisions, err := st.Brief(ctx, BriefQuery{Scope: "fab/intake/triage-box", Decisions: true})
	if err != nil {
		t.Fatal(err)
	}
	at = 0
	for _, want := range []string{"DECISIONS · fab/intake/triage-box · 4 notes", "CONSTRAINTS", "! /fab/constraint  Engine only, no SDK · you", "! /fab/intake/decided", "OWNER DECISIONS", "○ /dagger/engine/contract  Engine wire contract · you", "AGENT'S READING", "~ reading  Rows are keyed by id"} {
		i := strings.Index(decisions[at:], want)
		if i < 0 {
			t.Fatalf("decisions lack %q after offset %d:\n%s", want, at, decisions)
		}
		at += i
	}
	for _, not := range []string{"BLOCKED", "NEEDS", "WAITING", "Which", "Split off", "sibling", "Not a constraint", "Build it.", "SESSIONS", "HANDLES"} {
		if strings.Contains(decisions, not) {
			t.Errorf("decisions have %q:\n%s", not, decisions)
		}
	}
	if none, err := st.Brief(ctx, BriefQuery{Scope: "elsewhere/nothing", Decisions: true}); err != nil || none != "" {
		t.Errorf("decisions where there are none: %q, %v", none, err)
	}

	// A plain TASK readied by an answer in another scope (blockedBy): the
	// answer no longer blocks it, but a builder started there still gets
	// it, in the fold and in the brief; an unrelated answer does not.
	for _, in := range []NoteInput{
		{ID: "other", Kind: "TASK", Text: "Other work"},
		{ID: "other/naming", Kind: "QUESTION", Text: "Which names?", Options: []string{"Design doc", "Agent verbs"}},
		{ID: "other/unrelated", Kind: "QUESTION", Text: "Unrelated?"},
		{ID: "ui/naming-pass", Kind: "TASK", Text: "Rename the sections", BlockedBy: []string{"other/naming"}},
	} {
		if _, err := st.PutNote(ctx, in); err != nil {
			t.Fatalf("%s: %v", in.ID, err)
		}
	}
	for id, answer := range map[string]string{"other/naming": "Agent verbs", "other/unrelated": "Nope"} {
		if _, _, err := st.AnswerNote(ctx, id, answer); err != nil {
			t.Fatal(err)
		}
	}
	answered, err := st.Brief(ctx, BriefQuery{Scope: "ui/naming-pass", Decisions: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answered, "○ /other/naming  Agent verbs · you") || strings.Contains(answered, "Nope") {
		t.Errorf("the decisions fold lacks the answer it waited on, or has an unrelated one:\n%s", answered)
	}
	if full, err := st.Brief(ctx, BriefQuery{Scope: "ui/naming-pass"}); err != nil || !strings.Contains(full, "/other/naming  Agent verbs") || strings.Contains(full, "Nope") {
		t.Errorf("the brief lacks the answer it waited on, or has an unrelated one (%v):\n%s", err, full)
	}

	// The root: everything, needs by leverage.
	root, err := st.Brief(ctx, BriefQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"BRIEF · everything", "sibling-q", "Rename fab", "dagger/engine/api"} {
		if !strings.Contains(root, want) {
			t.Errorf("root brief lacks %q:\n%s", want, root)
		}
	}
	// dagger/engine/api unblocks dagger/engine and through it sub: first.
	if i, j := strings.Index(root, "? /dagger/engine/api"), strings.Index(root, "? /fab/intake/triage-box/shape"); i < 0 || j < 0 || i > j {
		t.Errorf("root needs not by leverage:\n%s", root)
	}
	// ws:<id> is the workstream's scope.
	viaLabel, err := st.Brief(ctx, BriefQuery{Label: "ws:fab/intake/triage-box"})
	if err != nil {
		t.Fatal(err)
	}
	if viaLabel != brief {
		t.Errorf("ws: label brief differs:\n%s", viaLabel)
	}
}

func TestContextNeverBlocksOrInflatesLeverage(t *testing.T) {
	yes := true
	notes := []Note{
		{ID: "dang/rescue", Kind: "TASK", Status: "OPEN", Text: "Dang rescue", Context: []string{"dagger/engine/rescue"}},
		{ID: "dagger/engine/rescue", Kind: "TASK", Status: "OPEN", Text: "Engine rescue", BlockedBy: []string{"dang/rescue"}},
		{ID: "dagger/engine/rescue/q", Kind: "QUESTION", Status: "OPEN", Text: "Warning wording?", Blocking: yes, CreatedAt: at(1)},
		{ID: "dang/typed", Kind: "TASK", Status: "OPEN", Text: "Dang typed", Context: []string{"dagger/engine/typed"}},
		{ID: "dagger/engine/typed", Kind: "TASK", Status: "OPEN", Text: "Engine typed", Context: []string{"dang/typed"}},
	}
	x := BuildNoteIndex(notes, nil, nil)
	if x.Blocked("dang/rescue") || !x.Ready("dang/rescue") {
		t.Fatalf("upstream with context on blocked downstream should be ready, not blocked: blockers=%v", x.Blockers("dang/rescue"))
	}
	if !x.Blocked("dagger/engine/rescue") || x.Ready("dagger/engine/rescue") {
		t.Fatalf("downstream blockedBy upstream should be blocked")
	}
	// Context must not inflate leverage of dagger/engine/rescue or its question.
	if l := x.Leverage("dagger/engine/rescue/q"); l != WeightTask {
		t.Errorf("leverage(dagger/engine/rescue/q) = %d, want %d (only dagger/engine/rescue)", l, WeightTask)
	}
	if l := x.Leverage("dagger/engine/rescue"); l != 0 {
		t.Errorf("leverage(dagger/engine/rescue) = %d, want 0", l)
	}
	if l := x.Leverage("dang/rescue"); l != WeightTask {
		t.Errorf("leverage(dang/rescue) = %d, want %d", l, WeightTask)
	}
	// Symmetric context cycle: both stay ready with zero leverage.
	for _, id := range []string{"dang/typed", "dagger/engine/typed"} {
		if x.Blocked(id) || !x.Ready(id) || x.Leverage(id) != 0 {
			t.Errorf("%s: blocked=%v ready=%v leverage=%d", id, x.Blocked(id), x.Ready(id), x.Leverage(id))
		}
	}
}
