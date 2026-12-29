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
	ID       string `json:"id"`
	Title    string `json:"title,omitempty"`
	Message  int    `json:"message"`
	Block    int    `json:"block"`
	Kind     string `json:"kind"`
	Before   string `json:"before"`
	Match    string `json:"match"`
	After    string `json:"after"`
	Relation string `json:"relation,omitempty"`
	Turn     int    `json:"turn,omitempty"`
	// Stable across steps landing ahead of a pending send.
	Followup int `json:"followup,omitempty"`
	// Recall uses prose offsets, not positions in the owner's transcript.
	Offset       int    `json:"offset,omitempty"`
	Source       string `json:"source,omitempty"`
	State        string `json:"state,omitempty"`
	UpdatedAt    string `json:"updatedAt,omitempty"`
	ImageSummary string `json:"imageSummary,omitempty"`
}

type conversationResults struct {
	Hits []conversationHit `json:"hits"`
	More bool              `json:"more"`
}

const conversationPage = 50

type conversationSearch struct {
	pattern  *regexp.Regexp
	activity bool
	recall   bool
	path     string
	paths    formerPaths
}

func (s *server) searchConversations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	params := r.URL.Query()
	q := conversationSearch{
		recall:   params.Get("recall") == "true",
		activity: params.Get("activity") == "true",
		path:     strings.Trim(params.Get("path"), "/"),
	}
	chief := r.Header.Get("X-Fab-Persistent") != "" || r.Header.Get("X-Fab-Client") == "chief"
	if (chief && !q.recall) || (q.recall && q.activity) {
		httpError(w, 403, errors.New("only the owner searches titles and activity"))
		return
	}
	query := strings.TrimSpace(params.Get("q"))
	if (query == "") == (q.path == "") || !utf8.ValidString(query) || utf8.RuneCountInString(query) > 256 || (q.path != "" && ValidPath(q.path) != nil) {
		httpError(w, 400, errors.New("give either q (1–256 characters) or an exact path"))
		return
	}
	var offset int
	var err error
	if params.Has("offset") {
		offset, err = strconv.Atoi(params.Get("offset"))
		if err != nil || offset < 0 {
			httpError(w, 400, errors.New("expected a nonnegative offset"))
			return
		}
	}
	if q.path != "" {
		q.paths, err = s.st.formerPaths(r.Context())
		if err != nil {
			storeError(w, err)
			return
		}
		q.path = q.paths.current(q.path)
	} else {
		q.pattern = regexp.MustCompile("(?i)" + regexp.QuoteMeta(query))
	}
	list, err := s.st.threads(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	limit := conversationPage
	if q.recall {
		limit = searchPage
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
		var ps []proposal
		if q.path != "" {
			ps, err = s.st.proposals(r.Context(), c.ID)
			if err != nil {
				storeError(w, err)
				return
			}
		}
		q.search(t, ps, func(h conversationHit) bool {
			if offset > 0 {
				offset--
				return true
			}
			if len(results.Hits) == limit {
				results.More = true
				return false
			}
			h.ID = c.ID
			if !q.recall {
				h.Title = c.Title
			}
			results.Hits = append(results.Hits, h)
			return true
		})
		if results.More {
			break
		}
	}
	writeJSON(w, http.StatusOK, results)
}

func (q conversationSearch) search(t thread, ps []proposal, yield func(conversationHit) bool) {
	if !q.recall && q.pattern != nil {
		title := t.latest().Title
		if loc := q.pattern.FindStringIndex(title); loc != nil && !yield(matchHit(-1, -1, "title", title, loc)) {
			return
		}
		q.searchMessages(t.detail().Messages, yield)
		return
	}
	message := 0
	for _, x := range t {
		if q.path != "" {
			var calls []*toolCall
			if !q.recall {
				calls = x.calls(q.paths)
			}
			ref, ok := x.references(q.paths, ps, calls)[q.path]
			if ok && !yield(q.pathHit(x, message, ref)) {
				return
			}
			message += 1 + len(x.Output) + len(x.outstanding())
		} else {
			base := 0
			for _, part := range x.dialogue() {
				if loc := q.pattern.FindStringIndex(part.Text); loc != nil {
					h := matchHit(-1, -1, part.Kind, part.Text, loc)
					if !yield(h.forRecall(x, base+utf8.RuneCountInString(part.Text[:loc[0]]))) {
						return
					}
					break
				}
				base += utf8.RuneCountInString(part.Text)
			}
		}
	}
}

func matchHit(i, j int, kind, body string, loc []int) conversationHit {
	before, after := excerpt(body[:loc[0]], body[loc[1]:])
	return conversationHit{Message: i, Block: j, Kind: kind,
		Before: before, Match: strings.Clone(body[loc[0]:loc[1]]), After: after}
}

// A relationship may have no literal in the dialogue. Anchor it at the
// turn's input and quote prose only, even for a successful tool action.
func (q conversationSearch) pathHit(x turn, message int, ref discussionRef) conversationHit {
	if ref.part.Kind == "" {
		ref.part = x.opener()
	}
	h := matchHit(message, -1, ref.part.Kind, ref.part.Text, []int{ref.pos, ref.end})
	h.Turn, h.Relation = x.Number, ref.relation
	if q.recall {
		h = h.forRecall(x, ref.base+utf8.RuneCountInString(ref.part.Text[:ref.pos]))
	}
	return h
}

func (q conversationSearch) searchMessages(messages []AgentMessage, yield func(conversationHit) bool) {
	sends := 0
	for i, msg := range messages {
		followup := 0
		if msg.SendState != "" {
			sends++
			followup = sends
		}
		if msg.Role != "USER" && msg.Role != "ASSISTANT" {
			continue
		}
		for j, b := range searchBlocks(msg) {
			kind, body := "", b.Text
			switch {
			case b.Kind == "TEXT" && msg.Event != nil:
				kind = "fab"
			case b.Kind == "TEXT" && msg.Role == "USER":
				kind = "user"
			case b.Kind == "TEXT":
				kind = "chief"
			case q.activity && b.Kind == "THINKING":
				kind = "reasoning"
			case q.activity && b.Kind == "TOOL_CALL":
				kind, body = "tool", b.ToolName
				if !q.pattern.MatchString(body) {
					kind, body = "arguments", argumentText(b.Arguments)
				}
			case q.activity && b.Kind == "TOOL_RESULT":
				kind = "result"
			default:
				continue
			}
			if loc := q.pattern.FindStringIndex(body); loc != nil {
				h := matchHit(i, j, kind, body, loc)
				h.Followup = followup
				if !yield(h) {
					return
				}
			}
		}
	}
}

func searchBlocks(msg AgentMessage) []MessageBlock {
	if len(msg.Blocks) == 0 {
		return textMessage(msg.Role, msg.Text).Blocks
	}
	return msg.Blocks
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
