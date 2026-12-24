package fab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const auditWindow = "/v1/token-usage?since=2026-01-01T01:00:00%2B01:00&until=2026-01-02T00:00:00Z"

func auditRow(t *testing.T, st *Store, handle, ws, role, name string, day int, messages ...AgentMessage) {
	t.Helper()
	at := time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC).Format(timeFormat)
	if _, err := st.db.Exec(`INSERT INTO agents(handle,ws,role,name,created_at,updated_at) VALUES(?,?,?,?,?,?)`, handle, ws, role, name, at, now()); err != nil {
		t.Fatal(err)
	}
	if messages != nil {
		if err := st.SaveConversation(t.Context(), handle, Conversation{Messages: messages, LastReply: "PRIVATE", TokenUsage: &TokenUsage{InputTokens: 999999}}); err != nil {
			t.Fatal(err)
		}
	}
}

func auditCall(input, reads, output int64) AgentMessage {
	return AgentMessage{Role: "ASSISTANT", Text: "PRIVATE", TokenUsage: &TokenUsage{InputTokens: input, CachedTokenReads: reads, OutputTokens: output}}
}

func auditReport(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	var result struct{ Report string }
	if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE") || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return result.Report
}

func TestTokenUsageRankings(t *testing.T) {
	st := openTestStore(t)
	h := Handler(st, &Runner{})
	// Same round number in two workstreams. Each ranking has a different leader.
	user := AgentMessage{Role: "USER", Text: "PRIVATE", TokenUsage: &TokenUsage{InputTokens: 9999}}
	auditRow(t, st, "PRIVATE-a", "one", "gate", "r2/finder-general", 1, user, auditCall(300, 0, 1))
	auditRow(t, st, "b", "two", "gate", "r2/editor", 1, auditCall(10, 400, 1))
	auditRow(t, st, "c", "three", "gate", "r3/other", 1, auditCall(5, 0, 500), AgentMessage{Role: "ASSISTANT"})
	auditRow(t, st, "d", "one", "gate", "r2/editor", 1, auditCall(1, 1, 1))
	auditRow(t, st, "e", "two", "report", "", 1)
	auditRow(t, st, "f", "one", "builder", "", 1)
	if _, err := st.db.Exec(`UPDATE agents SET conversation='PRIVATE' WHERE handle='f'`); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"chief", "child", ""} {
		auditRow(t, st, "excluded-"+role, "one", role, "", 1, user, auditCall(300, 0, 1))
	}
	for _, day := range []int{0, 2} {
		auditRow(t, st, fmt.Sprint(day), "PRIVATE", "builder", "", day, auditCall(1000, 0, 1))
	}
	got := auditReport(t, h, auditWindow+"&limit=1")
	for _, want := range []string{
		"[2026-01-01T00:00:00Z, 2026-01-02T00:00:00Z)", "not call times",
		"Uncached input 316 · cached reads 401 · output 503 · 4 measured calls",
		"Counters on 4/6 agents; 1 assistant messages without counters. Archives 4 usable, 1 invalid, 1 absent",
		"untracked children and 3 other rows",
		"uncached: one 301/2/2:3\nreads: two 400/1/1:2\noutput: three 500/1/1:1\n",
		"uncached: finder 300/1/1:1\nreads: editor 401/2/2:2\noutput: gate 500/1/1:1\n",
		"uncached: one/r2 301/2/2:2\nreads: two/r2 400/1/1:1\noutput: three/r3 500/1/1:1\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	for _, path := range []string{"/v1/token-usage", auditWindow + "&limit=0", "/v1/token-usage?since=2026-01-02T00:00:00Z&until=2026-01-02T00:00:00Z"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 400 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestTokenUsageSummary(t *testing.T) {
	st := openTestStore(t)
	h := Handler(st, &Runner{})
	auditRow(t, st, "PRIVATE", "a/b", "builder", "", 1, auditCall(25, 3_000_000_000, 4))
	auditRow(t, st, "f", "a/b", "gate", "r1/finder", 1, auditCall(100, 50, 2))
	auditRow(t, st, "e", "a/b", "gate", "r1/editor", 1, auditCall(3, 0, 1), auditCall(0, 0, 0))
	auditRow(t, st, "next", "a/b", "gate", "r2/editor", 1)
	auditRow(t, st, "r", "a/b", "report", "", 1, auditCall(2, 0, 5))
	auditRow(t, st, "other", "a/b/c", "gate", "r1/editor", 1, auditCall(9, 0, 1))
	auditRow(t, st, "excluded", "a/b", "chief", "", 1, auditCall(999, 0, 1))
	if _, err := st.db.Exec(`UPDATE agents SET created_at=?`, time.Now().UTC().Add(-48*time.Hour).Format(timeFormat)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE agents SET created_at=? WHERE handle='next'`, now()); err != nil {
		t.Fatal(err)
	}
	type result struct {
		Since, Until               time.Time
		Total                      usageGroup
		Streams                    map[string]streamUsage
		Archives, Invalid, Omitted int
	}
	get := func(window string) result {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/token-usage/summary?window="+window, nil))
		var got result
		if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE") || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return got
	}
	got := get("7d")
	parts := got.Streams["a/b"].Parts
	if got.Until.Sub(got.Since) != 7*24*time.Hour || len(got.Streams) != 2 || got.Archives != 5 || got.Omitted != 1 ||
		got.Total != (usageGroup{Uncached: 139, Reads: 3_000_000_050, Warm: 2, WarmInput: 125, Output: 13, Calls: 5, Missing: 1, Agents: 6, Covered: 5}) ||
		len(parts) != 4 || parts["builder"].Uncached != 25 || parts["report"].Output != 5 || parts["r2"] != (usageGroup{Agents: 1}) ||
		parts["r1"] != (usageGroup{Uncached: 103, Reads: 50, Warm: 1, WarmInput: 100, Output: 3, Calls: 2, Missing: 1, Agents: 2, Covered: 2}) {
		t.Fatalf("unexpected summary: %+v", got)
	}
	if one := get("all&ws=a%2Fb"); len(one.Streams) != 1 || one.Total != got.Streams["a/b"].Total || one.Total.Uncached != 130 {
		t.Fatalf("exact workstream: %+v", one)
	}
	if recent := get("24h"); recent.Total != (usageGroup{Agents: 1}) || recent.Streams["a/b"].Parts["r2"] != recent.Total {
		t.Fatalf("missing-only window: %+v", recent)
	}
}

func TestTokenUsageSettings(t *testing.T) {
	st := openTestStore(t)
	for _, ws := range []string{"explicit", "auto", "split", "default", "unknown"} {
		auditRow(t, st, ws, ws, "builder", "", 1)
	}
	auditRow(t, st, "split-gate", "split", "gate", "r1/finder-general", 1)
	if _, err := st.db.Exec(`INSERT INTO workstreams(id,title,phase,state,created_at,updated_at) VALUES
		('explicit','','Build','{"workstream":{"models":{"build":{"model":"vendor/model","provider":"openrouter"},"gate":{"model":"unused"}}}}','',''),
		('auto','','Build','{"workstream":{"models":{"build":{"model":"gpt-5"}}}}','',''),
		('split','','Build','{"workstream":{"models":{"build":{"model":"gpt-5"},"gate":{"model":"claude-opus-4-6"}}}}','',''),
		('default','','Build','{}','','')`); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	Handler(st, &Runner{}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/token-usage/summary?window=all", nil))
	var got struct {
		Streams map[string]struct {
			Configured *struct{ Provider, Model string }
			Mixed      bool
		}
		Agents []struct {
			WS, Role   string
			Configured *struct{ Model string }
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Streams) != 5 {
		t.Fatal(w.Body.String())
	}
	explicit, auto, inherited := got.Streams["explicit"].Configured, got.Streams["auto"].Configured, got.Streams["default"].Configured
	if explicit == nil || explicit.Provider != "openrouter" || explicit.Model != "vendor/model" ||
		auto == nil || auto.Provider != "" || auto.Model != "gpt-5" ||
		inherited == nil || inherited.Provider != "" || inherited.Model != "" || got.Streams["unknown"].Configured != nil {
		t.Fatalf("wrong settings for agents without archives: %s", w.Body.String())
	}
	// Each agent has its own stage's; the workstream then has no single one.
	if s := got.Streams["split"]; s.Configured != nil || !s.Mixed {
		t.Errorf("split: %+v", s)
	}
	for _, a := range got.Agents {
		if want := map[string]string{"builder": "gpt-5", "finder": "claude-opus-4-6"}[a.Role]; a.WS == "split" && a.Configured.Model != want {
			t.Errorf("%s ran on %+v, want %s", a.Role, a.Configured, want)
		}
	}
}

func TestTokenUsageActivity(t *testing.T) {
	st := openTestStore(t)
	// Insert out of order. User messages don't occupy a slot; missing counters do.
	auditRow(t, st, "PRIVATE-last", "a", "report", "", 2)
	write := auditCall(0, 0, 0)
	write.TokenUsage.CachedTokenWrites = 8000
	write.Blocks = []MessageBlock{{Kind: "TOOL_CALL", ToolName: "PRIVATE"}}
	auditRow(t, st, "PRIVATE-first", "z", "builder", "", 1, write, AgentMessage{Role: "USER"},
		auditCall(6000, 8000, 10), auditCall(0, 0, 0), auditCall(50000, 0, 20), auditCall(0, 50000, 5))
	auditRow(t, st, "tie", "z", "gate", "r2/finder", 1, auditCall(30, 5, 1))
	w := httptest.NewRecorder()
	Handler(st, &Runner{}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/token-usage/summary?window=all", nil))
	var got struct {
		Agents  []agentUsage
		Streams map[string]streamUsage
		Total   usageGroup
	}
	if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE") || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Agents) != 3 {
		t.Fatal(w.Body.String())
	}
	first, gate, last := got.Agents[0], got.Agents[1], got.Agents[2]
	series, _ := json.Marshal(first.Series)
	if first.Key == "" || first.Key == gate.Key || first.WS != "z" || first.Created >= last.Created || gate.Role != "finder" || gate.Round != "r2" ||
		string(series) != `[[0,0,8000,0],[6000,8000,0,10],null,[50000,0,0,20],[0,50000,0,5]]` || last.Series == nil ||
		first.Total.Warm != 2 || first.Total.WarmInput != 6000 || got.Total.Warm != 3 || got.Total.WarmInput != 6030 ||
		got.Total.Writes != 8000 || got.Streams["z"].Parts["builder"].Writes != 8000 {
		t.Fatal(w.Body.String())
	}
}

func TestTokenUsageArchivedPairs(t *testing.T) {
	st := openTestStore(t)
	// Change one factor at a time. The last agent is a counterexample:
	// the gap varies within one history, despite the same instruction size.
	for _, v := range []struct {
		id           string
		chars, calls int
		tool         string
		gap          int64
	}{
		{"a", 100, 3, "PRIVATE1", 20}, {"b", 200, 3, "PRIVATE1", 40}, {"c", 100, 3, "PRIVATE2", 20}, {"d", 100, 5, "PRIVATE1", 20}, {"e", 100, 3, "PRIVATE1", 20},
	} {
		msgs := []AgentMessage{{Role: "SYSTEM", Text: strings.Repeat("π", v.chars)}, {Role: "USER"}}
		reads := int64(0)
		for i := range v.calls {
			m := auditCall(100, reads, 1)
			m.Blocks = []MessageBlock{{Kind: "TOOL_CALL", ToolName: v.tool}}
			msgs = append(msgs, m, AgentMessage{Role: "USER"})
			reads += 100 - v.gap
			if v.id == "e" && i == 1 {
				reads += 5
			}
		}
		auditRow(t, st, v.id, "test/compare", "builder", "", 1, msgs...)
	}
	h := Handler(st, &Runner{})
	got := auditReport(t, h, auditWindow)
	for _, want := range []string{"12 pairs, sum 275 vs 1700 archived uncached", "Constant within 4/5", "sys=100 S1(1 tools) 5 calls 4 pairs gap=20..20", "sys=200 S1(1 tools) 3 calls 2 pairs gap=40..40", "sys=100 S2(1 tools) 3 calls 2 pairs gap=20..20", "gap=15..20"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	writes := auditCall(20, 105, 1)
	writes.TokenUsage.CachedTokenWrites = 1
	auditRow(t, st, "reset", "test/reset", "builder", "", 1,
		auditCall(100, 0, 1), auditCall(100, 80, 1), auditCall(10, 90, 1), // shrinking context
		auditCall(500, 0, 1), auditCall(100, 480, 1), auditCall(500, 100, 1), // cache loss
		auditCall(0, 0, 0), auditCall(100, 100, 1), writes, auditCall(100, 200, 1))
	got = auditReport(t, h, auditWindow+"&ws=test%2Freset")
	if !strings.Contains(got, "2 pairs, sum 40") || !strings.Contains(got, "Excluded 3 possible resets/compactions") || !strings.Contains(got, "4 missing counters/cache writes") {
		t.Fatal(got)
	}
}

func TestTokenUsageCompactions(t *testing.T) {
	st := openTestStore(t)
	summary := func(input, reads, output int64) AgentMessage {
		m := auditCall(input, reads, output)
		m.Role = "SUMMARY"
		return m
	}
	// The reads after the first summary look like a warm pair with the call
	// before it, but its context was rewritten in between.
	auditRow(t, st, "twice", "long", "builder", "", 1, AgentMessage{Role: "SYSTEM"}, AgentMessage{Role: "USER"},
		auditCall(2000, 400_000, 10), AgentMessage{Role: "USER"}, summary(300_000, 0, 2800),
		auditCall(1000, 401_990, 20), summary(290_000, 5000, 1500), auditCall(31_000, 0, 30))
	auditRow(t, st, "never", "short", "builder", "", 1, auditCall(100, 0, 1), auditCall(30, 80, 1))
	h := Handler(st, &Runner{})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/token-usage/summary?window=all", nil))
	var got struct {
		Agents  []agentUsage
		Streams map[string]streamUsage
		Total   usageGroup
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Agents) != 2 {
		t.Fatal(w.Body.String())
	}
	twice := got.Agents[0]
	if want := (usageGroup{Uncached: 624_000, Reads: 806_990, Warm: 3, WarmInput: 293_000, Output: 4360, Calls: 5, Agents: 1, Covered: 1, Compactions: 2}); twice.Total != want ||
		got.Streams["long"].Total != want || got.Total.Compactions != 2 || len(twice.Series) != 5 || fmt.Sprint(twice.Compactions) != "[1 3]" ||
		*twice.Series[1] != (usageCall{300_000, 0, 0, 2800}) {
		t.Fatal(w.Body.String())
	}
	report := auditReport(t, h, auditWindow)
	for _, want := range []string{"7 measured calls · 2 compactions\n", "compactions: long 2/5/1:1 short 0/2/1:1\n", "1 pairs, sum 20", "Excluded 2 possible resets/compactions"} {
		if !strings.Contains(report, want) {
			t.Errorf("missing %q in %s", want, report)
		}
	}
	// Nothing new without a compaction.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/token-usage/summary?window=all&ws=short", nil))
	if only := w.Body.String() + auditReport(t, h, auditWindow+"&ws=short"); strings.Contains(only, "compactions\"") || strings.Contains(only, "compactions:") || strings.Contains(only, "· 0") {
		t.Fatal(only)
	}
}

type auditSessions struct {
	Sessions
	client *Client
}

func (s auditSessions) HeldSession(ws string) (*Client, HolderInfo, bool) {
	return s.client, HolderInfo{}, ws == "held"
}

func TestTokenUsageLiveDoesNotAddOrOverwrite(t *testing.T) {
	st := openTestStore(t)
	for _, id := range []string{"longer", "shorter", "gone"} {
		auditRow(t, st, id, "held", "builder", "", 1, auditCall(100, 0, 1), auditCall(30, 80, 1))
	}
	auditRow(t, st, "new", "held", "report", "", 1)
	auditRow(t, st, "released", "released", "builder", "", 1, auditCall(10, 0, 1))
	gql := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string
			Variables map[string]string
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || strings.Contains(req.Query, "content") {
			t.Error("expected counters-only query")
		}
		// One held session's engine predates compaction.
		if old := req.Variables["h"] == "longer"; old && strings.Contains(req.Query, "includeCompacted") {
			fmt.Fprint(w, `{"errors":[{"message":"Unknown argument \"includeCompacted\" on field \"Agent.messages\"."}]}`)
			return
		} else if want := map[bool]string{true: " messages", false: " " + allMessages}[old]; !strings.Contains(req.Query, want+" { role tokenUsage") {
			t.Errorf("read %s with %s", req.Variables["h"], req.Query)
		}
		msgs := []AgentMessage{auditCall(100, 0, 1)}
		switch req.Variables["h"] {
		case "longer":
			msgs = append(msgs, auditCall(30, 80, 1), auditCall(40, 90, 1))
		case "gone":
			fmt.Fprint(w, `{"errors":[{"message":"PRIVATE"}]}`)
			return
		case "shorter", "new":
		default:
			t.Error("unexpected live lookup")
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"agent": Conversation{Messages: msgs}}})
	}))
	defer gql.Close()
	h := Handler(st, &Runner{Sessions: auditSessions{client: &Client{BaseURL: gql.URL}}})
	got := auditReport(t, h, auditWindow+"&live=1")
	for _, want := range []string{"Uncached input 540 · cached reads 330 · output 9 · 9 measured calls", "Held live snapshots used 2, unavailable/shorter 2", "3 pairs, sum 60 vs 400 archived uncached", "2 calls 1 pairs gap=20..20"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	// The dashboard must pick the same snapshots, not add them to the archives.
	if _, err := st.db.Exec(`UPDATE agents SET created_at=?`, now()); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/token-usage/summary?window=24h", nil))
	var summary struct {
		Total             usageGroup
		Agents            []agentUsage
		Live, Unavailable int
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &summary) != nil || summary.Live != 2 || summary.Unavailable != 2 ||
		len(summary.Agents) != 5 || len(summary.Agents[0].Series) != 3 || *summary.Agents[0].Series[2] != (usageCall{40, 90, 0, 1}) ||
		len(summary.Agents[1].Series) != 2 || len(summary.Agents[2].Series) != 2 || len(summary.Agents[3].Series) != 1 ||
		summary.Total != (usageGroup{Uncached: 540, Reads: 330, Warm: 4, WarmInput: 130, Output: 9, Calls: 9, Agents: 5, Covered: 5}) {
		t.Fatal(w.Body.String())
	}
	if archived := auditReport(t, h, "/v1/token-usage?since=1970-01-01T00:00:00Z&until=9999-01-01T00:00:00Z"); !strings.Contains(archived, "Uncached input 400 · cached reads 240 · output 7 · 7 measured calls") {
		t.Fatal(archived)
	}
}
