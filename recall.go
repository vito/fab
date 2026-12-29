package fab

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"unicode/utf8"
)

const (
	searchPage  = 10
	excerptSize = 2400
)

func (x turn) source() string {
	return fmt.Sprintf("/conversations/%s?turn=%d", x.ID, x.Number)
}

func (h conversationHit) forRecall(x turn, at int) conversationHit {
	h.Message, h.Block = -1, -1
	h.Turn, h.Source, h.State, h.UpdatedAt = x.Number, x.source(), x.State, x.UpdatedAt
	h.Offset = max(0, at-600)
	h.ImageSummary = imageSummary(x.Images)
	return h
}

func recallOffset(r *http.Request) (int, error) {
	s := r.URL.Query().Get("offset")
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(s, 10, 31)
	return int(n), err
}

// Offsets count Unicode characters across messages, not bytes or
// synthetic role labels. Preserve authorship even deep into a long turn.
func (s *server) conversationExcerpt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	values := r.URL.Query()
	var x turn
	x.ID = values.Get("id")
	n, err := strconv.Atoi(values.Get("turn"))
	offset, offErr := recallOffset(r)
	if err != nil || n < 1 || x.ID == "" || offErr != nil {
		httpError(w, 400, errors.New("give an id, positive turn and optional nonnegative offset"))
		return
	}
	if !s.r.ownsThread(x.ID) {
		storeError(w, ErrNotFound)
		return
	}
	x.Number = n
	var raw, images []byte
	var automatic bool
	err = s.st.db.QueryRowContext(r.Context(), `SELECT input,output,state,images,event!='' FROM conversation_turns WHERE id=? AND turn=?`, x.ID, n).Scan(&x.Input, &raw, &x.State, &images, &automatic)
	if automatic {
		x.Event = &fabEvent{}
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		storeError(w, err)
		return
	}
	if err := json.Unmarshal(raw, &x.Output); err != nil {
		storeError(w, err)
		return
	}
	// Attachments belong only to the opening owner message, not to
	// later pages of replies, follow-ups or tool results.
	if offset < utf8.RuneCountInString(x.Input) {
		if err := json.Unmarshal(images, &x.Images); err != nil {
			storeError(w, err)
			return
		}
	}
	var messages []speech
	end := offset + excerptSize
	base, next := 0, 0
	for _, part := range x.dialogue() {
		text := []rune(part.Text)
		if base < end && base+len(text) > offset {
			part.Text = string(text[max(0, offset-base):min(len(text), end-base)])
			messages = append(messages, part)
		}
		base += len(text)
		if base > end {
			next = end
			break
		}
	}
	if len(messages) == 0 {
		httpError(w, 400, errors.New("offset beyond turn"))
		return
	}
	writeJSON(w, 200, map[string]any{
		"messages": messages, "images": x.Images, "state": x.State, "source": x.source(), "next": next,
	})
}
