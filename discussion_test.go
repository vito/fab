package fab

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestProposalPlacement(t *testing.T) {
	ps := []proposal{
		{Turns: []int{1, 2}, Version: "settled", ChiefAnchor: "edited", AcceptedFrom: "owner"},
		{Turns: []int{2}, Version: "missing"},
		{Turns: []int{2}, Version: "corrected", ChiefAnchor: "retargeted", Operation: "move"},
	}
	attempt := func(id, version string, failed bool) *toolCall {
		return &toolCall{
			block:   &MessageBlock{CallID: id, ToolName: "editNoteProposal"},
			results: []*MessageBlock{{Text: "Pending owner review, not written: x · version " + version, Errored: failed}},
		}
	}
	calls := []*toolCall{attempt("old", "initial", false), attempt("ok", "edited", false),
		attempt("failed", "missing", true), attempt("ambiguous", "missing", false)}
	calls[3].ambiguous = true
	placeProposals(1, calls, ps)
	if calls[1].block.Activity != nil {
		t.Fatal("placed the current document in an earlier turn")
	}
	move := attempt("move", "retargeted", false)
	move.block.ToolName = "proposeNoteMove"
	move.results[0].Text = "Pending owner review, not moved: x → y · version retargeted"
	placeProposals(2, append(calls, move), ps)
	if a := move.block.Activity; a == nil || a.Proposal != "corrected" {
		t.Fatal("missing inline move after owner correction")
	}
	// The saved steer goes where its receipt is, never on a failed attempt
	// or on arguments alone. A version with no receipt stays unplaced.
	steers := []proposal{
		{Turns: []int{2}, Version: "sent", ChiefAnchor: "drafted", AcceptedFrom: "drafted", State: "sent", Operation: steerOperation, Steer: &steerDraft{Workstream: "x"}},
		{Turns: []int{2}, Version: "uncheckpointed", State: "pending", Operation: steerOperation, Steer: &steerDraft{Workstream: "y"}},
	}
	drafted, refused := attempt("steer", "drafted", false), attempt("refused", "uncheckpointed", true)
	drafted.block.ToolName, refused.block.ToolName = "proposeSteer", "proposeSteer"
	drafted.results[0].Text = "Pending owner review, not sent: x · version drafted"
	placeProposals(2, []*toolCall{refused, drafted}, steers)
	if a := drafted.block.Activity; a == nil || a.Proposal != "sent" || refused.block.Activity != nil {
		t.Fatal("misplaced steer", a, refused.block.Activity)
	}
	// With its versions kept, every call that wrote a draft leads to it.
	kept := []proposal{{Turns: []int{1, 2}, Version: "now", receipts: []string{"initial", "owner", "again", "now"}}}
	wrote := []*toolCall{attempt("first", "initial", false), attempt("later", "again", false)}
	placeProposals(1, wrote[:1], kept)
	placeProposals(2, wrote[1:], kept)
	for i, c := range wrote {
		if a := c.block.Activity; a == nil || a.Proposal != "now" || a.Revised != (i > 0) {
			t.Fatal("lost an earlier version's call", i, a)
		}
	}
	for i, c := range calls {
		if i == 1 {
			if a := c.block.Activity; a == nil || a.Proposal != "settled" || !a.Revised {
				t.Fatal("owner edit or settlement lost the chief receipt")
			}
		} else if c.block.Activity != nil {
			t.Fatalf("promoted %s", c.block.CallID)
		}
	}
}

// Only an explicit request puts a question's form in the conversation, and
// only the last one keeps it.
func TestQuestionPlacement(t *testing.T) {
	const q = "atlas/export/format"
	objects := map[string]discussionLink{"atlas/saved": {Path: "atlas/saved", Kind: "DECISION"}}
	for _, id := range []string{q, "atlas/a", "atlas/b", "atlas/new"} {
		objects[id] = discussionLink{Path: id, Kind: "QUESTION"}
	}
	type step struct{ tool, path, receipt string }
	reply := func(n int, steps ...step) turn {
		x := turn{Number: n, Input: "Compare /" + q + " with /atlas/a"}
		for i, s := range steps {
			key := fmt.Sprint(i)
			x.Output = append(x.Output,
				AgentMessage{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "TOOL_CALL", CallID: key, ToolName: s.tool, Arguments: json.RawMessage(`{"id":"/` + s.path + `"}`)}}},
				AgentMessage{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: key, Text: s.receipt, Errored: s.receipt == "failed"}}})
		}
		return x
	}
	present := func(path string) step { return step{"presentQuestion", path, "presented " + path + " (rev 2)"} }
	propose := step{"proposeNote", q, "Pending owner review, not written: " + q + " · version v"}
	draft := func(state string, turn int) []proposal {
		return []proposal{{State: state, Turns: []int{turn}, Version: "v", Note: Note{ID: q, Kind: "QUESTION"}}}
	}
	for name, tc := range map[string]struct {
		history thread
		ps      []proposal
		want    []string
	}{
		"reads and mentions": {history: thread{reply(1, step{"readNote", q, "a note"}, step{"readNote", "atlas/b", "presented atlas/b (rev 1)"}), reply(2)}},
		"not confirmed":      {history: thread{reply(1, step{"presentQuestion", q, "failed"}, step{"presentQuestion", "atlas/a", "unknown"}, present("atlas/deleted"))}},
		"later reads and revisions stay put": {
			history: thread{reply(1, present(q)), reply(2, step{"readNote", q, "a note"}, step{"writeNote", q, "noted " + q + " (rev 3): QUESTION OPEN"})},
			want:    []string{"1 presented " + q},
		},
		"presented again": {
			history: thread{reply(1, present(q), present("atlas/a")), reply(2, present(q), present(q))},
			want:    []string{"1 presented " + q + " later", "1 presented atlas/a", "2 presented " + q + " later", "2 presented " + q},
		},
		"former path": {
			history: thread{reply(1, present("atlas/old")), reply(2, present(q))},
			want:    []string{"1 presented " + q + " later", "2 presented " + q},
		},
		"direct write": {
			history: thread{reply(1, step{"writeNote", "atlas/new", "noted atlas/new (rev 1): QUESTION OPEN, the owner's to answer"}, step{"writeNote", "atlas/b", "noted atlas/b (rev 1): TASK OPEN"})},
			want:    []string{"1 recorded atlas/new"},
		},
		"answered since":                  {history: thread{reply(1, present("atlas/saved"))}, want: []string{"1 presented atlas/saved"}},
		"saved proposal, then presented":  {thread{reply(1), reply(2, present(q))}, draft("accepted", 1), []string{"2 presented " + q}},
		"presented, then saved proposal":  {thread{reply(1, present(q)), reply(2)}, draft("accepted", 2), []string{"1 presented " + q + " later"}},
		"saved proposal in the same turn": {thread{reply(1, present(q), propose)}, draft("accepted", 1), []string{"1 presented " + q + " later"}},
		"pending proposal":                {thread{reply(1, present(q), propose)}, draft("pending", 1), []string{"1 presented " + q}},
	} {
		t.Run(name, func(t *testing.T) {
			d := tc.history.project(formerPaths{"atlas/old": q}, objects, tc.ps)
			var got []string
			n := 0
			for _, msg := range d.Messages {
				if msg.Role == "USER" && msg.Blocks[0].Kind == "TEXT" {
					n++
				}
				for _, b := range msg.Blocks {
					if a := b.Activity; a != nil && a.Question != "" {
						at := fmt.Sprintf("%d %s %s", n, a.Question, a.Path)
						if a.Later {
							at += " later"
						}
						got = append(got, at)
					}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestConversationActivity(t *testing.T) {
	const path = "atlas/export-2"
	call := func(id, name, args string) MessageBlock {
		return MessageBlock{Kind: "TOOL_CALL", CallID: id, ToolName: name, Arguments: json.RawMessage(args)}
	}
	result := func(id, text string) MessageBlock {
		return MessageBlock{Kind: "TOOL_RESULT", CallID: id, Text: text}
	}
	failed := result("failed", "private error")
	failed.Errored = true
	calls := []MessageBlock{
		call("write", "writeNote", `"{\"id\":\"/atlas/old\"}"`),
		call("start", "startWorkstream", `{"path":"atlas/export"}`),
		call("answer", "answerNote", `{"id":"atlas/format"}`),
		call("question", "answerQuestion", `{"id":"atlas/export-2:Q-2"}`),
		call("prompt", "answerPrompt", `{"prompt":"atlas/export-2:private-id","text":"private reply"}`),
		call("steer", "steer", `{"workstream":"atlas/export-2"}`),
		call("notify", "notify", `{"workstreams":["/atlas/export-2"]}`),
		call("tick", "tick", `{"workstream":"atlas/export-2"}`),
		call("read", "readNote", `{"id":"atlas/export-2"}`),
		call("list", "notes", `{"limit":32}`),
		call("gone", "writeNote", `{"id":"atlas/gone"}`),
		call("failed", "answerPrompt", `{"prompt":"atlas/export-2:private-key"}`),
		call("missing", "tick", `{"workstream":"atlas/export-2"}`),
		call("bad", "startWorkstream", `{"path":"atlas/export"}`),
		call("draft", "proposeNote", `{"id":"atlas/export-2"}`),
		call("unknown", "other", `{}`),
		call("", "writeNote", `{"id":"atlas/export-2"}`),
		call("shared", "answerPrompt", `{"prompt":"atlas/export-2:private-key"}`),
		call("shared", "writeNote", `{"id":"atlas/export-2"}`),
	}
	results := []MessageBlock{result("start", "started atlas/export-2: Export"), result("write", "ok"),
		result("question", "ok"), result("answer", "ok"), result("tick", "ok"), result("steer", "ok"),
		result("prompt", "private receipt"), result("read", "note"), result("list", "32 notes"),
		result("gone", "ok"), failed, result("bad", "not started"), result("draft", "ok"), result("unknown", "ok"), result("", "ok"),
		result("shared", "private receipt"), result("notify", "ok")}
	history := thread{
		{Number: 1, Output: []AgentMessage{{Role: "ASSISTANT", Blocks: calls}, {Role: "USER", Blocks: results}}},
		{Number: 2, Output: []AgentMessage{{Role: "USER", Blocks: []MessageBlock{result("missing", "ok")}}}},
	}
	d := history.project(formerPaths{"atlas/old": path}, map[string]discussionLink{
		path:           {Path: path, Kind: "TASK", Phase: "build"},
		"atlas/format": {Path: "atlas/format", Kind: "QUESTION"},
	}, nil)
	want := []toolActivity{
		{Verb: "Wrote note", Path: path, Target: "note"},
		{Verb: "Started workstream", Path: path, Target: "workstream"},
		{Verb: "Answered question", Path: "atlas/format", Target: "note"},
		{Verb: "Answered question", Path: path, Target: "workstream"},
		{Verb: "Answered prompt", Path: path, Target: "workstream"},
		{Verb: "Steered workstream", Path: path, Target: "workstream"},
		{Verb: "Notified workstream", Path: path, Target: "workstream"},
		{Verb: "Ticked workstream", Path: path, Target: "workstream"},
		{Read: "note"}, {Read: "note list"}, {Verb: "Wrote note", Path: "atlas/gone"},
	}
	for i, b := range d.Messages[1].Blocks {
		if i < len(want) {
			if b.Activity == nil || *b.Activity != want[i] {
				t.Errorf("call %q: got %+v, want %+v", b.CallID, b.Activity, want[i])
			}
		} else if b.Activity != nil {
			t.Errorf("promoted %q: %+v", b.CallID, b.Activity)
		}
	}
	if len(d.Related) != 2 || d.Related[0].Relation != "Ticked workstream" {
		t.Fatal(d.Related)
	}
	raw, err := json.Marshal(d)
	if err != nil || strings.Contains(string(raw), "private") || !strings.Contains(string(calls[4].Arguments), "private") || results[6].Text != "private receipt" || calls[0].Activity != nil {
		t.Fatal("private payload exposed or original changed", err)
	}
	q := conversationSearch{activity: true, pattern: regexp.MustCompile("private")}
	q.search(history, nil, func(h conversationHit) bool { t.Fatal("private search hit", h); return false })
}
