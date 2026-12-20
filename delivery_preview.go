package fab

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

var (
	errPreviewDelivery      = errors.New("review Delivery Preview first: confirm via delivery-preview, steer, or abandon")
	errPreviewDeliveryStale = errors.New("delivery preview is stale; review the updated preview before confirming")
	errNoDeliveryPreview    = errors.New("no pending delivery preview on this workstream")
)

type deliveryPreviewConflictError struct {
	err     error
	preview *DeliveryPreview
}

func (e *deliveryPreviewConflictError) Error() string { return e.err.Error() }
func (e *deliveryPreviewConflictError) Unwrap() error { return e.err }

type pendingOpRecord struct {
	Op           string  `json:"op"`
	ID           string  `json:"id,omitempty"`
	Branch       string  `json:"branch"`
	Repo         string  `json:"repo,omitempty"`
	HeadRepo     string  `json:"headRepo,omitempty"`
	Number       *int    `json:"number,omitempty"`
	From         string  `json:"from,omitempty"`
	FromHead     string  `json:"fromHead,omitempty"`
	ExpectedHead string  `json:"expectedHead,omitempty"`
	Rebase       bool    `json:"rebase,omitempty"`
	Base         *string `json:"base,omitempty"`
	Title        *string `json:"title,omitempty"`
	Body         *string `json:"body,omitempty"`
	Images       string  `json:"images,omitempty"`
	Reason       string  `json:"reason,omitempty"`
	Pushed       bool    `json:"pushed,omitempty"`
	Applied      bool    `json:"applied,omitempty"`
	Cleaned      bool    `json:"cleaned,omitempty"`
}

// DeliveryPreviewQuestion identifies the open delivery-preview question bound to a preview.
type DeliveryPreviewQuestion struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Instance int64  `json:"instance"`
}

// DeliveryPreviewOp is one queued PR operation in a post-gate Delivery Preview,
// enriched with live GitHub state and policy classification.
type DeliveryPreviewOp struct {
	ID                string   `json:"id"`
	Op                string   `json:"op"`
	Actions           []string `json:"actions"`
	RequiresApproval  bool     `json:"requiresApproval"`
	Reasons           []string `json:"reasons"`
	Repo              string   `json:"repo"`
	HeadRepo          string   `json:"headRepo"`
	Number            *int     `json:"number,omitempty"`
	URL               string   `json:"url,omitempty"`
	Branch            string   `json:"branch"`
	From              string   `json:"from,omitempty"`
	Ownership         string   `json:"ownership"`
	Draft             bool     `json:"draft"`
	State             string   `json:"state,omitempty"`
	DescriptionPolicy string   `json:"descriptionPolicy"`
	OldSHA            string   `json:"oldSha,omitempty"`
	ExpectedSHA       string   `json:"expectedSha,omitempty"`
	NewSHA            string   `json:"newSha,omitempty"`
	Rebase            bool     `json:"rebase"`
	HeadDrifted       bool     `json:"headDrifted,omitempty"`
	OldBase           string   `json:"oldBase,omitempty"`
	NewBase           string   `json:"newBase,omitempty"`
	BaseChanged       bool     `json:"baseChanged,omitempty"`
	OldTitle          string   `json:"oldTitle,omitempty"`
	NewTitle          string   `json:"newTitle,omitempty"`
	TitleChanged      bool     `json:"titleChanged,omitempty"`
	OldBody           string   `json:"oldBody,omitempty"`
	NewBody           string   `json:"newBody,omitempty"`
	BodyChanged       bool     `json:"bodyChanged,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	Stale             bool     `json:"stale,omitempty"`
	Warnings          []string `json:"warnings"`
}

// DeliveryPreview is the live-verified snapshot and digest token for confirming
// post-gate consequential PR operations.
type DeliveryPreview struct {
	WS       string                  `json:"ws"`
	Token    string                  `json:"token"`
	Question DeliveryPreviewQuestion `json:"question"`
	Round    int                     `json:"round"`
	Blocked  bool                    `json:"blocked"`
	Warnings []string                `json:"warnings"`
	Reasons  []string                `json:"reasons"`
	Ops      []DeliveryPreviewOp     `json:"ops"`
}

type deliveryPreviewOptions struct {
	Action   string `json:"action"`
	Token    string `json:"token"`
	Expected *int64 `json:"expected"`
	Text     string `json:"text"`
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func resolvePreviewBase(prs []trackedPull, wsBase, rawBase string) string {
	b := strings.TrimSpace(rawBase)
	if b == "" {
		return wsBase
	}
	for _, p := range prs {
		if !p.Retired && (p.State == "" || strings.EqualFold(p.State, "OPEN")) && p.Branch == b {
			return b
		}
	}
	for i := len(prs) - 1; i >= 0; i-- {
		p := prs[i]
		if p.Branch == b && p.Number != nil && strings.EqualFold(p.State, "MERGED") {
			return wsBase
		}
	}
	return b
}

func matchTrackedPull(prs []trackedPull, op pendingOpRecord) *trackedPull {
	for i := len(prs) - 1; i >= 0; i-- {
		p := &prs[i]
		if op.Number != nil && p.Number != nil && *p.Number == *op.Number {
			return p
		}
		if op.ID != "" && p.ID == op.ID {
			return p
		}
	}
	for i := len(prs) - 1; i >= 0; i-- {
		p := &prs[i]
		if p.Branch == op.Branch && p.Number != nil {
			return p
		}
	}
	return nil
}

func (r *Runner) openDeliveryPreviewQuestion(ctx context.Context, ws string) (Question, bool, error) {
	qs, err := r.Store.Questions(ctx, ws, true)
	if err != nil {
		return Question{}, false, err
	}
	for _, q := range qs {
		if q.Kind == "delivery-preview" && q.Open() {
			return q, true, nil
		}
	}
	return Question{}, false, nil
}

func (r *Runner) planDeliveryPreview(ctx context.Context, w Workstream, state State) (DeliveryPreview, error) {
	p := DeliveryPreview{
		WS:       w.ID,
		Warnings: []string{},
		Reasons:  []string{},
		Ops:      []DeliveryPreviewOp{},
	}
	if w.Phase == "abandoned" {
		return p, errAbandoned
	}
	q, ok, err := r.openDeliveryPreviewQuestion(ctx, w.ID)
	if err != nil {
		return p, err
	}
	if !ok {
		return p, errNoDeliveryPreview
	}
	p.Question = DeliveryPreviewQuestion{ID: q.ID, Key: q.Key, Instance: q.Instance}

	var st struct {
		Workstream struct {
			Repo string `json:"repo"`
			Base string `json:"base"`
		} `json:"workstream"`
		Round struct {
			Gate int `json:"gate"`
		} `json:"round"`
		PRs        []trackedPull     `json:"prs"`
		PendingOps []pendingOpRecord `json:"pendingOps"`
	}
	if err := json.Unmarshal(state, &st); err != nil {
		return p, err
	}
	p.Round = st.Round.Gate
	wsRepo := deliveryRepo(st.Workstream.Repo)
	if wsRepo == "" {
		wsRepo = deliveryRepo(w.Repo)
	}
	wsBase := strings.TrimSpace(st.Workstream.Base)
	if wsBase == "" {
		wsBase = w.Base
	}
	if wsBase == "" {
		wsBase = "main"
	}

	resolver, hasResolver := r.GitHub.(PullResolver)
	headReader, hasHeadReader := r.GitHub.(BranchHeadReader)
	prCache := map[string]PullDetails{}
	branchCache := map[string]string{}

	readPR := func(repo string, num int) (PullDetails, error) {
		key := fmt.Sprintf("%s#%d", strings.ToLower(repo), num)
		if cached, ok := prCache[key]; ok {
			return cached, nil
		}
		if r.GitHub == nil || !hasResolver {
			return PullDetails{}, errors.New("cannot verify pull requests without GitHub")
		}
		gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		details, err := resolver.PullDetails(gctx, repo, num)
		cancel()
		if err != nil {
			return PullDetails{}, err
		}
		prCache[key] = details
		return details, nil
	}

	readBranch := func(repo, branch string) (string, error) {
		key := strings.ToLower(repo) + ":" + branch
		if cached, ok := branchCache[key]; ok {
			return cached, nil
		}
		if r.GitHub == nil || !hasHeadReader {
			return "", nil
		}
		gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		sha, err := headReader.BranchHead(gctx, repo, branch)
		cancel()
		if err != nil {
			return "", err
		}
		branchCache[key] = sha
		return sha, nil
	}

	for _, op := range st.PendingOps {
		if op.Applied {
			continue
		}
		pr := matchTrackedPull(st.PRs, op)
		repo := deliveryRepo(op.Repo)
		if repo == "" && pr != nil {
			repo = deliveryRepo(pr.Repo)
		}
		if repo == "" {
			repo = wsRepo
		}
		headRepo := deliveryRepo(op.HeadRepo)
		if headRepo == "" && pr != nil {
			headRepo = deliveryRepo(pr.HeadRepo)
		}
		if headRepo == "" {
			headRepo = repo
		}

		item := DeliveryPreviewOp{
			ID:       op.ID,
			Op:       op.Op,
			Actions:  []string{},
			Reasons:  []string{},
			Repo:     repo,
			HeadRepo: headRepo,
			Number:   op.Number,
			Branch:   op.Branch,
			From:     op.From,
			Rebase:   op.Rebase,
			Warnings: []string{},
		}
		if pr != nil {
			if item.ID == "" {
				item.ID = pr.ID
			}
			if item.Number == nil {
				item.Number = pr.Number
			}
			item.URL = pr.URL
			item.Ownership = pr.Ownership
			item.Draft = pr.Draft
			item.State = pr.State
			item.DescriptionPolicy = pr.DescriptionPolicy
		}
		if item.Ownership == "" {
			item.Ownership = "owned"
		}
		if item.DescriptionPolicy == "" {
			if item.Ownership == "external" {
				item.DescriptionPolicy = "preserve"
			} else {
				item.DescriptionPolicy = "managed"
			}
		}

		switch op.Op {
		case "open":
			if item.ID == "" {
				item.ID = "new:" + op.Branch
			}
			item.Actions = []string{"create"}
			item.Ownership = "owned"
			item.Draft = true
			item.DescriptionPolicy = "managed"
			targetBase := wsBase
			if op.Base != nil {
				targetBase = resolvePreviewBase(st.PRs, wsBase, *op.Base)
			}
			item.NewBase = targetBase
			if op.Title != nil {
				item.NewTitle = *op.Title
				item.TitleChanged = strings.TrimSpace(*op.Title) != ""
			}
			if op.Body != nil {
				item.NewBody = *op.Body
				item.BodyChanged = strings.TrimSpace(*op.Body) != ""
			}
			item.NewSHA = op.FromHead
			if hasHeadReader && op.Branch != "" {
				liveHead, err := readBranch(headRepo, op.Branch)
				if err != nil {
					item.Stale = true
					item.Warnings = append(item.Warnings, fmt.Sprintf("branch %s in %s is unavailable: %v", op.Branch, headRepo, err))
				} else if liveHead != "" {
					item.NewSHA = liveHead
					if op.FromHead != "" && liveHead != op.FromHead {
						item.Stale = true
						item.Warnings = append(item.Warnings, fmt.Sprintf("branch %s moved from %s to %s since review — steer for a fresh review", op.Branch, shortSHA(op.FromHead), shortSHA(liveHead)))
					}
				}
			}

		case "update":
			var live PullDetails
			hasLive := false
			if item.Number != nil {
				details, err := readPR(repo, *item.Number)
				if err != nil {
					return p, fmt.Errorf("cannot verify %s#%d: %w", repo, *item.Number, err)
				}
				live = details
				hasLive = true
				item.URL = details.URL
				item.State = details.State
				item.Draft = details.Draft
				if details.HeadRepo != "" {
					item.HeadRepo = deliveryRepo(details.HeadRepo)
					headRepo = item.HeadRepo
				}
				if details.State != "OPEN" {
					item.Stale = true
					item.Warnings = append(item.Warnings, fmt.Sprintf("PR %s#%d is %s (not OPEN)", repo, *item.Number, details.State))
				}
			}

			expectedSHA := op.ExpectedHead
			if op.From == "" && op.FromHead != "" {
				// Direct pushes have already advanced the target past its original pin.
				expectedSHA = op.FromHead
			}
			if expectedSHA == "" && pr != nil {
				if pr.PinnedHead != "" {
					expectedSHA = pr.PinnedHead
				} else {
					expectedSHA = pr.Head
				}
			}
			oldSHA := expectedSHA
			if hasLive && live.Head != "" {
				oldSHA = live.Head
			}
			item.ExpectedSHA = expectedSHA
			item.OldSHA = oldSHA
			if op.From != "" {
				item.NewSHA = op.FromHead
			}

			if op.From != "" && !op.Pushed {
				if expectedSHA != "" && hasLive && live.Head != "" && live.Head != expectedSHA {
					item.HeadDrifted = true
					item.Stale = true
					item.Warnings = append(item.Warnings, fmt.Sprintf("PR #%d remote head moved from %s to %s since review — steer to rebase onto the latest head", *item.Number, shortSHA(expectedSHA), shortSHA(live.Head)))
				}
				if hasHeadReader {
					liveFrom, err := readBranch(headRepo, op.From)
					if err != nil {
						item.Stale = true
						item.Warnings = append(item.Warnings, fmt.Sprintf("staging branch %s in %s is unavailable: %v", op.From, headRepo, err))
					} else if liveFrom != "" {
						item.NewSHA = liveFrom
						if op.FromHead != "" && liveFrom != op.FromHead {
							item.Stale = true
							item.Warnings = append(item.Warnings, fmt.Sprintf("staging branch %s moved from %s to %s since review", op.From, shortSHA(op.FromHead), shortSHA(liveFrom)))
						}
					}
				}
			} else if op.From == "" {
				if op.FromHead != "" && hasLive && live.Head != "" && live.Head != op.FromHead {
					item.HeadDrifted = true
					item.Stale = true
					item.Warnings = append(item.Warnings, fmt.Sprintf("PR #%d remote head moved from %s to %s since review — steer for a fresh review", *item.Number, shortSHA(op.FromHead), shortSHA(live.Head)))
				}
				if hasHeadReader && op.FromHead != "" {
					liveBranch, err := readBranch(headRepo, op.Branch)
					if err != nil {
						item.Stale = true
						item.Warnings = append(item.Warnings, fmt.Sprintf("branch %s in %s is unavailable: %v", op.Branch, headRepo, err))
					} else if liveBranch != "" && liveBranch != op.FromHead {
						item.HeadDrifted = true
						item.Stale = true
						if !hasLive || live.Head != liveBranch {
							item.Warnings = append(item.Warnings, fmt.Sprintf("branch %s moved from %s to %s since review", op.Branch, shortSHA(op.FromHead), shortSHA(liveBranch)))
						}
					}
				}
			}

			pushesCommits := op.From != ""
			if pushesCommits {
				if op.Rebase {
					item.Actions = append(item.Actions, "force-with-lease")
				} else {
					item.Actions = append(item.Actions, "fast-forward")
				}
			}

			oldBase := wsBase
			if hasLive && live.Base != "" {
				oldBase = live.Base
			} else if pr != nil && pr.Base != "" {
				oldBase = pr.Base
			}
			item.OldBase = oldBase
			if op.Base != nil {
				targetBase := resolvePreviewBase(st.PRs, wsBase, *op.Base)
				item.NewBase = targetBase
				if targetBase != "" && targetBase != oldBase {
					item.BaseChanged = true
					item.Actions = append(item.Actions, "retarget")
				}
			}

			oldTitle := ""
			oldBody := ""
			if hasLive {
				oldTitle = live.Title
				oldBody = live.Body
			} else if pr != nil {
				oldTitle = pr.Title
				oldBody = pr.Body
			}
			item.OldTitle = oldTitle
			item.OldBody = oldBody
			if op.Title != nil {
				item.NewTitle = *op.Title
				item.TitleChanged = true
			}
			if op.Body != nil {
				item.NewBody = *op.Body
				item.BodyChanged = true
			}
			if item.TitleChanged || item.BodyChanged {
				item.Actions = append(item.Actions, "edit metadata")
			}
			if len(item.Actions) == 0 {
				item.Actions = []string{"update"}
			}

			label := op.Branch
			if item.Number != nil {
				label = fmt.Sprintf("#%d", *item.Number)
			}
			isExt := item.Ownership == "external"
			isReady := !item.Draft
			isPreserve := item.DescriptionPolicy == "preserve"
			unassigned := pr != nil && !pr.isAssignedOrCreated(w.ID)
			if op.Rebase && (isExt || isReady) {
				kind := "ready (non-draft)"
				if isExt {
					kind = "external"
				}
				item.Reasons = append(item.Reasons, fmt.Sprintf("force-push (rebase) on %s PR %s", kind, label))
			}
			if item.BaseChanged && isExt {
				item.Reasons = append(item.Reasons, fmt.Sprintf("retarget external PR %s (%s -> %s)", label, oldBase, item.NewBase))
			}
			if (item.TitleChanged || item.BodyChanged) && (isExt || isPreserve) {
				kind := "preserve"
				if isExt {
					kind = "external"
				}
				fields := "body"
				if item.TitleChanged && item.BodyChanged {
					fields = "title and body"
				} else if item.TitleChanged {
					fields = "title"
				}
				item.Reasons = append(item.Reasons, fmt.Sprintf("edit %s on %s PR %s", fields, kind, label))
			}
			if unassigned {
				item.Reasons = append(item.Reasons, fmt.Sprintf("mutate PR %s not in initial assignment", label))
			}

		case "close":
			item.Actions = []string{"close"}
			item.Reason = op.Reason
			if item.Number != nil {
				details, err := readPR(repo, *item.Number)
				if err != nil {
					return p, fmt.Errorf("cannot verify %s#%d: %w", repo, *item.Number, err)
				}
				item.URL = details.URL
				item.State = details.State
				item.Draft = details.Draft
				item.OldSHA = details.Head
				item.OldTitle = details.Title
				item.OldBase = details.Base
				if details.State != "OPEN" {
					item.Stale = true
					item.Warnings = append(item.Warnings, fmt.Sprintf("PR %s#%d is already %s", repo, *item.Number, details.State))
				}
			}
			label := op.Branch
			if item.Number != nil {
				label = fmt.Sprintf("#%d", *item.Number)
			}
			isExt := item.Ownership == "external"
			isReady := !item.Draft
			unassigned := pr != nil && !pr.isAssignedOrCreated(w.ID)
			if isExt {
				item.Reasons = append(item.Reasons, fmt.Sprintf("close external PR %s", label))
			} else if isReady {
				item.Reasons = append(item.Reasons, fmt.Sprintf("close ready (non-draft) PR %s", label))
			}
			if unassigned {
				item.Reasons = append(item.Reasons, fmt.Sprintf("close PR %s not in initial assignment", label))
			}
		}

		item.RequiresApproval = len(item.Reasons) > 0
		p.Reasons = append(p.Reasons, item.Reasons...)
		if item.Stale {
			p.Blocked = true
			p.Warnings = append(p.Warnings, item.Warnings...)
		}
		p.Ops = append(p.Ops, item)
	}

	if len(p.Ops) == 0 {
		p.Blocked = true
		p.Warnings = append(p.Warnings, "no pending pull request operations remain to deliver")
	}

	p.Token = deliveryPreviewToken(w, q, state, p)
	return p, nil
}

func deliveryPreviewToken(w Workstream, q Question, state State, p DeliveryPreview) string {
	p.Token = ""
	data, _ := json.Marshal([]any{"delivery-preview", w.ID, w.CreatedAt, q.Instance, state, p.Ops, p.Warnings})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (r *Runner) confirmDeliveryPreview(ctx context.Context, ws string, o deliveryPreviewOptions) (Question, error) {
	r.deleteMu.RLock()
	defer r.deleteMu.RUnlock()
	use := r.sessionLock(ws)
	for deadline := time.Now().Add(time.Second); !use.TryLock(); {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return Question{}, errors.New("workstream busy; try again when idle")
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer use.Unlock()

	w, raw, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return Question{}, err
	}
	if w.Phase == "abandoned" {
		return Question{}, errAbandoned
	}
	if pending, err := r.Store.PendingEvents(ctx, ws); err != nil {
		return Question{}, err
	} else if len(pending) != 0 {
		return Question{}, errors.New("pending event; try again when idle")
	}

	state := State(raw)
	fresh, err := r.planDeliveryPreview(ctx, w, state)
	if err != nil {
		return Question{}, err
	}
	if o.Expected != nil && *o.Expected != fresh.Question.Instance {
		return Question{}, &deliveryPreviewConflictError{err: errQuestionChanged, preview: &fresh}
	}
	if fresh.Blocked {
		msg := "delivery preview is blocked by remote changes"
		if len(fresh.Warnings) > 0 {
			msg = fresh.Warnings[0]
		}
		return Question{}, &deliveryPreviewConflictError{err: errors.New(msg), preview: &fresh}
	}
	if o.Token == "" || fresh.Token != o.Token {
		return Question{}, &deliveryPreviewConflictError{err: errPreviewDeliveryStale, preview: &fresh}
	}

	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return Question{}, err
	}
	defer tx.Rollback()

	var curState string
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT state FROM workstreams WHERE id = ?`, ws).Scan(&curState); err != nil {
		return Question{}, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events e WHERE ws=? AND NOT EXISTS (SELECT 1 FROM steps s WHERE s.event_seq=e.seq))`, ws).Scan(&busy); err != nil {
		return Question{}, err
	}
	if busy || curState != string(raw) {
		return Question{}, errPreviewDeliveryStale
	}

	expected := fresh.Question.Instance
	q, err := scanQ(tx.QueryRowContext(ctx, `SELECT `+qCols+` FROM questions WHERE ws = ? AND key = ?`, ws, fresh.Question.Key))
	if err != nil {
		return Question{}, err
	}
	if !q.Open() || q.Kind != "delivery-preview" || q.Instance != expected {
		return Question{}, errPreviewDeliveryStale
	}
	t := now()
	ans := "Deliver"
	if _, err := tx.ExecContext(ctx, `UPDATE questions SET answer = ?, answered_at = ? WHERE ws = ? AND key = ?`, ans, t, ws, q.Key); err != nil {
		return Question{}, err
	}
	q.Answer = &ans
	at := parseT(t)
	q.AnsweredAt = &at
	if err := addFeed(ctx, tx, q.WS, "question.answered", map[string]any{"id": q.ID, "key": q.Key, "answer": ans}); err != nil {
		return Question{}, err
	}
	body := map[string]any{"kind": "answered", "question": q.Key, "answer": ans}
	if _, err := appendEvent(ctx, tx, q.WS, body); err != nil {
		return Question{}, err
	}
	if err := tx.Commit(); err != nil {
		return Question{}, err
	}
	r.Kick(ws)
	r.publish()
	return q, nil
}

func (s *server) deliveryPreview(w http.ResponseWriter, req *http.Request) {
	ctx, ws := req.Context(), req.PathValue("ws")
	if req.Method == http.MethodPost {
		var o deliveryPreviewOptions
		if !readBody(w, req, &o) {
			return
		}
		action := strings.ToLower(strings.TrimSpace(o.Action))
		if action == "steer" {
			text := strings.TrimSpace(o.Text)
			if text == "" {
				httpError(w, http.StatusBadRequest, errors.New("text is required to steer"))
				return
			}
			stream, _, err := s.st.Workstream(ctx, ws)
			if err != nil {
				storeError(w, err)
				return
			}
			if stream.Phase == "abandoned" {
				httpError(w, http.StatusConflict, errAbandoned)
				return
			}
			if _, ok, err := s.r.openDeliveryPreviewQuestion(ctx, ws); err != nil {
				storeError(w, err)
				return
			} else if !ok {
				httpError(w, http.StatusConflict, errNoDeliveryPreview)
				return
			}
			ev, err := s.r.Steer(ctx, ws, text)
			if err != nil {
				storeError(w, err)
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"steered": true, "event": ev})
			return
		}
		if action != "" && action != "deliver" {
			httpError(w, http.StatusBadRequest, fmt.Errorf("unknown action %q (want deliver or steer)", o.Action))
			return
		}
		q, err := s.r.confirmDeliveryPreview(ctx, ws, o)
		if err != nil {
			var conflict *deliveryPreviewConflictError
			if errors.As(err, &conflict) {
				resp := map[string]any{"error": conflict.Error()}
				if conflict.preview != nil {
					resp["preview"] = conflict.preview
				}
				writeJSON(w, http.StatusConflict, resp)
				return
			}
			if errors.Is(err, ErrNotFound) {
				httpError(w, http.StatusNotFound, err)
				return
			}
			httpError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"delivered": true, "question": q})
		return
	}

	stream, raw, err := s.st.Workstream(ctx, ws)
	if err != nil {
		storeError(w, err)
		return
	}
	p, err := s.r.planDeliveryPreview(ctx, stream, State(raw))
	if err != nil {
		if errors.Is(err, errNoDeliveryPreview) || errors.Is(err, errAbandoned) {
			httpError(w, http.StatusConflict, err)
			return
		}
		httpError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// isDeliveryPreviewReasonSet is a small helper kept for consistent test assertions.
func hasDeliveryPreviewAction(op DeliveryPreviewOp, action string) bool {
	return slices.Contains(op.Actions, action)
}
