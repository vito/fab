package fab

import (
	"cmp"
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGQL is a GraphQL endpoint that answers the queries fab sends, per
// session: each session is served at /s/<name>/query. Factory queries run
// step on the Go factory it holds, so the runner's GraphQL path is exercised
// without an engine.
type fakeGQL struct {
	t       *testing.T
	srv     *httptest.Server
	factory Factory

	mu       sync.Mutex
	agents   map[string]string // handle -> state
	spawned  int
	calls    []fakeCall
	released []string
	opened   []string
	open     map[string]bool
	// housekeeping says which open sessions were opened for housekeeping;
	// openedHK lists those openings.
	housekeeping map[string]bool
	openedHK     []string
	infos        map[string]HolderInfo // open sessions, as HeldSession reports them
	// noCloud answers cloud.traceUrl as an engine without a Cloud org does;
	// cloudN numbers the traces it gives otherwise.
	noCloud bool
	cloudN  int
	// oldFactory refuses step(provenance:), as a factory from before it.
	oldFactory bool
	// failStep makes step answer with a GraphQL error.
	failStep string
	// noMessages answers as an engine without Agent.messages does.
	noMessages bool
	// noChanges answers as a factory without builderChanges does.
	noChanges bool
	// passive has Agent.send take passive:, as newer engines do.
	passive     bool
	builderHead string
	dirty       bool
	// failAgents, if set, is the error of every agent the factory
	// "spawned": they settle FAILED.
	failAgents  string
	failSend    bool
	failResume  bool
	failReceipt bool
	afterSend   string // change live state before the owner can resume
	onReseed    func()
	// holdSteer, if set, holds steps of steer events until it closes; held
	// says one is being held.
	holdSteer chan struct{}
	held      bool
	// lost are handles whose session ended: looking them up is an error.
	lost map[string]bool

	// closed are held sessions (their children's fakeInstanceHeader) the
	// engine has closed; seen are all that have asked anything.
	seen, closed map[string]bool
	// dieAfter, if it says so of a step's event, closes the session once the
	// step has run, before it answers.
	dieAfter func(event string) bool
	// hangVersion never answers { version }.
	hangVersion bool
	version     string // what { version } answers, default "fake"; set before use

	// promptQueues serves the engine's prompt queue (fake_prompts_test.go)
	// to sessions that opted in (all of them, if allOptedIn).
	promptQueues bool
	allOptedIn   bool
	queues       map[string]*fakeQueue
	promptSeq    int
}

// lose ends handle as the engine does when its session ends.
func (e *fakeGQL) lose(handle string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lost == nil {
		e.lost = map[string]bool{}
	}
	e.lost[handle] = true
}

// crash closes every held session there is, as an engine crash does: their
// processes live on, and answer everything with why.
func (e *fakeGQL) crash() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range e.seen {
		e.closed[i] = true
	}
}

// fakeInstanceHeader tells a held session from its predecessor of the same
// name (fakeSessionMain sends it).
const fakeInstanceHeader = "X-Fake-Instance"

// fakeClosedError is the whole error of a query to a closed session, as
// `dagger session` words it.
const fakeClosedError = `engine closed session "x7k2": it closed this client's session attachables connection, which it does when the client fails its health checks (for example, when the client process or its machine stalls) or when the engine shuts down; the longest this client went without a health check was 2m54s; the session and its state (services, secrets, cached results) are gone, so start a new session`

type fakeCall struct {
	Session string
	Query   string
	Vars    map[string]any
}

func newFakeGQL(t *testing.T, f Factory) *fakeGQL {
	e := &fakeGQL{t: t, factory: f, agents: map[string]string{}, open: map[string]bool{}, seen: map[string]bool{}, closed: map[string]bool{}}
	e.srv = httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *fakeGQL) client(name string) *Client {
	return &Client{BaseURL: e.srv.URL + "/s/" + name, Token: "tok-" + name}
}

// Session implements Sessions, recording each time a session opens (first
// use, or first use after a release).
func (e *fakeGQL) Session(ctx context.Context, name string) (*Client, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.open[name] {
		e.open[name] = true
		e.opened = append(e.opened, name)
		if e.housekeeping == nil {
			e.housekeeping = map[string]bool{}
		}
		e.housekeeping[name] = Housekeeping(ctx)
		if Housekeeping(ctx) {
			e.openedHK = append(e.openedHK, name)
		}
		if e.infos == nil {
			e.infos = map[string]HolderInfo{}
		}
		n := len(e.opened)
		trace := fakeTraceID(name, -n)
		if Housekeeping(ctx) {
			trace = fakeFabTrace
		}
		e.infos[name] = HolderInfo{Name: name, PID: 1000 + n, Started: time.Now().UTC().Add(time.Duration(n) * time.Microsecond),
			Housekeeping: Housekeeping(ctx), TraceID: trace, CloudURL: "https://dagger.cloud/acme/traces/" + trace}
	}
	return e.client(name), nil
}

// fakeFabTrace is fab's own trace, as a housekeeping session joins it.
const fakeFabTrace = "fab0fab0fab0fab0fab0fab0fab0fab0"

// HeldSession is name's session, if open, as a holder would report it:
// a trace of its own per opening (fab's, for a housekeeping session).
func (e *fakeGQL) HeldSession(name string) (*Client, HolderInfo, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.open[name] {
		return nil, HolderInfo{}, false
	}
	return e.client(name), e.infos[name], true
}

func (e *fakeGQL) Release(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.open[name] = false
	e.released = append(e.released, name)
}

// Housekeeping reports whether name's open session was opened for
// housekeeping.
func (e *fakeGQL) Housekeeping(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.open[name] && e.housekeeping[name]
}

func (e *fakeGQL) Held(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.open[name]
}

// count is how often name appears in list (under e.mu).
func (e *fakeGQL) count(list *[]string, name string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, s := range *list {
		if s == name {
			n++
		}
	}
	return n
}

func (e *fakeGQL) callsTo(session, substr string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, c := range e.calls {
		if c.Session == session && strings.Contains(c.Query, substr) {
			n++
		}
	}
	return n
}

// fakeTraceID is the trace the fake engine gives session's nth trace URL.
func fakeTraceID(session string, n int) string {
	return fmt.Sprintf("%x", md5.Sum([]byte(fmt.Sprintf("%s#%d", session, n))))
}

var (
	sessionPath = regexp.MustCompile(`^/s/(.+)/query$`) // a workstream's path, slashes and all
	literalH    = regexp.MustCompile(`agent\(handle: "([^"]+)"\)`)
)

func (e *fakeGQL) serve(w http.ResponseWriter, r *http.Request) {
	instance := r.Header.Get(fakeInstanceHeader)
	e.mu.Lock()
	if instance != "" {
		e.seen[instance] = true
	}
	closed := e.closed[instance]
	e.mu.Unlock()
	if closed {
		if !strings.HasSuffix(r.URL.Path, "/query") {
			http.Error(w, fakeClosedError, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"data": nil, "errors": []map[string]any{{"message": fakeClosedError}}})
		return
	}
	if m := promptsPath.FindStringSubmatch(r.URL.Path); m != nil {
		if user, _, _ := r.BasicAuth(); user != "tok-"+m[1] {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		e.servePrompts(w, r, m[1], m[2])
		return
	}
	m := sessionPath.FindStringSubmatch(r.URL.Path)
	if r.Method != http.MethodPost || m == nil {
		http.NotFound(w, r)
		return
	}
	session := m[1]
	if user, _, _ := r.BasicAuth(); user != "tok-"+session {
		http.Error(w, "bad token", http.StatusUnauthorized)
		return
	}
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	e.calls = append(e.calls, fakeCall{Session: session, Query: req.Query, Vars: req.Variables})
	hang := e.hangVersion && strings.Contains(req.Query, "{ version }")
	dieAfter := e.dieAfter
	e.mu.Unlock()
	if hang {
		<-r.Context().Done()
		return
	}

	data, err := e.answer(r.Context(), session, req.Query, req.Variables)
	if event, ok := req.Variables["event"].(string); ok && dieAfter != nil && dieAfter(event) {
		e.mu.Lock()
		e.closed[instance] = true
		e.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	if err == nil && strings.Contains(req.Query, "reseed(") && e.onReseed != nil {
		e.onReseed()
	}
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		json.NewEncoder(w).Encode(map[string]any{"data": nil, "errors": []map[string]any{{"message": err.Error()}}})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (e *fakeGQL) answer(ctx context.Context, session, q string, vars map[string]any) (any, error) {
	str := func(k string) string { s, _ := vars[k].(string); return s }
	switch {
	case strings.Contains(q, "setSessionTitle"):
		return map[string]any{"setSessionTitle": nil}, nil
	case strings.Contains(q, "cloud { traceUrl }"):
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.noCloud {
			return nil, fmt.Errorf("no cloud organization configured; `dagger login` to configure your Dagger Cloud organization")
		}
		e.cloudN++
		return map[string]any{"cloud": map[string]any{"traceUrl": "https://dagger.cloud/acme/traces/" + fakeTraceID(session, e.cloudN)}}, nil
	case strings.Contains(q, "{ version }"):
		return map[string]any{"version": cmp.Or(e.version, "fake")}, nil
	case strings.Contains(q, "{ engine { name } }"):
		return map[string]any{"engine": map[string]any{"name": e.version + "-engine"}}, nil
	case strings.Contains(q, "host {"):
		id := fmt.Sprintf("ServiceID:%s:%v:%s", session, vars["port"], str("host"))
		return map[string]any{"host": map[string]any{"service": map[string]any{"id": id}}}, nil
	case strings.Contains(q, "secret(uri:"):
		return map[string]any{"secret": map[string]any{"id": "SecretID:" + str("uri")}}, nil
	case strings.Contains(q, "{ machine }"):
		mach, err := e.factory.Machine(ctx, session)
		if err != nil {
			return nil, err
		}
		edges := []Transition{}
		for from, tos := range mach.Next {
			for _, to := range tos {
				edges = append(edges, Transition{From: from, To: to})
			}
		}
		raw, _ := json.Marshal(map[string]any{"phases": mach.Phases, "transitions": edges, "draftFirst": mach.DraftFirst, "stateVersion": mach.StateVersion})
		return map[string]any{"factory": map[string]any{"machine": string(raw)}}, nil
	case strings.Contains(q, "preflight("):
		return map[string]any{"factory": map[string]any{"preflight": `{"repo":"o/r"}`}}, nil
	case strings.Contains(q, "builderChanges("):
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.noChanges {
			return nil, fmt.Errorf(`Cannot query field "builderChanges" on type "Factory".`)
		}
		return map[string]any{"factory": map[string]any{"builderChanges": `{"files":6,"added":412,"removed":3}`}}, nil
	case strings.Contains(q, "step("):
		e.mu.Lock()
		fail, hold := e.failStep, e.holdSteer
		if hold != nil && strings.Contains(str("event"), `"steer"`) {
			e.held = true
		} else {
			hold = nil
		}
		e.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if fail != "" {
			return nil, fmt.Errorf("%s", fail)
		}
		e.mu.Lock()
		old := e.oldFactory
		e.mu.Unlock()
		if old && strings.Contains(q, "provenance:") {
			// As GraphQL validation refuses it, before anything runs.
			return nil, fmt.Errorf(`Unknown argument "provenance" on field "step" of type "Factory".`)
		}
		raw, err := e.factory.Step(ctx, session, State(str("state")), json.RawMessage(str("event")))
		if err != nil {
			return nil, err
		}
		return map[string]any{"factory": map[string]any{"step": string(raw)}}, nil
	case strings.Contains(q, "spawn("):
		e.mu.Lock()
		e.spawned++
		h := fmt.Sprintf("H%d", e.spawned)
		e.agents[h] = "IDLE"
		e.mu.Unlock()
		// In GraphQL, spawn returns the agent's ID.
		return map[string]any{"llm": map[string]any{"withSystemPrompt": map[string]any{"spawn": "AgentID:" + h}}}, nil
	case strings.Contains(q, "node(id:"):
		if delivery, ok := strings.CutPrefix(str("id"), "MessageID:"); ok {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.failReceipt {
				return nil, fmt.Errorf("receipt unavailable")
			}
			return map[string]any{"node": MessageReceipt{Ref: "#1", Delivery: delivery}}, nil
		}
		h, ok := strings.CutPrefix(str("id"), "AgentID:")
		if !ok {
			return nil, fmt.Errorf("bad ID %q", str("id"))
		}
		return map[string]any{"node": map[string]any{"handle": h}}, nil
	case strings.Contains(q, "agent(handle"):
		h := str("h")
		if m := literalH.FindStringSubmatch(q); m != nil {
			h = m[1]
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		state, ok := e.agents[h]
		if e.lost[h] || !ok && strings.Contains(h, "bogus") {
			return nil, fmt.Errorf("no live agent has handle %q", h)
		}
		if !ok {
			state = "IDLE" // agents the fake factory "spawned"
			if e.failAgents != "" {
				state = "FAILED"
			}
		}
		// As in the engine's GraphQL, the verbs return IDs.
		var a map[string]any
		switch {
		case strings.Contains(q, "snapshot { withModel("):
			a = map[string]any{"snapshot": map[string]any{"withModel": map[string]any{"withReasoningEffort": map[string]string{"id": "snapshot:" + h}}}}
		case strings.Contains(q, "reseed("):
			if str("id") != "snapshot:"+h || state != "IDLE" && state != "FAILED" {
				return nil, fmt.Errorf("unexpected reseed for %s (%s)", h, state)
			}
			a = map[string]any{"reseed": "AgentID:" + h}
		case strings.Contains(q, "uncommitted { isEmpty }"):
			git := map[string]any{"head": map[string]string{"commit": e.builderHead}, "uncommitted": map[string]bool{"isEmpty": !e.dirty}}
			a = map[string]any{"snapshot": map[string]any{"workspace": map[string]any{"git": git}}}
		case strings.Contains(q, "{ error }"):
			a = map[string]any{"error": ""}
			if state == "FAILED" {
				a["error"] = e.failAgents
			}
		case strings.Contains(q, "message(ref:"):
			a = map[string]any{"message": MessageReceipt{Ref: str("ref"), Delivery: "STEERED"}}
		case strings.Contains(q, allMessages+" {"), strings.Contains(q, "messages {"):
			if e.noMessages {
				return nil, fmt.Errorf(`Cannot query field "messages" on type "Agent".`)
			}
			usage := map[string]any{"inputTokens": 10, "outputTokens": 5, "cachedTokenReads": 0, "cachedTokenWrites": 0, "totalTokens": 15}
			zero := map[string]any{"inputTokens": 0, "outputTokens": 0, "cachedTokenReads": 0, "cachedTokenWrites": 0, "totalTokens": 0}
			a = map[string]any{
				"messages": []map[string]any{
					{"role": "SYSTEM", "tokenUsage": zero, "content": []map[string]any{{"kind": "TEXT", "text": "fab probe: never prompted"}}},
					{"role": "ASSISTANT", "tokenUsage": usage, "content": []map[string]any{
						{"kind": "TOOL_CALL", "toolName": "push", "arguments": `{"branch":"b"}`},
						{"kind": "TEXT", "text": "pushed"},
					}},
				},
				"lastReply":  "pushed",
				"tokenUsage": usage,
			}
		case strings.Contains(q, "pause"):
			state = "PAUSED"
			a = map[string]any{"pause": "AgentID:" + h}
		case strings.Contains(q, "send("):
			if e.failSend {
				return nil, fmt.Errorf("send refused")
			}
			if strings.Contains(q, "passive:") && !e.passive {
				return nil, fmt.Errorf(`Unknown argument "passive" on field "send" of type "Agent".`)
			}
			delivery := "STARTED"
			switch state {
			case "PAUSED", "FAILED":
				delivery = "QUEUED"
			case "RUNNING":
				delivery = "STEERED"
			}
			a = map[string]any{"send": "MessageID:" + delivery}
			if e.afterSend != "" {
				state = e.afterSend
			}
		case strings.Contains(q, "{ resume }"):
			if e.failResume {
				return nil, fmt.Errorf("resume refused")
			}
			state = "IDLE"
			a = map[string]any{"resume": "AgentID:" + h}
		case strings.Contains(q, "wait"):
			a = map[string]any{"wait": "AgentID:" + h}
		case strings.Contains(q, "stop"):
			state = "STOPPED"
			a = map[string]any{"stop": "AgentID:" + h}
		default:
			a = map[string]any{"handle": h, "name": "fab-probe", "state": state}
		}
		e.agents[h] = state
		return map[string]any{"agent": a}, nil
	}
	return nil, fmt.Errorf("fake engine: unexpected query %q", q)
}
