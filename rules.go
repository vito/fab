package fab

import (
	"bytes"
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
	// Subject matches an approval's subject (a glob; {ws} is the
	// workstream), e.g. "* @ refs/heads/fab/{ws}/*". Empty: any.
	Subject string `toml:"subject" json:"subject,omitempty"`
	// Module, ModuleRef and Function match the requester's (globs). Empty:
	// any, including none.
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
}

// globMeta are the characters a glob gives meaning: * (any run, / too), ?
// (one character), \ (escapes the next), and { (of {ws}).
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

// withWS substitutes ws for each unescaped {ws} in pattern.
func withWS(pattern, ws string) string {
	var b strings.Builder
	for i := 0; i < len(pattern); i++ {
		switch {
		case pattern[i] == '\\' && i+1 < len(pattern):
			b.WriteString(pattern[i : i+2])
			i++
		case strings.HasPrefix(pattern[i:], "{ws}"):
			b.WriteString(globEscape(ws))
			i += len("{ws}") - 1
		default:
			b.WriteByte(pattern[i])
		}
	}
	return b.String()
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
		if r.Subject != "" {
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

// Match reports whether r answers p, a prompt of workstream ws, and with
// what. It never matches a string, secret or choice prompt.
func (r PromptRule) Match(ws string, p Prompt) (PromptAnswer, bool) {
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
		if f.pattern != "" && !globMatch(withWS(f.pattern, ws), f.value) {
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
		if r.Subject != "" && !globMatch(withWS(r.Subject, ws), p.Approval.Subject) {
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
	var cfg fabConfig
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return nil, err
	}
	for _, k := range md.Undecoded() {
		if len(k) > 0 && k[0] == "prompts" {
			return nil, fmt.Errorf("unknown setting %s", k)
		}
	}
	rules := cfg.Prompts.Rules
	for i := range rules {
		if err := rules[i].check(i + 1); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

// DefaultFabTOML is the fab.toml fab writes when there is none.
const DefaultFabTOML = `# fab's settings. fab reads this file again whenever it changes.

# [[prompts.rules]] answer prompts the engine queues in workstream sessions
# (approvals such as an agent's git push, and yes/no questions) without
# asking you. fab checks the grants you made with "Always allow" first, then
# these rules, in order: the first that matches answers, and the event log
# says "auto-answered by rule <name>". fab never answers a string, secret
# or choice prompt itself: those are agents' questions, for you.
#
#   name      what the event log calls the rule
#   type      "approval" (the default) or "boolean"
#   kind      the prompt's kind, e.g. "git-push", "git-force-push",
#             "git-push-remote", "git-read", "secret", "git-identity"
#   subject   an approval's subject, e.g. "<remote> @ refs/heads/<branch>"
#             for git-push; {ws} is the workstream
#   module    the requesting module's name; also moduleRef, function
#   answer    "session", "once" or "deny" for an approval; true or false
#             for a boolean
#
# Patterns: * matches anything (/ too), ? one character, \ escapes. A
# pattern in kind never matches a destructive prompt (a force-push): name
# its kind exactly.

# fab's own work branches: builders push fab/<workstream>/... with the
# committer module. Never a force-push: that is git-force-push.
[[prompts.rules]]
name = "fab-branches"
kind = "git-push"
subject = "* @ refs/heads/fab/{ws}/*"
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
	rules []PromptRule
	err   error
}

// Rules are the rules as fab.toml has them now, and why there are none if
// it is broken.
func (pr *PromptRules) Rules() ([]PromptRule, error) {
	if pr == nil {
		return nil, nil
	}
	pr.mu.Lock()
	defer pr.mu.Unlock()
	fi, err := os.Stat(pr.Path)
	if errors.Is(err, os.ErrNotExist) {
		pr.stamp, pr.rules, pr.err = "", nil, nil
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	stamp := fmt.Sprintf("%d %s", fi.Size(), fi.ModTime().Format(time.RFC3339Nano))
	if stamp == pr.stamp {
		return pr.rules, pr.err
	}
	data, err := os.ReadFile(pr.Path)
	if err != nil {
		return nil, err
	}
	pr.stamp = stamp
	pr.rules, pr.err = ParsePromptRules(data)
	if pr.err != nil {
		pr.err = fmt.Errorf("%s: %w", pr.Path, pr.err)
		log.Printf("prompt rules: %v (no prompt is answered by a rule until it is fixed)", pr.err)
		pr.rules = nil
	} else {
		log.Printf("prompt rules: %d from %s", len(pr.rules), pr.Path)
	}
	return pr.rules, pr.err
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
	cur, err := os.ReadFile(pr.Path)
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
	if fi, err := os.Stat(pr.Path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(pr.Path), ".fab.toml.*")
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
	if err := os.Rename(tmp.Name(), pr.Path); err != nil {
		return err
	}
	pr.stamp = "" // read it again
	return nil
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
	field("subject", r.Subject)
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

// RuleScopes are how narrowly "Always allow this" scopes the rule it
// writes for an approval: its kind, exact subject and module, and also
// its function, or its module's exact ref.
var RuleScopes = []string{"module", "function", "moduleRef"}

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
	if scope == "" {
		scope = "module"
	}
	var req PromptRequester
	if p.Requester != nil {
		req = *p.Requester
	}
	if req.Module == "" {
		// An empty module in a rule matches any module.
		return PromptRule{}, fmt.Errorf("%w: no module asked, so a rule could not be scoped to one", ErrBadAnswer)
	}
	r := PromptRule{Type: "approval", Kind: globEscape(p.Kind), Subject: globEscape(p.Approval.Subject), Module: globEscape(req.Module), Answer: "session"}
	switch scope {
	case "module":
	case "function":
		if req.Function == "" {
			return r, fmt.Errorf("%w: no function asked", ErrBadAnswer)
		}
		r.Function = globEscape(req.Function)
	case "moduleRef":
		if req.ModuleRef == "" {
			return r, fmt.Errorf("%w: no module ref to scope to", ErrBadAnswer)
		}
		r.ModuleRef = globEscape(req.ModuleRef)
	default:
		return r, fmt.Errorf("%w: scope is one of %q", ErrBadAnswer, RuleScopes)
	}
	r.Name = truncate(fmt.Sprintf("%s %s by %s", p.Kind, p.Approval.Subject, req.Module), 160)
	return r, nil
}
