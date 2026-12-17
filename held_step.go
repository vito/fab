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
	State             State
	Event, Provenance json.RawMessage
	Module, FabHost   string
	FabPort           int
}

type stepReceipt struct {
	Result  string
	Failure string
}

type flight struct {
	seq     int64
	input   []byte
	done    chan struct{}
	receipt stepReceipt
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
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("X-Held-Step") != key {
			http.NotFound(w, r)
			return
		}
		var input json.RawMessage
		var in stepInput
		if json.NewDecoder(r.Body).Decode(&input) != nil || json.Unmarshal(input, &in) != nil || in.Seq < 1 {
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		if last == nil || in.Seq > last.seq {
			if last != nil {
				select {
				case <-last.done:
				default:
					mu.Unlock()
					w.WriteHeader(409)
					return
				}
			}
			last = &flight{seq: in.Seq, input: input, done: make(chan struct{})}
			go func(f *flight) {
				defer close(f.done)
				factory := EngineFactory{Sessions: localSession{c}, Module: in.Module, FabHost: in.FabHost, FabPort: in.FabPort}
				call := ctx // never the lifetime of the HTTP connection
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
	return func() { srv.Close() }, nil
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
	err = s.db.QueryRowContext(ctx, `UPDATE held_steps SET input=coalesce(input,?) WHERE ws=? AND seq=? RETURNING holder,nonce,input`, input, ev.WS, ev.Seq).Scan(&holder, &nonce, &input)
	if err != nil {
		return nil, err
	}
	var in stepInput
	if err = json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	if holder != info.StepKey || !sameJSON(string(state), string(in.State)) {
		return nil, GraphQLErrors{{Message: "held step lost its session or assignment; check effects before retrying"}}
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(in.Event, &fields); err != nil {
		return nil, err
	}
	if err = json.Unmarshal(fields["writer"], &ev.writer); err != nil {
		return nil, err
	}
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
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("join held step %d: %s", ev.Seq, resp.Status)
	}
	var receipt stepReceipt
	if err = json.NewDecoder(resp.Body).Decode(&receipt); err != nil {
		return nil, err
	}
	if receipt.Failure != "" {
		return nil, GraphQLErrors{{Message: receipt.Failure}}
	}
	if receipt.Result == "" {
		return nil, errors.New("empty held step receipt")
	}
	return json.RawMessage(receipt.Result), nil
}
