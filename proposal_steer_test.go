package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const steerSample = `Adopt the renames, except keep ` + "`messages(includeCompacted:)`" + `.

` + "```graphql" + `
type LLM { messages(includeCompacted: Boolean = false): [LLMMessage!]! }
` + "```" + `

| Field | Compacted turns |
| --- | --- |
| transcript | same argument |

- [ ] Regression: omitted argument hides compacted turns.
  Keep this trailing newline.
`

type steerFixture struct {
	*testing.T
	r    *Runner
	srv  *httptest.Server
	id   string
	path string
}

// Without Start, nothing steps until the test drains: the event itself is
// what the factory would receive.
func newSteerFixture(t *testing.T, s *Store, uploads ...ImageUpload) steerFixture {
	t.Helper()
	r := &Runner{Store: s, Factory: DemoFactory{Agents: &DemoAgents{Settle: time.Hour}}, Sessions: NoSessions{}}
	srv := httptest.NewServer(Handler(s, r))
	t.Cleanup(srv.Close)
	id, err := s.accept(t.Context(), "", "Review the API", "", false, uploads...)
	if err != nil {
		t.Fatal(err)
	}
	return steerFixture{t, r, srv, id, chats + "/" + id + "/steers"}
}

func (f steerFixture) create(path string) {
	f.Helper()
	if _, err := f.r.Create(f.Context(), Workstream{ID: path, Title: "API review", Repo: "sample/atlas", Brief: "Review the names."}); err != nil {
		f.Fatal(err)
	}
}

func (f steerFixture) phase(ws, phase string) {
	f.Helper()
	if _, err := f.r.Store.db.Exec(`UPDATE workstreams SET phase=?, state=json_set(state,'$.workstream.phase',?) WHERE id=?`, phase, phase, ws); err != nil {
		f.Fatal(err)
	}
}

func (f steerFixture) steers(ws string) []Event {
	f.Helper()
	evs, err := f.r.Store.PendingEvents(f.Context(), ws)
	if err != nil {
		f.Fatal(err)
	}
	return slices.DeleteFunc(evs, func(e Event) bool { return e.Kind != "steer" })
}

func (f steerFixture) post(action string, req steerRequest, status int) proposal {
	f.Helper()
	path := f.path
	if action != "propose" {
		path += "/" + action
	}
	var p proposal
	call(f.T, f.srv, "POST", path, req, status, &p)
	return p
}

func (f steerFixture) chief(action string, req steerRequest, status int) proposal {
	f.Helper()
	body, _ := json.Marshal(req)
	hr := httptest.NewRequest("POST", f.path+"/"+action, bytes.NewReader(body))
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("X-Fab-Client", "chief")
	hr.Header.Set("X-Fab-Persistent", "1")
	rec := httptest.NewRecorder()
	f.srv.Config.Handler.ServeHTTP(rec, hr)
	if rec.Code != status {
		f.Fatalf("%s: %d %s", action, rec.Code, rec.Body)
	}
	var p proposal
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		f.Fatal(err)
	}
	return p
}

// before is what the draft at slot said before its latest change.
func (f steerFixture) before(slot int) steerContent {
	f.Helper()
	list, err := f.r.Store.draftVersions(f.Context(), f.id, slot)
	if err != nil || len(list) < 2 {
		f.Fatal(list, err)
	}
	return *list[len(list)-2].Steer
}

func (f steerFixture) settle(n int) {
	f.Helper()
	if err := f.r.Store.checkpoint(f.Context(), turn{threadSummary: threadSummary{ID: f.id, State: "idle"}, Number: n}); err != nil {
		f.Fatal(err)
	}
}

// The owner's and builder's document are the same bytes, across an owner
// edit, a clarification, a restart and the end of the turn.
func TestProposedSteer(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "fab.db")
	s, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	f := newSteerFixture(t, s)
	const ws = "atlas/api"
	f.create(ws)
	if err := f.r.Drain(ctx, ws); err != nil {
		t.Fatal(err)
	}
	before, _, _ := s.Workstream(ctx, ws)
	seq, _ := s.LastFeedSeq(ctx)
	req := steerRequest{Turn: 1, Workstream: "/" + ws, Text: steerSample}
	p := f.post("propose", req, 200)
	if p.State != "pending" || p.Steer.Text != steerSample || p.Steer.Workstream != ws || p.Steer.Images == nil || p.Note.Labels == nil {
		t.Fatalf("%+v", p)
	}
	// Owner edit, then a revision in the next turn, against that edit.
	edited := strings.Replace(steerSample, "Adopt the renames", "Adopt the renames in this one PR", 1)
	f.post("edit", steerRequest{Version: "stale", Workstream: ws, Text: "x"}, 409)
	f.post("edit", steerRequest{Version: p.Version, Workstream: ws, Text: " \n"}, 400)
	p = f.post("edit", steerRequest{Version: p.Version, Workstream: ws, Text: edited, Images: []ImageRef{}}, 200)
	if !p.OwnerEdit || f.before(0).Text != steerSample || !slices.Equal(p.Turns, []int{1}) {
		t.Fatalf("%+v", p)
	}
	f.settle(1)
	s.Close()
	if s, err = OpenStore(db); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := f.id
	f = newSteerFixture(t, s)
	f.id, f.path = id, chats+"/"+id+"/steers"
	if _, err := s.accept(ctx, id, "On both LLM and Agent.", "", false); err != nil {
		t.Fatal(err)
	}
	amend := steerRequest{Turn: 2, Version: p.Version, Workstream: ws, Edits: []proposalEdit{{"type LLM {", ptr("# Also on Agent.\ntype LLM {")}}}
	stale := amend
	stale.Turn = 1
	f.post("propose", stale, 409)
	p = f.post("propose", amend, 200)
	final := strings.Replace(edited, "type LLM {", "# Also on Agent.\ntype LLM {", 1)
	if p.Steer.Text != final || p.OwnerEdit || f.before(0).Text != edited {
		t.Fatalf("%+v", p)
	}
	f.post("propose", amend, 409)
	f.settle(2)

	// Nothing so far has touched the workstream.
	after, _, _ := s.Workstream(ctx, ws)
	if now, _ := s.LastFeedSeq(ctx); now != seq || after.Brief != before.Brief || len(f.steers(ws)) != 0 {
		t.Fatal("a draft affected its workstream")
	}
	var d threadDetail
	call(t, f.srv, "GET", chats+"/"+id, nil, 200, &d)
	if len(d.Proposals) != 1 || d.Conversation.Pending != 1 || d.Proposals[0].Version != p.Version {
		t.Fatal(d.Proposals)
	}

	sent := f.post("send", steerRequest{Version: p.Version, Workstream: ws}, 200)
	evs := f.steers(ws)
	if len(evs) != 1 || sent.State != "sent" || sent.Steer.Event != evs[0].Seq || sent.AcceptedFrom != p.Version {
		t.Fatal(evs, sent)
	}
	want, _ := json.Marshal(map[string]string{"kind": "steer", "text": final})
	if string(evs[0].Body) != string(want) {
		t.Fatalf("sent %s, reviewed %s", evs[0].Body, want)
	}
	if err := f.r.Drain(ctx, ws); err != nil {
		t.Fatal(err)
	}
	agents, err := s.Agents(ctx, ws)
	if err != nil || len(agents) == 0 {
		t.Fatal(agents, err)
	}
	conv, _ := f.r.Factory.(DemoFactory).Agents.Conversation(ctx, agents[len(agents)-1].Handle)
	if got := conv.Messages[len(conv.Messages)-1].Text; got != strings.TrimSpace(final) {
		t.Fatalf("builder read %q", got)
	}
	var state struct{ Workstream struct{ Brief string } }
	_, raw, err := s.Workstream(ctx, ws)
	if err != nil || json.Unmarshal(raw, &state) != nil || state.Workstream.Brief != before.Brief+"\n\nSteer from the owner: "+strings.TrimSpace(final) {
		t.Fatalf("brief %q %v", state.Workstream.Brief, err)
	}
	if n, _, err := s.Note(ctx, ws); err != nil || strings.Contains(n.Text, "includeCompacted") {
		t.Fatal("steer rewrote the TASK", n, err)
	}
	// It's an outcome of this conversation even with no chief message.
	call(t, f.srv, "GET", chats+"/"+id, nil, 200, &d)
	if d.Conversation.Pending != 0 || !slices.ContainsFunc(d.Related, func(l discussionLink) bool {
		return l.Path == ws && l.Phase != "" && l.Relation == "Steered workstream"
	}) {
		t.Fatal(d.Related)
	}
	// Later direction is a new draft with its own history.
	if _, err := s.accept(ctx, id, "One more thing", "", false); err != nil {
		t.Fatal(err)
	}
	next := steerRequest{Turn: 3, Workstream: ws, Text: final}
	f.post("propose", next, 409)
	next.Version = sent.Version
	next.Edits, next.Text = amend.Edits, ""
	f.post("propose", next, 400) // a sent steer isn't the source of another
	next.Edits, next.Text = nil, final
	p = f.post("propose", next, 200)
	f.post("send", steerRequest{Version: p.Version, Workstream: ws}, 200)
	// Same words, but two independent decisions.
	if n := len(f.steers(ws)); n != 1 {
		t.Fatal("deduplicated an independent steer", n)
	}
	ps, err := s.proposals(ctx, id)
	if err != nil || len(ps) != 2 || ps[0].Steer.Event == ps[1].Steer.Event {
		t.Fatal(ps, err)
	}
}

// One event per approved draft, however often or from however many tabs
// Send is requested. Only the exact version ever reports the receipt.
func TestSendProposedSteerOnce(t *testing.T) {
	f := newSteerFixture(t, openTestStore(t))
	f.create("atlas/api")
	p := f.post("propose", steerRequest{Turn: 1, Workstream: "atlas/api", Text: "First"}, 200)
	reviewed := steerRequest{Version: p.Version, Workstream: "atlas/api"}
	p = f.post("propose", steerRequest{Turn: 1, Version: p.Version, Workstream: "atlas/api", Text: "Second"}, 200)
	f.post("send", reviewed, 409)
	f.post("send", steerRequest{Workstream: "atlas/api"}, 409)
	reviewed.Version = p.Version
	receipts := make([]proposal, 8)
	var wg sync.WaitGroup
	for i := range receipts {
		wg.Go(func() {
			receipts[i], _ = f.r.changeSteer(context.WithoutCancel(t.Context()), f.id, "send", false, reviewed)
		})
	}
	wg.Wait()
	evs := f.steers("atlas/api")
	if len(evs) != 1 || !strings.Contains(string(evs[0].Body), "Second") {
		t.Fatal(evs)
	}
	for _, r := range receipts {
		if r.State != "sent" || r.Steer.Event != evs[0].Seq {
			t.Fatalf("%+v", r)
		}
	}
	// Neither a settled draft nor its receipt can be sent or revised.
	settled := receipts[0]
	for _, action := range []string{"send", "edit", "dismiss"} {
		f.post(action, steerRequest{Version: settled.Version, Workstream: "atlas/api", Text: "x"}, 409)
	}
	f.post("propose", steerRequest{Turn: 1, Version: p.Version, Workstream: "atlas/api", Text: "Late retry"}, 409)
	// The lost reply can still be reconciled with a newer draft pending.
	f.post("propose", steerRequest{Turn: 1, Version: settled.Version, Workstream: "atlas/api", Text: "Third"}, 200)
	if again := f.post("send", reviewed, 200); again.Steer.Event != evs[0].Seq || len(f.steers("atlas/api")) != 1 {
		t.Fatal(again)
	}
	// Another conversation can't claim this receipt.
	other, err := f.r.Store.accept(t.Context(), "", "Other", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.changeSteer(t.Context(), other, "send", false, reviewed); !errors.Is(err, errProposalChanged) {
		t.Fatal(err)
	}
}

// If the enqueue fails, so does the review: the draft must stay sendable.
func TestProposedSteerIsAtomic(t *testing.T) {
	f := newSteerFixture(t, openTestStore(t))
	f.create("atlas/api")
	p := f.post("propose", steerRequest{Turn: 1, Workstream: "atlas/api", Text: "Change"}, 200)
	req := steerRequest{Version: p.Version, Workstream: "atlas/api"}
	for _, table := range []string{"feed", "conversation_proposals"} {
		op := "INSERT"
		if table != "feed" {
			op = "UPDATE"
		}
		if _, err := f.r.Store.db.Exec(`CREATE TRIGGER fail BEFORE ` + op + ` ON ` + table + ` BEGIN SELECT RAISE(ABORT,'disk'); END`); err != nil {
			t.Fatal(err)
		}
		f.post("send", req, 500)
		if len(f.steers("atlas/api")) != 0 {
			t.Fatal("unrecorded send")
		}
		if _, err := f.r.Store.db.Exec(`DROP TRIGGER fail`); err != nil {
			t.Fatal(err)
		}
	}
	f.post("send", req, 200)
	if len(f.steers("atlas/api")) != 1 {
		t.Fatal("couldn't send after a failure")
	}
}

func TestProposedSteerTargets(t *testing.T) {
	f := newSteerFixture(t, openTestStore(t))
	ctx := t.Context()
	for _, ws := range []string{"atlas/api", "atlas/web", "atlas/old"} {
		f.create(ws)
	}
	propose := func(ws string) steerRequest {
		p := f.post("propose", steerRequest{Turn: 1, Workstream: ws, Text: "For " + ws}, 200)
		return steerRequest{Version: p.Version, Workstream: ws}
	}
	targets := func(p steerRequest) steerReadiness {
		t.Helper()
		var out struct{ Targets map[string]steerReadiness }
		call(t, f.srv, "GET", chats+"/"+f.id+"/proposals?readiness", nil, 200, &out)
		return out.Targets[p.Version]
	}
	f.post("propose", steerRequest{Turn: 1, Workstream: "atlas/missing", Text: "x"}, 404)
	api, web := propose("atlas/api"), propose("atlas/web")
	// A note draft on the same path is a different document.
	var note proposal
	call(t, f.srv, "POST", chats+"/"+f.id+"/proposals", proposalRequest{Turn: 1, Note: NoteInput{ID: "atlas/api/sub", Kind: "TASK", Text: "Sub"}}, 200, &note)
	var listed []proposal
	call(t, f.srv, "GET", chats+"/"+f.id+"/proposals", nil, 200, &listed)
	if len(listed) != 1 || listed[0].Version != note.Version {
		t.Fatal(listed)
	}
	if _, err := f.r.changeProposal(ctx, f.id, "move", proposalRequest{Turn: 1, Version: listed[0].MoveVersion,
		Note: NoteInput{ID: "atlas/api/sub"}, To: "atlas/other", Reason: "Regroup"}); err != nil && !errors.Is(err, errMoveConflict) {
		t.Fatal("steers changed the note listing's fence", err)
	}
	if got := targets(api); got != (steerReadiness{Path: "atlas/api", Title: "API review", Phase: "intake"}) {
		t.Fatal(got)
	}

	// Ordinary progress never invalidates a draft. Finishing needs a new,
	// explicit approval.
	f.phase("atlas/api", "deliver")
	f.phase("atlas/api", "done")
	f.post("send", api, 409)
	if len(f.steers("atlas/api")) != 0 || targets(api).Phase != "done" {
		t.Fatal("reopened by an old click")
	}
	api.Reopen = true
	f.post("send", api, 200)
	if len(f.steers("atlas/api")) != 1 || len(f.steers("atlas/web")) != 0 {
		t.Fatal("sent to the wrong workstream")
	}

	f.phase("atlas/web", "abandoned")
	f.post("send", web, 409)
	f.post("propose", steerRequest{Turn: 1, Version: web.Version, Workstream: "atlas/web", Text: "again"}, 409)
	f.post("dismiss", web, 200)
	f.post("send", web, 409)
	if len(f.steers("atlas/web")) != 0 {
		t.Fatal("steered abandoned work")
	}

	// A path can be reused. The reviewed workstream is still gone.
	old := propose("atlas/old")
	old.Reopen = true
	if _, err := f.r.Store.db.Exec(`UPDATE workstreams SET created_at='2001-01-01T00:00:00.000000000Z' WHERE id='atlas/old'`); err != nil {
		t.Fatal(err)
	}
	f.post("send", old, 409)
	if targets(old).Phase != "" {
		t.Fatal("offered a different workstream")
	}
	if _, err := f.r.Store.db.Exec(`DELETE FROM workstreams WHERE id='atlas/old'`); err != nil {
		t.Fatal(err)
	}
	f.post("send", old, 404)
	old.Turn, old.Reason = 1, "Workstream deleted"
	if p := f.chief("withdraw", old, 200); p.State != "withdrawn" || p.Withdrawal != old.Reason {
		t.Fatal(p)
	}
	if len(f.steers("atlas/old")) != 0 {
		t.Fatal("steered a different workstream")
	}
}

func TestMovedSteerTarget(t *testing.T) {
	f := newSteerFixture(t, openTestStore(t))
	f.create("atlas/api")
	if err := f.r.Drain(t.Context(), "atlas/api"); err != nil {
		t.Fatal(err)
	}
	p := f.post("propose", steerRequest{Turn: 1, Workstream: "atlas/api", Text: "Change"}, 200)
	f.phase("atlas/api", "done")
	if _, err := f.r.Store.db.Exec(`UPDATE notes SET status='DONE'; UPDATE agents SET state='RELEASED', waiting=0`); err != nil {
		t.Fatal(err)
	}
	if err := f.r.MoveScope(t.Context(), "atlas/api", "books/api"); err != nil {
		t.Fatal(err)
	}
	// The same slot under its new name, not a second pending copy.
	f.post("propose", steerRequest{Turn: 1, Workstream: "books/api", Text: "Change"}, 409)
	p = f.post("propose", steerRequest{Turn: 1, Version: p.Version, Workstream: "books/api", Text: "Change it"}, 200)
	p = f.post("send", steerRequest{Version: p.Version, Workstream: "atlas/api", Reopen: true}, 200)
	if evs := f.steers("books/api"); len(evs) != 1 || p.Steer.Workstream != "books/api" || p.Steer.Event != evs[0].Seq {
		t.Fatal(evs, p)
	}
}

// The chief can revise, withdraw or, on request, send. Reviewing in the UI
// is the owner's, and no draft gives a finished turn new authority.
func TestProposedSteerAuthority(t *testing.T) {
	f := newSteerFixture(t, openTestStore(t))
	f.create("atlas/api")
	p := f.post("propose", steerRequest{Turn: 1, Workstream: "atlas/api", Text: "Change"}, 200)
	req := steerRequest{Turn: 1, Version: p.Version, Workstream: "atlas/api", Text: "x"}
	for _, action := range []string{"edit", "dismiss"} {
		f.chief(action, req, 403)
	}
	f.post("withdraw", req, 403)
	f.post("accept", req, 404)
	for _, header := range []string{"X-Fab-Client", "X-Fab-Persistent"} {
		body, _ := json.Marshal(req)
		hr := httptest.NewRequest("POST", f.path+"/send", bytes.NewReader(body))
		hr.Header.Set("Content-Type", "application/json")
		hr.Header.Set(header, map[string]string{"X-Fab-Client": "chief", "X-Fab-Persistent": "1"}[header])
		rec := httptest.NewRecorder()
		f.srv.Config.Handler.ServeHTTP(rec, hr)
		if rec.Code != http.StatusForbidden {
			t.Fatal(header, rec.Code)
		}
	}
	for _, reason := range []string{" ", strings.Repeat("a", 241)} {
		req.Reason = reason
		f.chief("withdraw", req, 400)
	}
	f.settle(1)
	f.chief("send", req, 409)
	if _, err := f.r.Store.accept(t.Context(), f.id, "Send it", "", false); err != nil {
		t.Fatal(err)
	}
	f.chief("send", req, 409)
	if len(f.steers("atlas/api")) != 0 {
		t.Fatal("sent by a finished turn")
	}
	req.Turn = 2
	sent := f.chief("send", req, 200)
	if again := f.chief("send", req, 200); again.Steer.Event != sent.Steer.Event || len(f.steers("atlas/api")) != 1 {
		t.Fatal(again)
	}
	var list []steerPage
	call(t, f.srv, "GET", f.path, nil, 200, &list)
	if len(list) != 1 || list[0].State != "sent" || list[0].Event != sent.Steer.Event || list[0].Text != "" {
		t.Fatal(list)
	}
}

func TestProposedSteerImages(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	shots := []ImageUpload{screenshot(t, 2), screenshot(t, 3)}
	f := newSteerFixture(t, s, shots...)
	const ws = "atlas/api"
	f.create(ws)
	x, err := s.thread(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	refs := slices.Clone(x[0].Images)
	slices.Reverse(refs)
	refs[0].Caption, refs[1].Caption = "Expanded", "Collapsed"
	other, err := s.accept(ctx, "", "Other", "", false, screenshot(t, 9))
	if err != nil {
		t.Fatal(err)
	}
	y, err := s.thread(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	propose := steerRequest{Turn: 1, Workstream: ws, Text: "Compare these"}
	for _, bad := range []ImageRef{y[0].Images[0], {ID: "missing"}, {ID: refs[0].ID, Type: "image/jpeg"}, {ID: refs[0].ID, Caption: strings.Repeat("x", 513)}} {
		propose.Images = []ImageRef{refs[1], bad}
		f.post("propose", propose, 400)
	}
	propose.Images = refs
	p := f.post("propose", propose, 200)
	// Leaving images out of a refinement keeps them; an empty list clears.
	p = f.post("propose", steerRequest{Turn: 1, Version: p.Version, Workstream: ws, Text: "Compare both"}, 200)
	if !slices.Equal(p.Steer.Images, refs) {
		t.Fatal(p.Steer.Images)
	}
	cleared := f.post("edit", steerRequest{Version: p.Version, Workstream: ws, Text: "Compare both", Images: []ImageRef{}}, 200)
	if len(cleared.Steer.Images) != 0 || !slices.Equal(f.before(0).Images, refs) {
		t.Fatal(cleared.Steer)
	}
	p = f.post("edit", steerRequest{Version: cleared.Version, Workstream: ws, Text: "Compare both", Images: refs}, 200)
	var page steerPage
	call(t, f.srv, "GET", f.path+"?workstream="+ws, nil, 200, &page)
	if page.Text != "Compare both" || !slices.Equal(page.Images, refs) || !page.OwnerEdit || page.Phase != "intake" {
		t.Fatal(page)
	}
	f.settle(1)
	if _, err := s.accept(ctx, f.id, "Later", "", false); err != nil {
		t.Fatal(err)
	}
	f.settle(2)
	// Bytes gone or swapped since: refuse, never fall back to text.
	send := steerRequest{Version: p.Version, Workstream: ws}
	const swap = `UPDATE conversation_turns SET images=json_set(images,'$[0].id',?) WHERE id=? AND turn=1`
	if _, err := s.db.Exec(swap, y[0].Images[0].ID, f.id); err != nil {
		t.Fatal(err)
	}
	f.post("send", send, 400)
	if len(f.steers(ws)) != 0 {
		t.Fatal("sent without its image")
	}
	if _, err := s.db.Exec(swap, refs[1].ID, f.id); err != nil {
		t.Fatal(err)
	}
	f.post("send", send, 200)
	evs := f.steers(ws)
	var body struct{ Images []ImageRef }
	if len(evs) != 1 || json.Unmarshal(evs[0].Body, &body) != nil || !slices.Equal(body.Images, refs) || bytes.Contains(evs[0].Body, []byte(f.id)) {
		t.Fatal(evs)
	}
	for _, stmt := range []string{"DELETE FROM conversation_proposals", "DELETE FROM conversation_turns"} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for i, ref := range append(refs, y[0].Images...) {
		rec := httptest.NewRecorder()
		f.srv.Config.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/images/"+ref.ID, nil))
		if i < 2 && !bytes.Equal(rec.Body.Bytes(), shots[1-i].Data) || i == 2 && rec.Code != 404 {
			t.Fatal(i, rec.Code)
		}
	}
}

// Drafts don't hold a turn's images hostage to a null list, nor lose them
// while the draft alone still names them.
func TestSteerDraftPinsImages(t *testing.T) {
	s := openTestStore(t)
	f := newSteerFixture(t, s, screenshot(t, 2))
	f.create("atlas/api")
	x, err := s.thread(t.Context(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	f.post("propose", steerRequest{Turn: 1, Workstream: "atlas/api", Text: "x", Images: x[0].Images}, 200)
	count := func() (n int) {
		if err := s.db.QueryRow(`SELECT count(*) FROM private_images`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := s.db.Exec(`DELETE FROM conversation_turns`); err != nil || count() != 1 {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM conversation_proposals`); err != nil || count() != 0 {
		t.Fatal(err)
	}
}

func TestSteerDraftPages(t *testing.T) {
	f := newSteerFixture(t, openTestStore(t))
	f.create("atlas/api")
	var page steerPage
	call(t, f.srv, "GET", f.path+"?workstream=atlas/api", nil, 200, &page)
	if page.State != "none" || page.Phase != "intake" {
		t.Fatal(page)
	}
	want := strings.Repeat("“é\"\n", 1500)
	f.post("propose", steerRequest{Turn: 1, Workstream: "atlas/api", Text: want}, 200)
	got, offset := "", 0
	for {
		page = steerPage{}
		call(t, f.srv, "GET", f.path+"?workstream=atlas/api&offset="+strings.TrimSpace(string(mustJSON(offset))), nil, 200, &page)
		if raw := mustJSON(page); len(raw) >= 2000 {
			t.Fatal(len(raw))
		}
		got += page.Text
		if page.NextOffset == 0 {
			break
		}
		offset = page.NextOffset
	}
	if got != want {
		t.Fatal("lost text between pages")
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
