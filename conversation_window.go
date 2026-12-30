package fab

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// A conversation is shown from a compaction, by default its last one. What
// came before stays stored, searchable and in replay, but isn't sent. When a
// compaction is inside a turn, that turn's opener is kept above it.
//
// Cut a full projection, never the thread: links, question cards and
// proposals depend on turns that aren't shown. These counts let a client
// turn its positions back into the whole thread's.
type omittedCounts struct {
	Turns     int `json:"turns"`     // before the first one returned
	Messages  int `json:"messages"`  // rows
	Gap       int `json:"gap"`       // of those, the rows between the opener and its compaction
	Followups int `json:"followups"` // rows with a sendState
	Committed int `json:"committed"` // rows that count toward the live base
	Related   int `json:"related"`   // links of the turns before
}

// What a client needs on screen. Without any limit, show the last start.
type threadView struct {
	omit     int // leave out at most this many committed messages
	turn     int // from its opener to its end
	message  int // a row of the whole thread
	followup int // counting from 1
	slots    []int
}

// Ignore what doesn't parse, like a target the thread doesn't have: these
// arrive with a send that has already been accepted.
func parseThreadView(q url.Values) threadView {
	number := func(name string) int {
		n, err := strconv.Atoi(q.Get(name))
		if err != nil {
			return -1
		}
		return n
	}
	v := threadView{omit: number("omit"), turn: number("turn"), message: number("message"), followup: number("followup")}
	for s := range strings.SplitSeq(q.Get("slots"), ",") {
		if n, err := strconv.Atoi(s); err == nil {
			v.slots = append(v.slots, n)
		}
	}
	return v
}

func (o omittedCounts) shows(v threadView, d *threadDetail) bool {
	opener := o.Messages - o.Gap
	switch {
	case v.omit >= 0 && o.Committed > v.omit:
		return false
	case v.turn > 0 && v.turn <= len(d.openers) && (v.turn <= o.Turns || v.turn == o.Turns+1 && o.Gap > 0):
		return false
	case v.followup > 0:
		return v.followup > o.Followups || v.followup > d.followups()
	case v.message >= 0 && v.message < len(d.Messages):
		return v.message > o.Messages || v.message == opener
	}
	return true
}

func (d *threadDetail) followups() (n int) {
	for _, m := range d.Messages {
		if m.SendState != "" {
			n++
		}
	}
	return n
}

// The latest start that shows what's asked for.
func (d *threadDetail) start(v threadView) (best omittedCounts) {
	turns, followups, committed := 0, 0, 0
	for i, m := range d.Messages {
		if turns < len(d.openers) && d.openers[turns] == i {
			turns++
		}
		if m.Role == summaryRole {
			o := omittedCounts{Turns: turns - 1, Messages: i - 1, Gap: i - 1 - d.openers[turns-1], Followups: followups, Committed: committed - 1}
			if o.shows(v, d) {
				best = o
			}
		}
		if m.SendState != "" {
			followups++
		}
		if m.SendState == "" || m.SendState == "confirmed" {
			committed++
		}
	}
	return best
}

func (d *threadDetail) window(v threadView) {
	o := d.start(v)
	if o.Messages == 0 {
		return
	}
	opener := o.Messages - o.Gap
	hidden := map[string]bool{} // drafted in the opener's turn, before the start
	for _, m := range d.Messages[opener : o.Messages+1] {
		for _, b := range m.Blocks {
			if b.Activity != nil && b.Activity.Proposal != "" {
				hidden[b.Activity.Proposal] = true
			}
		}
	}
	for _, m := range d.Messages[o.Messages+1:] {
		for _, b := range m.Blocks {
			if b.Activity != nil {
				delete(hidden, b.Activity.Proposal) // and changed since
			}
		}
	}
	// Pending ones stay, wherever they were drafted: they need a review.
	shown := []threadProposal{}
	for _, p := range d.Proposals {
		if n := len(p.Turns); n > 0 {
			last := p.Turns[n-1]
			p.Earlier = last <= o.Turns || last == o.Turns+1 && hidden[p.Version]
		}
		if !p.Earlier || p.State == "pending" || slices.Contains(v.slots, p.Slot) {
			shown = append(shown, p)
		}
	}
	d.Proposals = shown
	related := len(d.Related)
	d.Related = slices.DeleteFunc(d.Related, func(l discussionLink) bool { return l.Turn <= o.Turns })
	o.Related = related - len(d.Related)
	d.Messages = append([]AgentMessage{d.Messages[opener]}, d.Messages[o.Messages+1:]...)
	d.Omitted = o
}
