package fab

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// Project before the chief formats tool results, including indirect reads
// through overview, needs, workstream details and events. Keep references,
// not questions, choices, subjects or answers. The owner UI sees full cards.
func conversationPrompt(r *http.Request, p *PromptRecord) {
	if r.Header.Get("X-Fab-Persistent") == "1" {
		*p = PromptRecord{WS: p.WS, Resolution: p.Resolution, Prompt: Prompt{
			ID: p.ID, CreatedAt: p.CreatedAt, Type: "private",
		}}
	}
}

// A relay can be deleted later. Never copy its contents into permanent
// model history, even as part of an appended brief or a quoted steer.
// Omit the rest of the containing string: answers can span multiple lines.
func withoutRelays(raw json.RawMessage) json.RawMessage {
	if !strings.Contains(string(raw), answeredNotePrefix) {
		return raw
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	var visit func(any) any
	visit = func(v any) any {
		switch a := v.(type) {
		case string:
			if before, _, ok := strings.Cut(a, answeredNotePrefix); ok {
				return before + "[note relay omitted]"
			}
		case []any:
			for i, x := range a {
				a[i] = visit(x)
			}
		case map[string]any:
			for k, x := range a {
				a[k] = visit(x)
			}
		}
		return v
	}
	out, _ := json.Marshal(visit(value))
	return out
}

func conversationFeed(r *http.Request, entries []FeedEntry) []FeedEntry {
	if r.Header.Get("X-Fab-Persistent") == "1" {
		for i, e := range entries {
			if strings.HasPrefix(e.Type, "prompt.") {
				var ref struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(e.Data, &ref)
				entries[i].Data, _ = json.Marshal(ref)
			} else if e.Type == "note.recorded" || e.Type == "note.answered" {
				// The same page can also carry the source note revisions.
				var note map[string]json.RawMessage
				_ = json.Unmarshal(e.Data, &note)
				delete(note, "text")
				entries[i].Data, _ = json.Marshal(note)
			} else {
				entries[i].Data = withoutRelays(e.Data)
			}
		}
	}
	return entries
}

func (s *server) conversations(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.threads(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	list = slices.DeleteFunc(list, func(c threadSummary) bool { return !s.r.ownsThread(c.ID) })
	writeJSON(w, http.StatusOK, map[string]any{"conversations": list})
}

func (s *server) conversation(w http.ResponseWriter, r *http.Request) {
	if !s.r.ownsThread(r.PathValue("id")) {
		storeError(w, ErrNotFound)
		return
	}
	t, err := s.st.thread(r.Context(), r.PathValue("id"))
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t.detail())
}

func (s *server) sendConversation(w http.ResponseWriter, r *http.Request) {
	var in struct{ Text, Model string }
	if !readBody(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	if strings.TrimSpace(in.Text) == "" || (id != "" && in.Model != "") {
		httpError(w, 400, errors.New("text required; choose a model only on creation"))
		return
	}
	if s.r.Chief == nil || !s.r.Chief.canStart() || s.r.ctx == nil || s.r.ctx.Err() != nil {
		httpError(w, 503, errors.New("chief unavailable"))
		return
	}
	id, err := s.st.accept(r.Context(), id, in.Text, strings.TrimSpace(in.Model), s.r.demoChief())
	if err != nil {
		conversationError(w, err)
		return
	}
	// After commit a disconnected browser cannot cancel dispatch.
	t, err := s.st.thread(s.r.ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	s.r.watchChief(t, false)
	writeJSON(w, http.StatusAccepted, t.detail())
}

func (s *server) controlConversation(w http.ResponseWriter, r *http.Request) {
	if err := s.r.controlChief(r.Context(), r.PathValue("id"), strings.HasSuffix(r.Pattern, "/pause")); err != nil {
		conversationError(w, err)
		return
	}
	s.conversation(w, r)
}

func conversationError(w http.ResponseWriter, err error) {
	if errors.Is(err, errBusy) {
		httpError(w, http.StatusConflict, err)
		return
	}
	storeError(w, err)
}
