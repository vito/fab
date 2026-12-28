package fab

import (
	"errors"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMoveDraftTree(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Plan review", "", false, screenshot(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	thread, err := s.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	images := thread.replay()[0].Images
	srv := httptest.NewServer(Handler(s, r))
	defer srv.Close()
	path := chats + "/" + id + "/proposals"
	list := func() []proposal {
		var ps []proposal
		call(t, srv, "GET", path, nil, 200, &ps)
		return ps
	}
	const from, to = "atlas/gate/check", "atlas/gate/review"
	putNotes(t, r, NoteInput{ID: "prior", Kind: "DECISION", Text: "Prior decision"})
	prior, _, err := s.Note(ctx, "prior")
	if err != nil || prior.Citation == "" {
		t.Fatal(prior, err)
	}
	blocking := true
	for _, n := range []NoteInput{
		{ID: from, Kind: "TASK", Text: "Review", Labels: []string{"repo:sample/atlas"}, Evidence: []string{"/" + from + "/run", "run:42"}},
		{ID: from + "/mode", Kind: "QUESTION", Text: "What mode?", Blocking: &blocking, Options: []string{"fast", "full"}, Recommended: "fast"},
		{ID: from + "/run", Kind: "RESULT", Text: "Initial", Images: images},
		{ID: "atlas/ship", Kind: "TASK", Text: "Wait for " + from, BlockedBy: []string{from, from + "/mode"}, Evidence: []string{from + "/run", "See " + from, prior.Citation}},
		{ID: from + "s", Kind: "DECISION", Text: "Neighbor"},
	} {
		call(t, srv, "POST", path, proposalRequest{Turn: 1, Note: n}, 200, nil)
	}
	before := list()
	move := proposalRequest{Turn: 1, Note: NoteInput{ID: from}, Version: before[0].MoveVersion, To: to, Reason: "Clearer"}
	call(t, srv, "POST", path+"/move", move, 403, nil)
	if err := s.checkpoint(ctx, turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.accept(ctx, id, "Rename", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.changeProposal(ctx, id, "move", move); !errors.Is(err, errBusy) {
		t.Fatal(err)
	}
	move.Turn = 2
	call(t, srv, "POST", path+"/edit", proposalRequest{Version: before[2].Version, Note: NoteInput{ID: from + "/run", Kind: "RESULT", Text: "Owner correction", By: "USER"}}, 200, nil)
	if _, err := r.changeProposal(ctx, id, "move", move); !errors.Is(err, errProposalChanged) {
		t.Fatalf("stale after child edit: %v", err)
	}
	before = list()
	move.Version = before[0].MoveVersion
	if _, err := r.changeProposal(ctx, id, "move", move); err != nil {
		t.Fatal(err)
	}
	mid := list()
	for i, old := range before[:4] {
		if mid[i].Version == old.Version || !slices.Equal(mid[i].Turns, []int{1, 2}) {
			t.Fatal(mid[i])
		}
		for _, action := range []string{"accept", "edit", "dismiss"} {
			call(t, srv, "POST", path+"/"+action, proposalRequest{Version: old.Version, Note: NoteInput{ID: old.Note.ID}}, 409, nil)
		}
	}
	move.Note.ID, move.Version, move.To = to+"/run", mid[2].MoveVersion, to+"/evidence"
	if _, err := r.changeProposal(ctx, id, "move", move); err != nil {
		t.Fatal(err)
	}
	var d threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
	ps := d.Proposals
	if len(ps) != 5 || d.Conversation.Pending != 5 || ps[0].Note.ID != to || !ps[0].StartCandidate || ps[4].Version != before[4].Version ||
		ps[1].Prerequisite != to || ps[2].Prerequisite != to || ps[1].Note.ID != to+"/mode" || !ps[1].Note.Blocking || ps[1].Note.Recommended != "fast" ||
		ps[2].Note.ID != move.To || len(ps[2].DraftMoves) != 2 || ps[2].Note.Text != "Owner correction" || ps[2].Note.By != "USER" || !slices.Equal(ps[2].Note.Images, images) ||
		!slices.Equal(ps[0].Note.Evidence, []string{"/" + move.To, "run:42"}) || !slices.Equal(ps[3].Note.BlockedBy, []string{to, to + "/mode"}) ||
		!slices.Equal(ps[3].Note.Evidence, []string{move.To, "See " + from, prior.Citation}) || ps[3].Note.Text != "Wait for "+from {
		t.Fatal(d)
	}
	accept := func(p proposal, status int) {
		call(t, srv, "POST", path+"/accept", proposalRequest{Version: p.Version, Note: NoteInput{ID: p.Note.ID}}, status, nil)
	}
	accept(mid[0], 409) // same path, stale evidence
	accept(ps[1].proposal, 400)
	accept(ps[2].proposal, 400)
	if x, err := s.NoteIndex(ctx); err != nil || len(x.Notes) != 1 || len(x.WS) != 0 || x.Notes[prior.ID].Rev != prior.Rev {
		t.Fatal(x, err)
	}
	for _, p := range ps[:4] {
		accept(p.proposal, 200)
	}
	x, err := s.NoteIndex(ctx)
	if err != nil || len(x.WS) != 0 || len(x.Notes) != 5 || !x.Blocked(to) || !x.Blocked("atlas/ship") || !slices.Equal(x.Notes[move.To].Images, images) {
		t.Fatal(x, err)
	}
}

func TestMoveDraftConflicts(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Rename", "", false)
	if err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, NoteInput{ID: "real", Kind: "TASK", Text: "Actual"})
	change := func(action string, req proposalRequest) proposal {
		t.Helper()
		p, err := r.changeProposal(ctx, id, action, req)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	list := func() []proposal {
		ps, err := s.proposals(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		setMoveVersions(ps)
		return ps
	}
	for _, path := range []string{"draft", "draft/sub", "taken/sub", "declined"} {
		change("propose", proposalRequest{Turn: 1, Note: NoteInput{ID: path, Kind: "TASK", Text: path}})
	}
	before := list()
	change("dismiss", proposalRequest{Version: before[3].Version, Note: NoteInput{ID: "declined"}})
	refuse := func(source proposal, dest, why string) {
		t.Helper()
		before := list()
		_, err := r.changeProposal(ctx, id, "move", proposalRequest{Turn: 1, Version: source.MoveVersion, Note: NoteInput{ID: source.Note.ID}, To: dest, Reason: why})
		if err == nil || !reflect.DeepEqual(before, list()) {
			t.Fatalf("move to %s: %v, %v", dest, err, list())
		}
	}
	root := list()[0]
	for _, dest := range []string{"real", "taken", "declined", "draft", "draft/new", "../bad", ""} {
		refuse(root, dest, "Rename")
	}
	refuse(root, "next", " ")
	refuse(root, "next", strings.Repeat("a", 241))
	change("dismiss", proposalRequest{Version: before[1].Version, Note: NoteInput{ID: "draft/sub"}})
	refuse(root, "next", "After child dismissal")
	change("propose", proposalRequest{Turn: 1, Note: NoteInput{ID: "real", Kind: "TASK", Text: "Revision", BlockedBy: []string{"draft"}}})
	ps := list()
	refuse(ps[4], "next", "Revision")
	refuse(ps[0], "next", "Would rewrite a revision") // rollback after updating root
}

func TestMoveDraftContext(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Move context drafts", "", false)
	if err != nil {
		t.Fatal(err)
	}
	propose := func(in NoteInput) {
		t.Helper()
		if _, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: in}); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []proposal {
		ps, err := s.proposals(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		setMoveVersions(ps)
		return ps
	}
	propose(NoteInput{ID: "dagger/old", Kind: "TASK", Text: "Engine side"})
	propose(NoteInput{ID: "dagger/old/sub/dec", Kind: "DECISION", Text: "Sub decision"})
	propose(NoteInput{ID: "dang/peer", Kind: "TASK", Text: "Dang peer", Context: []string{"dagger/old", "dagger/old/sub"}})

	ps := list()
	if _, err := r.changeProposal(ctx, id, "move", proposalRequest{
		Turn: 1, Version: ps[0].MoveVersion, Note: NoteInput{ID: "dagger/old"}, To: "dagger/new", Reason: "Better name",
	}); err != nil {
		t.Fatal(err)
	}
	after := list()
	if !slices.Equal(after[2].Note.Context, []string{"dagger/new", "dagger/new/sub"}) {
		t.Fatalf("draft context not remapped: %+v", after[2].Note.Context)
	}
	// Moving dang/peer inside its own context target dagger/new is refused.
	if _, err := r.changeProposal(ctx, id, "move", proposalRequest{
		Turn: 1, Version: after[2].MoveVersion, Note: NoteInput{ID: "dang/peer"}, To: "dagger/new/peer", Reason: "Bad move",
	}); !errors.As(err, new(ErrInvalidNote)) {
		t.Fatalf("moving draft under its own context target should fail: %v", err)
	}
}
