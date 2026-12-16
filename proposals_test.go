package fab

import (
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestConversationProposal(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.accept(ctx, "", "explore", "", false)
	if err != nil {
		t.Fatal(err)
	}
	req := proposalRequest{Turn: 1, Note: NoteInput{ID: "/atlas/export", Kind: "TASK", Text: "Export", By: "USER", Evidence: []string{"pr#1"}}}
	p, err := (&Runner{Store: st}).changeProposal(ctx, id, "propose", req)
	if err != nil || p.Version == "" || p.Base != nil {
		t.Fatal(p, err)
	}
	x, err := st.NoteIndex(ctx)
	if err != nil || len(x.Notes) != 0 || len(x.ReadyTasks("")) != 0 {
		t.Fatal(x, err)
	}
	if err := st.checkpoint(ctx, turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err = OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.accept(ctx, id, "include archives", "", false); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(st, &Runner{Store: st}))
	defer srv.Close()
	path := chats + "/" + id + "/proposals"
	req.Version, req.Note.Text, req.Note.Evidence = p.Version, "Export\nInclude archives", nil
	call(t, srv, "POST", path, req, 409, nil) // prior chief
	req.Turn = 2
	call(t, srv, "POST", path, req, 200, &p)
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	req.Note.Text, req.Version = "Export\nOnly public archives", p.Version
	call(t, srv, "POST", path+"/edit", req, 200, &p)
	call(t, srv, "POST", path, req, 409, nil)
	var d threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
	if len(d.Proposals) != 1 || !slices.Equal(d.Proposals[0].Turns, []int{1, 2}) || d.Conversation.Pending != 1 {
		t.Fatal(d)
	}
	req.Note.Text, req.Version = "unreviewed", p.Version
	call(t, srv, "POST", path+"/accept", req, 200, nil)
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	call(t, srv, "POST", path, req, 409, nil)
	n, hist, err := st.Note(ctx, "atlas/export")
	if err != nil || len(hist) != 1 || n.Text != "Export\nOnly public archives" || n.By != "USER" || !slices.Equal(n.Evidence, []string{"pr#1"}) {
		t.Fatal(hist, err)
	}
	x, err = st.NoteIndex(ctx)
	if err != nil || len(x.WS) != 0 || !x.Ready(n.ID) {
		t.Fatal(x, err)
	}
}

func TestProposedResult(t *testing.T) {
	ctx := t.Context()
	r := &Runner{Store: openTestStore(t)}
	id, err := r.Store.accept(ctx, "", "Compare", "", false)
	if err != nil {
		t.Fatal(err)
	}
	propose := func(n NoteInput) proposalRequest {
		t.Helper()
		p, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: n})
		if err != nil {
			t.Fatal(err)
		}
		return proposalRequest{Version: p.Version, Note: n}
	}
	task := propose(NoteInput{ID: "eval", Kind: "TASK", Text: "Compare"})
	result := propose(NoteInput{ID: "eval/a", Kind: "RESULT", Text: "80%", Evidence: []string{"run:1"}})
	ps, err := r.Store.proposals(ctx, id)
	if err != nil || len(ps) != 2 || ps[1].Prerequisite != task.Note.ID {
		t.Fatal(ps, err)
	}
	if _, err := r.changeProposal(ctx, id, "accept", result); err == nil {
		t.Fatal("accepted result before task")
	}
	for _, req := range []proposalRequest{task, result} {
		if _, err := r.changeProposal(ctx, id, "accept", req); err != nil {
			t.Fatal(err)
		}
	}
	x, err := r.Store.NoteIndex(ctx)
	if err != nil || !x.Ready(task.Note.ID) || x.Notes[result.Note.ID].By != "AGENT" || !slices.Equal(x.Notes[result.Note.ID].Evidence, result.Note.Evidence) {
		t.Fatal(x, err)
	}
}

func TestProposedDecisionInBuilderBrief(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	r := &Runner{Store: s}
	const choice = "Keep the old writer for this rollout because the pilot needs a rollback path."
	id, err := s.accept(ctx, "", choice, "", false)
	if err != nil {
		t.Fatal(err)
	}
	n := NoteInput{ID: "atlas/export/rollback", Kind: "DECISION", By: "USER", Text: choice}
	p, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: n})
	if err != nil {
		t.Fatal(err)
	}
	brief := func(scope string) string {
		t.Helper()
		b, err := s.Brief(ctx, BriefQuery{Scope: scope, Decisions: true})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if b := brief("atlas/export"); b != "" {
		t.Fatalf("unreviewed draft reached builder: %s", b)
	}
	if _, err := r.changeProposal(ctx, id, "accept", proposalRequest{Version: p.Version, Note: n}); err != nil {
		t.Fatal(err)
	}
	if b := brief("atlas/export"); !strings.Contains(b, choice) {
		t.Fatalf("handoff lost the choice or its rationale: %s", b)
	}
	if b := brief("atlas/search"); b != "" {
		t.Fatalf("local choice reached a sibling: %s", b)
	}
}

func TestProposedQuestionWaitsForNearestTask(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	if _, err := s.PutNote(ctx, NoteInput{ID: "atlas", Kind: "TASK", Text: "Atlas"}); err != nil {
		t.Fatal(err)
	}
	id, err := s.accept(ctx, "", "Export", "", false)
	if err != nil {
		t.Fatal(err)
	}
	draft := func(n NoteInput) proposalRequest {
		p, err := (&Runner{Store: s}).changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: n})
		if err != nil {
			t.Fatal(err)
		}
		return proposalRequest{Version: p.Version, Note: n}
	}
	blocking := true
	q := draft(NoteInput{ID: "atlas/export/format", Kind: "QUESTION", Text: "Format?", Blocking: &blocking})
	task := draft(NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export"})
	ps, err := s.proposals(ctx, id)
	if err != nil || ps[0].Prerequisite != task.Note.ID {
		t.Fatal(ps, err)
	}
	if _, err := (&Runner{Store: s}).changeProposal(ctx, id, "accept", q); err == nil {
		t.Fatal("attached question to umbrella task")
	}
	for _, req := range []proposalRequest{task, q} {
		if _, err := (&Runner{Store: s}).changeProposal(ctx, id, "accept", req); err != nil {
			t.Fatal(err)
		}
	}
	x, err := s.NoteIndex(ctx)
	if err != nil || !slices.Equal(x.Blocks(q.Note.ID), []string{task.Note.ID}) {
		t.Fatal(x, err)
	}

	// An open question already belongs to atlas. A proposed nearer TASK
	// cannot take it over and must not prevent editing the question.
	open := NoteInput{ID: "atlas/import/format", Kind: "QUESTION", Text: "Format?", Blocking: &blocking}
	if _, err := s.PutNote(ctx, open); err != nil {
		t.Fatal(err)
	}
	draft(NoteInput{ID: "atlas/import", Kind: "TASK", Text: "Import"})
	open.Text = "Which format?"
	edit := draft(open)
	ps, err = s.proposals(ctx, id)
	if err != nil || len(ps) != 4 || ps[3].Prerequisite != "" {
		t.Fatal(ps, err)
	}
	if _, err := (&Runner{Store: s}).changeProposal(ctx, id, "accept", edit); err != nil {
		t.Fatal(err)
	}
	x, err = s.NoteIndex(ctx)
	if err != nil || !slices.Equal(x.Blocks(open.ID), []string{"atlas"}) {
		t.Fatal(x, err)
	}
}

func TestProposalsRaceAcrossConversations(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	var ids, versions [2]string
	const path = "atlas/privacy"
	for i, text := range []string{"Exclude private data", "Only export public records"} {
		id, err := s.accept(ctx, "", text, "", false)
		if err != nil {
			t.Fatal(err)
		}
		p, err := (&Runner{Store: s}).changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: NoteInput{ID: path, Kind: "DECISION", Text: text}})
		if err != nil {
			t.Fatal(err)
		}
		ids[i], versions[i] = id, p.Version
	}
	accept := func(i, j int) error {
		_, err := (&Runner{Store: s}).changeProposal(ctx, ids[i], "accept", proposalRequest{Version: versions[j], Note: NoteInput{ID: path}})
		return err
	}
	if err := accept(0, 1); !errors.Is(err, errProposalChanged) {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for i := range ids {
		go func() { results <- accept(i, i) }()
	}
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, errBaseChanged) {
		t.Fatal(a, b)
	}
	if _, hist, err := s.Note(ctx, path); err != nil || len(hist) != 1 {
		t.Fatal(hist, err)
	}
}

func TestProposalConflictsAndValidation(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	id, err := s.accept(ctx, "", "explore", "", false)
	if err != nil {
		t.Fatal(err)
	}
	change := func(action string, req proposalRequest, want error) proposal {
		t.Helper()
		p, err := (&Runner{Store: s}).changeProposal(ctx, id, action, req)
		var invalid ErrInvalidNote
		if !errors.Is(err, want) && !(want == invalid && errors.As(err, &invalid)) {
			t.Fatalf("%s: %v, want %v", action, err, want)
		}
		return p
	}
	write := func(in NoteInput) {
		t.Helper()
		if _, err := s.PutNote(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	task := NoteInput{ID: "atlas", Kind: "TASK", Text: "Atlas"}
	req := proposalRequest{Turn: 1, Note: task}
	req.Version = change("propose", req, nil).Version
	write(task)
	change("accept", req, errBaseChanged)
	req.Version = change("dismiss", req, nil).Version
	req.Note.Text = "Revise"
	p := change("propose", req, nil)
	if p.Base == nil || p.Base.Text != task.Text {
		t.Fatal(p)
	}
	req.Version = p.Version
	write(task) // same content but new revision
	change("edit", req, errBaseChanged)
	change("accept", req, errBaseChanged)
	change("dismiss", req, nil)
	change("propose", req, errProposalChanged)

	q := NoteInput{ID: "atlas/format", Kind: "QUESTION", Text: "Format?", Agent: "waiting", Options: []string{"CSV", "JSON"}}
	write(q)
	blocking := true
	q.Agent, q.Text, q.Blocking = "other", "Which format?", &blocking
	req = proposalRequest{Turn: 1, Note: q}
	req.Version = change("propose", req, nil).Version
	x, err := s.NoteIndex(ctx)
	if err != nil || x.Blocked(task.ID) {
		t.Fatal(x, err)
	}
	req.Note.Status = "DROPPED"
	change("edit", req, ErrInvalidNote{})
	change("accept", req, nil)
	n, hist, err := s.Note(ctx, q.ID)
	if err != nil || len(hist) != 2 || n.Agent != "waiting" || !n.Blocking || !n.Design {
		t.Fatal(hist, err)
	}
	if _, _, err := s.CreateWorkstream(ctx, Workstream{ID: "managed", Title: "Example", Repo: "sample/atlas"}); err != nil {
		t.Fatal(err)
	}
	change("propose", proposalRequest{Turn: 1, Note: NoteInput{ID: "managed", Kind: "TASK", Text: "Replace"}}, ErrInvalidNote{})
	change("propose", proposalRequest{Turn: 1, Note: NoteInput{ID: "managed"}, Operation: "move", To: "elsewhere"}, ErrInvalidNote{})
	change("propose", proposalRequest{Turn: 1, Note: NoteInput{ID: "managed"}, Operation: "deletion"}, ErrInvalidNote{})
	for _, bad := range []NoteInput{
		{ID: "other/q", Kind: "QUESTION", Text: "Orphan?"},
		{ID: "other", Kind: "TASK", Text: "Missing dependency", BlockedBy: []string{"missing"}},
	} {
		req = proposalRequest{Turn: 1, Note: bad}
		req.Version = change("propose", req, nil).Version
		change("accept", req, ErrInvalidNote{})
		change("dismiss", req, nil)
	}
}
