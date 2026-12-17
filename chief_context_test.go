package fab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestChiefCheckpointBoundary(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost=%t", lost), func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "fab.db")
			st, err := OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			id, err := st.accept(ctx, "", "same", "", false, screenshot(t, 1))
			if err != nil {
				t.Fatal(err)
			}
			h, err := st.thread(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			x := h.latest()
			x.Handle = "live"
			x.Output = []AgentMessage{textMessage("ASSISTANT", "earlier activity")}
			x.Followups = []followup{newFollowup(x, "summary", 0)}
			// A process exit between observing a replacement and committing
			// completion must not promote it to the next seed.
			x.ModelContext = []AgentMessage{textMessage("USER", "unfinished")}
			if err := st.checkpoint(ctx, x); err != nil {
				t.Fatal(err)
			}
			st.Close()
			st, err = OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			h, err = st.thread(ctx, id)
			if err != nil || h.latest().ModelContext != nil {
				t.Fatal(h, err)
			}

			// Insert a summary BEFORE the retained input. Its text also
			// matches a send with unknown delivery.
			img := x.Images[0]
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var q struct{ Query string }
				json.NewDecoder(r.Body).Decode(&q)
				if strings.Contains(q.Query, " state ") {
					fmt.Fprint(w, `{"data":{"agent":{"state":"IDLE"}}}`)
					return
				}
				if q.Query != chiefMessages {
					t.Errorf("unexpected write %s", q.Query)
				}
				fmt.Fprintf(w, `{"data":{"agent":{"messages":[
					{"role":"SYSTEM","content":[{"kind":"TEXT","text":"stale system"}]},
					{"role":"USER","content":[{"kind":"TEXT","text":"summary"}]},
					{"role":"USER","content":[{"kind":"TEXT","text":"same"},{"kind":"TEXT","text":"Private image 1 (%s; do not publish): %s"},{"kind":"IMAGE","data":"not for storage"}]},
					{"role":"ASSISTANT","content":[{"kind":"THINKING","text":"thinking","signature":"signed"},{"kind":"TEXT","text":"done"}]}
				]}}}`, img.ID, img.Caption)
			}))
			defer engine.Close()
			sessions := &adoptedChief{name: x.session()}
			if !lost {
				sessions.client = &Client{BaseURL: engine.URL}
			}
			runtime := EngineChief{Factory: &EngineFactory{Sessions: sessions}, Store: st}
			(&chiefWorker{}).run(&Runner{Store: st, Chief: runtime, ctx: ctx}, h, recoverChief)
			if _, err := st.accept(ctx, id, "same", "", false); err != nil {
				t.Fatal(err)
			}
			h, err = st.thread(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			seed := h.replay()
			if lost {
				if h[0].State != "interrupted" || h[0].ModelContext != nil || len(seed) != 4 || seed[1].Text != "earlier activity" || !strings.Contains(seed[2].Text, "without confirmation") {
					t.Fatal(h, seed)
				}
				return
			}
			if h[0].State != "idle" || len(h[0].Output) != 2 || len(seed) != 4 || seed[0].Text != "summary" || len(seed[1].Images) != 1 || seed[1].Images[0] != img || seed[2].Blocks[0].Signature != "signed" || seed[3].Text != "same" {
				t.Fatal(h, seed)
			}
			if pending := h[0].outstanding(); len(pending) != 1 || pending[0].SendState != "uncertain" {
				t.Fatal(pending)
			}
			data, _ := json.Marshal(seed)
			if strings.Contains(string(data), "stale system") || strings.Contains(string(data), "not for storage") {
				t.Fatal(string(data))
			}
			visible, _ := json.Marshal(h.detail())
			if strings.Contains(string(visible), "signed") || strings.Count(string(visible), "earlier activity") == 0 {
				t.Fatal(string(visible))
			}
		})
	}
}

func TestChiefDeliveryAcrossRewrite(t *testing.T) {
	x := turn{Number: 1, Input: "same"}
	x.Followups = append(x.Followups, newFollowup(x, "same", 0))
	x.Followups = append(x.Followups, newFollowup(x, "same", 1))
	c := &engineTurn{seed: []AgentMessage{textMessage("USER", "same")}}
	var before, after []engineMessage
	if err := json.Unmarshal([]byte(`[
		{"role":"USER","content":[{"kind":"TEXT","text":"same"}]},
		{"role":"USER","content":[{"kind":"TEXT","text":"Owner follow-up 1.1:\n"},{"kind":"TEXT","text":"same"}]}
	]`), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`[
		{"role":"USER","content":[{"kind":"TEXT","text":"summary"}]},
		{"role":"USER","content":[{"kind":"TEXT","text":"Owner follow-up 1.2:\n"},{"kind":"TEXT","text":"same"}]},
		{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"done"}]}
	]`), &after); err != nil {
		t.Fatal(err)
	}
	for _, messages := range [][]engineMessage{before, after, after} {
		out, err := c.project(messages, x.Followups)
		if err != nil {
			t.Fatal(err)
		}
		c.previous = out
	}
	if len(c.previous) != 3 || c.previous[0].SendIndex != 1 || c.previous[1].SendIndex != 2 || len(c.snapshot) != 3 || c.snapshot[0].Text != "summary" {
		t.Fatal(c.previous, c.snapshot)
	}
}
