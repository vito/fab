package fab

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
)

// A single-slot receipt in the process that owns the session. The runner
// serializes events in increasing seq order and never submits a later one
// until the previous result is committed. A dropped connection (including
// a dead serve) therefore needs only the last call. No watches, ledger
// access, policy or chaining here. Even a transport error is a receipt:
// never send a possibly accepted request to Dagger a second time.
type dispatchSlot struct {
	mu   sync.Mutex
	seq  int64
	data json.RawMessage
	err  error
}

func (s *dispatchSlot) run(seq int64, call func(*json.RawMessage) error) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq < s.seq {
		return nil, errors.New("obsolete dispatch")
	}
	if seq > s.seq {
		s.seq, s.data, s.err = seq, nil, errors.New("dispatch interrupted")
		s.err = call(&s.data)
	}
	return s.data, s.err
}

func serveDispatch(ctx context.Context, c *Client, info *HolderInfo) (func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	info.DispatchPort = ln.Addr().(*net.TCPAddr).Port
	var slot dispatchSlot
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{seq}/query", func(w http.ResponseWriter, r *http.Request) {
		user, _, ok := r.BasicAuth()
		if !ok || user != c.Token || c.Token == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var q struct {
			Query     string
			Variables map[string]any
		}
		seq, err := strconv.ParseInt(r.PathValue("seq"), 10, 64)
		if err != nil || seq <= 0 || json.NewDecoder(r.Body).Decode(&q) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		data, err := slot.run(seq, func(out *json.RawMessage) error {
			return c.Query(ctx, q.Query, q.Variables, out) // holder, not request lifetime
		})
		if err != nil {
			// Even a GraphQL error could follow a spawn. Don't let
			// FailStep consume the event and a later tick redispatch it.
			// Distinguish a definitive error receipt from losing this
			// HTTP response (in which case serve must still rejoin).
			writeJSON(w, 200, map[string]any{"errors": GraphQLErrors{{Message: err.Error()}}})
			return
		}
		writeJSON(w, 200, map[string]any{"data": data})
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	return func() { srv.Close() }, nil
}

// Pin the private input (especially a replacement's writer grant) before
// dispatch. Never transfer a pending call to a new session. Legacy steps
// still use step_started_at and interrupted-session retirement.
const dispatchSchema = `
CREATE TABLE IF NOT EXISTS dispatches (
    seq INTEGER PRIMARY KEY,
    session TEXT NOT NULL,
    input TEXT NOT NULL
);
CREATE TRIGGER IF NOT EXISTS dispatch_committed AFTER INSERT ON steps BEGIN
    DELETE FROM dispatches WHERE seq = NEW.event_seq;
END;
CREATE TRIGGER IF NOT EXISTS dispatch_deleted AFTER DELETE ON events BEGIN
    DELETE FROM dispatches WHERE seq = OLD.seq;
END;`

type dispatchKey struct{}

var errExactChoice = errors.New("choose an offered option exactly, or preview Abandon; other text can't authorize this. Steer to instruct the builder")

// Only the loss of the pinned session or a terminal receipt from that
// session can retire a dispatch. Transport failures must keep joining it.
var errDispatchLost = errors.New("dispatch outcome unknown")

func (r *Runner) uncertainStep(ctx context.Context, ev Event, state State) (json.RawMessage, error) {
	var holder string
	if err := r.Store.db.QueryRowContext(ctx, `SELECT session FROM dispatches WHERE seq=?`, ev.Seq).Scan(&holder); err != nil {
		return nil, err
	}
	// Never copy raw GraphQL diagnostics (which can contain private
	// capabilities) into public state or the question.
	msg := fmt.Sprintf("Event %d (%s), holder %.12s: %s. Inspect the journal, agent activity and remote first. Retry authorizes a new attempt and could repeat a send or write. Otherwise steer with the confirmed outcome or abandon.", ev.Seq, ev.Kind, holder, errDispatchLost)
	body, _ := json.Marshal(map[string]string{"kind": "dispatch-lost", "error": msg, "original": string(ev.Body)})
	return r.Factory.Step(ctx, ev.WS, state, body)
}

// pureStep reports whether stepping an event of kind is a pure fold over
// state: a change of route, or a settlement or idle tick of a running gate.
// With no effect to be unsure of, it can run again until ApplyStep wins.
func pureStep(kind string, state State) bool {
	var s struct{ GateWork *struct{ Again bool } }
	if kind == "stages" {
		return true
	}
	return json.Unmarshal(state, &s) == nil && s.GateWork != nil &&
		(kind == "agent-settled" || kind == "tick" && !s.GateWork.Again)
}

func (r *Runner) startStep(ctx context.Context, ev *Event, state State, body json.RawMessage) (context.Context, json.RawMessage, error) {
	if ev.Kind == "stages" {
		// A pure change of route, repeated safely after a restart. Never
		// mark it started: that would end an interrupted step's session,
		// and with it a builder this must not disturb.
		input, err := r.Store.withReviewJournal(ctx, ev.WS, state, body)
		return ctx, input, err
	}
	h, ok := r.Sessions.(heldSessioner)
	_, engine := r.Factory.(*EngineFactory)
	legacy := func() (context.Context, json.RawMessage, error) {
		// Close the submission window before taking the delivery snapshot.
		if err := r.Store.StepStarted(ctx, ev.Seq); err != nil {
			return ctx, nil, err
		}
		input, err := r.Store.deliveryEvent(ctx, ev, state, body)
		return ctx, input, err
	}
	// A Retry of an uncertain steer can itself send to the builder.
	fields, err := state.fields()
	if err != nil {
		return ctx, nil, err
	}
	recovering := fields.Workstream.Phase == "failed" && len(fields.Questions) == 1 && fields.Questions[0].Kind == "dispatch-lost"
	if !ok || !engine || (!recovering && fields.Workstream.Phase != "gate" && fields.Workstream.Phase != "deliver") {
		return legacy()
	}
	c, info, held := h.HeldSession(ev.WS)
	if !held {
		return ctx, nil, errors.New("no session for dispatch")
	}
	var gate struct{ GateWork *struct{ Run string } }
	if err := json.Unmarshal(state, &gate); err != nil {
		return ctx, nil, err
	}
	// Don't involve the holder or mark these as legacy interrupted steps.
	// Recompute on restart.
	if pureStep(ev.Kind, state) {
		return ctx, body, nil
	}
	if info.DispatchPort == 0 {
		var pending bool
		if err := r.Store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dispatches WHERE seq=?)`, ev.Seq).Scan(&pending); err != nil {
			return ctx, nil, err
		}
		if pending {
			return ctx, nil, errDispatchLost
		}
		return legacy()
	}
	// Pin the session first. Only then mark the step busy: a replacement
	// builder or reporter may need its grant before the receipt commits.
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(c.Token)))
	var saved, pinnedBody string
	err = r.Store.db.QueryRowContext(ctx, `INSERT INTO dispatches(seq,session,input) VALUES(?,?,'')
		ON CONFLICT(seq) DO UPDATE SET seq=excluded.seq RETURNING session,input`, ev.Seq, id).Scan(&saved, &pinnedBody)
	if err != nil {
		return ctx, nil, err
	}
	if saved != id {
		return ctx, nil, errDispatchLost
	}
	if pinnedBody == "" {
		_, body, err = legacy()
		if err != nil {
			return ctx, nil, err
		}
		if g := gate.GateWork; g != nil {
			var keys string
			var input map[string]json.RawMessage
			if err := r.Store.db.QueryRowContext(ctx, `SELECT grants FROM reviews WHERE ws=? AND run=?`, ev.WS, g.Run).Scan(&keys); err != nil {
				return ctx, nil, err
			}
			if err := json.Unmarshal(body, &input); err != nil {
				return ctx, nil, err
			}
			input["reviewGrants"], _ = json.Marshal(keys)
			body, _ = json.Marshal(input)
		}
		if _, err := r.Store.db.ExecContext(ctx, `UPDATE dispatches SET input=? WHERE seq=?`, string(body), ev.Seq); err != nil {
			return ctx, nil, err
		}
	} else {
		body = json.RawMessage(pinnedBody)
	}
	var pinned struct{ Writer string }
	if err := json.Unmarshal(body, &pinned); err != nil {
		return ctx, nil, err
	}
	ev.writer = pinned.Writer
	client := &Client{BaseURL: fmt.Sprintf("http://127.0.0.1:%d/%d", info.DispatchPort, ev.Seq), Token: c.Token}
	return context.WithValue(ctx, dispatchKey{}, client), body, nil
}
