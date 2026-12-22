package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// A read projection of factory/review.dang. Never infer identity, policy or
// verification from a formatted report, builder disposition or PR state.
type reviewedProblem struct {
	Number, Line, Layer                                                         int
	Path, Claim, Severity, Section, Evidence, Reproduction, Worth, Fix, FixKind string
	Also                                                                        []struct {
		Path, Evidence string
		Line           int
	}
	Finders, Identities, Regressions, Unverified []string
	Sources                                      []int
}
type reviewAttempt struct {
	Round         int
	Head, Verdict string
	Review        *struct {
		Run             string
		Complete        bool
		Missing         []string
		Findings        []reviewedProblem
		VerifiedSources []int
		Rulings         []ruling
		Verification    []struct {
			Round, Finding int
			Identities     []string
			Answer         *disposition
			Status         string
			RestatedAs     []int
		}
	}
}

func (g reviewAttempt) complete() bool {
	return g.Review != nil && g.Review.Complete && (g.Verdict == "PASS" || g.Verdict == "BLOCK")
}

type reviewHistory struct {
	Gates, Incomplete []reviewAttempt
	Answers           []disposition
	LastGate          *reviewAttempt
}

type findingRow struct {
	evidence  string
	Ref       string   `json:"ref"`
	WS        string   `json:"ws"`
	Phase     string   `json:"phase"`
	Claim     string   `json:"claim"`
	Status    string   `json:"status"`
	Open      bool     `json:"open"`
	Last      string   `json:"last"`
	Severity  string   `json:"severity"`
	Detail    string   `json:"detail"`
	Tasks     []string `json:"tasks"`
	Suggested []string `json:"suggested"`
	ids       []string
	deferred  []string
	First     int      `json:"first"`
	Response  string   `json:"response"`
	Checked   int      `json:"checked"`
	lastRound int
	partial   string
}
type findingPage struct {
	Rows             []*findingRow  `json:"findings"`
	Gaps             []string       `json:"gaps"`
	LatestIncomplete map[string]int `json:"latestIncomplete,omitempty"`
}

func occurrence(round, number int) string { return fmt.Sprintf("%d:%d", round, number) }

func (p reviewedProblem) describe() string {
	var b strings.Builder
	if p.Section != "" && p.Section != p.Severity {
		fmt.Fprintf(&b, "%s · ", p.Section)
	}
	fmt.Fprintf(&b, "%s · %s:%d", p.Severity, p.Path, p.Line)
	if p.Layer > 0 {
		fmt.Fprintf(&b, " · layer %d", p.Layer)
	}
	fmt.Fprintf(&b, "\n%s\n%s\n", p.Claim, p.Evidence)
	for _, l := range p.Also {
		fmt.Fprintf(&b, "%s:%d — %s\n", l.Path, l.Line, l.Evidence)
	}
	for _, u := range p.Unverified {
		fmt.Fprintf(&b, "Unverified: %s\n", u)
	}
	if p.Reproduction != "" {
		fmt.Fprintf(&b, "Reproduction: %s\n", p.Reproduction)
	}
	if p.Worth != "" {
		fmt.Fprintf(&b, "Impact: %s\n", p.Worth)
	}
	if p.FixKind != "" || p.Fix != "" {
		fmt.Fprintf(&b, "Suggested fix (%s): %s\n", p.FixKind, p.Fix)
	}
	var names []string
	for _, n := range p.Finders {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	fmt.Fprintf(&b, "Independent finders: %d · %s\n", len(names), strings.Join(names, ", "))
	return b.String()
}

func (r *findingRow) answer(label string, a *disposition) {
	if a == nil {
		return
	}
	r.Detail += strings.TrimSpace(fmt.Sprintf("%s: %s %s %s", label, a.Status, a.Commit, a.Note)) + "\n"
	if a.Status == "DEFERRED" {
		r.deferred = append(r.deferred, a.Note)
	}
}

func (r *findingRow) summarize(p reviewedProblem, status, response, last string) {
	r.Status, r.Open, r.Last = status, true, last
	r.Response, r.Checked, r.partial = response, 0, ""
	r.Claim, r.Severity = p.Claim, p.Severity
	if p.Section != "" && p.Section != p.Severity {
		r.Severity += " · " + p.Section
	}
}

func reviewJournal(ctx context.Context, tx *sql.Tx, ws, run string) (journal, error) {
	var j journal
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT journal FROM reviews WHERE ws=? AND run=?`, ws, run).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return j, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &j)
	}
	return j, err
}

// Use the same source address across retries, even if the entry moved
// because completion and ruling entries weren't carried forward.
func (j journal) source(pos int) reviewOrigin {
	if pos > 0 && pos <= len(j.Entries) && j.Entries[pos-1].Origin != nil {
		return *j.Entries[pos-1].Origin
	}
	return reviewOrigin{Run: j.Run, Round: j.Round, Position: pos}
}

func (e submission) attribution() string {
	if o := e.Origin; o != nil {
		return fmt.Sprintf("R%d/%s · %s entry %d", o.Round, e.Actor, o.Run, o.Position)
	}
	return e.Actor
}

func (g reviewAttempt) dismissed(d ruling) int {
	if d.Lead != 0 || len(d.Findings) != 1 {
		return 0
	}
	n := d.Findings[0]
	if n < 1 || n > len(g.Review.VerifiedSources) {
		return 0
	}
	return g.Review.VerifiedSources[n-1]
}

func dismissalID(round, pos int) string { return fmt.Sprintf("%d:d%d", round, pos) }

// Group connected identities before replay. Two previous findings can
// merge, and one can be restated by several findings in the same round.
func (page *findingPage) collect(ctx context.Context, tx *sql.Tx, ws, phase string, h reviewHistory) error {
	if len(h.Gates) == 0 && h.LastGate != nil {
		h.Gates = append(h.Gates, *h.LastGate)
	}
	rounds := append(h.Gates, h.Incomplete...)
	slices.SortStableFunc(rounds, func(a, b reviewAttempt) int { return a.Round - b.Round })
	byID := map[string]*findingRow{}
	group := func(ids []string) *findingRow {
		var row *findingRow
		for _, id := range ids {
			other := byID[id]
			if other == nil || row == other {
				continue
			}
			if row == nil {
				row = other
				continue
			}
			for _, key := range other.ids {
				byID[key] = row
				row.ids = append(row.ids, key)
			}
		}
		if row == nil {
			row = &findingRow{WS: ws, Phase: phase, Tasks: []string{}, Suggested: []string{}}
		}
		for _, id := range ids {
			if byID[id] == nil {
				byID[id] = row
				row.ids = append(row.ids, id)
			}
		}
		return row
	}
	journals := map[string]journal{}
	rulings := map[reviewOrigin]string{}
	for _, g := range rounds {
		if g.Review == nil {
			continue
		}
		j, err := reviewJournal(ctx, tx, ws, g.Review.Run)
		if err != nil {
			return err
		}
		journals[g.Review.Run] = j
		for i, p := range g.Review.Findings {
			if len(p.Identities) == 0 {
				p.Identities = []string{occurrence(g.Round, p.Number)}
				g.Review.Findings[i] = p
			}
			if g.complete() {
				group(p.Identities)
				for _, pos := range p.Sources {
					if src := j.source(pos); src.Run != j.Run {
						rulings[src] = p.Identities[0]
					}
				}
			} else {
				// An incomplete attempt cannot establish equivalence.
				for _, id := range p.Identities {
					group([]string{id})
				}
			}
		}
		if g.complete() {
			for _, d := range g.Review.Rulings {
				pos := g.dismissed(d)
				if src := j.source(pos); src.Run != j.Run {
					rulings[src] = dismissalID(g.Round, pos)
				}
			}
		}
	}
	// Link partial observations privately, without giving them public verdict
	// identities. Never use a tentative merge to join distinct final rulings.
	partial := map[reviewOrigin]string{}
	split := map[string][]string{}
	for _, g := range h.Incomplete {
		if g.Review == nil {
			continue
		}
		j := journals[g.Review.Run]
		link := func(id string, positions []int) {
			var targets []string
			for _, pos := range positions {
				src := j.source(pos)
				target := rulings[src]
				// Replaying one submission isn't a new observation, even
				// while the retry still hasn't reached a verdict.
				if target == "" && len(positions) == 1 && src.Run != "" {
					target = partial[src]
					partial[src] = id
				}
				if target == "" {
					return
				}
				if !slices.Contains(targets, target) {
					targets = append(targets, target)
				}
			}
			if len(targets) == 1 {
				group([]string{targets[0], id})
			} else if len(targets) > 1 {
				split[id] = targets
			}
		}
		for _, p := range g.Review.Findings {
			id := occurrence(g.Round, p.Number)
			if slices.Contains(p.Identities, id) {
				link(id, p.Sources)
			}
		}
		for _, d := range g.Review.Rulings {
			if pos := g.dismissed(d); pos > 0 {
				link(dismissalID(g.Round, pos), []int{pos})
			}
		}
	}
	// Verification consumes one numbered occurrence, not every finding
	// sharing its identity. A restatement replaces it with new occurrences;
	// an omitted sibling (e.g. a merged layer) remains outstanding.
	verified := map[string]bool{}
	answers := map[string]*disposition{}
	for _, g := range rounds {
		if g.Review != nil {
			for _, v := range g.Review.Verification {
				key := occurrence(v.Round, v.Finding)
				if g.complete() && (v.Status == "RESTATED" || v.Status == "RESOLVED_OR_ANSWERED") {
					verified[key] = true
				}
				if v.Answer != nil {
					answers[key] = v.Answer
				}
			}
		}
	}
	for i, a := range h.Answers {
		answers[occurrence(a.Round, a.Finding)] = &h.Answers[i]
	}
	if len(rounds) == 0 {
		return nil
	}
	// A verdict on an earlier round isn't a verdict on the latest attempt,
	// even when that attempt yielded no searchable observations.
	latest := rounds[len(rounds)-1]
	if latest.Verdict != "PASS" && latest.Verdict != "BLOCK" {
		if page.LatestIncomplete == nil {
			page.LatestIncomplete = make(map[string]int)
		}
		page.LatestIncomplete[ws] = latest.Round
	}
	// Delivery accepts answers before the next step incorporates them in state.
	submitted, err := tx.QueryContext(ctx, `SELECT payload FROM submissions WHERE ws=? AND slot LIKE 'answer:%' ORDER BY seq`, ws)
	if err != nil {
		return err
	}
	defer submitted.Close()
	for submitted.Next() {
		var raw []byte
		var a disposition
		if err := submitted.Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		answers[occurrence(a.Round, a.Finding)] = &a
	}
	if err := submitted.Err(); err != nil {
		return err
	}
	var progress strings.Builder
	byOccurrence := map[string]*findingRow{}
	// Unlike best (one round), rank outstanding occurrences across rounds.
	openRank := map[*findingRow]int{}
	var rows []*findingRow
	add := func(row *findingRow) {
		if row.Ref == "" {
			row.Ref = ws + "@" + row.ids[0]
			rows = append(rows, row)
		}
	}
	for _, g := range rounds {
		rev := g.Review
		heading := fmt.Sprintf("Round %d · %s · %s", g.Round, g.Verdict, g.Head)
		if rev == nil {
			page.Gaps = append(page.Gaps, ws+" · "+heading+" · text only, not indexed")
			continue
		}
		complete := g.complete()
		if !complete {
			page.Gaps = append(page.Gaps, ws+" · "+heading+" · incomplete, partial evidence only · "+strings.Join(rev.Missing, ", "))
		}
		j := journals[rev.Run]
		settled, restated, afterFix, regressions := 0, 0, 0, 0
		// Multiple findings can inherit one identity after a split. Only
		// the numbered occurrences restating a FIXED answer reopened.
		reopened := map[int]bool{}
		active := map[*findingRow]bool{}
		for _, p := range rev.Findings {
			for _, id := range p.Identities {
				active[byID[id]] = true
			}
		}
		best := map[*findingRow]int{}
		for _, v := range rev.Verification {
			key := occurrence(v.Round, v.Finding)
			row := byID[key]
			if len(v.Identities) > 0 {
				row = byID[v.Identities[0]]
			}
			if row == nil {
				continue
			}
			row.Detail += fmt.Sprintf("Round %d verifies %s: %s", g.Round, key, v.Status)
			if len(v.RestatedAs) > 0 {
				row.Detail += fmt.Sprintf(" as %v", v.RestatedAs)
			}
			row.Detail += "\n"
			row.answer("Answer at review", v.Answer)
			if !complete {
				continue
			}
			if v.Status == "RESTATED" {
				restated++
			}
			// Verification addresses the previous verdict, even if an
			// incomplete attempt observed the same identity in between.
			if v.Status == "RESOLVED_OR_ANSWERED" {
				settled++
				if _, outstanding := openRank[row]; !outstanding && !active[row] {
					row.Status = "Resolved or answered"
					row.Open = false
					row.Checked = g.Round
				}
			}
			if v.Status == "RESTATED" && v.Answer != nil && v.Answer.Status == "FIXED" {
				afterFix++
				for _, number := range v.RestatedAs {
					reopened[number] = true
				}
			}
		}
		// Only a committed review selects a journal. A dismissed input is not
		// a numbered output; use its journal position, not the editor number.
		for _, d := range rev.Rulings {
			pos := g.dismissed(d)
			if pos < 1 || pos > len(j.Entries) {
				continue
			}
			e := j.Entries[pos-1]
			f := e.Finding
			if f == nil {
				continue
			}
			row := byOccurrence[occurrence(j.PriorRound, f.Previous)]
			if row == nil {
				row = group([]string{dismissalID(g.Round, pos)})
			}
			if row.lastRound == 0 {
				row.Status, row.Open = "Dismissed", false
				if !complete {
					row.Status, row.Open = "Partial observation", true
				}
				row.Severity = f.Severity
				row.Claim = f.Claim
				row.Last = heading
				if row.First == 0 {
					row.First = g.Round
				}
				add(row)
			} else if complete && !row.Open {
				row.Status = "Dismissed"
			}
			row.Detail += fmt.Sprintf("\n%s · dismissed input %d (%s): %s\n%s\n%s\n", heading, d.Findings[0], e.attribution(), d.Why, f.Claim, f.Reproduction)
			for _, l := range f.Locations {
				row.Detail += fmt.Sprintf("%s:%d — %s\n", l.Path, l.Line, l.Evidence)
			}
		}
		for _, p := range rev.Findings {
			if len(p.Regressions) > 0 {
				regressions++
			}
			key := occurrence(g.Round, p.Number)
			seen := map[*findingRow]bool{}
			for _, id := range p.Identities {
				row := byID[id]
				if seen[row] {
					continue
				}
				seen[row] = true
				add(row)
				status := "Still open"
				if complete {
					byOccurrence[key] = row
				}
				switch {
				case !complete:
					status = "Partial observation"
				case reopened[p.Number]:
					status = "Reopened"
				case len(p.Regressions) > 0:
					status = "Introduced by fix"
				case row.lastRound == 0:
					status = "Open"
				}
				last := fmt.Sprintf("Round %d #%d · %s · %s", g.Round, p.Number, g.Verdict, g.Head)
				var at time.Time
				for _, pos := range p.Sources {
					if pos > 0 && pos <= len(j.Entries) && j.Entries[pos-1].At.After(at) {
						at = j.Entries[pos-1].At
					}
				}
				if !at.IsZero() {
					last += " · " + at.UTC().Format(time.RFC3339)
				}
				// Preserve all occurrences, but summarize the highest-impact
				// active one. Partial evidence doesn't replace a verdict.
				rank := 1 + slices.Index([]string{"NIT", "CONCERN", "IMPORTANT"}, p.Severity)
				if row.First == 0 {
					row.First = g.Round
				}
				response := ""
				if a := answers[key]; a != nil {
					response = a.Status
				}
				if response == "FIXED" && status != "Reopened" {
					rank -= 4 // never collapse an active sibling behind a claimed fix
				}
				prev, seenRound := best[row]
				bestInRound := !seenRound || rank > prev
				if bestInRound {
					best[row] = rank
				}
				open, outstanding := openRank[row]
				switch {
				case complete && !verified[key] && (!outstanding || rank > open):
					openRank[row] = rank
					row.summarize(p, status, response, last)
				case bestInRound && !complete && row.lastRound != 0:
					row.partial = last
				case bestInRound && !outstanding:
					row.summarize(p, status, response, last)
				}
				row.Detail += "\n" + last + " · " + status + "\n" + p.describe()
				if targets := split[id]; len(targets) > 0 {
					row.Open = false
					row.Detail += "Reassessed separately: " + strings.Join(targets, ", ") + "\n"
				}
				// Keep each reproduction tied to its finder through a merge.
				for _, pos := range p.Sources {
					if pos < 1 || pos > len(j.Entries) {
						continue
					}
					e := j.Entries[pos-1]
					f := e.Finding
					if f == nil {
						continue
					}
					if e.Origin != nil || f.Claim != "" && f.Claim != p.Claim {
						row.Detail += e.attribution() + ": " + f.Claim + "\n"
					}
					if f.Reproduction != "" && f.Reproduction != p.Reproduction {
						row.Detail += e.attribution() + " reproduction: " + f.Reproduction + "\n"
					}
				}
				for _, ref := range p.Regressions {
					row.Detail += "Introduced by fix for " + ref + "\n"
					row.answer("Earlier fix", answers[ref])
				}
				row.answer("Builder", answers[key])
			}
		}
		if complete {
			for row := range best {
				row.lastRound = g.Round
			}
		}
		if complete && (len(rev.Verification) > 0 || regressions > 0) {
			fmt.Fprintf(&progress, "\nWorkstream round %d · %s: %d resolved or answered, %d restated (%d after FIXED), %d introduced by fixes.\n", g.Round, g.Verdict, settled, restated, afterFix, regressions)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	contextText, err := steerHistory(ctx, tx, ws)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.partial != "" {
			row.Last = row.partial + " (partial) · last verdict: " + row.Last
		}
		row.Detail = "Origins: " + strings.Join(row.ids, ", ") + "\n" + row.Detail
		row.evidence = row.Detail
		row.Detail += progress.String() + contextText
		page.Rows = append(page.Rows, row)
	}
	return nil
}

// Guidance is timeline context, never proof that a defect was caused by a
// changed requirement (or that another kick-back will help).
func steerHistory(ctx context.Context, tx *sql.Tx, ws string) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT e.at,CASE e.kind WHEN 'steer' THEN json_extract(e.body,'$.text') ELSE 'Gate decision: '||q.answer END
	FROM events e JOIN steps s ON s.event_seq=e.seq
	LEFT JOIN questions q ON e.kind='answered' AND q.ws=e.ws AND q.key=json_extract(e.body,'$.question')
	WHERE e.ws=? AND (e.kind='steer' OR q.kind='gate-cap') AND s.error='' ORDER BY e.seq`, ws)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var at string
		var text sql.NullString
		if err := rows.Scan(&at, &text); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\nWorkstream steer · %s: %s\n", at, text.String)
	}
	return b.String(), rows.Err()
}

func readFindings(ctx context.Context, tx *sql.Tx, scope string, exact bool) (findingPage, error) {
	page := findingPage{Rows: []*findingRow{}, Gaps: []string{}}
	rows, err := tx.QueryContext(ctx, `SELECT id,phase,state FROM workstreams WHERE id=?1 OR (NOT ?2 AND (?1='' OR substr(id,1,length(?1)+1)=?1||'/')) ORDER BY id`, scope, exact)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var ws, phase string
		var state []byte
		var h reviewHistory
		if err := rows.Scan(&ws, &phase, &state); err != nil {
			return page, err
		}
		if err := json.Unmarshal(state, &h); err != nil {
			return page, err
		}
		if err := page.collect(ctx, tx, ws, phase, h); err != nil {
			return page, err
		}
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	return page, page.attachTasks(ctx, tx)
}

func (s *server) findings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	scope := strings.Trim(q.Get("scope"), "/")
	ref := strings.TrimPrefix(q.Get("ref"), "/")
	if ref != "" {
		scope, _, _ = strings.Cut(ref, "@")
	}
	tx, err := s.st.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		storeError(w, err)
		return
	}
	defer tx.Rollback()
	page, err := readFindings(ctx, tx, scope, ref != "" || q.Get("exact") == "1")
	if err != nil {
		storeError(w, err)
		return
	}
	tx.Rollback()
	page.Rows = slices.DeleteFunc(page.Rows, func(row *findingRow) bool {
		if ref != "" {
			return !row.matches(ref)
		}
		if !row.Open && q.Get("all") != "1" {
			return true
		}
		haystack := strings.ToLower(row.Ref + " " + row.Status + " " + row.Detail + " " + strings.Join(row.Tasks, " "))
		for _, word := range strings.Fields(strings.ToLower(q.Get("q"))) {
			if !strings.Contains(haystack, word) {
				return true
			}
		}
		return false
	})
	writeJSON(w, 200, page)
}
func (row *findingRow) matches(ref string) bool {
	ws, id, _ := strings.Cut(ref, "@")
	return row.WS == ws && slices.Contains(row.ids, id)
}
