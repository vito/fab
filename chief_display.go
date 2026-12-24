package fab

import (
	"cmp"
	"slices"
	"sync"
	"time"

	common "go.opentelemetry.io/proto/otlp/common/v1"
	logs "go.opentelemetry.io/proto/otlp/logs/v1"
	trace "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// A holder owns exactly one turn. Keep only the current model step, never
// an event history. Step is one-based, for comparison to committed assistant
// messages in this turn. No Dagger identifiers cross the browser boundary.
type displayFrame struct {
	Generation string         `json:"generation,omitempty"`
	Step       int            `json:"step"`
	Blocks     []displayBlock `json:"blocks"`
	Tools      int            `json:"tools"`
	// Set while Dagger summarizes the context. Not part of any step.
	Compaction *displayCompaction `json:"compaction,omitempty"`
}

type displayCompaction struct {
	Mode    string `json:"mode,omitempty"`   // auto or manual
	Before  int64  `json:"before,omitempty"` // estimated tokens in context
	Seconds int64  `json:"seconds"`
}

type displayBlock struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

const (
	maxPhases       = 128
	maxDisplayBytes = 128 << 10
	maxPending      = 1024
)

type displayPhase struct {
	id          string
	start, last uint64
	kind        string
}

// A provider can reuse a prose phase across thinking blocks. Keep matched
// deltas in log order even when their spans arrive in a different order.
type displayDelta struct {
	phase *displayPhase
	at    uint64
	text  string
}

type displayChunk struct {
	trace, id, kind, text string
	at                    uint64
}

type chiefDisplay struct {
	mu                  sync.Mutex
	handle, trace, loop string
	generation          string
	since               uint64
	step                int
	end                 uint64
	phases              []*displayPhase
	deltas              []displayDelta
	size                int
	// The two signals are independently batched. Hold only candidate
	// markdown briefly until we can join it to an allowed span.
	pending      []displayChunk
	pendingBytes int
	// The latest compaction's start, 0 if none, and whether it's over.
	compacting displayCompaction
	compactAt  uint64
	compacted  bool
}

func attr(attrs []*common.KeyValue, key string) *common.AnyValue {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value
		}
	}
	return nil
}

// LogsData and TracesData have the same field 1 as the OTLP/HTTP export
// envelopes. Using the signal types avoids importing collector services,
// gRPC, a telemetry SDK or a trace UI. Ignore unsupported traffic.
func (d *chiefDisplay) ingest(signal string, data []byte) {
	decode := proto.UnmarshalOptions{DiscardUnknown: true, RecursionLimit: 32}
	switch signal {
	case "/v1/traces":
		var batch trace.TracesData
		if decode.Unmarshal(data, &batch) != nil {
			return
		}
		var spans []*trace.Span
		for _, r := range batch.ResourceSpans {
			for _, s := range r.ScopeSpans {
				if s.Scope.GetName() == "dagger.io/core" {
					spans = append(spans, s.Spans...)
				}
			}
		}
		slices.SortStableFunc(spans, func(a, b *trace.Span) int { return cmp.Compare(a.StartTimeUnixNano, b.StartTimeUnixNano) })
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, s := range spans {
			d.span(s)
		}
	case "/v1/logs":
		var batch logs.LogsData
		if decode.Unmarshal(data, &batch) != nil {
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, r := range batch.ResourceLogs {
			for _, s := range r.ScopeLogs {
				if s.Scope.GetName() == "dagger.io/core" {
					for _, l := range s.LogRecords {
						d.log(l)
					}
				}
			}
		}
	}
}

// Called under mu. OTLP can still deliver the previous loop's start,
// exception and chunks after a reset. Only bind a loop begun since failure.
func (d *chiefDisplay) retry(generation string, since uint64, next int) {
	d.generation, d.since, d.step = generation, since, next
	d.trace, d.loop, d.end = "", "", 0
	d.phases, d.deltas, d.size = nil, nil, 0
	d.pending, d.pendingBytes = nil, 0
	d.compactAt = 0
}

// The marker and everything shown are set at the start. However it ends, it
// is over: only the committed history says whether it replaced anything.
// Batches can repeat a start after its end, or after a later compaction.
func (d *chiefDisplay) compaction(s *trace.Span) {
	if s.StartTimeUnixNano < d.compactAt || (d.trace != "" && d.trace != string(s.TraceId)) {
		return
	}
	if s.StartTimeUnixNano > d.compactAt {
		d.compactAt, d.compacted = s.StartTimeUnixNano, s.StartTimeUnixNano < d.phasesStart()
		d.compacting = displayCompaction{
			Mode:   attr(s.Attributes, "dagger.io/llm.compaction.mode").GetStringValue(),
			Before: attr(s.Attributes, "dagger.io/llm.compaction.before").GetIntValue(),
		}
	}
	if s.EndTimeUnixNano >= s.StartTimeUnixNano {
		d.compacted = true
	}
}

func (d *chiefDisplay) span(s *trace.Span) {
	if s.StartTimeUnixNano < d.since {
		return
	}
	a := s.Attributes
	if d.handle == "" || attr(a, "gen_ai.agent.id").GetStringValue() != d.handle || len(s.TraceId) != 16 || len(s.SpanId) != 8 || s.StartTimeUnixNano == 0 {
		return
	}
	if attr(a, "dagger.io/llm.compaction").GetBoolValue() {
		d.compaction(s)
		return
	}
	if d.loop == "" && attr(a, "dagger.io/agent").GetBoolValue() && attr(a, "dagger.io/agent.id").GetStringValue() == d.handle {
		d.trace, d.loop = string(s.TraceId), string(s.SpanId)
		return
	}
	if d.trace != string(s.TraceId) || attr(a, "dagger.io/llm.role").GetStringValue() != "assistant" ||
		attr(a, "dagger.io/llm.call.digest").GetStringValue() == "" || attr(a, "dagger.io/ui.internal").GetBoolValue() {
		return
	}
	// core/llm_display.go: prose and thinking are direct children of
	// the agent loop. Tool phases can hang off the last prose phase.
	parent := string(s.ParentSpanId)
	kind := ""
	if attr(a, "dagger.io/llm.tool").GetStringValue() != "" {
		if parent != d.loop && d.phase(parent) == nil {
			return
		}
		kind = "tool"
	} else if parent == d.loop && attr(a, "dagger.io/ui.message").GetStringValue() == "received" {
		thinking := attr(a, "llm.thinking").GetBoolValue()
		if s.Name == "LLM response" && !thinking {
			kind = "TEXT"
		}
		if s.Name == "thinking" && thinking {
			kind = "THINKING"
		}
	}
	if kind == "" {
		return
	}

	// A step's phases all start before any of them end (including
	// parallel tool calls). The next step starts after all of them end.
	// The digest changes at materialization, and fast spans can be
	// coalesced to just the end export, so don't count distinct digests.
	if d.step == 0 || (d.end != 0 && s.StartTimeUnixNano > d.end) {
		d.step++
		d.phases, d.deltas, d.size, d.end = nil, nil, 0, 0
	}
	if s.StartTimeUnixNano < d.phasesStart() {
		return
	}
	// The next request only starts once a compaction is over, even if the
	// end of its span was dropped.
	if s.StartTimeUnixNano > d.compactAt {
		d.compacted = true
	}
	// Abort records exceptions on failed display phases. A provider
	// retry isn't a new assistant message. Don't guess at alignment.
	if slices.ContainsFunc(s.Events, func(e *trace.Span_Event) bool { return e.Name == "exception" }) {
		d.handle, d.phases, d.pending, d.deltas = "", nil, nil, nil
		return
	}
	if s.EndTimeUnixNano >= s.StartTimeUnixNano {
		d.end = max(d.end, s.EndTimeUnixNano)
	}
	id := string(s.SpanId)
	if d.phase(id) != nil || len(d.phases) >= maxPhases {
		return
	}
	p := &displayPhase{id: id, start: s.StartTimeUnixNano, kind: kind}
	d.phases = append(d.phases, p)
	d.pending = slices.DeleteFunc(d.pending, func(c displayChunk) bool {
		if c.trace != d.trace || c.at < d.phasesStart() || c.id == id {
			if c.trace == d.trace && c.id == id {
				d.append(p, c)
			}
			d.pendingBytes -= len(c.text)
			return true
		}
		return false
	})
}

func (d *chiefDisplay) phasesStart() uint64 {
	if len(d.phases) == 0 {
		return 0
	}
	return d.phases[0].start
}

func (d *chiefDisplay) phase(id string) *displayPhase {
	for _, p := range d.phases {
		if p.id == id {
			return p
		}
	}
	return nil
}

func (d *chiefDisplay) log(l *logs.LogRecord) {
	a := l.Attributes
	text := l.Body.GetStringValue()
	if d.handle == "" || len(l.TraceId) != 16 || len(l.SpanId) != 8 || (d.trace != "" && d.trace != string(l.TraceId)) ||
		text == "" || l.TimeUnixNano < max(d.since, d.phasesStart()) || attr(a, "dagger.io/content.type").GetStringValue() != "text/markdown" ||
		attr(a, "dagger.io/logs.verbose").GetBoolValue() || attr(a, "dagger.io/logs.global").GetBoolValue() {
		return
	}
	// NewWriter (response) has no stream. Thinking uses SpanStdio
	// stdout with an explicit marker. Prompts and stderr use neither.
	kind := "TEXT"
	stream := attr(a, "stdio.stream")
	if attr(a, "llm.thinking").GetBoolValue() && stream.GetIntValue() == 1 {
		kind = "THINKING"
	} else if stream != nil || attr(a, "llm.thinking") != nil {
		return
	}
	c := displayChunk{string(l.TraceId), string(l.SpanId), kind, text, l.TimeUnixNano}
	if p := d.phase(c.id); p != nil {
		d.append(p, c)
	} else if len(d.pending) < maxPending && d.pendingBytes+len(text) <= maxDisplayBytes {
		d.pending = append(d.pending, c)
		d.pendingBytes += len(text)
	}
}

func (d *chiefDisplay) append(p *displayPhase, c displayChunk) {
	if p.kind != c.kind || c.at < p.start || c.at <= p.last || d.size+len(c.text) > maxDisplayBytes {
		return
	}
	if len(d.deltas) >= 16<<10 {
		return
	}
	p.last = c.at
	i, _ := slices.BinarySearchFunc(d.deltas, c.at, func(delta displayDelta, at uint64) int { return cmp.Compare(delta.at, at) })
	d.deltas = slices.Insert(d.deltas, i, displayDelta{p, c.at, c.text})
	d.size += len(c.text)
}

func (d *chiefDisplay) snapshot() displayFrame {
	d.mu.Lock()
	defer d.mu.Unlock()
	f := displayFrame{Generation: d.generation, Step: d.step, Blocks: []displayBlock{}}
	for _, p := range d.phases {
		if p.kind == "tool" {
			f.Tools++
		}
	}
	if d.compactAt != 0 && !d.compacted {
		c := d.compacting
		c.Seconds = max(0, int64(time.Since(time.Unix(0, int64(d.compactAt))).Seconds()))
		f.Compaction = &c
	}
	var text []byte
	for i, delta := range d.deltas {
		text = append(text, delta.text...)
		if i+1 == len(d.deltas) || d.deltas[i+1].phase != delta.phase {
			f.Blocks = append(f.Blocks, displayBlock{delta.phase.kind, string(text)})
			text = text[:0]
			if len(f.Blocks) == maxPhases {
				break
			}
		}
	}
	return f
}
