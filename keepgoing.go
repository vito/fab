package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Keep going lets the owner delegate to one conversation's chief. Turning
// it on opens a grant and turning it off closes it, for good: a turn acts
// under the grant that was open when it was accepted, so one queued or
// running from before can't use a later one. Every write a chief makes on
// its own decision is checked against the open grant in the transaction
// that makes it, not when the turn was launched.
//
// It widens whose decision something can be, not what fab can do. There is
// still no merge, no answering of permission prompts and nothing only the
// owner's UI offers.
const keepGoingSchema = `
CREATE TABLE IF NOT EXISTS conversation_grants (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation TEXT NOT NULL,
	on_at        TEXT NOT NULL,
	off_at       TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS grant_open ON conversation_grants(conversation) WHERE off_at IS NULL;
CREATE TABLE IF NOT EXISTS conversation_actions (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	grant_id     INTEGER NOT NULL,           -- 0: at the owner's request
	conversation TEXT NOT NULL,
	turn         INTEGER NOT NULL,
	at           TEXT NOT NULL,
	verb         TEXT NOT NULL,
	target       TEXT NOT NULL,
	ws           TEXT NOT NULL,              -- whose history it is in, if any
	reason       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS conversation_actions_of ON conversation_actions(conversation, id);
`

type grantRef struct {
	id           int64
	conversation string
}

// openGrant is the conversation's grant while Keep going is on, else 0.
func openGrant(ctx context.Context, q querier, id string) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx, `SELECT coalesce((SELECT id FROM conversation_grants WHERE conversation=? AND off_at IS NULL),0)`, id).Scan(&n)
	return n, err
}

func grantTo(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	var n int64
	err := tx.QueryRowContext(ctx, `INSERT INTO conversation_grants(conversation,on_at) VALUES(?,?) RETURNING id`, id, now()).Scan(&n)
	return n, err
}

func (s *Store) openGrants(ctx context.Context) ([]grantRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,conversation FROM conversation_grants WHERE off_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []grantRef
	for rows.Next() {
		var g grantRef
		if err := rows.Scan(&g.id, &g.conversation); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// setKeepGoing is the owner's switch. On wakes the conversation to look for
// what is already blocked. Off drops the wakes that needed it; ordinary
// watches and work already launched stay.
func (r *Runner) setKeepGoing(ctx context.Context, id string, on bool) error {
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	turn, _, err := latestTurn(ctx, tx, id)
	if err != nil {
		return err
	}
	grant, err := openGrant(ctx, tx, id)
	if err != nil {
		return err
	}
	if on == (grant != 0) {
		return nil
	}
	if on {
		if grant, err = grantTo(ctx, tx, id); err != nil {
			return err
		}
		if err := addWake(ctx, tx, id, grant, wakeItem{Kind: "on", key: fmt.Sprintf("%d/on", grant)}); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_grants SET off_at=? WHERE id=?`, now(), grant); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_wakes SET turn=0 WHERE conversation=? AND grant_id=? AND turn IS NULL`, id, grant); err != nil {
			return err
		}
	}
	if err := touchTurn(ctx, tx, id, turn); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.publish()
	return nil
}

type grantRecord struct {
	id      int64
	OnAt    string            `json:"onAt"`
	OffAt   string            `json:"offAt,omitempty"`
	Actions []delegatedAction `json:"actions"`
}

// delegatedAction is something a chief decided itself under a grant.
type delegatedAction struct {
	Turn   int    `json:"turn"`
	At     string `json:"at"`
	Verb   string `json:"verb"`
	Target string `json:"target"`
	WS     string `json:"workstream,omitempty"`
	Reason string `json:"reason"`
}

func (s *Store) grants(ctx context.Context, id string) ([]grantRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.id,g.on_at,coalesce(g.off_at,''),a.turn,a.at,a.verb,a.target,coalesce((SELECT f.id FROM former_paths f WHERE f.old=a.ws),a.ws),a.reason
		FROM conversation_grants g LEFT JOIN conversation_actions a ON a.grant_id=g.id
		WHERE g.conversation=? ORDER BY g.id,a.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []grantRecord{}
	for rows.Next() {
		g := grantRecord{Actions: []delegatedAction{}}
		var turn sql.NullInt64
		var at, verb, target, ws, reason sql.NullString
		if err := rows.Scan(&g.id, &g.OnAt, &g.OffAt, &turn, &at, &verb, &target, &ws, &reason); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].id != g.id {
			out = append(out, g)
		}
		if turn.Valid {
			last := &out[len(out)-1]
			last.Actions = append(last.Actions, delegatedAction{int(turn.Int64), at.String, verb.String, target.String, ws.String, reason.String})
		}
	}
	return out, rows.Err()
}

// actionsSinceOwner lists what the chief has already done, for a turn that
// follows a restart or a compaction.
func (s *Store) actionsSinceOwner(ctx context.Context, q querier, id string) ([]string, error) {
	owner, err := s.lastOwnerTurn(ctx, q, id)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT * FROM (SELECT id,turn,verb,target FROM conversation_actions
		WHERE conversation=? AND turn>=? AND grant_id!=0 ORDER BY id DESC LIMIT 40) ORDER BY id`, id, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n int64
		var turn int
		var verb, target string
		if err := rows.Scan(&n, &turn, &verb, &target); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("- turn %d: %s %s", turn, verb, target))
	}
	return out, rows.Err()
}

// chiefActor is a conversation's chief making a write. With a reason it is
// the chief's own decision, else something the owner asked for.
type chiefActor struct {
	conversation string
	turn         int
	reason       string
}

type actorKey struct{}

func withActor(ctx context.Context, a chiefActor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// asFab is for what fab does because of a write already authorized.
func asFab(ctx context.Context) context.Context {
	return context.WithValue(ctx, actorKey{}, nil)
}

func actorOf(ctx context.Context) (chiefActor, bool) {
	a, ok := ctx.Value(actorKey{}).(chiefActor)
	return a, ok
}

// ownDecision is why the chief decided ctx's write itself, or "".
func ownDecision(ctx context.Context) string {
	a, _ := actorOf(ctx)
	return a.reason
}

// decidedBy adds who decided ctx's write to what a feed entry says of it:
// "by":"chief" for its own decision, else nothing, as for the owner.
func decidedBy(ctx context.Context, data map[string]any) map[string]any {
	if ownDecision(ctx) != "" {
		data["by"] = "chief"
	}
	return data
}

// errNotAllowed refuses a chief's write: whose authority it lacks.
type errNotAllowed struct{ why string }

func (e errNotAllowed) Error() string { return e.why }

const maxDecisionReason = 1000

// actorContext reads who a conversation's chief says it is acting for. The
// module it calls through sets these: the model supplies only the reason.
// A chief without a turn (from before Keep going) can't write.
func actorContext(r *http.Request) (context.Context, error) {
	if r.Method != http.MethodPost || r.Header.Get("X-Fab-Persistent") == "" {
		return r.Context(), nil
	}
	var a chiefActor
	if id, n, ok := strings.Cut(r.Header.Get("X-Fab-Turn"), "/"); ok {
		a.conversation = id
		a.turn, _ = strconv.Atoi(n)
	}
	reason, err := url.PathUnescape(r.Header.Get("X-Fab-Decision"))
	if err != nil || utf8.RuneCountInString(reason) > maxDecisionReason {
		return nil, fmt.Errorf("give a reason of at most %d characters", maxDecisionReason)
	}
	a.reason = strings.TrimSpace(reason)
	return withActor(r.Context(), a), nil
}

// authorize checks and records a chief's write, in its transaction. Others
// (the owner, builders, fab itself) aren't its concern. ws is the
// workstream whose history says so, if any.
func authorize(ctx context.Context, tx *sql.Tx, verb, target, ws string) error {
	a, ok := actorOf(ctx)
	if !ok {
		return nil
	}
	var state, event, sends string
	var turn int
	var held int64
	err := tx.QueryRowContext(ctx, `SELECT turn,state,event,grant_id,followups FROM conversation_turns WHERE id=? ORDER BY turn DESC LIMIT 1`, a.conversation).
		Scan(&turn, &state, &event, &held, &sends)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err != nil || turn != a.turn || !(threadSummary{State: state}).active() {
		return errNotAllowed{"this conversation turn has ended, so it can't act any more"}
	}
	grant, err := openGrant(ctx, tx, a.conversation)
	if err != nil {
		return err
	}
	if a.reason != "" {
		if grant == 0 {
			return errNotAllowed{"Keep going is off, so this isn't yours to decide. Recommend it, or draft a proposal; do it only if the owner asks"}
		}
		if grant != held {
			return errNotAllowed{"Keep going was switched on after this turn began. The next turn can act under it"}
		}
	} else {
		var follow []followup
		if err := json.Unmarshal([]byte(sends), &follow); err != nil {
			return err
		}
		asked := event == ""
		if held != 0 && held != grant {
			// Switched off since: what was decided under it no longer
			// stands. A later message from the owner is a new request.
			var off string
			if err := tx.QueryRowContext(ctx, `SELECT off_at FROM conversation_grants WHERE id=?`, held).Scan(&off); err != nil {
				return err
			}
			asked = false
			for _, f := range follow {
				asked = asked || f.At > off
			}
			if !asked {
				return errNotAllowed{"Keep going was switched off during this turn. Stop here and report; act only on what the owner asks next"}
			}
		}
		if !asked && len(follow) == 0 {
			if grant != 0 {
				return errNotAllowed{"the owner didn't ask for this: fab woke you. If you decide to do it under Keep going, say why in ownDecision"}
			}
			return errNotAllowed{"the owner didn't ask for this: fab woke you, and Keep going is off. Recommend it, or draft a proposal"}
		}
		grant = 0
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_actions(grant_id,conversation,turn,at,verb,target,ws,reason) VALUES(?,?,?,?,?,?,?,?)`,
		grant, a.conversation, a.turn, now(), verb, target, ws, a.reason); err != nil {
		return err
	}
	if a.reason == "" || ws == "" {
		return nil
	}
	return addFeed(ctx, tx, ws, "chief.acted", map[string]any{
		"verb": verb, "target": target, "reason": a.reason, "conversation": a.conversation, "turn": a.turn,
	})
}

// chiefMark opens what a chief decided wherever an agent would otherwise
// read it as the owner's words. The factory looks for its start.
const chiefMark = "[From the owner's chief under Keep going, not from the owner."

// attribute is text as the chief's own, if ctx's write is.
func attribute(ctx context.Context, text string) string {
	if why := ownDecision(ctx); why != "" {
		return chiefMark + " Why: " + why + "]\n" + text
	}
	return text
}

// attributeAnswer marks an answer's free text, which reaches a builder. An
// option on its first line stays as it is: the factory matches it.
func attributeAnswer(ctx context.Context, q Question, answer string) string {
	first, rest, _ := strings.Cut(strings.TrimSpace(answer), "\n")
	for i, opt := range q.Options {
		if a := strings.TrimSpace(first); strings.EqualFold(a, opt) || strings.EqualFold(a, string(rune('A'+i))) {
			if rest = strings.TrimSpace(rest); rest == "" {
				return answer
			}
			return first + "\n" + attribute(ctx, rest)
		}
	}
	return attribute(ctx, answer)
}

// ownerOnlyQuestion kinds consent to repeat a write that may have happened
// or to take on someone else's change.
func ownerOnlyQuestion(kind string) bool { return kind == "dispatch-lost" || kind == "changed" }

// delegable refuses the answers which only the owner can give: abandoning,
// accepting a final BLOCK, attesting what they checked. A repair or leaving
// the pull requests as drafts accepts nothing, so the chief can choose it.
func delegable(q Question, answer string) error {
	first, _, _ := strings.Cut(strings.TrimSpace(answer), "\n")
	first = strings.TrimSpace(first)
	for i, opt := range q.Options {
		if strings.EqualFold(first, string(rune('A'+i))) {
			first = opt
		}
	}
	// With Deliver on or off, these end the work on a BLOCK.
	accepts := strings.EqualFold(first, "Mark ready anyway") || strings.EqualFold(first, "Finish with findings")
	if ownerOnlyQuestion(q.Kind) || abandons(q, answer) || accepts {
		return errNotAllowed{"only the owner can answer this one, or answer it this way. Leave it in Needs you with your recommendation"}
	}
	return nil
}

// permitPrompt is authorize for an answer to a permission prompt. Keep
// going never covers those: a chief only passes on the owner's.
func (s *Store) permitPrompt(ctx context.Context, ws string) error {
	if _, ok := actorOf(ctx); !ok {
		return nil
	}
	if ownDecision(ctx) != "" {
		return errNotAllowed{"a permission prompt is the owner's to answer, whatever Keep going says"}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, "answerPrompt", ws, ws); err != nil {
		return err
	}
	return tx.Commit()
}

// ownersSwitch refuses Keep going to a chief or builder, whatever it was
// asked.
func ownersSwitch(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-Fab-Persistent") != "" || r.Header.Get("X-Fab-Client") != "" || r.Header.Get("X-Fab-Writer") != "" {
		httpError(w, http.StatusForbidden, errors.New("only the owner can switch Keep going, in fab's UI"))
		return false
	}
	return true
}

// keepGoing is the owner's switch: {on}. A conversation can also start with
// it on (sendConversation).
func (s *server) keepGoing(w http.ResponseWriter, r *http.Request) {
	if !ownersSwitch(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	var in struct{ On *bool }
	if !readBody(w, r, &in) {
		return
	}
	if in.On == nil {
		httpError(w, http.StatusBadRequest, errors.New("specify on"))
		return
	}
	if err := s.r.setKeepGoing(r.Context(), id, *in.On); err != nil {
		storeError(w, err)
		return
	}
	s.conversation(w, r)
}
