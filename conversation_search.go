package fab

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Positions index threadDetail, before the browser groups assistant
// steps and pairs results with calls. A title has no message or block.
type conversationHit struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Message int    `json:"message"`
	Block   int    `json:"block"`
	Kind    string `json:"kind"`
	Before  string `json:"before"`
	Match   string `json:"match"`
	After   string `json:"after"`
	// Unlike the message position, this one-based count across the thread
	// stays fixed when a step lands ahead of a pending send.
	Followup int `json:"followup,omitempty"`
}

type conversationResults struct {
	Hits []conversationHit `json:"hits"`
	More bool              `json:"more"`
}

const conversationPage = 50

func (s *server) searchConversations(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Fab-Persistent") != "" || r.Header.Get("X-Fab-Client") == "chief" {
		httpError(w, 403, errors.New("only the owner searches conversations"))
		return
	}
	params := r.URL.Query()
	query := strings.TrimSpace(params.Get("q"))
	if query == "" || !utf8.ValidString(query) || utf8.RuneCountInString(query) > 256 {
		httpError(w, 400, errors.New("search for 1–256 characters"))
		return
	}
	var offset int
	if params.Has("offset") {
		var err error
		offset, err = strconv.Atoi(params.Get("offset"))
		if err != nil || offset < 0 {
			httpError(w, 400, errors.New("expected a nonnegative offset"))
			return
		}
	}
	activity := params.Get("activity") == "true"
	pattern := regexp.MustCompile("(?i)" + regexp.QuoteMeta(query))
	list, err := s.st.threads(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	results := conversationResults{Hits: []conversationHit{}}
	for _, c := range list {
		if !s.r.ownsThread(c.ID) {
			continue
		}
		t, err := s.st.thread(r.Context(), c.ID)
		if err != nil {
			storeError(w, err)
			return
		}
		// Scan one public detail at a time. Never match the storage JSON,
		// replay metadata or pending proposals.
		t.detail().search(pattern, activity, func(i, j, followup int, kind, body string, loc []int) bool {
			if offset > 0 {
				offset--
				return true
			}
			if len(results.Hits) == conversationPage {
				results.More = true
				return false
			}
			before, after := excerpt(body[:loc[0]], body[loc[1]:])
			results.Hits = append(results.Hits, conversationHit{
				ID: c.ID, Title: c.Title, Message: i, Block: j, Kind: kind, Followup: followup,
				Before: before, Match: strings.Clone(body[loc[0]:loc[1]]), After: after,
			})
			return true
		})
		if results.More {
			break
		}
	}
	writeJSON(w, http.StatusOK, results)
}

func (d threadDetail) search(pattern *regexp.Regexp, activity bool, yield func(int, int, int, string, string, []int) bool) {
	if loc := pattern.FindStringIndex(d.Conversation.Title); loc != nil && !yield(-1, -1, 0, "title", d.Conversation.Title, loc) {
		return
	}
	sends := 0
	for i, msg := range d.Messages {
		followup := 0
		if msg.SendState != "" {
			sends++
			followup = sends
		}
		if msg.Role != "USER" && msg.Role != "ASSISTANT" {
			continue
		}
		if len(msg.Blocks) == 0 {
			msg = textMessage(msg.Role, msg.Text)
		}
		for j, b := range msg.Blocks {
			kind, body := "", b.Text
			switch {
			case b.Kind == "TEXT" && msg.Role == "USER":
				kind = "user"
			case b.Kind == "TEXT":
				kind = "chief"
			case activity && b.Kind == "THINKING":
				kind = "reasoning"
			case activity && b.Kind == "TOOL_CALL":
				kind, body = "tool", b.ToolName
				if !pattern.MatchString(body) {
					kind, body = "arguments", argumentText(b.Arguments)
				}
			case activity && b.Kind == "TOOL_RESULT":
				kind = "result"
			default:
				continue
			}
			if loc := pattern.FindStringIndex(body); loc != nil && !yield(i, j, followup, kind, body, loc) {
				return
			}
		}
	}
}

// Match Api.block: arguments generally arrive as a JSON string, not an
// object. Don't search the surrounding quotes or JSON string escapes.
func argumentText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}

func excerpt(before, after string) (string, string) {
	start, end := len(before), 0
	for n := 0; n < 40 && start > 0; n++ {
		_, size := utf8.DecodeLastRuneInString(before[:start])
		start -= size
	}
	for n := 0; n < 60 && end < len(after); n++ {
		_, size := utf8.DecodeRuneInString(after[end:])
		end += size
	}
	left, right := strings.Clone(before[start:]), strings.Clone(after[:end])
	if start > 0 {
		left = "…" + left
	}
	if end < len(after) {
		right += "…"
	}
	return left, right
}
