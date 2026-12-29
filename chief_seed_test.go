package fab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// syntheticTurns walks a conversation through what a seed must keep: private
// images, signed blocks, a missing tool result, confirmed and lost sends, a
// compaction, an interruption, a failure and a repeated input. It calls
// launched as each turn starts, and leaves the last one running, with output
// and an unread send.
func syntheticTurns(t *testing.T, st *Store, replies []string, launched func(thread)) string {
	t.Helper()
	ctx := t.Context()
	call := func(id string) AgentMessage {
		return AgentMessage{Role: "ASSISTANT", Text: "checking", Blocks: []MessageBlock{
			{Kind: "THINKING", Text: "synthetic summary", Signature: "opaque-A+/="},
			{Kind: "TEXT", Text: "checking", Signature: "opaque-B"},
			{Kind: "TOOL_CALL", CallID: id, ToolName: "notes", Arguments: json.RawMessage(`"{\"limit\":2}"`), Signature: "opaque-C"},
			{Kind: "TOOL_CALL", CallID: id + "-lost", ToolName: "needs", Arguments: json.RawMessage(`"{}"`)},
		}}
	}
	result := func(id string) AgentMessage {
		return AgentMessage{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: id, Text: "result " + id, Errored: true}}}
	}
	sent := textMessage("USER", "confirmed send")
	sent.Ref, sent.SendState, sent.SendIndex = "#1", "confirmed", 1
	replaced, summary := textMessage("ASSISTANT", "replaced"), textMessage(summaryRole, "handoff")
	replaced.Compacted, summary.Kept = true, 3 // the input and all of turn 1
	long := []AgentMessage{replaced, summary}
	for _, text := range replies {
		long = append(long, textMessage("ASSISTANT", text))
	}
	var id string
	for i, x := range []turn{
		{Input: "same", threadSummary: threadSummary{State: "interrupted"}, Output: []AgentMessage{call("a"), result("a"), sent},
			Followups: []followup{{Text: "confirmed send", Ref: "#1"}, {Text: "lost send"}}},
		{Input: "same", threadSummary: threadSummary{State: "idle"}, Output: long},
		{Input: "same", threadSummary: threadSummary{State: "failed"}, Output: []AgentMessage{call("b"), result("b")}, Failure: "boom"},
		{Input: "latest", threadSummary: threadSummary{State: "running"}, Output: []AgentMessage{call("c"), result("c")},
			Followups: []followup{{Text: "unread send", Ref: "#1"}}},
	} {
		var uploads []ImageUpload
		if i == 0 || i == 3 {
			uploads = []ImageUpload{screenshot(t, 3+i)}
		}
		var err error
		if id, err = st.acceptTurn(ctx, id, x.Input, newTurn{modelChoice: modelChoice{Model: "recording/W10="}}, false, uploads...); err != nil {
			t.Fatal(err)
		}
		h, err := st.thread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		launched(h)
		x.ID, x.Number = id, i+1
		if err := st.checkpoint(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// Whenever it's read, a turn's seed is what the runner replayed at launch.
func TestTurnSeed(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := httptest.NewServer(Handler(st, &Runner{Store: st}))
	defer srv.Close()
	fetch := func(path string, header http.Header, status int) []byte {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+chats+"/"+path, nil)
		req.Header = header
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s: %s %s %v", path, resp.Status, raw, err)
		}
		if status == 200 && !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
			t.Fatal("cacheable seed", resp.Header)
		}
		return bytes.TrimSpace(raw)
	}
	var launches [][]byte
	check := func(id string) {
		t.Helper()
		for i, want := range launches {
			if got := fetch(fmt.Sprintf("%s/turns/%d/seed", id, i+1), http.Header{}, 200); !bytes.Equal(got, want) {
				t.Fatalf("turn %d of %d:\n%s\nwant:\n%s", i+1, len(launches), got, want)
			}
		}
	}
	id := syntheticTurns(t, st, []string{"done"}, func(h thread) {
		raw, err := json.Marshal(h.replay())
		if err != nil {
			t.Fatal(err)
		}
		launches = append(launches, raw)
		x := h.latest()
		check(x.ID)
		// The runner finds its input by counting the identical ones seeded.
		sessions := &adoptedChief{name: x.session(), client: &Client{}}
		c, _, err := EngineChief{Factory: &EngineFactory{Sessions: sessions}}.open(t.Context(), h, true)
		if err != nil {
			t.Fatal(err)
		}
		same := bytes.Count(raw, []byte(`"text":"same","blocks"`))
		if prior := c.(*engineTurn).priorInputs; x.Input == "same" && prior != same-1 {
			t.Fatalf("turn %d: %d prior inputs of %d", x.Number, prior, same)
		}
	})
	check(id) // the last turn now has output and an unread send

	var seeds [][]AgentMessage
	for i, raw := range launches {
		var seed []AgentMessage
		if err := json.Unmarshal(raw, &seed); err != nil {
			t.Fatal(err)
		}
		if last := seed[len(seed)-1]; last.Text != []string{"same", "same", "same", "latest"}[i] || len(last.Images) != []int{1, 0, 0, 1}[i] {
			t.Fatalf("turn %d ends with %+v", i+1, last)
		}
		seeds = append(seeds, seed)
	}
	if len(seeds[0]) != 1 || seeds[2][0].Text != summaryHeader+"handoff" {
		t.Fatalf("first turn or compacted seed: %+v", seeds)
	}
	last := string(launches[3])
	for _, want := range []string{"Outcome unknown", "opaque-A+/=", "confirmed send", "Turn ended without confirmation", "result b"} {
		if !strings.Contains(last, want) {
			t.Errorf("missing %q in %s", want, last)
		}
	}
	for _, private := range []string{"lost send", "unread send", "replaced", "result c", "boom"} {
		if strings.Contains(last, private) {
			t.Errorf("seeded %q", private)
		}
	}

	path := id + "/turns/1/seed"
	for name, value := range map[string]string{"X-Fab-Persistent": "1", "X-Fab-Client": "chief"} {
		fetch(path, http.Header{name: {value}}, 404)
	}
	for bad, status := range map[string]int{
		id + "/turns/5/seed": 404, id + "/turns/0/seed": 404, id + "/turns/latest/seed": 400, "missing/turns/1/seed": 404,
	} {
		if raw := string(fetch(bad, http.Header{}, status)); !strings.HasPrefix(raw, `{"error":`) || strings.Contains(raw, "same") {
			t.Fatal(bad, raw)
		}
	}
	demo := httptest.NewServer(Handler(st, &Runner{Store: st, Chief: DemoChief{}}))
	defer demo.Close()
	resp, err := http.Get(demo.URL + chats + "/" + path)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatal("demo read a real seed", resp.Status)
	}
}

// queryLog keeps the body of each query a chief's launch sends.
type queryLog struct{ bodies [][]byte }

func (l *queryLog) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	l.bodies = append(l.bodies, raw)
	r = r.Clone(r.Context())
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return http.DefaultTransport.RoundTrip(r)
}

// dialogue flattens messages to one line each, as the engine holds them.
func dialogue(seed []AgentMessage) []string {
	var lines []string
	block := func(b MessageBlock) string {
		if string(b.Arguments) == "null" {
			b.Arguments = nil
		}
		return fmt.Sprintf("%s %q %q %s %s %s %t", b.Kind, b.Text, b.Signature, b.CallID, b.ToolName, b.Arguments, b.Errored)
	}
	for _, m := range seed {
		line := m.Role
		for _, b := range m.Blocks {
			line += " | " + block(b)
		}
		for i, img := range m.Images {
			line += " | " + block(MessageBlock{Kind: "TEXT", Text: fmt.Sprintf("Private image %d (%s; do not publish): %s", i+1, img.ID, img.Caption)}) +
				" | " + block(MessageBlock{Kind: "IMAGE"})
		}
		lines = append(lines, line)
	}
	return lines
}

// Through the real factory, callback and spawn: the launch names a turn
// however long its history, and the new agent has exactly that history.
func testChiefSeed(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	api := httptest.NewServer(Handler(st, &Runner{Store: st}))
	defer api.Close()
	held, _, _, err := HoldSessionQueuedEnv(ctx, "test", DefaultSessionCommand, ".", filepath.Join(t.TempDir(), "session.log"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	open := func(h thread) (chiefSeed, []byte, error) {
		log := &queryLog{}
		client := *held.Client
		client.HTTP = &http.Client{Transport: log}
		f := &EngineFactory{Sessions: recordedSession{&client}, FabPort: api.Listener.Addr().(*net.TCPAddr).Port, FabHost: "127.0.0.1"}
		_, seed, err := EngineChief{Factory: f, Store: st}.open(ctx, h, false)
		launch := slices.IndexFunc(log.bodies, func(raw []byte) bool { return bytes.Contains(raw, []byte("chief(")) })
		if launch < 0 {
			t.Fatalf("no launch: %v", err)
		}
		return seed, log.bodies[launch], err
	}
	const marker = "synthetic reply"
	replies := make([]string, 48)
	for i := range replies {
		replies[i] = fmt.Sprintf("%s %d %s", marker, i, strings.Repeat("lorem ipsum ", 2000))
	}
	var threads []thread
	var sizes []int
	check := func(h thread) {
		t.Helper()
		n := h.latest().Number
		raw, _ := json.Marshal(h.replay())
		seed, launch, err := open(h)
		if err != nil {
			t.Fatalf("turn %d: %v", n, err)
		}
		if n > 2 && len(raw) < 1<<20 {
			t.Fatalf("only %d bytes of history", len(raw))
		}
		for _, text := range []string{marker, "opaque-", summaryHeader[:20], `"same"`} {
			if bytes.Contains(launch, []byte(text)) {
				t.Fatalf("turn %d launched with transcript %q", n, text)
			}
		}
		var d struct {
			Agent struct {
				State    string
				Messages []engineMessage
			}
		}
		if err := held.Client.Query(ctx, `query($h:String!){agent(handle:$h){state messages{role content{kind text signature callId toolName arguments errored content{kind text}}}}}`, map[string]any{"h": seed.handle}, &d); err != nil {
			t.Fatal(err)
		}
		var got []AgentMessage
		for _, m := range d.Agent.Messages {
			if m.Role == "SYSTEM" {
				continue
			}
			msg := AgentMessage{Role: m.Role}
			for _, b := range m.Content {
				for _, nested := range b.Content {
					b.Text += nested.Text
				}
				msg.Blocks = append(msg.Blocks, b.MessageBlock)
			}
			got = append(got, msg)
		}
		if got, want := dialogue(got), dialogue(h.replay()); !slices.Equal(got, want) {
			i := 0
			for i < min(len(got), len(want)) && got[i] == want[i] {
				i++
			}
			t.Fatalf("turn %d: %d messages of %d, differing from %d:\n%.500q\nwant:\n%.500q", n, len(got), len(want), i, got[i:], want[i:])
		}
		if d.Agent.State != "IDLE" {
			t.Fatal("started before resume", d.Agent.State)
		}
		t.Logf("turn %d: %d bytes of history, %d byte launch query", n, len(raw), len(launch))
		sizes = append(sizes, len(launch))
	}
	id := syntheticTurns(t, st, replies, func(h thread) {
		threads = append(threads, h)
		check(h)
	})
	// Launched late or again: the same seeds, though the thread has moved on.
	for _, h := range threads[1:3] {
		check(h)
	}
	if spread := slices.Max(sizes) - slices.Min(sizes); spread > 16 || slices.Max(sizes) > 8<<10 {
		t.Fatalf("launch query grew with history: %v bytes", sizes)
	}

	// Never another turn or an empty history in place of a missing one.
	gone := thread{{threadSummary: threadSummary{ID: id, State: "running", modelChoice: modelChoice{Model: "recording/W10="}}, Number: 9, Input: "same"}}
	seed, _, err := open(gone)
	if err == nil || seed.handle != "" || !strings.Contains(err.Error(), "/turns/9/seed") || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatal("missing seed", seed, err)
	}
	if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "same") {
		t.Fatal("transcript in the error", err)
	}
	// Nor from a reply that isn't one.
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not a seed", 500)
	}))
	defer broken.Close()
	f := &EngineFactory{Sessions: recordedSession{held.Client}, FabPort: broken.Listener.Addr().(*net.TCPAddr).Port, FabHost: "127.0.0.1"}
	if _, seed, err := (EngineChief{Factory: f, Store: st}).open(ctx, threads[0], false); err == nil || seed.handle != "" {
		t.Fatal("spawned without a seed", seed, err)
	}
}
