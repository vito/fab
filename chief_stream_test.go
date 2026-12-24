package fab

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	common "go.opentelemetry.io/proto/otlp/common/v1"
	logs "go.opentelemetry.io/proto/otlp/logs/v1"
	trace "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

type displaySession struct {
	Sessions
	info HolderInfo
}

func (s displaySession) HeldSession(name string) (*Client, HolderInfo, bool) {
	if name != s.info.Name {
		return nil, HolderInfo{}, false
	}
	return nil, s.info, true
}

func displayAttr(key, value string) *common.KeyValue {
	return &common.KeyValue{Key: key, Value: &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: value}}}
}

// Simulate independent OTLP batches. The real recording check verifies
// Dagger's wire shape, but a recording writes complete blocks in one go.
func TestLiveReply(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	x := turn{threadSummary: threadSummary{ID: "a", State: "running"}, Number: 2, Handle: "chief"}
	info := HolderInfo{Name: x.session()}
	env, stop := receiveChief(HoldOptions{Name: info.Name}, &info)
	defer stop()
	if _, ok := info.display(ctx, "POST", x.Handle); !ok {
		t.Fatal("bind failed")
	}
	if _, ok := info.display(ctx, "POST", "other"); ok {
		t.Fatal("rebound to other agent")
	}
	settings := map[string]string{}
	for _, pair := range env {
		key, v, _ := strings.Cut(pair, "=")
		settings[key] = v
	}
	post := func(signal string, batch proto.Message) {
		t.Helper()
		body, err := proto.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, "POST", settings["OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT"], bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Display", strings.TrimPrefix(settings["OTEL_EXPORTER_OTLP_HEADERS"], "X-Display="))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal(res.Status)
		}
	}
	scope := &common.InstrumentationScope{Name: "dagger.io/core"}
	tid := []byte("0123456789abcdef")
	loop := &trace.Span{TraceId: tid, SpanId: []byte("loop-001"), StartTimeUnixNano: 1, Attributes: []*common.KeyValue{
		displayAttr("gen_ai.agent.id", x.Handle), displayAttr("dagger.io/agent.id", x.Handle),
		{Key: "dagger.io/agent", Value: &common.AnyValue{Value: &common.AnyValue_BoolValue{BoolValue: true}}},
	}}
	response := func(id, handle string) *trace.Span {
		return &trace.Span{TraceId: tid, SpanId: []byte(id), ParentSpanId: loop.SpanId, Name: "LLM response", StartTimeUnixNano: 2, Attributes: []*common.KeyValue{
			displayAttr("gen_ai.agent.id", handle), displayAttr("dagger.io/llm.role", "assistant"), displayAttr("dagger.io/ui.message", "received"), displayAttr("dagger.io/llm.call.digest", "digest"),
		}}
	}
	chunk := func(id, text string, at uint64) *logs.LogRecord {
		return &logs.LogRecord{TraceId: tid, SpanId: []byte(id), Body: &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: text}}, TimeUnixNano: at, Attributes: []*common.KeyValue{displayAttr("dagger.io/content.type", "text/markdown")}}
	}
	emit := func(items ...*logs.LogRecord) {
		post("LOGS", &logs.LogsData{ResourceLogs: []*logs.ResourceLogs{{ScopeLogs: []*logs.ScopeLogs{{Scope: scope, LogRecords: items}}}}})
	}
	wrong := chunk("reply001", "unrelated trace", 3)
	wrong.TraceId = []byte("other-trace-0001")
	tool := response("tool-001", x.Handle)
	tool.Attributes = append(tool.Attributes, displayAttr("dagger.io/llm.tool", "private arguments"))
	prompt := response("user-001", x.Handle)
	prompt.Name = "LLM prompt"
	emit(wrong, chunk("user-001", "system", 3), chunk("reply002", "other agent", 3), chunk("reply001", "First", 4), chunk("tool-001", "{", 5))
	post("TRACES", &trace.TracesData{ResourceSpans: []*trace.ResourceSpans{{ScopeSpans: []*trace.ScopeSpans{{Scope: scope, Spans: []*trace.Span{loop, response("reply001", x.Handle), response("reply002", "other"), tool, prompt}}}}}})
	worker := &chiefWorker{done: make(chan struct{})}
	worker.publishCursor(3, x)
	r := &Runner{Sessions: displaySession{info: info}}
	r.chiefs.Store(x.ID, worker)
	srv := httptest.NewServer(Handler(nil, r))
	defer srv.Close()
	open := func(id string) *http.Response {
		req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+chats+"/"+id+"/live", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	other := open("b")
	other.Body.Close()
	if other.StatusCode != 204 {
		t.Fatal(other.Status)
	}
	res := open(x.ID)
	defer res.Body.Close()
	scan := bufio.NewScanner(res.Body)
	want := func(data string) {
		t.Helper()
		if !scan.Scan() || scan.Text() != "data: "+data {
			t.Fatalf("unexpected frame: %q (%v)", scan.Text(), scan.Err())
		}
		if !scan.Scan() || scan.Text() != "" {
			t.Fatal("missing delimiter")
		}
	}
	want(`{"base":3,"blocks":[{"kind":"TEXT","text":"First"}],"tools":1}`)
	emit(chunk("reply001", "First", 4), chunk("reply001", " part", 6))
	want(`{"base":3,"blocks":[{"kind":"TEXT","text":"First part"}],"tools":1}`)
	// The Codex adapter can reuse the prose span after a reasoning
	// item. Even when the thinking span is late, keep the log order.
	thinking := response("think001", x.Handle)
	thinking.Name = "thinking"
	marker := &common.KeyValue{Key: "llm.thinking", Value: &common.AnyValue{Value: &common.AnyValue_BoolValue{BoolValue: true}}}
	thinking.Attributes = append(thinking.Attributes, marker)
	reason := chunk("think001", "Check totals.", 7)
	reason.Attributes = append(reason.Attributes, marker, &common.KeyValue{Key: "stdio.stream", Value: &common.AnyValue{Value: &common.AnyValue_IntValue{IntValue: 1}}})
	emit(reason)
	post("TRACES", &trace.TracesData{ResourceSpans: []*trace.ResourceSpans{{ScopeSpans: []*trace.ScopeSpans{{Scope: scope, Spans: []*trace.Span{thinking}}}}}})
	want(`{"base":3,"blocks":[{"kind":"TEXT","text":"First part"},{"kind":"THINKING","text":"Check totals."}],"tools":1}`)
	emit(chunk("reply001", "Confirmed.", 8))
	want(`{"base":3,"blocks":[{"kind":"TEXT","text":"First part"},{"kind":"THINKING","text":"Check totals."},{"kind":"TEXT","text":"Confirmed."}],"tools":1}`)
	x.Output = []AgentMessage{textMessage("ASSISTANT", "Canonical")}
	worker.publishCursor(3, x)
	emit(chunk("reply001", " late", 9))
	want(`{"base":4,"blocks":[],"tools":0}`)
	// Compacting starts before the next step has a preview to match.
	compacting := compactionSpan(x.Handle, uint64(time.Now().Add(time.Hour).UnixNano()))
	spans := func(s *trace.Span) *trace.TracesData {
		return &trace.TracesData{ResourceSpans: []*trace.ResourceSpans{{ScopeSpans: []*trace.ScopeSpans{{Scope: scope, Spans: []*trace.Span{s}}}}}}
	}
	post("TRACES", spans(compacting))
	want(`{"base":4,"blocks":[],"tools":0,"compaction":{"mode":"auto","before":182000,"seconds":0}}`)
	compacting.EndTimeUnixNano = compacting.StartTimeUnixNano + 1
	post("TRACES", spans(compacting))
	want(`{"base":4,"blocks":[],"tools":0}`)

	// A new loop on the same handle needs the committed step offset,
	// even when no exception has arrived to clear the previous preview.
	x.LastFailedAt = time.Unix(0, 10).UTC().Format(timeFormat)
	reset, ok := info.requestDisplay(ctx, "POST", x.Handle, x.LastFailedAt, x.nextStep())
	if !ok || reset.Step != 2 || reset.Tools != 0 || len(reset.Blocks) != 0 {
		t.Fatalf("retry reset: %+v", reset)
	}
	worker.publishCursor(3, x)
	retried := proto.Clone(loop).(*trace.Span)
	retried.SpanId, retried.StartTimeUnixNano = []byte("loop-002"), 11
	reply := response("reply003", x.Handle)
	reply.ParentSpanId, reply.StartTimeUnixNano = retried.SpanId, 12
	late := response("reply001", x.Handle)
	late.Events = []*trace.Span_Event{{Name: "exception"}}
	emit(chunk("reply001", "stale", 9), chunk("reply003", "Retried", 13))
	post("TRACES", &trace.TracesData{ResourceSpans: []*trace.ResourceSpans{{ScopeSpans: []*trace.ScopeSpans{{Scope: scope, Spans: []*trace.Span{loop, tool, late, retried, reply}}}}}})
	want(`{"base":4,"blocks":[{"kind":"TEXT","text":"Retried"}],"tools":0}`)
	// If the next reset is unavailable, don't show the old step even
	// though the committed cursor hasn't advanced.
	x.LastFailedAt = time.Unix(0, 14).UTC().Format(timeFormat)
	worker.publishCursor(3, x)
	want(`{"base":4,"blocks":[],"tools":0}`)
	x.State = "interrupted"
	worker.publishCursor(3, x)
	want("null")
}

func TestDisplayFallback(t *testing.T) {
	for _, o := range []HoldOptions{{Name: "regular"}, {Name: "chief@ignored-1", Housekeeping: true}} {
		if env, stop := receiveChief(o, &HolderInfo{}); len(env) != 0 {
			stop()
			t.Fatal("unexpected exporter")
		}
	}
	d := chiefDisplay{handle: "chief"}
	d.ingest("/v1/traces", []byte("bad"))
	p := &displayPhase{kind: "TEXT"}
	d.append(p, displayChunk{kind: "TEXT", at: 1, text: strings.Repeat("x", maxDisplayBytes+1)})
	if d.size != 0 {
		t.Fatal("oversize display")
	}
	info := HolderInfo{}
	_, stop := receiveChief(HoldOptions{Name: "chief@test-1"}, &info)
	stop()
	if _, ok := info.display(t.Context(), "GET", "chief"); ok {
		t.Fatal("missing receiver returned data")
	}
}
