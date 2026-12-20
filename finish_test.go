package fab

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
)

type lostBuilder struct{ Agents }

func (lostBuilder) Stop(context.Context, string) error { return nil }
func (lostBuilder) State(context.Context, string) (string, error) {
	return "", errors.New("session lost")
}

func TestFinishWithResults(t *testing.T) {
	for _, journey := range []string{"investigation", "design", "stop", "failure", "poll", "plan", "steer"} {
		t.Run(journey, func(t *testing.T) {
			ctx := t.Context()
			const ws = "shop/orders"
			path := filepath.Join(t.TempDir(), "fab.db")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			st, err := OpenStore(path)
			must(err)
			defer func() { st.Close() }()
			r := &Runner{Store: st, Agents: lostBuilder{}, Sessions: NoSessions{}, ReportsDir: t.TempDir()}
			reopen := func() {
				must(st.Close())
				st, err = OpenStore(path)
				must(err)
				r.Store = st
			}
			_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Check refund coverage"})
			must(err)
			ev.writer = rand.Text()
			in := deliveryInput{Token: ev.writer, Nonce: rand.Text(), Attempt: "1:0", Finish: true, HTML: "<html><p>Gross sales only</p></html>", Description: "Refunds omitted"}
			state := func(phase string, assignment int, extra string) State {
				return State(fmt.Sprintf(`{"workstream":{"id":%q,"phase":%q},"round":{"build":1,"gate":0,"assignment":%d},"agents":[{"handle":"B","role":"builder"}]%s}`, ws, phase, assignment, extra))
			}
			apply := func(res StepResult) error {
				raw, err := json.Marshal(res)
				must(err)
				return st.ApplyStep(ctx, ev, raw, res, nil)
			}
			build := func(assignment int) {
				must(apply(StepResult{State: state("build", assignment, ""), Waits: []Wait{{Agent: "B"}}}))
			}
			build(0)
			queue := func(kind string) {
				ev, err = st.AppendEvent(ctx, ws, map[string]any{"kind": kind})
				must(err)
			}
			request := func(method, url string, input any, status int) string {
				t.Helper()
				b, _ := json.Marshal(input)
				req := httptest.NewRequest(method, url, bytes.NewReader(b))
				req.Host = "localhost"
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				Handler(st, r).ServeHTTP(w, req)
				if w.Code != status {
					t.Fatalf("%s: want %d, got %d: %s", url, status, w.Code, w.Body.String())
				}
				return w.Body.String()
			}
			submit := func(d deliveryInput, status int) {
				t.Helper()
				request("POST", "/v1/workstreams/shop%2Forders/delivery/submit", d, status)
			}
			put := func(input NoteInput) Note {
				_, err := st.PutNote(ctx, input)
				must(err)
				n, _, err := st.Note(ctx, input.ID)
				must(err)
				return n
			}
			blocked := func(want bool) {
				x, err := st.NoteIndex(ctx)
				must(err)
				if x.Blocked("shop/help") != want {
					t.Fatal("wrong dependent state")
				}
			}
			put(NoteInput{ID: "shop/help", Kind: "TASK", Text: "Update help", BlockedBy: []string{ws}})
			other := put(NoteInput{ID: "shop/help/example", Kind: "RESULT", Text: "Example"})
			in.Evidence = []string{other.Citation}
			submit(in, 409)
			result := put(NoteInput{ID: ws + "/coverage", Kind: "RESULT", Text: "CSV excludes a $12 refund"})
			in.Evidence = []string{result.Citation, "fixture order 17"}
			blocked(true)
			plan := deliveryInput{Token: in.Token, Nonce: rand.Text(), Attempt: in.Attempt, Receipt: &writeReceipt{Key: rand.Text(), Kind: "push", Actor: "operator", Target: json.RawMessage(`{}`)}}
			if journey == "steer" {
				// A callback that started before the owner requested a PR
				// retries the identical submission, not a new attempt lookup.
				queue("steer")
				must(st.StepStarted(ctx, ev.Seq))
				submit(in, 503)
				build(1)
				submit(in, 409)
				plan.Attempt = "1:0:1"
				submit(plan, 200)
				blocked(true)
				return
			}
			if journey == "plan" {
				submit(plan, 200)
				submit(in, 409)
				return
			}
			assignment := 0
			snapshot := func() *finishSnapshot {
				_, s, err := st.Workstream(ctx, ws)
				must(err)
				d, err := st.delivery(ctx, ws, State(s), true)
				must(err)
				return d.Finish
			}
			finish := func() error {
				refs, _ := json.Marshal(in.Evidence)
				return apply(StepResult{State: state("done", assignment, `,"report":{"round":0,"status":"done"},"resultEvidence":`+string(refs)), Reports: []ReportSpec{{Name: finalName, Submission: in.Nonce}}})
			}
			submit(in, 200)
			submit(plan, 409)
			if journey == "design" {
				queue("tick")
				if snapshot() == nil {
					t.Fatal("missing finish")
				}
				yes := true
				q := put(NoteInput{ID: ws + "/design", Kind: "QUESTION", Text: "Show gross or net?", Options: []string{"Gross", "Net"}, Blocking: &yes})
				if finish() == nil {
					t.Fatal("late blocker ignored")
				}
				must(apply(StepResult{State: state("build", 0, `,"waitingOn":["shop/orders/design"]`)}))
				_, _, err := st.AnswerNote(ctx, q.ID, "Gross. Stop at the design; no PR.")
				must(err)
				decision, _, err := st.Note(ctx, q.ID)
				must(err)
				queue("steer")
				assignment++
				build(assignment)
				submit(in, 200) // exact replay acknowledges, never reactivates
				if snapshot() != nil {
					t.Fatal("old finish carried across steer")
				}
				in.Nonce = rand.Text()
				submit(in, 409)
				in.Attempt = "1:0:1"
				in.Evidence = append(in.Evidence, decision.Citation)
				in.Description = "Use the gross sales layout"
				submit(in, 200)
				changed, err := st.setAgentState(ctx, "B", "FAILED", "old poll", "1:0")
				must(err)
				if changed || snapshot().Terminal != "" {
					t.Fatal("old poll won")
				}
				_, waited, err := st.agentSettled(ctx, "B", "FAILED", "old failure", "1:0")
				must(err)
				if waited || snapshot().Terminal != "" {
					t.Fatal("old wait won")
				}
			}
			// Race the settlement with a pending tick in the failure cases.
			terminal := journey == "stop" || journey == "failure" || journey == "poll"
			if terminal {
				queue("tick")
				must(st.StepStarted(ctx, ev.Seq))
			}
			if journey == "stop" {
				_, err := r.StopAgent(ctx, "B")
				must(err)
			}
			if journey == "poll" {
				attempt, err := st.currentAttempt(ctx, ws)
				must(err)
				_, err = st.setAgentState(ctx, "B", "FAILED", "model unavailable", attempt)
				must(err)
				reopen() // poll persisted, watcher hadn't committed before loss
			}
			settlement := "LOST"
			if journey == "failure" {
				settlement = "FAILED"
			}
			settled, waited, err := st.agentSettled(ctx, "B", settlement, "", in.Attempt)
			must(err)
			if !waited {
				t.Fatal("missing wait")
			}
			if !terminal {
				ev = settled
				must(st.StepStarted(ctx, ev.Seq))
			}
			reopen()
			f := snapshot()
			if f == nil || f.Submission != in.Nonce {
				t.Fatal(f)
			}
			if journey == "poll" && (f.Terminal != "FAILED" || f.Diagnostic != "model unavailable") {
				t.Fatal(f)
			}
			if terminal {
				if f.Terminal == "" || finish() == nil {
					t.Fatal("terminal builder completed", f)
				}
				blocked(true)
				return
			}
			put(NoteInput{ID: result.ID, Kind: "RESULT", Text: "Revision after submission"})
			must(finish())
			r.releaseIfIdle(ctx, ws)
			if !r.released[ws] {
				t.Fatal("session retained")
			}
			reopen()
			blocked(false)
			task, _, err := st.Note(ctx, ws)
			must(err)
			must(st.attachLinks(ctx, &task))
			if task.Status != "DONE" || !slices.Equal(task.Evidence, in.Evidence) || len(task.Links) == 0 || task.Links[0].Rev != 1 {
				t.Fatal(task)
			}
			reports, err := st.Reports(ctx, ws)
			must(err)
			if len(reports) != 1 || reports[0].Previous || !slices.Equal(reports[0].Result.Evidence, in.Evidence) || request("GET", reports[0].URL, nil, 200) != in.HTML {
				t.Fatal(reports)
			}
		})
	}
}
