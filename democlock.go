package fab

import (
	"errors"
	"net/http"
	"sync"
	"time"
)

// DemoClock times the demo's fake agents and chief turns. Held, it stands
// still, so a turn under test lasts until Settle ends it, however slow the
// machine is. The zero value runs.
type DemoClock struct {
	mu    sync.Mutex
	since time.Time     // when it was held, if it is
	lost  time.Duration // how long it has stood still before that
	ready map[string]time.Time
}

// now is called with c.mu held.
func (c *DemoClock) now() time.Time {
	if !c.since.IsZero() {
		return c.since.Add(-c.lost)
	}
	return time.Now().Add(-c.lost)
}

// Hold stops the clock, or lets it carry on from where it stopped.
func (c *DemoClock) Hold(hold bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case hold && c.since.IsZero():
		c.since = time.Now()
	case !hold && !c.since.IsZero():
		c.lost += time.Since(c.since)
		c.since = time.Time{}
	}
}

// Settle ends what is running under any of the keys (agent handles and
// conversation ids), held or not, and says whether anything was.
func (c *DemoClock) Settle(keys ...string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	any := false
	for _, k := range keys {
		if c.ready[k].After(c.now()) {
			c.ready[k] = time.Time{}
			any = true
		}
	}
	return any
}

// start has key run for d from now.
func (c *DemoClock) start(key string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready == nil {
		c.ready = map[string]time.Time{}
	}
	c.ready[key] = c.now().Add(d)
}

// left is how long key still runs: 0 once it has settled, or if it never
// started, which known tells apart.
func (c *DemoClock) left(key string) (d time.Duration, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, known := c.ready[key]
	return max(0, t.Sub(c.now())), known
}

// demo controls the demo's clock: {"hold": bool} and {"settle": id}, a
// workstream or a conversation. Nothing running under that id is a 409, so
// a test can ask again until the turn it means to end has started.
func (s *server) demo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Hold   *bool
		Settle string
	}
	if !readBody(w, r, &in) {
		return
	}
	if in.Hold != nil {
		s.r.Demo.Hold(*in.Hold)
	}
	if in.Settle != "" {
		keys := []string{in.Settle}
		agents, err := s.st.Agents(r.Context(), in.Settle)
		if err != nil {
			storeError(w, err)
			return
		}
		for _, a := range agents {
			keys = append(keys, a.Handle)
		}
		if !s.r.Demo.Settle(keys...) {
			httpError(w, http.StatusConflict, errors.New("nothing is running there"))
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
