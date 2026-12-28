package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

func toolStep(key, tool, args, result string) []AgentMessage {
	raw, _ := json.Marshal(args)
	return []AgentMessage{
		{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "TOOL_CALL", CallID: key, ToolName: tool, Arguments: raw}}},
		{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: key, Text: result}}},
	}
}

var compacted = AgentMessage{Role: summaryRole, Text: "PRIVATE HANDOFF", Blocks: []MessageBlock{{Kind: "TEXT", Text: "PRIVATE HANDOFF"}}}

// Each letter is a row: a reply, a confirmed Correction, a Summary. A
// trailing "?" is a send whose delivery is unknown.
func sketch(turns ...string) thread {
	var t thread
	for i, rows := range turns {
		x := turn{Number: i + 1, Input: fmt.Sprintf("input %d", i+1)}
		x.State = "idle"
		for j, r := range strings.TrimSuffix(rows, "?") {
			switch r {
			case 'S':
				x.Output = append(x.Output, compacted)
			case 'C':
				x.Followups = append(x.Followups, followup{Text: "more"})
				m := textMessage("USER", "more")
				m.SendState, m.SendIndex = "confirmed", len(x.Followups)
				x.Output = append(x.Output, m)
			default:
				x.Output = append(x.Output, textMessage("ASSISTANT", fmt.Sprintf("reply %d.%d", i+1, j)))
			}
		}
		if strings.HasSuffix(rows, "?") {
			x.Followups = append(x.Followups, followup{Text: "unsure"})
		}
		t = append(t, x)
	}
	return t
}

func TestConversationStart(t *testing.T) {
	for name, tc := range map[string]struct {
		history thread
		query   string
		want    omittedCounts
	}{
		"no compaction":       {history: sketch("rr", "rCr")},
		"first in its turn":   {history: sketch("rCr", "Sr"), want: omittedCounts{Turns: 1, Messages: 4, Followups: 1, Committed: 4}},
		"inside a turn":       {history: sketch("r", "rrSr"), want: omittedCounts{Turns: 1, Messages: 4, Gap: 2, Committed: 4}},
		"in the only turn":    {history: sketch("rSr"), want: omittedCounts{Messages: 1, Gap: 1, Committed: 1}},
		"at the very start":   {history: sketch("Srr")},
		"twice in a turn":     {history: sketch("r", "rSCrSr"), want: omittedCounts{Turns: 1, Messages: 6, Gap: 4, Followups: 1, Committed: 6}},
		"then another turn":   {history: sketch("rSr", "rSr", "r"), want: omittedCounts{Turns: 1, Messages: 5, Gap: 1, Committed: 5}},
		"nothing after it":    {history: sketch("r", "rS"), want: omittedCounts{Turns: 1, Messages: 3, Gap: 1, Committed: 3}},
		"after unsure sends":  {history: sketch("r?", "rSr?"), want: omittedCounts{Turns: 1, Messages: 4, Gap: 1, Followups: 1, Committed: 3}},
		"previous compaction": {history: sketch("rSr", "rSr", "r"), query: "omit=4", want: omittedCounts{Messages: 1, Gap: 1, Committed: 1}},
		"everything":          {history: sketch("rSr", "rSr", "r"), query: "omit=0"},
		"same start later on": {history: sketch("rSr", "rSr", "S"), query: "omit=5", want: omittedCounts{Turns: 1, Messages: 5, Gap: 1, Committed: 5}},
		"a shown turn":        {history: sketch("rSr", "rSr", "r"), query: "turn=3", want: omittedCounts{Turns: 1, Messages: 5, Gap: 1, Committed: 5}},
		"all of a turn":       {history: sketch("rSr", "SrSr", "r"), query: "turn=2", want: omittedCounts{Turns: 1, Messages: 4, Committed: 4}},
		"a hidden turn":       {history: sketch("r", "Sr", "Sr"), query: "turn=2", want: omittedCounts{Turns: 1, Messages: 2, Committed: 2}},
		"a hidden reply":      {history: sketch("rSr", "rSr", "r"), query: "message=3", want: omittedCounts{Messages: 1, Gap: 1, Committed: 1}},
		"the opener's own":    {history: sketch("rSr", "rSr", "r"), query: "message=4", want: omittedCounts{Turns: 1, Messages: 5, Gap: 1, Committed: 5}},
		"a hidden send":       {history: sketch("rSCr", "rSCr"), query: "followup=1&message=0", want: omittedCounts{Messages: 1, Gap: 1, Committed: 1}},
		"a shown send":        {history: sketch("rSCr", "rSCr"), query: "followup=2&message=0", want: omittedCounts{Turns: 1, Messages: 6, Gap: 1, Followups: 1, Committed: 6}},
		"no such place":       {history: sketch("rSr"), query: "turn=9&message=99&omit=x&slots=,", want: omittedCounts{Messages: 1, Gap: 1, Committed: 1}},
		"no such send":        {history: sketch("rSr"), query: "followup=9&message=1", want: omittedCounts{Messages: 1, Gap: 1, Committed: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			full := tc.history.detail()
			d := tc.history.detail()
			req := httptest.NewRequest("GET", "/?"+tc.query, nil)
			d.window(parseThreadView(req.URL.Query()))
			if d.Omitted != tc.want {
				t.Fatalf("got %+v, want %+v", d.Omitted, tc.want)
			}
			// The opener of the first turn, then everything from the start.
			opener := full.openers[tc.want.Turns]
			want := append([]AgentMessage{full.Messages[opener]}, full.Messages[tc.want.Messages+1:]...)
			if !reflect.DeepEqual(d.Messages, want) || opener != tc.want.Messages-tc.want.Gap {
				t.Fatalf("got %+v, want %+v", d.Messages, want)
			}
			// What a client counts itself adds up to the worker's cursor.
			base := len(tc.history)
			for _, x := range tc.history {
				base += len(x.Output)
			}
			if got := d.Omitted.Committed + committedRows(d); got != base {
				t.Fatalf("live base %d, want %d", got, base)
			}
			if raw, _ := json.Marshal(d); strings.Contains(string(raw), "HANDOFF") {
				t.Fatalf("summary sent: %s", raw)
			}
		})
	}
}

func committedRows(d threadDetail) (n int) {
	for _, m := range d.Messages {
		if m.SendState == "" || m.SendState == "confirmed" {
			n++
		}
	}
	return n
}

// The form of a question asked before the start moved below it, so the one
// that's left must not become live again because the later one is gone.
func TestWindowKeepsProjection(t *testing.T) {
	history := sketch("r", "r")
	ask := func(key string) []AgentMessage {
		return toolStep(key, "presentQuestion", `{"id":"atlas/format"}`, "presented atlas/format (rev 1)")
	}
	history[0].Output = append(ask("a"), compacted)
	history[1].Output = slices.Concat([]AgentMessage{compacted}, ask("b"), ask("c"))
	d := history.project(nil, map[string]discussionLink{"atlas/format": {Path: "atlas/format", Kind: "QUESTION"}}, nil)
	d.window(parseThreadView(nil))
	if len(d.Messages) != 6 || d.Omitted.Related != 1 || len(d.Related) != 1 || d.Related[0].Turn != 2 {
		t.Fatalf("%+v", d)
	}
	if a, b := d.Messages[2].Blocks[0].Activity, d.Messages[4].Blocks[0].Activity; !a.Later || b.Later {
		t.Fatal(a, b)
	}
}

// saveTurn runs one turn of a stored conversation to completion.
func saveTurn(t *testing.T, r *Runner, id, input, state string, drafts []NoteInput, output func(ps []proposal) []AgentMessage) (string, []proposal) {
	t.Helper()
	ctx := t.Context()
	id, err := r.Store.accept(ctx, id, input, "", false)
	if err != nil {
		t.Fatal(err)
	}
	h, err := r.Store.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	x := h.latest()
	var ps []proposal
	for _, n := range drafts {
		p, err := r.changeProposal(ctx, id, "propose", proposalRequest{Turn: x.Number, Note: n})
		if err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	x.State, x.Output, x.Handle = state, output(ps), "held"
	if err := r.Store.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	return id, ps
}

func rawThread(t *testing.T, srv *httptest.Server, path string) []byte {
	t.Helper()
	res, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 {
		t.Fatal(res.Status, err, string(body))
	}
	return body
}

// Two conversations with the same last turns, one after 200 long ones.
func TestConversationSizeIgnoresHistory(t *testing.T) {
	r := &Runner{Store: openTestStore(t)}
	putNotes(t, r, NoteInput{ID: "atlas/old", Kind: "DECISION", Text: "Keep it"})
	page := strings.Repeat("A line of a large tool result.\n", 700)
	tail := func(id string) string {
		id, _ = saveTurn(t, r, id, "Check the export", "idle", nil, func([]proposal) []AgentMessage {
			return slices.Concat(toolStep("a", "readNote", `{"id":"atlas/old"}`, page), []AgentMessage{compacted},
				toolStep("b", "events", `{"workstream":"atlas/export"}`, "Two runs failed"), []AgentMessage{textMessage("ASSISTANT", "Two failed.")})
		})
		id, _ = saveTurn(t, r, id, "Propose a fix", "idle", []NoteInput{{ID: "atlas/fix-" + strings.ToLower(id[:6]), Kind: "TASK", Text: "Fix the export"}}, func([]proposal) []AgentMessage {
			return []AgentMessage{textMessage("ASSISTANT", "Proposed.")}
		})
		return id
	}
	short := tail("")
	long := ""
	const extra = 200
	for i := range extra {
		draft := NoteInput{ID: fmt.Sprintf("atlas/old-%d", i), Kind: "TASK", Text: strings.Repeat("Requirement\n", 100)}
		var ps []proposal
		long, ps = saveTurn(t, r, long, "Earlier", "idle", []NoteInput{draft}, func([]proposal) []AgentMessage {
			return append(toolStep("a", "readNote", `{"id":"atlas/old"}`, page), textMessage("ASSISTANT", "See /atlas/old"))
		})
		if _, err := r.changeProposal(t.Context(), long, "dismiss", proposalRequest{Version: ps[0].Version, Note: draft}); err != nil {
			t.Fatal(err)
		}
	}
	tail(long)
	srv := httptest.NewServer(Handler(r.Store, nil))
	defer srv.Close()

	var normalize func(v any, offset float64) any
	normalize = func(v any, offset float64) any {
		switch v := v.(type) {
		case []any:
			for i := range v {
				v[i] = normalize(v[i], offset)
			}
		case map[string]any:
			for k, x := range v {
				switch k {
				case "omitted", "slot", "title", "id", "updatedAt", "createdAt", "version", "moveVersion":
					delete(v, k)
				case "turn":
					v[k] = x.(float64) - offset
				case "turns":
					for i, n := range x.([]any) {
						x.([]any)[i] = n.(float64) - offset
					}
				default:
					v[k] = normalize(x, offset)
				}
			}
		}
		return v
	}
	read := func(id string, turns int) (int, threadDetail, any) {
		raw := rawThread(t, srv, chats+"/"+id)
		var d threadDetail
		var v any
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		return len(raw), d, normalize(v, float64(turns))
	}
	small, a, wantBody := read(short, 0)
	big, b, body := read(long, extra)
	if !reflect.DeepEqual(body, wantBody) {
		t.Errorf("responses differ:\n%v\n%v", body, wantBody)
	}
	if a.Omitted != (omittedCounts{Messages: 2, Gap: 2, Committed: 2}) || b.Omitted != (omittedCounts{Turns: extra, Messages: 4*extra + 2, Gap: 2, Committed: 4*extra + 2, Related: extra}) {
		t.Error(a.Omitted, b.Omitted)
	}
	if b.Proposals[0].Slot != extra || b.Proposals[0].Earlier {
		t.Error(b.Proposals[0])
	}
	// Digits of the counts and positions, nothing else.
	if big-small > 64 {
		t.Errorf("%d bytes after %d more turns, %d without", big, extra, small)
	}
	before := len(rawThread(t, srv, chats+"/"+long+"?omit=0"))
	t.Logf("%d turns: %d bytes in full, %d by default; %d for the same conversation without them", extra+2, before, big, small)
	if before < 1000*1000 {
		t.Error("the whole thread should still be there", before)
	}
	var links struct{ Related []discussionLink }
	call(t, srv, "GET", chats+"/"+long+"/related", nil, 200, &links)
	if len(links.Related) != b.Omitted.Related+len(b.Related) || links.Related[0].Turn != 1 {
		t.Error(len(links.Related), b.Omitted.Related, len(b.Related))
	}
	call(t, srv, "GET", chats+"/missing/related", nil, 404, nil)
}

// chiefScript is a chief whose transcript the test writes.
type chiefScript struct {
	mu    sync.Mutex
	state string
	out   []AgentMessage
}

func (c *chiefScript) canStart() bool { return true }
func (c *chiefScript) open(context.Context, thread, bool) (chiefTurn, chiefSeed, error) {
	return c, chiefSeed{handle: "held"}, nil
}
func (c *chiefScript) observe(context.Context, ...followup) (string, []AgentMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state, slices.Clone(c.out), nil
}
func (c *chiefScript) control(_ context.Context, action chiefAction) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch action {
	case pauseChief:
		c.state = "paused"
	case resumeChief:
		c.state = "running"
	}
	return nil
}
func (c *chiefScript) send(context.Context, string) string { return "#1" }
func (c *chiefScript) set(state string, out ...AgentMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state, c.out = state, out
}

func TestEveryDetailStartsAtTheLastSummary(t *testing.T) {
	st := openTestStore(t)
	r := &Runner{Store: st, PollInterval: -1}
	say := func(s string) []AgentMessage { return []AgentMessage{textMessage("ASSISTANT", s)} }
	id, _ := saveTurn(t, r, "", "first", "idle", nil, func([]proposal) []AgentMessage { return say("BEFORE") })
	out := slices.Concat(say("BEFORE"), []AgentMessage{compacted}, say("after"))
	saveTurn(t, r, id, "second", "running", nil, func([]proposal) []AgentMessage { return out })
	chief := &chiefScript{state: "running", out: out}
	r.Chief = chief
	ctx, cancel := context.WithCancel(t.Context())
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(st, r))
	t.Cleanup(func() {
		srv.Close()
		cancel()
		r.chiefs.Range(func(_, v any) bool { <-v.(*chiefWorker).done; return true })
	})
	path := chats + "/" + id
	start := omittedCounts{Turns: 1, Messages: 3, Gap: 1, Committed: 3}
	check := func(what string, d threadDetail, want omittedCounts, rows int, turns ...string) {
		t.Helper()
		raw, _ := json.Marshal(d)
		if d.Omitted != want || len(d.Messages) != rows || strings.Contains(string(raw), "BEFORE") || strings.Contains(string(raw), "HANDOFF") {
			t.Errorf("%s: %s", what, raw)
		}
		for _, m := range d.Messages {
			if m.TurnState != "" {
				if len(turns) == 0 || m.Text != turns[0] {
					t.Errorf("%s: opener %q", what, m.Text)
					return
				}
				turns = turns[1:]
			}
		}
	}
	base := func(what string, d threadDetail) {
		t.Helper()
		v, ok := r.chiefs.Load(id)
		if !ok {
			t.Fatal(what, "no worker")
		}
		if c := v.(*chiefWorker).cursor.Load(); c.base != d.Omitted.Committed+committedRows(d) {
			t.Errorf("%s: live base %d, omitted %+v", what, c.base, d.Omitted)
		}
	}
	d := chatState(t, srv, path, "running")
	check("get", d, start, 3, "second")
	base("get", d)

	d = threadDetail{}
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "more"}, 202, &d)
	check("send", d, start, 4, "second")
	base("send", d) // a pending send is a row, not part of the base

	d = threadDetail{}
	call(t, srv, "POST", path+"/pause", nil, 200, &d)
	check("pause", d, start, 4, "second")
	d = threadDetail{}
	call(t, srv, "POST", path+"/messages", map[string]any{"text": "too late", "pausedTurn": 1}, 409, nil)
	call(t, srv, "POST", path+"/resume", nil, 200, &d)
	check("resume", d, start, 4, "second")

	// Another compaction, and the reply after it. A client can stay put.
	sent := textMessage("USER", "more")
	sent.SendState, sent.SendIndex, sent.Ref = "confirmed", 1, "#1"
	out = slices.Concat(out, []AgentMessage{sent, compacted}, say("second reply"))
	chief.set("running", out...)
	next := omittedCounts{Turns: 1, Messages: 6, Gap: 4, Followups: 1, Committed: 6}
	eventually(t, "second compaction", func() bool {
		d = threadDetail{}
		call(t, srv, "GET", path, nil, 200, &d)
		return d.Omitted == next
	})
	check("second compaction", d, next, 3, "second")
	base("second compaction", d)
	for _, q := range []string{"?omit=3", "?followup=1", "?message=5"} {
		d = threadDetail{}
		call(t, srv, "GET", path+q, nil, 200, &d)
		check(q, d, start, 6, "second")
	}
	d = threadDetail{}
	call(t, srv, "POST", path+"/pause?omit=3", nil, 200, &d)
	check("pause where it was", d, start, 6, "second")
	call(t, srv, "POST", path+"/resume", nil, 200, nil)

	// A failed turn without a holder is retried as another turn.
	chief.set("failed", out...)
	d = chatState(t, srv, path, "failed")
	check("failed", d, next, 3, "second")
	eventually(t, "worker retired", func() bool { _, busy := r.chiefs.Load(id); return !busy })
	failedAt := map[string]string{"failedAt": d.Conversation.UpdatedAt}
	chief.set("idle", say("done")...)
	d = threadDetail{}
	call(t, srv, "POST", path+"/retry", failedAt, 202, &d)
	check("retry", d, next, 4, "second", d.Messages[len(d.Messages)-1].Text)
	chatState(t, srv, path, "idle")
	eventually(t, "worker retired again", func() bool { _, busy := r.chiefs.Load(id); return !busy })
	d = threadDetail{}
	call(t, srv, "POST", path+"/messages", map[string]string{"text": "third"}, 202, &d)
	check("next turn", d, next, 6, "second", d.Messages[3].Text, "third")
}

func TestWindowProposals(t *testing.T) {
	r := &Runner{Store: openTestStore(t)}
	draft := func(name string) NoteInput { return NoteInput{ID: "atlas/" + name, Kind: "TASK", Text: name} }
	receipt := func(p proposal) []AgentMessage {
		return toolStep(p.Version, "proposeNote", `{}`, "Pending owner review, not written: "+p.Note.ID+" · version "+p.Version)
	}
	var settled []proposal
	id, ps := saveTurn(t, r, "", "first", "idle", []NoteInput{draft("old-pending"), draft("old-settled")}, func(ps []proposal) []AgentMessage {
		return slices.Concat(receipt(ps[0]), receipt(ps[1]))
	})
	pending := ps[0]
	settled = append(settled, ps[1])
	_, ps = saveTurn(t, r, id, "second", "idle", []NoteInput{draft("above"), draft("above-pending"), draft("below"), draft("unplaced")}, func(ps []proposal) []AgentMessage {
		return slices.Concat(receipt(ps[0]), receipt(ps[1]), []AgentMessage{compacted}, receipt(ps[2]))
	})
	settled = append(settled, ps[0], ps[2], ps[3])
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	path := chats + "/" + id
	for _, p := range settled {
		call(t, srv, "POST", path+"/proposals/dismiss", proposalRequest{Version: p.Version, Note: NoteInput{ID: p.Note.ID}}, 200, nil)
	}
	get := func(query string) (threadDetail, []string) {
		t.Helper()
		var d threadDetail
		call(t, srv, "GET", path+query, nil, 200, &d)
		var got []string
		for _, p := range d.Proposals {
			line := fmt.Sprintf("%d %s", p.Slot, strings.TrimPrefix(p.Note.ID, "atlas/"))
			if p.Earlier {
				line += " earlier"
			}
			got = append(got, line)
		}
		return d, got
	}
	d, got := get("")
	if want := []string{"0 old-pending earlier", "3 above-pending earlier", "4 below", "5 unplaced"}; !slices.Equal(got, want) || d.Conversation.Pending != 2 {
		t.Fatal(got, d.Conversation.Pending)
	}
	if d.Proposals[0].Version != pending.Version {
		t.Fatal(d.Proposals[0])
	}
	if _, got := get("?slots=1,99"); !slices.Contains(got, "1 old-settled earlier") || len(got) != 5 {
		t.Fatal(got)
	}
	if _, got := get("?omit=0"); !slices.Equal(got, []string{"0 old-pending", "1 old-settled", "2 above", "3 above-pending", "4 below", "5 unplaced"}) {
		t.Fatal(got)
	}
	// Still reviewable, and then gone from the default start.
	call(t, srv, "POST", path+"/proposals/accept", proposalRequest{Version: d.Proposals[0].Version, Note: NoteInput{ID: d.Proposals[0].Note.ID}}, 200, nil)
	if n, _, err := r.Store.Note(t.Context(), "atlas/old-pending"); err != nil || n.Text != "old-pending" {
		t.Fatal(n, err)
	}
	if d, got := get(""); len(got) != 3 || got[0] != "3 above-pending earlier" || d.Conversation.Pending != 1 {
		t.Fatal(got, d.Conversation.Pending)
	}
}

// Every search hit is in the response that asks for it, at the position the
// omitted counts give.
func TestSearchHitsInHiddenHistory(t *testing.T) {
	r := &Runner{Store: openTestStore(t)}
	history := sketch("rSCr", "rSr", "Sr")
	history[0].Output = append(history[0].Output, toolStep("a", "events", `{}`, "needle in a result")...)
	for i := range history {
		for j := range history[i].Output {
			if m := &history[i].Output[j]; m.Role != summaryRole && m.Blocks[0].Kind == "TEXT" {
				m.Text += " needle"
				m.Blocks[0].Text = m.Text
			}
		}
	}
	id := ""
	for _, x := range history {
		var err error
		if id, err = r.Store.accept(t.Context(), id, x.Input, "", false); err != nil {
			t.Fatal(err)
		}
		x.ID = id
		if err := r.Store.checkpoint(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	var page conversationResults
	call(t, srv, "GET", chats+"/search?activity=true&q=needle", nil, 200, &page)
	if len(page.Hits) != 7 {
		t.Fatal(page.Hits)
	}
	needle := regexp.MustCompile("needle")
	kinds := map[string]bool{}
	for _, h := range page.Hits {
		query := fmt.Sprintf("?message=%d", h.Message)
		if h.Followup > 0 {
			query += fmt.Sprintf("&followup=%d", h.Followup)
			kinds["followup"] = true
		}
		kinds[h.Kind] = true
		var d threadDetail
		call(t, srv, "GET", chats+"/"+id+query, nil, 200, &d)
		at := h.Message - d.Omitted.Messages
		if at < 1 || at >= len(d.Messages) || !needle.MatchString(d.Messages[at].Blocks[h.Block].Text) {
			t.Errorf("%+v at %d of %+v", h, at, d)
		}
		if h.Followup > 0 && d.Messages[at].SendState == "" {
			t.Errorf("%+v isn't a send: %+v", h, d.Messages[at])
		}
	}
	if !kinds["followup"] || !kinds["chief"] || !kinds["result"] {
		t.Fatal(kinds)
	}
}
