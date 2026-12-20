package fab

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const streamingReview = `{
 "gates":[
 {"round":1,"verdict":"BLOCK","head":"aaa","review":{"complete":true,"findings":[
 {"number":1,"identities":["1:1"],"claim":"Pause","finders":["A","B"],"reproduction":"Open five tabs; stuck after resume"},
 {"number":2,"identities":["1:2"],"claim":"cursor"},
 {"number":3,"identities":["1:3"],"claim":"parallel"}]}},
 {"round":3,"verdict":"PASS","head":"bbb","review":{"complete":true,"run":"run","verifiedSources":[2],"rulings":[{"lead":0,"findings":[1],"why":"expected"}],"findings":[
 {"number":1,"identities":["3:1"],"claim":"scroll","regressions":["1:1"]},
 {"number":2,"identities":["1:1","1:3"],"claim":"freeze","severity":"NIT","sources":[1]}],
 "verification":[{"round":1,"finding":1,"identities":["1:1"],"status":"RESTATED","restatedAs":[2],"answer":{"status":"FIXED","commit":"abc1234"}},
 {"round":1,"finding":2,"identities":["1:2"],"status":"RESOLVED_OR_ANSWERED"}]}},
 {"round":4,"verdict":"PASS","report":"#12 made-up prose"}],
 "incomplete":[{"round":2,"verdict":"INCOMPLETE","review":{"verification":[{"round":1,"finding":1,"status":"UNCONFIRMED"}]}}],
 "answers":[{"round":1,"finding":2,"status":"DEFERRED","note":"See /other/task."}]}`

const streamWS = "fab/conversations/streaming"

func findingFixture(t *testing.T) *Store {
	t.Helper()
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, _, err := st.CreateWorkstream(ctx, Workstream{ID: streamWS, Title: "Streaming"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE workstreams SET state=?,phase='done'`, streamingReview); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO reviews VALUES(?, 'a','unused','','{}'),(?, 'b','run','','{"entries":[{"at":"2026-08-01T10:00:00Z","finding":{"reproduction":"additional steps"}},{"finding":{"claim":"noise"}}]}')`, streamWS, streamWS); err != nil {
		t.Fatal(err)
	}
	return st
}
func queryFindings(t *testing.T, st *Store, query string) findingPage {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/v1/findings?"+query, nil)
	Handler(st, &Runner{Store: st}).ServeHTTP(w, r)
	var out findingPage
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	return out
}
func TestFindingSplitAndPartialMerge(t *testing.T) {
	st := findingFixture(t)
	const first = `{"round":1,"verdict":"BLOCK","review":{"complete":true,"findings":[{"number":1,"claim":"first"},{"number":2,"claim":"second"}]}}`
	const partial = `{"round":2,"verdict":"INCOMPLETE","review":{"findings":[{"number":1,"claim":"tentative merge","identities":["1:1","1:2"]}]}}`
	const split = `{"round":3,"verdict":"BLOCK","review":{"complete":true,"findings":[{"number":1,"claim":"major","severity":"IMPORTANT","identities":["1:2"]},{"number":2,"claim":"minor","severity":"NIT","identities":["1:2"]}],"verification":[{"round":1,"finding":1,"status":"RESOLVED_OR_ANSWERED"}]}}`
	const retry = `{"round":4,"verdict":"BLOCK","review":{"complete":true,"findings":[{"number":1,"claim":"major","severity":"IMPORTANT","identities":["1:2"]}],"verification":[{"round":3,"finding":1,"identities":["1:2"],"status":"RESTATED"},{"round":3,"finding":2,"identities":["1:2"],"status":"RESOLVED_OR_ANSWERED"}]}}`
	set := func(extra string) {
		if _, err := st.db.Exec(`UPDATE workstreams SET state=?`, `{"gates":[`+first+extra+`],"incomplete":[`+partial+`]}`); err != nil {
			t.Fatal(err)
		}
	}
	set("")
	p := queryFindings(t, st, "q=tentative")
	if len(p.Rows) != 2 || p.Rows[1].Claim != "second" {
		t.Fatal(p)
	}
	if err := st.followUp(t.Context(), followUpRequest{Action: "create", Ref: streamWS + "@1:1", Task: "new/first", Text: "First"}); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{split, split + "," + retry} {
		set("," + extra)
		rows := queryFindings(t, st, "").Rows
		if len(rows) != 1 || rows[0].Severity != "IMPORTANT" || rows[0].Claim != "major" || rows[0].Status != "Still open" || len(rows[0].Tasks) != 0 {
			t.Fatal(rows)
		}
	}

	// A split on two branches. Only the upper occurrence is in the next
	// review. The lower remains searchable, even if it ranked second.
	const layers = `,{"round":3,"verdict":"PASS","branches":["core","docs"],"review":{"complete":true,"findings":[
	 {"number":1,"layer":1,"claim":"core.go","severity":"NIT","identities":["1:2"]},
	 {"number":2,"layer":2,"claim":"docs.md","severity":"CONCERN","identities":["1:2"]}],
	 "verification":[{"round":1,"finding":1,"status":"RESOLVED_OR_ANSWERED"},
	 {"round":1,"finding":2,"status":"RESTATED","restatedAs":[1,2]}]}}`
	const clean = `,{"round":4,"verdict":"PASS","branches":["docs"],"review":{"complete":true,"verification":[
	 {"round":3,"finding":2,"identities":["1:2"],"status":"RESOLVED_OR_ANSWERED"}]}}`
	set(layers + clean)
	rows := queryFindings(t, st, "").Rows
	if len(rows) != 1 || rows[0].Claim != "core.go" || rows[0].Status != "Still open" || rows[0].Checked != 0 {
		t.Fatalf("lost merged occurrence: %+v", rows)
	}
	const both = `,{"round":4,"verdict":"PASS","review":{"complete":true,"verification":[
	 {"round":3,"finding":1,"identities":["1:2"],"status":"RESOLVED_OR_ANSWERED"},
	 {"round":3,"finding":2,"identities":["1:2"],"status":"RESOLVED_OR_ANSWERED"}]}}`
	set(layers + both)
	if rows := queryFindings(t, st, "").Rows; len(rows) != 0 {
		t.Fatalf("both occurrences verified: %+v", rows)
	}
}

func TestLastPartialObservation(t *testing.T) {
	st := findingFixture(t)
	if _, err := st.db.Exec(`UPDATE workstreams SET state='{
	 "gates":[{"round":1,"head":"aaa","verdict":"BLOCK","review":{"complete":true,"findings":[{"number":1,"claim":"original","severity":"IMPORTANT"}]}}],
	 "incomplete":[{"round":2,"head":"bbb","verdict":"INCOMPLETE","review":{"findings":[{"number":1,"claim":"new symptoms","identities":["1:1"]}]}}]}'`); err != nil {
		t.Fatal(err)
	}
	r := queryFindings(t, st, "q=symptoms").Rows[0]
	if r.First != 1 || r.Status != "Open" || r.Claim != "original" || r.Severity != "IMPORTANT" || r.Last != "Round 2 #1 · INCOMPLETE · bbb (partial) · last verdict: Round 1 #1 · BLOCK · aaa" {
		t.Fatalf("%+v", r)
	}
}

func TestReopenedAfterSplit(t *testing.T) {
	st := findingFixture(t)
	if _, err := st.db.Exec(`UPDATE workstreams SET state='{"gates":[
	 {"round":1,"verdict":"BLOCK","review":{"complete":true,"findings":[{"number":1,"claim":"original"}]}},
	 {"round":2,"verdict":"BLOCK","review":{"complete":true,"findings":[{"number":1,"identities":["1:1"],"claim":"major"},{"number":2,"identities":["1:1"],"claim":"minor"}]}},
	 {"round":3,"verdict":"BLOCK","review":{"complete":true,"findings":[{"number":1,"identities":["1:1"],"severity":"IMPORTANT","claim":"major again"},{"number":2,"identities":["1:1"],"severity":"NIT","claim":"minor again"}],"verification":[
	 {"round":2,"finding":1,"identities":["1:1"],"status":"RESTATED","restatedAs":[1],"answer":{"status":"DECLINED"}},
	 {"round":2,"finding":2,"identities":["1:1"],"status":"RESTATED","restatedAs":[2],"answer":{"status":"FIXED"}}]}}]}'`); err != nil {
		t.Fatal(err)
	}
	r := queryFindings(t, st, "").Rows[0]
	if r.Status != "Still open" || r.Claim != "major again" || strings.Count(r.Detail, "Reopened") != 1 || !strings.Contains(r.Detail, "Reopened\nNIT") {
		t.Fatal(r)
	}
}

func TestFindingHistory(t *testing.T) {
	st := findingFixture(t)
	for _, q := range []string{"pause", "stuck+tabs"} {
		page := queryFindings(t, st, "scope=fab%2Fconversations&q="+q)
		if len(page.Rows) != 1 || len(page.Gaps) != 2 {
			t.Fatal(page)
		}
		row := page.Rows[0]
		if row.Status != "Reopened" || row.Phase != "done" || !strings.Contains(row.Last, "PASS · bbb · 2026-") {
			t.Fatal(row)
		}
		for _, want := range []string{"five tabs", "additional steps", "1 after FIXED", "UNCONFIRMED", "Independent finders: 2", "FIXED abc1234", "RESTATED"} {
			if !strings.Contains(row.Detail, want) {
				t.Fatal(row.Detail)
			}
		}
	}
	if len(queryFindings(t, st, "scope=fab%2Fconversation").Rows) != 0 {
		t.Fatal("prefix matched sibling")
	}
	all := queryFindings(t, st, "all=1")
	if len(all.Rows) != 4 || all.Rows[1].Status != "Resolved or answered" || all.Rows[2].Status != "Dismissed" || !strings.Contains(all.Rows[3].Detail, "Earlier fix: FIXED abc1234") {
		t.Fatal(all)
	}
	if len(queryFindings(t, st, "q=made-up").Rows) != 0 {
		t.Fatal("parsed report")
	}
	x, err := st.NoteIndex(t.Context())
	if err != nil || len(x.ReadyTasks("")) != 0 {
		t.Fatal(x, err)
	}
}
func TestFindingPromotion(t *testing.T) {
	st := findingFixture(t)
	ctx := t.Context()
	in := followUpRequest{Ref: streamWS + "@1:3", Action: "create", Task: "other/task", Text: "Check stalls"}
	if err := st.followUp(ctx, in); err != nil {
		t.Fatal(err)
	}
	in.Ref = streamWS + "@1:1"
	in.Task = "other/duplicate"
	if err := st.followUp(ctx, in); err == nil {
		t.Fatal("duplicate via merged alias")
	}
	in.Ref = streamWS + "@1:2"
	if err := st.followUp(ctx, in); err == nil {
		t.Fatal("missed builder deferral")
	}
	in.Action = "link"
	in.Task = "other/task"
	if err := st.followUp(ctx, in); err != nil {
		t.Fatal(err)
	}
	rows := queryFindings(t, st, "all=1").Rows
	for _, row := range rows[:2] {
		if len(row.Tasks) != 1 || row.Tasks[0] != in.Task {
			t.Fatal(row)
		}
	}
	x, err := st.NoteIndex(ctx)
	if err != nil || len(x.ReadyTasks("")) != 1 {
		t.Fatal(err, x)
	}
	var evidence string
	if err := st.db.QueryRow(`SELECT evidence FROM notes WHERE id=?`, in.Task).Scan(&evidence); err != nil || !strings.Contains(evidence, "five tabs") || !strings.Contains(evidence, streamWS+"@1:1") {
		t.Fatal(err, evidence)
	}
}
func TestFollowUpProtectsNotes(t *testing.T) {
	st := findingFixture(t)
	ctx := t.Context()
	decision := NoteInput{Kind: "DECISION", ID: "proj/decision", Text: "Keep this"}
	if _, err := st.PutNote(ctx, decision); err != nil {
		t.Fatal(err)
	}
	in := followUpRequest{Ref: streamWS + "@1:1", Task: "/ proj/decision", Action: "create", Text: "freeze"}
	if err := st.followUp(ctx, in); err == nil {
		t.Fatal("bad path accepted")
	}
	if n, _, err := st.Note(ctx, decision.ID); err != nil || n.Kind != "DECISION" || n.Rev != 1 {
		t.Fatal(n, err)
	}
	in.Task = "/proj/first"
	if err := st.followUp(ctx, in); err != nil {
		t.Fatal(err)
	}
	decision.ID = "proj/first"
	if _, err := st.PutNote(ctx, decision); err != nil {
		t.Fatal(err)
	}
	in.Task = "proj/next"
	if err := st.followUp(ctx, in); err != nil {
		t.Fatal(err)
	}
	checkAdoption(t, st)
}

func checkAdoption(t *testing.T, st *Store) {
	t.Helper()
	x, err := st.NoteIndex(t.Context())
	if err != nil || len(x.ReadyTasks("")) != 1 {
		t.Fatal(err, x)
	}
	r := x.ReadyTasks("")[0]
	w, _, err := st.CreateWorkstream(t.Context(), Workstream{ID: r.ID, Title: r.Title, Brief: r.Brief})
	if err != nil || !strings.Contains(w.Brief, streamWS+"@1:1") || !strings.Contains(w.Brief, "five tabs") {
		t.Fatal(err, w)
	}
}

func TestRejectSuggestedFollowUp(t *testing.T) {
	for _, viaProposal := range []bool{false, true} {
		st := findingFixture(t)
		ctx := t.Context()
		scope := "fab/conversations"
		if _, err := st.PutNote(ctx, NoteInput{ID: scope, Kind: "TASK", Text: "Umbrella"}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.Exec(`UPDATE workstreams SET state=?`, strings.Replace(streamingReview, "See /other/task.", "Nothing filed under /fab/conversations.", 1)); err != nil {
			t.Fatal(err)
		}
		in := followUpRequest{Action: "create", Ref: streamWS + "@1:2", Task: "new/check", Text: "Check"}
		var save func([]string) error
		if viaProposal {
			id, err := st.accept(ctx, "", "Discuss", "", false)
			if err != nil {
				t.Fatal(err)
			}
			req := proposalRequest{Turn: 1, Finding: in.Ref, Note: NoteInput{ID: in.Task, Kind: "TASK", Text: in.Text}}
			p, err := (&Runner{Store: st}).changeProposal(ctx, id, "propose", req)
			if err != nil || len(p.Suggested) != 1 {
				t.Fatal(err, p)
			}
			req.Version = p.Version
			save = func(paths []string) error {
				req.Rejected = paths
				_, err := (&Runner{Store: st}).changeProposal(ctx, id, "accept", req)
				return err
			}
		} else {
			save = func(paths []string) error { in.Rejected = paths; return st.followUp(ctx, in) }
		}
		if save(nil) == nil || save([]string{"wrong/path"}) == nil {
			t.Fatal("accepted unchecked matches")
		}
		if err := save([]string{scope}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRefreshFindingProposal(t *testing.T) {
	st := findingFixture(t)
	ctx := t.Context()
	id, err := st.accept(ctx, "", "Discuss", "", false)
	if err != nil {
		t.Fatal(err)
	}
	req := proposalRequest{Turn: 1, Finding: streamWS + "@1:1", Note: NoteInput{ID: "new/fix", Kind: "TASK", Text: "Investigate"}}
	p, err := (&Runner{Store: st}).changeProposal(ctx, id, "propose", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutNote(ctx, NoteInput{ID: "other/possible", Kind: "TASK", Text: "Possible"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE workstreams SET state=json_insert(state,'$.answers[#]',json('{"round":3,"finding":2,"status":"DEFERRED","note":"See /other/possible"}'))`); err != nil {
		t.Fatal(err)
	}
	req.Version = p.Version
	if _, err := (&Runner{Store: st}).changeProposal(ctx, id, "accept", req); err == nil {
		t.Fatal("accepted stale suggestions")
	}
	req.Note.Text = "Owner: " + p.Note.Text
	req.Note.Evidence = append(p.Note.Evidence, "owner link")
	p, err = (&Runner{Store: st}).changeProposal(ctx, id, "edit", req)
	if err != nil || len(p.Suggested) != 1 {
		t.Fatal(err, p)
	}
	req.Version, req.Rejected = p.Version, p.Suggested
	p, err = (&Runner{Store: st}).changeProposal(ctx, id, "accept", req)
	if err != nil || len(p.Note.Evidence) != 2 || p.Note.Evidence[0] != "owner link" || !strings.Contains(p.Note.Evidence[1], "DEFERRED") {
		t.Fatal(err, p)
	}
	x, err := st.NoteIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := x.ReadyTasks("new")[0]
	if r.Title != "Owner: Investigate" || strings.Count(r.Brief, "five tabs") != 1 || !strings.Contains(r.Brief, "DEFERRED") {
		t.Fatal(r)
	}
}

func TestMultiChainFindingsJournals(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	const ws = "fab/parallel/chains"
	if _, _, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Parallel"}); err != nil {
		t.Fatal(err)
	}
	state := `{"gates":[{"round":1,"verdict":"PASS","head":"2222222","review":{
		"complete":true,"run":"runA+runB",
		"chainJournals":[
			{"run":"runA","head":"1111111","forkSha":"f111","branches":["fab/p/a"],"verifiedSources":[1,2],"rulings":[{"lead":0,"findings":[2],"why":"noise in A"}]},
			{"run":"runB","head":"2222222","forkSha":"f222","branches":["fab/p/b"],"verifiedSources":[1,2],"rulings":[{"lead":0,"findings":[2],"why":"noise in B"}]}
		],
		"findings":[
			{"number":1,"layer":1,"run":"runA","identities":["1:1"],"path":"a.go","line":10,"claim":"A bug","severity":"CONCERN","sources":[1]},
			{"number":2,"layer":2,"run":"runB","identities":["1:2"],"path":"b.go","line":20,"claim":"B bug","severity":"CONCERN","sources":[1]}
		]
	}}]}`
	if _, err := st.db.Exec(`UPDATE workstreams SET state=?,phase='deliver' WHERE id=?`, state, ws); err != nil {
		t.Fatal(err)
	}
	jA := `{"entries":[{"actor":"general","at":"2026-08-01T10:00:00Z","finding":{"claim":"A bug","reproduction":"repro A"}},{"actor":"behavior","at":"2026-08-01T10:01:00Z","finding":{"claim":"Dismissed A","severity":"NIT","reproduction":"noise repro A"}}]}`
	jB := `{"entries":[{"actor":"general","at":"2026-08-01T11:00:00Z","finding":{"claim":"B bug","reproduction":"repro B"}},{"actor":"behavior","at":"2026-08-01T11:01:00Z","finding":{"claim":"Dismissed B","severity":"NIT","reproduction":"noise repro B"}}]}`
	if _, err := st.db.Exec(`INSERT INTO reviews VALUES(?,'na','runA','',?),(?,'nb','runB','',?)`, ws, jA, ws, jB); err != nil {
		t.Fatal(err)
	}
	page := queryFindings(t, st, "scope="+ws+"&all=1")
	byClaim := map[string]*findingRow{}
	for _, r := range page.Rows {
		byClaim[r.Claim] = r
	}
	if len(page.Rows) != 4 {
		t.Fatalf("expected 4 findings (2 kept + 2 dismissed), got %d: %+v", len(page.Rows), page.Rows)
	}
	if r := byClaim["A bug"]; r == nil || !strings.Contains(r.Last, "1111111") || !strings.Contains(r.Last, "2026-08-01T10:00:00Z") || !strings.Contains(r.Detail, "repro A") {
		t.Fatalf("chain A finding missing journal attribution: %+v", r)
	}
	if r := byClaim["B bug"]; r == nil || !strings.Contains(r.Last, "2222222") || !strings.Contains(r.Last, "2026-08-01T11:00:00Z") || !strings.Contains(r.Detail, "repro B") {
		t.Fatalf("chain B finding missing journal attribution: %+v", r)
	}
	if r := byClaim["Dismissed A"]; r == nil || r.Status != "Dismissed" || !strings.Contains(r.Detail, "noise in A") {
		t.Fatalf("chain A dismissed finding missing: %+v", r)
	}
	if r := byClaim["Dismissed B"]; r == nil || r.Status != "Dismissed" || !strings.Contains(r.Detail, "noise in B") {
		t.Fatalf("chain B dismissed finding missing: %+v", r)
	}
}

func TestFindingProposal(t *testing.T) {
	st := findingFixture(t)
	defer checkAdoption(t, st)
	ctx := t.Context()
	id, err := st.accept(ctx, "", "discuss", "", false)
	if err != nil {
		t.Fatal(err)
	}
	propose := func(task string) proposalRequest {
		req := proposalRequest{Turn: 1, Finding: streamWS + "@1:1", Note: NoteInput{ID: task, Kind: "TASK", Text: "Investigate"}}
		p, err := (&Runner{Store: st}).changeProposal(ctx, id, "propose", req)
		if err != nil || len(p.Note.Evidence) != 1 {
			t.Fatal(err, p)
		}
		req.Version = p.Version
		return req
	}
	a, b := propose("new/draft"), propose("new/two")
	ps, err := st.proposals(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	setMoveVersions(ps)
	moved, err := (&Runner{Store: st}).changeProposal(ctx, id, "move", proposalRequest{
		Turn: 1, Note: a.Note, Version: ps[0].MoveVersion, To: "new/one", Reason: "First follow-up",
	})
	if err != nil || moved.Finding != a.Finding || moved.Snapshot != ps[0].Snapshot {
		t.Fatal(moved, err)
	}
	a.Note.ID, a.Version = "new/one", moved.Version
	if len(queryFindings(t, st, "q=pause").Rows[0].Tasks) != 0 {
		t.Fatal("linked pending draft")
	}
	if _, err := (&Runner{Store: st}).changeProposal(ctx, id, "accept", a); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Runner{Store: st}).changeProposal(ctx, id, "accept", b); err == nil {
		t.Fatal("accepted duplicate")
	}
	if got := queryFindings(t, st, "ref="+streamWS+"@1:3").Rows[0].Tasks; len(got) != 1 || got[0] != "new/one" {
		t.Fatal(got)
	}
}
