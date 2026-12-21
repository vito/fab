package fab

import (
	"net/http/httptest"
	"slices"
	"testing"
)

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
	call(t, srv, "POST", path, proposalRequest{Turn: 1, Version: req.Version, Note: req.Note,
		Edits: []proposalEdit{{"Source", ptr("New")}}}, 400, nil)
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
