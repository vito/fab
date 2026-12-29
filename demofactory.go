package fab

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"slices"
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

// demoCapped in a brief has its first review reach the repair limit.
const demoCapped = "Demo: repair limit"

// NoSessions is Sessions without an engine, for the demo: releasing does
// nothing, and nothing asks for a session.
type NoSessions struct{}

func (NoSessions) Session(context.Context, string) (*Client, error) {
	return nil, errors.New("no engine sessions in demo mode")
}

func (NoSessions) Release(string) {}

// demoMachine is factory.machine's table.
var demoMachine = Machine{DraftFirst: true, StateVersion: stateVersion,
	Phases: Phases,
	Next: map[string][]string{
		"intake":  {"build", "gate", "failed"},
		"build":   {"gate", "done", "failed", "abandoned"},
		"gate":    {"build", "deliver", "done", "failed", "abandoned"},
		"deliver": {"done", "build", "gate", "failed", "abandoned"},
		"done":    {"build"},
		"failed":  {"build", "gate", "deliver", "abandoned"},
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
	Build   int    `json:"build"`
	Stack   bool   `json:"stack,omitempty"`
	Round   int    `json:"round"`
	Head    string `json:"head"`
	Verdict string `json:"verdict"`
	Report  string `json:"report"`
}

type demoState struct {
	Schema     int `json:"schema"`
	Workstream struct {
		ID     string     `json:"id"`
		Title  string     `json:"title"`
		Brief  string     `json:"brief"`
		Repo   string     `json:"repo"`
		Base   string     `json:"base"`
		Phase  string     `json:"phase"`
		Images []ImageRef `json:"images,omitempty"`
		// Kept as the factory keeps them.
		Models modelSettings `json:"models"`
		Stages []string      `json:"stages"`
	} `json:"workstream"`
	Agents    []StateAgent     `json:"agents"`
	PRs       []map[string]any `json:"prs"`
	Questions []QuestionSpec   `json:"questions"`
	Round     struct {
		Build     int `json:"build"`
		Gate      int `json:"gate"`
		Kickbacks int `json:"kickbacks"`
	} `json:"round"`
	Asked int        `json:"asked"`
	Gates []demoGate `json:"gates"`
	// Seeded attempts without a verdict, passed through.
	Incomplete json.RawMessage `json:"incomplete,omitempty"`

	Answers []map[string]any `json:"answers"`
	Synced  int              `json:"synced"`
	// Publication says why a finished workstream has no verdict, among
	// other things, as factory/ records it.
	Publication string `json:"publication,omitempty"`
	Stack       string `json:"stack"`
	Report      *struct {
		Handle string `json:"handle"`
		Round  int    `json:"round"`
		Status string `json:"status"`
	} `json:"report,omitempty"`
	Failure *struct {
		Phase string `json:"phase"`
		Error string `json:"error"`
	} `json:"failure,omitempty"`
	WaitingOn     []string   `json:"waitingOn,omitempty"`
	PendingSteers []string   `json:"pendingSteers,omitempty"`
	PendingImages []ImageRef `json:"pendingImages,omitempty"`
	Waiting       string     `json:"waiting,omitempty"` // the agent in force, demo-only
}

// demoLayers is the builder's plan for the demo: a stack of two when the
// brief asks for a stack, else one pull request.
func demoLayers(ws, title, brief string, round int) []demoLayer {
	head := func(n int) string { return fmt.Sprintf("d%02d%d%s", round, n, strings.Repeat("0", 34)) }
	if strings.Contains(strings.ToLower(brief), "stack") {
		return []demoLayer{
			{Layer: 1, Branch: "fab/" + ws + "/1-core", Title: "core: the change itself", Body: "The change the rest builds on.\n\nVerified with the unit tests.", Head: head(1)},
			{Layer: 2, Branch: "fab/" + ws + "/2-ui", Title: "ui: show it", Body: "The UI for the change below.\n\nChecked in the browser.", Head: head(2)},
		}
	}
	return []demoLayer{{Layer: 1, Branch: "fab/" + ws + "/1-change", Title: title, Body: "What changed, and how it was verified.", Head: head(1)}}
}

// The first verdict has one nit per PR and, for stacks, a shared nit.
func demoGateReport(round int, first, stack bool) string {
	if first && stack {
		return fmt.Sprintf("PASS · 3 nits\nRound %d of at most 3.\n\nNIT:\n- #1 core.go:12 — document the default\n- #2 view.elm:30 — shorten the label\n- #3 README.md:8 — add an end-to-end example\n\nRan 2 finders and an editor.", round)
	}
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
	var ev struct {
		Kind, Handle, State, Question, Answer, Text, By string
		Retired                                         []DeletePull
		WaitingOn                                       []string
		Images                                          []ImageRef
		Stages                                          []string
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
		s.Agents = append(s.Agents, StateAgent{Handle: h, Role: role, Unit: unit})
		if role == "gate" {
			// Give stepAgents a name to qualify with the round, as in a real review.
			res.Agents = append(res.Agents, StepAgent{Handle: h, Role: role, Name: "reviewer"})
		}
		s.Waiting = h
	}
	ask := func(kind, text string, options ...string) {
		s.Asked++
		rec := options[0]
		design := false
		q := QuestionSpec{ID: fmt.Sprintf("Q-%d", s.Asked), Kind: kind, Text: text, Options: options, Recommended: rec, Design: design}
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
		return demoLayers(ws, s.Workstream.Title, s.Workstream.Brief, s.Round.Build)
	}
	top := func() string { ls := layers(); return ls[len(ls)-1].Branch }
	spawnBuilder := func(task string) {
		if !f.NoToken && (len(s.PRs) == 0 || s.PRs[len(s.PRs)-1]["state"] == "MERGED") {
			for _, l := range layers() {
				n := 1000 + 10*len(ws) + len(s.PRs) + 1
				base := s.Workstream.Base
				if l.Layer > 1 {
					base = layers()[l.Layer-2].Branch
				}
				repo := deliveryRepo(s.Workstream.Repo)
				s.PRs = append(s.PRs, map[string]any{"repo": repo, "branch": l.Branch, "layer": l.Layer, "base": base, "number": n, "url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, n), "title": l.Title, "state": "OPEN", "draft": true, "head": l.Head, "createdHere": true})
			}
		}
		spawn("builder", "U1")
		res.Sends = append(res.Sends, SendSpec{Agent: s.Waiting, Message: task, Images: s.Workstream.Images, Resume: true})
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
		res.Reports = append(res.Reports, ReportSpec{Name: finalName, Submission: "demo"})
		note(fmt.Sprintf("the final report for gate round %d is written (report.html)", s.Round.Gate))
	}
	runs := func(stage string) bool { return slices.Contains(s.Workstream.Stages, stage) }
	startReport := func(status string) {
		s.Report = &struct {
			Handle string `json:"handle"`
			Round  int    `json:"round"`
			Status string `json:"status"`
		}{"", s.Round.Gate, status}
		if status == "writing" {
			spawn("report", "")
			s.Report.Handle = s.Waiting
			note(fmt.Sprintf("reporter %s is writing the final report for gate round %d", s.Waiting, s.Round.Gate))
		}
	}
	// finish ends a route without Deliver: the PRs stay as they are, and
	// the report follows in its own tick.
	finish := func(attempted bool, why string) {
		s.Waiting = ""
		if s.Publication = ""; !attempted {
			s.Publication = "Not reviewed"
		}
		move("done", why)
		if s.Report == nil || s.Report.Round < s.Round.Gate {
			startReport("due")
			res.Again = true
		} else if s.Report.Status == "writing" {
			s.Waiting = s.Report.Handle
		}
	}
	askIncomplete := func() {
		opts := []string{"Rerun the gate"}
		if !runs("deliver") {
			opts = append(opts, "Finish without a verdict")
		}
		ask("gate-incomplete", "The gate reached no verdict. Retry review.", opts...)
	}
	if ev.Kind == "tick" && s.Workstream.Phase == "intake" && len(s.Questions) == 0 {
		ev.Kind = "created" // a tick in intake retries the spawn
	}
	if s.Workstream.Phase == "abandoned" {
		ev.Kind = ""
	}
	switch ev.Kind {
	case "abandon":
		if s.Workstream.Phase == "build" && len(s.WaitingOn) == 0 || !demoMachine.Allows(s.Workstream.Phase, "abandoned") {
			break
		}
		s.Waiting, s.WaitingOn = "", nil
		for _, p := range s.PRs {
			for _, pr := range ev.Retired {
				if p["number"] == float64(pr.Number) && p["branch"] == pr.Branch {
					p["state"], p["draft"] = pr.State, pr.Draft
				}
			}
		}
		move("abandoned", "abandoned by the owner")
	case "created":
		if !runs("build") {
			move("gate", "review the existing pull requests without a build")
			res.Again = true
			break
		}
		move("build", "trivial lane: the brief names one unit")
		s.Round.Build = 1
		spawnBuilder(s.Workstream.Brief)
	case "agent-settled":
		if ev.Handle == s.Waiting {
			s.Waiting = ""
		}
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
			if len(s.Gates) > 0 {
				// Its answer to the nit the first verdict found.
				s.Answers = append(s.Answers, map[string]any{"round": s.Gates[0].Round, "finding": 1, "status": "FIXED", "commit": "d0c5f1a", "note": ""})
			}
			for _, l := range layers() {
				if pr := latest(l.Branch); pr != nil {
					pr["head"] = l.Head
				}
			}
			what := top()
			if n := len(layers()); n > 1 {
				what = fmt.Sprintf("a stack of %d", n)
			}
			if !runs("gate") {
				finish(false, "the builder submitted "+what+"; Gate is off, so nothing was reviewed")
				break
			}
			move("gate", fmt.Sprintf("build round %d pushed %s", s.Round.Build, what))
			res.Again = true // the gate runs in its own tick
		case "gate":
			if strings.Contains(s.Workstream.Brief, demoCapped) && len(s.Gates) == 0 {
				s.Gates = append(s.Gates, demoGate{Build: s.Round.Build, Round: s.Round.Gate, Head: layers()[0].Head, Verdict: "BLOCK", Report: "BLOCK · 1 important finding\n\nIMPORTANT:\n- #1 export.go:40 — the last page is dropped"})
				ask("gate-cap", fmt.Sprintf("Gate round %d still blocks after the last repair it may start itself: the last page is dropped.", s.Round.Gate),
					"Keep fixing", "Mark ready anyway", "Leave as draft", "Abandon")
				break
			}
			incomplete := !f.NoToken && runs("build") && s.Round.Gate == 1 && len(s.Gates) == 0
			if incomplete {
				askIncomplete()
				break
			}
			stack := len(layers()) > 1
			report := demoGateReport(s.Round.Gate, len(s.Gates) == 0, stack)
			s.Gates = append(s.Gates, demoGate{Stack: stack, Build: s.Round.Build, Round: s.Round.Gate, Head: layers()[len(layers())-1].Head, Verdict: "PASS", Report: report})
			if !runs("deliver") {
				finish(true, fmt.Sprintf("gate round %d: PASS; PRs left as they are", s.Round.Gate))
				break
			}
			move("deliver", fmt.Sprintf("gate round %d PASS", s.Round.Gate))
			res.Again = true // the PRs become ready in their own tick
		case "report":
			if s.Report != nil && s.Report.Status == "writing" && s.Report.Handle == ev.Handle && s.Report.Round == s.Round.Gate {
				keepReport()
			}
		}
	case "tick":
		if len(s.Questions) > 0 {
			break // nothing to do while a question is open
		}
		switch s.Workstream.Phase {
		case "done":
			if s.Report == nil || s.Report.Status != "due" {
				break
			}
			if f.Reporter {
				startReport("writing")
			} else {
				keepReport()
			}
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
			var opened []string
			merged := 0
			for _, l := range layers() {
				pr := latest(l.Branch)
				if pr == nil {
					continue
				}
				if pr["draft"] == true {
					pr["draft"] = false
					pr["openedAt"] = time.Now().UTC().Format(time.RFC3339Nano)
					opened = append(opened, fmt.Sprintf("#%v", pr["number"]))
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
				note("pull requests " + strings.Join(opened, ", ") + " are ready: waiting on you to merge")
				if len(layers()) > 1 {
					s.Stack = "linked"
					note("linked the pull requests as a GitHub stack")
				}
			}
			// A delivered round without a final report gets one (the first
			// round's, or a later round's refresh).
			if s.Report == nil || s.Report.Round < s.Round.Gate {
				if f.Reporter {
					startReport("writing")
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
			if !runs("deliver") && picked(1, "Rerun the gate", "Finish without a verdict") {
				finish(true, "the owner finished without a gate verdict")
				break
			}
			s.Questions = nil
			s.Round.Gate++
			spawn("gate", "")
		case "gate-cap":
			if picked(3, "Keep fixing", "Mark ready anyway", "Leave as draft", "Abandon") {
				move("abandoned", "abandoned by the owner")
				break
			}
			if picked(0, "Keep fixing") {
				s.Round.Build++
				move("build", "another repair round")
				spawnBuilder("Fix what the gate found.")
				break
			}
			move("deliver", "decided despite the BLOCK")
			res.Again = true
		case "failed":
			if picked(1, "Retry", "Abandon") {
				move("abandoned", "abandoned by the owner")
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
	case "stages":
		// As restaged in factory/rules.dang: what it passed is fixed.
		at := s.Workstream.Phase
		if at == "failed" && s.Failure != nil {
			at = s.Failure.Phase
		}
		if at == "done" {
			break
		}
		build := runs("build")
		gate := !build || at == "deliver" || slices.Contains(ev.Stages, "gate")
		next := []string{}
		for _, stage := range allStages {
			if stage == "build" && build || stage == "gate" && gate || stage == "deliver" && build && gate && slices.Contains(ev.Stages, "deliver") {
				next = append(next, stage)
			}
		}
		if slices.Equal(next, s.Workstream.Stages) {
			break
		}
		s.Workstream.Stages = next
		note("the owner set the stages to " + strings.Join(next, " → "))
		switch {
		case s.Workstream.Phase == "gate" && !gate:
			if f.Agents != nil && s.Waiting != "" {
				f.Agents.Stop(ctx, s.Waiting)
			}
			finish(s.Waiting != "" || len(s.Questions) > 0, "the owner turned off Gate")
		case s.Workstream.Phase == "deliver" && !runs("deliver"):
			finish(true, "the owner turned off Deliver")
		case s.Workstream.Phase == "gate" && len(s.Questions) > 0:
			s.Questions = nil
			askIncomplete()
		}
	case "steer":
		ev.Text = strings.TrimSpace(ev.Text)
		if ev.Text == "" {
			break
		}
		from := "the owner"
		if ev.By == "chief" {
			from = "the owner's chief"
		}
		s.Workstream.Brief = strings.TrimSpace(s.Workstream.Brief + "\n\nSteer from " + from + ": " + ev.Text)
		s.Workstream.Images = append(s.Workstream.Images, ev.Images...)
		note("steer: " + ev.Text)
		if len(s.WaitingOn) > 0 {
			s.WaitingOn = ev.WaitingOn
			s.PendingSteers = append(s.PendingSteers, ev.Text)
			s.PendingImages = append(s.PendingImages, ev.Images...)
			if len(s.WaitingOn) > 0 {
				break
			}
			ev.Text = strings.Join(s.PendingSteers, "\n\n")
			s.PendingSteers = nil
			ev.Images, s.PendingImages = s.PendingImages, nil
			for _, a := range s.Agents {
				if a.Role == "builder" {
					s.Waiting = a.Handle
				}
			}
		}
		if s.Workstream.Phase == "build" && s.Waiting != "" && roleOf(s.Waiting) == "builder" {
			res.Sends = append(res.Sends, SendSpec{Agent: s.Waiting, Message: ev.Text, Images: ev.Images, Resume: true})
			break
		}
		// Anywhere else, the steer reopens build with a fresh builder on the
		// branch head (the last one may be gone with its session).
		s.Publication = ""
		if !runs("build") {
			s.Workstream.Stages = append([]string{"build"}, s.Workstream.Stages...)
		}
		if p := s.Workstream.Phase; p == "deliver" || p == "done" {
			s.Round.Kickbacks = 0
			s.Report = nil
		}
		s.Round.Build++
		s.Failure = nil
		if s.Workstream.Phase != "build" {
			move("build", "steered: "+ev.Text)
		}
		spawnBuilder(ev.Text)
	}
	if s.Workstream.Phase == "abandoned" && s.Report != nil && s.Report.Status == "writing" {
		s.Report.Handle, s.Report.Status = "", "failed"
	}
	if f.Agents != nil {
		for i, m := range res.Sends {
			receipt, _ := f.Agents.send(m)
			res.Sends[i].Delivery = receipt.Delivery
			if m.Resume {
				f.Agents.Resume(ctx, m.Agent)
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

// Preview the first stack verdict in the demo report. There is no GitHub
// or Cloud in the demo. Only locations and dispositions go on the drafts.
func demoStackFindings(s demoState, layer int) string {
	round := s.Gates[0].Round
	status := func(answer string) string {
		if len(s.Gates) > 1 {
			return fmt.Sprintf("%s; not restated in round %d", answer, s.Gates[1].Round)
		}
		if answer == "no answer recorded" {
			return "open, no answer recorded"
		}
		return "open; " + answer + ", not reviewed again yet"
	}
	entry := func(n int, place, answer string) string {
		return fmt.Sprintf("- **R%d-F%d · NIT** · `%s`\n  Status: %s", round, n, place, status(answer))
	}
	if layer == 1 {
		answer := "no answer recorded"
		if len(s.Answers) > 0 {
			answer = "reported fixed in d0c5f1a"
		}
		return entry(1, "core.go:12", answer)
	}
	return entry(2, "view.elm:30", "no answer recorded") + "\n\n#### Unattributed findings\n\n" + entry(3, "README.md:8", "no answer recorded")
}

// Standalone studies, never injected into a real reporter's prompt or output.
//
//go:embed fab-dev/reports/structured-findings.html
var demoFindings string

//go:embed fab-dev/reports/page-width.html
var demoWidth string

func demoReport(s demoState) string {
	switch strings.TrimSpace(s.Workstream.Brief) {
	case "report: structured-findings":
		return demoFindings
	case "report: page-width":
		return demoWidth
	}
	e := html.EscapeString
	var prs []string
	for _, p := range s.PRs {
		if p["number"] == nil {
			continue
		}
		prs = append(prs, fmt.Sprintf(`<tr><td><code>%s</code></td><td>#%v</td><td>%s</td></tr>`,
			e(fmt.Sprint(p["branch"])), p["number"], e(fmt.Sprint(p["title"]))))
		if len(s.Gates) > 0 && s.Gates[0].Stack {
			for _, l := range demoLayers(s.Workstream.ID, s.Workstream.Title, s.Workstream.Brief, s.Round.Build) {
				if l.Branch == p["branch"] {
					prs = append(prs, fmt.Sprintf(`<tr><td colspan="3"><details><summary>Draft footer · round %d (Markdown)</summary><pre style="white-space:pre-wrap">%s</pre></details></td></tr>`,
						s.Gates[0].Round, e(demoStackFindings(s, l.Layer))))
				}
			}
		}
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>%[1]s: demo delivery</title>
<style>
body{font:1rem/1.5 system-ui;max-width:50rem;margin:3rem auto;padding:0 1rem;overflow-wrap:anywhere}
table{border-collapse:collapse;width:100%%;table-layout:fixed}th,td{text-align:left;padding:.5rem;border-bottom:1px solid #999}
summary{cursor:pointer}
</style></head><body>
<p>Simulated delivery · %[2]s</p>
<h1>%[1]s</h1>
<table><tr><th>Branch</th><th>PR</th><th>Title</th></tr>
%[3]s</table>
<p>For a sample report, start another demo with the brief <code>report: structured-findings</code> or <code>report: page-width</code>.</p>
</body></html>
`, e(s.Workstream.Title), e(s.Workstream.ID), strings.Join(prs, "\n"))
}
