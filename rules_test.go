package fab

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGlobMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, s string
		want       bool
	}{
		{"git-push", "git-push", true},
		{"git-push", "git-push-remote", false},
		{"git-*", "git-push-remote", true},
		{"* @ refs/heads/fab/ws1/*", "https://github.com/vito/fab @ refs/heads/fab/ws1/1-x", true},
		{"* @ refs/heads/fab/ws1/*", "https://github.com/vito/fab @ refs/heads/fab/ws10/1-x", false},
		{"* @ refs/heads/fab/ws1/*", "https://github.com/vito/fab @ refs/heads/main", false},
		{"a?c", "abc", true},
		{"a?c", "ac", false},
		{`a\*c`, "a*c", true},
		{`a\*c`, "abc", false},
		{`\{ws}`, "{ws}", true},
		{"*", "", true},
		{"", "", true},
		{"", "x", false},
		{"*x*y", "axbxcy", true},
	} {
		if got := globMatch(c.pattern, c.s); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v", c.pattern, c.s, got)
		}
	}
	for _, s := range []string{`git@x:a/b @ refs/heads/f*o?{ws}\`, "plain"} {
		if !globMatch(globEscape(s), s) || globMatch(globEscape(s), s+"x") {
			t.Errorf("globEscape(%q) = %q", s, globEscape(s))
		}
	}
	if got := withWS(`fab/{ws}/\{ws}`, "a*b"); got != `fab/a\*b/\{ws}` {
		t.Errorf("withWS: %q", got)
	}
}

func approvalBy(kind, subject, module, ref, fn string, danger bool) Prompt {
	p := pushApproval(subject, "")
	p.Kind = kind
	p.Approval.Danger = danger
	p.Requester = &PromptRequester{AgentHandle: "B1", Module: module, ModuleRef: ref, Function: fn}
	return p
}

// The default rule allows fab's own branches of the workstream, pushed by
// committer, for the session; nothing else.
func TestDefaultRule(t *testing.T) {
	rules, err := ParsePromptRules([]byte(DefaultFabTOML))
	if err != nil || len(rules) != 1 {
		t.Fatalf("default rules: %v, %v", rules, err)
	}
	rule := rules[0]
	const branch = "https://github.com/vito/fab @ refs/heads/fab/ws1/1-change"
	for _, c := range []struct {
		what string
		ws   string
		p    Prompt
		want bool
	}{
		{"its branch", "ws1", approvalBy("git-push", branch, "committer", "", "Committer.push", false), true},
		{"another workstream's branch", "ws2", approvalBy("git-push", branch, "committer", "", "", false), false},
		{"a workstream named like a prefix", "ws", approvalBy("git-push", branch, "committer", "", "", false), false},
		{"main", "ws1", approvalBy("git-push", "https://github.com/vito/fab @ refs/heads/main", "committer", "", "", false), false},
		{"another module", "ws1", approvalBy("git-push", branch, "evil", "", "", false), false},
		{"no module", "ws1", approvalBy("git-push", branch, "", "", "", false), false},
		{"a force-push", "ws1", approvalBy("git-force-push", branch, "committer", "", "", true), false},
		{"a boolean", "ws1", boolPrompt("push?"), false},
	} {
		a, ok := rule.Match(c.ws, c.p)
		if ok != c.want {
			t.Errorf("%s: matched %v", c.what, ok)
		}
		if ok && (a.Approval == nil || *a.Approval != "session") {
			t.Errorf("%s: answered %+v", c.what, a)
		}
	}
}

func TestRuleScoping(t *testing.T) {
	rules, err := ParsePromptRules([]byte(`
[[prompts.rules]]
name = "pinned"
kind = "git-read"
moduleRef = "github.com/vito/agents/committer@*"
function = "Committer.*"
answer = "once"

[[prompts.rules]]
name = "any kind"
kind = "git-*"
answer = "deny"

[[prompts.rules]]
name = "force, named"
kind = "git-force-push"
subject = "* @ refs/heads/fab/{ws}/*"
answer = "once"

[[prompts.rules]]
name = "yes to the suite"
type = "boolean"
kind = "prompt"
function = "Gate.*"
answer = true
`))
	if err != nil {
		t.Fatal(err)
	}
	first := func(ws string, p Prompt) (string, PromptAnswer) {
		for _, r := range rules {
			if a, ok := r.Match(ws, p); ok {
				return r.Name, a
			}
		}
		return "", PromptAnswer{}
	}
	pinned := approvalBy("git-read", "x", "committer", "github.com/vito/agents/committer@3f9c2e1", "Committer.fetch", false)
	if name, a := first("w", pinned); name != "pinned" || *a.Approval != "once" {
		t.Errorf("pinned: %s %+v", name, a)
	}
	other := approvalBy("git-read", "x", "committer", "github.com/evil/committer@1", "Committer.fetch", false)
	if name, _ := first("w", other); name != "any kind" {
		t.Errorf("another moduleRef: %s", name)
	}
	force := approvalBy("git-force-push", "r @ refs/heads/fab/w/1", "committer", "", "", true)
	if name, _ := first("w", force); name != "force, named" {
		t.Errorf("a force-push: %s (a glob kind must not match it)", name)
	}
	if name, _ := first("v", force); name != "" {
		t.Errorf("a force-push of another workstream: %s", name)
	}
	gate := boolPrompt("Run the suite?")
	gate.Requester.Function = "Gate.run"
	if name, a := first("w", gate); name != "yes to the suite" || !*a.Boolean {
		t.Errorf("boolean: %s %+v", name, a)
	}
	if name, _ := first("w", boolPrompt("Anything else?")); name != "" {
		t.Errorf("a boolean no rule names: %s", name)
	}
}

func TestRulesRefused(t *testing.T) {
	for _, bad := range []string{
		"[[prompts.rules]]\ntype = \"string\"\nkind = \"prompt\"\nanswer = \"x\"",
		"[[prompts.rules]]\ntype = \"choice\"\nkind = \"prompt\"\nanswer = \"a\"",
		"[[prompts.rules]]\ntype = \"secret\"\nkind = \"secret\"\nanswer = \"x\"",
		"[[prompts.rules]]\nkind = \"git-push\"\nanswer = \"forever\"",
		"[[prompts.rules]]\nkind = \"git-push\"\nanswer = true",
		"[[prompts.rules]]\nanswer = \"session\"",
		"[[prompts.rules]]\ntype = \"boolean\"\nkind = \"prompt\"\nsubject = \"x\"\nanswer = true",
		"[[prompts.rules]]\nkind = \"git-push\"\nmodul = \"committer\"\nanswer = \"session\"",
		"[[prompts.rules]\n",
	} {
		if _, err := ParsePromptRules([]byte(bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

// Rules never answer a string, secret or choice prompt, whatever they say;
// a boolean only when one names it; and a broken fab.toml answers nothing.
func TestAutoAnswerRules(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	path := filepath.Join(t.TempDir(), "fab.toml")
	os.WriteFile(path, []byte(`[[prompts.rules]]
name = "yes"
type = "boolean"
kind = "*"
answer = true
`), 0o644)
	r, ctx, _, ws := startPromptRunner(t, e, st, "rules", func(r *Runner) { r.Rules = &PromptRules{Path: path} })

	for _, p := range []Prompt{
		{Type: "string", Kind: "prompt", Message: "?", String: &PromptString{}},
		{Type: "secret", Kind: "prompt", Message: "?", Secret: &PromptSecret{}},
		{Type: "choice", Kind: "prompt", Message: "?", Choice: &PromptChoice{Choices: []PromptChoiceOption{{ID: "a"}}}},
	} {
		if _, _, ok := r.autoAnswer(ctx, ws, p); ok {
			t.Errorf("auto-answered a %s prompt", p.Type)
		}
	}
	yes := e.ask(ws, boolPrompt("Go?"))
	rec := waitResolved(t, st, ws, yes, "answered")
	if rec.AnsweredBy != "fab" || rec.Why != "rule yes" || rec.Answer != "yes" {
		t.Errorf("boolean: %+v", rec)
	}
	str := e.ask(ws, Prompt{Type: "string", Kind: "prompt", Message: "Name?", String: &PromptString{}})
	waitRecorded(t, st, ws, str)
	push := e.ask(ws, pushApproval("r @ refs/heads/main", ""))
	waitRecorded(t, st, ws, push)

	// Broken: no rules, said so.
	os.WriteFile(path, []byte("[[prompts.rules]\n"), 0o644)
	if rules, err := r.Rules.Rules(); err == nil || len(rules) != 0 {
		t.Errorf("broken fab.toml: %v, %v", rules, err)
	}
	again := e.ask(ws, boolPrompt("Go again?"))
	waitRecorded(t, st, ws, again)
	if _, _, ok := r.autoAnswer(ctx, ws, recordOf(t, st, ws, again).Prompt); ok {
		t.Error("a broken fab.toml answered")
	}
	for _, id := range []string{str, push, again} {
		if !recordOf(t, st, ws, id).Pending() {
			t.Errorf("%s answered", id)
		}
	}
}

// "Always allow this": the rule is shown first, then appended to fab.toml
// below what was there (comments and all), the prompt is answered for the
// session, and the next prompt like it is answered by the rule.
func TestAlwaysAllowWritesRule(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	path := filepath.Join(t.TempDir(), "fab.toml")
	original := "# my settings\n\n[prompts]\n# keep this comment\n"
	os.WriteFile(path, []byte(original), 0o600)
	r, ctx, _, ws := startPromptRunner(t, e, st, "always", func(r *Runner) { r.Rules = &PromptRules{Path: path} })
	const subject = "https://github.com/vito/fab @ refs/heads/main"

	p := pushApproval(subject, "")
	p.Requester.Function = "Committer.push"
	p.Requester.ModuleRef = "github.com/vito/agents/committer@3f9c2e1"
	id := e.ask(ws, p)
	waitRecorded(t, st, ws, id)

	rule, block, _, err := r.AlwaysAllow(ctx, ws, id, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if rule.Kind != "git-push" || rule.Subject != subject || rule.Module != "committer" || rule.Function != "" || rule.Answer != "session" {
		t.Errorf("rule: %+v", rule)
	}
	for _, want := range []string{"[[prompts.rules]]", `kind = "git-push"`, `subject = "` + subject + `"`, `module = "committer"`, `answer = "session"`, "# Added by fab"} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	if data, _ := os.ReadFile(path); string(data) != original {
		t.Errorf("a preview wrote fab.toml:\n%s", data)
	}
	if narrower, block, _, err := r.AlwaysAllow(ctx, ws, id, "function", false); err != nil || narrower.Function != "Committer.push" || !strings.Contains(block, `function = "Committer.push"`) {
		t.Errorf("function scope: %+v, %v", narrower, err)
	}
	if _, _, _, err := r.AlwaysAllow(ctx, ws, id, "everything", false); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("a bad scope: %v", err)
	}

	_, _, rec, err := r.AlwaysAllow(ctx, ws, id, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Resolution != "answered" || rec.Answer != "session" || rec.AnsweredBy != "you" || !strings.Contains(rec.Why, "wrote rule") {
		t.Errorf("answered: %+v", rec)
	}
	if a, _ := e.answerOf(ws, id); a.Approval == nil || *a.Approval != "session" {
		t.Errorf("engine got %+v", a)
	}
	data, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(data), original) || !strings.HasSuffix(string(data), block[strings.Index(block, "[[prompts.rules]]"):]) {
		t.Errorf("fab.toml:\n%s", data)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if rules, err := r.Rules.Rules(); err != nil || len(rules) != 1 {
		t.Fatalf("rules: %v, %v", rules, err)
	}

	next := e.ask(ws, p)
	if rec := waitResolved(t, st, ws, next, "answered"); rec.AnsweredBy != "fab" || rec.Why != "rule "+rule.Name {
		t.Errorf("next: %+v", rec)
	}
	feed, _ := st.Feed(ctx, ws, 0, 1000)
	found := false
	for _, f := range feed {
		if f.Type == "prompt.removed" && strings.Contains(string(f.Data), `"why":"rule `+rule.Name) {
			found = true
		}
	}
	if !found {
		t.Error("the event log doesn't say which rule answered")
	}

	// Never for what can't be: a force-push, or a request without a module.
	force := e.ask(ws, approvalBy("git-force-push", "r @ refs/heads/x", "committer", "", "", true))
	waitRecorded(t, st, ws, force)
	if _, _, _, err := r.AlwaysAllow(ctx, ws, force, "", false); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("a force-push: %v", err)
	}
	anon := e.ask(ws, approvalBy("git-push", "r @ refs/heads/y", "", "", "", false))
	waitRecorded(t, st, ws, anon)
	if _, _, _, err := r.AlwaysAllow(ctx, ws, anon, "", false); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("no module: %v", err)
	}
}
