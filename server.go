package fab

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The web UI is built into web/dist (`dagger call fab-dev web-assets
// export --path web/dist`), never committed; without it, fab serves a page
// saying how to build it.
//
//go:embed all:web/dist
var webFS embed.FS

// webDist is the built UI: index.html, the page every route serves, and
// the assets under /static/.
var webDist = func() fs.FS {
	sub, err := fs.Sub(webFS, "web/dist")
	if err != nil {
		panic(err)
	}
	return sub
}()

// webUnbuilt is served for the UI's pages when web/dist has no index.html.
const webUnbuilt = `<!doctype html>
<meta charset="utf-8"><title>fab</title>
<body style="font:15px/1.5 system-ui,sans-serif;max-width:40em;margin:4em auto;padding:0 1em">
<h1>fab's web UI isn't built</h1>
<p>This fab was built without its web assets. From a checkout of vito/fab:</p>
<pre>dagger call fab-dev web-assets export --path web/dist
go build -o ~/bin/fab ./cmd/fab</pre>
<p>The API is up meanwhile, at <a href="/v1/workstreams">/v1</a>.</p>`

// webCursor is where index.html takes the feed's cursor.
const webCursor = `<meta name="fab-cursor" content="">`

// Handler serves fab's public /v1 API, its reports at /r/, and the web UI,
// a static client of the same API. Without a runner the UI, session index,
// model catalogue and read-only conversation endpoints are available.
func Handler(st *Store, r *Runner) http.Handler {
	s := &server{st: st, r: r}
	if r != nil && r.Broker == nil {
		r.Broker = &Broker{}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sessions", s.sessions)
	mux.HandleFunc("GET /v1/models", s.models)

	mux.HandleFunc("GET /v1/workstreams", s.needRunner(s.listWorkstreams))
	mux.HandleFunc("POST /v1/workstreams", s.needRunner(s.createWorkstream))
	mux.HandleFunc("GET /v1/workstreams/{ws}", s.needRunner(s.getWorkstream))
	mux.HandleFunc("GET /v1/workstreams/{ws}/events", s.needRunner(s.workstreamEvents))
	mux.HandleFunc("POST /v1/workstreams/{ws}/delivery/{op}", s.callback(s.submitDelivery))
	mux.HandleFunc("POST /v1/workstreams/{ws}/reviews", s.callback(s.startReview))
	mux.HandleFunc("POST /v1/workstreams/{ws}/reviews/{run}", s.callback(s.recordReview))
	mux.HandleFunc("GET /v1/workstreams/{ws}/reviews", s.needRunner(s.reviews))
	mux.HandleFunc("GET /v1/settings", s.getSettings)
	mux.HandleFunc("POST /v1/settings/models", s.setDefaultModels)
	mux.HandleFunc("DELETE /v1/settings/automatic-opening", s.needRunner(s.askAgain))
	mux.HandleFunc("GET /v1/settings/github", s.needRunner(s.getGitHub))
	mux.HandleFunc("POST /v1/settings/tangled", s.needRunner(s.connectTangled))
	mux.HandleFunc("DELETE /v1/settings/tangled", s.needRunner(s.removeTangled))
	mux.HandleFunc("POST /v1/workstreams/{ws}/model", s.needRunner(s.changeModels))
	mux.HandleFunc("POST /v1/workstreams/{ws}/stages", s.needRunner(s.changeStages))
	mux.HandleFunc("POST /v1/workstreams/{ws}/steer", s.needRunner(s.steer))
	// A distinct path so a chief calling an older server cannot silently
	// send just the text (the original endpoint ignores extra JSON fields).
	mux.HandleFunc("POST /v1/workstreams/{ws}/steer/images", s.needRunner(s.steer))
	mux.HandleFunc("POST /v1/notifications", s.needRunner(s.notify))
	mux.HandleFunc("POST /v1/notifications/{id}/withdraw", s.needRunner(s.withdrawNotification))
	mux.HandleFunc("POST /v1/workstreams/{ws}/tick", s.needRunner(s.tick))
	mux.HandleFunc("POST /v1/workstreams/{ws}/adopt", s.needRunner(s.adopt))
	mux.HandleFunc("GET /v1/workstreams/{ws}/abandon", s.needRunner(s.abandon))
	mux.HandleFunc("POST /v1/workstreams/{ws}/abandon", s.needRunner(s.abandon))
	mux.HandleFunc("GET /v1/workstreams/{ws}/upgrade", s.needRunner(s.previewUpgrade))
	mux.HandleFunc("POST /v1/workstreams/{ws}/upgrade", s.needRunner(s.upgrade))
	mux.HandleFunc("GET /v1/workstreams/{ws}/preflight", s.needRunner(s.preflight))
	mux.HandleFunc("GET /v1/workstreams/{ws}/provenance", s.needRunner(s.provenance))
	mux.HandleFunc("GET /v1/workstreams/{ws}/neighbors", s.needRunner(s.neighbors))
	mux.HandleFunc("GET /v1/workstreams/{ws}/diff", s.needRunner(s.getDraftDiff))
	mux.HandleFunc("GET /v1/workstreams/{ws}/diffstat", s.needRunner(s.getDiffstat))
	mux.HandleFunc("POST /v1/workstreams/{ws}/attachments", s.callback(s.putAttachment))
	mux.HandleFunc("GET /v1/workstreams/{ws}/attachments", s.needRunner(s.getAttachment))
	mux.HandleFunc("GET /v1/questions", s.needRunner(s.listQuestions))
	mux.HandleFunc("POST /v1/questions/{id}/answer", s.needRunner(s.answer))
	mux.HandleFunc("POST /v1/questions/{id}/open", s.needRunner(s.openPull))
	mux.HandleFunc("GET /v1/prompts", s.needRunner(s.listPrompts))
	mux.HandleFunc("POST /v1/prompts/{ws}/{id}", s.needRunner(s.answerPrompt))
	mux.HandleFunc("GET /v1/prompt-queues", s.needRunner(s.promptQueues))
	mux.HandleFunc("POST /v1/prompts/{ws}/{id}/rule", s.needRunner(s.alwaysAllow))
	mux.HandleFunc("GET /v1/prompt-rules", s.needRunner(s.promptRules))
	mux.HandleFunc("GET /v1/prompt-grants", s.needRunner(s.promptGrants))
	mux.HandleFunc("POST /v1/prompt-grants/forget", s.needRunner(s.forgetGrant))
	mux.HandleFunc("GET /v1/token-usage", s.needRunner(s.tokenUsage))
	mux.HandleFunc("GET /v1/token-usage/summary", s.needRunner(s.tokenUsageSummary))
	mux.HandleFunc("GET /v1/agents", s.needRunner(s.listAgents))
	mux.HandleFunc("GET /v1/agents/{handle}", s.needRunner(s.getAgent))
	mux.HandleFunc("POST /v1/agents/{handle}/send", s.needRunner(s.send))
	mux.HandleFunc("POST /v1/agents/{handle}/pause", s.needRunner(s.agentVerb((*Runner).PauseAgent)))
	mux.HandleFunc("POST /v1/agents/{handle}/resume", s.needRunner(s.agentVerb((*Runner).ResumeAgent)))
	mux.HandleFunc("POST /v1/agents/{handle}/stop", s.needRunner(s.agentVerb((*Runner).StopAgent)))
	mux.HandleFunc("GET /v1/events", s.needRunner(s.events))
	mux.HandleFunc("GET /v1/activity", s.activity)
	mux.HandleFunc("GET /r/{rest...}", s.needRunner(s.report))

	// Note and workstream ids are paths ("fab/notes/dogfood"): in the API,
	// one is always a single segment, its slashes escaped (%2F), so a route
	// like /v1/workstreams/{ws}/steer stays unambiguous.
	mux.HandleFunc("GET /v1/images/{id}", s.privateImage)
	mux.HandleFunc("GET /v1/conversations", s.conversations)
	mux.HandleFunc("GET /v1/conversations/search", s.searchConversations)
	mux.HandleFunc("GET /v1/conversations/excerpt", s.conversationExcerpt)
	mux.HandleFunc("GET /v1/conversations/{id}", s.conversation)
	mux.HandleFunc("GET /v1/conversations/{id}/turns/{turn}/seed", s.callback(s.turnSeed))
	mux.HandleFunc("GET /v1/conversations/{id}/related", s.conversationRelated)
	mux.HandleFunc("GET /v1/conversations/{id}/live", s.needRunner(s.liveReply))
	mux.HandleFunc("GET /v1/conversations/{id}/prompts", s.needRunner(s.conversationPrompts))
	mux.HandleFunc("POST /v1/conversations", s.needRunner(s.sendConversation))
	mux.HandleFunc("POST /v1/conversations/{id}/messages", s.needRunner(s.sendConversation))
	mux.HandleFunc("POST /v1/conversations/{id}/rename", s.needRunner(s.renameConversation))
	mux.HandleFunc("POST /v1/conversations/{id}/organize", s.needRunner(s.organizeConversation))
	mux.HandleFunc("POST /v1/conversations/{id}/updates/dismiss", s.needRunner(s.changeDismissal))
	mux.HandleFunc("POST /v1/conversations/{id}/updates/undo", s.needRunner(s.changeDismissal))
	mux.HandleFunc("POST /v1/conversations/{id}/model", s.needRunner(s.chooseConversationModel))
	mux.HandleFunc("GET /v1/conversations/{id}/proposals", s.needRunner(s.listProposals))
	mux.HandleFunc("POST /v1/conversations/{id}/proposals", s.needRunner(s.propose))
	mux.HandleFunc("GET /v1/conversations/{id}/proposals/{slot}/versions", s.needRunner(s.listDraftVersions))
	mux.HandleFunc("POST /v1/conversations/{id}/proposals/seen", s.needRunner(s.seenDraft))
	mux.HandleFunc("POST /v1/conversations/{id}/proposals/{action}", s.needRunner(s.reviewProposal))
	mux.HandleFunc("GET /v1/conversations/{id}/steers", s.needRunner(s.listSteers))
	mux.HandleFunc("POST /v1/conversations/{id}/steers", s.needRunner(s.proposeSteer))
	mux.HandleFunc("POST /v1/conversations/{id}/steers/{action}", s.needRunner(s.reviewSteer))
	mux.HandleFunc("GET /v1/conversations/{id}/watches", s.needRunner(s.listWatches))
	mux.HandleFunc("POST /v1/conversations/{id}/watches", s.needRunner(s.addWatch))
	mux.HandleFunc("POST /v1/conversations/{id}/watches/{watch}/cancel", s.needRunner(s.cancelWatch))
	mux.HandleFunc("POST /v1/conversations/{id}/unwatch", s.needRunner(s.unwatch))
	mux.HandleFunc("POST /v1/conversations/{id}/keep-going", s.needRunner(s.keepGoing))
	mux.HandleFunc("POST /v1/conversations/{id}/pause", s.needRunner(s.controlConversation))
	mux.HandleFunc("POST /v1/conversations/{id}/resume", s.needRunner(s.controlConversation))
	mux.HandleFunc("POST /v1/conversations/{id}/retry", s.needRunner(s.retryConversation))
	mux.HandleFunc("POST /v1/notes", s.callback(s.putNote))
	// A distinct route so old servers can't silently ignore the retry key.
	mux.HandleFunc("POST /v1/notes/{nonce}", s.callback(s.putNote))
	mux.HandleFunc("POST /v1/note-uploads/{nonce}", s.callback(s.uploadNote))
	mux.HandleFunc("GET /v1/note-files/{citation}/{index}", s.noteFile)
	mux.HandleFunc("GET /v1/notes", s.needRunner(s.listNotes))
	mux.HandleFunc("GET /v1/notes/{id}", s.needRunner(s.getNote))
	mux.HandleFunc("POST /v1/notes/{id}/answer", s.needRunner(s.answerNote))
	mux.HandleFunc("GET /v1/brief", s.needRunner(s.brief))
	mux.HandleFunc("GET /v1/needs", s.needRunner(s.needs))
	mux.HandleFunc("GET /v1/ready", s.needRunner(s.ready))
	mux.HandleFunc("GET /v1/findings", s.needRunner(s.findings))
	mux.HandleFunc("POST /v1/findings", s.needRunner(s.followUp))
	mux.HandleFunc("GET /v1/scopes", s.needRunner(s.scopes))
	mux.HandleFunc("POST /v1/scopes/{path}/move", s.needRunner(s.moveScope))

	// Deleting what should never have existed: the owner's only, never
	// an agent's (the notes module and the factory have no way to).
	// ?preview=1 lists what would go, with a token; the deletion sends it
	// back. A path in /v1/scopes/{path} is escaped like an id.
	mux.HandleFunc("DELETE /v1/notes/{id}", s.needRunner(s.deleter(deleteKindNote, "id")))
	mux.HandleFunc("DELETE /v1/workstreams/{ws}", s.needRunner(s.deleter(deleteKindWorkstream, "ws")))
	mux.HandleFunc("DELETE /v1/scopes/{path}", s.needRunner(s.deleter(deleteKindScope, "path")))

	if r != nil && r.Demo != nil {
		mux.HandleFunc("POST /v1/demo", s.demo)
	}

	webHandlers(mux, webDist, st.LastFeedSeq)
	return compress(sameOrigin(mux))
}

// webHandlers serves the UI from web: one Elm application, so every page
// is index.html, which routes in the browser; its assets are /static/, and so
// is the page in Dang (web/dang). Elm's says how far the feed had got before it
// read anything, so that its stream can tell what it missed until it was
// listening (see events).
func webHandlers(mux *http.ServeMux, web fs.FS, cursor func(context.Context) (int64, error)) {
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		b, err := fs.ReadFile(web, "index.html")
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, webUnbuilt)
			return
		}
		if n, err := cursor(r.Context()); err == nil {
			b = bytes.Replace(b, []byte(webCursor), fmt.Appendf(nil, `<meta name="fab-cursor" content="%d">`, n), 1)
		}
		w.Write(b)
	}
	mux.HandleFunc("GET /{$}", page)
	// A workstream's page is at its path: /ws/fab/notes/dogfood.
	mux.HandleFunc("GET /ws/{ws...}", page)
	mux.HandleFunc("GET /conversations", page)
	mux.HandleFunc("GET /conversations/{id}", page)
	mux.HandleFunc("GET /notes", page)
	mux.HandleFunc("GET /scopes", page)
	mux.HandleFunc("GET /findings", page)
	mux.HandleFunc("GET /sessions", page)
	mux.HandleFunc("GET /usage", page)
	mux.HandleFunc("GET /settings", page)
	mux.HandleFunc("GET /memory", page)
	mux.HandleFunc("GET /how-it-works", page)
	static := http.StripPrefix("/static/", http.FileServerFS(web))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The assets keep their names across builds: revalidate them.
		w.Header().Set("Cache-Control", "no-cache")
		// By content, as embedded files have no modification time. Weak,
		// since the same tag covers the gzipped and the plain bytes.
		if b, err := fs.ReadFile(web, strings.TrimPrefix(r.URL.Path, "/static/")); err == nil {
			w.Header().Set("ETag", fmt.Sprintf(`W/"%x"`, sha256.Sum256(b)))
		}
		static.ServeHTTP(w, r)
	}))
}

// AllowHosts refuses every request, reads included, whose Host is not one
// of fab's own names: localhost, any IP literal, and hosts. It is the guard
// against DNS rebinding, where a page on attacker.example re-resolves its
// own name to 127.0.0.1 and then reads or writes fab's API as same-origin
// (its Origin and Host are both attacker.example, so sameOrigin passes).
// IP literals are safe to allow: rebinding needs a DNS name, and a page at
// http://1.2.3.4 talks to 1.2.3.4. Name fab's other hostnames (a tailnet
// name, say) with `fab serve --host`.
func AllowHosts(h http.Handler, hosts []string) http.Handler {
	allowed := map[string]bool{"localhost": true}
	for _, name := range hosts {
		allowed[strings.ToLower(strings.Trim(name, "[]"))] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		host = strings.ToLower(strings.Trim(host, "[]"))
		if net.ParseIP(host) == nil && !allowed[host] {
			httpError(w, http.StatusForbidden, fmt.Errorf("host %q is not one of fab's names (fab serve --host %s allows it)", host, host))
			return
		}
		h.ServeHTTP(w, r)
	})
}

// sameOrigin refuses writes another web page could make: the API listens
// unauthenticated on localhost (or the tailnet), so a page the owner visits
// must not be able to steer builders or answer questions. Writes must be
// JSON or a binary note upload, neither sendable without a CORS preflight fab
// never grants, and come from fab's own origin if they name one.
func sameOrigin(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			ct := r.Header.Get("Content-Type")
			upload := ct == "application/octet-stream" && r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/note-uploads/")
			if !upload && !strings.HasPrefix(ct, "application/json") {
				httpError(w, http.StatusUnsupportedMediaType, errors.New("writes must be Content-Type: application/json"))
				return
			}
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || u.Host != r.Host {
					httpError(w, http.StatusForbidden, fmt.Errorf("cross-origin write from %s refused", o))
					return
				}
			}
		}
		h.ServeHTTP(w, r)
	})
}

type server struct {
	st *Store
	r  *Runner

	diffstats diffstatReads
}

// During step grace, serve reads and callbacks but don't take new work.
func (s *server) needRunner(h http.HandlerFunc) http.HandlerFunc {
	return s.callback(func(w http.ResponseWriter, r *http.Request) {
		// Preflight is a GET but can open a new session.
		read := (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Pattern != "GET /v1/workstreams/{ws}/preflight"
		if !read && s.r.ctx != nil && s.r.ctx.Err() != nil {
			httpError(w, http.StatusServiceUnavailable, errors.New("the runner is shutting down"))
			return
		}
		h(w, r)
	})
}

func (s *server) callback(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.r == nil {
			httpError(w, http.StatusServiceUnavailable, errors.New("the runner is not running"))
			return
		}
		ctx, err := actorContext(r)
		if err != nil {
			httpError(w, http.StatusBadRequest, err)
			return
		}
		h(w, r.WithContext(ctx))
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// storeError maps ledger errors to statuses.
func storeError(w http.ResponseWriter, err error) {
	var refused errNotAllowed
	var reopens errReopens
	switch {
	case errors.As(err, &refused):
		httpError(w, http.StatusForbidden, err)
	case errors.As(err, &reopens):
		httpError(w, http.StatusConflict, err)
	case errors.Is(err, ErrNotFound):
		httpError(w, http.StatusNotFound, err)
	case errors.Is(err, errExactChoice):
		httpError(w, http.StatusBadRequest, err)
	case errors.Is(err, ErrAnswered), errors.Is(err, errQuestionChanged), errors.Is(err, errAbandoned), errors.Is(err, errPreviewAbandon):
		httpError(w, http.StatusConflict, err)
	default:
		log.Printf("api: %v", err)
		httpError(w, http.StatusInternalServerError, err)
	}
}

func readBody(w http.ResponseWriter, r *http.Request, dest any) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err == nil {
		err = json.Unmarshal(body, dest)
	}
	if err != nil {
		httpError(w, http.StatusBadRequest, fmt.Errorf("body: %w", err))
		return false
	}
	return true
}

func (s *server) sessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.st.List(r.Context(), Query{
		State: r.URL.Query().Get("state"),
		Q:     r.URL.Query().Get("q"),
	})
	if err != nil {
		storeError(w, err)
		return
	}
	out := struct {
		Sessions []Session `json:"sessions"`
		// Cloud is where links to traces go, if fab knows an org.
		Cloud *CloudLinks `json:"cloud"`
		// WSSessions are the workstreams' sessions, oldest first: which
		// trace is which workstream's (housekeeping ones are fab's).
		WSSessions []WSSession `json:"wsSessions"`
		// FabTrace is fab serve's own trace.
		FabTrace string `json:"fabTrace,omitempty"`
	}{Sessions: sessions, WSSessions: []WSSession{}}
	if s.r != nil {
		out.Cloud, out.FabTrace = s.r.cloudLinks(), s.r.ControlTrace
		if ws, err := s.st.WSSessions(r.Context(), ""); err == nil {
			out.WSSessions = ws
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// models is the model catalogue a workstream's model is picked from (see
// Models): {"models": [CatalogModel...]}.
func (s *server) models(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"models": Models()})
}

// GateSummary leaves the report and findings on the workstream detail page.
type GateSummary struct {
	Round   int    `json:"round"`
	Verdict string `json:"verdict"`
}

// WorkstreamSummary is a workstream as the board lists it, with the parts
// of its factory state a card shows.
type WorkstreamSummary struct {
	Workstream
	OpenQuestions int               `json:"openQuestions"`
	Prompts       int               `json:"prompts"` // pending in its session's prompt queue
	Agents        []AgentRow        `json:"agents"`
	PRs           []json.RawMessage `json:"prs"`   // state.prs, verbatim
	Round         json.RawMessage   `json:"round"` // state.round, verbatim
	HasGateWork   bool              `json:"hasGateWork"`
	Gates         []GateSummary     `json:"gates"`
	Publication   string            `json:"publication,omitempty"`
	Stack         string            `json:"stack,omitempty"` // state.stack, verbatim
	// Blocked: its TASK note is held up (derived: an open blocking
	// question in its scope, or an unresolved blockedBy); BlockedOn says
	// by what.
	Blocked   bool     `json:"blocked"`
	BlockedOn []string `json:"blockedOn"`
	// ScopeLinks describes cross-scope blockedBy/context edges that included
	// a workstream outside ?scope= in this response; empty for in-scope
	// workstreams and unscoped requests.
	ScopeLinks []ScopeLink `json:"scopeLinks,omitempty"`
}

func (s *server) listWorkstreams(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := strings.Trim(r.URL.Query().Get("scope"), "/")
	wss, err := s.st.Workstreams(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	x, err := s.st.NoteIndex(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	var scopeLinks map[string][]ScopeLink
	if scope != "" {
		scopeLinks = x.ScopeLinks(scope)
		wss = slices.DeleteFunc(wss, func(ws Workstream) bool {
			return !InScope(ws.ID, scope) && len(scopeLinks[ws.ID]) == 0
		})
	}
	agents, err := s.st.Agents(ctx, "")
	if err != nil {
		storeError(w, err)
		return
	}
	qs, err := s.st.Questions(ctx, "", true)
	if err != nil {
		storeError(w, err)
		return
	}
	states, err := s.st.States(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	prompts, err := s.st.Prompts(ctx, PromptQuery{Pending: true})
	if err != nil {
		storeError(w, err)
		return
	}
	out := make([]WorkstreamSummary, len(wss))
	for i, ws := range wss {
		var st struct {
			PRs         []json.RawMessage `json:"prs"`
			Round       json.RawMessage   `json:"round"`
			GateWork    *struct{}         `json:"gateWork"`
			Gates       []GateSummary     `json:"gates"`
			Publication string            `json:"publication"`
			Stack       string            `json:"stack"`
		}
		json.Unmarshal(states[ws.ID], &st)
		if st.Gates == nil {
			st.Gates = []GateSummary{}
		}
		if st.PRs == nil {
			st.PRs = []json.RawMessage{}
		}
		if st.Round == nil {
			st.Round = json.RawMessage("{}")
		}
		out[i] = WorkstreamSummary{Workstream: ws, Agents: []AgentRow{}, PRs: st.PRs, Round: st.Round,
			HasGateWork: st.GateWork != nil, Gates: st.Gates, Publication: st.Publication, Stack: st.Stack,
			Blocked: x.Blocked(ws.ID), BlockedOn: x.Blockers(ws.ID), ScopeLinks: scopeLinks[ws.ID]}
		for _, a := range agents {
			if a.WS == ws.ID {
				out[i].Agents = append(out[i].Agents, a)
			}
		}
		for _, q := range qs {
			if q.WS == ws.ID {
				out[i].OpenQuestions++
			}
		}
		for _, p := range prompts {
			if p.WS == ws.ID {
				out[i].Prompts++
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"workstreams": out})
}

// createWorkstream starts a workstream: {title, brief, repo, base, path,
// unique, blockedBy, context, prs, adopt, stages, models}. path is where its TASK note goes and
// its id (e.g. "fab/notes/dogfood"); without one, a slug of the title. With
// unique (a path suggested, not typed), a taken path gets a -2, -3...
// suffix, as a slug does. blockedBy are notes in other scopes it waits on;
// context are non-blocking cross-scope paths whose direct decisions or results it needs.
// stages are those it runs (checkStages), by default all; without build, prs
// names the pull requests to review.
// models overrides fab's defaults for any of build, gate and report, each a
// whole {model, provider, effort} as Dagger's llm(model:, provider:) takes
// them (GET /v1/models lists a catalogue); {} is the engine's default.
// engine is "default" or "cloud" (cloud_engine.go).
// 400: a bad path, blockedBy, context, provider or engine; 409: the path is a workstream's already, or belongs to a non-TASK note.
func (s *server) createWorkstream(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title, Brief, Repo, Base, Path string
		AcceptedVersion                string // with path: adopt the accepted TASK as-is
		Unique                         bool
		BlockedBy                      []string
		Context                        []string
		PRs                            []string
		Adopt                          bool
		Stages                         []string
		Models                         modelSelection
		Engine                         string
	}
	if !readBody(w, r, &in) {
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.AcceptedVersion != "" {
		if in.Path == "" || in.Unique || in.BlockedBy != nil || in.Context != nil || in.Title != "" || in.Brief != "" || in.Repo != "" || len(in.PRs) > 0 || in.Adopt || len(in.Stages) > 0 {
			httpError(w, http.StatusBadRequest, errors.New("acceptedVersion requires an exact path and no TASK overrides"))
			return
		}
	} else if in.Title == "" {
		httpError(w, http.StatusBadRequest, errors.New("title is required"))
		return
	}
	if in.Base == "" && len(in.PRs) == 0 {
		in.Base = "main"
	}
	models, err := s.st.DefaultModels(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	models = in.Models.over(models)
	if err := models.validate(); err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	w0 := Workstream{ID: in.Path, Title: in.Title, Brief: in.Brief, Repo: in.Repo, Base: in.Base, BlockedBy: in.BlockedBy, Context: in.Context,
		PRs: in.PRs, Adopt: in.Adopt, Stages: in.Stages, Models: models, Engine: in.Engine, acceptedVersion: in.AcceptedVersion}
	if len(w0.PRs) > 0 {
		if err := s.r.resolveSeedPRs(r.Context(), &w0); err != nil {
			var bad ErrInvalidWorkstream
			if errors.As(err, &bad) {
				httpError(w, http.StatusBadRequest, err)
			} else {
				storeError(w, err)
			}
			return
		}
	}
	ws, err := s.r.Create(r.Context(), w0)
	// A chief starting one on its own decision hears that the path is taken:
	// it may be this same start, before a restart.
	for i := 2; in.Unique && ownDecision(r.Context()) == "" && in.Path != "" && errors.Is(err, ErrExists) && i < 100; i++ {
		w0.ID = fmt.Sprintf("%s-%d", strings.Trim(in.Path, "/"), i)
		ws, err = s.r.Create(r.Context(), w0)
	}
	var bad ErrInvalidWorkstream
	switch {
	case errors.As(err, &bad):
		httpError(w, http.StatusBadRequest, err)
		return
	case errors.Is(err, ErrExists), errors.Is(err, errAcceptedTask):
		httpError(w, http.StatusConflict, err)
		return
	case err != nil:
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"workstream": ws})
}

func (s *server) getWorkstream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("ws")
	ws, state, err := s.st.Workstream(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	agents, err := s.st.Agents(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	qs, err := s.st.Questions(ctx, id, false)
	if err == nil {
		err = s.st.attachOpenings(ctx, qs)
	}
	if err != nil {
		storeError(w, err)
		return
	}
	reports, err := s.st.Reports(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	feed, err := s.st.RecentFeed(ctx, id, 200)
	if err != nil {
		storeError(w, err)
		return
	}
	session := "released"
	if s.r.SessionHeld(ctx, id) {
		session = "held"
	}
	sessions, err := s.st.WSSessions(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	x, err := s.st.NoteIndex(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	origins, err := s.origins(r, id, x.Notes)
	if err != nil {
		storeError(w, err)
		return
	}
	// Its TASK note, with what holds it up (derived), and the workstreams
	// enclosing it, nearest first.
	var task *NoteView
	if n, ok := x.Notes[id]; ok {
		v := x.View(n)
		task = &v
	}
	// Like the note reader, resolve only explicit revision citations. The
	// completion evidence may refer to a different revision than today's.
	var cards []*Note
	if task != nil {
		cards = append(cards, &task.Note)
	}
	for _, report := range reports {
		if report.Result != nil {
			cards = append(cards, report.Result)
		}
	}
	if err := s.st.attachLinks(ctx, cards...); err != nil {
		storeError(w, err)
		return
	}
	parents := []string{}
	for _, a := range Ancestors(id) {
		if _, ok := x.WS[a]; ok {
			parents = append(parents, a)
		}
	}
	delivery, err := s.st.delivery(ctx, id, State(state), false)
	if err != nil {
		storeError(w, err)
		return
	}
	diff, err := s.st.draftDiff(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	if diff != nil {
		// The page asks for the patch once it is opened.
		diff.HasPatch, diff.Patch = diff.Patch != "", ""
	}
	// Give the reader exact steer boundaries, independent of the feed's
	// window. The state brief, not this list, determines what's in effect.
	said, err := s.st.strings(ctx, `SELECT json_object('text', e.body->>'$.text', 'by', coalesce(e.body->>'$.by', '')) FROM events e
		JOIN steps s ON s.event_seq = e.seq WHERE e.ws = ? AND e.kind = 'steer'
		AND s.error = '' AND json_type(e.body, '$.text') = 'text' ORDER BY e.seq`, id)
	if err != nil {
		storeError(w, err)
		return
	}
	steers := []json.RawMessage{} // {text, by: "chief" or ""}
	for _, one := range said {
		steers = append(steers, json.RawMessage(one))
	}
	// A steer (even during Build) or a return to Build can supersede
	// earlier results. Look beyond the recent activity window.
	var resultsSince string
	err = s.st.db.QueryRowContext(ctx, `SELECT coalesce((SELECT at FROM feed WHERE ws = ? AND (
		(type = 'step' AND json_extract(data, '$.kind') = 'steer') OR
		(type = 'transition' AND json_extract(data, '$.to') = 'build' AND json_extract(data, '$.from') != 'intake')
	) ORDER BY seq DESC LIMIT 1), '')`, id).Scan(&resultsSince)
	if err != nil {
		storeError(w, err)
		return
	}
	notifications, err := s.st.Notifications(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resultsSince":  resultsSince,
		"steers":        steers,
		"notifications": notifications,
		"notifyRefused": s.r.notifyRefused(agents), // unreachable mid-turn
		"task":          task,
		"origin":        origins[id],
		"parents":       parents,
		"workstream":    ws,
		"session":       session,
		"state":         state,
		"delivery":      delivery,
		"draftDiff":     diff,
		"agents":        agents,
		"questions":     qs,
		"reports":       reports,
		"log":           conversationFeed(r, feed),
		// Provenance: where links to traces go (null without a Cloud
		// org), the workstream's sessions and their traces, and fab's own
		// trace (what fab did from its own session, a message you sent).
		"cloud":    s.r.cloudLinks(),
		"sessions": sessions,
		"fabTrace": s.r.ControlTrace,
	})
}

// getDraftDiff is what a draft fab keeps changes, with the patch if fab has it.
func (s *server) getDraftDiff(w http.ResponseWriter, r *http.Request) {
	diff, err := s.st.draftDiff(r.Context(), r.PathValue("ws"))
	if err != nil {
		storeError(w, err)
		return
	}
	if diff == nil {
		httpError(w, http.StatusNotFound, errors.New("no diff of a draft here"))
		return
	}
	diff.HasPatch = diff.Patch != ""
	writeJSON(w, http.StatusOK, diff)
}

func (s *server) steer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text, Conversation string
		Turn               int
		Images             []ImageRef
	}
	if !readBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, errors.New("text is required"))
		return
	}
	if strings.HasSuffix(r.Pattern, "/images") && len(in.Images) == 0 {
		httpError(w, http.StatusBadRequest, errors.New("images are required"))
		return
	}
	ev, err := s.r.steer(r.Context(), r.PathValue("ws"), in.Text, in.Conversation, in.Turn, in.Images)
	var bad ErrInvalidNote
	if errors.As(err, &bad) {
		httpError(w, http.StatusBadRequest, errors.New(bad.Reason))
		return
	}
	if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"event": ev})
}

func (s *server) tick(w http.ResponseWriter, r *http.Request) {
	ev, err := s.r.Tick(r.Context(), r.PathValue("ws"))
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"event": ev})
}

func (s *server) adopt(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PR                string `json:"pr"`
		ManageDescription bool   `json:"manageDescription"`
	}
	if !readBody(w, r, &in) {
		return
	}
	ev, err := s.r.Adopt(r.Context(), r.PathValue("ws"), in.PR, in.ManageDescription)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"event": ev})
}

// provenance is the workstream's provenance, as its next step gets it.
func (s *server) provenance(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("ws")
	if _, _, err := s.st.Workstream(r.Context(), id); err != nil {
		storeError(w, err)
		return
	}
	p, err := s.r.Provenance(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// neighbors lists the pull requests other workstreams record from ?branch=,
// for the factory: which to link and what a merge explains is its to say.
func (s *server) neighbors(w http.ResponseWriter, r *http.Request) {
	branch := r.URL.Query().Get("branch")
	if branch == "" {
		httpError(w, http.StatusBadRequest, errors.New("name the branch: ?branch="))
		return
	}
	found, err := s.st.neighbors(r.Context(), r.PathValue("ws"), branch)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, append([]neighbor{}, found...))
}

// preflight asks the factory what a step on the workstream's state would
// use (branch, heads, tools), with no effects.
func (s *server) preflight(w http.ResponseWriter, r *http.Request) {
	// This diagnostic can open a session even for a finished workstream.
	s.r.deleteMu.RLock()
	defer s.r.deleteMu.RUnlock()
	pf, ok := s.r.Factory.(Preflighter)
	if !ok {
		httpError(w, http.StatusNotImplemented, errors.New("this factory has no preflight"))
		return
	}
	id := r.PathValue("ws")
	_, state, err := s.st.Workstream(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	use := s.r.sessionLock(id)
	if !use.TryRLock() {
		httpError(w, http.StatusConflict, errUpgrading)
		return
	}
	defer use.RUnlock()
	s.r.sessionUsed(id)
	ctx := r.Context()
	if !s.r.SessionHeld(ctx, id) {
		// A diagnostic: if it must open the session, a housekeeping one.
		ctx = WithHousekeeping(ctx)
	}
	raw, err := pf.Preflight(ctx, id, State(state))
	// Preflight opens the workstream's session if it was released; have the
	// workstream's worker release it again if it needs none. Not here: a
	// step may be using the session right now. (Used again: a release that
	// was under way as this began doesn't count.)
	s.r.sessionUsed(id)
	s.r.Kick(id)
	if err != nil {
		httpError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"preflight": raw})
}

func (s *server) listQuestions(w http.ResponseWriter, r *http.Request) {
	open := r.URL.Query().Get("open")
	qs, err := s.st.Questions(r.Context(), r.URL.Query().Get("ws"), open == "1" || open == "true")
	if err == nil {
		err = s.st.attachOpenings(r.Context(), qs)
	}
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"questions": qs})
}

func (s *server) answer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Answer   string
		Expected *int64
	}
	if !readBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Answer) == "" {
		httpError(w, http.StatusBadRequest, errors.New("answer is required"))
		return
	}
	q, err := s.r.answerExpected(r.Context(), r.PathValue("id"), in.Answer, in.Expected)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"question": q})
}

// listPrompts lists the prompts the engine queued in workstream sessions:
// pending ones, oldest first, or with ?resolved=1, the latest resolved ones
// (?limit=, default 50). ?ws= narrows to one workstream.
func (s *server) listPrompts(w http.ResponseWriter, r *http.Request) {
	q := PromptQuery{WS: r.URL.Query().Get("ws"), Pending: true}
	if v := r.URL.Query().Get("resolved"); v == "1" || v == "true" {
		q = PromptQuery{WS: q.WS, Resolved: true, Limit: 50}
		if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
			q.Limit = n
		}
	}
	ps, err := s.st.Prompts(r.Context(), q)
	if err != nil {
		storeError(w, err)
		return
	}
	if r.Header.Get("X-Fab-Client") == "chief" {
		ps = slices.DeleteFunc(ps, func(p PromptRecord) bool { return strings.HasPrefix(p.WS, chiefPrefix) })
	}
	for i := range ps {
		conversationPrompt(r, &ps[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"prompts": ps})
}

// answerPrompt answers a queued prompt in its workstream's session, with
// the engine's answer shape: exactly one of {"boolean"}, {"string"},
// {"secret"}, {"choice": {id, other, notes}} or {"approval": "deny" |
// "once" | "session" | "forever"}. 404: no such prompt; 409: no longer
// pending (answered, canceled, or gone with its session); 400: not an
// answer to it (it stays pending); 502: the session didn't take it.
func (s *server) answerPrompt(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Fab-Client") == "chief" && strings.HasPrefix(r.PathValue("ws"), chiefPrefix) {
		storeError(w, ErrNotFound)
		return
	}
	var a PromptAnswer
	if !readBody(w, r, &a) {
		return
	}
	if err := s.st.permitPrompt(r.Context(), r.PathValue("ws")); err != nil {
		storeError(w, err)
		return
	}
	p, err := s.r.AnswerPrompt(r.Context(), r.PathValue("ws"), r.PathValue("id"), a)
	switch {
	case err == nil:
		conversationPrompt(r, &p)
		writeJSON(w, http.StatusOK, map[string]any{"prompt": p})
	case errors.Is(err, ErrNotFound):
		httpError(w, http.StatusNotFound, err)
	case errors.Is(err, ErrPromptResolved):
		httpError(w, http.StatusConflict, err)
	case errors.Is(err, ErrBadAnswer):
		httpError(w, http.StatusBadRequest, err)
	default:
		log.Printf("api: answer prompt %s/%s: %v", r.PathValue("ws"), r.PathValue("id"), err)
		httpError(w, http.StatusBadGateway, err)
	}
}

// alwaysAllow is an approval card's "Always allow this": {"scope":
// "source" | "function" | "moduleRef" | "name" (see RuleScopes; default:
// DefaultRuleScope)} previews the rule it would append to fab.toml; with
// "save": true, it appends it and answers the prompt "session".
func (s *server) alwaysAllow(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Scope string `json:"scope"`
		Save  bool   `json:"save"`
	}
	if !readBody(w, r, &in) {
		return
	}
	out, err := s.r.AlwaysAllow(r.Context(), r.PathValue("ws"), r.PathValue("id"), in.Scope, in.Save)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, out)
	case out.Saved:
		// The rule is in fab.toml, but the prompt wasn't answered: say so,
		// without offering to save it again.
		writeJSON(w, http.StatusOK, map[string]any{"rule": out.Rule, "toml": out.TOML, "path": out.Path, "scope": out.Scope,
			"saved": true, "prompt": out.Prompt, "error": err.Error()})
	case errors.Is(err, ErrNotFound):
		httpError(w, http.StatusNotFound, err)
	case errors.Is(err, ErrPromptResolved):
		httpError(w, http.StatusConflict, err)
	case errors.Is(err, ErrBadAnswer):
		httpError(w, http.StatusBadRequest, err)
	default:
		log.Printf("api: always allow %s/%s: %v", r.PathValue("ws"), r.PathValue("id"), err)
		httpError(w, http.StatusInternalServerError, err)
	}
}

// promptRules lists fab.toml's rules, or why there are none.
func (s *server) promptRules(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"path": "", "rules": []PromptRule{}}
	if s.r.Rules != nil {
		out["path"] = s.r.Rules.Path
		rules, err := s.r.Rules.Rules()
		if rules != nil {
			out["rules"] = rules
		}
		if err != nil {
			out["error"] = err.Error()
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// promptGrants lists the forever grants fab remembers ("Allow forever").
func (s *server) promptGrants(w http.ResponseWriter, r *http.Request) {
	gs, err := s.st.Grants(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": gs})
}

// forgetGrant forgets a forever grant, {"persistentKey": "..."}: what it
// allowed is asked again.
func (s *server) forgetGrant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key string `json:"persistentKey"`
	}
	if !readBody(w, r, &in) {
		return
	}
	if err := s.st.ForgetGrant(r.Context(), in.Key); err != nil {
		storeError(w, err)
		return
	}
	log.Printf("forgot forever grant %s", in.Key)
	writeJSON(w, http.StatusOK, map[string]any{"forgotten": in.Key})
}

// promptQueues says how each held session's prompt queue is followed.
func (s *server) promptQueues(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"queues": s.r.PromptQueues()})
}

// putNote records a note: the notes module's writeNote() posts here.
func (s *server) putNote(w http.ResponseWriter, r *http.Request) {
	var in NoteInput
	if !readImageBody(w, r, &in) {
		return
	}
	s.saveNote(w, r, in)
}

func (s *server) saveNote(w http.ResponseWriter, r *http.Request, in NoteInput) {
	in.nonce = r.PathValue("nonce")
	if writers := r.Header.Values("X-Fab-Writer"); len(writers) != 0 {
		if len(writers) != 1 || writers[0] == "" {
			httpError(w, http.StatusBadRequest, ErrInvalidNote{"invalid builder writer grant"})
			return
		}
		in.writer = writers[0]
	}
	n, err := s.r.PutNote(r.Context(), in)
	var bad ErrInvalidNote
	if errors.As(err, &bad) {
		httpError(w, http.StatusBadRequest, err)
		return
	} else if err != nil {
		conversationError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"note": n, "receipt": n.Receipt()})
}

// listNotes lists the latest revision of each note, with what the index
// derives for it (scope, blocked, blockedOn, blocks, leverage): ?scope=
// (a path: the notes at or under it), ?label=, ?kind=, ?status=, and
// ?open=1 for open questions.
func (s *server) listNotes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	open := q.Get("open")
	label := q.Get("label")
	scope := strings.Trim(q.Get("scope"), "/")
	if ws, ok := strings.CutPrefix(label, "ws:"); ok && scope == "" {
		// A workstream's notes are its scope's now; older ones carry the
		// label too, and ids under it.
		label, scope = "", ws
	}
	notes, err := s.st.Notes(r.Context(), NoteQuery{
		Label: label, Scope: scope, Kind: q.Get("kind"), Status: q.Get("status"),
		Open: open == "1" || open == "true",
	})
	if err != nil {
		storeError(w, err)
		return
	}
	x, err := s.st.NoteIndex(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	out := make([]NoteView, len(notes))
	cards := make([]*Note, len(notes))
	for i, n := range notes {
		out[i] = x.View(n)
		cards[i] = &out[i].Note
	}
	if err := s.st.attachLinks(r.Context(), cards...); err != nil {
		storeError(w, err)
		return
	}
	if err := s.st.attachListRevisions(r.Context(), out); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": out})
}

func (s *server) getNote(w http.ResponseWriter, r *http.Request) {
	// URL.Query silently drops malformed pairs, which could turn a pin
	// into a successful read of the latest revision.
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		httpError(w, 400, err)
		return
	}
	if query.Has("rev") || strings.HasPrefix(r.PathValue("id"), "note:") {
		s.getRevision(w, r, query["rev"])
		return
	}
	n, hist, err := s.st.Note(r.Context(), r.PathValue("id"))
	if err != nil {
		storeError(w, err)
		return
	}
	x, err := s.st.NoteIndex(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	view := x.View(n)
	revisions := []*Note{&view.Note}
	for i, prev := range hist {
		view.withPrevious(prev)
		revisions = append(revisions, &hist[i])
	}
	if err := s.st.attachLinks(r.Context(), revisions...); err != nil {
		storeError(w, err)
		return
	}
	origins, err := s.origins(r, n.ID, map[string]Note{n.ID: n})
	if err != nil {
		storeError(w, err)
		return
	}
	blockers, waiting := x.dependencies(n.ID)
	writeJSON(w, http.StatusOK, map[string]any{"origin": origins[n.ID], "note": view, "history": hist, "blockers": blockers, "waiting": waiting})
}

// needs returns active waits and, separately, all other open questions.
// Both lists include questions outside ?scope= that hold its work up.
func (s *server) needs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := strings.Trim(r.URL.Query().Get("scope"), "/")
	qs, err := s.st.Questions(ctx, "", true)
	if err == nil {
		err = s.st.attachOpenings(ctx, qs)
	}
	if err != nil {
		storeError(w, err)
		return
	}
	prompts, err := s.st.Prompts(ctx, PromptQuery{Pending: true})
	if err != nil {
		storeError(w, err)
		return
	}
	x, err := s.st.NoteIndex(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	// In a scope: what is asked in it (in a workstream at or under it, or a
	// note under its path), and questions elsewhere that hold its work up.
	inScope := func(nd Need) bool {
		switch {
		case scope == "":
			return true
		case nd.Kind != "note":
			return nd.WS != "" && InScope(nd.WS, scope)
		case InScope(nd.ID, scope):
			return true
		}
		return slices.ContainsFunc(x.Waiting(nd.ID), func(m string) bool { return InScope(m, scope) })
	}
	exclude := func(nd Need) bool {
		return !inScope(nd) || (r.Header.Get("X-Fab-Client") == "chief" && strings.HasPrefix(nd.WS, chiefPrefix))
	}
	needs, other := x.Needs(qs, prompts)
	needs = slices.DeleteFunc(needs, exclude)
	other = slices.DeleteFunc(other, exclude)
	for _, nd := range needs {
		if nd.Prompt != nil {
			conversationPrompt(r, nd.Prompt)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"needs": needs, "otherQuestions": other, "cloud": s.r.cloudLinks()})
}

// ready is the TASKs ready to start (NoteIndex.Ready: open, not blocked,
// no workstream at their path, not an umbrella, no pr: label), ranked by
// what they would unblock, then age, oldest first. Each gives its id,
// title, what it unblocks and its repo: labels' repos. ?scope= narrows to a
// path's subtree, plus ready work elsewhere that it waits on. Starting one
// is the owner's click: POST /v1/workstreams with its id as the path.
func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	x, err := s.st.NoteIndex(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ready": x.ReadyTasks(strings.Trim(r.URL.Query().Get("scope"), "/"))})
}

// scopes is the tree of scopes: every path with a note or a workstream,
// and the namespaces above them, parents first, with counts.
func (s *server) scopes(w http.ResponseWriter, r *http.Request) {
	x, err := s.st.NoteIndex(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	scopes := x.Scopes()
	// Scope titles need the same revision check as Memory, but not the
	// text of the previous question or a separate request for each note.
	var decisions []NoteView
	var positions []int
	for i, node := range scopes {
		n := x.Notes[node.Path]
		if n.Kind == "DECISION" && n.Rev > 1 {
			positions = append(positions, i)
			decisions = append(decisions, NoteView{Note: n})
		}
	}
	if err := s.st.attachListRevisions(r.Context(), decisions); err != nil {
		storeError(w, err)
		return
	}
	for i, v := range decisions {
		scopes[positions[i]].Answered = v.AnsweredQuestion != ""
	}
	origins, err := s.origins(r, "", x.Notes)
	if err != nil {
		storeError(w, err)
		return
	}
	for i := range scopes {
		node := &scopes[i]
		node.Origin = origins[node.Path]
		if node.Answered || !node.HasBody {
			continue
		}
		if source := titleSource(x.Notes[node.Path]); source != node.Title {
			node.TitleSource = source
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"scopes": scopes})
}

func ownerNoteAction(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-Fab-Persistent") != "" || r.Header.Get("X-Fab-Client") == "chief" {
		httpError(w, 403, errors.New("only the owner can review proposals, move or delete"))
		return false
	}
	return true
}

func (s *server) moveScope(w http.ResponseWriter, r *http.Request) {
	if !ownerNoteAction(w, r) {
		return
	}
	var in struct{ To string }
	if !readBody(w, r, &in) {
		return
	}
	from := r.PathValue("path")
	if err := s.r.MoveScope(r.Context(), from, in.To); err != nil {
		switch {
		case ValidPath(from) != nil || ValidPath(in.To) != nil:
			httpError(w, http.StatusBadRequest, err)
		case errors.Is(err, errMoveConflict):
			httpError(w, http.StatusConflict, err)
		default:
			storeError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"from": from, "to": in.To})
}

// deleter serves DELETE of a note, workstream or scope. With ?preview=1 it
// answers {preview}: what would go, and its token. Otherwise the body is
// {token, closeDraftPRs, deleteBranches} (DeleteOptions), and it answers
// {result}. 404: nothing there; 409: a workstream's TASK note, or the set
// changed since the preview, with the new {preview}; 428: no token (preview
// first), with the {preview}; 400: no path.
func (s *server) deleter(kind, param string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !ownerNoteAction(w, r) {
			return
		}
		root := r.PathValue(param)
		var o DeleteOptions
		if p := r.URL.Query().Get("preview"); p == "1" || p == "true" {
			prev, err := s.r.PreviewDelete(r.Context(), kind, root)
			if err != nil {
				deleteError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"preview": prev})
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err == nil && len(strings.TrimSpace(string(body))) > 0 {
			err = json.Unmarshal(body, &o)
		}
		if err != nil {
			httpError(w, http.StatusBadRequest, fmt.Errorf("body: %w", err))
			return
		}
		res, err := s.r.Delete(r.Context(), kind, root, o)
		if err != nil {
			deleteError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": res})
	}
}

func deleteError(w http.ResponseWriter, err error) {
	var changed *ErrDeleteChanged
	var task ErrWorkstreamTask
	var bad ErrInvalidDelete
	switch {
	case errors.As(err, &changed):
		status := http.StatusConflict
		if changed.Missing {
			status = http.StatusPreconditionRequired
		}
		writeJSON(w, status, map[string]any{"error": err.Error(), "preview": changed.Preview})
	case errors.As(err, &task):
		httpError(w, http.StatusConflict, err)
	case errors.As(err, &bad):
		httpError(w, http.StatusBadRequest, err)
	default:
		storeError(w, err)
	}
}

// answerNote answers a QUESTION note: a DECISION by USER, sent on to the
// agents holding on it.
func (s *server) answerNote(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Answer   string
		Expected *questionVersion
		Reopen   bool // a chief's own answer may restart finished work
	}
	if !readBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Answer) == "" {
		httpError(w, http.StatusBadRequest, errors.New("answer is required"))
		return
	}
	d, relay, err := s.r.answerNote(r.Context(), r.PathValue("id"), in.Answer, in.Expected, in.Reopen)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"note": d, "steered": relay.Steered, "unblocked": relay.Unblocked, "ready": relay.Ready, "sentTo": relay.SentTo})
}

// brief is the fold agents read: text, ~1-2k tokens. ?scope= is a path
// ("" or "/": the root, everything); ?label= the notes carrying a label
// (ws:<id> is the workstream's scope). ?fold=decisions folds only the
// decisions (the scope's, its ancestors' constraints, the answers its
// work waited on elsewhere, and one-hop direct child decisions of its
// blockedBy and context links): empty if none. A workstream's own active
// notifications come first, in full: builders and reviewers start with this
// fold. ?fold=notifications is those alone, for a reporter. The whole brief
// has none: any agent may read any scope's, and they are for its own agents.
func (s *server) brief(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fold := q.Get("fold")
	var out string
	if fold == "decisions" || fold == "notifications" {
		var err error
		if out, err = s.st.OpeningNotifications(r.Context(), q.Get("scope"), fold == "notifications"); err != nil {
			storeError(w, err)
			return
		}
	}
	if fold != "notifications" {
		b, err := s.st.Brief(r.Context(), BriefQuery{Scope: q.Get("scope"), Label: q.Get("label"), Decisions: fold == "decisions"})
		if err != nil {
			storeError(w, err)
			return
		}
		out += b
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, out)
}

func (s *server) listAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := s.st.Agents(r.Context(), r.URL.Query().Get("ws"))
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents})
}

func (s *server) getAgent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h := r.PathValue("handle")
	a, err := s.st.Agent(ctx, h)
	if err != nil {
		storeError(w, err)
		return
	}
	out := map[string]any{"agent": a}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if state, err := s.r.Agents.State(lctx, h); err != nil {
		out["live"] = map[string]string{"error": err.Error()}
	} else {
		out["live"] = map[string]string{"state": state}
	}
	conv, err := s.r.Agents.Conversation(lctx, h)
	if err != nil {
		// Its session may be gone: serve the copy kept when it settled or
		// before its session was released.
		stored, at, serr := s.st.StoredConversation(ctx, h)
		if serr == nil && stored != nil {
			out["messages"] = stored.Messages
			out["lastReply"] = stored.LastReply
			out["tokenUsage"] = stored.TokenUsage
			out["storedAt"] = at
		} else {
			out["messages"] = nil
			out["messagesError"] = err.Error()
		}
	} else {
		out["messages"] = conv.Messages
		out["lastReply"] = conv.LastReply
		out["tokenUsage"] = conv.TokenUsage
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) send(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text   string
		Resume bool
	}
	if !readBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, errors.New("text is required"))
		return
	}
	result, err := s.r.Send(r.Context(), r.PathValue("handle"), in.Text, in.Resume)
	if err != nil {
		agentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func agentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		storeError(w, err)
	case errors.Is(err, errNotPaused), errors.Is(err, errAgentBusy), errors.Is(err, errUpgrading), errors.Is(err, errAbandoned), errors.Is(err, errModelUncertain):
		httpError(w, http.StatusConflict, err)
	default:
		httpError(w, http.StatusBadGateway, err)
	}
}

// agentVerb returns the agent's state after Pause, Resume or Stop.
func (s *server) agentVerb(verb func(*Runner, context.Context, string) (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state, err := verb(s.r, r.Context(), r.PathValue("handle"))
		if err != nil {
			agentError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"state": state})
	}
}

// workstreamEvents is the finite counterpart to the live stream below.
// since is exclusive; the last seq on the page resumes it, even with kind.
func (s *server) workstreamEvents(w http.ResponseWriter, r *http.Request) {
	ctx, ws := r.Context(), r.PathValue("ws")
	q := r.URL.Query()
	var since int64
	if q.Has("since") {
		n, err := strconv.ParseInt(q.Get("since"), 10, 64)
		if err != nil || n < 0 {
			httpError(w, http.StatusBadRequest, errors.New("since must be a nonnegative feed sequence"))
			return
		}
		since = n
	}
	if _, _, err := s.st.Workstream(ctx, ws); err != nil {
		storeError(w, err)
		return
	}
	const page = 50
	entries, err := s.st.workstreamFeed(ctx, ws, since, q.Get("kind"), page+1)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": conversationFeed(r, entries[:min(page, len(entries))]), "more": len(entries) > page})
}

// events streams the feed as server-sent events. The cursor is a feed seq:
// ?since=N (or Last-Event-ID) resumes after N; ?since=0 replays everything;
// without one, only new entries are sent. ?ws= follows one workstream
// including changes to notes in its subtree (see Store.Feed).
//
// A page wants to know that it is out of date, not what it missed. With
// ?seen=N, the cursor it was served with, the stream starts from now with one
// event: "resume" if anything followed N (or Last-Event-ID), else "cursor".
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	fl, ok := w.(http.Flusher)
	if !ok {
		httpError(w, http.StatusInternalServerError, errors.New("streaming unsupported"))
		return
	}
	q := r.URL.Query()
	ws, seen := q.Get("ws"), q.Get("seen")
	since := cmp.Or(r.Header.Get("Last-Event-ID"), seen, q.Get("since"))
	var cursor int64
	if since != "" {
		n, err := strconv.ParseInt(since, 10, 64)
		if err != nil {
			httpError(w, http.StatusBadRequest, fmt.Errorf("since: %w", err))
			return
		}
		cursor = n
	}
	var missed []FeedEntry
	if since == "" || seen != "" {
		n, err := s.st.LastFeedSeq(ctx)
		if err == nil && seen != "" {
			missed, err = s.st.feed(ctx, ws, cursor, 1, ws != "")
		}
		if err != nil {
			storeError(w, err)
			return
		}
		cursor = n
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "retry: 2000\n: cursor %d\n\n", cursor)
	if seen != "" {
		event := "cursor"
		if len(missed) > 0 {
			event = "resume"
		}
		fmt.Fprintf(w, "id: %d\nevent: %s\ndata: {}\n\n", cursor, event)
	}
	fl.Flush()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		changed := s.r.Broker.Changed()
		entries, err := s.st.feed(ctx, ws, cursor, 200, ws != "")
		if err != nil {
			return
		}
		for _, e := range entries {
			data, _ := json.Marshal(e)
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, data)
			cursor = e.Seq
		}
		if len(entries) > 0 {
			fl.Flush()
		}
		if len(entries) == 200 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}

// report serves /r/<ws>/<file>: the workstream's path, then the report's
// name (which has no slash).
func (s *server) report(w http.ResponseWriter, r *http.Request) {
	rest := r.PathValue("rest")
	i := strings.LastIndex(rest, "/")
	if i < 0 {
		http.NotFound(w, r)
		return
	}
	ws, file := rest[:i], rest[i+1:]
	if !validReportName(file) || !validWSName(ws) {
		http.NotFound(w, r)
		return
	}
	stream, _, err := s.st.Workstream(r.Context(), ws)
	if err != nil {
		storeError(w, err)
		return
	}
	// Apply even to historical documents, independent of submitReport's
	// authoring checks. Give reports an opaque origin. Native controls work
	// without lifting the sandbox for scripts, forms or automatic navigation.
	ancestors := "'none'"
	if file == finalName {
		// Allow the workstream to frame a final report, not vice versa.
		ancestors = "'self'"
	}
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; script-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors "+ancestors)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-DNS-Prefetch-Control", "off")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	q := r.URL.Query()
	if file == finalName && !q.Has("legacy") {
		rep, err := s.st.finalReport(r.Context(), ws, q.Get("revision"))
		if err != nil {
			storeError(w, err)
			return
		}
		if rep != nil {
			ref := rep.Result.Files[0]
			data, err := s.st.blobs.bucket.NewReader(r.Context(), ref.SHA256, nil)
			if err != nil {
				storeError(w, err)
				return
			}
			defer data.Close()
			if data.Size() != ref.Size {
				storeError(w, errors.New("wrong report size"))
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", strconv.FormatInt(ref.Size, 10))
			if _, err := io.CopyN(w, data, ref.Size); err != nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
	}
	if q.Has("revision") {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(s.r.ReportsDir, wsFile(stream.filesID()), file))
}
