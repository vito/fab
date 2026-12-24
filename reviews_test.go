package fab

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fab.db")
	var st *Store
	open := func() {
		var err error
		st, err = OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	open()
	defer func() { st.Close() }()
	ws, _, err := st.CreateWorkstream(t.Context(), Workstream{ID: "test/gate", Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	url := "/v1/workstreams/" + strings.ReplaceAll(ws.ID, "/", "%2F") + "/reviews"
	request := func(method, sub, body string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, url+sub, strings.NewReader(body))
		r.Host = "localhost"
		r.Header.Set("Content-Type", "application/json")
		Handler(st, &Runner{}).ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%d expected %d: %s", w.Code, status, w.Body)
		}
		return w.Body.String()
	}
	subject := func(nonce string) string {
		return fmt.Sprintf(`{"nonce":%q,"round":2,"head":"abc","labels":["one","two"],"previousNumbers":[1,2],"preexistingNumbers":[2]}`, nonce)
	}
	start := func(nonce string) grants {
		var g grants
		raw := request("POST", "", subject(nonce), 200)
		if err := json.Unmarshal([]byte(raw), &g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	key := rand.Text()
	g := start(key)
	post := func(token, fields string, status int) {
		t.Helper()
		request("POST", "/"+g.Run, `{"token":"`+token+`",`+fields+`}`, status)
	}
	const issue = `"kind":"finding","finding":{"claim":"broken","locations":[{"path":"file","line":1,"evidence":"code"}]}`
	const done = `"kind":"attest","expectedFindings":1`
	const rule = `"kind":"ruling","ruling":{"findings":[1,2],"lead":1,"why":"same"}`
	// A rejected finding may never reach the server. The intended count
	// must prevent completion even when the completion arrives first.
	post(g.Finders[0], `"kind":"complete"`, 409)
	post(g.Finders[0], `"kind":"attest","expectedFindings":null`, 409)
	post(g.Finders[0], done, 409)
	post(g.Finders[0], issue, 200)
	st.Close()
	open()
	for _, changed := range []string{
		strings.Replace(subject(key), `[1,2]`, `[2,3]`, 1),
		strings.Replace(subject(key), `[2]`, `[1]`, 1),
		strings.Replace(subject(key), `"two"`, `"other"`, 1),
		strings.Replace(subject(key), `}`, `,"maxRounds":5}`, 1),
	} {
		request("POST", "", changed, 409)
	}
	if start(key).Run != g.Run {
		t.Fatal("start replay changed run")
	}
	other := start(rand.Text())
	post(other.Finders[0], issue, 409)
	post(g.Finders[0], rule, 409)
	post(g.Editor, issue, 409)
	post(g.Finders[0], issue, 200)
	post(g.Finders[0], issue+`,"expectedFindings":1`, 409)
	post(g.Finders[0], `"kind":"attest","expectedFindings":2`, 409)
	post(g.Finders[0], `"kind":"attest","expectedFindings":0`, 409)
	post(g.Finders[0], done, 200)
	post(g.Finders[0], done, 200)
	post(g.Finders[0], issue, 200)
	post(g.Finders[0], strings.Replace(issue, "broken", "new", 1), 409)
	// The public summary survives the journal; a finding without one
	// stays without one.
	post(g.Finders[1], strings.Replace(issue, `]}`, `],"public":{"claim":"Visible claim","impact":"","observed":"","expected":"later"}}`, 1), 200)
	post(g.Coordinator, `"kind":"freeze"`, 200)
	post(g.Finders[1], done, 409)
	post(g.Editor, rule, 200)
	post(g.Editor, rule, 200)
	post(g.Editor, strings.Replace(rule, "same", "other", 1), 409)
	post(g.Coordinator, `"kind":"seal","outcome":{"agents":[{"failed":true}]}`, 200)
	post(g.Coordinator, `"kind":"seal"`, 200)
	post(g.Editor, `"kind":"attest","expectedFindings":2`, 409)
	post(g.Finders[0], done, 200) // lost response replayed after seal
	raw := request("GET", "", "", 200)
	var js []journal
	if json.Unmarshal([]byte(raw), &js) != nil || len(js) != 2 || len(js[0].Entries) != 4 || js[0].Entries[2].Actor != "two" || !js[0].Sealed || !strings.Contains(string(js[0].Outcome), `"failed":true`) || len(js[1].Entries) != 0 || strings.Contains(raw, g.Editor) || strings.Contains(raw, key) {
		t.Fatal(raw)
	}
	if e := js[0].Entries[1]; e.Kind != "complete" || e.ExpectedFindings == nil || *e.ExpectedFindings != 1 {
		t.Fatal(raw)
	}
	// Start twice across a restart, after an interrupted editor. An
	// interrupted coordinator on the next retry mustn't lose either origin.
	retry := func() grants {
		st.Close()
		open()
		// The target advances between attempts; the head may not.
		body := strings.Replace(subject(rand.Text()), `}`, `,"base":"`+rand.Text()+`","carryFrom":"`+g.Run+`"}`, 1)
		request("POST", "", strings.Replace(body, "abc", "def", 1), 409)
		request("POST", "", strings.Replace(body, `"round"`, `"since":"def","round"`, 1), 409)
		var next grants
		raw := request("POST", "", body, 200)
		if request("POST", "", body, 200) != raw || json.Unmarshal([]byte(raw), &next) != nil {
			t.Fatal("retry registration changed")
		}
		return next
	}
	first := g
	g = retry()
	post(g.Finders[0], issue, 200)
	post(g.Finders[0], issue, 200)
	post(g.Finders[0], `"kind":"candidates"`, 409)
	second := g
	g = retry()
	request("POST", "/"+second.Run, `{"token":"`+second.Finders[1]+`",`+issue+`}`, 409)
	var entries []submission
	got := request("POST", "/"+g.Run, `{"token":"`+g.Coordinator+`","kind":"candidates"}`, 200)
	if json.Unmarshal([]byte(got), &entries) != nil || len(entries) != 3 || entries[0].Origin.Run != first.Run || entries[1].Origin.Position != 3 || entries[2].Origin.Run != second.Run || entries[2].Origin.Position != 3 {
		t.Fatal(got)
	}
	// Carried entries from a namesake don't earn fresh coverage.
	post(g.Finders[0], done, 409)
	post(g.Finders[0], `"kind":"attest","expectedFindings":0`, 200)
	if p := js[0].Entries[2].Finding.Public; p == nil || p.Claim != "Visible claim" || p.Expected != "later" || js[0].Entries[0].Finding.Public != nil || strings.Count(raw, `"public"`) != 1 {
		t.Fatal(raw)
	}
}
