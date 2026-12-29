package fab

import (
	"context"
	"encoding/json"
	"log"
	"time"
)

// Provenance is what fab knows of where a workstream's work happened, as
// the factory's step(provenance:) takes it (JSON) and fab's API serves it:
// the Dagger Cloud org links go to, the traces of the workstream's own
// sessions (one per session: they are released and reopened), and its
// agents, each in the trace of the session it was spawned in.
type Provenance struct {
	Cloud *CloudLinks `json:"cloud"`
	// FabURL is always null: fab is private, and nothing it hands the
	// factory (pull requests, say) links to it.
	FabURL *string           `json:"fabUrl"`
	Traces []ProvenanceTrace `json:"traces"`
	Agents []ProvenanceAgent `json:"agents"`
}

// ProvenanceTrace is a session's trace. URL is its Cloud link, "" without
// a Cloud org.
type ProvenanceTrace struct {
	TraceID   string    `json:"traceId"`
	Title     string    `json:"title"`
	StartedAt time.Time `json:"startedAt"`
	URL       string    `json:"url"`
}

// ProvenanceAgent is an agent and where it lives. Role is builder, gate,
// deliver, report or other; a gate sub-agent's name is r<N>/<name>. SpanID
// (its loop span) is left out while the engine can't say it. URL is its
// transcript's link (CloudLinks.Agent), which needs no span.
type ProvenanceAgent struct {
	Handle  string `json:"handle"`
	Name    string `json:"name"`
	Role    string `json:"role"`
	TraceID string `json:"traceId"`
	SpanID  string `json:"spanId,omitempty"`
	URL     string `json:"url"`
}

// provenanceRoles are the roles Provenance names; anything else is other.
var provenanceRoles = map[string]bool{"builder": true, "gate": true, "deliver": true, "report": true}

// Provenance is ws's provenance as of now.
func (r *Runner) Provenance(ctx context.Context, ws string) (Provenance, error) {
	p := Provenance{Cloud: r.cloudLinks(), Traces: []ProvenanceTrace{}, Agents: []ProvenanceAgent{}}
	var links CloudLinks
	if p.Cloud != nil {
		links = *p.Cloud
	}
	sessions, err := r.Store.WSSessions(ctx, ws)
	if err != nil {
		return p, err
	}
	seen := map[string]bool{}
	for _, s := range sessions {
		// Housekeeping sessions are spans of fab's own trace, not the
		// workstream's.
		if s.Housekeeping || s.TraceID == "" || seen[s.TraceID] {
			continue
		}
		seen[s.TraceID] = true
		p.Traces = append(p.Traces, ProvenanceTrace{TraceID: s.TraceID, Title: "fab: " + ws, StartedAt: s.StartedAt, URL: links.Trace(s.TraceID, "")})
	}
	agents, err := r.Store.Agents(ctx, ws)
	if err != nil {
		return p, err
	}
	for _, a := range agents {
		role := a.Role
		if !provenanceRoles[role] {
			role = "other"
		}
		name := a.Name
		if name == "" {
			name = a.Role
		}
		p.Agents = append(p.Agents, ProvenanceAgent{Handle: a.Handle, Name: name, Role: role, TraceID: a.TraceID, SpanID: a.SpanID, URL: links.Agent(a.TraceID, a.Handle)})
	}
	return p, nil
}

// cloudLinks are the Cloud settings in force, or nil without an org.
func (r *Runner) cloudLinks() *CloudLinks {
	l := r.Cloud.Links()
	if l.Org == "" {
		return nil
	}
	return &l
}

// noteSession records the session ws holds now, if its Sessions can say
// (see Store.NoteSession), and returns its trace ("" if unknown).
func (r *Runner) noteSession(ctx context.Context, ws string) string {
	hs, ok := r.Sessions.(heldSessioner)
	if !ok {
		return ""
	}
	_, info, held := hs.HeldSession(ws)
	if !held {
		return ""
	}
	if info.CloudURL != "" {
		r.Cloud.Learn(info.CloudURL)
	}
	if err := r.Store.NoteSession(ctx, ws, info); err != nil {
		log.Printf("%s: record its session: %v", ws, err)
	}
	return info.TraceID
}

// endGoneSessions records the end of every workstream session not held now
// (stopped with an earlier fab, `--stop-holders`, or a holder that died),
// if the Sessions can say which are held.
func (r *Runner) endGoneSessions(ctx context.Context) {
	hn, ok := r.Sessions.(heldNamer)
	if !ok {
		return
	}
	if err := r.Store.EndSessionsExcept(ctx, hn.HeldNames); err != nil {
		log.Printf("record ended sessions: %v", err)
	}
}

// release ends ws's session, and records that it did.
func (r *Runner) release(ctx context.Context, ws string) {
	r.Sessions.Release(ws)
	if err := r.Store.EndSessions(context.WithoutCancel(ctx), ws); err != nil {
		log.Printf("%s: record its session's end: %v", ws, err)
	}
}

// retireClosed ends ws's holder if the engine has closed its session, so the
// next attempt opens another: the holder's process doesn't notice. It asks
// the very session it would end, and reports whether that one is gone. No
// answer in time isn't a yes.
func (r *Runner) retireClosed(ctx context.Context, ws string) bool {
	hs, ok := r.Sessions.(heldSessioner)
	if !ok {
		return false
	}
	c, info, held := hs.HeldSession(ws)
	if !held {
		return true
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !sessionClosed(c.Query(qctx, `{ version }`, nil, nil)) {
		return false
	}
	log.Printf("%s: the engine closed its session: retiring holder pid %d", ws, info.PID)
	r.release(ctx, ws)
	if f, ok := r.Factory.(*EngineFactory); ok {
		f.forgetSession(ws, c) // another session may get its port
	}
	return true
}

// provenanceJSON is ws's provenance as step(provenance:) takes it, or nil.
func (r *Runner) provenanceJSON(ctx context.Context, ws string) json.RawMessage {
	p, err := r.Provenance(ctx, ws)
	if err != nil {
		log.Printf("%s: provenance: %v", ws, err)
		return nil
	}
	raw, _ := json.Marshal(p)
	return raw
}

// controlCtx says that what is recorded under ctx happened in fab's own
// session (a message fab sent an agent from it), if fab knows its trace.
func (r *Runner) controlCtx(ctx context.Context) context.Context {
	if r.ControlTrace == "" {
		return ctx
	}
	return WithTrace(ctx, r.ControlTrace, "")
}
