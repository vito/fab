package fab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	common "go.opentelemetry.io/proto/otlp/common/v1"
	trace "go.opentelemetry.io/proto/otlp/trace/v1"
)

func fullHistory(t *testing.T, raw string) []engineMessage {
	t.Helper()
	var messages []engineMessage
	if err := json.Unmarshal([]byte(raw), &messages); err != nil {
		t.Fatal(err)
	}
	return messages
}

// What Dagger sends next: the last summary, then all it hasn't replaced.
func activeContext(messages []engineMessage) []string {
	var summary string
	var active []string
	for _, m := range messages {
		b := m.Content[0]
		if m.Role == summaryRole {
			summary = "USER " + summaryHeader + b.Text
		} else if !m.Compacted {
			active = append(active, m.Role+" "+b.Text+b.CallID)
		}
	}
	return append([]string{summary}, active...)
}

func seedLines(seed []AgentMessage) []string {
	var lines []string
	for _, m := range seed {
		lines = append(lines, m.Role+" "+m.Blocks[0].Text+m.Blocks[0].CallID)
	}
	return lines
}

// Two compactions land between a saved first step and the next read. The
// active context is then shorter than what's saved.
func TestChiefCompactedMidTurn(t *testing.T) {
	const history = `[
 {"role":"USER","content":[{"kind":"TEXT","text":"check"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TOOL_CALL","toolName":"brief","callId":"1"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TOOL_RESULT","callId":"1"}]},
 {"role":"SUMMARY","compacted":true,"content":[{"kind":"TEXT","text":"include totals"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TOOL_CALL","toolName":"notes","callId":"2"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TOOL_RESULT","callId":"2"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"exclude tests"}]},
 {"role":"SUMMARY","content":[{"kind":"TEXT","text":"include totals"}]},
 {"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","toolName":"events","callId":"3"}]},
 {"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"3"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"done"}]}
]`
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.accept(ctx, "", "check", "", false)
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	full := fullHistory(t, history)
	before := slices.Clone(full[:3])
	for i := range before {
		before[i].Compacted = false
	}
	x := h.latest()
	x.Handle = "live"
	// The summaries repeat a send whose delivery is unknown.
	x.Followups = []followup{{Text: "include totals"}, {Text: "exclude tests", Ref: "#2"}}
	if x.Output, err = publicOutput(before, "check"); err != nil {
		t.Fatal(err)
	}
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if st, err = OpenStore(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if h, err = st.thread(ctx, id); err != nil {
		t.Fatal(err)
	}

	var reads atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Query string }
		json.NewDecoder(r.Body).Decode(&q)
		messages := full
		switch {
		case strings.Contains(q.Query, " state "):
			state := "RUNNING"
			if reads.Load() > 0 {
				state = "IDLE"
			}
			fmt.Fprintf(w, `{"data":{"agent":{"state":%q}}}`, state)
			return
		case q.Query != chiefMessages:
			t.Errorf("unexpected query %s", q.Query)
		case reads.Add(1) == 1:
			messages = full[:len(full)-1]
		}
		writeJSON(w, 200, map[string]any{"data": map[string]any{"agent": map[string]any{"messages": messages}}})
	}))
	defer engine.Close()
	sessions := &adoptedChief{name: x.session(), client: &Client{BaseURL: engine.URL}}
	r := &Runner{Store: st, Chief: EngineChief{Factory: &EngineFactory{Sessions: sessions}, Store: st}, ctx: ctx}
	(&chiefWorker{}).run(r, h, recoverChief)

	if h, err = st.thread(ctx, id); err != nil {
		t.Fatal(err)
	}
	x = h.latest()
	if x.State != "idle" || x.nextStep() != 5 {
		t.Fatalf("%s after %d steps: %+v", x.State, x.nextStep()-1, x.Output)
	}
	d := h.detail()
	var shown []string
	for _, m := range d.Messages {
		line := m.Role + m.SendState
		for _, b := range m.Blocks {
			line += " " + b.Text + b.CallID
		}
		shown = append(shown, line)
	}
	if want := []string{
		"USER check", "ASSISTANT 1", "USER 1", "SUMMARY", "ASSISTANT 2", "USER 2", "USERuncertain include totals",
		"USERconfirmed exclude tests", "SUMMARY", "ASSISTANT 3", "USER 3", "ASSISTANT done",
	}; !slices.Equal(shown, want) {
		t.Fatalf("transcript:\n%s", strings.Join(shown, "\n"))
	}
	if raw, _ := json.Marshal(d); strings.Contains(string(raw), "ompacted") || strings.Contains(string(raw), "kept") {
		t.Fatalf("replay state in the transcript: %s", raw)
	}

	if _, err := st.accept(ctx, id, "next", "", false); err != nil {
		t.Fatal(err)
	}
	if h, err = st.thread(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, want := seedLines(h.replay()), append(activeContext(full), "USER next"); !slices.Equal(got, want) {
		t.Fatalf("seed:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A compaction can reach back into earlier turns, whose rows never change,
// and keep the last exchange. Later ones can retire the turn's own input.
func TestChiefCompactedAcrossTurns(t *testing.T) {
	answer := func(input, reply string) turn {
		return turn{threadSummary: threadSummary{State: "idle"}, Input: input, Output: []AgentMessage{textMessage("ASSISTANT", reply)}}
	}
	h := thread{answer("same", "first"), answer("two", "second")}
	h[0].Output = append([]AgentMessage{
		{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "TOOL_CALL", CallID: "a"}}},
		{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: "a"}}},
	}, h[0].Output...)
	next := func(input string, sends []followup, history string) {
		t.Helper()
		h = append(h, turn{threadSummary: threadSummary{State: "running"}, Input: input, Followups: sends})
		sessions := &adoptedChief{name: h.latest().session(), client: &Client{}}
		c, _, err := EngineChief{Factory: &EngineFactory{Sessions: sessions}}.open(t.Context(), h, true)
		if err != nil {
			t.Fatal(err)
		}
		full := fullHistory(t, history)
		// The fixture starts with exactly what this turn was seeded with.
		var seeded []string
		for _, m := range full[:len(h.replay())] {
			seeded = append(seeded, m.Role+" "+m.Content[0].Text+m.Content[0].CallID)
		}
		if got := seedLines(h.replay()); !slices.Equal(got, seeded) {
			t.Fatalf("seeded:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(seeded, "\n"))
		}
		x := &h[len(h)-1]
		if x.Output, err = c.(*engineTurn).project(full, sends); err != nil {
			t.Fatal(err)
		}
		x.State = "idle"
		if got, want := seedLines(h.replay()), activeContext(full); !slices.Equal(got, want) {
			t.Fatalf("replay:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	next("same", nil, `[
 {"role":"USER","compacted":true,"content":[{"kind":"TEXT","text":"same"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TOOL_CALL","callId":"a"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TOOL_RESULT","callId":"a"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TEXT","text":"first"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"two"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"second"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"same"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TOOL_CALL","callId":"b"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TOOL_RESULT","callId":"b"}]},
 {"role":"SUMMARY","content":[{"kind":"TEXT","text":"handoff 1"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"third"}]}
]`)
	if len(h[2].Output) != 4 {
		t.Fatal(h[2].Output)
	}
	// The seed now has "same" once before the input, the transcript twice.
	next("same", []followup{{Text: "more", Ref: "#1"}}, `[
 {"role":"USER","compacted":true,"content":[{"kind":"TEXT","text":"`+strings.ReplaceAll(summaryHeader, "\n", `\n`)+`handoff 1"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TEXT","text":"two"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TEXT","text":"second"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TEXT","text":"same"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TEXT","text":"third"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TEXT","text":"same"}]},
 {"role":"SUMMARY","compacted":true,"content":[{"kind":"TEXT","text":"handoff 2"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TEXT","text":"fourth"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"more"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TOOL_CALL","callId":"c"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TOOL_RESULT","callId":"c"}]},
 {"role":"SUMMARY","content":[{"kind":"TEXT","text":"handoff 3"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"fifth"}]}
]`)
	if out := h[3].Output; len(out) != 7 || out[1].Text != "fourth" || out[2].SendState != "confirmed" {
		t.Fatal(out)
	}

	// Replay closes an unfinished turn with an answer, so it is kept or
	// retired whole: never a tool result without its call.
	h = thread{answer("one", "first"), {threadSummary: threadSummary{State: "interrupted"}, Input: "cut short", Output: []AgentMessage{
		{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "TOOL_CALL", CallID: "a"}, {Kind: "TOOL_CALL", CallID: "b"}}},
		{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: "a"}}},
	}}}
	next("again", nil, `[
 {"role":"USER","compacted":true,"content":[{"kind":"TEXT","text":"one"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TEXT","text":"first"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"cut short"}]},
 {"role":"ASSISTANT","content":[{"kind":"TOOL_CALL","callId":"a"},{"kind":"TOOL_CALL","callId":"b"}]},
 {"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"a"}]},
 {"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"b","text":"Outcome unknown"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"[Turn ended without confirmation. Actions may have taken effect. Do not retry without checking.]"}]},
 {"role":"USER","content":[{"kind":"TEXT","text":"again"}]},
 {"role":"ASSISTANT","compacted":true,"content":[{"kind":"TOOL_CALL","callId":"c"}]},
 {"role":"USER","compacted":true,"content":[{"kind":"TOOL_RESULT","callId":"c"}]},
 {"role":"SUMMARY","content":[{"kind":"TEXT","text":"handoff"}]},
 {"role":"ASSISTANT","content":[{"kind":"TEXT","text":"done"}]}
]`)
}

// Dagger v1.0.0 refuses both the argument and the field.
func TestChiefHistoryBeforeCompaction(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Query string }
		json.NewDecoder(r.Body).Decode(&q)
		switch {
		case strings.Contains(q.Query, " state "):
			fmt.Fprint(w, `{"data":{"agent":{"state":"RUNNING"}}}`)
		case strings.Contains(q.Query, "includeCompacted"):
			fmt.Fprint(w, `{"errors":[{"message":"Unknown argument \"includeCompacted\" on field \"Agent.messages\"."},{"message":"Cannot query field \"compacted\" on type \"LLMMessage\"."}]}`)
		case strings.Contains(q.Query, "ompacted"):
			fmt.Fprint(w, `{"errors":[{"message":"Cannot query field \"compacted\" on type \"LLMMessage\"."}]}`)
		default:
			fmt.Fprint(w, `{"data":{"agent":{"messages":[{"role":"USER","content":[{"kind":"TEXT","text":"check"}]},{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"checking"}]}]}}}`)
		}
	}))
	defer engine.Close()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := &engineTurn{client: &Client{BaseURL: engine.URL}, store: st, input: "check"}
	state, out, err := c.observeOnce(t.Context(), nil)
	if err != nil || state != "running" || len(out) != 1 || out[0].Text != "checking" {
		t.Fatal(state, out, err)
	}
}

func compactionSpan(agent string, start uint64) *trace.Span {
	return &trace.Span{TraceId: []byte("0123456789abcdef"), SpanId: fmt.Appendf(nil, "c%07d", start%1e7), StartTimeUnixNano: start, Attributes: []*common.KeyValue{
		displayAttr("gen_ai.agent.id", agent), displayAttr("dagger.io/llm.compaction.mode", "auto"),
		{Key: "dagger.io/llm.compaction", Value: &common.AnyValue{Value: &common.AnyValue_BoolValue{BoolValue: true}}},
		{Key: "dagger.io/llm.compaction.before", Value: &common.AnyValue{Value: &common.AnyValue_IntValue{IntValue: 182000}}},
	}}
}

func TestDisplayCompaction(t *testing.T) {
	tid := []byte("0123456789abcdef")
	d := &chiefDisplay{handle: "chief", trace: string(tid), loop: "loop-001"}
	response := func(parent string, start uint64) *trace.Span {
		return &trace.Span{TraceId: tid, SpanId: fmt.Appendf(nil, "r%07d", start), ParentSpanId: []byte(parent), Name: "LLM response", StartTimeUnixNano: start, Attributes: []*common.KeyValue{
			displayAttr("gen_ai.agent.id", "chief"), displayAttr("dagger.io/llm.role", "assistant"), displayAttr("dagger.io/ui.message", "received"), displayAttr("dagger.io/llm.call.digest", "digest"),
		}}
	}
	expect := func(why string, active bool, step int) {
		t.Helper()
		if f := d.snapshot(); (f.Compaction != nil) != active || f.Step != step {
			t.Fatalf("%s: %+v", why, f)
		}
	}
	ended := func(s *trace.Span) *trace.Span {
		s.EndTimeUnixNano = s.StartTimeUnixNano + 5
		return s
	}
	d.span(compactionSpan("other", 10))
	expect("another agent", false, 0)
	first := compactionSpan("chief", 10)
	d.span(first)
	expect("started", true, 0)
	if c := d.snapshot().Compaction; c.Mode != "auto" || c.Before != 182000 || c.Seconds <= 0 {
		t.Fatal(c)
	}
	// The summary request's own response isn't one of the chief's steps.
	d.span(response(string(first.SpanId), 11))
	expect("summary response", true, 0)
	d.span(ended(compactionSpan("chief", 10)))
	d.span(first)
	expect("late start", false, 0)
	d.span(ended(response(d.loop, 20)))
	expect("next step", false, 1)
	d.span(compactionSpan("chief", 15))
	expect("start from before that step", false, 1)
	d.span(compactionSpan("chief", 30))
	expect("second", true, 1)
	d.span(ended(compactionSpan("chief", 15)))
	expect("first one's end", true, 1)
	d.span(response(d.loop, 40))
	expect("end dropped", false, 2)
	d.span(compactionSpan("chief", 50))
	d.retry(time.Unix(0, 60).UTC().Format(timeFormat), 60, 3)
	d.span(compactionSpan("chief", 50))
	expect("retried", false, 3)
}
