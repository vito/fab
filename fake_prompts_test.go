package fab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"time"
)

// The fakeGQL's prompt queue, as the engine serves it per session (see
// promptqueue.go) at /s/<session>/v1/prompts. It exists only if
// e.promptQueues is set (an older engine 404s), and answers a session that
// opted in: one held by a fake session started with PromptQueueFlag (its
// proxy sends fakeOptInHeader), or one the test opted in with e.optIn.

const fakeOptInHeader = "X-Fake-Prompt-Queue"

var promptsPath = regexp.MustCompile(`^/s/([^/]+)/v1/prompts(?:/([^/]+))?$`)

type fakeQueue struct {
	pending []Prompt
	done    map[string]string // id -> answered | canceled
	answers map[string]PromptAnswer
	subs    map[chan fakeQueueEvent]struct{}
}

type fakeQueueEvent struct {
	name string
	data any
}

// queue is session's queue (under e.mu).
func (e *fakeGQL) queue(session string) *fakeQueue {
	if e.queues == nil {
		e.queues = map[string]*fakeQueue{}
	}
	q := e.queues[session]
	if q == nil {
		q = &fakeQueue{done: map[string]string{}, answers: map[string]PromptAnswer{}, subs: map[chan fakeQueueEvent]struct{}{}}
		e.queues[session] = q
	}
	return q
}

func (q *fakeQueue) publish(ev fakeQueueEvent) {
	for sub := range q.subs {
		select {
		case sub <- ev:
		default:
			delete(q.subs, sub)
			close(sub)
		}
	}
}

// ask queues p in session, as an agent's prompt would be, and returns its ID.
func (e *fakeGQL) ask(session string, p Prompt) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.promptSeq++
	if p.ID == "" {
		p.ID = fmt.Sprintf("p%d", e.promptSeq)
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	q := e.queue(session)
	q.pending = append(q.pending, p)
	q.publish(fakeQueueEvent{"added", p})
	return p.ID
}

// cancelPrompt cancels id, as its asker giving up does.
func (e *fakeGQL) cancelPrompt(session, id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queue(session).remove(id, "canceled")
}

func (q *fakeQueue) remove(id, reason string) bool {
	i := slices.IndexFunc(q.pending, func(p Prompt) bool { return p.ID == id })
	if i < 0 {
		return false
	}
	q.pending = slices.Delete(q.pending, i, i+1)
	q.done[id] = reason
	q.publish(fakeQueueEvent{"removed", map[string]string{"id": id, "reason": reason}})
	return true
}

// answerOf is how id was answered, if it was.
func (e *fakeGQL) answerOf(session, id string) (PromptAnswer, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, ok := e.queue(session).answers[id]
	return a, ok
}

// pendingIn is session's pending prompt IDs.
func (e *fakeGQL) pendingIn(session string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var ids []string
	for _, p := range e.queue(session).pending {
		ids = append(ids, p.ID)
	}
	return ids
}

// dropStreams ends session's event streams, as a restarted proxy would.
func (e *fakeGQL) dropStreams(session string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	q := e.queue(session)
	for sub := range q.subs {
		delete(q.subs, sub)
		close(sub)
	}
}

// streams is how many event streams session has open.
func (e *fakeGQL) streams(session string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.queue(session).subs)
}

func (e *fakeGQL) servePrompts(w http.ResponseWriter, r *http.Request, session, id string) {
	e.mu.Lock()
	supported, opted := e.promptQueues, e.optIn[session] || r.Header.Get(fakeOptInHeader) == "1"
	e.mu.Unlock()
	if !supported {
		http.NotFound(w, r)
		return
	}
	if !opted {
		http.Error(w, "this client did not opt in to the prompt queue", http.StatusForbidden)
		return
	}
	switch {
	case id == "" && r.Method == http.MethodGet && r.Header.Get("Accept") == "text/event-stream":
		ch := make(chan fakeQueueEvent, 64)
		e.mu.Lock()
		q := e.queue(session)
		q.subs[ch] = struct{}{}
		pending := slices.Clone(q.pending)
		e.mu.Unlock()
		defer func() {
			e.mu.Lock()
			if _, ok := q.subs[ch]; ok {
				delete(q.subs, ch)
				close(ch)
			}
			e.mu.Unlock()
		}()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		write := func(ev fakeQueueEvent) {
			data, _ := json.Marshal(ev.data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, data)
			fl.Flush()
		}
		for _, p := range pending {
			write(fakeQueueEvent{"added", p})
		}
		fmt.Fprint(w, ": keep-alive\n\n")
		fl.Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				write(ev)
			}
		}
	case id == "" && r.Method == http.MethodGet:
		e.mu.Lock()
		ps := slices.Clone(e.queue(session).pending)
		e.mu.Unlock()
		if ps == nil {
			ps = []Prompt{}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"prompts": ps})
	case id != "" && r.Method == http.MethodPost:
		var a PromptAnswer
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			http.Error(w, "invalid answer: "+err.Error(), http.StatusBadRequest)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		q := e.queue(session)
		i := slices.IndexFunc(q.pending, func(p Prompt) bool { return p.ID == id })
		if i < 0 {
			if reason, ok := q.done[id]; ok {
				http.Error(w, fmt.Sprintf("prompt %s was already %s", id, reason), http.StatusConflict)
				return
			}
			http.Error(w, "no prompt "+id, http.StatusNotFound)
			return
		}
		if err := a.Check(q.pending[i]); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		q.answers[id] = a
		q.remove(id, "answered")
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
