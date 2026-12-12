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
	var open []Note
	for _, n := range notes {
		if n.NeedsAnswer() {
			open = append(open, n)
		}
	}
	qs := []Question{{ID: "fab/notes:Q-1", WS: "fab/notes", Key: "Q-1", AskedAt: at(0)}}
	// A prompt an agent asked holds that agent: its workstream weighs as
	// one with an agent idle and waiting, though another agent runs there.
	prompts := []PromptRecord{{Prompt: Prompt{ID: "p1", Requester: &PromptRequester{AgentHandle: "b3"}, CreatedAt: at(9)}, WS: "fab/notes"}}
	needs := x.Needs(qs, open, prompts)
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
	if last := needs[len(needs)-1]; last.ID != "fab/intake/triage-box/nit" || last.Leverage != 0 {
		t.Errorf("last need: %+v", last)
	}
	// Ties go to the oldest.
	ones := []string{}
	for _, nd := range needs {
		if nd.Leverage == 1 {
			ones = append(ones, nd.ID)
		}
	}
	if !slices.Equal(ones, []string{"fab/notes:Q-1", "fab/notes/follow", "fab/notes/deep/er/q", "loop/a", "loop/b"}) {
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
		{ID: "dagger/engine", Kind: "TASK", Text: "Engine work"},
		{ID: "dagger/engine/api", Kind: "QUESTION", Text: "Which API?", Blocking: &yes},
		{ID: "dagger/engine/elsewhere-decision", Kind: "DECISION", By: "USER", Text: "Not a constraint of fab"},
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
	// Ids read as the notes module takes them here: relative inside the
	// scope, "/"-led outside it.
	order := []string{"BRIEF · fab/intake/triage-box", "BLOCKED on shape",
		"NEEDS YOUR ANSWER", "? /dagger/engine/api  Which API?   · blocks /dagger/engine (leverage 2)",
		"? shape  Which shape?  A box · B list · rec A · blocks /fab/intake/triage-box (leverage 1)", "WAITING ON", "⧗ /dagger/engine", "CONSTRAINTS", "! /fab/constraint", "! /fab/intake/decided",
		"DECIDED, NOT DONE", "□ sub  Split off", "blocked by /dagger/engine", "AGENT'S READING", "~ reading"}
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
