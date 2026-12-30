package fab

import (
	"errors"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestEditProposal(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	putNotes(t, r, NoteInput{ID: "atlas/import", Kind: "TASK", Text: "Import"}, NoteInput{ID: "policy", Kind: "DECISION", Text: "Policy"})
	id, err := s.accept(ctx, "", "Revise", "", false, screenshot(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	thread, err := s.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(s, r))
	defer srv.Close()
	path := chats + "/" + id + "/proposals"
	const target = "atlas/export"
	read := func() proposalPage {
		t.Helper()
		var page proposalPage
		url := path + "?id=%2Fatlas%2Fexport"
		call(t, srv, "GET", url, nil, 200, &page)
		if page.NextOffset == 0 {
			t.Fatal("missing next page")
		}
		for page.NextOffset != 0 {
			var tail proposalPage
			call(t, srv, "GET", url+"&offset="+strconv.Itoa(page.NextOffset), nil, 200, &tail)
			if tail.NextOffset != 0 && tail.NextOffset <= page.NextOffset || tail.Version != page.Version || tail.BaseCitation != page.BaseCitation {
				t.Fatal("inconsistent pages")
			}
			page.NextOffset = tail.NextOffset
			page.Text += tail.Text
		}
		return page
	}
	prefix := "Export\n\n```sh\nrun $INPUT\n```\n\n" + strings.Repeat("- Keep café.\n", 800)
	const table = "\n\n| Case | Expected |\n| --- | --- |\n| Empty | OK |"
	n := NoteInput{ID: target, Kind: "TASK", By: "USER", Text: prefix + "Retry every 30 seconds." + table,
		Evidence: []string{"pr:123"}, Labels: []string{"repo:sample/atlas"}, BlockedBy: []string{"atlas/import"}, Context: []string{"policy"}, Images: thread.replay()[0].Images}
	var draft proposal
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Note: n}, 200, &draft)
	edit := proposalRequest{Turn: 1, Version: draft.Version, Note: NoteInput{ID: target}, Edits: []proposalEdit{
		{"| Empty | OK |", ptr("| Empty | OK |\n| Late | Retry |")}, {"Retry every 30 seconds.", ptr("Retry every 60 seconds.")},
	}}
	n.Text += "\n\nOwner: keep totals."
	var owner proposal
	call(t, srv, "POST", path+"/edit", proposalRequest{Version: draft.Version, Note: n}, 200, &owner)
	call(t, srv, "POST", path, edit, 409, nil)
	page := read()
	if page.State != "pending" || page.Version != owner.Version || page.Text != n.Text || page.BaseCitation != "" {
		t.Fatal("scoped read lost owner edit")
	}
	edit.Version = page.Version
	var receipt map[string]string
	call(t, srv, "POST", path, edit, 200, &receipt)
	if len(receipt) != 2 || receipt["state"] != "pending" || receipt["version"] == "" || receipt["version"] == page.Version {
		t.Fatal(receipt)
	}
	review := proposalRequest{Version: page.Version, Note: NoteInput{ID: target}}
	call(t, srv, "POST", path+"/accept", review, 409, nil)
	if _, _, err := s.Note(ctx, target); !errors.Is(err, ErrNotFound) {
		t.Fatal("note written before acceptance", err)
	}
	want := owner.Note
	want.Text = prefix + "Retry every 60 seconds." + table + "\n| Late | Retry |\n\nOwner: keep totals."
	check := func(got Note) {
		t.Helper()
		got.Rev, got.CreatedAt, got.UpdatedAt, got.Citation = want.Rev, want.CreatedAt, want.UpdatedAt, want.Citation
		if !reflect.DeepEqual(got, want) {
			t.Fatal("unrelated changes to text or metadata")
		}
	}
	var detail threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &detail)
	if len(detail.Proposals) != 1 || detail.Proposals[0].Version != receipt["version"] {
		t.Fatal("expected one reviewable draft")
	}
	versions, err := s.draftVersions(ctx, id, 0)
	if err != nil || len(versions) != 3 || !reflect.DeepEqual(versions[1].Note, owner.Note) || detail.Proposals[0].OwnerEdit || detail.Proposals[0].Edits != 2 {
		t.Fatal("comparison must start from the owner's saved version", err)
	}
	check(detail.Proposals[0].Note)
	review.Version = receipt["version"]
	call(t, srv, "POST", path+"/accept", review, 200, nil)
	stored, hist, err := s.Note(ctx, target)
	if err != nil || len(hist) != 1 {
		t.Fatal(err)
	}
	check(stored)

	page = read()
	if page.State != "accepted" || page.Version == review.Version || page.BaseCitation == "" || page.BaseCitation != stored.Citation || page.Text != want.Text {
		t.Fatal("missing current stored revision")
	}
	edit.Edits = []proposalEdit{{"\n| Late | Retry |", ptr("")}}
	edit.Version = review.Version
	call(t, srv, "POST", path, edit, 409, nil) // accepted while editing
	edit.Version = page.Version
	call(t, srv, "POST", path, edit, 409, nil) // settled version alone isn't an edit source
	edit.BaseCitation = page.BaseCitation
	call(t, srv, "POST", path, edit, 200, &receipt)
	call(t, srv, "POST", path, edit, 409, nil) // a draft appeared
	edit.Version = receipt["version"]
	call(t, srv, "POST", path, edit, 409, nil) // cannot switch to pending with the right version but wrong source
	var ps []proposal
	call(t, srv, "GET", path, nil, 200, &ps)
	if len(ps) != 2 || ps[0].State != "accepted" || ps[1].Base == nil || ps[1].State != "pending" {
		t.Fatal("new amendment should retain the outcome and diff base")
	}
	check(*ps[1].Base)
	stored, _, err = s.Note(ctx, target)
	if err != nil || stored.Rev != 1 {
		t.Fatal("amendment escaped review", err)
	}
	check(stored)
	want.Text = strings.Replace(want.Text, "\n| Late | Retry |", "", 1)
	check(ps[1].Note)
	review.Version = receipt["version"]
	call(t, srv, "POST", path+"/accept", review, 200, nil)
	stored, hist, err = s.Note(ctx, target)
	if err != nil || len(hist) != 2 {
		t.Fatal(err)
	}
	check(stored)
}

func TestProposalEditSources(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Revise", "", false)
	if err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, NoteInput{ID: "atlas", Kind: "TASK", Text: "Export"}, NoteInput{
		ID: "atlas/format", Kind: "QUESTION", Text: "Format?", Agent: "waiting", Design: ptr(false),
		Blocking: ptr(true), Options: []string{"CSV", "JSON"}, Recommended: "CSV",
	})
	page, err := s.proposalSource(ctx, id, "atlas/format")
	if err != nil {
		t.Fatal(err)
	}
	edit := proposalRequest{Turn: 1, Note: NoteInput{ID: page.ID}, BaseCitation: page.BaseCitation, Edits: []proposalEdit{{"Format?", ptr("Which format?")}}}
	p, err := r.changeProposal(ctx, id, "propose", edit)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := r.changeProposal(ctx, id, "accept", proposalRequest{Version: p.Version, Note: edit.Note})
	if n := accepted.Note; err != nil || n.Text != "Which format?" || n.Design || !n.Blocking || n.Agent != "waiting" || n.Recommended != "CSV" || len(n.Options) != 2 {
		t.Fatal(n, err)
	}
	for _, action := range []string{"dismiss", "withdraw", "move"} {
		in := NoteInput{ID: "atlas/" + action, Kind: "TASK", Text: "Draft"}
		p, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: in})
		if err != nil {
			t.Fatal(err)
		}
		review := proposalRequest{Turn: 1, Note: in, Version: p.Version, Reason: "Changed", To: "other"}
		if action == "move" {
			ps, err := s.proposals(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			setMoveVersions(ps)
			review.Version = ps[len(ps)-1].MoveVersion
		}
		if _, err := r.changeProposal(ctx, id, action, review); err != nil {
			t.Fatal(err)
		}
		late := proposalRequest{Turn: 1, Note: NoteInput{ID: in.ID}, Version: p.Version, Edits: []proposalEdit{{"Draft", ptr("New")}}}
		if _, err := r.changeProposal(ctx, id, "propose", late); !errors.Is(err, errProposalChanged) {
			t.Fatal(action, err)
		}
	}
}

func TestProposalEditConflicts(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Revise", "", false)
	if err != nil {
		t.Fatal(err)
	}
	n := NoteInput{ID: "atlas", Kind: "TASK", Text: "Title\naaa repeat repeat"}
	putNotes(t, r, n)
	srv := httptest.NewServer(Handler(s, r))
	defer srv.Close()
	path := chats + "/" + id + "/proposals"
	var page proposalPage
	call(t, srv, "GET", path+"?id=atlas", nil, 200, &page)
	if page.State != "none" || page.Version != "" || page.Text != n.Text || page.BaseCitation == "" {
		t.Fatal(page)
	}
	first := proposalEdit{"Title", ptr("Heading")}
	req := proposalRequest{Turn: 1, Note: NoteInput{ID: n.ID}, BaseCitation: page.BaseCitation, Edits: []proposalEdit{first}}
	// The same path, text and revision number need not mean the same note.
	preview, err := r.PreviewDelete(ctx, "note", n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Delete(ctx, "note", n.ID, DeleteOptions{Token: preview.Token}); err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, n)
	call(t, srv, "POST", path, req, 409, nil)
	call(t, srv, "GET", path+"?id=atlas", nil, 200, &page)
	req.BaseCitation = page.BaseCitation
	putNotes(t, r, n)
	call(t, srv, "POST", path, req, 409, nil)
	call(t, srv, "GET", path+"?id=atlas", nil, 200, &page)
	req.BaseCitation = page.BaseCitation
	var receipt proposalPage
	call(t, srv, "POST", path, req, 200, &receipt)
	req.Version, req.BaseCitation = receipt.Version, ""
	for _, edits := range [][]proposalEdit{
		{{"", ptr("add")}}, {{"Heading", nil}}, {{"repeat", ptr("")}}, {{"aa", ptr("")}},
		{{"Heading", ptr("Title")}, {"Title", ptr("New")}}, // matches only after the first edit
		{{"Heading", ptr("A")}, {"ding", ptr("B")}},
		{{"Heading\naaa repeat repeat", ptr("  ")}},
	} {
		req.Edits = edits
		call(t, srv, "POST", path, req, 400, nil)
	}
	var unchanged proposalPage
	call(t, srv, "GET", path+"?id=atlas", nil, 200, &unchanged)
	if unchanged.Version != req.Version || unchanged.Text != "Heading\naaa repeat repeat" || unchanged.BaseCitation != "" {
		t.Fatal("failed batch changed draft", unchanged)
	}
	putNotes(t, r, n)
	req.Edits = []proposalEdit{{"Heading", ptr("Title")}}
	call(t, srv, "POST", path, req, 409, nil)
	req.Edits = nil
	call(t, srv, "POST", path+"/accept", req, 409, nil)
}
