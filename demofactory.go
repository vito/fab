package fab

import (
	"context"
	_ "embed"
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

// demoMachine is factory.machine's table.
var demoMachine = Machine{
	Phases: Phases,
	Next: map[string][]string{
		"intake":  {"build", "gate", "failed"},
		"build":   {"gate", "done", "failed", "abandoned"},
		"gate":    {"build", "deliver", "done", "failed", "abandoned"},
		"deliver": {"done", "build", "failed", "abandoned"},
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
		// The model its agents get, kept as the factory keeps it.
		Model      string `json:"model"`
		Provider   string `json:"provider"`
		Effort     string `json:"effort"`
		ReviewOnly bool   `json:"reviewOnly,omitempty"`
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
	WaitingOn     []string          `json:"waitingOn,omitempty"`
	PendingSteers []string          `json:"pendingSteers,omitempty"`
	PendingImages []ImageRef        `json:"pendingImages,omitempty"`
	PendingOps    []pendingOpRecord `json:"pendingOps,omitempty"`
	Waiting       string            `json:"waiting,omitempty"` // the agent in force, demo-only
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
		Kind, Handle, State, Question, Answer, Text string
		Retired                                     []DeletePull
		WaitingOn                                   []string
		Images                                      []ImageRef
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
		if kind == "delivery-preview" {
			rec = ""
			design = true
		}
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
		if s.Plan != nil && len(s.Plan.Layers) > 0 {
			return s.Plan.Layers
		}
		return demoLayers(ws, s.Workstream.Title, s.Workstream.Brief, s.Round.Build)
	}
	top := func() string { ls := layers(); return ls[len(ls)-1].Branch }
	spawnBuilder := func(task string) {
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
	gateOpts := []string{"Rerun the gate", "Deliver anyway"}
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
		if s.Workstream.ReviewOnly {
			move("gate", "review-only workstream: entering gate without a builder")
			res.Again = true
			break
		}
		move("build", "trivial lane: the brief names one unit")
		s.Round.Build = 1
		// Simulate a plan while the builder is still running.
		s.Plan = &struct {
			Layers    []demoLayer `json:"layers"`
			ByBuilder bool        `json:"byBuilder"`
		}{demoLayers(ws, s.Workstream.Title, s.Workstream.Brief, 1), true}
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
			if isDemoPreviewBrief(s.Workstream.Brief) {
				seedDemoDeliveryPreview(&s, ws)
				move("gate", fmt.Sprintf("build round %d queued delivery preview ops", s.Round.Build))
				res.Again = true
				break
			}
			// The builder's plan, with the heads it pushed this round.
			s.Plan = &struct {
				Layers    []demoLayer `json:"layers"`
				ByBuilder bool        `json:"byBuilder"`
			}{demoLayers(ws, s.Workstream.Title, s.Workstream.Brief, s.Round.Build), true}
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
					s.PRs = append(s.PRs, map[string]any{"repo": deliveryRepo(s.Workstream.Repo), "branch": l.Branch, "base": base, "layer": l.Layer, "title": l.Title})
				}
			}
			what := top()
			if n := len(s.Plan.Layers); n > 1 {
				what = fmt.Sprintf("a stack of %d", n)
			}
			move("gate", fmt.Sprintf("build round %d pushed %s", s.Round.Build, what))
			res.Again = true // the gate runs in its own tick
		case "gate":
			incomplete := !f.NoToken && !s.Workstream.ReviewOnly && !isDemoPreviewBrief(s.Workstream.Brief) && s.Round.Gate == 1 && len(s.Gates) == 0
			if incomplete {
				ask("gate-incomplete", "The gate reached no verdict. Rerun it, or deliver anyway?", gateOpts...)
				break
			}
			stack := len(layers()) > 1
			report := demoGateReport(s.Round.Gate, len(s.Gates) == 0, stack)
			s.Gates = append(s.Gates, demoGate{Stack: stack, Round: s.Round.Gate, Head: layers()[len(layers())-1].Head, Verdict: "PASS", Report: report})
			if s.Workstream.ReviewOnly {
				move("done", fmt.Sprintf("review-only gate round %d: PASS (no GitHub changes)", s.Round.Gate))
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
				break
			}
			move("deliver", fmt.Sprintf("gate round %d PASS", s.Round.Gate))
			if len(s.PendingOps) > 0 && isDemoPreviewBrief(s.Workstream.Brief) {
				ask("delivery-preview", demoPreviewQuestionText(s.PendingOps), "Deliver", "Steer", "Abandon")
				break
			}
			res.Again = true // the PRs open in their own tick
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
			if len(s.PendingOps) > 0 {
				applyDemoPendingOps(&s, ws, note)
				s.Synced = s.Round.Gate
				if s.Report == nil || s.Report.Round < s.Round.Gate {
					keepReport()
				}
				if demoExternalOnly(s.PRs) {
					move("done", "updated external pull request")
				}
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
						pr = map[string]any{"branch": l.Branch, "base": base, "layer": l.Layer, "title": l.Title}
						s.PRs = append(s.PRs, pr)
					}
					n := 1000 + 10*len(ws) + countNumbered(s.PRs) + 1
					pr["number"] = n
					pr["repo"] = deliveryRepo(s.Workstream.Repo)
					pr["url"] = fmt.Sprintf("https://github.com/%s/pull/%d", pr["repo"], n)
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
		case "delivery-preview":
			if picked(2, "Deliver", "Steer", "Abandon") {
				move("abandoned", "abandoned by the owner")
				break
			}
			s.Questions = nil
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
	case "steer":
		ev.Text = strings.TrimSpace(ev.Text)
		if ev.Text == "" {
			break
		}
		s.Workstream.Brief = strings.TrimSpace(s.Workstream.Brief + "\n\nSteer from the owner: " + ev.Text)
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
		s.Workstream.ReviewOnly = false
		if p := s.Workstream.Phase; p == "deliver" || p == "done" {
			s.Round.Kickbacks = 0
			s.Report = nil
		}
		if len(s.PendingOps) > 0 {
			fromPreview := false
			for _, q := range s.Questions {
				if q.Kind == "delivery-preview" {
					fromPreview = true
					break
				}
			}
			kept := make([]pendingOpRecord, 0, len(s.PendingOps))
			for _, op := range s.PendingOps {
				if op.Applied || op.Op == "close" || (fromPreview && op.Op == "update") {
					continue
				}
				kept = append(kept, op)
			}
			s.PendingOps = kept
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

func isDemoPreviewBrief(brief string) bool {
	return strings.Contains(strings.ToLower(brief), "delivery preview")
}

func demoPreviewQuestionText(ops []pendingOpRecord) string {
	if len(ops) == 1 {
		return "Delivery preview: confirm 1 pull request operation before applying."
	}
	return fmt.Sprintf("Delivery preview: confirm %d pull request operations before applying.", len(ops))
}

func seedDemoDeliveryPreview(s *demoState, ws string) {
	repo := deliveryRepo(s.Workstream.Repo)
	if repo == "" {
		repo = "vito/fab"
	}
	base := s.Workstream.Base
	if base == "" {
		base = "main"
	}
	externalOnly := strings.Contains(strings.ToLower(s.Workstream.Brief), "external-only")
	roundHex := fmt.Sprintf("%02d", max(1, s.Round.Build))
	extOld := "a1b2c3d4e5f60000000000000000000000000001"
	extNew := "d1e2f3a4b5c600000000000000000000000000" + roundHex
	prereqNew := "c1d2e3f4a5b600000000000000000000000000" + roundHex
	readyOld := "b1c2d3e4f5a60000000000000000000000000002"
	extNum := 15509
	readyNum := 15510
	hasNum := func(n int) bool {
		for _, p := range s.PRs {
			if fmt.Sprint(p["number"]) == fmt.Sprint(n) {
				return true
			}
		}
		return false
	}
	if !hasNum(extNum) {
		s.PRs = append(s.PRs, map[string]any{
			"id":                fmt.Sprintf("pr:%s#%d", repo, extNum),
			"repo":              repo,
			"headRepo":          "vito/fork-" + strings.Split(repo, "/")[len(strings.Split(repo, "/"))-1],
			"branch":            "fix-inline-receiver",
			"base":              base,
			"title":             "Fix inline module receiver",
			"body":              "Original external PR description.\n\nKeep the public API stable.",
			"number":            extNum,
			"url":               fmt.Sprintf("https://github.com/%s/pull/%d", repo, extNum),
			"state":             "OPEN",
			"draft":             false,
			"head":              extOld,
			"pinnedHead":        extOld,
			"ownership":         "external",
			"descriptionPolicy": "preserve",
			"createdBranch":     false,
			"assigned":          true,
		})
	}
	headRepo := "vito/fork-" + strings.Split(repo, "/")[len(strings.Split(repo, "/"))-1]
	if externalOnly {
		s.PendingOps = []pendingOpRecord{
			{
				Op:           "update",
				ID:           fmt.Sprintf("pr:%s#%d", repo, extNum),
				Branch:       "fix-inline-receiver",
				Repo:         repo,
				HeadRepo:     headRepo,
				Number:       &extNum,
				From:         "fab/" + ws + "/stage-1",
				FromHead:     extNew,
				ExpectedHead: extOld,
				Rebase:       true,
			},
		}
		s.Plan = &struct {
			Layers    []demoLayer `json:"layers"`
			ByBuilder bool        `json:"byBuilder"`
		}{[]demoLayer{{Layer: 1, Branch: "fix-inline-receiver", Title: "Fix inline module receiver", Head: extNew}}, true}
		return
	}
	if !hasNum(readyNum) {
		s.PRs = append(s.PRs, map[string]any{
			"id":                fmt.Sprintf("pr:%s#%d", repo, readyNum),
			"repo":              repo,
			"headRepo":          repo,
			"branch":            "fab/" + ws + "/legacy-cleanup",
			"base":              base,
			"title":             "Legacy cleanup PR",
			"body":              "Previous cleanup attempt.",
			"number":            readyNum,
			"url":               fmt.Sprintf("https://github.com/%s/pull/%d", repo, readyNum),
			"state":             "OPEN",
			"draft":             false,
			"head":              readyOld,
			"pinnedHead":        readyOld,
			"ownership":         "owned",
			"descriptionPolicy": "managed",
			"createdBranch":     true,
		})
	}
	prereqBranch := "fab/" + ws + "/1-prereq"
	prereqTitle := "core: extract shared helper"
	prereqBody := "Extracted helper prerequisite.\n\n- Adds unit tests\n- Keeps existing callers unchanged"
	newExtBase := prereqBranch
	newExtTitle := "Fix inline module receiver on shared helper"
	newExtBody := "Updated external PR description.\n\nRebased onto extracted helper and verified edge cases."
	s.PendingOps = []pendingOpRecord{
		{
			Op:       "open",
			ID:       "new:" + prereqBranch,
			Branch:   prereqBranch,
			Repo:     repo,
			HeadRepo: repo,
			Base:     &base,
			Title:    &prereqTitle,
			Body:     &prereqBody,
			FromHead: prereqNew,
			Pushed:   true,
			Cleaned:  true,
		},
		{
			Op:           "update",
			ID:           fmt.Sprintf("pr:%s#%d", repo, extNum),
			Branch:       "fix-inline-receiver",
			Repo:         repo,
			HeadRepo:     headRepo,
			Number:       &extNum,
			From:         "fab/" + ws + "/stage-1",
			FromHead:     extNew,
			ExpectedHead: extOld,
			Rebase:       true,
			Base:         &newExtBase,
			Title:        &newExtTitle,
			Body:         &newExtBody,
		},
		{
			Op:       "close",
			ID:       fmt.Sprintf("pr:%s#%d", repo, readyNum),
			Branch:   "fab/" + ws + "/legacy-cleanup",
			Repo:     repo,
			HeadRepo: repo,
			Number:   &readyNum,
			Reason:   "Superseded by the extracted helper PR.",
			Pushed:   true,
			Cleaned:  true,
		},
	}
	s.Plan = &struct {
		Layers    []demoLayer `json:"layers"`
		ByBuilder bool        `json:"byBuilder"`
	}{
		Layers: []demoLayer{
			{Layer: 1, Branch: prereqBranch, Title: prereqTitle, Body: prereqBody, Head: prereqNew},
			{Layer: 2, Branch: "fix-inline-receiver", Title: newExtTitle, Body: newExtBody, Head: extNew},
		},
		ByBuilder: true,
	}
}

func applyDemoPendingOps(s *demoState, ws string, note func(string)) {
	repo := deliveryRepo(s.Workstream.Repo)
	for _, op := range s.PendingOps {
		switch op.Op {
		case "open":
			n := 1000 + 10*len(ws) + countNumbered(s.PRs) + 1
			base := s.Workstream.Base
			if op.Base != nil && *op.Base != "" {
				base = *op.Base
			}
			title := ""
			if op.Title != nil {
				title = *op.Title
			}
			body := ""
			if op.Body != nil {
				body = *op.Body
			}
			s.PRs = append(s.PRs, map[string]any{
				"id":                fmt.Sprintf("pr:%s#%d", repo, n),
				"repo":              repo,
				"headRepo":          repo,
				"branch":            op.Branch,
				"base":              base,
				"title":             title,
				"body":              body,
				"number":            n,
				"url":               fmt.Sprintf("https://github.com/%s/pull/%d", repo, n),
				"state":             "OPEN",
				"draft":             true,
				"head":              op.FromHead,
				"pinnedHead":        op.FromHead,
				"ownership":         "owned",
				"descriptionPolicy": "managed",
				"createdBranch":     true,
				"openedAt":          time.Now().UTC().Format(time.RFC3339Nano),
			})
			note(fmt.Sprintf("draft pull request #%d is open: waiting on you to mark it ready and merge", n))
		case "update":
			for _, p := range s.PRs {
				if op.Number != nil && fmt.Sprint(p["number"]) == fmt.Sprint(*op.Number) {
					if op.FromHead != "" {
						p["head"], p["pinnedHead"] = op.FromHead, op.FromHead
					}
					if op.Base != nil && *op.Base != "" {
						p["base"] = *op.Base
					}
					if op.Title != nil {
						p["title"] = *op.Title
					}
					if op.Body != nil {
						p["body"] = *op.Body
					}
					note(fmt.Sprintf("updated #%d", *op.Number))
				}
			}
		case "close":
			for _, p := range s.PRs {
				if op.Number != nil && fmt.Sprint(p["number"]) == fmt.Sprint(*op.Number) {
					p["state"], p["retired"] = "CLOSED", true
					note(fmt.Sprintf("closed #%d (%s)", *op.Number, op.Branch))
				}
			}
		}
	}
	s.PendingOps = nil
}

func demoExternalOnly(prs []map[string]any) bool {
	hasExt := false
	for _, p := range prs {
		if retired, _ := p["retired"].(bool); retired {
			continue
		}
		if fmt.Sprint(p["ownership"]) == "external" {
			hasExt = true
		} else {
			return false
		}
	}
	return hasExt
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
		if s.Plan != nil && len(s.Gates) > 0 && s.Gates[0].Stack {
			for _, l := range s.Plan.Layers {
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
<table><tr><th>Branch</th><th>Draft</th><th>Title</th></tr>
%[3]s</table>
<p>For a sample report, start another demo with the brief <code>report: structured-findings</code> or <code>report: page-width</code>.</p>
</body></html>
`, e(s.Workstream.Title), e(s.Workstream.ID), strings.Join(prs, "\n"))
}
