package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"
)

// diffstat is how much a builder at work has changed so far. It is only for
// the owner to watch: read when a page asks, never in the ledger, and nothing
// depends on it.
type diffstat struct {
	Files   int `json:"files"`
	Added   int `json:"added"`
	Removed int `json:"removed"`
}

// changesReader is a Factory that can read one, from the session its builder
// is in. It never opens a session: nil without one, or if its factory can't.
type changesReader interface {
	BuilderChanges(ctx context.Context, ws string, state State, builder string) (*diffstat, error)
}

func (f *EngineFactory) BuilderChanges(ctx context.Context, ws string, state State, builder string) (*diffstat, error) {
	hs, ok := f.Sessions.(heldSessioner)
	if !ok {
		return nil, nil
	}
	c, info, held := hs.HeldSession(ws)
	// No builder works in a housekeeping session, which is always local.
	if !held || info.Housekeeping {
		return nil, nil
	}
	// It reads the base branch, of a private repository too.
	var ctor factoryArgs
	if err := f.account(ctx, c, state, &ctor); err != nil {
		return nil, err
	}
	vars := map[string]any{"state": string(state), "builder": builder}
	maps.Copy(vars, ctor.vars)
	var data map[string]map[string]string
	q := fmt.Sprintf(`query(%s) { %s%s { builderChanges(state: $state, builder: $builder) } }`, strings.Join(append(ctor.decl, "$state: String!", "$builder: String!"), ", "), f.field(), &ctor)
	if err := c.Query(ctx, q, vars, &data); err != nil {
		if strings.Contains(err.Error(), `Cannot query field "builderChanges"`) {
			return nil, nil // the session's factory predates it
		}
		return nil, err
	}
	d := &diffstat{}
	return d, json.Unmarshal([]byte(data[f.field()]["builderChanges"]), d)
}

func (DemoFactory) BuilderChanges(context.Context, string, State, string) (*diffstat, error) {
	return &diffstat{Files: 6, Added: 412, Removed: 3}, nil
}

const (
	diffstatLimit = 30 * time.Second // for one read
	diffstatReuse = 20 * time.Second // of its result, or its failure
)

type diffstatKey struct{ ws, builder string }

type diffstatRead struct {
	done chan struct{} // closed once d and err are set
	d    *diffstat
	err  error
}

// diffstatReads shares each read between the pages that ask for it, while it
// runs and for diffstatReuse after: every one of them asks again whenever the
// workstream changes, and a read works in the session the builder is using.
type diffstatReads struct {
	mu    sync.Mutex
	reads map[diffstatKey]*diffstatRead
}

func (s *diffstatReads) get(ctx context.Context, key diffstatKey, read func(context.Context) (*diffstat, error)) (*diffstat, error) {
	s.mu.Lock()
	cur := s.reads[key]
	if cur == nil {
		cur = &diffstatRead{done: make(chan struct{})}
		if s.reads == nil {
			s.reads = map[diffstatKey]*diffstatRead{}
		}
		s.reads[key] = cur
		forget := func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.reads, key)
		}
		// The page that asked first may close while others wait.
		shared := context.WithoutCancel(ctx)
		go func() {
			ctx, cancel := context.WithTimeout(shared, diffstatLimit)
			defer cancel()
			cur.d, cur.err = read(ctx)
			if cur.d == nil && cur.err == nil {
				forget() // nothing was read: no session is held, or it is too old
			} else {
				time.AfterFunc(diffstatReuse, forget)
			}
			close(cur.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-cur.done:
		return cur.d, cur.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// getDiffstat answers null when no builder is at work.
func (s *server) getDiffstat(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("ws")
	work, state, err := s.st.Workstream(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	agents, err := s.st.Agents(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	builder := ""
	for _, a := range agents {
		if a.Role == "builder" && a.Waiting {
			builder = a.Handle
		}
	}
	var d *diffstat
	reader, ok := s.r.Factory.(changesReader)
	if ok && work.Phase == "build" && builder != "" {
		// Without the session's lock: a page left open must not make an
		// upgrade or an abandon wait. If the session goes, only this fails.
		d, err = s.diffstats.get(ctx, diffstatKey{id, builder}, func(ctx context.Context) (*diffstat, error) {
			return reader.BuilderChanges(ctx, id, State(state), builder)
		})
		if err != nil {
			httpError(w, http.StatusBadGateway, errors.Join(errors.New("cannot read the builder's changes"), err))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"builder": builder, "diffstat": d})
}
