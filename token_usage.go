package fab

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Only these factory spawns start from fresh LLMs. In particular don't
// roll up engine sessions (which may contain descendants), chief replay,
// or unclassified handles. A gate round is local to its workstream.
func factoryRole(role, name string) (string, string) {
	switch role {
	case "builder", "report":
		return role, ""
	case "gate":
		round, job, ok := strings.Cut(name, "/")
		if n, err := strconv.Atoi(strings.TrimPrefix(round, "r")); !ok || !strings.HasPrefix(round, "r") || err != nil || n < 1 {
			round, job = "r?", name
		}
		switch {
		case strings.HasPrefix(job, "finder"):
			return "finder", round
		case job == "editor":
			return "editor", round
		default:
			return "gate", round
		}
	}
	return "", ""
}

// In stack order: uncached input, cache reads, cache writes, output.
// A null slot preserves the position of a response without counters.
type usageCall [4]int64

type usageCounts struct {
	uncached, reads, writes, output int64
	calls, missing, warm            int
	warmInput                       int64
	series                          []*usageCall
	compactions                     []int // which of series wrote a summary
}

// Decode only the fields used below, one archive at a time. Never use
// conversation.tokenUsage: it sums the messages, not additional calls.
type usageMessage struct {
	Role, Text string
	TokenUsage *TokenUsage
	Blocks     []struct{ Kind, ToolName string }
}

// The workstream's setting for an agent's role, not an observed route. An empty
// model inherits the engine default; a missing workstream is unknown.
type usageConfig struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

type usageAgent struct {
	handle, ws, role, round, created           string
	config                                     *usageConfig
	counts                                     usageCounts
	gap                                        cacheGap
	model, toolSet, tools, chars, archiveCalls int
}

type cacheGap struct {
	pairs, resets, breaks int
	low, high, sum        int64
}

// Count only adjacent assistant responses. Separate cache/context regressions
// rather than interpreting them as repeated instructions. Never filter on
// closeness to a target gap.
func (g *cacheGap) observe(prev, next *TokenUsage, compacted bool) {
	if compacted {
		g.resets++
		return
	}
	if prev == nil || next == nil || prev.CachedTokenWrites != 0 || next.CachedTokenWrites != 0 {
		g.breaks++
		return
	}
	before := prev.InputTokens + prev.CachedTokenReads
	read := next.CachedTokenReads
	if read == 0 || read < prev.CachedTokenReads || read+next.InputTokens < before {
		g.resets++
		return
	}
	delta := before - read
	if g.pairs == 0 {
		g.low, g.high = delta, delta
	}
	g.low, g.high = min(g.low, delta), max(g.high, delta)
	g.sum += delta
	g.pairs++
}

// Each reply, and each summary a compaction wrote, was one API call.
func measure(messages []usageMessage, gap *cacheGap) usageCounts {
	var c usageCounts
	var prev *TokenUsage
	replied, compacted := false, false // since the last reply
	for _, m := range messages {
		if m.Role != "ASSISTANT" && m.Role != "SUMMARY" {
			continue
		}
		u := m.TokenUsage
		if u == nil || u.InputTokens < 0 || u.CachedTokenReads < 0 || u.OutputTokens < 0 || u.CachedTokenWrites < 0 ||
			(u.InputTokens == 0 && u.CachedTokenReads == 0 && u.CachedTokenWrites == 0 && u.OutputTokens == 0) {
			u = nil // engines can return an all-zero placeholder
		}
		if m.Role == "SUMMARY" {
			c.compactions = append(c.compactions, len(c.series))
			compacted = true
		} else {
			if gap != nil && replied {
				gap.observe(prev, u, compacted)
			}
			prev, replied, compacted = u, true, false
		}
		if u == nil {
			c.missing++
			c.series = append(c.series, nil)
			continue
		}
		c.series = append(c.series, &usageCall{u.InputTokens, u.CachedTokenReads, u.CachedTokenWrites, u.OutputTokens})
		if u.CachedTokenReads > 0 {
			c.warm++
			c.warmInput += u.InputTokens
		}
		c.writes += u.CachedTokenWrites
		c.calls++
		c.uncached += u.InputTokens
		c.reads += u.CachedTokenReads
		c.output += u.OutputTokens
	}
	return c
}

type usageAudit struct {
	agents                                        []usageAgent
	omitted, archives, invalid, live, unavailable int
	archiveInput                                  int64
}

func (s *Store) archivedUsage(ctx context.Context, since, until time.Time, ws string) (usageAudit, error) {
	var audit usageAudit
	rows, err := s.db.QueryContext(ctx, `SELECT a.handle, a.ws, a.role, a.name, a.created_at, a.conversation,
		w.id IS NOT NULL, coalesce(json_extract(w.state,'$.workstream.models'),'{}') FROM agents a LEFT JOIN workstreams w ON w.id=a.ws
		WHERE a.created_at >= ? AND a.created_at < ? AND (?='' OR a.ws=?) ORDER BY a.rowid`,
		since.UTC().Format(timeFormat), until.UTC().Format(timeFormat), ws, ws)
	if err != nil {
		return audit, err
	}
	defer rows.Close()
	groups, sets := map[string]int{}, map[string]int{}
	for rows.Next() {
		var a usageAgent
		var role, name, models string
		var raw []byte
		var known bool
		if err := rows.Scan(&a.handle, &a.ws, &role, &name, &a.created, &raw, &known, &models); err != nil {
			return audit, err
		}
		var saved modelSettings
		if err := json.Unmarshal([]byte(models), &saved); err != nil {
			return audit, err
		}
		a.role, a.round = factoryRole(role, name)
		if a.role == "" {
			audit.omitted++
			continue
		}
		own := saved.Gate // finders and the editor
		switch a.role {
		case "builder":
			own = saved.Build
		case "report":
			own = saved.Report
		}
		if known {
			a.config = &usageConfig{Provider: own.Provider, Model: own.Model}
		}
		var conv struct{ Messages []usageMessage }
		switch {
		case raw == nil:
			// Keep this agent in the denominator and eligible for refresh.
		case json.Unmarshal(raw, &conv) != nil || conv.Messages == nil:
			audit.invalid++
		default:
			audit.archives++
			a.counts = measure(conv.Messages, &a.gap)
			a.archiveCalls = a.counts.calls
			audit.archiveInput += a.counts.uncached
			a.model = groupID(groups, own.Provider+"\x00"+own.Model)
			a.profile(conv.Messages, sets)
		}
		audit.agents = append(audit.agents, a)
	}
	return audit, rows.Err()
}

// The archive records system text and calls, not a tokenizer or the tool
// schemas offered at each step. Compare like histories without exporting either.
func (a *usageAgent) profile(messages []usageMessage, sets map[string]int) {
	tools := map[string]bool{}
	for _, m := range messages {
		switch m.Role {
		case "SYSTEM":
			a.chars += utf8.RuneCountInString(m.Text)
		case "ASSISTANT":
			for _, b := range m.Blocks {
				if b.Kind == "TOOL_CALL" && b.ToolName != "" {
					tools[b.ToolName] = true
				}
			}
		}
	}
	a.tools = len(tools)
	a.toolSet = groupID(sets, strings.Join(slices.Sorted(maps.Keys(tools)), "\x00"))
}

// Per-report equivalence labels only; neither names nor hashes go out.
func groupID(groups map[string]int, key string) int {
	if groups[key] == 0 {
		groups[key] = len(groups) + 1
	}
	return groups[key]
}

// No opening sessions, persisting snapshots or asking for content. Do
// this after closing the database cursor. Prefer a longer archive to a
// truncated live history; never splice two histories together.
func (audit *usageAudit) refresh(ctx context.Context, sessions Sessions) {
	h, ok := sessions.(heldSessioner)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for i := range audit.agents {
		a := &audit.agents[i]
		client, _, held := h.HeldSession(a.ws)
		if !held {
			continue
		}
		var d struct {
			Agent struct{ Messages []usageMessage }
		}
		const query = `query($h: String!) { agent(handle: $h) { ` + allMessages + ` { role tokenUsage ` + tokenUsageFields + ` } } }`
		if ctx.Err() != nil || client.queryMessages(ctx, query, map[string]any{"h": a.handle}, &d) != nil {
			audit.unavailable++
			continue
		}
		live := measure(d.Agent.Messages, nil)
		if live.calls == 0 || live.calls < a.counts.calls || live.calls == a.counts.calls && live.missing > a.counts.missing {
			audit.unavailable++
			continue
		}
		a.counts = live
		audit.live++
	}
}

type usageGroup struct {
	Uncached  int64 `json:"uncached"`
	Reads     int64 `json:"reads"`
	Writes    int64 `json:"writes"`
	Warm      int   `json:"warm"`
	WarmInput int64 `json:"warmInput"`
	Output    int64 `json:"output"`
	Calls     int   `json:"calls"`
	Missing   int   `json:"missing"`
	Agents    int   `json:"agents"`
	Covered   int   `json:"covered"`

	Compactions int `json:"compactions,omitempty"`
}

func (g *usageGroup) add(c usageCounts) {
	g.Agents++
	if c.calls > 0 {
		g.Covered++
	}
	g.Calls += c.calls
	g.Missing += c.missing
	g.Uncached += c.uncached
	g.Reads += c.reads
	g.Writes += c.writes
	g.Warm += c.warm
	g.WarmInput += c.warmInput
	g.Output += c.output
	g.Compactions += len(c.compactions)
}

type rankings map[string]usageGroup

func (r rankings) add(key string, c usageCounts) {
	g := r[key]
	g.add(c)
	r[key] = g
}

func (r rankings) write(b *strings.Builder, name string, limit int) {
	if len(r) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%s (top %d of %d; tokens / calls / agents with counters:total)\n", name, min(limit, len(r)), len(r))
	for _, metric := range []struct {
		name  string
		value func(usageGroup) int64
	}{
		{"uncached", func(g usageGroup) int64 { return g.Uncached }},
		{"reads", func(g usageGroup) int64 { return g.Reads }},
		{"output", func(g usageGroup) int64 { return g.Output }},
		{"compactions", func(g usageGroup) int64 { return int64(g.Compactions) }},
	} {
		keys := slices.Sorted(maps.Keys(r))
		slices.SortStableFunc(keys, func(x, y string) int { return cmp.Compare(metric.value(r[y]), metric.value(r[x])) })
		if metric.name == "compactions" && r[keys[0]].Compactions == 0 {
			continue
		}
		fmt.Fprintf(b, "%s:", metric.name)
		for _, k := range keys[:min(limit, len(keys))] {
			g := r[k]
			fmt.Fprintf(b, " %s %d/%d/%d:%d", k, metric.value(g), g.Calls, g.Covered, g.Agents)
		}
		b.WriteByte('\n')
	}
}

func (audit usageAudit) report(limit int, live bool) string {
	var b strings.Builder
	all, work, roles, rounds := rankings{}, rankings{}, rankings{}, rankings{}
	for _, a := range audit.agents {
		all.add("all", a.counts)
		work.add(a.ws, a.counts)
		roles.add(a.role, a.counts)
		if a.round != "" {
			rounds.add(a.ws+"/"+a.round, a.counts)
		}
	}
	g := all["all"]
	fmt.Fprintf(&b, "Uncached input %d · cached reads %d · output %d · %d measured calls", g.Uncached, g.Reads, g.Output, g.Calls)
	if g.Compactions > 0 {
		fmt.Fprintf(&b, " · %d compactions", g.Compactions)
	}
	b.WriteByte('\n')
	fmt.Fprintf(&b, "Counters on %d/%d agents; %d assistant messages without counters. Archives %d usable, %d invalid, %d absent.", g.Covered, g.Agents, g.Missing, audit.archives, audit.invalid, g.Agents-audit.archives-audit.invalid)
	if live {
		fmt.Fprintf(&b, " Held live snapshots used %d, unavailable/shorter %d.", audit.live, audit.unavailable)
	}
	fmt.Fprintf(&b, "\nOnly retained factory handles; excludes chiefs, untracked children and %d other rows. Snapshots may be partial/stale; not quota.\n", audit.omitted)
	work.write(&b, "Workstreams", limit)
	roles.write(&b, "Roles", limit)
	rounds.write(&b, "Gate rounds", limit)
	audit.writeGaps(&b, limit)
	return b.String()
}

func (audit usageAudit) writeGaps(b *strings.Builder, limit int) {
	var pairs, resets, breaks, tested, constant int
	var sum int64
	var samples []usageAgent
	for _, a := range audit.agents {
		g := a.gap
		pairs += g.pairs
		resets += g.resets
		breaks += g.breaks
		sum += g.sum
		if g.pairs > 0 {
			samples = append(samples, a)
		}
		if g.pairs >= 2 {
			tested++
			if g.low == g.high {
				constant++
			}
		}
	}
	fmt.Fprintf(b, "\nArchive only · previous (uncached + reads) − next reads: %d pairs, sum %d vs %d archived uncached (not savings). Constant within %d/%d agents with ≥2 pairs.\n", pairs, sum, audit.archiveInput, constant, tested)
	fmt.Fprintf(b, "Excluded %d possible resets/compactions (no reads, reads or context fell), %d missing counters/cache writes. Rewritten history invisible.\n", resets, breaks)
	if len(samples) == 0 {
		return
	}
	slices.SortFunc(samples, func(x, y usageAgent) int {
		return cmp.Or(cmp.Compare(y.gap.pairs, x.gap.pairs), cmp.Compare(x.handle, y.handle))
	})
	fmt.Fprintf(b, "Most pairs (%d/%d agents); local M=configured model group, S=observed tool-call set (not available schemas); system text chars, not tokens.\n", min(len(samples), limit), len(samples))
	for _, a := range samples[:min(limit, len(samples))] {
		key := a.ws
		if a.round != "" {
			key += "/" + a.round
		}
		fmt.Fprintf(b, "%s %s M%d sys=%d S%d(%d tools) %d calls %d pairs gap=%d..%d\n", key, a.role, a.model, a.chars, a.toolSet, a.tools, a.archiveCalls, a.gap.pairs, a.gap.low, a.gap.high)
	}
}

type streamUsage struct {
	Total      usageGroup   `json:"total"`
	Parts      rankings     `json:"parts"`
	Configured *usageConfig `json:"configured"`
	// Mixed: its agents here have different settings, each its own.
	Mixed bool `json:"mixed,omitempty"`
}

type agentUsage struct {
	Key     string       `json:"key"`
	WS      string       `json:"ws"`
	Created string       `json:"created"`
	Role    string       `json:"role"`
	Round   string       `json:"round"`
	Total   usageGroup   `json:"total"`
	Series  []*usageCall `json:"series"`
	// Compactions are the calls in Series, from 0, that wrote a summary.
	Compactions []int `json:"compactions,omitempty"`

	Configured *usageConfig `json:"configured"`
}

// Use stable drill-down keys without exposing handles or conversation content.
// Keep ledger order for agents first recorded together.
func (s *server) tokenUsageSummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	until := time.Now().UTC()
	var since time.Time
	switch q.Get("window") {
	case "24h":
		since = until.Add(-24 * time.Hour)
	case "7d":
		since = until.Add(-7 * 24 * time.Hour)
	case "30d":
		since = until.Add(-30 * 24 * time.Hour)
	case "all":
	default:
		httpError(w, http.StatusBadRequest, errors.New("expected window 24h, 7d, 30d or all"))
		return
	}
	audit, err := s.st.archivedUsage(r.Context(), since, until, q.Get("ws"))
	if err != nil {
		storeError(w, err)
		return
	}
	audit.refresh(r.Context(), s.r.Sessions)
	var total usageGroup
	streams := map[string]*streamUsage{}
	agents := make([]agentUsage, 0, len(audit.agents))
	slices.SortStableFunc(audit.agents, func(a, b usageAgent) int { return cmp.Compare(a.created, b.created) })
	for _, a := range audit.agents {
		key := sha256.Sum256([]byte(a.handle))
		agent := agentUsage{
			Key: fmt.Sprintf("%x", key[:12]), WS: a.ws, Created: a.created,
			Role: a.role, Round: a.round, Series: a.counts.series, Compactions: a.counts.compactions, Configured: a.config,
		}
		if agent.Series == nil {
			agent.Series = []*usageCall{}
		}
		agent.Total.add(a.counts)
		agents = append(agents, agent)
		if streams[a.ws] == nil {
			streams[a.ws] = &streamUsage{Parts: rankings{}, Configured: a.config}
		}
		stream := streams[a.ws]
		if stream.Configured != nil && *stream.Configured != *a.config {
			stream.Configured, stream.Mixed = nil, true
		}
		total.add(a.counts)
		stream.Total.add(a.counts)
		// Gate agents carry a round. Builders can span several repairs.
		stream.Parts.add(cmp.Or(a.round, a.role), a.counts)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"since": since, "until": until, "total": total, "streams": streams, "agents": agents,
		"archives": audit.archives, "invalid": audit.invalid, "omitted": audit.omitted,
		"live": audit.live, "unavailable": audit.unavailable,
	})
}

func (s *server) tokenUsage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since, e1 := time.Parse(time.RFC3339, q.Get("since"))
	until, e2 := time.Parse(time.RFC3339, q.Get("until"))
	limit := 5
	if q.Has("limit") {
		limit, _ = strconv.Atoi(q.Get("limit"))
	}
	if e1 != nil || e2 != nil || !since.Before(until) || limit < 1 || limit > 100 {
		httpError(w, http.StatusBadRequest, errors.New("expected RFC3339 since < until and limit 1–100"))
		return
	}
	audit, err := s.st.archivedUsage(r.Context(), since, until, q.Get("ws"))
	if err != nil {
		storeError(w, err)
		return
	}
	live := q.Get("live") == "1"
	if live {
		audit.refresh(r.Context(), s.r.Sessions)
	}
	header := fmt.Sprintf("Agents first recorded [%s, %s) · whole snapshots, not call times\n", since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano))
	writeJSON(w, http.StatusOK, map[string]string{"report": header + audit.report(limit, live)})
}
