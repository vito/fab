package fab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Immutable checkpoint fence. A stream can only preview the very next
// assistant message. An unmatched step (including dropped telemetry) falls
// back to normal transcript reads, never a textual prefix guess.
type replyCursor struct {
	session, handle, state, generation string
	base, next                         int
}

func (x turn) nextStep() int {
	next := 1
	for _, m := range x.Output {
		if m.Role == "ASSISTANT" {
			next++
		}
	}
	return next
}

func (w *chiefWorker) publishCursor(base int, x turn) {
	w.cursor.Store(&replyCursor{x.session(), x.Handle, x.State, x.LastFailedAt, base + len(x.Output), x.nextStep()})
}

// Sample replaceable snapshots only while someone is watching. No browser
// writes or per-subscriber queues in the worker or OTLP export path.
func (s *server) liveReply(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, ok := s.r.chiefs.Load(id)
	if !ok || !s.r.ownsThread(id) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	worker := v.(*chiefWorker)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	write := func(msg string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(3 * time.Second))
		defer rc.SetWriteDeadline(time.Time{})
		_, err := fmt.Fprintf(w, "data: %s\n\n", msg)
		return err == nil && rc.Flush() == nil
	}
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	var info HolderInfo
	var last string
	var sent time.Time
	for {
		select {
		case <-r.Context().Done():
			return
		case <-worker.done:
			write("null")
			return
		case <-tick.C:
		}
		c := worker.cursor.Load()
		if c == nil {
			continue
		}
		if c.state != "running" {
			write("null")
			return
		}
		if info.DisplayPort == 0 {
			if hs, ok := s.r.Sessions.(heldSessioner); ok {
				_, info, _ = hs.HeldSession(c.session)
			}
			if info.DisplayPort == 0 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		f, ok := info.display(r.Context(), "GET", c.handle)
		if !ok {
			write("null")
			return
		}
		if worker.cursor.Load() != c {
			continue
		}
		// Never show a previous loop's partial reply, even if the reset
		// failed or this holder predates retry support.
		// A compaction precedes its step, so only the loop has to match.
		if f.Generation != c.generation {
			f.Compaction = nil
		}
		if f.Generation != c.generation || f.Step != c.next {
			f.Blocks, f.Tools = []displayBlock{}, 0
		}
		data, _ := json.Marshal(struct {
			Base       int                `json:"base"`
			Blocks     []displayBlock     `json:"blocks"`
			Tools      int                `json:"tools"`
			Compaction *displayCompaction `json:"compaction,omitempty"`
		}{c.base, f.Blocks, f.Tools, f.Compaction})
		if string(data) != last || time.Since(sent) > 10*time.Second {
			last, sent = string(data), time.Now()
			if !write(last) {
				return
			}
		}
	}
}
