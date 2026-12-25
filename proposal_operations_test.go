package fab

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestMoveAndRevise(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	const from, via, to = "atlas/editor/review-clicks", "atlas/clicks", "atlas/dont-guess-click-targets"
	const local = "In the editor, don’t track the pointer to guess which proposal the owner meant to click."
	const shared = "When a live update shifts controls, don’t use pointer history to guess which one the user meant to click."
	const keep = "\n\nKeep focus stable and approve only the exact version."
	n := NoteInput{ID: from, Kind: "DECISION", By: "USER", Text: local + keep,
		Labels: []string{"branch:fab/atlas/editor/1-ui", "pr:atlas#1"}, Evidence: []string{"check"}, Uploads: []ImageUpload{screenshot(t, 1)}}
	putNotes(t, r, n, NoteInput{ID: from + "/child", Kind: "TASK", Text: "Child"},
		NoteInput{ID: "atlas/inbox", Kind: "TASK", Text: "Inbox", BlockedBy: []string{from + "/child"}})
	id, err := s.accept(ctx, "", "Generalize", "", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(s, r))
	defer srv.Close()
	path := chats + "/" + id + "/proposals"
	var base proposalPage
	call(t, srv, "GET", path+"?id="+from, nil, 200, &base)
	key := NoteInput{ID: from}
	var p proposal
	edit := proposalRequest{Turn: 1, Note: key, BaseCitation: base.BaseCitation, Edits: []proposalEdit{{local, ptr(shared)}}}
	call(t, srv, "POST", path, edit, 200, &p)
	mv := proposalRequest{Turn: 1, Note: key, Version: p.Version, Operation: "move", To: via, Reason: "Generalize"}
	call(t, srv, "POST", path, mv, 200, &p)
	call(t, srv, "POST", path+"/accept", mv, 409, nil)
	owner := proposalRequest{Version: p.Version, Note: NoteInput{ID: from, Kind: n.Kind, Text: shared + keep + " Owner correction."}}
	call(t, srv, "POST", path+"/edit", owner, 200, &p)
	if err := s.checkpoint(ctx, turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.accept(ctx, id, "Use a clearer name", "", false); err != nil {
		t.Fatal(err)
	}
	mv.Turn, edit.Turn = 2, 2
	mv.To, mv.Version, mv.Reason = to, p.Version, "Also applies outside the editor"
	call(t, srv, "POST", path, mv, 200, &p)
	var page proposalPage
	call(t, srv, "GET", path+"?id="+from, nil, 200, &page)
	if page.Text != owner.Note.Text || page.To != to || page.Version != p.Version || page.BaseCitation != "" {
		t.Fatal(page)
	}
	edit.Version, edit.BaseCitation = page.Version, ""
	edit.Edits = []proposalEdit{{"the", ptr("a")}}
	call(t, srv, "POST", path, edit, 400, nil)
	edit.Edits = []proposalEdit{{" Owner correction.", ptr("")}}
	call(t, srv, "POST", path, edit, 200, &p)
	var d threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
	if len(d.Proposals) != 1 || d.Conversation.Pending != 1 || !slices.Equal(d.Proposals[0].Turns, []int{1, 2}) {
		t.Fatal(d)
	}
	got := d.Proposals[0]
	if got.Note.ID != from || got.Base.Text != n.Text || got.Note.Text != shared+keep || got.Move.To != to || got.Reason != mv.Reason ||
		!slices.Equal(got.Move.Notes, []string{from, from + "/child"}) || !slices.Equal(got.Move.References, []string{"atlas/inbox"}) {
		t.Fatal(got)
	}
	x, err := s.NoteIndex(ctx)
	if err != nil || x.Notes[from].Text != n.Text || x.Notes[to].ID != "" || x.Notes[via].ID != "" || feedHas(t, r, "scope.moved") {
		t.Fatal(x, err)
	}
	// A pre-upgrade tab can see the latest version without showing the diff.
	legacy := proposalRequest{Note: key, Version: p.Version, Operation: "move"}
	var conflict struct{ Error string }
	call(t, srv, "POST", path+"/accept", legacy, 409, &conflict)
	if !strings.Contains(conflict.Error, "reload") || feedHas(t, r, "scope.moved") {
		t.Fatal("expected reload before moving", conflict)
	}
	mv.Version, mv.Revise = p.Version, true
	call(t, srv, "POST", path+"/accept", mv, 200, nil)
	call(t, srv, "POST", path+"/accept", mv, 409, nil)
	saved, hist, err := s.Note(ctx, to)
	if err != nil || len(hist) != 2 || saved.Text != shared+keep || saved.By != n.By || !slices.Equal(saved.Labels, n.Labels) ||
		!slices.Equal(saved.Evidence, n.Evidence) || len(saved.Images) != 1 || !slices.Equal(saved.Images, got.Base.Images) {
		t.Fatal(saved, err)
	}
	var old struct{ Note Note }
	call(t, srv, "GET", "/v1/notes/"+base.BaseCitation, nil, 200, &old)
	if old.Note.ID != to || old.Note.Text != n.Text {
		t.Fatal(old)
	}
	x, err = s.NoteIndex(ctx)
	if err != nil || x.Notes[from].ID != "" || x.Notes[via].ID != "" || x.Notes[to+"/child"].Text != "Child" || !slices.Equal(x.Notes["atlas/inbox"].BlockedBy, []string{to + "/child"}) {
		t.Fatal(x, err)
	}
	b, err := s.Brief(ctx, BriefQuery{Scope: "atlas/inbox", Decisions: true})
	if err != nil || !strings.Contains(b, shared) || strings.Contains(b, local) {
		t.Fatal(b, err)
	}
}

func TestMoveRevisionMetadata(t *testing.T) {
	for _, field := range []string{"labels", "images"} {
		for _, order := range []string{"move first", "edit first", "owner edit"} {
			t.Run(field+"/"+order, func(t *testing.T) {
				ctx, s := t.Context(), openTestStore(t)
				r := &Runner{Store: s}
				in := NoteInput{ID: "atlas/editor/rule", Kind: "DECISION", Text: "Local"}
				if field == "labels" {
					in.Labels = []string{"branch:fab/atlas/editor/1-ui", "pr:atlas#1"}
				} else {
					img := screenshot(t, 1)
					img.Caption = "Example"
					in.Uploads = []ImageUpload{img}
				}
				base, err := s.PutNote(ctx, in)
				if err != nil {
					t.Fatal(err)
				}
				id, err := s.accept(ctx, "", "Share", "", false)
				if err != nil {
					t.Fatal(err)
				}
				var p proposal
				change := func(action string, req proposalRequest) {
					t.Helper()
					req.Turn, req.Version = 1, p.Version
					p, err = r.changeProposal(ctx, id, action, req)
					if err != nil {
						t.Fatal(err)
					}
				}
				move := proposalRequest{Note: NoteInput{ID: in.ID}, Operation: "move", To: "atlas/rule"}
				edit := NoteInput{ID: in.ID, Kind: in.Kind, Text: "Shared"}
				changed := edit
				if field == "images" {
					// Like proposeNote: repeat id and caption without a MIME type.
					edit.Images = []ImageRef{{ID: base.Images[0].ID, Caption: "Example"}}
					changed.Images = []ImageRef{{ID: base.Images[0].ID, Caption: "Changed"}}
				} else {
					changed.Labels = []string{"branch:elsewhere"}
				}
				refuse := func(req proposalRequest) {
					t.Helper()
					req.Turn, req.Version = 1, p.Version
					if _, err := r.changeProposal(ctx, id, "propose", req); err == nil {
						t.Fatal("accepted changed metadata")
					}
				}
				if order == "edit first" {
					change("propose", proposalRequest{Note: changed})
					refuse(move)
					edit.Labels = base.Labels
					change("propose", proposalRequest{Note: edit})
					change("propose", move)
				} else {
					change("propose", move)
					refuse(proposalRequest{Note: changed})
					if order == "owner edit" {
						change("edit", proposalRequest{Note: edit})
					} else {
						change("propose", proposalRequest{Note: edit})
					}
				}
				if !slices.Equal(p.Note.Labels, base.Labels) || !slices.Equal(p.Note.Images, base.Images) {
					t.Fatal("preview changed metadata", p.Note)
				}
				move.Revise = true
				change("accept", move)
				n, _, err := s.Note(ctx, move.To)
				if err != nil || n.Text != edit.Text || n.Rev != 2 || !slices.Equal(n.Labels, base.Labels) || !slices.Equal(n.Images, base.Images) {
					t.Fatal(n, err)
				}
			})
		}
	}
}

func TestMoveRevisionGuardrails(t *testing.T) {
	for _, scenario := range []string{"source", "child", "ref", "collision", "revision failure", "dismiss", "withdraw", "revert", "accept early", "rewrite"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, s := t.Context(), openTestStore(t)
			r := &Runner{Store: s}
			child := NoteInput{ID: "a/child", Kind: "TASK", Text: "Child"}
			root := NoteInput{ID: "a", Kind: "TASK", Text: "Original", BlockedBy: []string{child.ID}}
			ref := NoteInput{ID: "ref", Kind: "TASK", Text: "Outside", Context: []string{"a"}}
			putNotes(t, r, child, root, ref)
			id, err := s.accept(ctx, "", "Organize", "", false)
			if err != nil {
				t.Fatal(err)
			}
			var p proposal
			change := func(action string, req proposalRequest, success bool) {
				t.Helper()
				req.Turn, req.Version, req.Note.ID = 1, p.Version, "a"
				got, err := r.changeProposal(ctx, id, action, req)
				if success != (err == nil) {
					t.Fatalf("%s: %v %v", action, err, got)
				}
				if scenario == "revision failure" && action == "accept" && !strings.Contains(err.Error(), "revision failed") {
					t.Fatalf("did not reach the second write: %v", err)
				}
				if success {
					p = got
				}
			}
			move := proposalRequest{Operation: "move", To: "b", Reason: "Rename"}
			change("propose", move, true)
			late := proposalRequest{Turn: 1, Version: p.Version, Note: NoteInput{ID: "a"}, Edits: []proposalEdit{{"Original", ptr("Late")}}}
			if scenario != "accept early" {
				change("propose", proposalRequest{Note: NoteInput{Kind: "TASK", Text: "Revised"}}, true)
				change("propose", proposalRequest{Operation: "deletion"}, false)
				change("propose", proposalRequest{Note: NoteInput{Kind: "TASK", Text: "Revised", By: "USER"}}, false)
			}
			move.Revise = scenario != "accept early" && scenario != "revert"
			switch scenario {
			case "source":
				putNotes(t, r, root)
			case "child":
				putNotes(t, r, child)
			case "ref":
				putNotes(t, r, ref)
			case "collision":
				putNotes(t, r, NoteInput{ID: "b", Kind: "TASK", Text: "Occupied"})
			case "revision failure":
				if _, err := s.db.Exec(`CREATE TRIGGER refuse_revision BEFORE INSERT ON note_revisions WHEN new.id='b' BEGIN SELECT RAISE(ABORT,'revision failed'); END`); err != nil {
					t.Fatal(err)
				}
			case "dismiss", "withdraw":
				change(scenario, proposalRequest{Reason: "Not needed"}, true)
			case "revert", "accept early", "rewrite":
				if scenario == "revert" {
					change("propose", proposalRequest{Edits: []proposalEdit{{"Revised", ptr("Original")}}}, true)
				}
				change("accept", move, true)
				if _, err := r.changeProposal(ctx, id, "propose", late); err != errProposalChanged {
					t.Fatal("late edit", err)
				}
				want, rev := "Original", 1
				if scenario == "rewrite" {
					want, rev = "Revised", 2
				}
				n, hist, err := s.Note(ctx, "b")
				if err != nil || !slices.Equal(n.BlockedBy, []string{"b/child"}) || n.Text != want || len(hist) != rev {
					t.Fatal(n, err)
				}
				if scenario == "rewrite" {
					ps, err := s.proposals(ctx, id)
					if err != nil || len(ps) != 1 {
						t.Fatal(ps, err)
					}
					receipt := ps[0].Note
					if receipt.ID != "a" || receipt.Rev != n.Rev || !receipt.UpdatedAt.Equal(n.UpdatedAt) || !slices.Equal(receipt.BlockedBy, n.BlockedBy) {
						t.Fatal("receipt disagrees with saved revision", receipt, n)
					}
				}
				return
			}
			change("accept", move, false)
			x, err := s.NoteIndex(ctx)
			if err != nil || x.Notes["a"].Text != root.Text || x.Notes[child.ID].Text != child.Text || !slices.Equal(x.Notes["ref"].Context, ref.Context) || feedHas(t, r, "scope.moved") {
				t.Fatal("partial move", x, err)
			}
			ps, err := s.proposals(ctx, id)
			if err != nil || len(ps) != 1 || ps[0].Version != p.Version || ps[0].Note.Text != "Revised" {
				t.Fatal(ps, err)
			}
		})
	}
}

// The paths a withdrawn move would have changed are history: moving them
// later doesn't rewrite what the owner was shown.
func TestWithdrawnMoveKeepsPreview(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	putNotes(t, r,
		NoteInput{ID: "reports/orders", Kind: "TASK", Text: "Export orders"},
		NoteInput{ID: "reports/orders/privacy", Kind: "TASK", Text: "Hide private fields"},
		NoteInput{ID: "reports/ship", Kind: "TASK", Text: "Publish", BlockedBy: []string{"reports/orders"}})
	id, err := s.accept(ctx, "", "Organize", "", false)
	if err != nil {
		t.Fatal(err)
	}
	req := proposalRequest{Turn: 1, Note: NoteInput{ID: "reports/orders"}, Operation: "move", To: "reports/sales", Reason: "Use the team name"}
	p, err := r.changeProposal(ctx, id, "propose", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.changeProposal(ctx, id, "withdraw", proposalRequest{Turn: 1, Note: req.Note, Version: p.Version, Reason: "Keep the name"}); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{"reports/orders/privacy": "reports/orders/redaction", "reports/ship": "reports/publish"} {
		if err := r.MoveScope(ctx, from, to); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(Handler(s, r))
	defer srv.Close()
	var d threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
	if len(d.Proposals) != 1 {
		t.Fatal(d.Proposals)
	}
	got := d.Proposals[0]
	if got.State != "withdrawn" || got.Withdrawal != "Keep the name" || got.Reason != req.Reason || got.Move == nil || got.Move.To != req.To ||
		!slices.Equal(got.Move.Notes, []string{"reports/orders", "reports/orders/privacy"}) || !slices.Equal(got.Move.References, []string{"reports/ship"}) {
		t.Fatal(got, got.Move)
	}
}

func TestOperationReview(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	r := &Runner{Store: s}
	putNotes(t, r,
		NoteInput{ID: "atlas/a", Kind: "TASK", Text: "Source"},
		NoteInput{ID: "atlas/a/context", Kind: "DECISION", Text: "Keep me"},
		NoteInput{ID: "atlas/b", Kind: "TASK", Text: "Wait", BlockedBy: []string{"atlas/a"}})
	id, err := s.accept(ctx, "", "Organize", "", false)
	if err != nil {
		t.Fatal(err)
	}
	path := chats + "/" + id + "/proposals"
	h := Handler(s, r)
	srv := httptest.NewServer(h)
	defer srv.Close()
	for _, endpoint := range []struct{ method, path string }{
		{"POST", path + "/accept"}, {"POST", path + "/dismiss"}, {"POST", path + "/edit"},
		{"POST", "/v1/scopes/atlas%2Fa/move"}, {"DELETE", "/v1/notes/atlas%2Fa?preview=1"}, {"DELETE", "/v1/notes/atlas%2Fa"},
	} {
		for header, value := range map[string]string{"X-Fab-Client": "chief", "X-Fab-Persistent": "1"} {
			req := httptest.NewRequest(endpoint.method, endpoint.path, nil)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(header, value)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 403 {
				t.Fatalf("%s %s: %d", endpoint.path, header, w.Code)
			}
		}
	}
	var p proposal
	req := proposalRequest{Turn: 1, Operation: "move", Note: NoteInput{ID: "/atlas/a"}, To: "atlas/b"}
	call(t, srv, "POST", path, req, 409, nil)
	req.To = "atlas/a/inside"
	call(t, srv, "POST", path, req, 409, nil)
	req.To = "atlas/orders"
	call(t, srv, "POST", path, req, 200, &p)
	if p.Move == nil || !slices.Equal(p.Move.Notes, []string{"atlas/a", "atlas/a/context"}) || !slices.Equal(p.Move.References, []string{"atlas/b"}) || feedHas(t, r, "scope.moved") {
		t.Fatal(p)
	}
	req.Version = p.Version
	req.Operation = ""
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	call(t, srv, "POST", path+"/edit", req, 400, nil)
	req.Operation = "move"
	putNotes(t, r, NoteInput{ID: "atlas/a/new", Kind: "DECISION", Text: "Late"})
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	req.To = "/archive/orders"
	call(t, srv, "POST", path, req, 200, &p)
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	req.Version, req.To = p.Version, "substituted"
	call(t, srv, "POST", path+"/accept", req, 200, nil)
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	x, err := s.NoteIndex(ctx)
	if err != nil || x.Notes["archive/orders/new"].Text != "Late" || !slices.Equal(x.Notes["atlas/b"].BlockedBy, []string{"archive/orders"}) {
		t.Fatal(x, err)
	}

	req = proposalRequest{Turn: 1, Operation: "deletion", Note: NoteInput{ID: "archive/orders"}}
	call(t, srv, "POST", path, req, 200, &p)
	req.Version = p.Version
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Version: req.Version, Note: req.Note,
		Edits: []proposalEdit{{"Source", ptr("New")}}}, 400, nil)
	call(t, srv, "POST", path+"/accept", req, 428, nil)
	preview, err := r.PreviewDelete(ctx, "note", req.Note.ID)
	if err != nil {
		t.Fatal(err)
	}
	req.Token = preview.Token
	putNotes(t, r, NoteInput{ID: "another", Kind: "TASK", Text: "New dependency", BlockedBy: []string{req.Note.ID}})
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	if _, _, err := s.Note(ctx, req.Note.ID); err != nil {
		t.Fatal(err)
	}
	preview, err = r.PreviewDelete(ctx, "note", req.Note.ID)
	if err != nil {
		t.Fatal(err)
	}
	req.Token = preview.Token
	call(t, srv, "POST", path+"/accept", req, 200, nil)
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	x, err = s.NoteIndex(ctx)
	if err != nil || x.Notes[req.Note.ID].ID != "" || x.Notes["archive/orders/context"].Text != "Keep me" || len(x.Notes["atlas/b"].BlockedBy)+len(x.Notes["another"].BlockedBy) != 0 {
		t.Fatal(x, err)
	}
	req = proposalRequest{Turn: 1, Operation: "deletion", Note: NoteInput{ID: "another"}}
	call(t, srv, "POST", path, req, 200, &p)
	req.Version = p.Version
	putNotes(t, r, NoteInput{ID: "another", Kind: "TASK", Text: "Changed"})
	call(t, srv, "POST", path+"/accept", req, 409, nil)
	call(t, srv, "POST", path+"/dismiss", req, 200, nil)
	var d threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
	if len(d.Proposals) != 3 || d.Conversation.Pending != 0 || d.Proposals[2].State != "dismissed" || d.Proposals[1].State != "accepted" || d.Proposals[0].State != "accepted" {
		t.Fatal(d)
	}
}
