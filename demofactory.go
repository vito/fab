package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"time"
)

// DemoFactory is a stand-in for the factory module, for `fab serve --demo`,
// UI work and tests: it walks a workstream through the factory's shapes
// (intake → build → gate → deliver → done, questions, history notes,
// sends, steers that respawn the builder; the builder's plan of one pull
// request, or a stack of two when the brief asks for one; every gate
// round's report and the builder's answers; the final report.html) with
// fake agents and no engine. It is not the rules; factory/ is.
type DemoFactory struct {
	// NoToken makes delivery fail, as it does without a GitHub token: the
	// workstream fails with a "failed" question, as the live run did.
	// Without it, the first gate round asks "gate-incomplete" and delivery
	// opens the pull requests.
	NoToken bool
	// MergeAfter is how long after a pull request opens the demo's owner
	// merges it: the first tick in deliver after that sees it merged.
	MergeAfter time.Duration
	// Reporter spawns a (fake) reporter agent when the pull requests open,
	// as the factory does, and keeps report.html when it settles. Without
	// it, report.html comes with the step that opens them.
	Reporter bool
	// Agents, if set, get the step's sends, each resuming its agent, as
	// factory/ delivers them: a steer redirects a paused builder.
	Agents *DemoAgents
}

// NoSessions is Sessions without an engine, for the demo: releasing does
// nothing, and nothing asks for a session.
type NoSessions struct{}

func (NoSessions) Session(context.Context, string) (*Client, error) {
	return nil, errors.New("no engine sessions in demo mode")
}

func (NoSessions) Release(string) {}

// demoMachine is factory.machine's table (contract v0's 14 transitions).
var demoMachine = Machine{
	Phases: Phases,
	Next: map[string][]string{
		"intake":  {"build", "failed"},
		"build":   {"gate", "failed"},
		"gate":    {"build", "deliver", "failed"},
		"deliver": {"done", "build", "failed"},
		"done":    {"build"},
		"failed":  {"build", "gate", "deliver"},
	},
}

func (DemoFactory) Machine(context.Context, string) (Machine, error) { return demoMachine, nil }

type demoLayer struct {
	Layer  int    `json:"layer"`
	Branch string `json:"branch"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Head   string `json:"head"`
}

type demoGate struct {
	Round   int    `json:"round"`
	Head    string `json:"head"`
	Verdict string `json:"verdict"`
	Report  string `json:"report"`
}

type demoState struct {
	Schema     int `json:"schema"`
	Workstream struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Brief string `json:"brief"`
		Repo  string `json:"repo"`
		Base  string `json:"base"`
		Phase string `json:"phase"`
		// The model its agents get, kept as the factory keeps it.
		Model    string `json:"model"`
		Provider string `json:"provider"`
	} `json:"workstream"`
	Agents    []StateAgent     `json:"agents"`
	PRs       []map[string]any `json:"prs"`
	Questions []QuestionSpec   `json:"questions"`
	Round     struct {
		Build     int `json:"build"`
		Gate      int `json:"gate"`
		Kickbacks int `json:"kickbacks"`
	} `json:"round"`
	Asked int `json:"asked"`
	Plan  *struct {
		Layers    []demoLayer `json:"layers"`
		ByBuilder bool        `json:"byBuilder"`
	} `json:"plan,omitempty"`
	Gates   []demoGate       `json:"gates"`
	Answers []map[string]any `json:"answers"`
	Synced  int              `json:"synced"`
	Stack   string           `json:"stack"`
	Report  *struct {
		Handle string `json:"handle"`
		Round  int    `json:"round"`
		Status string `json:"status"`
	} `json:"report,omitempty"`
	Failure *struct {
		Phase string `json:"phase"`
		Error string `json:"error"`
	} `json:"failure,omitempty"`
	PlanStack     *bool    `json:"planStack,omitempty"` // decided from the original brief, not quoted questions
	PendingSteers []string `json:"pendingSteers,omitempty"`
	WaitingOn     []string `json:"waitingOn,omitempty"`
	Waiting       string   `json:"waiting,omitempty"` // the agent in force, demo-only
}

// demoLayers is the builder's plan for the demo: a stack of two when the
// brief asks for a stack, else one pull request.
func demoLayers(ws, title string, stack bool, round int) []demoLayer {
	head := func(n int) string { return fmt.Sprintf("d%02d%d%s", round, n, strings.Repeat("0", 34)) }
	if stack {
		return []demoLayer{
			{Layer: 1, Branch: "fab/" + ws + "/1-core", Title: "core: the change itself", Body: "The change the rest builds on.\n\nVerified with the unit tests.", Head: head(1)},
			{Layer: 2, Branch: "fab/" + ws + "/2-ui", Title: "ui: show it", Body: "The UI for the change below.\n\nChecked in the browser.", Head: head(2)},
		}
	}
	return []demoLayer{{Layer: 1, Branch: "fab/" + ws + "/1-change", Title: title, Body: "What changed, and how it was verified.", Head: head(1)}}
}

// demoGateReport is a gate report in the reviewer's format: a nit in the
// first round with a verdict, which the builder answers, and nothing after.
func demoGateReport(round int, first bool) string {
	if first {
		return fmt.Sprintf("PASS · 1 nit\nRound %d of at most 3.\n\nNIT:\n- #1 README.md:12 — the new flag is not in the usage text\n  fix: add it\n\nRan 2 finders and an editor.", round)
	}
	return fmt.Sprintf("PASS · Nothing to fix.\nRound %d of at most 3, reviewing what changed since the previous round. Resolved or answered since the previous round: #1.\n\nRan 2 finders and an editor.", round)
}

func (f DemoFactory) Step(ctx context.Context, ws string, state State, event json.RawMessage) (json.RawMessage, error) {
	var s demoState
	if err := json.Unmarshal(state, &s); err != nil {
		return nil, err
	}
	if s.PlanStack == nil {
		stack := strings.Contains(strings.ToLower(s.Workstream.Brief), "stack")
		s.PlanStack = &stack
	}
	var ev struct {
		Kind, Handle, State, Question, Answer, Text string
		WaitingOn                                   []string
		Reconcile, BlockingAnswer, Recovery         bool
	}
	if err := json.Unmarshal(event, &ev); err != nil {
		return nil, err
	}
	res := StepResult{Transitions: []Transition{}, Waits: []Wait{}, Questions: []QuestionSpec{}, Reports: []ReportSpec{}}
	move := func(to, why string) {
		res.Transitions = append(res.Transitions, Transition{From: s.Workstream.Phase, To: to, Reason: why})
		s.Workstream.Phase = to
		s.Questions = nil // a transition closes every open question
	}
	spawn := func(role, unit string) {
		h := fmt.Sprintf("DEMO-%s-%s-%d", ws, role, len(s.Agents)+1)
		if f.Agents != nil {
			h = f.Agents.allocate(h)
		}
		s.Agents = append(s.Agents, StateAgent{Handle: h, Role: role, Unit: unit})
		s.Waiting = h
	}
	ask := func(kind, text string, options ...string) {
		s.Asked++
		q := QuestionSpec{ID: fmt.Sprintf("Q-%d", s.Asked), Kind: kind, Text: text, Options: options, Recommended: options[0]}
		s.Questions = append(s.Questions, q)
		res.Questions = append(res.Questions, q)
	}
	// An answer's first line picks the option, as rules.dang reads it; the
	// lines after it are a note.
	picked := func(i int, opts ...string) bool {
		first, _, _ := strings.Cut(strings.TrimSpace(ev.Answer), "\n")
		a := strings.ToLower(strings.TrimSpace(first))
		return a == strings.ToLower(opts[i]) || a == strings.ToLower(string(rune('a'+i)))
	}
	note := func(text string) {
		n, _ := json.Marshal(text)
		res.Notes = append(res.Notes, n)
	}
	roleOf := func(h string) string {
		for _, a := range s.Agents {
			if a.Handle == h {
				return a.Role
			}
		}
		return ""
	}
	layers := func() []demoLayer {
		if s.Plan != nil && len(s.Plan.Layers) > 0 {
			return s.Plan.Layers
		}
		return demoLayers(ws, s.Workstream.Title, *s.PlanStack, s.Round.Build)
	}
	top := func() string { ls := layers(); return ls[len(ls)-1].Branch }
	spawnBuilder := func(task string) {
		s.PendingSteers = nil
		spawn("builder", "U1")
		res.Sends = append(res.Sends, SendSpec{Agent: s.Waiting, Message: task, Resume: true})
		note(fmt.Sprintf("builder %s spawned on %s (round %d)", s.Waiting, top(), s.Round.Build))
	}
	fail := func(phase, why string) {
		s.Failure = &struct {
			Phase string `json:"phase"`
			Error string `json:"error"`
		}{phase, why}
		move("failed", why)
		ask("failed", fmt.Sprintf("%s failed: %s. Retry, or abandon the workstream?", phase, why), "Retry", "Abandon")
	}
	questionKind := func(id string) string {
		for _, q := range s.Questions {
			if q.ID == id {
				return q.Kind
			}
		}
		return ""
	}
	// latest is a layer's last pull request fab opened, if any.
	latest := func(branch string) map[string]any {
		for i := len(s.PRs) - 1; i >= 0; i-- {
			if s.PRs[i]["branch"] == branch && s.PRs[i]["number"] != nil {
				return s.PRs[i]
			}
		}
		return nil
	}
	keepReport := func() {
		s.Report = &struct {
			Handle string `json:"handle"`
			Round  int    `json:"round"`
			Status string `json:"status"`
		}{"", s.Round.Gate, "done"}
		res.Reports = append(res.Reports, ReportSpec{Name: "report.html", HTML: demoReport(s)})
		note(fmt.Sprintf("the final report for gate round %d is written (report.html)", s.Round.Gate))
	}
	gateOpts := []string{"Rerun the gate", "Deliver anyway"}
	if ev.Kind == "tick" && s.Workstream.Phase == "intake" && len(s.Questions) == 0 {
		ev.Kind = "created" // a tick in intake retries the spawn
	}
	if ev.Kind == "tick" && s.Workstream.Phase == "build" {
		if ev.Reconcile && len(s.WaitingOn) > 0 {
			if len(ev.WaitingOn) == 0 {
				ev.Kind, ev.Text = "steer", "Automatic update: the questions no longer block this task. Check the current brief and notes before continuing."
			} else {
				s.WaitingOn = ev.WaitingOn
			}
		} else if len(s.PendingSteers) > 0 && len(ev.WaitingOn) == 0 && s.Waiting != "" && f.Agents != nil {
			if st, _ := f.Agents.State(ctx, s.Waiting); st == "PAUSED" {
				ev.Kind, ev.Text, ev.Reconcile = "steer", "Automatic update: the questions no longer block this task.", true
			}
		}
	}
	switch ev.Kind {
	case "created":
		move("build", "trivial lane: the brief names one unit")
		s.Round.Build = 1
		spawnBuilder(s.Workstream.Brief)
	case "agent-settled":
		if ev.Handle != s.Waiting {
			break // a replaced builder's settlement may already be queued
		}
		s.Waiting = ""
		switch roleOf(ev.Handle) {
		case "builder":
			if ev.State != "IDLE" {
				fail("build", "the builder is "+ev.State)
				break
			}
			if len(ev.WaitingOn) > 0 {
				s.WaitingOn = ev.WaitingOn
				note("builder waiting on you: " + strings.Join(s.WaitingOn, ", "))
				break
			}
			if len(s.PendingSteers) > 0 {
				s.Waiting = ev.Handle
				res.Sends = append(res.Sends, SendSpec{Agent: ev.Handle, Message: strings.Join(s.PendingSteers, "\n\n"), Resume: true})
				s.PendingSteers = nil
				break
			}
			// The builder's plan, with the heads it pushed this round.
			s.Plan = &struct {
				Layers    []demoLayer `json:"layers"`
				ByBuilder bool        `json:"byBuilder"`
			}{demoLayers(ws, s.Workstream.Title, *s.PlanStack, s.Round.Build), true}
			if len(s.Gates) > 0 {
				// Its answer to the nit the first verdict found.
				s.Answers = append(s.Answers, map[string]any{"round": s.Gates[0].Round, "finding": 1, "status": "FIXED", "commit": "d0c5f1a", "note": ""})
			}
			for _, l := range s.Plan.Layers {
				if latest(l.Branch) == nil && !hasBranch(s.PRs, l.Branch) {
					base := s.Workstream.Base
					if l.Layer > 1 {
						base = s.Plan.Layers[l.Layer-2].Branch
					}
					s.PRs = append(s.PRs, map[string]any{"repo": s.Workstream.Repo, "branch": l.Branch, "base": base, "layer": l.Layer, "title": l.Title})
				}
			}
			what := top()
			if n := len(s.Plan.Layers); n > 1 {
				what = fmt.Sprintf("a stack of %d", n)
			}
			move("gate", fmt.Sprintf("build round %d pushed %s", s.Round.Build, what))
			res.Again = true // the gate runs in its own tick
		case "gate":
			incomplete := !f.NoToken && s.Round.Gate == 1 && len(s.Gates) == 0
			if incomplete {
				ask("gate-incomplete", "The gate reached no verdict. Rerun it, or deliver anyway?", gateOpts...)
				break
			}
			report := demoGateReport(s.Round.Gate, len(s.Gates) == 0)
			s.Gates = append(s.Gates, demoGate{Round: s.Round.Gate, Head: layers()[len(layers())-1].Head, Verdict: "PASS", Report: report})
			move("deliver", fmt.Sprintf("gate round %d PASS", s.Round.Gate))
			res.Again = true // the PRs open in their own tick
		case "report":
			keepReport()
		}
	case "tick":
		if len(s.Questions) > 0 {
			break // nothing to do while a question is open
		}
		switch s.Workstream.Phase {
		case "gate":
			if s.Waiting == "" {
				s.Round.Gate++
				spawn("gate", "")
				note(fmt.Sprintf("gate round %d: 2 finders on %s", s.Round.Gate, top()))
			}
		case "deliver":
			if f.NoToken {
				fail("deliver", "gh: no GitHub token (dagger settings --global factory githubToken 'cmd://gh auth token')")
				break
			}
			if !strings.Contains(s.Workstream.Repo, "/") {
				fail("deliver", fmt.Sprintf("gh: %q is not a repository (want owner/name)", s.Workstream.Repo))
				break
			}
			// As factory/ does: open each layer's draft, bottom-up, link a
			// stack, and wait for the owner to merge them (here, MergeAfter
			// after they opened).
			var opened []string
			merged := 0
			for _, l := range layers() {
				pr := latest(l.Branch)
				if pr != nil && pr["state"] == "MERGED" && s.Synced < s.Round.Gate {
					pr = nil // new work after a merge: a new pull request beside it
				}
				if pr == nil {
					for _, p := range s.PRs {
						if p["branch"] == l.Branch && p["number"] == nil {
							pr = p
						}
					}
					if pr == nil {
						base := s.Workstream.Base
						if l.Layer > 1 {
							base = layers()[l.Layer-2].Branch
						}
						pr = map[string]any{"repo": s.Workstream.Repo, "branch": l.Branch, "base": base, "layer": l.Layer, "title": l.Title}
						s.PRs = append(s.PRs, pr)
					}
					n := 1000 + 10*len(ws) + countNumbered(s.PRs) + 1
					pr["number"] = n
					pr["url"] = fmt.Sprintf("https://github.com/%s/pull/%d", s.Workstream.Repo, n)
					pr["state"], pr["draft"], pr["head"] = "OPEN", true, l.Head
					pr["openedAt"] = time.Now().UTC().Format(time.RFC3339Nano)
					opened = append(opened, fmt.Sprintf("#%d", n))
					continue
				}
				openedAt, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(pr["openedAt"]))
				if pr["state"] == "OPEN" && time.Since(openedAt) >= f.MergeAfter {
					pr["state"], pr["draft"] = "MERGED", false
				}
				if pr["state"] == "MERGED" {
					merged++
				}
			}
			s.Synced = s.Round.Gate
			if len(opened) > 0 {
				note("draft pull requests " + strings.Join(opened, ", ") + " are open: waiting on you to mark them ready and merge")
				if len(layers()) > 1 {
					s.Stack = "linked"
					note("linked the pull requests as a stack (gh stack link)")
				}
			}
			// A delivered round without a final report gets one (the first
			// round's, or a later round's refresh).
			if s.Report == nil || s.Report.Round < s.Round.Gate {
				if f.Reporter {
					spawn("report", "")
					s.Report = &struct {
						Handle string `json:"handle"`
						Round  int    `json:"round"`
						Status string `json:"status"`
					}{s.Waiting, s.Round.Gate, "writing"}
					note(fmt.Sprintf("reporter %s is writing the final report for gate round %d", s.Waiting, s.Round.Gate))
				} else {
					keepReport()
				}
			}
			if len(opened) == 0 && merged == len(layers()) {
				labels := []string{}
				for _, l := range layers() {
					labels = append(labels, fmt.Sprintf("#%v", latest(l.Branch)["number"]))
				}
				what := "pull request "
				if len(labels) > 1 {
					what = "pull requests "
				}
				move("done", what+strings.Join(labels, ", ")+" merged")
			}
		}
	case "answered":
		switch questionKind(ev.Question) {
		case "gate-incomplete":
			if picked(1, gateOpts...) {
				move("deliver", "you: deliver anyway")
				res.Again = true
				break
			}
			s.Questions = nil
			s.Round.Gate++
			spawn("gate", "")
		case "failed":
			if picked(1, "Retry", "Abandon") {
				s.Questions = nil
				note("you abandoned it")
				break
			}
			if s.Failure != nil {
				phase := s.Failure.Phase
				move(phase, "you: retry")
				s.Failure = nil
				if phase == "build" {
					// A new builder, as factory/ replaces a stopped one.
					spawnBuilder(s.Workstream.Brief)
					break
				}
				res.Again = true
			}
		}
	case "steer":
		if ev.Recovery {
			// Match the factory: the previous attempt may have delivered
			// all pending guidance, not just the last answer.
			for i := len(s.PendingSteers) - 1; i >= 0; i-- {
				s.Workstream.Brief = strings.TrimSuffix(s.Workstream.Brief, "\n\nSteer from the owner: "+s.PendingSteers[i])
			}
			s.PendingSteers = nil
		}
		note("steer: " + ev.Text)
		if !ev.Reconcile {
			s.Workstream.Brief += "\n\nSteer from the owner: " + ev.Text
		}
		if len(ev.WaitingOn) > 0 && (s.Workstream.Phase == "build" || (s.Workstream.Phase == "failed" && (ev.BlockingAnswer || ev.Recovery))) {
			s.PendingSteers = append(s.PendingSteers, ev.Text)
			if s.Workstream.Phase == "failed" {
				s.Failure = nil
				move("build", "owner guidance received; other questions remain")
			}
			if s.Waiting == "" {
				s.WaitingOn = ev.WaitingOn
			}
			break
		}
		ev.Text = strings.Join(append(s.PendingSteers, ev.Text), "\n\n")
		s.PendingSteers = nil
		if len(s.WaitingOn) > 0 {
			s.WaitingOn = nil
			for _, a := range s.Agents {
				if a.Role == "builder" {
					s.Waiting = a.Handle
				}
			}
		}
		if s.Workstream.Phase == "build" && s.Waiting != "" && roleOf(s.Waiting) == "builder" {
			res.Sends = append(res.Sends, SendSpec{Agent: s.Waiting, Message: ev.Text, Resume: true})
			break
		}
		// Anywhere else, the steer reopens build with a fresh builder on the
		// branch head (the last one may be gone with its session).
		if p := s.Workstream.Phase; p == "deliver" || p == "done" {
			s.Round.Kickbacks = 0
		}
		s.Round.Build++
		s.Failure = nil
		if s.Workstream.Phase != "build" {
			move("build", "steered: "+ev.Text)
		}
		spawnBuilder(ev.Text)
	}
	if f.Agents != nil {
		// DemoAgents.Send tests liveness under the same lock as delivery.
		// A Stop can beat even an early answer, before the builder parks.
		for i := 0; i < len(res.Sends); i++ {
			m := res.Sends[i]
			if _, err := f.Agents.Send(ctx, m.Agent, m.Message); err != nil {
				if st, _ := f.Agents.State(ctx, m.Agent); st != "STOPPED" || roleOf(m.Agent) != "builder" {
					return nil, err
				}
				res.Sends = res.Sends[:i]
				spawnBuilder(s.Workstream.Brief)
				i-- // deliver the replacement's opening task instead
				continue
			}
			if m.Resume {
				f.Agents.Resume(m.Agent)
			}
		}
	}
	// Waits are the whole set: an event that changes nothing keeps them.
	res.Waits = []Wait{}
	if s.Waiting != "" {
		res.Waits = append(res.Waits, Wait{Agent: s.Waiting})
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	res.State = raw
	return json.Marshal(res)
}

func hasBranch(prs []map[string]any, branch string) bool {
	for _, p := range prs {
		if p["branch"] == branch {
			return true
		}
	}
	return false
}

func countNumbered(prs []map[string]any) int {
	n := 0
	for _, p := range prs {
		if p["number"] != nil {
			n++
		}
	}
	return n
}

// demoReport is the demo's final report, in the shape the factory asks its
// reporter for: a caveat, a stat strip, numbered sections with before and
// after, a table saying how each thing was measured, what is not proven,
// the trade-offs that are the owner's call, and how to try it.
func demoReport(s demoState) string {
	e := html.EscapeString
	var prs []string
	for _, p := range s.PRs {
		if p["number"] == nil {
			continue
		}
		prs = append(prs, fmt.Sprintf(`<tr><td><code>%s</code></td><td><a href="%s">#%v</a></td><td>%s</td></tr>`,
			e(fmt.Sprint(p["branch"])), e(fmt.Sprint(p["url"])), p["number"], e(fmt.Sprint(p["title"]))))
	}
	layers := 1
	if s.Plan != nil {
		layers = len(s.Plan.Layers)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>%[1]s: report</title>
<style>
body{font:15px/1.55 system-ui,sans-serif;max-width:46rem;margin:2.5rem auto;padding:0 1rem;color:#1d1d1b}
h1{font-size:1.6rem;margin:0 0 .3rem}h2{font-size:1.15rem;margin:2rem 0 .5rem;border-bottom:1px solid #e3e0d8;padding-bottom:.2rem}
.caveat{background:#fbf6e9;border:1px solid #eadfbf;border-radius:6px;padding:.7rem .9rem}
.stats{display:flex;gap:.8rem;flex-wrap:wrap;margin:1.2rem 0}.stat{flex:1;min-width:9rem;border:1px solid #e3e0d8;border-radius:6px;padding:.6rem .8rem}
.stat b{display:block;font-size:1.4rem}.stat span{color:#6b6a66;font-size:.85rem}
.ba{display:grid;grid-template-columns:1fr 1fr;gap:.8rem}.ba div{border:1px solid #e3e0d8;border-radius:6px;padding:.5rem .7rem}
.ba h4{margin:0 0 .3rem;font-size:.8rem;text-transform:uppercase;color:#6b6a66}
table{border-collapse:collapse;width:100%%;font-size:.92rem}th,td{text-align:left;border-bottom:1px solid #e3e0d8;padding:.35rem .5rem;vertical-align:top}
.call{font-weight:600;color:#9a5b00}code{font-size:.9em}
</style></head><body>
<h1>%[1]s</h1>
<p>Demo workstream <code>%[2]s</code> on <code>%[3]s</code>. This page is made up by <code>fab serve --demo</code>; a real one is written by the reporter agent.</p>
<p class="caveat"><b>Read this first.</b> Every result here comes from the builder's own report and the review gate's; the reporter re-read the diff but re-ran nothing. Nothing was measured on a real deployment.</p>
<div class="stats">
<div class="stat"><b>%[4]d</b><span>pull requests (layers of the stack)</span></div>
<div class="stat"><b>%[5]d</b><span>gate rounds with a verdict</span></div>
<div class="stat"><b>%[6]d</b><span>findings answered by the builder</span></div>
</div>
<h2>1. The change</h2>
<div class="ba"><div><h4>Before</h4>The behaviour the brief describes.</div><div><h4>After</h4>What the pull requests change, layer by layer.</div></div>
<h2>2. Checked how</h2>
<table><tr><th>What</th><th>Result</th><th>How it was measured</th></tr>
<tr><td>Unit tests</td><td>pass</td><td>The builder's run of the project's tests, as it reported it</td></tr>
<tr><td>Review gate</td><td>PASS</td><td>2 finders and an editor per round, on the whole stack's range</td></tr></table>
<h2>3. Not proven / not done</h2>
<ul><li>No run against production data.</li><li>The UI layer was checked by eye, not by a test.</li></ul>
<h2>4. Trade-offs</h2>
<table><tr><th>Trade-off</th><th>Chosen</th><th>Your call?</th></tr>
<tr><td>Split into a stack</td><td>%[7]s</td><td class="call">Yes</td></tr></table>
<h2>5. Try it</h2>
<table><tr><th>Branch</th><th>Pull request</th><th>Title</th></tr>
%[8]s</table>
</body></html>
`, e(s.Workstream.Title), e(s.Workstream.ID), e(s.Workstream.Repo), layers, len(s.Gates), len(s.Answers),
		map[bool]string{true: "a stack of " + fmt.Sprint(layers), false: "one pull request"}[layers > 1], strings.Join(prs, "\n"))
	return b.String()
}
