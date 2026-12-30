package fab

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The owner's conversations the morning after: a long night under Keep
// going, a failed step that recovered, some that need him, and quiet ones
// with and without proposals. Times are fixed, and a page set to
// 2025-06-04 07:40 UTC sees them as that morning.
func TestSeedSidebar(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := &Runner{Store: st}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	when := func(clock string) string { return "2025-" + clock[:5] + "T" + clock[6:] + ":00.000000000Z" }
	// at runs f as if it were then: what it stamped now moves there.
	at := func(clock string, f func()) {
		t.Helper()
		from := now()
		f()
		then := when(clock)
		for table, columns := range map[string][]string{
			"conversation_turns": {"updated_at", "started_at", "completed_at"}, "conversation_updates": {"ended"}, "conversation_actions": {"at"},
			"conversation_grants": {"on_at"}, "conversation_watches": {"created_at"}, "proposal_versions": {"at"}, "workstreams": {"created_at", "updated_at"},
			"feed": {"at"}, "steps": {"at"}, "questions": {"asked_at"}, "notes": {"created_at", "updated_at"},
		} {
			for _, column := range columns {
				_, err := st.db.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s=?1 WHERE %[2]s>=?2`, table, column), then, from)
				must(err)
			}
		}
		_, err := st.db.ExecContext(ctx, `UPDATE conversation_turns SET event=json_set(event,'$.at',?1) WHERE event!='' AND event->>'$.at'>=?2`, then, from)
		must(err)
	}

	start := func(path, title string) {
		_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: path, Title: title, Repo: "sample/tidepool", Brief: title + "."})
		must(err)
		state := fmt.Sprintf(`{"schema":1,"workstream":{"id":%q,"phase":"build","title":%q,"repo":"sample/tidepool","base":"main"},"round":{"build":1}}`, path, title)
		must(st.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: State(state), Transitions: []Transition{{From: "intake", To: "build"}}}, nil))
	}
	number := 200
	// To gate, deliver, done (merged with its pull request) or finished.
	var move func(path, to string, questions ...QuestionSpec)
	move = func(path, to string, questions ...QuestionSpec) {
		w, _, err := st.Workstream(ctx, path)
		must(err)
		phase, gate, prs := to, 1, []any{}
		switch to {
		case "deliver", "gate":
			prs = append(prs, pull(number, "OPEN", to == "gate", "owned"))
			number++
		case "done":
			prs = append(prs, pull(number, "MERGED", false, "owned"))
			number++
		case "finished":
			phase = "done"
		}
		if w.Phase == "build" && phase == "done" { // which would owe a report
			move(path, "gate")
			w.Phase = "gate"
		}
		state, _ := json.Marshal(map[string]any{
			"schema": 1, "workstream": map[string]any{"id": path, "phase": phase, "title": w.Title, "repo": w.Repo, "base": "main"},
			"round": map[string]int{"build": 1, "gate": gate}, "synced": gate, "prs": prs, "questions": questions,
			"gates": []any{map[string]any{"build": 1, "round": 1, "verdict": "PASS"}},
		})
		ev, err := st.AppendEvent(ctx, path, map[string]any{"kind": "tick"})
		must(err)
		must(st.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: state, Transitions: []Transition{{From: w.Phase, To: phase}}, Questions: questions}, nil))
	}

	end := func(id, state, reply string) {
		h, err := st.thread(ctx, id)
		must(err)
		x := h.latest()
		x.State, x.Output = state, []AgentMessage{textMessage("ASSISTANT", reply)}
		if state == "failed" {
			x.Failure = "The model provider closed the connection."
		}
		must(st.checkpoint(ctx, x))
	}
	say := func(id, text, reply string, on bool) string {
		id, err := st.acceptTurn(ctx, id, text, newTurn{KeepGoing: on}, true)
		must(err)
		end(id, "idle", reply)
		return id
	}
	// wake is a turn fab starts over these.
	wake := func(id, state, reply string, items ...wakeItem) int {
		grant, err := openGrant(ctx, st.db, id)
		must(err)
		event := fabEvent{KeepGoing: grant != 0, At: now(), Items: items}
		raw, _ := json.Marshal(event)
		input, err := st.eventText(ctx, st.db, id, event)
		must(err)
		var turn int
		must(st.db.QueryRowContext(ctx, `INSERT INTO conversation_turns(id,turn,title,model,provider,effort,updated_at,started_at,state,input,event,grant_id)
			SELECT id,turn+1,title,model,provider,effort,?1,?1,'running',?2,?3,?4 FROM conversation_turns WHERE id=?5 ORDER BY turn DESC LIMIT 1 RETURNING turn`,
			now(), input, string(raw), grant, id).Scan(&turn))
		end(id, state, reply)
		return turn
	}
	// How work ended, or came to wait for the merge, and when.
	ended := func(ws, clock string, review string, prs ...outcomePull) wakeItem {
		return wakeItem{Kind: "watch", WS: ws, Title: ws, At: when(clock), Outcome: &watchOutcome{Reached: "done", Review: review, PRs: prs}}
	}
	done := func(ws, clock string) wakeItem { return ended(ws, clock, "") }
	merged := func(ws, clock string) wakeItem {
		return ended(ws, clock, "Gate round 1: PASS.", outcomePull{URL: "https://github.com/sample/tidepool/pull/1", State: "MERGED", Owned: true})
	}
	merge := func(ws, clock string) wakeItem {
		x := ended(ws, clock, "Gate round 1: PASS.", outcomePull{URL: "https://github.com/sample/tidepool/pull/1", State: "OPEN", Owned: true})
		x.Phase, x.Label, x.Outcome.Reached = "deliver", "was waiting for your merge", "handoff"
		return x
	}
	did := func(id string, turn int, verb, target, ws, why string) {
		_, err := st.db.ExecContext(ctx, `INSERT INTO conversation_actions(grant_id,conversation,turn,at,verb,target,ws,reason)
			SELECT id,conversation,?2,?3,?4,?5,?6,?7 FROM conversation_grants WHERE conversation=?1 AND off_at IS NULL`, id, turn, now(), verb, target, ws, why)
		must(err)
	}
	propose := func(id, kind string, paths ...string) {
		for _, path := range paths {
			title := "Follow up on " + path[len("tidepool/"):]
			h, err := st.thread(ctx, id)
			must(err)
			x := h.latest()
			// Only a turn at work can propose.
			state := func(s string) {
				_, err := st.db.ExecContext(ctx, `UPDATE conversation_turns SET state=? WHERE id=? AND turn=?`, s, id, x.Number)
				must(err)
			}
			state("running")
			defer state(x.State)
			_, err = r.changeProposal(ctx, id, "propose", proposalRequest{Turn: x.Number, Note: NoteInput{ID: path, Kind: kind, Text: title + "\n\nWhat to do, and how to tell it worked.", Labels: []string{"repo:sample/tidepool"}}})
			must(err)
		}
	}
	keep := func(id string, pinned, archived bool) {
		_, err := st.organizeThread(ctx, id, &pinned, &archived)
		must(err)
	}

	// Quiet ones, oldest first.
	var id string
	at("05-08 09:12", func() {
		id = say("", "Rename the sample stations", "They have plain names now.", false)
		keep(id, false, true)
	})
	at("05-30 08:15", func() {
		id = say("", "House style for error messages", "Say what happened, then what to do about it.", false)
		keep(id, true, false)
	})
	at("05-31 10:02", func() {
		id = say("", "Everything we could learn from last season’s volunteer reports before choosing what to build for the next one", "I’ve proposed a note for each theme.", false)
	})
	ideas := []string{}
	for i := range 12 {
		ideas = append(ideas, fmt.Sprintf("tidepool/season/theme-%02d", i+1))
	}
	at("05-31 10:20", func() { propose(id, "TASK", ideas[:9]...) })
	at("06-01 16:45", func() { propose(id, "TASK", ideas[9:]...) })
	at("06-01 11:30", func() {
		id = say("", "What would a winter mode need?", "Five separate things. I’ve proposed each.", false)
	})
	at("06-01 11:31", func() {
		propose(id, "TASK", "tidepool/winter/darkness", "tidepool/winter/gloves", "tidepool/winter/ice", "tidepool/winter/battery", "tidepool/winter/hours")
	})
	at("06-02 14:05", func() {
		id = say("", "Split the station page into smaller parts", "It falls into four. Take them in any order.", false)
	})
	at("06-02 14:06", func() { propose(id, "TASK", "tidepool/station/header", "tidepool/station/tides") })
	at("06-02 14:09", func() { propose(id, "TASK", "tidepool/station/photos", "tidepool/station/history") })
	at("06-03 17:18", func() {
		id = say("", "Plan the field trial with the volunteers", "I’ve drafted the invitation as a task.", false)
	})
	at("06-03 17:20", func() { propose(id, "TASK", "tidepool/trial/invite") })

	// From before fab kept when a proposal was made.
	at("05-28 12:10", func() { id = say("", "Draw every chart from the station’s own log", "Three pieces.", false) })
	at("05-28 12:12", func() {
		propose(id, "TASK", "tidepool/charts/render-section", "tidepool/station-delivery/chart-sections", "tidepool/chart-sections/on-error")
	})
	_, err = st.db.ExecContext(ctx, `DELETE FROM proposal_versions WHERE proposal IN (SELECT seq FROM conversation_proposals WHERE conversation=?)`, id)
	must(err)

	// The long night.
	at("06-03 22:04", func() {
		id = say("", "Get the map ready for a field trial without a signal", "I’ll split it up, start what can start, and see each through. Keep going is off, so tell me when.", false)
		keep(id, true, false)
	})
	night := id
	at("06-03 22:10", func() {
		tx, err := st.db.BeginTx(ctx, nil)
		must(err)
		_, err = grantTo(ctx, tx, night)
		must(err)
		must(tx.Commit())
	})
	jobs := []struct{ path, title, from, to, state string }{
		{"tidepool/offline/survey", "Survey what needs a signal", "22:12", "22:41", "finished"},
		{"tidepool/offline/tiles", "Keep map tiles on the phone", "22:44", "00:31", "done"},
		{"tidepool/offline/storage", "Limit how much the map keeps", "22:46", "01:12", "done"},
		{"tidepool/offline/sync", "Send sightings once there is a signal", "00:34", "02:45", "done"},
		{"tidepool/charts/zoom", "Zoom the tide chart", "01:15", "03:20", "done"},
		{"tidepool/offline/battery", "Use less battery on the shore", "02:48", "04:50", "deliver"},
		{"tidepool/offline/onboarding", "Offer the download before a trip", "02:50", "05:35", "deliver"},
		{"tidepool/offline/trial", "Build for the field trial", "05:37", "06:48", "gate"},
		{"tidepool/offline/recorder", "Record a trip to replay it", "05:40", "", ""},
		{"tidepool/charts/labels", "Tidy the chart labels", "06:50", "07:29", "finished"},
	}
	day := func(clock string) string {
		if clock > "12:00" {
			return "06-03 " + clock
		}
		return "06-04 " + clock
	}
	// Nineteen turns over them, and what the chief decided in each.
	turns := []struct {
		at, reply string
		items     []wakeItem
	}{
		{"22:11", "I’m starting with what needs a signal today.", []wakeItem{{Kind: "on"}}},
		{"22:41", "Four things need a signal today: tiles, storage, sending sightings and the first download.", []wakeItem{done(jobs[0].path, day(jobs[0].to))}},
		{"22:58", "Tiles and storage can go side by side.", []wakeItem{{Kind: "note", WS: jobs[1].path, Title: jobs[1].title, ID: "tidepool/offline/tiles/size", Text: "How far should it zoom?"}}},
		{"00:02", "The review of tiles asked for one more test.", []wakeItem{{Kind: "question", WS: jobs[1].path, Title: jobs[1].title, ID: "Q-1", Ask: "gate-cap", Text: "Keep fixing?"}}},
		{"00:31", "Tiles are merged. Sending sightings comes next.", []wakeItem{merged(jobs[1].path, day(jobs[1].to))}},
		{"01:12", "Storage is merged. The chart’s zoom had the same bug, so I started that too.", []wakeItem{merged(jobs[2].path, day(jobs[2].to))}},
		{"01:50", "The build machine was busy. The step has since run.", []wakeItem{{Kind: "error", WS: jobs[3].path, Title: jobs[3].title, Text: "GitHub timed out"}}},
		{"02:20", "Sending sightings passed its review.", []wakeItem{merge(jobs[3].path, day("02:20"))}},
		{"02:45", "Sightings are sent once there is a signal. Battery and the first download are left.", []wakeItem{merged(jobs[3].path, day(jobs[3].to))}},
		{"03:41", "The chart zooms smoothly again.", []wakeItem{merged(jobs[4].path, day(jobs[4].to))}},
		{"04:10", "Battery needs a real phone to measure. I asked for a recorded trip instead.", []wakeItem{{Kind: "note", WS: jobs[5].path, Title: jobs[5].title, ID: "tidepool/offline/battery/phone", Text: "Which phone?"}}},
		{"04:50", "The battery change is ready for you to merge.", []wakeItem{merge(jobs[5].path, day(jobs[5].to))}},
		{"05:12", "Nothing has changed.", []wakeItem{merge(jobs[5].path, day(jobs[5].to))}},
		{"05:35", "The first download is ready for you to merge.", []wakeItem{merge(jobs[6].path, day(jobs[6].to))}},
		{"05:41", "The trial build and the trip recorder are under way.", []wakeItem{merge(jobs[6].path, day(jobs[6].to))}},
		{"06:20", "The recorder can replay a morning’s walk.", []wakeItem{{Kind: "note", WS: jobs[8].path, Title: jobs[8].title, ID: "tidepool/offline/recorder/length", Text: "How long a trip?"}}},
		{"06:48", "The trial build is in review.", []wakeItem{{Kind: "note", WS: jobs[7].path, Title: jobs[7].title, ID: "tidepool/offline/trial/name", Text: "What should it be called?"}}},
		{"07:05", "I drafted two follow-ups for you to decide.", []wakeItem{merge(jobs[6].path, day(jobs[6].to))}},
		{"07:31", "The label cleanup is done, and with it everything but the trial build. The map now works without a signal: tiles, storage and sending sightings are merged.\n\n**Next:** merge the battery and download changes, then try the trial build on a phone.\n\n- Two proposals are waiting too.", []wakeItem{done(jobs[9].path, day(jobs[9].to))}},
	}
	type step struct {
		at string
		f  func()
	}
	steps := []step{}
	for i, job := range jobs {
		steps = append(steps, step{day(job.from), func() {
			start(job.path, job.title)
			// In the turn it follows from.
			turn := 1
			for _, x := range turns {
				if day(x.at) <= day(job.from) {
					turn++
				}
			}
			did(night, turn, "startWorkstream", job.path, job.path, "It is next.")
			for n := range 2 {
				did(night, turn, "writeNote", fmt.Sprintf("%s/plan-%d", job.path, n+1), "", "To keep the reason.")
			}
			if i > 3 { // with ten below, 46 in all
				did(night, turn, "steer", job.path, job.path, "One more case.")
			}
		}})
		if job.to != "" {
			steps = append(steps, step{day(job.to), func() { move(job.path, job.state) }})
		}
	}
	for i, x := range turns {
		steps = append(steps, step{day(x.at), func() {
			turn := wake(night, "idle", x.reply, x.items...)
			if verb := map[int]string{2: "answerNote", 3: "answerQuestion", 6: "steer", 5: "notify", 8: "notify", 10: "answerNote", 14: "notify", 15: "answerNote", 16: "answerNote", 17: "answerNote"}[i]; verb != "" {
				did(night, turn, verb, x.items[0].WS, x.items[0].WS, "It was holding things up.")
			}
		}})
	}
	steps = append(steps,
		step{day("05:36"), func() { propose(night, "TASK", "tidepool/field-trial") }},
		step{day("07:32"), func() { propose(night, "DECISION", "tidepool/offline/limits") }})
	slices.SortStableFunc(steps, func(a, b step) int { return strings.Compare(a.at, b.at) })
	for _, s := range steps {
		at(s.at, s.f)
	}

	// One pull request: a failed step that recovered, the same wait twice,
	// then merged.
	at("06-03 19:40", func() {
		id = say("", "Send tide alerts before the harbour closes", "I’ll watch it.", false)
		start("tidepool/alerts", "Send tide alerts earlier")
	})
	at("06-03 23:10", func() {
		wake(id, "idle", "A step failed and is being tried again.", wakeItem{Kind: "error", WS: "tidepool/alerts", Title: "Alerts", Text: "GitHub timed out"})
	})
	at("06-04 00:40", func() {
		wake(id, "idle", "It passed review and waits for your merge.", merge("tidepool/alerts", "06-04 00:40"))
	})
	at("06-04 01:55", func() { wake(id, "idle", "Nothing has changed.", merge("tidepool/alerts", "06-04 00:40")) })
	at("06-04 05:05", func() {
		move("tidepool/alerts", "done")
		wake(id, "idle", "It merged. Alerts now arrive an hour before the harbour closes.", merged("tidepool/alerts", "06-04 05:05"))
	})
	// One pull request, between proposals.
	const harbour = "tidepool/observations/harbour"
	at("06-03 10:50", func() {
		id = say("", "Wake up the harbour sensors", "I’ll watch the harbour and note what else I find.", false)
		start(harbour, "Wake up the harbour sensors")
	})
	at("06-03 11:08", func() { propose(id, "TASK", "tidepool/observations/legend-review") })
	at("06-03 14:54", func() { propose(id, "TASK", "tidepool/stations/bounded-resampling") })
	at("06-03 15:08", func() {
		wake(id, "idle", "It has used up its repairs. I gave it one more round.", wakeItem{Kind: "question", WS: harbour, Title: "Harbour", ID: harbour + ":Q-1", Ask: "gate-cap", Text: "Keep fixing?"})
	})
	at("06-03 15:39", func() { wake(id, "idle", "It passed review and waits for your merge.", merge(harbour, "06-03 15:39")) })
	at("06-03 15:41", func() {
		move(harbour, "done")
		wake(id, "idle", "It merged.", merged(harbour, "06-03 15:41"))
	})
	at("06-03 15:42", func() { propose(id, "TASK", "tidepool/observations/harbour-spacing") })
	// Names that are long, or alike but for their folders, and a turn that was
	// told of two of them.
	const drift, gaps = "tidepool/stations/calibration/drift", "tidepool/observations/interpolate-gaps-between-readings"
	at("06-03 12:20", func() {
		id = say("", "Calibrate what the sensors report", "I’ll take the stations and the buoys side by side.", false)
		start(drift, "Station drift")
		start("tidepool/buoys/calibration/drift", "Buoy drift")
		start(gaps, "Fill the gaps")
	})
	at("06-03 20:14", func() {
		move(drift, "done")
		move("tidepool/buoys/calibration/drift", "deliver")
		wake(id, "idle", "Both came through.", merged(drift, "06-03 19:50"), merge("tidepool/buoys/calibration/drift", "06-03 20:14"))
	})
	at("06-03 20:40", func() {
		wake(id, "idle", "The gaps change was closed on GitHub.", wakeItem{Kind: "question", WS: gaps, Title: "Gaps", ID: gaps + ":Q-1", Ask: "pr-closed", Text: "It was closed. Go on without it?"})
	})
	// Needs an answer: what it was told before is no advice any more.
	at("06-03 18:22", func() {
		id = say("", "Why do the sync tests fail on Fridays?", "The clock moves in one of them. I’ll have it fixed.", true)
		start("tidepool/sync/clock", "Fix the clock in the sync tests")
		did(id, 1, "startWorkstream", "tidepool/sync/clock", "tidepool/sync/clock", "He wants it fixed.")
		start("tidepool/sync/retries", "Retry a failed sync")
	})
	at("06-03 21:30", func() { wake(id, "idle", "It is ready to merge.", merge("tidepool/sync/clock", "06-03 21:30")) })
	at("06-03 23:45", func() {
		move("tidepool/sync/retries", "done")
		wake(id, "idle", "The retries merged.", merged("tidepool/sync/retries", "06-03 23:45"))
	})
	at("06-04 06:12", func() {
		q := QuestionSpec{ID: "Q-1", Kind: "changed", Text: "Someone else pushed to the pull request. Review their change, or put it back?", Options: []string{"Review it", "Put it back"}, Recommended: "Review it"}
		move("tidepool/sync/clock", "gate", q)
		wake(id, "idle", "Someone else changed the pull request. Only you can say whether that was meant.", wakeItem{Kind: "question", WS: "tidepool/sync/clock", Title: "Sync tests", ID: "tidepool/sync/clock:Q-1", Ask: "changed", Text: q.Text, Options: q.Options})
	})
	// Failed, after some progress.
	at("06-03 16:00", func() {
		id = say("", "Move the old station list out of the app", "I’ll move it in two steps.", true)
		start("tidepool/stations/export", "Export the station list")
	})
	at("06-04 02:30", func() {
		move("tidepool/stations/export", "deliver")
		wake(id, "idle", "The export is ready for you to merge.", merge("tidepool/stations/export", "06-04 02:30"))
	})
	at("06-04 03:15", func() {
		wake(id, "failed", "Looking at the second step.", merge("tidepool/stations/export", "06-04 02:30"))
	})
	at("06-03 15:00", func() {
		id = say("", "Check the spelling of the beach names", "I’ll look.", false)
		start("tidepool/names", "Check the beach names")
	})
	at("06-04 01:20", func() {
		move("tidepool/names", "finished")
		wake(id, "interrupted", "Reading the list.", done("tidepool/names", "06-04 01:20"))
	})
	// One has asked since before the other's news.
	at("06-03 14:10", func() {
		id = say("", "Make the station search forgiving", "I’ll start with accents.", true)
		start("tidepool/search/accents", "Ignore accents")
		start("tidepool/search/typos", "Allow a typo")
		for _, ws := range []string{"tidepool/search/accents", "tidepool/search/typos"} {
			did(id, 1, "startWorkstream", ws, ws, "He wants both.")
		}
	})
	at("06-03 16:30", func() {
		move("tidepool/search/typos", "gate", QuestionSpec{ID: "Q-1", Kind: "failed", Text: "The build failed twice on the same test. Try again?", Options: []string{"Try again", "Stop"}, Recommended: "Try again"})
	})
	at("06-04 04:22", func() {
		move("tidepool/search/accents", "done")
		wake(id, "idle", "Search ignores accents now.\n\nNext: try it with a few station names.", merged("tidepool/search/accents", "06-04 04:22"))
	})
	at("06-03 13:00", func() {
		id = say("", "Tidy the settings page", "I’ll watch it.", false)
		start("tidepool/settings", "Tidy the settings page")
	})
	at("06-04 00:15", func() {
		move("tidepool/settings", "deliver")
		wake(id, "idle", "- one\n- two", merge("tidepool/settings", "06-04 00:15"))
	})
	// News in the archive.
	at("06-02 09:00", func() {
		id = say("", "Retire the old photo upload", "I’ll watch it.", false)
		start("tidepool/photos", "Retire the old upload")
		keep(id, false, true)
	})
	at("06-04 02:05", func() {
		move("tidepool/photos", "done")
		wake(id, "idle", "The old upload is gone.", merged("tidepool/photos", "06-04 02:05"))
	})
}
