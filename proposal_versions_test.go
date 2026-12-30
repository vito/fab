package fab

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Two authors, a fields-only change with images, a move and a restart: the
// history has each version as it was, by whom and when. Outcomes add none.
func TestProposalVersions(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	s, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Plan it", "", false, screenshot(t, 2), screenshot(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	x, err := s.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	images := x[0].Images
	change := func(action string, req proposalRequest) proposal {
		t.Helper()
		p, err := r.changeProposal(ctx, id, action, req)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	note := NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export\n\nAs CSV.", Images: images[:1]}
	p := change("propose", proposalRequest{Turn: 1, Note: note})
	note.Text = "Export\n\nAs JSON."
	p = change("edit", proposalRequest{Version: p.Version, Note: note})
	note.Images = images[1:]
	p = change("propose", proposalRequest{Turn: 1, Version: p.Version, Note: note})
	ps, err := s.proposals(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	setMoveVersions(ps)
	p = change("move", proposalRequest{Turn: 1, Version: ps[0].MoveVersion, Note: NoteInput{ID: note.ID}, To: "orion/export", Reason: "Belongs there"})
	change("dismiss", proposalRequest{Version: p.Version, Note: NoteInput{ID: "orion/export"}})
	s.Close()

	if s, err = OpenStore(db); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := httptest.NewServer(Handler(s, &Runner{Store: s}))
	defer srv.Close()
	var got struct{ Versions []draftVersion }
	call(t, srv, "GET", chats+"/"+id+"/proposals/0/versions", nil, 200, &got)
	call(t, srv, "GET", chats+"/"+id+"/proposals/1/versions", nil, 404, nil)
	want := []struct {
		author, path, text string
		image              ImageRef
	}{
		{"chief", "atlas/export", "Export\n\nAs CSV.", images[0]},
		{"owner", "atlas/export", "Export\n\nAs JSON.", images[0]},
		{"chief", "atlas/export", "Export\n\nAs JSON.", images[1]},
		{"chief", "orion/export", "Export\n\nAs JSON.", images[1]},
	}
	if len(got.Versions) != len(want) || got.Versions[3].Version != p.Version {
		t.Fatalf("%+v", got.Versions)
	}
	for i, v := range got.Versions {
		if v.Author != want[i].author || v.Note.ID != want[i].path || v.Note.Text != want[i].text ||
			!slices.Equal(v.Note.Images, []ImageRef{want[i].image}) || time.Since(parseT(v.At)) > time.Hour {
			t.Fatalf("version %d: %+v", i, v)
		}
	}
	var d threadDetail
	call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
	if h := d.Proposals[0].draftHistory; h.Edits != 3 || h.EditedAt != got.Versions[3].At || h.Seen != "" || h.SeenText != nil {
		t.Fatalf("%+v", h)
	}

	// An earlier version keeps its image after its turn has gone, and the
	// draft's removal lets all of it go.
	count := func(table string) (n int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := s.db.Exec(`DELETE FROM conversation_turns`); err != nil || count("private_images") != 2 {
		t.Fatal(count("private_images"), err)
	}
	if _, err := s.db.Exec(`DELETE FROM conversation_proposals`); err != nil || count("private_images") != 0 || count("proposal_versions") != 0 {
		t.Fatal(count("private_images"), count("proposal_versions"), err)
	}
}

// What the owner last had open survives a reload, only goes forward and is
// his alone. It doesn't count as activity in the conversation.
func TestProposalSeen(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Plan it", "", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(s, r))
	defer srv.Close()
	path := chats + "/" + id + "/proposals"
	propose := func(version, text string) (p proposal) {
		t.Helper()
		call(t, srv, "POST", path, proposalRequest{Turn: 1, Version: version, Note: NoteInput{ID: "atlas", Kind: "TASK", Text: text}}, 200, &p)
		return p
	}
	first := propose("", "Export as CSV")
	seen := func(version string, status int) {
		t.Helper()
		call(t, srv, "POST", path+"/seen", map[string]any{"slot": 0, "version": version}, status, nil)
	}
	detail := func() (d threadDetail) {
		t.Helper()
		call(t, srv, "GET", chats+"/"+id, nil, 200, &d)
		return d
	}
	before := detail().Conversation.UpdatedAt
	seen("unknown", 404)
	call(t, srv, "POST", path+"/seen", map[string]any{"slot": 1, "version": first.Version}, 404, nil)
	seen(first.Version, 200)
	d := detail()
	if h := d.Proposals[0].draftHistory; h.Seen != first.Version || h.SeenText != nil || d.Conversation.UpdatedAt != before {
		t.Fatalf("%+v", h)
	}
	second := propose(first.Version, "Export as JSON")
	h := detail().Proposals[0].draftHistory
	if h.Seen != first.Version || h.SeenText == nil || h.SeenText.Note.Text != "Export as CSV" || h.Edits != 1 {
		t.Fatalf("%+v", h)
	}
	seen(second.Version, 200)
	seen(first.Version, 200) // another tab, late
	if h = detail().Proposals[0].draftHistory; h.Seen != second.Version || h.SeenText != nil {
		t.Fatalf("%+v", h)
	}
	req := httptest.NewRequest("POST", path+"/seen", strings.NewReader(`{"slot":0,"version":"`+second.Version+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Fab-Client", "chief")
	rec := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatal("the chief marked a draft as seen", rec.Code)
	}
}

// A draft stored before versions were kept has only the comparison it had.
// Nothing invents a date for it, before or after its next change.
func TestLegacyProposalVersions(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	r := &Runner{Store: s}
	id, err := s.accept(ctx, "", "Plan it", "", false)
	if err != nil {
		t.Fatal(err)
	}
	note := func(text string) Note {
		n := Note{ID: "atlas", Kind: "TASK", Status: "OPEN", By: "USER", Text: text}
		normalizeStoredNote(&n)
		return n
	}
	was := note("Export as CSV")
	old := proposal{Version: "old", State: "pending", Turns: []int{1}, Note: note("Export as JSON"), Previous: &was, OwnerEdit: true, ChiefAnchor: "older"}
	raw, _ := json.Marshal(old)
	if _, err := s.db.Exec(`INSERT INTO conversation_proposals(conversation,target,pending,record) VALUES(?,'atlas',1,?)`, id, string(raw)); err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) []draftVersion {
		t.Helper()
		list, err := s.draftVersions(ctx, id, 0)
		if err != nil || len(list) != len(want) {
			t.Fatalf("%+v %v", list, err)
		}
		for i, v := range list {
			text, author, _ := strings.Cut(want[i], " by ")
			if v.Note.Text != text || v.Author != author || i < 2 && v.At != "" {
				t.Fatalf("version %d: %+v", i, v)
			}
		}
		return list
	}
	check("Export as CSV by ", "Export as JSON by owner")
	if err := s.markSeen(ctx, id, 0, "old"); err != nil {
		t.Fatal(err)
	}
	p, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Version: "old", Note: NoteInput{ID: "atlas", Kind: "TASK", Text: "Export as XML"}})
	if err != nil || p.Previous != nil {
		t.Fatal(p.Previous, err)
	}
	if list := check("Export as CSV by ", "Export as JSON by owner", "Export as XML by chief"); list[2].At == "" || list[2].Version != p.Version {
		t.Fatalf("%+v", list[2])
	}
	x, _ := s.thread(ctx, id)
	d, err := s.fullThread(ctx, x)
	if err != nil || d.Proposals[0].Seen != "old" || d.Proposals[0].SeenText.Note.Text != "Export as JSON" {
		t.Fatalf("%+v %v", d, err)
	}
}
