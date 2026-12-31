package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// diffstat is how much a builder at work has changed so far. It is only for
// the owner to watch: read when a page asks, stored nowhere, and nothing
// depends on it.
type diffstat struct {
	Files   int `json:"files"`
	Added   int `json:"added"`
	Removed int `json:"removed"`
}

// changesReader is a Factory that can read one, from the session its builder
// is in. It never opens a session: nil without one.
type changesReader interface {
	BuilderChanges(ctx context.Context, ws string, state State, builder string) (*diffstat, error)
}

func (f *EngineFactory) BuilderChanges(ctx context.Context, ws string, state State, builder string) (*diffstat, error) {
	hs, ok := f.Sessions.(heldSessioner)
	if !ok {
		return nil, nil
	}
	c, _, held := hs.HeldSession(ws)
	if !held {
		return nil, nil
	}
	var data map[string]map[string]string
	q := fmt.Sprintf(`query($state: String!, $builder: String!) { %s { builderChanges(state: $state, builder: $builder) } }`, f.field())
	if err := c.Query(ctx, q, map[string]any{"state": string(state), "builder": builder}, &data); err != nil {
		return nil, err
	}
	d := &diffstat{}
	return d, json.Unmarshal([]byte(data[f.field()]["builderChanges"]), d)
}

func (DemoFactory) BuilderChanges(context.Context, string, State, string) (*diffstat, error) {
	return &diffstat{Files: 6, Added: 412, Removed: 3}, nil
}

// getDiffstat answers null when no builder is at work.
func (s *server) getDiffstat(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id := r.PathValue("ws")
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
		if d, err = reader.BuilderChanges(ctx, id, State(state), builder); err != nil {
			httpError(w, http.StatusBadGateway, errors.Join(errors.New("cannot read the builder's changes"), err))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"builder": builder, "diffstat": d})
}
