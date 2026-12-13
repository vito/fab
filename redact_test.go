package fab

import (
	"encoding/json"
	"strings"
	"testing"
)

// quoteLines quotes text as factory/rules.dang's quoted does.
func quoteLines(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}
	return strings.Join(lines, "\n")
}

// A relayed answer is redacted however it is carried on: verbatim, in the
// brief, quoted in a steer, in a new builder's quoted brief, quoted twice;
// raw or in JSON, with or without HTML escaping. Another answer to the
// same note is not.
func TestScrubRelayedAnswer(t *testing.T) {
	msg := "The owner answered note a/b.\nQuestion: SECRET-Q <x>\nsecond line\n\nAnswer: SECRET-A & more"
	rs := redactionsOf(DeleteQuote{WS: "w", Note: "a/b", Via: "steer", text: msg})
	brief := "Keep\n\nSteer from the owner: " + msg
	forms := map[string]string{
		"verbatim":      msg,
		"brief":         brief,
		"steer":         "The owner steers this work:\n" + quoteLines(msg) + "\n\nAdjust.",
		"quoted brief":  "The work:\n" + quoteLines(brief) + "\nGo.",
		"quoted twice":  quoteLines(quoteLines(msg)),
	}
	for name, s := range forms {
		html, _ := json.Marshal(map[string]string{"text": s})
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		e.Encode(map[string]string{"text": s})
		for enc, in := range map[string]string{"raw": s, "json": b.String(), "jsonhtml": string(html)} {
			out := scrub(in, rs)
			if strings.Contains(out, "SECRET") || !strings.Contains(out, "The owner answered note a/b (since deleted).") {
				t.Errorf("%s, %s: %q", name, enc, out)
			}
			if enc != "raw" && !json.Valid([]byte(out)) {
				t.Errorf("%s, %s: not JSON: %s", name, enc, out)
			}
		}
	}
	other := strings.Replace(msg, "SECRET-A & more", "a different answer", 1)
	if out := scrub(other, rs); out != other {
		t.Errorf("another answer was redacted: %q", out)
	}
	// The form for a workstream it held up names that one too.
	blocked := "The owner answered note a/b, which this workstream (c) waits on.\nQuestion: SECRET-Q\nAnswer: SECRET-A"
	rs = redactionsOf(DeleteQuote{WS: "c", Note: "a/b", Via: "steer", text: blocked})
	if out := scrub("x "+quoteLines(blocked), rs); strings.Contains(out, "SECRET") {
		t.Errorf("blocked: %q", out)
	}
}
