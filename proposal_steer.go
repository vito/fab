package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

// A proposed steer shares the storage, version fence and history of note
// proposals, never their meaning: it names a workstream and has no effect
// there until sent. Sending appends the ordinary steer event in the same
// transaction, so one draft can be enqueued at most once.
type steerDraft struct {
	Workstream string        `json:"workstream"`
	Since      string        `json:"since"` // creation of the reviewed workstream; paths can be reused
	Text       string        `json:"text"`
	Images     []ImageRef    `json:"images"`             // never null
	Event      int64         `json:"event,omitempty"`    // once sent
	Previous   *steerContent `json:"previous,omitempty"` // only from before versions were kept
}

type steerContent struct {
	Text   string     `json:"text"`
	Images []ImageRef `json:"images"`
}

type steerRequest struct {
	Turn       int            `json:"turn"`
	Version    string         `json:"version"`
	Workstream string         `json:"workstream"`
	Text       string         `json:"text"`
	Edits      []proposalEdit `json:"edits,omitempty"`
	Images     []ImageRef     `json:"images"` // null keeps the draft's
	Reason     string         `json:"reason,omitempty"`
	Reopen     bool           `json:"reopen,omitempty"` // reviewed that sending reopens done work
}

const steerOperation = "steer"

var (
	errSteerDone     = errors.New("this workstream is done, so sending reopens it; review that before sending")
	errSteerReplaced = errors.New("a different workstream has this path now; withdraw or dismiss this draft and propose again")
)

// The prefix can't be part of a path. A steer never collides with a note
// draft for the same path, or appears beneath one.
func steerSlot(ws string) string { return steerOperation + ":" + ws }

func (p proposal) slot() string {
	if p.Steer != nil {
		return steerSlot(p.Steer.Workstream)
	}
	return p.Note.ID
}

func noteDrafts(ps []proposal) []proposal {
	return slices.DeleteFunc(ps, func(p proposal) bool { return p.Steer != nil })
}

type steerTarget struct {
	id, phase, since string // since is empty if there's no such workstream
}

// A moved workstream keeps its reviewed drafts. Former paths are reserved,
// so an old name can't mean anything else.
func findSteerTarget(ctx context.Context, tx *sql.Tx, path string) (steerTarget, error) {
	t := steerTarget{}
	err := tx.QueryRowContext(ctx, `SELECT p.id, coalesce(w.phase,''), coalesce(w.created_at,'')
		FROM (SELECT coalesce((SELECT id FROM former_paths WHERE old=?1), ?1) AS id) p LEFT JOIN workstreams w ON w.id=p.id`, path).
		Scan(&t.id, &t.phase, &t.since)
	return t, err
}

const steerSlots = ` FROM conversation_proposals WHERE conversation=?1
	AND (target='steer:'||?2 OR target IN (SELECT 'steer:'||old FROM former_paths WHERE id=?2))`

func latestSteer(ctx context.Context, tx *sql.Tx, id, ws string) (proposal, error) {
	return scanSteer(tx.QueryRowContext(ctx, `SELECT record`+steerSlots+` ORDER BY seq DESC LIMIT 1`, id, ws))
}

func scanSteer(row *sql.Row) (proposal, error) {
	var p proposal
	var raw string
	err := row.Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err == nil {
		err = unmarshalProposal([]byte(raw), &p)
	}
	return p, err
}

// changeSteer reviews a proposed steer. chief is a request by the
// conversation's chief, which needs its own active turn; it can't edit or
// dismiss for the owner.
func (r *Runner) changeSteer(ctx context.Context, id, action string, chief bool, req steerRequest) (proposal, error) {
	path := strings.Trim(strings.TrimSpace(req.Workstream), "/")
	if action == "send" {
		if err := r.checkDraftSupport(ctx, id, path); err != nil {
			return proposal{}, err
		}
	}
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return proposal{}, err
	}
	defer tx.Rollback()
	if chief {
		// The draft is this conversation's, whatever the caller says.
		a, _ := actorOf(ctx)
		ctx = withActor(ctx, chiefActor{id, req.Turn, a.reason})
	}
	turn, active, err := latestTurn(ctx, tx, id)
	if err != nil {
		return proposal{}, err
	}
	if (chief || action == "propose" || action == "withdraw") && (req.Turn != turn || !active) {
		return proposal{}, errBusy
	}
	p, sent, err := r.Store.reviewSteer(ctx, tx, id, path, action, turn, req)
	if err != nil || !sent && p.State == "sent" {
		return p, err // a repeated send reports the original event and writes nothing
	}
	if err := touchTurn(ctx, tx, id, turn); err != nil {
		return p, err
	}
	if err := tx.Commit(); err != nil {
		return p, err
	}
	if sent {
		r.Kick(p.Steer.Workstream)
	}
	return p, nil
}

// Probe the held session outside the write transaction. The version fences
// any change to the draft in between.
func (r *Runner) checkDraftSupport(ctx context.Context, id, path string) error {
	f, ok := r.Factory.(*EngineFactory)
	if !ok {
		return nil
	}
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	target, err := findSteerTarget(ctx, tx, path)
	if err != nil {
		return err
	}
	p, err := latestSteer(ctx, tx, id, target.id)
	if err != nil || p.State != "pending" || len(p.Steer.Images) == 0 {
		return err
	}
	tx.Rollback()
	return f.checkSteerSupport(ctx, target.id)
}

// reviewSteer reports whether this call enqueued the steer.
func (s *Store) reviewSteer(ctx context.Context, tx *sql.Tx, id, path, action string, turn int, req steerRequest) (proposal, bool, error) {
	target, err := findSteerTarget(ctx, tx, path)
	if err != nil {
		return proposal{}, false, err
	}
	p, err := latestSteer(ctx, tx, id, target.id)
	if err != nil {
		return p, false, err
	}
	fresh := p.State != "pending"
	if req.Version != p.Version || fresh && action != "propose" {
		if action == "send" && req.Version != "" {
			// The reply was lost, or another tab sent the same draft.
			done, err := scanSteer(tx.QueryRowContext(ctx, `SELECT record`+steerSlots+`
				AND NOT pending AND record ->> '$.state'='sent' AND record ->> '$.acceptedFrom'=?3`, id, target.id, req.Version))
			if err != nil || done.State == "sent" {
				return done, false, err
			}
		}
		return p, false, errProposalChanged
	}
	// Retiring a draft doesn't depend on its workstream.
	if action == "propose" || action == "send" {
		switch {
		case target.since == "":
			return p, false, ErrNotFound
		case target.phase == "abandoned":
			return p, false, errAbandoned
		case !fresh && p.Steer.Since != target.since:
			return p, false, errSteerReplaced
		}
	}
	from := ""
	if !fresh {
		from = p.slot()
	} else {
		p = proposal{State: "pending", Operation: steerOperation, Steer: &steerDraft{Since: target.since}}
		normalizeStoredNote(&p.Note)
	}
	d := p.Steer
	d.Workstream = target.id
	switch action {
	case "propose", "edit":
		text, images := req.Text, req.Images
		if req.Edits != nil {
			if fresh || action != "propose" || text != "" {
				return p, false, ErrInvalidNote{"supply text edits alone, against a pending draft"}
			}
			if text, err = editProposalText(d.Text, req.Edits); err != nil {
				return p, false, err
			}
		}
		if strings.TrimSpace(text) == "" {
			return p, false, ErrInvalidNote{"text is required"}
		}
		if images == nil {
			images = d.Images
		}
		images = append([]ImageRef{}, images...)
		if err := checkImageRefs(ctx, tx, id, nil, images); err != nil {
			return p, false, err
		}
		if !fresh {
			p.OwnerEdit = action == "edit"
		}
		d.Text, d.Images = text, images
	case "withdraw":
		p.Withdrawal = strings.TrimSpace(req.Reason)
		if p.Withdrawal == "" || utf8.RuneCountInString(p.Withdrawal) > 240 {
			return p, false, ErrInvalidNote{"give a withdrawal reason of 1–240 characters"}
		}
		p.State = "withdrawn"
	case "dismiss":
		p.State = "dismissed"
	case "send":
		if target.phase == "done" && !req.Reopen {
			return p, false, errSteerDone
		}
		body := map[string]any{"kind": "steer", "text": attribute(ctx, d.Text)}
		if ownDecision(ctx) != "" {
			body["by"] = "chief"
		}
		if err := authorize(ctx, tx, "steer", target.id, target.id); err != nil {
			return p, false, err
		}
		if len(d.Images) > 0 {
			// The originating turn may be long over. The conversation it
			// belongs to still has to be the source of every image.
			if err := checkImageRefs(ctx, tx, id, nil, d.Images); err != nil {
				return p, false, err
			}
			body["images"] = d.Images
		}
		ev, err := queueEventTx(ctx, tx, target.id, body)
		if err != nil {
			return p, false, err
		}
		d.Event = ev.Seq
		p.State, p.AcceptedFrom = "sent", p.Version
	default:
		return p, false, ErrNotFound
	}
	if action == "propose" || action == "withdraw" {
		p.ChiefAnchor = ""
		if !slices.Contains(p.Turns, turn) {
			p.Turns = append(p.Turns, turn)
		}
	} else if p.ChiefAnchor == "" {
		p.ChiefAnchor = p.Version
	}
	p, err = saveDraft(ctx, tx, id, from, p, fresh, authorOf(action))
	return p, action == "send", err
}

func (s *server) proposeSteer(w http.ResponseWriter, r *http.Request) {
	s.changeSteer(w, r, "propose", false)
}

func (s *server) reviewSteer(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	chief := r.Header.Get("X-Fab-Client") == "chief" && r.Header.Get("X-Fab-Persistent") == "1"
	switch {
	case action == "withdraw" && !chief:
		httpError(w, 403, errors.New("only a conversation chief can withdraw a proposal"))
		return
	case action == "withdraw" || action == "send" && chief:
	case !ownerNoteAction(w, r):
		return
	}
	s.changeSteer(w, r, action, chief)
}

func (s *server) changeSteer(w http.ResponseWriter, r *http.Request, action string, chief bool) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	var req steerRequest
	if !readBody(w, r, &req) {
		return
	}
	p, err := s.r.changeSteer(r.Context(), id, action, chief, req)
	var bad ErrInvalidNote
	switch {
	case errors.As(err, &bad):
		httpError(w, 400, errors.New(bad.Reason))
	case errors.Is(err, errProposalChanged), errors.Is(err, errSteerDone), errors.Is(err, errSteerReplaced):
		httpError(w, 409, err)
	case err != nil:
		conversationError(w, err)
	default:
		writeJSON(w, 200, p)
	}
}

type steerPage struct {
	Workstream string     `json:"workstream"`
	Phase      string     `json:"phase,omitempty"` // now, not when drafted
	Version    string     `json:"version"`
	State      string     `json:"state"`
	Event      int64      `json:"event,omitempty"`
	OwnerEdit  bool       `json:"ownerEdit,omitempty"`
	Withdrawal string     `json:"withdrawal,omitempty"`
	NextOffset int        `json:"nextOffset,omitempty"`
	Text       string     `json:"text,omitempty"`
	Images     []ImageRef `json:"images,omitempty"`
}

func (p proposal) steerPage() steerPage {
	return steerPage{Workstream: p.Steer.Workstream, Version: p.Version, State: p.State,
		Event: p.Steer.Event, OwnerEdit: p.OwnerEdit, Withdrawal: p.Withdrawal}
}

// listSteers is for the chief: an index of drafts, or the latest complete
// text and attachments for one workstream.
func (s *server) listSteers(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	path := strings.Trim(strings.TrimSpace(r.URL.Query().Get("workstream")), "/")
	if path == "" {
		ps, err := s.st.proposals(r.Context(), id)
		if err != nil {
			storeError(w, err)
			return
		}
		list := []steerPage{}
		for _, p := range ps {
			if p.Steer != nil {
				list = append(list, p.steerPage())
			}
		}
		writeJSON(w, 200, list)
		return
	}
	offset, err := recallOffset(r)
	if err != nil {
		httpError(w, 400, err)
		return
	}
	page, text, images, err := s.st.steerSource(r.Context(), id, path)
	if err != nil {
		storeError(w, err)
		return
	}
	ok := fitText(text, offset, func(part string, next int) any {
		page.Text, page.NextOffset = part, next
		return page
	})
	if !ok {
		httpError(w, 400, errors.New("workstream path too long for a scoped read"))
		return
	}
	if offset == 0 {
		page.Images = images
	}
	writeJSON(w, 200, page)
}

func (s *Store) steerSource(ctx context.Context, id, path string) (steerPage, string, []ImageRef, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return steerPage{}, "", nil, err
	}
	defer tx.Rollback()
	target, err := findSteerTarget(ctx, tx, path)
	if err != nil {
		return steerPage{}, "", nil, err
	}
	p, err := latestSteer(ctx, tx, id, target.id)
	if err != nil {
		return steerPage{}, "", nil, err
	}
	if p.Steer == nil {
		return steerPage{Workstream: target.id, Phase: target.phase, State: "none"}, "", nil, nil
	}
	page := p.steerPage()
	page.Workstream, page.Phase = target.id, target.phase
	return page, p.Steer.Text, p.Steer.Images, nil
}

// What sending would do now. The phase is empty if the reviewed workstream
// is gone, even if its path has since been reused.
type steerReadiness struct {
	Path    string `json:"path"`
	Title   string `json:"title"`
	Phase   string `json:"phase"`
	Waiting bool   `json:"waiting"`
}

func (d steerDraft) readiness(paths formerPaths, wss []Workstream) steerReadiness {
	out := steerReadiness{Path: paths.current(d.Workstream)}
	for _, w := range wss {
		if w.ID == out.Path && w.CreatedAt.Equal(parseT(d.Since)) {
			out.Title, out.Phase, out.Waiting = w.Title, w.Phase, len(w.WaitingOn) > 0
		}
	}
	return out
}

// fitText cuts a page of text small enough for a recorded chief result,
// which can be clipped at 2000. Account for JSON escaping and multibyte
// characters, but keep offsets in runes.
func fitText(source string, offset int, page func(text string, next int) any) bool {
	text := []rune(source)
	offset = min(offset, len(text))
	end := min(offset+1800, len(text))
	for {
		next := 0
		if end < len(text) {
			next = end
		}
		encoded, _ := json.Marshal(page(string(text[offset:end]), next))
		if len(encoded) < 2000 {
			return true
		}
		if end-offset <= 1 {
			return false
		}
		end = offset + (end-offset)/2
	}
}
