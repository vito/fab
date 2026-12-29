package fab

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A notification is context from the owner for work already underway. A
// note is remembered, a steer redirects work; a notification does neither:
// no factory event, no new turn, nothing waits on it. It stays with its
// workstream, later rounds and replacement agents included, until the work
// is done or it is withdrawn or replaced.
//
// An agent gets it one of two ways. fab's decisions fold carries the active
// ones, so it is in the opening task of agents spawned later. An agent
// already mid-turn gets a passive message, which joins the next model step
// only if there is one. Either way a delivery row means the text is in that
// agent's context: its own messages say so, or the engine's receipt does.
const notificationsSchema = `
CREATE TABLE IF NOT EXISTS notifications (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	ws           TEXT NOT NULL,
	text         TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	withdrawn_at TEXT,
	replaced_by  INTEGER,
	finished     INTEGER NOT NULL DEFAULT 0 -- it ended with the work
);
CREATE INDEX IF NOT EXISTS notifications_ws ON notifications (ws, id);
CREATE TABLE IF NOT EXISTS notification_deliveries (
	notification INTEGER NOT NULL,
	handle       TEXT NOT NULL,
	withdrawal   INTEGER NOT NULL DEFAULT 0, -- that it no longer applies, to an agent that has it
	ref          TEXT NOT NULL DEFAULT '',   -- the message carrying it; '' in the agent's opening task
	delivered_at TEXT,                       -- NULL while that message waits for a model step
	PRIMARY KEY (notification, handle, withdrawal)
);
CREATE TRIGGER IF NOT EXISTS notification_deleted AFTER DELETE ON notifications BEGIN
	DELETE FROM notification_deliveries WHERE notification = OLD.id;
END;`

// maxNotification keeps a notification a remark, not a brief: every later
// agent of the workstream reads it.
const maxNotification = 4000

// Notification is context the owner gave one workstream.
type Notification struct {
	ID          int64                  `json:"id"`
	WS          string                 `json:"ws"`
	Text        string                 `json:"text"`
	CreatedAt   time.Time              `json:"createdAt"`
	WithdrawnAt *time.Time             `json:"withdrawnAt,omitempty"`
	ReplacedBy  int64                  `json:"replacedBy,omitempty"`
	Finished    bool                   `json:"finished,omitempty"` // withdrawn because the work was done
	Deliveries  []NotificationDelivery `json:"deliveries"`
}

// NotificationDelivery is one agent that has the text in its context.
type NotificationDelivery struct {
	Handle  string    `json:"handle"`
	Role    string    `json:"role"`
	Name    string    `json:"name,omitempty"`
	At      time.Time `json:"at"`
	Opening bool      `json:"opening"` // in its opening task, not sent mid-turn
}

// SkippedWorkstream is one a notification was not recorded for.
type SkippedWorkstream struct {
	WS     string `json:"ws"`
	Reason string `json:"reason"`
}

// ErrInvalidNotification is a notification fab can't record.
type ErrInvalidNotification struct{ Reason string }

func (e ErrInvalidNotification) Error() string { return "invalid notification: " + e.Reason }

var (
	errNoneToNotify = errors.New("no selected workstream is unfinished")
	errNotActive    = errors.New("the notification was already withdrawn or replaced")
)

// AddNotification records text for each unfinished workstream of wss, all or
// none; finished ones are skipped with a reason. With replaces, an active
// notification of the one workstream named, that one is withdrawn as the
// new one is recorded.
func (s *Store) AddNotification(ctx context.Context, wss []string, text string, replaces int64) ([]Notification, []SkippedWorkstream, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return nil, nil, ErrInvalidNotification{"text is required"}
	case len(text) > maxNotification:
		return nil, nil, ErrInvalidNotification{fmt.Sprintf("text is over %d bytes; put the detail in a note and name it", maxNotification)}
	case len(wss) == 0:
		return nil, nil, ErrInvalidNotification{"name at least one workstream"}
	}
	text = attribute(ctx, text)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	added, skipped := []Notification{}, []SkippedWorkstream{}
	seen := map[string]bool{}
	for _, ws := range wss {
		if ws = strings.Trim(strings.TrimSpace(ws), "/"); seen[ws] {
			continue
		}
		seen[ws] = true
		var phase, state string
		if err := tx.QueryRowContext(ctx, `SELECT phase, state FROM workstreams WHERE id = ?`, ws).Scan(&phase, &state); errors.Is(err, sql.ErrNoRows) {
			return nil, nil, fmt.Errorf("workstream %s: %w", ws, ErrNotFound)
		} else if err != nil {
			return nil, nil, err
		}
		if reason := finished(ws, phase, State(state)); reason != "" {
			skipped = append(skipped, SkippedWorkstream{ws, reason})
			continue
		}
		if err := authorize(ctx, tx, "notify", ws, ws); err != nil {
			return nil, nil, err
		}
		t := now()
		r, err := tx.ExecContext(ctx, `INSERT INTO notifications (ws, text, created_at) VALUES (?, ?, ?)`, ws, text, t)
		if err != nil {
			return nil, nil, err
		}
		id, err := r.LastInsertId()
		if err != nil {
			return nil, nil, err
		}
		added = append(added, Notification{ID: id, WS: ws, Text: text, CreatedAt: parseT(t), Deliveries: []NotificationDelivery{}})
		data := decidedBy(ctx, map[string]any{"id": id, "text": text})
		if replaces != 0 {
			data["replaces"] = replaces
		}
		if err := addFeed(ctx, tx, ws, "notification.recorded", data); err != nil {
			return nil, nil, err
		}
	}
	if len(added) == 0 {
		return nil, skipped, errNoneToNotify
	}
	if replaces != 0 {
		if len(seen) != 1 {
			return nil, nil, ErrInvalidNotification{"replaces needs exactly the workstream it belongs to"}
		}
		if err := withdrawNotification(ctx, tx, added[0].WS, replaces, added[0].ID); err != nil {
			return nil, nil, err
		}
	}
	return added, skipped, tx.Commit()
}

// finished says why ws takes no notification, or "".
func finished(ws, phase string, state State) string {
	var f struct{ Report struct{ Status string } }
	if json.Unmarshal(state, &f) == nil && phase == "done" && (f.Report.Status == "due" || f.Report.Status == "writing") {
		return "" // its reporter is still to finish
	}
	if status, _ := workstreamTaskStatus(ws, phase, state); status != "OPEN" {
		return phase
	}
	return ""
}

// WithdrawNotification ends a notification. Agents that have it are told.
func (s *Store) WithdrawNotification(ctx context.Context, id int64) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var ws string
	if err := tx.QueryRowContext(ctx, `SELECT ws FROM notifications WHERE id = ?`, id).Scan(&ws); errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	} else if err != nil {
		return "", err
	}
	if err := authorize(ctx, tx, "withdrawNotification", strconv.FormatInt(id, 10), ws); err != nil {
		return "", err
	}
	if err := withdrawNotification(ctx, tx, ws, id, 0); err != nil {
		return "", err
	}
	if err := addFeed(ctx, tx, ws, "notification.withdrawn", decidedBy(ctx, map[string]any{"id": id})); err != nil {
		return "", err
	}
	return ws, tx.Commit()
}

func withdrawNotification(ctx context.Context, tx *sql.Tx, ws string, id, by int64) error {
	r, err := tx.ExecContext(ctx, `UPDATE notifications SET withdrawn_at = ?, replaced_by = nullif(?, 0)
		WHERE id = ? AND ws = ? AND withdrawn_at IS NULL`, now(), by, id, ws)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, errNotActive)
	}
	return nil
}

// endNotifications ends ws's active notifications when a step finishes the
// work, so old advice can't reach what a later steer reopens. While a
// reporter still writes they are kept for it, so a step that reopens the
// work ends them too, except any given since that step was asked for.
func endNotifications(ctx context.Context, tx *sql.Tx, ev Event, prev, state State) error {
	phase, before := state.Phase(), now()
	if finished(ev.WS, phase, state) == "" {
		if prev.Phase() != "done" || phase == "done" {
			return nil
		}
		before = ev.At.UTC().Format(timeFormat)
	}
	_, err := tx.ExecContext(ctx, `UPDATE notifications SET withdrawn_at = ?, finished = 1
		WHERE ws = ? AND withdrawn_at IS NULL AND created_at <= ?`, now(), ev.WS, before)
	return err
}

// Notifications are ws's, newest first, with the agents that have them.
func (s *Store) Notifications(ctx context.Context, ws string) ([]Notification, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT n.id, n.text, n.created_at, n.withdrawn_at, coalesce(n.replaced_by, 0), n.finished,
			d.handle, d.ref, d.delivered_at, coalesce(a.role, ''), coalesce(a.name, '')
		FROM notifications n
		LEFT JOIN notification_deliveries d ON d.notification = n.id AND d.withdrawal = 0 AND d.delivered_at IS NOT NULL
		LEFT JOIN agents a ON a.handle = d.handle
		WHERE n.ws = ? ORDER BY n.id DESC, d.delivered_at, d.handle`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Notification{}
	for rows.Next() {
		n := Notification{WS: ws, Deliveries: []NotificationDelivery{}}
		var d NotificationDelivery
		var created string
		var withdrawn, handle, ref, at sql.NullString
		if err := rows.Scan(&n.ID, &n.Text, &created, &withdrawn, &n.ReplacedBy, &n.Finished, &handle, &ref, &at, &d.Role, &d.Name); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != n.ID {
			n.CreatedAt, n.WithdrawnAt = parseT(created), parseTime(withdrawn)
			out = append(out, n)
		}
		if handle.Valid {
			d.Handle, d.At, d.Opening = handle.String, parseT(at.String), ref.String == ""
			last := &out[len(out)-1]
			last.Deliveries = append(last.Deliveries, d)
		}
	}
	return out, rows.Err()
}

const notificationGuide = "Context from the owner (or the owner's chief, where one says so) for work already underway. It is not a new task or a change of direction: keep to your assignment and apply it where it is relevant. No reply or acknowledgement is needed. It is private: never quote or mention it in pull requests, commits or public summaries."

func notificationBlock(id int64, text string) string {
	return fmt.Sprintf("<owner-notification id=\"%d\">\n%s\n</owner-notification>", id, text)
}

// notificationMark finds the notifications in an agent's messages, quoted
// or not.
var notificationMark = regexp.MustCompile(`<owner-notification id="(\d+)">`)

// OpeningNotifications is what an agent spawned for ws now should start
// with: its active notifications, "" for none. Once the work is done, that
// is only a reporter: a builder spawned from there is for reopened work,
// and the step spawning it ends them (endNotifications).
func (s *Store) OpeningNotifications(ctx context.Context, ws string, reporter bool) (string, error) {
	ws = strings.Trim(ws, "/")
	if !reporter {
		if done, err := s.count(ctx, `SELECT count(*) FROM workstreams WHERE id = ? AND phase = 'done'`, ws); err != nil || done > 0 {
			return "", err
		}
	}
	all, err := s.Notifications(ctx, ws)
	if err != nil {
		return "", err
	}
	var blocks []string
	for _, n := range all {
		if n.WithdrawnAt == nil {
			blocks = append(blocks, notificationBlock(n.ID, n.Text))
		}
	}
	if len(blocks) == 0 {
		return "", nil
	}
	slices.Reverse(blocks) // oldest first, as they were given
	return "OWNER NOTIFICATIONS\n" + notificationGuide + "\n\n" + strings.Join(blocks, "\n\n") + "\n\n", nil
}

// owedNotification is what an agent has yet to be told: a notification's
// text, or that one it has no longer applies.
type owedNotification struct {
	id         int64
	text       string
	withdrawal bool
}

func notificationMessage(owed []owedNotification) string {
	parts := []string{notificationGuide}
	for _, o := range owed {
		if o.withdrawal {
			parts = append(parts, fmt.Sprintf("Owner notification %d no longer applies: disregard it.", o.id))
		} else {
			parts = append(parts, notificationBlock(o.id, o.text))
		}
	}
	return strings.Join(parts, "\n\n")
}

// owedNotifications are what handle, an agent of ws, has yet to be told,
// and the messages on their way to it. What one of those carries isn't
// owed, but that it no longer applies is.
func (s *Store) owedNotifications(ctx context.Context, ws, handle string) (owed []owedNotification, pending []string, err error) {
	pending, err = s.strings(ctx, `SELECT DISTINCT ref FROM notification_deliveries WHERE handle = ? AND delivered_at IS NULL`, handle)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, text, withdrawn_at IS NOT NULL FROM notifications n
		WHERE ws = ?1 AND iif(withdrawn_at IS NULL,
			NOT EXISTS (SELECT 1 FROM notification_deliveries d WHERE d.notification = n.id AND d.handle = ?2 AND d.withdrawal = 0),
			EXISTS (SELECT 1 FROM notification_deliveries d WHERE d.notification = n.id AND d.handle = ?2 AND d.withdrawal = 0)
				AND NOT EXISTS (SELECT 1 FROM notification_deliveries d WHERE d.notification = n.id AND d.handle = ?2 AND d.withdrawal = 1))
		ORDER BY id`, ws, handle)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var o owedNotification
		if err := rows.Scan(&o.id, &o.text, &o.withdrawal); err != nil {
			return nil, nil, err
		}
		owed = append(owed, o)
	}
	return owed, pending, rows.Err()
}

// notificationsSent records the message carrying owed to handle.
func (s *Store) notificationsSent(ctx context.Context, handle, ref string, owed []owedNotification) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, o := range owed {
		// Its workstream may have been deleted since.
		if _, err := tx.ExecContext(ctx, `INSERT INTO notification_deliveries (notification, handle, withdrawal, ref)
			SELECT id, ?, ?, ? FROM notifications WHERE id = ? ON CONFLICT DO NOTHING`, handle, o.withdrawal, ref, o.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// notificationsSettled records what became of the message ref: its model
// step included it, or it expired and its contents are owed again.
func (s *Store) notificationsSettled(ctx context.Context, a AgentRow, ref string, delivered bool) error {
	if !delivered {
		_, err := s.db.ExecContext(ctx, `DELETE FROM notification_deliveries WHERE handle = ? AND ref = ? AND delivered_at IS NULL`, a.Handle, ref)
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `UPDATE notification_deliveries SET delivered_at = ? WHERE handle = ? AND ref = ? AND delivered_at IS NULL
		RETURNING notification, withdrawal`, now(), a.Handle, ref)
	if err != nil {
		return err
	}
	var got []owedNotification
	for rows.Next() {
		var o owedNotification
		if err := rows.Scan(&o.id, &o.withdrawal); err != nil {
			rows.Close()
			return err
		}
		got = append(got, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, o := range got {
		if err := addNotificationFeed(ctx, tx, a, o, false); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// notificationsSeen records the notifications found in a's own messages.
func (s *Store) notificationsSeen(ctx context.Context, a AgentRow, ids []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		r, err := tx.ExecContext(ctx, `INSERT INTO notification_deliveries (notification, handle, delivered_at)
			SELECT id, ?, ? FROM notifications WHERE id = ? AND ws = ? ON CONFLICT DO NOTHING`, a.Handle, now(), id, a.WS)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n > 0 {
			if err := addNotificationFeed(ctx, tx, a, owedNotification{id: id}, true); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func addNotificationFeed(ctx context.Context, tx execer, a AgentRow, o owedNotification, opening bool) error {
	return addFeed(WithTrace(ctx, a.TraceID, a.SpanID), tx, a.WS, "notification.delivered", map[string]any{
		"id": o.id, "handle": a.Handle, "role": a.Role, "name": a.Name, "withdrawal": o.withdrawal, "opening": opening,
	})
}

// notifiable are the agents that may still be live in workstreams that
// have notifications.
func (s *Store) notifiable(ctx context.Context) ([]AgentRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentCols+` FROM agents
		WHERE state NOT IN ('STOPPED', 'LOST', 'RELEASED') AND ws IN (SELECT ws FROM notifications)
		AND ws NOT IN (SELECT id FROM workstreams WHERE phase = 'abandoned') ORDER BY created_at, handle`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentRow
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Notify records text for the workstreams and offers it to their running
// agents. Nothing waits on that, and no factory event is made.
func (r *Runner) Notify(ctx context.Context, wss []string, text string, replaces int64) ([]Notification, []SkippedWorkstream, error) {
	added, skipped, err := r.Store.AddNotification(r.controlCtx(ctx), wss, text, replaces)
	if err != nil {
		return added, skipped, err
	}
	r.publish()
	r.deliverNotifications()
	return added, skipped, nil
}

// WithdrawNotification ends a notification for current and later agents.
func (r *Runner) WithdrawNotification(ctx context.Context, id int64) error {
	if _, err := r.Store.WithdrawNotification(r.controlCtx(ctx), id); err != nil {
		return err
	}
	r.publish()
	r.deliverNotifications()
	return nil
}

// notifyAgent is kept in memory only: losing it costs a second look at the
// agent, never a delivery record. notifyMu guards it, except read, which is
// the look's own.
type notifyAgent struct {
	looking bool            // one look at a time
	again   bool            // something may have changed during it
	waiting map[string]bool // messages whose outcome is awaited
	refuse  bool            // its engine has no passive send
	read    bool            // its opening task was read for notifications
}

// deliverNotifications has each agent that may be owed a notification
// looked at, one goroutine each. It runs when one is recorded or withdrawn
// and with every poll, which is what retries an expired message.
func (r *Runner) deliverNotifications() {
	if r.ctx == nil {
		return
	}
	agents, err := r.Store.notifiable(r.ctx)
	if err != nil {
		log.Printf("notifications: %v", err)
		return
	}
	r.notifyMu.Lock()
	defer r.notifyMu.Unlock()
	if r.notifying == nil {
		r.notifying = map[string]*notifyAgent{}
	}
	for _, a := range agents {
		st := r.notifying[a.Handle]
		if st == nil {
			st = &notifyAgent{waiting: map[string]bool{}}
			r.notifying[a.Handle] = st
		}
		if st.looking {
			st.again = true
			continue
		}
		st.looking = true
		go func() {
			for again := true; again; {
				if err := r.notifyAgent(r.ctx, a, st); err != nil && r.ctx.Err() == nil {
					log.Printf("notify %s %s: %v", a.WS, a.Handle, err)
				}
				r.notifyMu.Lock()
				again, st.again = st.again && r.ctx.Err() == nil, false
				st.looking = again
				r.notifyMu.Unlock()
			}
		}()
	}
}

// notifyAgent brings one agent up to date as far as it can without waking
// it. It doesn't wait for a message to be delivered: that can take a long
// tool call, and a correction made meanwhile has to join the same model
// step, which takes every message sent before it.
func (r *Runner) notifyAgent(ctx context.Context, a AgentRow, st *notifyAgent) error {
	if !st.read {
		if read, err := r.readNotifications(ctx, a); err != nil || !read {
			return err
		}
		st.read = true
	}
	owed, pending, err := r.Store.owedNotifications(ctx, a.WS, a.Handle)
	if err != nil {
		return err
	}
	for _, ref := range pending {
		r.awaitNotification(a, st, ref)
	}
	if len(owed) == 0 || len(r.notifyRefused([]AgentRow{a})) > 0 {
		return nil
	}
	ref, err := r.sendNotifications(ctx, a, owed)
	switch {
	case errors.Is(err, errNoPassiveSend):
		r.notifyMu.Lock()
		st.refuse = true
		r.notifyMu.Unlock()
		// Nothing else tells an open page.
		if err := r.Store.AddFeed(ctx, a.WS, "notification.refused", map[string]string{"handle": a.Handle, "role": a.Role, "name": a.Name}); err != nil {
			return err
		}
		r.publish()
		return errNoPassiveSend
	case err != nil:
		st.read = false // it may have been accepted: look before repeating it
		return err
	case ref != "":
		r.awaitNotification(a, st, ref)
	}
	return nil
}

// notifyRefused are the agents whose engine is known to have no passive
// send: nothing reaches them mid-turn.
func (r *Runner) notifyRefused(agents []AgentRow) []string {
	r.notifyMu.Lock()
	defer r.notifyMu.Unlock()
	out := []string{}
	for _, a := range agents {
		if st := r.notifying[a.Handle]; st != nil && st.refuse {
			out = append(out, a.Handle)
		}
	}
	return out
}

// awaitNotification has what becomes of the message ref recorded.
func (r *Runner) awaitNotification(a AgentRow, st *notifyAgent, ref string) {
	r.notifyMu.Lock()
	defer r.notifyMu.Unlock()
	if st.waiting[ref] {
		return
	}
	st.waiting[ref] = true
	go func() {
		if err := r.settleNotification(r.ctx, a, ref); err != nil && r.ctx.Err() == nil {
			log.Printf("notify %s %s: %v", a.WS, a.Handle, err)
		}
		r.notifyMu.Lock()
		delete(st.waiting, ref)
		r.notifyMu.Unlock()
	}()
}

func (r *Runner) settleNotification(ctx context.Context, a AgentRow, ref string) error {
	delivery, err := r.Agents.Delivery(ctx, a.Handle, ref)
	var gone GraphQLErrors
	if err != nil && !errors.As(err, &gone) {
		return err // the message may still be there; the next poll asks again
	}
	delivered := delivery == "STEERED"
	if err == nil && !delivered && delivery != "EXPIRED" {
		return fmt.Errorf("message %s: unexpected delivery %q", ref, delivery)
	}
	// Once expired, its contents are owed again: the next poll retries if
	// the agent still runs.
	if err := r.Store.notificationsSettled(ctx, a, ref, delivered); err != nil {
		return err
	}
	r.publish()
	return nil
}

// readNotifications records those already in a's messages, as its opening
// task may hold them. It is not ready until the agent has that task.
func (r *Runner) readNotifications(ctx context.Context, a AgentRow) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conv, err := r.Agents.Conversation(ctx, a.Handle)
	if err != nil {
		return false, err
	}
	ready := false
	var ids []int64
	for _, m := range conv.Messages {
		if m.Role != "USER" || strings.TrimSpace(m.Text) == "" {
			continue // tool results are no message to it
		}
		ready = true
		for _, match := range notificationMark.FindAllStringSubmatch(m.Text, -1) {
			if id, err := strconv.ParseInt(match[1], 10, 64); err == nil && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) > 0 {
		if err := r.Store.notificationsSeen(ctx, a, ids); err != nil {
			return false, err
		}
		r.publish()
	}
	return ready, nil
}

// sendNotifications offers owed to a, if it is mid-turn. The engine, not
// the state read here, guarantees a turn that ends first isn't extended.
// It returns the message's ref, "" if none was sent.
func (r *Runner) sendNotifications(ctx context.Context, a AgentRow, owed []owedNotification) (string, error) {
	use := r.sessionLock(a.WS)
	if !use.TryRLock() {
		return "", nil
	}
	defer use.RUnlock()
	if r.canMessage(ctx, a.WS) != nil {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ctx, err := r.agentOperation(ctx, a.Handle)
	if err != nil {
		return "", err
	}
	state, err := r.Agents.State(ctx, a.Handle)
	if err != nil || state != "RUNNING" && state != "WAITING_INPUT" {
		return "", err
	}
	ref, err := r.Agents.SendPassive(ctx, a.Handle, notificationMessage(owed))
	if err != nil {
		return "", err
	}
	return ref, r.Store.notificationsSent(ctx, a.Handle, ref, owed)
}

// notify records a notification for the selected workstreams:
// {workstreams, text, replaces}. 201 {notifications, skipped}; 404: no such
// workstream; 409: none is unfinished, or replaces is no longer active.
func (s *server) notify(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Workstreams []string
		Text        string
		Replaces    int64
	}
	if !readBody(w, r, &in) {
		return
	}
	added, skipped, err := s.r.Notify(r.Context(), in.Workstreams, in.Text, in.Replaces)
	var bad ErrInvalidNotification
	switch {
	case errors.As(err, &bad):
		httpError(w, http.StatusBadRequest, err)
	case errors.Is(err, errNoneToNotify), errors.Is(err, errNotActive):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "skipped": skipped})
	case err != nil:
		storeError(w, err)
	default:
		writeJSON(w, http.StatusCreated, map[string]any{"notifications": added, "skipped": skipped})
	}
}

func (s *server) withdrawNotification(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		storeError(w, ErrNotFound)
		return
	}
	if err := s.r.WithdrawNotification(r.Context(), id); errors.Is(err, errNotActive) {
		httpError(w, http.StatusConflict, err)
	} else if err != nil {
		storeError(w, err)
	} else {
		writeJSON(w, http.StatusOK, map[string]any{"withdrawn": id})
	}
}
