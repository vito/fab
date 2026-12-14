package fab

import (
	"encoding/json"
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
}
