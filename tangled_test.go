package fab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// fakeTangled answers as api.tangled.org and a knot do, for one repository
// and a fork of it, with three pull requests and an issue. It fails t if it
// is ever sent a credential.
func fakeTangled(t *testing.T) Tangled {
	const patch = `{"value":{"ticket":"%d","head":{"oid":"%s"},"source":{"branch":"%s","repo":"%s"}}}`
	patches := map[string][]string{ // newest first
		"1": {fmt.Sprintf(patch, 1, "h2", "topic", "did:plc:fork"), fmt.Sprintf(patch, 1, "h1", "topic", "did:plc:fork")},
		"3": {fmt.Sprintf(patch, 3, "m1", "topic", "did:plc:repo")},
		"4": {fmt.Sprintf(patch, 4, "c1", "other", "did:plc:fork")},
	}
	tickets := map[string]string{
		"1": `{"state":"open","targetBranch":"main","title":{"text":"Topic"},"body":{"text":"Prose"}}`,
		"2": `{"state":"completed","title":{"text":"An issue"}}`,
		"3": `{"state":"completed","targetBranch":"main"}`,
		"4": `{"state":"closed","targetBranch":"main"}`,
		"5": `{"state":"open","targetBranch":"main"}`, // no version yet
	}
	repos := map[string]string{"did:plc:repo": "core", "did:plc:fork": "core-fork"}
	people := map[string]string{"did:plc:repo": "team.test", "did:plc:fork": "alice.test"}
	view := func(did string) string {
		return fmt.Sprintf(`{"uri":"at://%s/org.tangled.repo.manifest/self","knot":"knot.test","value":{"declaration":{"name":%q,"owner":%q}}}`, did, repos[did], people[did])
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "" || req.Method != "GET" {
			t.Errorf("%s %s: %v", req.Method, req.URL, req.Header)
		}
		q := req.URL.Query()
		answer := ""
		switch strings.TrimPrefix(req.URL.Path, "/xrpc/") {
		case "blue.microcosm.identity.resolveMiniDoc":
			answer = fmt.Sprintf(`{"did":%q,"handle":%q}`, q.Get("identifier"), q.Get("identifier"))
		case "org.tangled.temp.repo.getRepoByName":
			for did, name := range repos {
				if name == q.Get("name") && people[did] == q.Get("owner") {
					answer = view(did)
				}
			}
		case "org.tangled.repo.getRepoByRepoDid":
			answer = view(q.Get("repoDid"))
		case "org.tangled.temp.git.listBranches":
			answer = `{"branches":[{"name":"main","oid":"b0"}],"cursor":"more"}`
			if q.Get("cursor") == "more" {
				answer = `{"branches":[{"name":"topic","oid":"h3"},{"name":"topical","oid":"x"}]}`
			}
		case "org.tangled.track.getTicketView":
			answer = tickets[q.Get("uri")[strings.LastIndex(q.Get("uri"), "/")+1:]]
		case "org.tangled.temp.review.listPatches":
			found := patches[q.Get("ticket")[strings.LastIndex(q.Get("ticket"), "/")+1:]]
			if q.Get("order") != "desc" || q.Get("limit") != "1" {
				t.Errorf("asked for all versions: %s", req.URL)
			}
			answer = `{"items":[` + strings.Join(found[:min(1, len(found))], ",") + `]}`
		case "com.atproto.repo.listRecords":
			// Pages of one, and as a knot does, none for an empty cursor.
			all := slices.Concat(patches["4"], patches["1"], patches["3"])
			at := 0
			fmt.Sscan(q.Get("cursor"), &at)
			next := ""
			if at+1 < len(all) {
				next = fmt.Sprintf(`,"cursor":"%d"`, at+1)
			}
			if !q.Has("cursor") || q.Get("cursor") != "" {
				answer = `{"records":[` + all[at] + `]` + next + `}`
			}
		}
		if answer == "" {
			w.WriteHeader(404)
			answer = `{"error":"RecordNotFound","message":"record not found"}`
		}
		if !json.Valid([]byte(answer)) {
			t.Errorf("%s: %s", req.URL, answer)
		}
		w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return Tangled{API: srv.URL, Knot: srv.URL}
}

const (
	tangledTarget = "tangled.org/team.test/core"
	tangledFork   = "tangled.org/alice.test/core-fork"
)

func TestTangledReads(t *testing.T) {
	f, ctx := fakeTangled(t), t.Context()
	for n, want := range map[int]string{1: "OPEN", 3: "MERGED", 4: "CLOSED"} {
		if got, err := f.PullState(ctx, tangledTarget, n); got != want || err != nil {
			t.Errorf("#%d is %q, %v; want %s", n, got, err, want)
		}
	}
	// An issue, a ticket that isn't a pull request yet, and nothing at all.
	for _, n := range []int{2, 5, 6} {
		if got, err := f.PullState(ctx, tangledTarget, n); err == nil {
			t.Errorf("#%d is %q", n, got)
		}
	}
	d, err := f.PullDetails(ctx, tangledTarget, 1)
	want := PullDetails{Repo: tangledTarget, HeadRepo: tangledFork, Number: 1, URL: "https://" + tangledTarget + "/pulls/1",
		Branch: "topic", Base: "main", Head: "h3", State: "OPEN", Title: "Topic", Body: "Prose"}
	if err != nil || d != want {
		t.Errorf("%+v, %v", d, err)
	}
	pulls, err := f.Pulls(ctx, tangledTarget, "topic")
	if want := []ForgePull{
		{Number: 1, URL: want.URL, State: "OPEN", Branch: "topic", Fork: true, HeadRepo: tangledFork},
		{Number: 3, URL: "https://" + tangledTarget + "/pulls/3", State: "MERGED", Branch: "topic", HeadRepo: tangledTarget},
	}; err != nil || !slices.Equal(pulls, want) {
		t.Errorf("%+v, %v", pulls, err)
	}
	if names, err := f.Branches(ctx, tangledFork, "top"); err != nil || !slices.Equal(names, []string{"topic", "topical"}) {
		t.Errorf("%v, %v", names, err)
	}
	if _, err := f.BranchHead(ctx, tangledFork, "gone"); err == nil {
		t.Error("found a branch that isn't there")
	}
	if head, err := f.MergedHead(ctx, tangledTarget, 3, "topic"); head != "m1" || err != nil {
		t.Errorf("%q, %v", head, err)
	}
	if head, err := f.MergedHead(ctx, tangledTarget, 1, "topic"); head != "" || err != nil {
		t.Errorf("an open one merged %q, %v", head, err)
	}
	if _, err := f.PullState(ctx, "tangled.org/team.test/gone", 1); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Error(err)
	}
}

// A repository whose owner took another handle is still found, by the DID a
// step saved: the poll, Upgrade and Abandon all ask by the old name.
func TestTangledFollowsARename(t *testing.T) {
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	const old = "tangled.org/old.test/core"
	f := fakeTangled(t)
	f.DID = r.Store.TangledDID
	if _, err := f.PullState(ctx, old, 3); err == nil {
		t.Error("found by a name nobody has")
	}
	_, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: "atlas/deep", Title: "Deep", Repo: "https://" + old + ".git"})
	if err != nil {
		t.Fatal(err)
	}
	state := State(`{"schema":1,"workstream":{"id":"atlas/deep","phase":"deliver","repo":"` + old + `"},"repoId":"did:plc:repo"}`)
	if err := r.Store.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: state}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := f.PullState(ctx, old, 3); got != "MERGED" || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	if head, err := f.MergedHead(ctx, old, 3, "topic"); head != "m1" || err != nil {
		t.Errorf("%q, %v", head, err)
	}
	pulls, err := f.Pulls(ctx, old, "topic")
	if err != nil || len(pulls) != 2 || pulls[0].HeadRepo != tangledFork || !pulls[0].Fork || pulls[1].HeadRepo != old || pulls[1].Fork {
		t.Errorf("%+v, %v", pulls, err)
	}
	// Any other is found by its name.
	if head, err := f.BranchHead(ctx, tangledFork, "topic"); head != "h3" || err != nil {
		t.Errorf("%q, %v", head, err)
	}
}

// fab serve has no login there: what needs one is left to the owner, with
// where to do it, before he asks for it.
func TestTangledLeavesDeletingToTheOwner(t *testing.T) {
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	r.Forges = []Forge{fakeTangled(t)}
	w, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: "atlas/deep", Title: "Deep", Repo: tangledTarget})
	if err != nil {
		t.Fatal(err)
	}
	state := State(`{"schema":1,"workstream":{"id":"atlas/deep","phase":"build","repo":"` + tangledTarget + `"},"prs":[{"repo":"` + tangledTarget +
		`","headRepo":"` + tangledFork + `","branch":"topical","number":9,"state":"CLOSED","ownership":"owned","createdBranch":true}]}`)
	if err := r.Store.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: state}, nil); err != nil {
		t.Fatal(err)
	}
	p, err := r.PreviewDelete(ctx, "workstream", w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b := p.GitHub.Branches; len(b) != 1 || b[0].Deletable || !strings.Contains(b[0].Why, "https://"+tangledFork+"/branches") {
		t.Errorf("%+v, %s", b, p.GitHub.Error)
	}
	if err := r.Forges[0].ClosePull(ctx, tangledTarget, 1); err == nil || !strings.Contains(err.Error(), "https://"+tangledTarget+"/pulls/1") {
		t.Error(err)
	}
}
