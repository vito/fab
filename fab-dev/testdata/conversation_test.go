package fab

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

// Installed only in the browser check's disposable build. DemoChief replies
// with text, so save one synthetic engine turn through the normal projection
// and store before starting the demo. No custom HTTP responses or routes.
func TestSeedConversation(t *testing.T) {
	const recording = `[
		{"role":"USER","content":[{"kind":"TEXT","text":"How is the export going?"}]},
		{"role":"ASSISTANT","content":[
			{"kind":"THINKING","text":"Check the brief and recent activity.","signature":"opaque-demo"},
			{"kind":"TEXT","text":"I'll check both sources."},
			{"kind":"TOOL_CALL","callId":"a","toolName":"brief","arguments":"{\"scope\":\"atlas/export\"}"},
			{"kind":"TOOL_CALL","callId":"b","toolName":"events","arguments":"{\"workstream\":\"atlas/export\"}"}]},
		{"role":"USER","content":[
			{"kind":"TOOL_RESULT","callId":"b","text":"The CSV build passed."},
			{"kind":"TOOL_RESULT","callId":"a","text":"Include order totals."}]},
		{"role":"ASSISTANT","content":[{"kind":"THINKING","text":"Compare the output with the totals requirement."}]}
	]`
	var messages []engineMessage
	if err := json.Unmarshal([]byte(recording), &messages); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	input := messages[0].Content[0].Text
	id, err := st.accept(ctx, "", input, "", true)
	if err != nil {
		t.Fatal(err)
	}
	history, err := st.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	x := history.latest()
	x.State = "interrupted"
	x.Output, err = publicOutput(messages, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}

	seed := func(input, reply string, drafts ...NoteInput) {
		id, err := st.accept(ctx, "", input, "", true)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range drafts {
			if _, err := (&Runner{Store: st}).changeProposal(ctx, id, "propose", proposalRequest{Turn: 1, Note: n}); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.checkpoint(ctx, turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1, Output: []AgentMessage{textMessage("ASSISTANT", reply)}}); err != nil {
			t.Fatal(err)
		}
	}
	seed("Should we keep weekly snapshots?", "A week is enough for recovery.", NoteInput{ID: "atlas/backups", Kind: "DECISION", Text: "Keep weekly snapshots for recovery."})
	for _, n := range []NoteInput{
		{ID: "atlas/import", Kind: "TASK", Text: "Import orders"},
		{ID: "atlas/export", Kind: "TASK", Text: "Export orders\n\nInclude all fields.", BlockedBy: []string{"atlas/import"}, Labels: []string{"repo:sample/atlas"}},
	} {
		if _, err := st.PutNote(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	seed("Can we ship the export before imports?", "Yes. Use **existing orders** and keep private fields out. I've updated the proposed brief and drafted the privacy rule separately.",
		NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export orders\n\nExport existing orders as CSV. Exclude private fields.", BlockedBy: []string{}},
		NoteInput{ID: "atlas/export/privacy", Kind: "DECISION", Text: "Leave private fields out of the CSV so customers can share it."})

	// Two confirmed proposals interleaved with text, a failed call and
	// a callback with no transcript checkpoint. No input text is a draft.
	incident, err := st.accept(ctx, "", "Why did the invoice retries spike?", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutNote(ctx, NoteInput{ID: "ledger/audit", Kind: "TASK", Text: "Audit invoice delivery"}); err != nil {
		t.Fatal(err)
	}
	var output []AgentMessage
	for i, n := range []NoteInput{
		{ID: "ledger/audit/replay", Kind: "RESULT", Text: "## Replay of 120 invoices\n\nThe timeout patch doubled retries. **Only slow responses changed.**\n\n| Cohort | Before | After |\n| --- | ---: | ---: |\n| Under 2 s | 0 | 0 |\n| 2–5 s | 12 | 24 |\n\nSource: `replay --batch 17`. Sandbox only; production latency may differ."},
		{ID: "ledger/retry", Kind: "TASK", Text: "Restore the invoice retry window\n\nKeep the existing approval step. Raise the timeout from **2 s to 5 s** for invoice delivery only.\n\n- Preserve the original idempotency key.\n- Verify a 3 s acknowledgment sends once.\n- At 6 s, retry once; never bill twice."},
		{ID: "ledger/retry/provider", Kind: "QUESTION", Text: "Test against which provider?", Options: []string{"Sandbox", "Stub"}, Recommended: "Sandbox"},
	} {
		p, err := (&Runner{Store: st}).changeProposal(ctx, incident, "propose", proposalRequest{Turn: 1, Note: n})
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			break
		}
		key := fmt.Sprint(i)
		lead := []string{"The first patch accounts for the increase. Here’s the replay.", "I’d restore the window before changing providers."}[i]
		output = append(output, textMessage("ASSISTANT", lead),
			AgentMessage{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "TOOL_CALL", ToolName: "proposeNote", CallID: key}}},
			AgentMessage{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: key, Text: "Pending owner review, not written: " + n.ID + " · version " + p.Version}}})
	}
	output = append(output,
		AgentMessage{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "TOOL_CALL", ToolName: "proposeNote", CallID: "failed", Arguments: json.RawMessage(`{"id":"ledger/retry","text":"Do not save"}`)}}},
		AgentMessage{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: "failed", Errored: true, Text: "Conflict"}}})
	if err := st.checkpoint(ctx, turn{threadSummary: threadSummary{ID: incident, State: "interrupted"}, Number: 1, Output: output}); err != nil {
		t.Fatal(err)
	}

	// One reply with parallel reads and several calls about the same task.
	mixed, err := st.accept(ctx, "", "Review the shipping rules and start the CSV download.", "", true)
	if err != nil {
		t.Fatal(err)
	}
	var calls, results []MessageBlock
	add := func(tool, args, result string, failed bool) {
		key := fmt.Sprint(len(calls))
		calls = append(calls, MessageBlock{Kind: "TOOL_CALL", ToolName: tool, CallID: key, Arguments: json.RawMessage(args)})
		if result != "" {
			results = append(results, MessageBlock{Kind: "TOOL_RESULT", CallID: key, Text: result, Errored: failed})
		}
	}
	add("notes", `{"limit":32}`, "32 shipping rules", false)
	for i := range 32 {
		add("readNote", fmt.Sprintf(`{"id":"shipping/rule-%d"}`, i), fmt.Sprintf("Shipping rule %d", i), false)
	}
	add("writeNote", `{"id":"shipping/csv-2"}`, "noted shipping/csv-2 (rev 1)", false)
	add("startWorkstream", `{"path":"shipping/csv"}`, "started shipping/csv-2: Download CSV", false)
	add("answerPrompt", `{"prompt":"shipping/csv-2:private-key","text":"private reply"}`, "private receipt", false)
	add("lookup", `{}`, "See the regional restrictions", false)
	add("writeNote", `{"id":"shipping/regions"}`, "Revision conflict", true)
	add("answerNote", `{"id":"shipping/fallback"}`, "", false)
	add("proposeNote", `{"id":"shipping/terms"}`, "Proposed a new rule", false)
	slices.Reverse(results)
	if _, err := (&Runner{Store: st}).changeProposal(ctx, mixed, "propose", proposalRequest{Turn: 1, Note: NoteInput{ID: "shipping/terms", Kind: "DECISION", Text: "Check regional restrictions before shipping."}}); err != nil {
		t.Fatal(err)
	}
	if err := st.checkpoint(ctx, turn{threadSummary: threadSummary{ID: mixed, State: "idle"}, Number: 1, Output: []AgentMessage{
		textMessage("ASSISTANT", "I’ll check the rules before starting the download."),
		{Role: "ASSISTANT", Blocks: calls}, {Role: "USER", Blocks: results},
		textMessage("ASSISTANT", "The download is underway. I couldn’t update the regional rules, so I’ve left a proposal for review."),
	}}); err != nil {
		t.Fatal(err)
	}

	// A long thread with many more inspections than outcomes. A late
	// action should promote the object without losing its earlier turns.
	for _, path := range []string{"inbox/retention", "inbox/limits", "inbox/archive"} {
		if _, err := st.PutNote(ctx, NoteInput{ID: path, Kind: "DECISION", Text: "Keep archived requests for one week."}); err != nil {
			t.Fatal(err)
		}
	}
	var long string
	for n := 1; n <= 36; n++ {
		input := fmt.Sprintf("Check the retention policy against sample %d.", n)
		reply := fmt.Sprintf("Sample %d stays within the limit. No change needed.", n)
		action := "readNote"
		switch n {
		case 1:
			input = "How long should we keep archived requests?"
			reply = "Compare /inbox/limits with the policy below.\n\n```text\n/inbox/limits\n```\n\nNot ~/inbox/limits or /inbox/limits/missing. See https://example.org:443/inbox/limits and [inbox/limits](https://example.org)."
		case 35:
			input = "Record a one-week retention window."
			action = "writeNote"
			reply = "Recorded the decision in `/inbox/retention`."
		case 36:
			input = "Does `/fab/intake/triage-box` need a change for the **/inbox** policy?"
			reply = "**No change needed.** /fab/intake/triage-box handles new requests. The window in `inbox/retention` only applies after archival.\n\nSee [the earlier discussion](/conversations/" + id + "?turn=1)."
		}
		long, err = st.accept(ctx, long, input, "gpt-5", true)
		if err != nil {
			t.Fatal(err)
		}
		x := turn{threadSummary: threadSummary{ID: long, State: "idle"}, Number: n, Output: []AgentMessage{
			{Role: "ASSISTANT", Blocks: []MessageBlock{
				{Kind: "TOOL_CALL", ToolName: action, CallID: "1", Arguments: json.RawMessage(`{"id":"inbox/retention"}`)},
				{Kind: "TOOL_CALL", ToolName: "readNote", CallID: "2", Arguments: json.RawMessage(`{"id":"inbox/archive"}`)},
			}},
			{Role: "USER", Blocks: []MessageBlock{
				{Kind: "TOOL_RESULT", CallID: "1", Text: "One week."},
				{Kind: "TOOL_RESULT", CallID: "2", Text: "Stored after processing."},
			}},
			textMessage("ASSISTANT", reply),
		}}
		if err := st.checkpoint(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
}
