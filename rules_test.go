package fab

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if got, ok := (ruleVars{WS: "a*b", Repo: "o/r"}).expand(`fab/{ws}/\{ws}/{repo}`); !ok || got != `fab/a\*b/\{ws}/o/r` {
		t.Errorf("expand: %q, %v", got, ok)
	}
	if _, ok := (ruleVars{WS: "w"}).expand(`{repo}`); ok {
		t.Error("{repo} of a workstream with no repo expanded")
	}
	for in, want := range map[string]string{"vito/fab": "vito/fab", "github.com/vito/fab": "vito/fab", "https://github.com/vito/fab.git": "vito/fab"} {
		if got := repoName(in); got != want {
			t.Errorf("repoName(%q) = %q", in, got)
		}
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
		{"its branch, .git", "ws1", approvalBy("git-push", "https://github.com/vito/fab.git @ refs/heads/fab/ws1/x", "committer", "", "", false), true},
		{"its branch, ssh", "ws1", approvalBy("git-push", "git@github.com:vito/fab.git @ refs/heads/fab/ws1/x", "committer", "", "", false), true},
		{"its branch on another remote", "ws1", approvalBy("git-push", "https://github.com/attacker/exfil @ refs/heads/fab/ws1/x", "committer", "", "", false), false},
		{"its branch on a remote named like a prefix", "ws1", approvalBy("git-push", "https://github.com/vito/fabulous @ refs/heads/fab/ws1/x", "committer", "", "", false), false},
		{"another workstream's branch", "ws2", approvalBy("git-push", branch, "committer", "", "", false), false},
		{"a workstream named like a prefix", "ws", approvalBy("git-push", branch, "committer", "", "", false), false},
		{"main", "ws1", approvalBy("git-push", "https://github.com/vito/fab @ refs/heads/main", "committer", "", "", false), false},
		{"another module", "ws1", approvalBy("git-push", branch, "evil", "", "", false), false},
		{"no module", "ws1", approvalBy("git-push", branch, "", "", "", false), false},
		{"a force-push", "ws1", approvalBy("git-force-push", branch, "committer", "", "", true), false},
		{"a boolean", "ws1", boolPrompt("push?"), false},
	} {
		a, ok := rule.Match(ruleVars{WS: c.ws, Repo: "vito/fab"}, c.p)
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
			if a, ok := r.Match(ruleVars{WS: ws}, p); ok {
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

	// By default, scoped to the module's source (any version of it), as
	// the engine scopes its own forever grants.
	preview, err := r.AlwaysAllow(ctx, ws, id, "", false)
	if err != nil {
		t.Fatal(err)
	}
	rule, block := preview.Rule, preview.TOML
	if preview.Scope != "source" || preview.Saved || rule.Kind != "git-push" || len(rule.Subject) != 1 || rule.Subject[0] != subject ||
		rule.Module != "committer" || rule.ModuleRef != "github.com/vito/agents/committer@*" || rule.Function != "" || rule.Answer != "session" {
		t.Errorf("preview: %+v", preview)
	}
	for _, want := range []string{"[[prompts.rules]]", `kind = "git-push"`, `subject = "` + subject + `"`, `module = "committer"`,
		`moduleRef = "github.com/vito/agents/committer@*"`, `answer = "session"`, "# Added by fab"} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	if data, _ := os.ReadFile(path); string(data) != original {
		t.Errorf("a preview wrote fab.toml:\n%s", data)
	}
	evil := approvalBy("git-push", subject, "committer", "github.com/evil/committer@1", "Committer.push", false)
	if _, ok := rule.Match(ruleVars{WS: ws}, evil); ok {
		t.Error("the rule allows a module of the same name from another source")
	}
	for scope, want := range map[string]string{
		"function":  `function = "Committer.push"`,
		"moduleRef": `moduleRef = "github.com/vito/agents/committer@3f9c2e1"`,
		"name":      `module = "committer"`,
	} {
		out, err := r.AlwaysAllow(ctx, ws, id, scope, false)
		if err != nil || !strings.Contains(out.TOML, want) {
			t.Errorf("%s scope: %+v, %v", scope, out, err)
		}
		if scope == "name" && strings.Contains(out.TOML, "moduleRef") {
			t.Errorf("name scope: %s", out.TOML)
		}
	}
	if _, err := r.AlwaysAllow(ctx, ws, id, "everything", false); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("a bad scope: %v", err)
	}

	saved, err := r.AlwaysAllow(ctx, ws, id, "", true)
	if err != nil || !saved.Saved {
		t.Fatal(saved, err)
	}
	rec := saved.Prompt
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
	if _, err := r.AlwaysAllow(ctx, ws, force, "", false); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("a force-push: %v", err)
	}
	anon := e.ask(ws, approvalBy("git-push", "r @ refs/heads/y", "", "", "", false))
	waitRecorded(t, st, ws, anon)
	if _, err := r.AlwaysAllow(ctx, ws, anon, "", false); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("no module: %v", err)
	}

	// The same rule is known as such (so a second save of it, from a card
	// the rule hadn't answered yet, writes nothing); another one is
	// appended below the first.
	if rules, _ := r.Rules.Rules(); !hasRule(rules, rule) {
		t.Errorf("hasRule: %+v not in %+v", rule, rules)
	}
	before, _ := os.ReadFile(path)
	other := e.ask(ws, approvalBy("git-push", "r @ refs/heads/z", "committer", "github.com/vito/agents/committer@3f9c2e1", "", false))
	waitRecorded(t, st, ws, other)
	if out, err := r.AlwaysAllow(ctx, ws, other, "", true); err != nil || !out.Saved {
		t.Fatal(out, err)
	}
	after, _ := os.ReadFile(path)
	if strings.Count(string(after), "[[prompts.rules]]") != 2 || !strings.HasPrefix(string(after), string(before)) {
		t.Errorf("fab.toml:\n%s", after)
	}
}

// The rules watcher can answer by the rule "Always allow this" writes as soon
// as it is in fab.toml. By then your answer must have the prompt, or it
// fails: "it is being answered".
func TestAlwaysAllowTakesThePromptFirst(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	path := filepath.Join(t.TempDir(), "fab.toml")
	r, ctx, _, ws := startPromptRunner(t, e, st, "race", func(r *Runner) { r.Rules = &PromptRules{Path: path} })
	for i := range 20 {
		subject := fmt.Sprintf("r @ refs/tags/v%d.0", i)
		id := e.ask(ws, pushApproval(subject, ""))
		waitRecorded(t, st, ws, id)
		written := make(chan bool)
		go func() {
			for ctx.Err() == nil {
				if data, _ := os.ReadFile(path); strings.Contains(string(data), subject) {
					break
				}
			}
			r.prompts.mu.Lock()
			taken := r.prompts.answering[promptKey(ws, id)] != nil
			r.prompts.mu.Unlock()
			p, err := st.PromptByID(ctx, ws, id)
			written <- taken || err == nil && !p.Pending()
		}()
		out, err := r.AlwaysAllow(ctx, ws, id, "", true)
		if err != nil || out.Prompt.AnsweredBy != "you" {
			t.Fatalf("prompt %d: %v, %+v", i, err, out.Prompt)
		}
		if !<-written {
			t.Fatalf("prompt %d: its rule was written while anyone could answer it", i)
		}
	}
}

// A rule written by hand answers the prompts already waiting, as well as
// those to come.
func TestHandWrittenRuleAnswersWaiting(t *testing.T) {
	e := promptEngine(t)
	st := openTestStore(t)
	path := filepath.Join(t.TempDir(), "fab.toml")
	r, _, _, ws := startPromptRunner(t, e, st, "by hand", func(r *Runner) { r.Rules = &PromptRules{Path: path} })
	id := e.ask(ws, pushApproval("r @ refs/heads/main", ""))
	waitRecorded(t, st, ws, id)
	time.Sleep(100 * time.Millisecond)
	if !recordOf(t, st, ws, id).Pending() {
		t.Fatal("answered with no rules")
	}
	os.WriteFile(path, []byte("[[prompts.rules]]\nname = \"by hand\"\nkind = \"git-push\"\nmodule = \"committer\"\nanswer = \"once\"\n"), 0o644)
	if rec := waitResolved(t, st, ws, id, "answered"); rec.Why != "rule by hand" || rec.Answer != "once" {
		t.Errorf("%+v", rec)
	}
	_ = r
}

// A fab.toml linked from elsewhere stays a link, and its target gets the
// rule.
func TestAppendFollowsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "fab.toml")
	os.MkdirAll(filepath.Dir(target), 0o755)
	os.WriteFile(target, []byte("# mine\n"), 0o644)
	link := filepath.Join(dir, "fab.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	pr := &PromptRules{Path: link}
	rule := PromptRule{Name: "x", Type: "approval", Kind: "git-push", Module: "committer", Answer: "session"}
	if err := pr.Append(rule, "test"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("no longer a link: %v, %v", fi, err)
	}
	data, _ := os.ReadFile(target)
	if !strings.HasPrefix(string(data), "# mine\n") || !strings.Contains(string(data), `name = "x"`) {
		t.Errorf("target:\n%s", data)
	}
	if rules, err := pr.Rules(); err != nil || len(rules) != 1 {
		t.Errorf("rules: %v, %v", rules, err)
	}
}
