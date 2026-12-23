package fab

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// An existing ledger, including the original one-option question. Also
// usable as a disposable UI fixture with the installed factory.
func seedParkedReview(t *testing.T, st *Store, id string, count int, draft bool) Question {
	t.Helper()
	ctx := t.Context()
	w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: id, Title: "Restack the export changes", Repo: "sample/atlas", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	var pulls []trackedPull
	var heads, checks strings.Builder
	base := "main"
	for i := 1; i <= count; i++ {
		num := 100 + i
		branch := fmt.Sprintf("export-%d", i)
		ownership := "external"
		if draft {
			ownership = "owned"
		}
		p := trackedPull{ID: branch, Branch: branch, Base: base, Repo: w.Repo, HeadRepo: w.Repo, Number: &num, Head: fmt.Sprintf("%040x", num), PinnedHead: fmt.Sprintf("%040x", i), State: "OPEN", Draft: draft, Ownership: ownership, URL: fmt.Sprintf("https://github.com/sample/atlas/pull/%d", num)}
		pulls = append(pulls, p)
		base = branch
		fmt.Fprintf(&heads, "#%d: %s → %s\n", num, p.PinnedHead, p.Head)
		fmt.Fprintf(&checks, "#%d: unit passed\n", num)
	}
	for key, text := range map[string]string{"heads": heads.String(), "checks": checks.String() + "Integration failed: missing fixture <orders>"} {
		if _, err := st.PutNote(ctx, NoteInput{ID: id + "/" + key, Kind: "RESULT", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	q := QuestionSpec{ID: "Q-1", Kind: "gate-incomplete", Text: "Gate round 1 reached no verdict. Retry review before publication.\nKnown IMPORTANT findings: 1.\n- #1 export.go:42 — Empty exports overwrite existing files", Options: []string{"Rerun the gate"}, Recommended: "Rerun the gate"}
	state := InitialState(w)
	state["workstream"].(map[string]any)["phase"] = "gate"
	state["agents"] = []StateAgent{{Handle: "builder-" + id, Role: "builder"}}
	state["prs"] = pulls
	state["lastBuild"] = map[string]any{"round": 1, "head": pulls[count-1].Head, "reply": "Stack rebuilt. One check still failing."}
	state["round"] = map[string]int{"build": 1, "gate": 1}
	state["incomplete"] = json.RawMessage(`[{"round":1,"head":"` + pulls[count-1].Head + `","verdict":"INCOMPLETE","report":"Partial review: one finder stopped","review":{"run":"partial","complete":false,"answered":1,"missing":["second"],"findings":[{"number":1,"path":"export.go","line":42,"section":"IMPORTANT","severity":"IMPORTANT","claim":"Empty exports overwrite existing files","worth":"data loss","fix":"check first","fixKind":"change","evidence":"write()","reproduction":"Export twice","anchored":true,"causedByChange":true,"finders":["first"],"sources":[1]}]}}]`)
	state["questions"] = []QuestionSpec{q}
	state["asked"] = 1
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	res := StepResult{State: raw, Questions: []QuestionSpec{q}, Transitions: []Transition{{From: "intake", To: "build"}, {From: "build", To: "gate"}}}
	step, _ := json.Marshal(res)
	if err := st.ApplyStep(ctx, ev, step, res, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAgentState(ctx, "builder-"+id, "RELEASED", ""); err != nil {
		t.Fatal(err)
	}
	qs, err := st.Questions(ctx, id, true)
	if err != nil || len(qs) != 1 {
		t.Fatal(qs, err)
	}
	return qs[0]
}

func TestFinishWithoutReview(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		draft bool
	}{{"stack", 11, false}, {"draft", 1, true}, {"ready", 1, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "fab.db")
			open := func() *Store {
				st, err := OpenStore(path)
				if err != nil {
					t.Fatal(err)
				}
				return st
			}
			const ws = "atlas/restack"
			st := open()
			q := seedParkedReview(t, st, ws, tc.count, tc.draft)
			st.Close()
			st = open()
			r := &Runner{Store: st, Factory: DemoFactory{}}
			srv := httptest.NewServer(Handler(st, r))
			base := "/v1/questions/" + url.PathEscape(q.ID)
			post := func(expected int64, status int) {
				call(t, srv, "POST", base+"/finish-without-review", map[string]int64{"expected": expected}, status, nil)
			}
			post(0, 400)
			post(q.Instance+1, 409)
			call(t, srv, "POST", base+"/answer", map[string]string{"answer": finishChoice}, 400, nil)
			post(q.Instance, 200)
			post(q.Instance, 409)
			srv.Close()
			st.Close()
			st = open()
			defer st.Close()
			r = &Runner{Store: st, Factory: DemoFactory{}}
			srv = httptest.NewServer(Handler(st, r))
			defer srv.Close()
			post(q.Instance, 409)
			if pending, err := st.PendingEvents(ctx, ws); err != nil || len(pending) != 0 {
				t.Fatal(pending, err)
			}
			if _, err := r.Tick(ctx, ws); err != nil {
				t.Fatal(err)
			}
			if err := r.Drain(ctx, ws); err != nil {
				t.Fatal(err)
			}
			var d wsDetail
			call(t, srv, "GET", "/v1/workstreams/atlas%2Frestack", nil, 200, &d)
			if d.Workstream.Phase != "done" || len(d.Agents) != 1 || len(d.Questions) != 1 || d.Questions[0].Answer == nil || *d.Questions[0].Answer != finishChoice || len(d.Reports) != 1 || d.Reports[0].Previous {
				t.Fatal(d)
			}
			var f finishRecord
			if err := json.Unmarshal(d.State, &f); err != nil || f.Publication != finishChoice || len(f.Incomplete) != 1 || f.LastGate != nil || len(f.PRs) != tc.count || f.PRs[0].Draft != tc.draft || f.PRs[0].State != "OPEN" {
				t.Fatal(f, err)
			}
			task, _, err := st.Note(ctx, ws)
			if err != nil || task.Status != "DONE" || len(task.Evidence) != tc.count+2 || !slices.Contains(task.Evidence, d.Reports[0].Result.Citation) {
				t.Fatal(task, err)
			}
			resp, err := http.Get(srv.URL + d.Reports[0].URL)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			for _, want := range []string{finishReason, "no verdict", "Stack rebuilt", "Empty exports overwrite", "unit passed", "failed: missing fixture &lt;orders&gt;", f.PRs[tc.count-1].Head} {
				if !strings.Contains(string(body), want) {
					t.Fatalf("missing %q in report: %s", want, body)
				}
			}
			if _, err := r.Steer(ctx, ws, "Another change"); err != nil {
				t.Fatal(err)
			}
			if err := r.Drain(ctx, ws); err != nil {
				t.Fatal(err)
			}
			post(q.Instance, 409)
			task, _, err = st.Note(ctx, ws)
			if err != nil || task.Status != "OPEN" || phaseOf(t, r, ws) != "build" {
				t.Fatal(task, err)
			}
		})
	}
}
