package fab

import (
	"errors"
	"net/http"
	"slices"
	"strings"
)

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
	if s.r.Chief == nil || s.r.ctx == nil || s.r.ctx.Err() != nil {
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
