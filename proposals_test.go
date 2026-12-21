package fab

import (
	"encoding/json"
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
	var detail struct{ Origin string }
	call(t, srv, "GET", "/v1/notes/atlas%2Fexport", nil, 200, &detail)
	if detail.Origin != "/conversations/"+id+"?turn=1" {
		t.Fatalf("expected original proposal turn, got %q", detail.Origin)
	}
	n, hist, err := st.Note(ctx, "atlas/export")
	if err != nil || len(hist) != 1 || n.Text != "Export\nOnly public archives" || n.By != "USER" || !slices.Equal(n.Evidence, []string{"pr#1"}) {
		t.Fatal(hist, err)
	}
	x, err = st.NoteIndex(ctx)
	if err != nil || len(x.WS) != 0 || !x.Ready(n.ID) {
		t.Fatal(x, err)
	}
}

func TestStartAcceptedTask(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()
	id, err := r.Store.accept(ctx, "", "explore", "", false)
	if err != nil {
		t.Fatal(err)
	}
	call(t, srv, "POST", "/v1/notes", NoteInput{ID: "atlas/import", Kind: "TASK", Text: "Import"}, 201, nil)
	path := chats + "/" + id + "/proposals"
	const brief = "Keep the totals.\n\nInclude closed orders."
	task := NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export\n" + brief, Labels: []string{"repo:sample/atlas"}, BlockedBy: []string{"atlas/import"}, Evidence: []string{"example"}}
	var p proposal
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Note: task}, 200, &p)
	checkReady := func(want bool) {
		t.Helper()
		var result struct{ Reasons map[string]string }
		call(t, srv, "GET", path+"?readiness", nil, 200, &result)
		if reason, ok := result.Reasons[p.Version]; !ok || (reason == "") != want {
			t.Fatalf("want ready=%v: %+v", want, result)
		}
	}
	checkReady(false)
	resolve := NoteInput{ID: "atlas/import", Kind: "TASK", Text: "Import", Status: "DONE", Evidence: []string{"done"}}
	call(t, srv, "POST", "/v1/notes", resolve, 201, nil)
	checkReady(true)
	start := map[string]string{"path": task.ID, "acceptedVersion": p.Version}
	call(t, srv, "POST", "/v1/workstreams", start, 409, nil)
	call(t, srv, "POST", path+"/accept", proposalRequest{Version: p.Version, Note: task}, 200, &p)
	start["acceptedVersion"] = p.Version
	// Readiness can change even if the accepted TASK itself hasn't.
	resolve.Status = "OPEN"
	call(t, srv, "POST", "/v1/notes", resolve, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", start, 400, nil)
	resolve.Status = "DONE"
	call(t, srv, "POST", "/v1/notes", resolve, 201, nil)
	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", start, 201, &created)
	if w := created.Workstream; w.ID != task.ID || w.Title != "Export" || w.Brief != brief || w.Repo != "sample/atlas" || w.Base != "main" {
		t.Fatal(w)
	}
	call(t, srv, "POST", "/v1/workstreams", start, 409, nil)
	n, _, err := r.Store.Note(ctx, task.ID)
	if err != nil || n.Rev != p.Note.Rev || n.Text != task.Text || !slices.Equal(n.Evidence, task.Evidence) {
		t.Fatal(n, err)
	}

	// Even a fresh read after adoption cannot amend a managed TASK.
	var source proposalPage
	call(t, srv, "GET", path+"?id="+task.ID, nil, 200, &source)
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Version: source.Version, BaseCitation: source.BaseCitation,
		Note: NoteInput{ID: task.ID}, Edits: []proposalEdit{{"Export", ptr("Publish")}}}, 400, nil)

	// An old retry cannot overwrite a later revision, even if it is ready.
	task.ID = "atlas/report"
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Note: task}, 200, &p)
	call(t, srv, "POST", path+"/accept", proposalRequest{Version: p.Version, Note: task}, 200, &p)
	task.Text = "A different report"
	call(t, srv, "POST", "/v1/notes", task, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"path": task.ID, "acceptedVersion": p.Version}, 409, nil)
	x, err := r.Store.NoteIndex(ctx)
	if err != nil || !x.Ready(task.ID) || x.Notes[task.ID].Text != task.Text {
		t.Fatal(x, err)
	}

	// A workstream can claim the path while the proposal is pending.
	task.ID = "atlas/archive"
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Note: task}, 200, &p)
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"path": task.ID, "title": "Archive"}, 201, nil)
	checkReady(false)
}

func TestWithdrawProposal(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Revise export", "", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(s, r))
	defer srv.Close()
	path := chats + "/" + id + "/proposals"
	n := NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Original"}
	putNotes(t, r, n)
	n.Text = "Draft revision"
	var draft, other proposal
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Note: n}, 200, &draft)
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Note: NoteInput{ID: "atlas/import", Kind: "TASK", Text: "Import"}}, 200, &other)
	req := proposalRequest{Turn: 1, Note: NoteInput{ID: n.ID}, Version: draft.Version, Reason: "Superseded"}
	call(t, srv, "POST", path+"/withdraw", req, 403, nil)
	withdraw := func(want error) {
		t.Helper()
		_, err := r.changeProposal(ctx, id, "withdraw", req)
		if !errors.Is(err, want) {
			t.Fatalf("withdraw: %v, want %v", err, want)
		}
	}
	if err := s.checkpoint(ctx, turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1}); err != nil {
		t.Fatal(err)
	}
	withdraw(errBusy)
	if _, err := s.accept(ctx, id, "Already handled", "", false); err != nil {
		t.Fatal(err)
	}
	withdraw(errBusy) // old turn
	req.Turn = 2
	for _, reason := range []string{" \n", strings.Repeat("a", 241)} {
		req.Reason = reason
		var bad ErrInvalidNote
		if _, err := r.changeProposal(ctx, id, "withdraw", req); !errors.As(err, &bad) {
			t.Fatal(err)
		}
	}
	n.Text = "Shipped instead"
	putNotes(t, r, n) // the base is stale, not the proposal
	req.Reason = " Already shipped "
	withdraw(nil)
	withdraw(errProposalChanged)
	for _, suffix := range []string{"", "/accept", "/dismiss", "/edit"} {
		call(t, srv, "POST", path+suffix, req, 409, nil)
	}
	var d threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
	if d.Conversation.Pending != 1 || len(d.Proposals) != 2 || d.Proposals[1].Version != other.Version || d.Proposals[1].State != "pending" {
		t.Fatal(d)
	}
	p := d.Proposals[0]
	if p.State != "withdrawn" || p.Withdrawal != "Already shipped" || p.Version == draft.Version || !slices.Equal(p.Turns, []int{1, 2}) ||
		p.Note.Text != draft.Note.Text || p.Base == nil || p.Base.Text != "Original" {
		t.Fatal(p)
	}
	if current, hist, err := s.Note(ctx, n.ID); err != nil || current.Text != n.Text || len(hist) != 2 {
		t.Fatal(current, hist, err)
	}
	req.Version = p.Version
	withdraw(errProposalChanged) // even at the current version, settled is final
	call(t, srv, "POST", path+"/dismiss", req, 409, nil)
}

func TestWithdrawRequiredTask(t *testing.T) {
	ctx := t.Context()
	r := &Runner{Store: openTestStore(t)}
	putNotes(t, r, NoteInput{ID: "atlas", Kind: "TASK", Text: "Atlas"})
	id, err := r.Store.accept(ctx, "", "Export", "", false)
	if err != nil {
		t.Fatal(err)
	}
	draft := func(n NoteInput) proposalRequest {
		t.Helper()
		p, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: n})
		if err != nil {
			t.Fatal(err)
		}
		return proposalRequest{Turn: 1, Version: p.Version, Note: n, Reason: "Superseded"}
	}
	task := draft(NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export"})
	blocking := true
	q := draft(NoteInput{ID: "atlas/export/format", Kind: "QUESTION", Text: "Format?", Blocking: &blocking})
	result := draft(NoteInput{ID: "atlas/export/tests/csv", Kind: "RESULT", Text: "Passed"})
	// This result needs a nearer draft, not the TASK being withdrawn.
	nested := draft(NoteInput{ID: "atlas/export/pdf", Kind: "TASK", Text: "PDF"})
	other := draft(NoteInput{ID: "atlas/export/pdf/test", Kind: "RESULT", Text: "Passed"})

	for i, child := range []proposalRequest{q, result} {
		_, err := r.changeProposal(ctx, id, "withdraw", task)
		var bad ErrInvalidNote
		if !errors.As(err, &bad) || !strings.Contains(err.Error(), result.Note.ID) ||
			strings.Contains(err.Error(), q.Note.ID) != (i == 0) || strings.Contains(err.Error(), other.Note.ID) {
			t.Fatalf("wrong dependent drafts: %v", err)
		}
		ps, err := r.Store.proposals(ctx, id)
		if err != nil || len(ps) != 5 || ps[0].State != "pending" || ps[0].Version != task.Version ||
			ps[i+1].Prerequisite != task.Note.ID || ps[i+1].Version != child.Version {
			t.Fatal(ps, err)
		}
		if _, err := r.changeProposal(ctx, id, "accept", child); err == nil {
			t.Fatal("attached draft to umbrella TASK")
		}
		if _, err := r.changeProposal(ctx, id, "withdraw", child); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.changeProposal(ctx, id, "withdraw", task); err != nil {
		t.Fatal(err)
	}
	ps, err := r.Store.proposals(ctx, id)
	if err != nil || len(ps) != 5 || ps[0].State != "withdrawn" || ps[4].Prerequisite != nested.Note.ID || ps[4].Version != other.Version {
		t.Fatal(ps, err)
	}
}

func TestWithdrawOnlyTaskForDroppedQuestion(t *testing.T) {
	ctx := t.Context()
	r := &Runner{Store: openTestStore(t)}
	id, err := r.Store.accept(ctx, "", "Export", "", false)
	if err != nil {
		t.Fatal(err)
	}
	task := proposalRequest{Turn: 1, Note: NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export"}, Reason: "Superseded"}
	q := proposalRequest{Turn: 1, Note: NoteInput{ID: "atlas/export/format", Kind: "QUESTION", Text: "Format?"}}
	for _, req := range []*proposalRequest{&task, &q} {
		p, err := r.changeProposal(ctx, id, "propose", *req)
		if err != nil {
			t.Fatal(err)
		}
		req.Version = p.Version
	}
	// The owner wants to record the question as dropped, not dismiss the draft.
	q.Note.Status = "DROPPED"
	edited, err := r.changeProposal(ctx, id, "edit", q)
	if err != nil {
		t.Fatal(err)
	}
	q.Version = edited.Version
	var bad ErrInvalidNote
	_, err = r.changeProposal(ctx, id, "withdraw", task)
	if !errors.As(err, &bad) || !strings.Contains(bad.Reason, q.Note.ID) {
		t.Fatalf("expected withdrawal to name the dropped question, got %v", err)
	}
	ps, err := r.Store.proposals(ctx, id)
	if err != nil || len(ps) != 2 || ps[1].Prerequisite != task.Note.ID {
		t.Fatal(ps, err)
	}
	if _, err := r.changeProposal(ctx, id, "accept", task); err != nil {
		t.Fatal(err)
	}
	if p, err := r.changeProposal(ctx, id, "accept", q); err != nil || p.Note.Status != "DROPPED" {
		t.Fatal(p, err)
	}
}

func TestOwnerReviewBeforeWithdrawal(t *testing.T) {
	for _, action := range []string{"edit", "accept", "dismiss"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			r := &Runner{Store: openTestStore(t)}
			id, err := r.Store.accept(ctx, "", "Explore", "", false)
			if err != nil {
				t.Fatal(err)
			}
			req := proposalRequest{Turn: 1, Note: NoteInput{ID: "atlas", Kind: "TASK", Text: "Draft"}}
			draft, err := r.changeProposal(ctx, id, "propose", req)
			if err != nil {
				t.Fatal(err)
			}
			req.Version, req.Note.Text = draft.Version, "Owner edit"
			owner, err := r.changeProposal(ctx, id, action, req)
			if err != nil {
				t.Fatal(err)
			}
			req.Reason = "Obsolete"
			if _, err := r.changeProposal(ctx, id, "withdraw", req); !errors.Is(err, errProposalChanged) {
				t.Fatal(err)
			}
			ps, err := r.Store.proposals(ctx, id)
			if err != nil || len(ps) != 1 || ps[0].Version != owner.Version || ps[0].State != owner.State || ps[0].Note.Text != owner.Note.Text || ps[0].Withdrawal != "" {
				t.Fatal(ps, err)
			}
		})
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

func TestQuestionAcceptanceChecksRecordedParent(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	putNotes(t, r, NoteInput{ID: "book", Kind: "TASK", Text: "Book"})
	id, err := s.accept(ctx, "", "Revise", "", false)
	if err != nil {
		t.Fatal(err)
	}
	draft := func(path, kind string) {
		if _, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: NoteInput{ID: path, Kind: kind, Text: "Revise"}}); err != nil {
			t.Fatal(err)
		}
	}
	draft("book", "TASK")
	draft("book/intro/pages", "QUESTION")
	read := func(parent string) proposalRequest {
		ps, err := s.proposals(ctx, id)
		if err != nil || len(ps) != 2 || ps[1].Prerequisite != "" || ps[1].ParentTask != parent || ps[1].ParentSince == "" {
			t.Fatal(ps, err)
		}
		q := ps[1]
		return proposalRequest{Version: q.Version, Note: NoteInput{ID: q.Note.ID}, ParentTask: q.ParentTask, ParentSince: q.ParentSince}
	}
	old := read("book") // a pending amendment doesn't prevent answering
	putNotes(t, r, NoteInput{ID: "book/intro", Kind: "TASK", Text: "Intro"})
	for _, stale := range []proposalRequest{old, read("book/intro")} {
		if stale.ParentTask == "book/intro" {
			stale.ParentSince = "another instance"
		}
		if _, err := r.changeProposal(ctx, id, "accept", stale); !errors.Is(err, errProposalChanged) {
			t.Fatalf("accepted for a different parent: %v", err)
		}
	}
	if _, err := r.changeProposal(ctx, id, "accept", read("book/intro")); err != nil {
		t.Fatal(err)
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
	// A chief refinement must not let the already-reviewed question fall
	// back to the umbrella TASK without changing the question's version.
	decision := task
	decision.Turn, decision.Note.Kind = 1, "DECISION"
	var bad ErrInvalidNote
	_, err = (&Runner{Store: s}).changeProposal(ctx, id, "propose", decision)
	if !errors.As(err, &bad) || !strings.Contains(bad.Reason, q.Note.ID) {
		t.Fatalf("expected refinement to name the blocking question, got %v", err)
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
	// Even the same target and turn cannot withdraw another thread's draft.
	if _, err := (&Runner{Store: s}).changeProposal(ctx, ids[0], "withdraw", proposalRequest{
		Turn: 1, Version: versions[1], Reason: "Duplicate", Note: NoteInput{ID: path},
	}); !errors.Is(err, errProposalChanged) {
		t.Fatal(err)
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
		{ID: "other-ctx", Kind: "TASK", Text: "Missing context", Context: []string{"missing/scope"}},
	} {
		req = proposalRequest{Turn: 1, Note: bad}
		req.Version = change("propose", req, nil).Version
		change("accept", req, ErrInvalidNote{})
		change("dismiss", req, nil)
	}
}

func TestProposalContext(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Context proposals", "", false)
	if err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, NoteInput{ID: "dagger/dsl/grammar", Kind: "DECISION", By: "USER", Text: "Grammar"})

	// Guardrail fires on propose.
	if _, err := r.changeProposal(ctx, id, "propose", proposalRequest{
		Turn: 1, Note: NoteInput{ID: "dang/dsl", Kind: "TASK", Text: "Bad", Context: []string{"dang"}},
	}); !errors.As(err, new(ErrInvalidNote)) {
		t.Fatalf("ancestor context on propose: %v", err)
	}

	// Propose with context, refine text without context (must preserve), then accept.
	p, err := r.changeProposal(ctx, id, "propose", proposalRequest{
		Turn: 1, Note: NoteInput{ID: "dang/dsl", Kind: "TASK", Text: "Implement DSL", Context: []string{"dagger/dsl"}},
	})
	if err != nil || !slices.Equal(p.Note.Context, []string{"dagger/dsl"}) {
		t.Fatalf("propose: %+v %v", p.Note, err)
	}
	p, err = r.changeProposal(ctx, id, "propose", proposalRequest{
		Turn: 1, Version: p.Version, Note: NoteInput{ID: "dang/dsl", Kind: "TASK", Text: "Implement DSL v2"},
	})
	if err != nil || !slices.Equal(p.Note.Context, []string{"dagger/dsl"}) {
		t.Fatalf("refine lost context: %+v %v", p.Note, err)
	}
	if _, err := r.changeProposal(ctx, id, "accept", proposalRequest{
		Version: p.Version, Note: NoteInput{ID: "dang/dsl"},
	}); err != nil {
		t.Fatal(err)
	}
	saved, _, err := s.Note(ctx, "dang/dsl")
	if err != nil || !slices.Equal(saved.Context, []string{"dagger/dsl"}) {
		t.Fatalf("accepted note context: %+v %v", saved.Context, err)
	}

	// Moving the sole note out of a referenced context namespace is refused.
	if _, err := r.changeProposal(ctx, id, "propose", proposalRequest{
		Turn: 1, Operation: "move", To: "dagger/trace-dsl/grammar", Reason: "Rename",
		Note: NoteInput{ID: "dagger/dsl/grammar"},
	}); !errors.Is(err, errMoveConflict) {
		t.Fatalf("expected conflict when moving sole note out of context namespace, got %v", err)
	}
	// Moving the parent scope of a context target includes dang/dsl as a reference.
	putNotes(t, r, NoteInput{ID: "dagger/dsl", Kind: "TASK", Text: "Umbrella"})
	mvScope, err := r.changeProposal(ctx, id, "propose", proposalRequest{
		Turn: 1, Operation: "move", To: "dagger/dsl2", Reason: "Rename scope",
		Note: NoteInput{ID: "dagger/dsl"},
	})
	if err != nil || mvScope.Move == nil || !slices.Contains(mvScope.Move.References, "dang/dsl") {
		t.Fatalf("move preview missing context reference: %+v %v", mvScope.Move, err)
	}
	if _, err := r.changeProposal(ctx, id, "accept", proposalRequest{
		Version: mvScope.Version, Operation: "move", Note: NoteInput{ID: "dagger/dsl"},
	}); err != nil {
		t.Fatal(err)
	}
	saved, _, err = s.Note(ctx, "dang/dsl")
	if err != nil || !slices.Equal(saved.Context, []string{"dagger/dsl2"}) {
		t.Fatalf("accepted move did not rewrite context: %+v %v", saved.Context, err)
	}
}

func TestProposalMutualContextAcceptance(t *testing.T) {
	ctx := t.Context()
	srv, r, _ := apiServerWith(t)
	s := r.Store
	id, err := s.accept(ctx, "", "Mutual context", "", false)
	if err != nil {
		t.Fatal(err)
	}
	propose := func(in NoteInput) proposal {
		t.Helper()
		p, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: in})
		if err != nil {
			t.Fatalf("propose %s: %v", in.ID, err)
		}
		return p
	}
	readiness := func() map[string]string {
		t.Helper()
		var out struct {
			Reasons map[string]string `json:"reasons"`
		}
		call(t, srv, "GET", chats+"/"+id+"/proposals?readiness=", nil, 200, &out)
		return out.Reasons
	}

	// 1. Flagship informed-upstream + blocked downstream drafted in one turn.
	up := propose(NoteInput{ID: "dang/rescue", Kind: "TASK", Text: "Dang rescue", Labels: []string{"repo:vito/dang"}, Context: []string{"dagger/engine/rescue"}})
	down := propose(NoteInput{ID: "dagger/engine/rescue", Kind: "TASK", Text: "Engine rescue", Labels: []string{"repo:dagger/dagger"}, BlockedBy: []string{"dang/rescue"}})

	reasons := readiness()
	if reasons[up.Version] != "Missing context target" {
		t.Fatalf("upstream readiness = %q, want Missing context target", reasons[up.Version])
	}
	if reasons[down.Version] != "Blocked by dependencies" {
		t.Fatalf("downstream readiness = %q, want Blocked by dependencies", reasons[down.Version])
	}

	// Accept upstream first (satisfied by pending downstream draft in same conversation).
	acceptedUp, err := r.changeProposal(ctx, id, "accept", proposalRequest{Version: up.Version, Note: NoteInput{ID: "dang/rescue"}})
	if err != nil {
		t.Fatalf("accept upstream: %v", err)
	}
	// Starting upstream before downstream is accepted is refused.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"path": "dang/rescue", "acceptedVersion": acceptedUp.Version}, 400, nil)
	// Moving the still-pending downstream draft while accepted upstream references it is refused.
	ps, err := s.proposals(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	setMoveVersions(ps)
	var downMoveVer string
	for _, p := range ps {
		if p.Note.ID == "dagger/engine/rescue" {
			downMoveVer = p.MoveVersion
		}
	}
	if _, err := r.changeProposal(ctx, id, "move", proposalRequest{
		Turn: 1, Version: downMoveVer, Note: NoteInput{ID: "dagger/engine/rescue"}, To: "dagger/core/rescue", Reason: "Move",
	}); !errors.Is(err, errMoveConflict) {
		t.Fatalf("moving referenced pending draft should fail with conflict, got %v", err)
	}
	// Editing accepted upstream text (omitting context) while downstream is pending succeeds.
	if _, err := s.PutNote(ctx, NoteInput{ID: "dang/rescue", Kind: "TASK", Text: "Dang rescue v2"}); err != nil {
		t.Fatalf("edit upstream while peer draft pending: %v", err)
	}

	// Accept downstream second; now both exist and upstream is READY.
	if _, err := r.changeProposal(ctx, id, "accept", proposalRequest{Version: down.Version, Note: NoteInput{ID: "dagger/engine/rescue"}}); err != nil {
		t.Fatalf("accept downstream: %v", err)
	}
	x, err := s.NoteIndex(ctx)
	if err != nil || !x.Ready("dang/rescue") || !x.Blocked("dagger/engine/rescue") {
		t.Fatalf("after accepting both: ready=%v blocked=%v err=%v", x.Ready("dang/rescue"), x.Blocked("dagger/engine/rescue"), err)
	}

	// 2. Symmetric parallel context peers drafted in one turn.
	pA := propose(NoteInput{ID: "dang/typed", Kind: "TASK", Text: "Dang typed", Labels: []string{"repo:vito/dang"}, Context: []string{"dagger/engine/typed"}})
	pB := propose(NoteInput{ID: "dagger/engine/typed", Kind: "TASK", Text: "Engine typed", Labels: []string{"repo:dagger/dagger"}, Context: []string{"dang/typed"}})
	reasons = readiness()
	if reasons[pA.Version] != "Missing context target" || reasons[pB.Version] != "Missing context target" {
		t.Fatalf("symmetric readiness before accept: %+v", reasons)
	}
	if _, err := r.changeProposal(ctx, id, "accept", proposalRequest{Version: pA.Version, Note: NoteInput{ID: "dang/typed"}}); err != nil {
		t.Fatalf("accept peer A: %v", err)
	}
	// Once A is accepted, B's context target exists so B is ready.
	if r := readiness()[pB.Version]; r != "" {
		t.Fatalf("peer B readiness after A accepted = %q, want empty (ready)", r)
	}
	if _, err := r.changeProposal(ctx, id, "accept", proposalRequest{Version: pB.Version, Note: NoteInput{ID: "dagger/engine/typed"}}); err != nil {
		t.Fatalf("accept peer B: %v", err)
	}

	// 3. Dismissing a referenced pending draft cleans up the accepted note's unfulfilled context.
	p1 := propose(NoteInput{ID: "dang/drop-test", Kind: "TASK", Text: "Drop test", Context: []string{"dagger/drop-peer"}})
	p2 := propose(NoteInput{ID: "dagger/drop-peer", Kind: "TASK", Text: "Peer to dismiss"})
	if _, err := r.changeProposal(ctx, id, "accept", proposalRequest{Version: p1.Version, Note: NoteInput{ID: "dang/drop-test"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.changeProposal(ctx, id, "dismiss", proposalRequest{Version: p2.Version, Note: NoteInput{ID: "dagger/drop-peer"}}); err != nil {
		t.Fatal(err)
	}
	cleaned, hist, err := s.Note(ctx, "dang/drop-test")
	if err != nil || len(cleaned.Context) != 0 || len(hist) != 2 {
		t.Fatalf("dismissing referenced draft should prune dangling context: context=%v revs=%d err=%v", cleaned.Context, len(hist), err)
	}
}

func TestLegacyProposalWithoutContextField(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Legacy proposal", "", false)
	if err != nil {
		t.Fatal(err)
	}
	base, err := s.PutNote(ctx, NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export orders"})
	if err != nil {
		t.Fatal(err)
	}
	// Insert a pre-change pending revision proposal whose JSON omits "context" on both base and note.
	legacyNoteJSON := func(n Note) string {
		raw, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		delete(m, "context")
		out, _ := json.Marshal(m)
		return string(out)
	}
	draft := base
	draft.Text = "Export orders as CSV"
	record := `{"version":"legacy-v1","state":"pending","turns":[1],"base":` + legacyNoteJSON(base) + `,"note":` + legacyNoteJSON(draft) + `}`
	if _, err := s.db.ExecContext(ctx, `INSERT INTO conversation_proposals(conversation,target,pending,record) VALUES(?,?,1,?)`, id, base.ID, record); err != nil {
		t.Fatal(err)
	}

	ps, err := s.proposals(ctx, id)
	if err != nil || len(ps) != 1 || ps[0].Base == nil || ps[0].Base.Context == nil || ps[0].Note.Context == nil {
		t.Fatalf("legacy proposal read: %+v %v", ps, err)
	}
	// Edit and accept must NOT fail with 409 errBaseChanged.
	edited, err := r.changeProposal(ctx, id, "edit", proposalRequest{
		Version: ps[0].Version, Note: NoteInput{ID: base.ID, Kind: "TASK", Text: "Export orders as CSV (edited)", By: "USER"},
	})
	if err != nil {
		t.Fatalf("edit legacy proposal: %v", err)
	}
	if _, err := r.changeProposal(ctx, id, "accept", proposalRequest{
		Version: edited.Version, Note: NoteInput{ID: base.ID},
	}); err != nil {
		t.Fatalf("accept legacy proposal: %v", err)
	}
	saved, _, err := s.Note(ctx, base.ID)
	if err != nil || saved.Text != "Export orders as CSV (edited)" {
		t.Fatalf("accepted legacy proposal note: %+v %v", saved, err)
	}
}
