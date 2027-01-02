package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// The factory contract, v0. The runner calls the factory module's step with
// the workstream's state and one event, both JSON, and gets back the next
// state and what to do about it. The module decides; the runner validates,
// stores, and waits.

// Phases a workstream moves through, in order.
var Phases = []string{"intake", "build", "gate", "deliver", "done", "failed", "abandoned"}

// State is the factory's state JSON for a workstream, opaque to the runner
// but for the few fields it reads.
type State json.RawMessage

func (s State) MarshalJSON() ([]byte, error) {
	if len(s) == 0 {
		return []byte("null"), nil
	}
	return s, nil
}

func (s *State) UnmarshalJSON(b []byte) error {
	*s = append((*s)[:0], b...)
	return nil
}

type stateFields struct {
	Schema     int `json:"schema"`
	Workstream struct {
		ID    string `json:"id"`
		Phase string `json:"phase"`
	} `json:"workstream"`
	Agents    []StateAgent `json:"agents"`
	Questions []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"questions"`
}

// StateAgent is an agent listed in the state.
type StateAgent struct {
	Handle string `json:"handle"`
	Role   string `json:"role"`
	Unit   string `json:"unit,omitempty"`
}

func (s State) fields() (stateFields, error) {
	var f stateFields
	err := json.Unmarshal(s, &f)
	return f, err
}

// Phase is state.workstream.phase.
func (s State) Phase() string { f, _ := s.fields(); return f.Workstream.Phase }

// Agents is state.agents.
func (s State) Agents() []StateAgent { f, _ := s.fields(); return f.Agents }

// QuestionIDs are the ids of state.questions: the open ones.
func (s State) QuestionIDs() []string {
	f, _ := s.fields()
	ids := make([]string, len(f.Questions))
	for i, q := range f.Questions {
		ids[i] = q.ID
	}
	return ids
}

// reportDue says a finished workstream's next tick starts its reporter.
func reportDue(s State) bool {
	var f struct {
		Workstream struct{ Phase string }
		Report     *struct{ Status string }
	}
	return json.Unmarshal(s, &f) == nil && f.Workstream.Phase == "done" && f.Report != nil && f.Report.Status == "due"
}

// InitialState is the state of a new workstream, before its first step.
func InitialState(w Workstream) map[string]any {
	ws := map[string]any{
		"id": w.ID, "title": w.Title, "brief": w.Brief,
		"repo": w.Repo, "base": w.Base, "phase": w.Phase, "stages": w.Stages, "models": w.Models,
	}
	if len(w.Images) > 0 {
		ws["images"] = w.Images
	}
	if w.briefBy != "" {
		ws["by"] = w.briefBy
	}
	// The model its agents get; none: the engine's default.
	prs := any([]any{})
	if len(w.seedPulls) > 0 {
		prs = w.seedPulls
	}
	return map[string]any{
		"schema":     1,
		"workstream": ws,
		"agents":     []any{},
		"prs":        prs,
		"questions":  []any{},
		"round":      map[string]int{"build": 0, "gate": 0},
	}
}

// Transition is one phase change a step made.
type Transition struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason,omitempty"`
}

// Wait is something the runner should wait on before the next step.
type Wait struct {
	Agent string `json:"agent,omitempty"`
}

// QuestionSpec is a question a step asks. ID is the module's ("Q-1"),
// unique within the workstream; kind says what answering it does
// ("failed", "changed", "gate-cap", "gate-incomplete", "unlinked",
// "opening").
type QuestionSpec struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind,omitempty"`
	Text        string   `json:"text"`
	Options     []string `json:"options"`
	Recommended string   `json:"recommended,omitempty"`
	Design      bool     `json:"design"`
}

// ReportSpec pins a final publication to an accepted submission.
type ReportSpec struct {
	Name       string `json:"name"`
	Submission string `json:"submission,omitempty"`
	HTML       string `json:"html,omitempty"` // held factories only
}

// SendSpec is a message a step delivered to an agent.
type SendSpec struct {
	Agent    string     `json:"agent"`
	Message  string     `json:"message"`
	Resume   bool       `json:"resume"`
	Delivery string     `json:"delivery,omitempty"`
	Images   []ImageRef `json:"images,omitempty"`
}

// StepResult is what step returns.
type StepResult struct {
	// State is stored verbatim and passed back whole: the module keeps its
	// own fields in it.
	State       State        `json:"state"`
	Transitions []Transition `json:"transitions"`
	// Waits is the whole set of agents to wait on now, replacing the last.
	Waits     []Wait         `json:"waits"`
	Questions []QuestionSpec `json:"questions"`
	Reports   []ReportSpec   `json:"reports"`
	// Notes are history lines (strings; anything else is kept as JSON).
	Notes []json.RawMessage `json:"notes"`
	Sends []SendSpec        `json:"sends"`
	// Again: persist, then step a {"kind":"tick"} at once.
	Again bool `json:"again"`
	// Agents (optional) are agents the step spawned that the state doesn't
	// list, such as gate reviewers. Waits names the active subset.
	Agents []StepAgent `json:"agents,omitempty"`
}

// StepAgent is an agent a step reports in StepResult.Agents. Role is one of
// builder, gate, deliver, report or other.
type StepAgent struct {
	Handle string `json:"handle"`
	Name   string `json:"name,omitempty"`
	Role   string `json:"role,omitempty"`
	Unit   string `json:"unit,omitempty"`
}

var gateRoundPrefix = regexp.MustCompile(`^r[0-9]+/`)

// stepAgents are the agents a step's result names: the state's, then
// those in its agents list. A gate agent's name is prefixed with the gate
// round it ran in (state.round.gate), as r<N>/<name>, unless it is already.
func stepAgents(res StepResult) []StepAgent {
	var round struct {
		Round struct {
			Gate int `json:"gate"`
		} `json:"round"`
	}
	json.Unmarshal(res.State, &round)
	var out []StepAgent
	seen := map[string]int{}
	add := func(a StepAgent) {
		if a.Handle == "" {
			return
		}
		if a.Role == "gate" && a.Name != "" && round.Round.Gate > 0 && !gateRoundPrefix.MatchString(a.Name) {
			a.Name = fmt.Sprintf("r%d/%s", round.Round.Gate, a.Name)
		}
		if i, ok := seen[a.Handle]; ok {
			if out[i].Name == "" {
				out[i].Name = a.Name
			}
			return
		}
		seen[a.Handle] = len(out)
		out = append(out, a)
	}
	for _, a := range res.State.Agents() {
		add(StepAgent{Handle: a.Handle, Role: a.Role, Unit: a.Unit})
	}
	for _, a := range res.Agents {
		add(a)
	}
	return out
}

// Machine is the table of phase transitions the module allows.
type Machine struct {
	Phases      []string            `json:"phases"`
	Next        map[string][]string `json:"next"`
	DraftFirst  bool                `json:"draftFirst,omitempty"`
	SteerImages bool                `json:"steerImages,omitempty"`
	// StateVersion is the newest state the factory keeps whole. A session
	// held from before a field would drop it from the state it returns.
	StateVersion int `json:"stateVersion,omitempty"`
}

// stateVersion is the state this runner stores. 1 added stages, 2 a model per
// stage, 3 drafts fab keeps for a forge without any, 4 the owner's note on one
// and his word to open it, 5 that he was asked about it, 6 such drafts on
// GitHub.
//
// A session held from before the newest may still step a state that has
// nothing its factory would drop: see stateNeeds.
const stateVersion = 6

// stateNeeds is the lowest version of a factory that keeps all of s. Whoever
// adds a version decides here which states need it. One that can't be read
// needs the newest.
//
// 3 added a pull request's inHouse, draftKey and shown, a reviewed layer's
// draftKey, and the state's repoId. 4 added a pull request's ownerNote,
// written, ownerEdited and openAt. None is set on GitHub while fab opens its
// drafts there in Build, so 2 will do for a state without them. Elsewhere a
// factory from before 4 would also open a pull request on someone else's
// project unasked.
//
// 5 added a pull request's ownerAsked. A factory from before it always asks, so
// it may step any state without one.
//
// 6 added the state's ownerFork, and drafts fab keeps on GitHub. An older
// factory would tell a builder to open them there, or open them as drafts.
func stateNeeds(s State) int {
	var f struct {
		Workstream struct{ Repo string }
	}
	var all any
	if json.Unmarshal(s, &f) != nil || json.Unmarshal(s, &all) != nil {
		return stateVersion
	}
	onGitHub := f.Workstream.Repo != "" && forgeOf(f.Workstream.Repo) == githubRefs{}
	if onGitHub && sets(all, "ownerFork", "inHouse", "draftKey") {
		return 6
	}
	if sets(all, "ownerAsked") {
		return 5
	}
	if !onGitHub || sets(all, "shown", "repoId", "ownerNote", "written", "ownerEdited", "openAt") {
		return 4
	}
	return 2
}

// sets reports whether any object within v, however deep (a review keeps its
// own copy of the layers), has one of keys with a value.
func sets(v any, keys ...string) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, func(v any) bool { return sets(v, keys...) })
	case map[string]any:
		for k, v := range v {
			empty := v == nil || v == false || v == ""
			if slices.Contains(keys, k) && !empty || sets(v, keys...) {
				return true
			}
		}
	}
	return false
}

// Allows reports whether from → to is in the table.
func (m Machine) Allows(from, to string) bool {
	return slices.Contains(m.Next[from], to)
}

// ParseMachine reads factory.machine's JSON. It accepts the shapes a table
// of edges naturally takes: {"phases":[...],"transitions":[{from,to}]},
// {"transitions":{from:[to]}}, {from:[to]}, or [{from,to}].
func ParseMachine(raw []byte) (Machine, error) {
	m := Machine{Next: map[string][]string{}}
	addEdges := func(v any) error {
		switch es := v.(type) {
		case []any:
			for _, e := range es {
				o, _ := e.(map[string]any)
				from, _ := o["from"].(string)
				to, _ := o["to"].(string)
				if from == "" || to == "" {
					return fmt.Errorf("edge %v lacks from/to", e)
				}
				m.Next[from] = append(m.Next[from], to)
			}
		case map[string]any:
			for from, tos := range es {
				list, ok := tos.([]any)
				if !ok {
					return fmt.Errorf("transitions from %q are not a list", from)
				}
				for _, t := range list {
					to, _ := t.(string)
					m.Next[from] = append(m.Next[from], to)
				}
			}
		default:
			return fmt.Errorf("unexpected transitions %T", v)
		}
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return m, fmt.Errorf("machine: %w", err)
	}
	if o, ok := v.(map[string]any); ok {
		m.DraftFirst, _ = o["draftFirst"].(bool)
		m.SteerImages, _ = o["steerImages"].(bool)
		version, _ := o["stateVersion"].(float64)
		m.StateVersion = int(version)
		if ps, ok := o["phases"].([]any); ok {
			for _, p := range ps {
				if s, ok := p.(string); ok {
					m.Phases = append(m.Phases, s)
				}
			}
		}
		for _, k := range []string{"transitions", "edges", "next"} {
			if t, ok := o[k]; ok {
				return m, addEdges(t)
			}
		}
		if _, ok := o["phases"]; ok {
			return m, errors.New("machine lists phases but no transitions")
		}
		return m, addEdges(o)
	}
	return m, addEdges(v)
}

// Validate checks a step against the current state and the machine: the
// transitions chain from the current phase along allowed edges, and the new
// state is the same workstream, in the phase they end in. A step that fails
// is refused, not obeyed.
func Validate(cur State, res StepResult, m Machine) error {
	if len(res.State) == 0 || string(res.State) == "null" {
		return errors.New("step returned no state")
	}
	was, err := cur.fields()
	if err != nil {
		return fmt.Errorf("current state: %w", err)
	}
	next, err := res.State.fields()
	if err != nil {
		return fmt.Errorf("step state: %w", err)
	}
	if next.Workstream.ID != was.Workstream.ID {
		return fmt.Errorf("step state is workstream %q, not %q", next.Workstream.ID, was.Workstream.ID)
	}
	phase := was.Workstream.Phase
	for _, t := range res.Transitions {
		if t.From != phase {
			return fmt.Errorf("transition %s → %s starts from %s, but the workstream is in %s", t.From, t.To, t.From, phase)
		}
		if !m.Allows(t.From, t.To) {
			return fmt.Errorf("transition %s → %s is not in the machine", t.From, t.To)
		}
		phase = t.To
	}
	if next.Workstream.Phase != phase {
		return fmt.Errorf("step state is in phase %q, but its transitions end in %q", next.Workstream.Phase, phase)
	}
	if len(m.Phases) > 0 && !slices.Contains(m.Phases, phase) {
		return fmt.Errorf("phase %q is not in the machine", phase)
	}
	for _, w := range res.Waits {
		if w.Agent == "" {
			return errors.New("a wait names no agent")
		}
	}
	for _, r := range res.Reports {
		if !validReportName(r.Name) {
			return fmt.Errorf("report name %q is not a plain file name", r.Name)
		}
	}
	for _, q := range res.Questions {
		if q.ID == "" || q.Text == "" {
			return errors.New("a question lacks an id or text")
		}
	}
	return nil
}

func validReportName(name string) bool {
	return name != "" && name == path.Base(name) && !strings.HasPrefix(name, ".") &&
		!strings.ContainsAny(name, `/\`)
}

// Factory runs the factory module's step and machine for a workstream.
type Factory interface {
	Machine(ctx context.Context, ws string) (Machine, error)
	Step(ctx context.Context, ws string, state State, event json.RawMessage) (json.RawMessage, error)
}

// EngineFactory calls the factory module in the workstream's engine session:
// `factory { step(state:, event:) }` and `factory { machine }`, as GraphQL.
// With FabPort set, step is `factory(fab: <tunnel>) { step(...) }`, so the
// module's constructor must take `fab: Service`.
type EngineFactory struct {
	Sessions Sessions
	// Module is the module's top-level field, default "factory".
	Module string
	// FabPort, if set, is fab's own HTTP port: step gets factory(fab:) a
	// Host.service tunnel to it, so builders' notes tools reach fab.
	FabPort int
	// FabHost is the host fab listens on, default localhost.
	FabHost string
	// GitHub, if set, is the host's gh, whose login the factory is given for
	// work there and for chiefs.
	GitHub *GitHub
	// Tangled, if set, is the account given to the factory for work there.
	Tangled *TangledAccount

	mu       sync.Mutex
	machines map[string]cachedMachine
	fabIDs   map[string]string // sessionKey -> fab Service ID in it
	oldStep  map[string]bool   // sessionKeys whose factory's step takes no provenance
}

// fab returns the ID of a Service, in c's session, tunneling to fab. IDs
// belong to their session, so a restarted session gets a new one.
func (f *EngineFactory) fab(ctx context.Context, c *Client) (string, error) {
	f.mu.Lock()
	id, ok := f.fabIDs[c.sessionKey()]
	f.mu.Unlock()
	if ok {
		return id, nil
	}
	host := f.FabHost
	if host == "" {
		host = "localhost"
	}
	var d struct {
		Host struct{ Service struct{ ID string } }
	}
	if err := c.Query(ctx, `query($host: String!, $port: Int!) { host { service(host: $host, ports: [{frontend: $port, backend: $port}]) { id } } }`,
		map[string]any{"host": host, "port": f.FabPort}, &d); err != nil {
		return "", fmt.Errorf("tunnel to fab: %w", err)
	}
	f.mu.Lock()
	if f.fabIDs == nil {
		f.fabIDs = map[string]string{}
	}
	f.fabIDs[c.sessionKey()] = d.Host.Service.ID
	f.mu.Unlock()
	return d.Host.Service.ID, nil
}

// factoryArgs are arguments of the factory's constructor, in GraphQL.
type factoryArgs struct {
	args, decl []string
	vars       map[string]any
}

func (a *factoryArgs) set(name, kind string, value any) {
	a.args = append(a.args, name+": $"+name)
	a.decl = append(a.decl, "$"+name+": "+kind)
	if a.vars == nil {
		a.vars = map[string]any{}
	}
	a.vars[name] = value
}

func (a *factoryArgs) String() string {
	if len(a.args) == 0 {
		return ""
	}
	return "(" + strings.Join(a.args, ", ") + ")"
}

// secret is the ID of a secret in c's session. The query says only where the
// engine reads it, which it does again for each use.
func (c *Client) secret(ctx context.Context, address string) (string, error) {
	var d struct{ Secret struct{ ID string } }
	err := c.Query(ctx, `query($uri: String!) { secret(uri: $uri) { id } }`, map[string]any{"uri": address}, &d)
	return d.Secret.ID, err
}

// account adds the owner's account on the forge state's repository is on.
// It is passed on every step, so an open session sees one connected later.
// Work is given its own forge's alone: the other's may be broken, and a
// session held from before the factory took Tangled's would refuse the step.
func (f *EngineFactory) account(ctx context.Context, c *Client, state State, to *factoryArgs) error {
	var s struct{ Workstream struct{ Repo string } }
	if err := json.Unmarshal(state, &s); err != nil {
		return fmt.Errorf("state: %w", err)
	}
	switch forgeOf(s.Workstream.Repo).(type) {
	case githubRefs:
		return f.githubToken(ctx, c, to)
	case tangledRefs:
		return f.tangled(ctx, c, to)
	}
	return nil
}

// githubToken adds what gh is logged in with, if it is. Without it the
// factory says what to do, once it needs one: public repositories can be read.
func (f *EngineFactory) githubToken(ctx context.Context, c *Client, to *factoryArgs) error {
	if f.GitHub == nil {
		return nil
	}
	address, err := f.GitHub.token(ctx)
	if err != nil {
		log.Printf("GitHub's token: %v", err)
	}
	if address == "" {
		return nil
	}
	token, err := c.secret(ctx, address)
	if err != nil {
		return fmt.Errorf("GitHub's token: %w", err)
	}
	to.set("githubToken", "ID", token)
	return nil
}

func (f *EngineFactory) tangled(ctx context.Context, c *Client, to *factoryArgs) error {
	handle, address, err := f.Tangled.connection()
	if handle == "" || err != nil {
		return err
	}
	password, err := c.secret(ctx, address)
	if err != nil {
		return fmt.Errorf("Tangled's app password: %w", err)
	}
	to.set("tangledHandle", "String", handle)
	to.set("tangledPassword", "ID", password)
	return nil
}

func (f *EngineFactory) field() string {
	if f.Module == "" {
		return "factory"
	}
	return f.Module
}

// sessionKey names c's session. Its port alone doesn't: a later session, even
// another workstream's on another engine, can get the same one.
func (c *Client) sessionKey() string { return c.BaseURL + " " + c.Token }

// A replacement has its own service IDs, step signature and machine. Forget
// all three before probing it.
func (f *EngineFactory) forgetSession(ws string, c *Client) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.machines, ws)
	delete(f.fabIDs, c.sessionKey())
	delete(f.oldStep, c.sessionKey())
}

type cachedMachine struct {
	client  *Client
	machine Machine
}

func (f *EngineFactory) Machine(ctx context.Context, ws string) (Machine, error) {
	// A holder can die without an explicit upgrade. Resolve the session
	// first; even a replacement on the same port gets a new client.
	c, err := f.Sessions.Session(ctx, ws)
	if err != nil {
		return Machine{}, err
	}
	f.mu.Lock()
	cached, ok := f.machines[ws]
	f.mu.Unlock()
	if ok && cached.client == c {
		return cached.machine, nil
	}
	m, err := f.sessionMachine(ctx, c)
	if err != nil {
		return m, err
	}
	f.mu.Lock()
	if f.machines == nil {
		f.machines = map[string]cachedMachine{}
	}
	f.machines[ws] = cachedMachine{client: c, machine: m}
	f.mu.Unlock()
	return m, nil
}

func (f *EngineFactory) sessionMachine(ctx context.Context, c *Client) (Machine, error) {
	var data map[string]map[string]string
	if err := c.Query(ctx, fmt.Sprintf(`{ %s { machine } }`, f.field()), nil, &data); err != nil {
		return Machine{}, fmt.Errorf("%s.machine: %w", f.field(), err)
	}
	return ParseMachine([]byte(data[f.field()]["machine"]))
}

// A held factory can predate image steers and would silently ignore the
// images. Probe that exact session, not a cached machine for this path.
func (f *EngineFactory) checkSteerSupport(ctx context.Context, ws string) error {
	hs, ok := f.Sessions.(heldSessioner)
	if !ok {
		return nil
	}
	c, _, held := hs.HeldSession(ws)
	if !held {
		return nil
	}
	m, err := f.sessionMachine(ctx, c)
	if sessionClosed(err) {
		return nil // as if none were held: the steer's step replaces it
	}
	if err != nil {
		return err
	}
	if !m.SteerImages {
		return ErrInvalidNote{"this session needs a factory upgrade before steering with images"}
	}
	return nil
}

// Preflighter is a Factory that can say what a step on a state would use,
// without effects (factory.preflight), for diagnostics.
type Preflighter interface {
	Preflight(ctx context.Context, ws string, state State) (json.RawMessage, error)
}

func (f *EngineFactory) Preflight(ctx context.Context, ws string, state State) (json.RawMessage, error) {
	c, err := f.Sessions.Session(ctx, ws)
	if err != nil {
		return nil, err
	}
	var ctor factoryArgs
	if err := f.account(ctx, c, state, &ctor); err != nil {
		return nil, err
	}
	vars := map[string]any{"state": string(state)}
	maps.Copy(vars, ctor.vars)
	var data map[string]map[string]string
	q := fmt.Sprintf(`query(%s) { %s%s { preflight(state: $state) } }`, strings.Join(append(ctor.decl, "$state: String!"), ", "), f.field(), &ctor)
	if err := c.Query(ctx, q, vars, &data); err != nil {
		return nil, err
	}
	return json.RawMessage(data[f.field()]["preflight"]), nil
}

func (f *EngineFactory) Step(ctx context.Context, ws string, state State, event json.RawMessage) (json.RawMessage, error) {
	c, err := f.Sessions.Session(ctx, ws)
	if err != nil {
		return nil, err
	}
	var ctor factoryArgs
	if f.FabPort != 0 {
		id, err := f.fab(ctx, c)
		if err != nil {
			return nil, err
		}
		ctor.set("fab", "ID!", id)
	}
	if err := f.account(ctx, c, state, &ctor); err != nil {
		return nil, err
	}
	vars := map[string]any{"state": string(state), "event": string(event)}
	maps.Copy(vars, ctor.vars)
	query := func(withProvenance bool) string {
		args, decl := "state: $state, event: $event", append([]string{"$state: String!", "$event: String!"}, ctor.decl...)
		if withProvenance {
			args += ", provenance: $provenance"
			decl = append(decl, "$provenance: String")
		}
		return fmt.Sprintf(`query(%s) { %s%s { step(%s) } }`, strings.Join(decl, ", "), f.field(), &ctor, args)
	}
	prov, hasProv := provenanceOf(ctx)
	withProv := hasProv && f.takesProvenance(c)
	if withProv {
		vars["provenance"] = string(prov)
	}
	var data map[string]map[string]string
	target := c
	if dispatch, ok := ctx.Value(dispatchKey{}).(*Client); ok {
		if dispatch.Token != c.Token {
			return nil, errors.New("dispatch session changed")
		}
		target = dispatch
	}
	err = target.Query(ctx, query(withProv), vars, &data)
	if target != c {
		var receipt GraphQLErrors
		if errors.As(err, &receipt) {
			return nil, errDispatchLost
		}
	}
	if target == c && withProv && rejectsProvenance(err) {
		// A factory from before step(provenance:), as a held session may
		// have: step without it, and don't offer it in this session again.
		// The query was refused before it ran, so nothing happened twice.
		f.noProvenance(c)
		delete(vars, "provenance")
		data = nil
		err = c.Query(ctx, query(false), vars, &data)
	}
	if err != nil {
		return nil, err
	}
	return json.RawMessage(data[f.field()]["step"]), nil
}

// rejectsProvenance reports whether err is GraphQL validation refusing
// step's provenance argument: the session's factory predates it.
func rejectsProvenance(err error) bool {
	var gqlErr GraphQLErrors
	return errors.As(err, &gqlErr) && strings.Contains(strings.ToLower(err.Error()), `unknown argument "provenance"`)
}

// takesProvenance reports whether c's factory may take step(provenance:):
// yes until it has refused it.
func (f *EngineFactory) takesProvenance(c *Client) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.oldStep[c.sessionKey()]
}

func (f *EngineFactory) noProvenance(c *Client) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.oldStep == nil {
		f.oldStep = map[string]bool{}
	}
	f.oldStep[c.sessionKey()] = true
}

type provenanceKey struct{}

// WithProvenance has the factory's step get prov (Provenance JSON) as its
// provenance argument, if the session's factory takes one.
func WithProvenance(ctx context.Context, prov json.RawMessage) context.Context {
	return context.WithValue(ctx, provenanceKey{}, prov)
}

func provenanceOf(ctx context.Context) (json.RawMessage, bool) {
	p, ok := ctx.Value(provenanceKey{}).(json.RawMessage)
	return p, ok && len(p) > 0
}
