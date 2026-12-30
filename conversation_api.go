package fab

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Project before the chief formats tool results, including indirect reads
// through overview, needs, workstream details and events. Keep references,
// not questions, choices, subjects or answers. The owner UI sees full cards.
func conversationPrompt(r *http.Request, p *PromptRecord) {
	// A live chief card comes from memory, not the redacted ledger.
	// Don't link these private prompts out to Cloud.
	if strings.HasPrefix(p.WS, chiefPrefix) {
		p.TraceID, p.SpanID = "", ""
	}
	if r.Header.Get("X-Fab-Persistent") == "1" {
		*p = PromptRecord{WS: p.WS, Resolution: p.Resolution, Prompt: Prompt{
			ID: p.ID, CreatedAt: p.CreatedAt, Type: "private",
		}}
	}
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
	if !ownersView(r) {
		writeJSON(w, http.StatusOK, map[string]any{"conversations": list})
		return
	}
	entries, err := s.st.sidebars(r.Context(), list)
	if err != nil {
		storeError(w, err)
		return
	}
	type row struct {
		threadSummary
		Sidebar *sidebar `json:"sidebar"`
	}
	rows := make([]row, len(list))
	for i, c := range list {
		rows[i] = row{c, entries[c.ID]}
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": rows})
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
	s.writeThread(w, r, http.StatusOK, t)
}

// turnSeed serves Factory.chief the dialogue to seed a turn with. Unlike the
// thread's detail it has reasoning signatures and what a compaction kept, so
// the chief's own tools can't read it.
func (s *server) turnSeed(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Header.Get("X-Fab-Persistent") != "" || r.Header.Get("X-Fab-Client") == "chief" || !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	number, err := strconv.Atoi(r.PathValue("turn"))
	if err != nil {
		httpError(w, http.StatusBadRequest, errors.New("turn must be a number"))
		return
	}
	t, err := s.st.thread(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	seed, err := t.seed(number)
	if err != nil {
		storeError(w, err)
		return
	}
	privateHeaders(w)
	writeJSON(w, http.StatusOK, seed)
}

// conversationPrompts serves the owner's UI the live prompts of the latest
// turn. They stay out of the thread's detail, which the chief can read.
func (s *server) conversationPrompts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	if r.Header.Get("X-Fab-Persistent") != "" || r.Header.Get("X-Fab-Client") == "chief" || !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	cards, err := s.st.chiefCards(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	for i := range cards.Prompts {
		conversationPrompt(r, &cards.Prompts[i])
	}
	writeJSON(w, http.StatusOK, cards)
}

// conversationRelated lists every turn's links. A conversation's detail has
// only those of the turns it returns.
func (s *server) conversationRelated(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	t, err := s.st.thread(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	d, err := s.st.fullThread(r.Context(), t)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"related": d.Related, "workstreams": d.Workstreams})
}

func (s *Store) fullThread(ctx context.Context, t thread) (*threadDetail, error) {
	ps, err := s.proposals(ctx, t.latest().ID)
	if err != nil {
		return nil, err
	}
	histories, err := s.draftHistories(ctx, t.latest().ID, ps)
	if err != nil {
		return nil, err
	}
	for i, h := range histories {
		ps[i].receipts = h.receipts
	}
	d, err := s.discussion(ctx, t, ps)
	if err != nil {
		return nil, err
	}
	d.Proposals = make([]threadProposal, len(ps))
	for i, p := range ps {
		p.StartCandidate = p.startCandidate()
		p.Note.EvidenceURLs = evidenceURLs(p.Note.Evidence)
		d.Proposals[i] = threadProposal{proposal: p, draftHistory: histories[i], Slot: i}
		if p.State == "pending" {
			d.Conversation.Pending++
		}
	}
	if d.Watches, err = s.watches(ctx, t.latest().ID); err != nil {
		return nil, err
	}
	if d.Grants, err = s.grants(ctx, t.latest().ID); err != nil {
		return nil, err
	}
	if d.Workstreams, err = s.followed(ctx, t, d); err != nil {
		return nil, err
	}
	return d, nil
}

// followed resolves the workstreams d's watches and Keep going, and t's Fab
// events, name.
func (s *Store) followed(ctx context.Context, t thread, d *threadDetail) ([]discussionLink, error) {
	paths, err := s.formerPaths(ctx)
	if err != nil {
		return nil, err
	}
	names := map[string][]string{}
	name := func(ws string) {
		if id := paths.current(ws); ws != "" && !slices.Contains(names[id], ws) {
			names[id] = append(names[id], ws)
		}
	}
	for _, w := range d.Watches {
		name(w.WS)
	}
	for _, g := range d.Grants {
		for _, a := range g.Actions {
			name(a.WS)
		}
	}
	for _, x := range t {
		if x.Event != nil {
			for _, item := range x.Event.Items {
				name(item.WS)
			}
		}
	}
	ids, _ := json.Marshal(slices.AppendSeq([]string{}, maps.Keys(names)))
	rows, err := s.db.QueryContext(ctx, `SELECT id,phase FROM workstreams WHERE id IN (SELECT value FROM json_each(?)) ORDER BY id`, string(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []discussionLink{}
	for rows.Next() {
		link := discussionLink{Kind: "TASK", Relation: "Followed"} // a workstream is one
		if err := rows.Scan(&link.Path, &link.Phase); err != nil {
			return nil, err
		}
		link.Mentions = names[link.Path]
		out = append(out, link)
	}
	return out, rows.Err()
}

// Every response with a conversation's detail starts where its request asks.
func (s *server) writeThread(w http.ResponseWriter, r *http.Request, status int, t thread) {
	d, err := s.st.fullThread(r.Context(), t)
	if err != nil {
		storeError(w, err)
		return
	}
	d.window(parseThreadView(r.URL.Query()))
	writeJSON(w, status, d)
}

func (s *server) sendConversation(w http.ResponseWriter, r *http.Request) {
	var in struct {
		newTurn
		Text       string
		PausedTurn int
		Uploads    []ImageUpload
	}
	if !readImageBody(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	if len(in.Uploads) > 0 && strings.TrimSpace(in.Text) == "" {
		in.Text = "See attached images."
	}
	if strings.TrimSpace(in.Text) == "" || (id != "" && in.modelChoice != (modelChoice{})) {
		httpError(w, 400, errors.New("text required; change an existing conversation’s model, provider and effort with /model"))
		return
	}
	if in.KeepGoing {
		if id != "" {
			httpError(w, 400, errors.New("switch Keep going for an existing conversation with /keep-going"))
			return
		}
		if !ownersSwitch(w, r) {
			return
		}
	}
	if err := in.modelChoice.validate(); err != nil {
		httpError(w, 400, err)
		return
	}
	if s.r.Chief == nil || !s.r.Chief.canStart() || s.r.ctx == nil || s.r.ctx.Err() != nil {
		httpError(w, 503, errors.New("chief unavailable"))
		return
	}
	t, err := s.r.sendChief(r.Context(), id, in.Text, in.newTurn, in.PausedTurn, in.Uploads...)
	var bad ErrInvalidNote
	if errors.As(err, &bad) {
		httpError(w, 400, err)
		return
	}
	if err != nil {
		conversationError(w, err)
		return
	}
	s.writeThread(w, r, http.StatusAccepted, t)
}

func (s *server) organizeConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	var in struct{ Pinned, Archived *bool }
	if !readBody(w, r, &in) {
		return
	}
	if in.Pinned == nil && in.Archived == nil {
		httpError(w, http.StatusBadRequest, errors.New("specify pinned or archived"))
		return
	}
	settings, err := s.st.organizeThread(r.Context(), id, in.Pinned, in.Archived)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *server) renameConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	var in struct {
		Title string `json:"title"`
	}
	if !readBody(w, r, &in) {
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		httpError(w, http.StatusBadRequest, errors.New("title required"))
		return
	}
	if err := s.st.renameThread(r.Context(), id, in.Title); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

func (s *server) chooseConversationModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	var choice modelChoice
	if !readBody(w, r, &choice) {
		return
	}
	if err := choice.validate(); err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.r.chooseModel(r.Context(), id, choice); err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, choice)
}

func (s *server) controlConversation(w http.ResponseWriter, r *http.Request) {
	if err := s.r.controlChief(r.Context(), r.PathValue("id"), strings.HasSuffix(r.Pattern, "/pause")); err != nil {
		conversationError(w, err)
		return
	}
	s.conversation(w, r)
}

func (s *server) retryConversation(w http.ResponseWriter, r *http.Request) {
	var in struct{ FailedAt string }
	if !readBody(w, r, &in) {
		return
	}
	if s.r.Chief == nil || s.r.ctx == nil || s.r.ctx.Err() != nil {
		httpError(w, 503, errors.New("chief unavailable"))
		return
	}
	t, err := s.r.retryChief(r.Context(), r.PathValue("id"), in.FailedAt)
	if err != nil {
		conversationError(w, err)
		return
	}
	s.writeThread(w, r, http.StatusAccepted, t)
}

func conversationError(w http.ResponseWriter, err error) {
	if errors.Is(err, errBusy) {
		httpError(w, http.StatusConflict, err)
		return
	}
	if errors.Is(err, errUnpin) {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	storeError(w, err)
}
