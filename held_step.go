package fab

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
)

// The unit of resumption is one factory selection, including its sends.
// Only the holder makes that selection. A serve can disappear even between
// spawn and registration, or between a send and ApplyStep: the next serve
// joins the same call or reads its receipt. No lookup by agent name, no
// second event queue. The per-workstream worker commits N before sending
// N+1, so the holder needs at most one receipt.
const heldStepsSchema = `
CREATE TABLE IF NOT EXISTS held_steps (
    ws TEXT PRIMARY KEY,
    seq INTEGER NOT NULL UNIQUE,
    holder TEXT NOT NULL,
    nonce TEXT NOT NULL UNIQUE,
    trace TEXT NOT NULL,
    input BLOB
);
CREATE TRIGGER IF NOT EXISTS finish_held_step AFTER INSERT ON steps BEGIN
    DELETE FROM held_steps WHERE seq=NEW.event_seq;
END;`

type stepInput struct {
	Seq               int64
	Retry             int64 `json:",omitempty"` // owner confirmation, never a transport retry
	State             State
	Event, Provenance json.RawMessage
	Module, FabHost   string
	FabPort           int
}

type stepReceipt struct {
	Result  string
	Failure string
	Setup   bool // no step dispatched: safe to try the same input again
}

type flight struct {
	seq, retry int64
	input      []byte
	done       chan struct{}
	receipt    stepReceipt
}

type localSession struct{ client *Client }

func (s localSession) Session(context.Context, string) (*Client, error) { return s.client, nil }
func (s localSession) Release(string)                                   {}

func serveSteps(ctx context.Context, info *HolderInfo, c *Client) (func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	info.StepPort, info.StepKey = ln.Addr().(*net.TCPAddr).Port, rand.Text()
	key, ws := info.StepKey, info.Name
	var mu sync.Mutex
	var last *flight
	var factory *EngineFactory
	lifetime, cancel := context.WithCancel(ctx)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Held-Step") != key {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodDelete {
			// Only deletion closes admission. Serialize with dispatch so an
			// already sent but delayed POST cannot race cleanup.
			mu.Lock()
			cancel()
			f := last
			mu.Unlock()
			if f != nil {
				<-f.done
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		var input json.RawMessage
		var in stepInput
		if json.NewDecoder(r.Body).Decode(&input) != nil || json.Unmarshal(input, &in) != nil || in.Seq < 1 {
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		if lifetime.Err() != nil {
			mu.Unlock()
			w.WriteHeader(410)
			return
		}
		start := last == nil
		if last != nil {
			select {
			case <-last.done:
				start = in.Seq > last.seq || (in.Seq == last.seq && in.Retry > last.retry) || (last.receipt.Setup && bytes.Equal(input, last.input))
			default: // only exact joins are admitted below
			}
		}
		if start {
			if factory == nil || factory.Module != in.Module || factory.FabHost != in.FabHost || factory.FabPort != in.FabPort {
				factory = &EngineFactory{Sessions: localSession{c}, Module: in.Module, FabHost: in.FabHost, FabPort: in.FabPort}
			}
			last = &flight{seq: in.Seq, retry: in.Retry, input: input, done: make(chan struct{})}
			go func(f *flight) {
				defer close(f.done)
				call := lifetime // never the lifetime of the HTTP connection
				// Resolve and cache the tunnel before crossing the effect
				// boundary. Failure here cannot have sent the steer.
				if in.FabPort != 0 {
					if _, err := factory.fab(call, c); err != nil {
						f.receipt = stepReceipt{Setup: true, Failure: err.Error()}
						return
					}
				}
				if len(in.Provenance) > 0 && string(in.Provenance) != "null" {
					call = WithProvenance(call, in.Provenance)
				}
				raw, err := factory.Step(call, ws, in.State, in.Event)
				if err != nil {
					// Even an ambiguous engine error is a receipt, not
					// permission to repeat possibly delivered effects.
					f.receipt.Failure = err.Error()
				} else {
					f.receipt.Result = string(raw)
				}
			}(last)
		}
		f := last
		mu.Unlock()
		if !bytes.Equal(input, f.input) {
			w.WriteHeader(409)
			return
		}
		select {
		case <-r.Context().Done():
		case <-f.done:
			writeJSON(w, 200, f.receipt)
		}
	})}
	go srv.Serve(ln)
	return func() { cancel(); srv.Close() }, nil
}

func (info HolderInfo) cancelSelection(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, fmt.Sprintf("http://127.0.0.1:%d/", info.StepPort), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Held-Step", info.StepKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("cancel held selection: %s", resp.Status)
	}
	return nil
}

var errUnknownStep = errors.New("held step outcome unknown")
var errSelectionClosed = fmt.Errorf("%w: holder closed to new steps", errUnknownStep)
var errAwaitConfirmation = errors.New("held step awaiting owner confirmation")

// Keep the original event first in the queue. Neither a queued tick nor
// the next server can get past it until the owner authorizes replay.
func (s *Store) pauseSelection(ctx context.Context, ev Event, phase, cause string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := "held-" + rand.Text()
	text := fmt.Sprintf("The %s %s (event %d) lost its result. It may already have sent a message or changed a PR. Check Activity, transcripts and GitHub. Leave this unanswered to keep the queue paused, or explicitly retry the original step if safe. %s", phase, ev.Kind, ev.Seq, truncate(cause, 500))
	_, err = tx.ExecContext(ctx, `INSERT INTO questions(ws,key,kind,text,options,design,asked_at) VALUES(?,?,'held-retry',?,'["Retry original step"]',1,?)`, ev.WS, key, text, now())
	if err != nil {
		return err
	}
	if err = addFeed(ctx, tx, ev.WS, "question.asked", map[string]string{"id": questionID(ev.WS, key), "key": key, "kind": "held-retry", "text": text}); err != nil {
		return err
	}
	return tx.Commit()
}

// Pin the holder before StepStarted fences delivery submissions. Don't
// send until the exact input (including private writer) is durable.
func (s *Store) reserveStep(ctx context.Context, ev Event, info HolderInfo) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO held_steps(ws,seq,holder,nonce,trace) VALUES(?,?,?,?,?)
		ON CONFLICT(seq) DO NOTHING`, ev.WS, ev.Seq, info.StepKey, "held-"+rand.Text(), info.TraceID)
	return err
}

func (s *Store) joinStep(ctx context.Context, ev *Event, info HolderInfo, factory *EngineFactory, state State, event json.RawMessage) (json.RawMessage, error) {
	prov, _ := provenanceOf(ctx)
	input, err := json.Marshal(stepInput{Seq: ev.Seq, State: state, Event: event, Provenance: prov, Module: factory.Module, FabHost: factory.FabHost, FabPort: factory.FabPort})
	if err != nil {
		return nil, err
	}
	var holder, nonce string
	var retry int64
	err = s.db.QueryRowContext(ctx, `UPDATE held_steps SET input=coalesce(input,?1) WHERE ws=?2 AND seq=?3
		RETURNING holder,nonce,input,(SELECT coalesce(max(n),0) FROM questions WHERE ws=?2 AND kind='held-retry' AND answer IS NOT NULL)`, input, ev.WS, ev.Seq).Scan(&holder, &nonce, &input, &retry)
	if err != nil {
		return nil, err
	}
	var in stepInput
	if err = json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	if holder != info.StepKey || !sameJSON(string(state), string(in.State)) {
		return nil, fmt.Errorf("%w: lost session or assignment", errUnknownStep)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(in.Event, &fields); err != nil {
		return nil, err
	}
	if err = json.Unmarshal(fields["writer"], &ev.writer); err != nil {
		return nil, err
	}
	in.Retry = retry
	fields["reviewNonce"], _ = json.Marshal(nonce)
	in.Event, _ = json.Marshal(fields)
	input, err = json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/", info.StepPort), bytes.NewReader(input))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Held-Step", holder)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusGone {
		return nil, errSelectionClosed
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("join held step %d: %s", ev.Seq, resp.Status)
	}
	var receipt stepReceipt
	if err = json.NewDecoder(resp.Body).Decode(&receipt); err != nil {
		return nil, err
	}
	if receipt.Setup {
		return nil, errors.New(receipt.Failure)
	}
	// Even a GraphQL error may come from a resolver that ran effects.
	if receipt.Failure != "" {
		return nil, fmt.Errorf("%w: %s", errUnknownStep, receipt.Failure)
	}
	return json.RawMessage(receipt.Result), nil
}
