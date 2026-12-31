package fab

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

// Auto-answer rules: fab.toml's [[prompts.rules]] answer prompts queued in
// workstream sessions without asking the owner. autoAnswer checks fab's
// forever grants first, then the rules in order; the first that matches
// answers. Rules answer approvals and, when a rule names them, yes/no
// prompts; never a string, secret or choice prompt: those are agents'
// questions, and always become cards.

// PromptRule is one [[prompts.rules]].
type PromptRule struct {
	// Name is what the event log calls it: "auto-answered by rule <name>".
	// Default: "#<n>", its place in the file.
	Name string `toml:"name" json:"name"`
	// Type is the prompt's type: "approval" (default) or "boolean".
	Type string `toml:"type" json:"type"`
	// Kind matches the prompt's kind (a glob), e.g. "git-push". Required.
	// A glob never matches a destructive prompt (a force-push): only a kind
	// named exactly does.
	Kind string `toml:"kind" json:"kind"`
	// Subject matches an approval's subject: a glob, or a list of them any
	// of which may match; {ws} is the workstream and {repo} its repo
	// ("owner/name"), e.g. "https://github.com/{repo} @
	// refs/heads/fab/{ws}/*". Empty: any.
	Subject Patterns `toml:"subject" json:"subject,omitempty"`
	// Module, ModuleRef and Function match the requester's (globs, with
	// {ws} and {repo}). Empty: any, including none.
	Module    string `toml:"module" json:"module,omitempty"`
	ModuleRef string `toml:"moduleRef" json:"moduleRef,omitempty"`
	Function  string `toml:"function" json:"function,omitempty"`
	// Answer is "session", "once" or "deny" for an approval; true or false
	// for a boolean.
	Answer any `toml:"answer" json:"answer"`
}

// fabConfig is fab.toml.
type fabConfig struct {
	Prompts struct {
		Rules []PromptRule `toml:"rules"`
	} `toml:"prompts"`
	Environments stageEnvironments `toml:"environments"`
	CloudEngine  cloudEngineConfig `toml:"cloud_engine"`
}

// Overrides only: the factory chooses the default for each stage.
type stageEnvironments struct {
	Build  string `toml:"build" json:"build,omitempty"`
	Gate   string `toml:"gate" json:"gate,omitempty"`
	Report string `toml:"report" json:"report,omitempty"`
}

// Patterns is one glob or a list of them, any of which matches; in TOML
// and JSON, a string or a list of strings.
type Patterns []string

func (ps *Patterns) set(v any) error {
	switch v := v.(type) {
	case string:
		*ps = Patterns{v}
	case []any:
		out := Patterns{}
		for _, e := range v {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("want a string or a list of strings, not a list with %#v", e)
			}
			out = append(out, s)
		}
		*ps = out
	case nil:
		*ps = nil
	default:
		return fmt.Errorf("want a string or a list of strings, not %#v", v)
	}
	return nil
}

func (ps *Patterns) UnmarshalTOML(v any) error { return ps.set(v) }

func (ps *Patterns) UnmarshalJSON(data []byte) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	return ps.set(v)
}

func (ps Patterns) MarshalJSON() ([]byte, error) {
	if len(ps) == 1 {
		return json.Marshal(ps[0])
	}
	return json.Marshal([]string(ps))
}

// ruleVars are what a rule's {placeholders} stand for, for one prompt.
type ruleVars struct {
	WS   string // {ws}: the workstream
	Repo string // {repo}: its repo, "owner/name"
}

// repoName is a workstream's repo as {repo}: "owner/name".
func repoName(repo string) string {
	for _, p := range []string{"https://", "http://", "github.com/"} {
		repo = strings.TrimPrefix(repo, p)
	}
	return strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
}

// globMeta are the characters a glob gives meaning: * (any run, / too), ?
// (one character), \ (escapes the next), and { (of {ws} and {repo}).
const globMeta = `*?\{`

// globMatch reports whether s matches pattern.
func globMatch(pattern, s string) bool {
	p, n := []rune(pattern), []rune(s)
	pi, ni := 0, 0
	star, mark := -1, 0
	for ni < len(n) {
		switch {
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, ni
			pi++
		case pi < len(p) && p[pi] == '?':
			pi++
			ni++
		case pi+1 < len(p) && p[pi] == '\\' && p[pi+1] == n[ni]:
			pi += 2
			ni++
		case pi < len(p) && p[pi] != '\\' && p[pi] == n[ni]:
			pi++
			ni++
		case star >= 0:
			pi = star + 1
			mark++
			ni = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// globEscape is a glob matching s exactly.
func globEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(globMeta, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// hasGlob reports whether pattern has an unescaped * or ?.
func hasGlob(pattern string) bool {
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
		case '*', '?':
			return true
		}
	}
	return false
}

// expand substitutes v's values for pattern's unescaped {ws} and {repo};
// ok is false if one it uses has none (so the pattern matches nothing).
func (v ruleVars) expand(pattern string) (string, bool) {
	var b strings.Builder
	ok := true
	for i := 0; i < len(pattern); i++ {
		switch {
		case pattern[i] == '\\' && i+1 < len(pattern):
			b.WriteString(pattern[i : i+2])
			i++
		case strings.HasPrefix(pattern[i:], "{ws}"):
			b.WriteString(globEscape(v.WS))
			ok = ok && v.WS != ""
			i += len("{ws}") - 1
		case strings.HasPrefix(pattern[i:], "{repo}"):
			b.WriteString(globEscape(v.Repo))
			ok = ok && v.Repo != ""
			i += len("{repo}") - 1
		default:
			b.WriteByte(pattern[i])
		}
	}
	return b.String(), ok
}

// match reports whether s matches pattern, with v's placeholders.
func (v ruleVars) match(pattern, s string) bool {
	p, ok := v.expand(pattern)
	return ok && globMatch(p, s)
}

// check validates r, the n-th rule, filling in defaults.
func (r *PromptRule) check(n int) error {
	if r.Name == "" {
		r.Name = fmt.Sprintf("#%d", n)
	}
	if r.Type == "" {
		r.Type = "approval"
	}
	where := fmt.Sprintf("[[prompts.rules]] %s", r.Name)
	switch r.Type {
	case "approval":
		a, ok := r.Answer.(string)
		if !ok || !slices.Contains([]string{"session", "once", "deny"}, a) {
			return fmt.Errorf("%s: an approval's answer is \"session\", \"once\" or \"deny\", not %#v", where, r.Answer)
		}
	case "boolean":
		if _, ok := r.Answer.(bool); !ok {
			return fmt.Errorf("%s: a boolean's answer is true or false, not %#v", where, r.Answer)
		}
		if len(r.Subject) > 0 {
			return fmt.Errorf("%s: subject is for approvals", where)
		}
	case "string", "secret", "choice":
		return fmt.Errorf("%s: fab never answers a %s prompt itself: it is a question for you", where, r.Type)
	default:
		return fmt.Errorf("%s: type is \"approval\" or \"boolean\", not %q", where, r.Type)
	}
	if r.Kind == "" {
		return fmt.Errorf("%s: kind is required (e.g. \"git-push\")", where)
	}
	return nil
}

// Match reports whether r answers p, a prompt of the workstream v names,
// and with what. It never matches a string, secret or choice prompt.
func (r PromptRule) Match(v ruleVars, p Prompt) (PromptAnswer, bool) {
	if p.Type != r.Type || !globMatch(r.Kind, p.Kind) {
		return PromptAnswer{}, false
	}
	var req PromptRequester
	if p.Requester != nil {
		req = *p.Requester
	}
	for _, f := range []struct{ pattern, value string }{
		{r.Module, req.Module}, {r.ModuleRef, req.ModuleRef}, {r.Function, req.Function},
	} {
		if f.pattern != "" && !v.match(f.pattern, f.value) {
			return PromptAnswer{}, false
		}
	}
	switch p.Type {
	case "approval":
		if p.Approval == nil {
			return PromptAnswer{}, false
		}
		if p.Approval.Danger && hasGlob(r.Kind) {
			return PromptAnswer{}, false
		}
		if len(r.Subject) > 0 && !slices.ContainsFunc(r.Subject, func(s string) bool { return v.match(s, p.Approval.Subject) }) {
			return PromptAnswer{}, false
		}
		a, _ := r.Answer.(string)
		if !slices.Contains(p.Approval.Decisions, a) {
			return PromptAnswer{}, false
		}
		return PromptAnswer{Approval: &a}, true
	case "boolean":
		b, _ := r.Answer.(bool)
		return PromptAnswer{Boolean: &b}, true
	}
	return PromptAnswer{}, false
}

// ParsePromptRules reads fab.toml's rules, validated.
func ParsePromptRules(data []byte) ([]PromptRule, error) {
	cfg, err := parseFabConfig(data)
	return cfg.Prompts.Rules, err
}

func parseFabConfig(data []byte) (fabConfig, error) {
	var cfg fabConfig
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return fabConfig{}, err
	}
	for _, k := range md.Undecoded() {
		if len(k) > 0 && slices.Contains([]string{"prompts", "environments", "cloud_engine"}, k[0]) {
			return fabConfig{}, fmt.Errorf("unknown setting %s", k)
		}
	}
	if err := cfg.CloudEngine.check(); err != nil {
		return fabConfig{}, err
	}
	rules := cfg.Prompts.Rules
	for i := range rules {
		if err := rules[i].check(i + 1); err != nil {
			return fabConfig{}, err
		}
	}
	return cfg, nil
}

// DefaultFabTOML is the fab.toml fab writes when there is none.
const DefaultFabTOML = `# fab's settings. fab reads this file again whenever it changes, and
# writes it afresh (with the rule below) whenever it is missing: to have no
# rules, empty it rather than delete it.

# [cloud] is where fab's UI links to Dagger Cloud traces. Both default to
# what the dagger CLI uses: org to $DAGGER_CLOUD_TOKEN's or that of
# "dagger login" (~/.config/dagger/org), else the org the engine names; url to
# $DAGGER_CLOUD_EXTERNAL_URL, else https://dagger.cloud.
#
# [cloud]
# org = "my-org"
# url = "https://dagger.cloud"

# [cloud_engine] lets you start a workstream on a Dagger Cloud engine. Pin a
# release, or a full dagger/dagger main commit with a published CLI and engine.
#
# [cloud_engine]
# version = "v1.0.1"
# cli = "/opt/dagger-1.0.1/dagger" # default "dagger", which downloads the pin

# Which dagger.toml environment new agents use in the target repository.
# If the repository doesn't define one, they use its default modules.
[environments]
build = "dev"
gate = "review"
report = "report"

# [[prompts.rules]] answer prompts the engine queues in workstream sessions
# (approvals such as an agent's git push, and yes/no questions) without
# asking you. fab checks the grants you made with "Allow forever" first,
# then these rules, in order: the first that matches answers, and the event
# log says "auto-answered by rule <name>". fab never answers a string,
# secret or choice prompt itself: those are agents' questions, for you.
# "Always allow this" on an approval card appends a rule here.
#
#   name      what the event log calls the rule
#   type      "approval" (the default) or "boolean"
#   kind      the prompt's kind, e.g. "git-push", "git-force-push",
#             "git-push-remote", "git-read", "secret", "git-identity"
#   subject   an approval's subject, or a list of them any of which may
#             match, e.g. "<remote> @ refs/heads/<branch>" for git-push
#   module    the requesting module's name; also moduleRef (its source,
#             "<source>@<pin>" for one from git) and function
#   answer    "session", "once" or "deny" for an approval; true or false
#             for a boolean
#
# Patterns: * matches anything (/ too), ? one character, \ escapes; {ws}
# is the workstream and {repo} its repo, "owner/name". A pattern in kind
# never matches a destructive prompt (a force-push): name its kind exactly.

# fab's own work branches of the workstream's own repo: builders push
# fab/<workstream>/... with the committer module. Never a force-push: that
# is git-force-push.
[[prompts.rules]]
name = "fab-branches"
kind = "git-push"
subject = [
  "https://github.com/{repo} @ refs/heads/fab/{ws}/*",
  "https://github.com/{repo}.git @ refs/heads/fab/{ws}/*",
  "git@github.com:{repo} @ refs/heads/fab/{ws}/*",
  "git@github.com:{repo}.git @ refs/heads/fab/{ws}/*",
]
module = "committer"
answer = "session"
`

// PromptRules is fab.toml's rules, read again whenever the file changes.
// A file that doesn't parse has no rules (every prompt is a card) until it
// is fixed.
type PromptRules struct {
	Path string

	mu    sync.Mutex
	stamp string // size and mtime of what rules came from
	gen   int    // counts the times they were read
	cfg   fabConfig
	err   error
}

// Rules are the rules as fab.toml has them now, and why there are none if
// it is broken.
func (pr *PromptRules) Rules() ([]PromptRule, error) {
	cfg, _, err := pr.read()
	return cfg.Prompts.Rules, err
}

// read shares one config snapshot between prompt handling and the runner.
// The generation changes each time the file is read afresh.
func (pr *PromptRules) read() (fabConfig, int, error) {
	if pr == nil {
		return fabConfig{}, 0, nil
	}
	pr.mu.Lock()
	defer pr.mu.Unlock()
	fi, err := os.Stat(pr.Path)
	if errors.Is(err, os.ErrNotExist) {
		if pr.stamp != "" || pr.gen == 0 {
			pr.gen++
		}
		pr.stamp, pr.cfg, pr.err = "", fabConfig{}, nil
		return pr.cfg, pr.gen, nil
	} else if err != nil {
		return fabConfig{}, pr.gen, err
	}
	stamp := fmt.Sprintf("%d %s", fi.Size(), fi.ModTime().Format(time.RFC3339Nano))
	if stamp == pr.stamp {
		return pr.cfg, pr.gen, pr.err
	}
	data, err := os.ReadFile(pr.Path)
	if err != nil {
		return fabConfig{}, pr.gen, err
	}
	pr.stamp = stamp
	pr.gen++
	pr.cfg, pr.err = parseFabConfig(data)
	if pr.err != nil {
		pr.err = fmt.Errorf("%s: %w", pr.Path, pr.err)
		log.Printf("settings: %v (using default environments and no prompt rules until fixed)", pr.err)
	} else {
		log.Printf("prompt rules: %d from %s", len(pr.cfg.Prompts.Rules), pr.Path)
	}
	return pr.cfg, pr.gen, pr.err
}

// WriteDefault writes DefaultFabTOML if there is no fab.toml.
func (pr *PromptRules) WriteDefault() error {
	f, err := os.OpenFile(pr.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := f.WriteString(DefaultFabTOML); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Append adds rule to fab.toml as a block of its own, after a comment
// saying where it came from, leaving the rest of the file as it was. It
// refuses (writing nothing) if the file would not parse with it.
func (pr *PromptRules) Append(rule PromptRule, comment string) error {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	// A fab.toml linked from elsewhere (a dotfiles repo, say) is written
	// where it lives, and stays a link.
	path := pr.Path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	cur, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		cur = []byte(DefaultFabTOML)
	} else if err != nil {
		return err
	}
	var b bytes.Buffer
	b.Write(cur)
	if len(cur) > 0 && !bytes.HasSuffix(cur, []byte("\n")) {
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(rule.TOML(comment))
	if _, err := ParsePromptRules(b.Bytes()); err != nil {
		return fmt.Errorf("%s would not parse with the rule, so it is left as it is: %w", pr.Path, err)
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".fab.toml.*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	pr.stamp = "" // read it again
	return nil
}

// Remove takes rules out of fab.toml, each its own [[prompts.rules]] block
// with the comment lines right above it (as Append writes them), leaving
// the rest of the file as it was. It refuses (writing nothing) if one isn't
// a block of its own or the file would not parse, or hold every other rule,
// without them.
func (pr *PromptRules) Remove(rules []PromptRule) error {
	if pr == nil || len(rules) == 0 {
		return nil
	}
	pr.mu.Lock()
	defer pr.mu.Unlock()
	path := pr.Path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	cur, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	before, err := ParsePromptRules(cur)
	if err != nil {
		return err
	}
	lines := strings.SplitAfter(string(cur), "\n")
	header := func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "[") }
	comment := func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "#") }
	blank := func(l string) bool { return strings.TrimSpace(l) == "" }
	drop := make([]bool, len(lines))
	found := 0
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "[[prompts.rules]]" {
			continue
		}
		// The block: its header to its last setting before the next table
		// (or the comments above that table, which are its).
		end := i + 1
		for j := i + 1; j < len(lines) && !header(lines[j]); j++ {
			if !blank(lines[j]) && !comment(lines[j]) {
				end = j + 1
			}
		}
		block, err := ParsePromptRules([]byte(strings.Join(lines[i:end], "")))
		if err != nil || len(block) != 1 {
			continue
		}
		r := block[0]
		match := slices.ContainsFunc(rules, func(o PromptRule) bool {
			// An unnamed rule is named by its place in the file.
			return (o.Name == r.Name || strings.HasPrefix(o.Name, "#")) && hasRule([]PromptRule{o}, r)
		})
		if !match {
			continue
		}
		start := i
		for start > 0 && comment(lines[start-1]) {
			start--
		}
		if end < len(lines) && blank(lines[end]) {
			end++
		}
		for k := start; k < end; k++ {
			drop[k] = true
		}
		found++
		i = end - 1
	}
	if found != len(rules) {
		return fmt.Errorf("%s: found %d of the %d rules to remove as blocks of their own: left as it is", pr.Path, found, len(rules))
	}
	var b strings.Builder
	for i, l := range lines {
		if !drop[i] {
			b.WriteString(l)
		}
	}
	after, err := ParsePromptRules([]byte(b.String()))
	if err != nil {
		return fmt.Errorf("%s would not parse without the rules, so it is left as it is: %w", pr.Path, err)
	}
	if len(after) != len(before)-len(rules) {
		return fmt.Errorf("%s would lose other rules too, so it is left as it is", pr.Path)
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".fab.toml.*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(b.String()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	pr.stamp = "" // read it again
	return nil
}

// hasRule reports whether rules has one that is r but for its name.
func hasRule(rules []PromptRule, r PromptRule) bool {
	return slices.ContainsFunc(rules, func(o PromptRule) bool {
		return o.Type == r.Type && o.Kind == r.Kind && slices.Equal(o.Subject, r.Subject) && o.Module == r.Module &&
			o.ModuleRef == r.ModuleRef && o.Function == r.Function && o.Answer == r.Answer
	})
}

// TOML is r as a [[prompts.rules]] block, after comment's lines.
func (r PromptRule) TOML(comment string) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(comment), "\n") {
		if line != "" {
			b.WriteString("# " + line + "\n")
		}
	}
	b.WriteString("[[prompts.rules]]\n")
	field := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%s = %s\n", k, tomlString(v))
		}
	}
	field("name", r.Name)
	if r.Type != "" && r.Type != "approval" {
		field("type", r.Type)
	}
	field("kind", r.Kind)
	switch len(r.Subject) {
	case 0:
	case 1:
		field("subject", r.Subject[0])
	default:
		quoted := make([]string, len(r.Subject))
		for i, s := range r.Subject {
			quoted[i] = "  " + tomlString(s) + ",\n"
		}
		fmt.Fprintf(&b, "subject = [\n%s]\n", strings.Join(quoted, ""))
	}
	field("module", r.Module)
	field("moduleRef", r.ModuleRef)
	field("function", r.Function)
	switch a := r.Answer.(type) {
	case bool:
		fmt.Fprintf(&b, "answer = %t\n", a)
	case string:
		field("answer", a)
	}
	return b.String()
}

// tomlString is s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// RuleScopes are how "Always allow this" scopes the rule it writes for an
// approval, beyond its kind and exact subject: "source", the module by name
// and source, any version of it (the default when the engine names its
// source, as the engine scopes its own forever grants); "function", that
// and the function that asked; "moduleRef", the module's exact version;
// "name", any module of that name (the default when the engine names no
// source).
var RuleScopes = []string{"source", "function", "moduleRef", "name"}

// moduleSource is a module ref without its pin: "<source>" of
// "<source>@<pin>"; ok is false for a ref with no pin (a local module).
func moduleSource(ref string) (string, bool) {
	i := strings.LastIndex(ref, "@")
	if i <= 0 || strings.Contains(ref[i+1:], "/") || i == len(ref)-1 {
		return ref, false
	}
	return ref[:i], true
}

// RuleFor is the rule "Always allow this" writes for p: answer it, and
// every prompt like it in scope, "session".
func RuleFor(p Prompt, scope string) (PromptRule, error) {
	if p.Type != "approval" || p.Approval == nil {
		return PromptRule{}, fmt.Errorf("%w: only an approval can be always allowed", ErrBadAnswer)
	}
	if p.Approval.Danger {
		return PromptRule{}, fmt.Errorf("%w: a destructive approval is never always allowed", ErrBadAnswer)
	}
	if !slices.Contains(p.Approval.Decisions, "session") {
		return PromptRule{}, fmt.Errorf("%w: this approval offers no session grant", ErrBadAnswer)
	}
	var req PromptRequester
	if p.Requester != nil {
		req = *p.Requester
	}
	if req.Module == "" {
		// An empty module in a rule matches any module.
		return PromptRule{}, fmt.Errorf("%w: no module asked, so a rule could not be scoped to one", ErrBadAnswer)
	}
	if scope == "" {
		scope = DefaultRuleScope(p)
	}
	r := PromptRule{Type: "approval", Kind: globEscape(p.Kind), Subject: Patterns{globEscape(p.Approval.Subject)}, Module: globEscape(req.Module), Answer: "session"}
	bySource := func() error {
		if req.ModuleRef == "" {
			return fmt.Errorf("%w: the engine named no source for module %q", ErrBadAnswer, req.Module)
		}
		if src, pinned := moduleSource(req.ModuleRef); pinned {
			r.ModuleRef = globEscape(src) + "@*"
		} else {
			r.ModuleRef = globEscape(req.ModuleRef)
		}
		return nil
	}
	switch scope {
	case "source":
		if err := bySource(); err != nil {
			return r, err
		}
	case "function":
		if req.Function == "" {
			return r, fmt.Errorf("%w: no function asked", ErrBadAnswer)
		}
		if req.ModuleRef != "" {
			bySource()
		}
		r.Function = globEscape(req.Function)
	case "moduleRef":
		if req.ModuleRef == "" {
			return r, fmt.Errorf("%w: the engine named no source for module %q", ErrBadAnswer, req.Module)
		}
		r.ModuleRef = globEscape(req.ModuleRef)
	case "name":
	default:
		return r, fmt.Errorf("%w: scope is one of %q", ErrBadAnswer, RuleScopes)
	}
	r.Name = truncate(fmt.Sprintf("%s %s by %s", p.Kind, p.Approval.Subject, req.Module), 160)
	return r, nil
}

// DefaultRuleScope is the scope "Always allow this" offers first for p:
// its module's source if the engine names one, else its name.
func DefaultRuleScope(p Prompt) string {
	if p.Requester != nil && p.Requester.ModuleRef != "" {
		return "source"
	}
	return "name"
}
