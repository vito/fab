// fab's web UI: a static client of the public /v1 API. Nothing here talks
// to anything a TUI couldn't.

export const PHASES = ["intake", "build", "gate", "deliver", "done", "failed"];

export async function api(path, opts = {}) {
  const init = { method: opts.method || "GET", headers: {} };
  if (opts.body !== undefined) {
    init.method = opts.method || "POST";
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(opts.body);
  }
  const resp = await fetch(path, init);
  const text = await resp.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { /* not JSON */ }
  if (!resp.ok) {
    const err = new Error((data && data.error) || resp.status + " " + text);
    err.status = resp.status;
    err.data = data;
    throw err;
  }
  return data;
}

// el builds an element: el("a.l", {href}, "text", child, ...).
export function el(spec, attrs, ...children) {
  const [tag, ...classes] = spec.split(".");
  const node = document.createElement(tag || "div");
  if (classes.length) node.className = classes.join(" ");
  if (attrs && (typeof attrs !== "object" || attrs instanceof Node || Array.isArray(attrs))) {
    children.unshift(attrs);
    attrs = null;
  }
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else if (k === "text") node.textContent = v;
    else node.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat()) {
    if (c === null || c === undefined || c === false) continue;
    node.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return node;
}

export function ago(iso) {
  if (!iso) return "";
  const s = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000);
  if (s < 60) return Math.floor(s) + "s ago";
  if (s < 3600) return Math.floor(s / 60) + "m ago";
  if (s < 86400) return Math.floor(s / 3600) + "h ago";
  return Math.floor(s / 86400) + "d ago";
}

const stateClass = {
  RUNNING: "work", WAITING_INPUT: "you", PAUSED: "park", IDLE: "idle",
  FAILED: "err", LOST: "err", STOPPED: "q", RELEASED: "q", "": "q",
};

export function stateTag(state) {
  // "" is an agent the runner hasn't observed yet.
  return el("span.st." + (stateClass[state] || "q"), (state || "new").toLowerCase().replace("_", " "));
}

export function phaseTag(phase) {
  const cls = { done: "done", failed: "err", intake: "q" }[phase] || "work";
  return el("span.st.nodot." + cls, phase);
}

// wsHref is a workstream's page, at its path: /ws/fab/notes/dogfood.
export function wsHref(id) {
  return "/ws/" + String(id || "").split("/").map(encodeURIComponent).join("/");
}

// scopeHref is a scope's place in the scopes view.
export function scopeHref(path) {
  return "/scopes?scope=" + encodeURIComponent(path || "");
}

// noteHref is where a note's id leads: a workstream's page, or the scopes
// view at it.
export function noteHref(id, workstream) {
  return workstream ? wsHref(id) : scopeHref(id);
}

// blockedTag is the derived BLOCKED badge: on = what holds it up.
export function blockedTag(on) {
  return el("span.st.err", { title: "blocked on " + (on || []).join(", "), "data-blocked": "" }, "blocked");
}

// pathSlug is a slug of a title, as fab makes ids (Slug in ledger.go).
export function pathSlug(title) {
  let s = String(title || "").toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
  if (s.length > 40) s = s.slice(0, 40).replace(/-+$/, "");
  if (/^[0-9]+-/.test(s)) s = "ws-" + s; // not like a branch's <n>-<slug>
  return s || "ws";
}

// leverageEl says what a need holds up: what waits on it directly, how
// much in all (its leverage: GET /v1/needs, NoteIndex.Leverage), and the
// workstreams with an agent idle and waiting on it.
export function leverageEl(nd) {
  if (!nd.blocks || !nd.blocks.length) {
    return el("div.lev.small.k", { "data-leverage": "0" }, "blocks nothing");
  }
  const parts = [el("b", "blocks "), ...nd.blocks.flatMap((b, i) => [i ? ", " : "", el("a.mono", { href: scopeHref(b) }, b)])];
  if (nd.waiting > nd.blocks.length) parts.push(el("span.k", ` · ${nd.waiting} waiting in all`));
  parts.push(el("span.k", " · leverage " + nd.leverage));
  if (nd.idle && nd.idle.length) parts.push(" · ", el("span.st.you.nodot", { title: "an agent sits idle, waiting" }, "agent idle in " + nd.idle.join(", ")));
  return el("div.lev.small", { "data-leverage": String(nd.leverage) }, ...parts);
}

// needCardFor is a need's card (a factory question, a QUESTION note, a
// prompt), the same one on every reload while it waits, with what it
// holds up as of this reload.
export function needCardFor(nd, opts = {}) {
  const card = nd.kind === "question" ? questionCardFor(nd.question, { showWS: true, ...opts })
    : nd.kind === "note" ? noteCardFor(nd.note, opts)
    : promptCardFor(nd.prompt, { showWS: true, ...opts });
  // Under the question itself (or the card's first line, if it has none).
  const lev = leverageEl(nd);
  const old = card.querySelector(":scope > .lev");
  const after = card.querySelector(":scope > .q") || card.firstElementChild;
  if (old) old.replaceWith(lev);
  else if (after) after.after(lev);
  else card.append(lev);
  return card;
}

// Ready: TASKs nothing holds up, with no workstream at their path, no open
// work under them and no pull request (GET /v1/ready, NoteIndex.Ready),
// ranked by what they would unblock. Starting one is always the owner's
// click: Start opens the composer prefilled.

// justReady are the TASKs an answer given in this page made ready: id →
// the question answered. Their Ready cards say so.
const justReady = new Map();

// startParams is how Home's composer is prefilled to start a workstream at
// a ready TASK: its id as the path (starting there adopts the TASK), its
// title and the rest of its text as the brief (kept in the TASK note), its
// repo if it names exactly one (else the owner picks), base main.
export function startParams(r) {
  return { start: r.id, title: r.title, brief: r.brief || "", repos: (r.repos || []).join(","), base: "main" };
}

// startHref is Home with the composer prefilled for r (startParams).
export function startHref(r) {
  return "/?" + new URLSearchParams(startParams(r)).toString();
}

// readyCard is a ready TASK's card: what it is, what starting it would
// unblock, and Start (onStart(params) if given, else a link to Home).
export function readyCard(r, { onStart } = {}) {
  const by = justReady.get(r.id);
  const repos = r.repos || [];
  const unblocks = r.unblocks && r.unblocks.length
    ? el("div.lev.small", { "data-leverage": String(r.leverage) }, el("b", "unblocks "),
        ...r.unblocks.flatMap((b, i) => [i ? ", " : "", el("a.mono", { href: scopeHref(b) }, b)]),
        r.waiting > r.unblocks.length ? el("span.k", ` · ${r.waiting} waiting in all`) : null,
        el("span.k", " · leverage " + r.leverage))
    : el("div.lev.small.k", { "data-leverage": "0" }, "unblocks nothing");
  return el("div.dcard.ready" + (by ? ".fresh" : ""), { "data-ready": r.id },
    el("div.row",
      el("span.st.done.nodot", { title: "open, nothing holds it up, no workstream is at its path, no open work is under it, and it has no pull request" }, "ready"),
      r.scope ? el("a.small.mono", { href: scopeHref(r.scope), title: "the scope it lives in" }, r.scope) : null,
      el("span.small.k", [...repos.map((x) => "repo:" + x), "task"].join(" · ")),
      el("span.grow"),
      el("span.small.k", { title: "noted " + new Date(r.at).toLocaleString() }, ago(r.at))),
    el("div.q", r.title),
    el("div.small.k", el("a.mono", { href: scopeHref(r.id) }, r.id)),
    by ? el("div.small", el("span.st.you.nodot", "just unblocked"), " by your answer to ", el("a.mono", { href: scopeHref(by) }, by)) : null,
    unblocks,
    el("div.opts",
      el("a.btn.pri", { href: startHref(r), "data-start": r.id, title: "open the composer, prefilled to start a workstream at " + r.id,
        onclick: onStart ? (e) => { e.preventDefault(); onStart(startParams(r)); } : null }, "Start…"),
      el("span.small.k", repos.length === 1 ? "in " + repos[0] + ", from main" : repos.length ? "you pick its repo: " + repos.join(" or ") : "you pick its repo")));
}

// Answered note cards stay a while where they were, saying where the
// answer went (what it steered, what it made ready), until dismissed.
const answered = [];
const answeredFor = 10 * 60 * 1000;

// answeredCards are the note cards answered in this page lately, newest
// first: pages show them above Needs-you.
export function answeredCards() {
  const now = Date.now();
  for (let i = answered.length - 1; i >= 0; i--) {
    if (now - answered[i].at > answeredFor || !answered[i].card.dataset.answered) answered.splice(i, 1);
  }
  return answered.map((a) => a.card);
}

export function short(handle) {
  return handle.length > 14 ? handle.slice(0, 12) + "…" : handle;
}

// handleEl is a shortened handle: the full one on hover, and a button that
// copies it.
export function handleEl(h) {
  const btn = el("button.copy", { title: "copy " + h, "aria-label": "copy handle " + h }, "⧉");
  btn.addEventListener("click", async (e) => {
    e.preventDefault();
    e.stopPropagation();
    btn.textContent = (await copyText(h)) ? "✓" : "!";
    setTimeout(() => { btn.textContent = "⧉"; }, 1200);
  });
  return el("span.handle", el("span.mono", { title: h }, short(h)), btn);
}

// copyText copies to the clipboard. navigator.clipboard only exists on
// secure origins (https, localhost); fab on a tailnet address is neither,
// so fall back to a selected textarea and execCommand.
async function copyText(s) {
  try {
    if (navigator.clipboard) {
      await navigator.clipboard.writeText(s);
      return true;
    }
  } catch { /* fall back */ }
  const ta = el("textarea", { readonly: true, style: "position:fixed;top:-1000px;opacity:0" });
  ta.value = s;
  document.body.append(ta);
  ta.select();
  let ok = false;
  try { ok = document.execCommand("copy"); } catch { ok = false; }
  ta.remove();
  return ok;
}

// duration renders milliseconds as "45s", "12m", "3h 5m", "2d 4h".
export function duration(ms) {
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return s + "s";
  const m = Math.floor(s / 60);
  if (m < 60) return m + "m";
  const h = Math.floor(m / 60);
  if (h < 24) return h + "h" + (m % 60 ? " " + (m % 60) + "m" : "");
  return Math.floor(h / 24) + "d" + (h % 24 ? " " + (h % 24) + "h" : "");
}

// elapsed is how long a workstream has run: to now, or to its last update
// once it is done or failed.
export function elapsed(w) {
  const end = w.phase === "done" || w.phase === "failed" ? new Date(w.updatedAt) : new Date();
  return duration(end - new Date(w.createdAt));
}

// prChip is a PR from the factory state: a link once it has a number (blue
// open, purple merged), its branch until then.
export function prChip(pr) {
  const repo = (pr.repo || "").replace(/^github\.com\//, "");
  const merged = pr.merged === true || /merged/i.test(pr.state || "");
  const closed = !merged && /closed/i.test(pr.state || "");
  if (pr.number && pr.url) {
    const what = merged ? "merged" : closed ? "closed" : pr.draft ? "open, draft" : "open";
    const layer = pr.layer ? `layer ${pr.layer} · ` : "";
    const title = pr.title ? ` · ${pr.title}` : "";
    return el("a.chip." + (merged ? "merged" : closed ? "planned" : "open"), { href: pr.url, target: "_blank", title: `${layer}${pr.branch || ""} · ${what}${title}` },
      (repo.split("/")[1] || repo) + "#" + pr.number, pr.draft && !merged ? el("span.k", " draft") : null);
  }
  return el("span.chip.planned", { title: pr.branch || "" }, pr.branch ? pr.branch.split("/").pop() : "branch");
}

// story turns the feed into one readable line per thing that happened:
// the inputs and step bookkeeping that duplicate them are left out, and
// agents are named by role. It returns null for an entry to skip.
export function story(e, roles, questions = {}) {
  const d = e.data || {};
  const who = (h) => roles[h] ? el("b", roles[h]) : el("span.mono", short(h || ""));
  switch (e.type) {
    case "event": {
      const b = d.body || {};
      if (b.kind === "steer") return ["you steered: “" + b.text + "”"];
      if (b.kind === "agent-settled") return [who(b.handle), " settled ", stateTag(b.state), b.error ? el("span.k", " " + b.error) : null];
      return null; // created, ticks and answers show as what they caused
    }
    case "step": return null;
    case "agent.state":
      return d.state === "FAILED" || d.state === "LOST" ? [who(d.handle), " ", stateTag(d.state), d.error ? el("span.k", " " + d.error) : null] : null;
    case "agent.added": return ["spawned ", el("b", role(d)), " ", handleEl(d.handle)];
    case "agent.sent": {
      const from = d.by === "factory" ? "factory" : d.by === "fab" ? "fab" : "you";
      return [from + " → ", who(d.handle), ": “" + clip(d.text, 160) + "”", d.resume ? el("span.k", " (resumed)") : null];
    }
    case "agent.paused": return ["you paused ", who(d.handle)];
    case "agent.stopped": return ["you stopped ", who(d.handle)];
    case "question.answered": {
      const q = questions[d.key];
      return ["you answered ", el("b", d.key), ": “" + (q ? answerText({ answer: d.answer, options: q.options }) : d.answer) + "”"];
    }
    case "prompt.added":
      return [d.agent ? who(d.agent) : "the session", " asks ", promptKindEl(d), ": ", clip(d.subject || d.title || d.message, 160)];
    case "prompt.removed":
      return [d.agent ? who(d.agent) : "the session", "'s ", promptKindEl(d), " prompt: ", resolutionText(d)];
    case "note.ready": return readyLine(d);
  }
  return describe(e);
}

// readyLine is a note.ready feed entry: an answer left a TASK ready to start.
function readyLine(d) {
  return [el("span.st.done.nodot", "ready"), " ", el("a.mono", { href: scopeHref(d.id) }, d.id),
    d.title && d.title !== d.id ? " “" + d.title + "”" : "",
    el("span.k", " unblocked by your answer to " + d.by + "; start it from Home")];
}

function clip(s, n) {
  s = String(s || "");
  return s.length > n ? s.slice(0, n) + "…" : s;
}

export function role(a) {
  return [a.role || "agent", a.unit].filter(Boolean).join(" ");
}

// cloudURL is the Dagger Cloud link to a trace (and a span in it, if
// known), as the dagger CLI builds it: <url>/<org>/traces/<trace>?span=..;
// "" without a Cloud org or a trace.
export function cloudURL(cloud, traceId, spanId) {
  if (!cloud || !cloud.org || !traceId) return "";
  const base = (cloud.url || "https://dagger.cloud").replace(/\/+$/, "");
  return `${base}/${encodeURIComponent(cloud.org)}/traces/${encodeURIComponent(traceId)}` + (spanId ? "?span=" + encodeURIComponent(spanId) : "");
}

// cloudLink is a "view in Dagger Cloud" link to a trace (or span), or null
// if there is nowhere to link to.
export function cloudLink(cloud, traceId, spanId, label = "☁ Cloud", what = "") {
  const href = cloudURL(cloud, traceId, spanId);
  if (!href) return null;
  return el("a.cloud", { href, target: "_blank", rel: "noopener",
    title: "view in Dagger Cloud" + (what ? ": " + what : "") + " · trace " + traceId + (spanId ? " · span " + spanId : "") }, label);
}

// questionCard renders a question with its options as answer buttons and a
// free-text answer.
export function questionCard(q, { showWS = false, onAnswered } = {}) {
  const answered = q.answer !== undefined && q.answer !== null;
  const status = el("div.small.k");
  async function answer(text) {
    if (!text) return;
    status.textContent = "sending…";
    try {
      await api(`/v1/questions/${encodeURIComponent(q.id)}/answer`, { body: { answer: text } });
      status.textContent = "answered";
      onAnswered && onAnswered();
    } catch (e) {
      status.textContent = e.message;
    }
  }
  const input = el("input", { placeholder: "Write…", "aria-label": "answer " + q.id });
  input.addEventListener("keydown", (e) => { if (e.key === "Enter") answer(input.value.trim()); });
  return el("div.dcard" + (q.design ? ".owner" : "") + (answered ? ".answered" : ""), { "data-q": q.id },
    el("div.row",
      q.design ? el("span.yours", "yours · design") : null,
      el("span.small.k", [showWS ? q.ws : null, q.key, q.kind].filter(Boolean).join(" · ")),
      el("span.grow"),
      el("span.small.k", ago(q.askedAt))),
    el("div.q", q.text),
    q.closedAt
      ? el("div.small.k", "closed by the factory, unanswered")
      : answered
      ? el("div.small", el("span.k", "answered: "), answerText(q))
      : el("div.opts",
          (q.options || []).map((o) =>
            el("button.btn" + (o === q.recommended ? ".pri" : ""), { onclick: () => answer(withNote(o, input)), title: o === q.recommended ? "recommended" : null }, o)),
          input),
    status);
}

// withNote is the answer an option's button sends: the option, and on the
// lines after it what you wrote, as a note on your choice.
export function withNote(option, input) {
  const note = input.value.trim();
  return note ? option + "\n\n" + note : option;
}

// answerText is an answer as the owner meant it: a letter ("A") on its
// first line names an option, as the factory reads it.
export function answerText(q) {
  const [first, ...rest] = (q.answer || "").trim().split("\n");
  const a = first.trim();
  const i = /^[a-f]$/i.test(a) ? a.toLowerCase().charCodeAt(0) - 97 : -1;
  const opts = q.options || [];
  return (i >= 0 && i < opts.length ? `${opts[i]} (${a.toUpperCase()})` : a) + (rest.length ? "\n" + rest.join("\n") : "");
}

// noteCard renders an open QUESTION note: answering it writes a DECISION by
// you, which fab sends on to the agent holding on it.
export function noteCard(n, { onAnswered } = {}) {
  const status = el("div.small.k");
  async function answer(text) {
    if (!text) return;
    status.textContent = "sending…";
    try {
      const { steered, unblocked, ready, sentTo } = await api(`/v1/notes/${encodeURIComponent(n.id)}/answer`, { body: { answer: text } });
      const readyNow = ready || [];
      const others = (unblocked || []).filter((u) => !readyNow.includes(u));
      readyNow.forEach((id) => justReady.set(id, n.id));
      // The card stays, answered, saying where the answer went.
      card.classList.add("answered");
      card.dataset.answered = "1";
      card.querySelector(":scope > .lev")?.remove();
      opts.replaceWith(el("div.small", el("span.k", "you answered: "), "“" + text + "”"));
      const ids = (xs) => xs.flatMap((x, i) => [i ? ", " : "", el("a.mono", { href: scopeHref(x) }, x)]);
      status.className = "small";
      status.replaceChildren(...[
        steered && steered.length ? el("div", el("span.k", "steered into "), ...steered.flatMap((x, i) => [i ? ", " : "", el("a.mono", { href: wsHref(x) }, x)])) : null,
        readyNow.length ? el("div", el("span.st.done.nodot", "unblocked"), " ready to start: ", ...ids(readyNow)) : null,
        others.length ? el("div", el("span.k", "unblocked: "), ...ids(others)) : null,
        sentTo && sentTo.length ? el("div", el("span.k", "sent to "), sentTo.map(short).join(", ")) : null,
        el("div", el("a.k", { href: "#", onclick: (e) => { e.preventDefault(); delete card.dataset.answered; card.remove(); } }, "dismiss")),
      ].filter(Boolean));
      answered.unshift({ card, at: Date.now() });
      onAnswered && onAnswered();
    } catch (e) {
      status.textContent = e.message;
    }
  }
  const input = el("input", { placeholder: "Write…", "aria-label": "answer " + n.id });
  input.addEventListener("keydown", (e) => { if (e.key === "Enter") answer(input.value.trim()); });
  const scope = n.scope !== undefined ? n.scope : n.id.split("/").slice(0, -1).join("/");
  const where = n.labels.filter((l) => l.startsWith("pr:") || l.startsWith("repo:"));
  const opts = el("div.opts",
    n.options.map((o) => el("button.btn" + (o === n.recommended ? ".pri" : ""), { onclick: () => answer(withNote(o, input)), title: o === n.recommended ? "recommended" : null }, o)),
    input);
  const card = el("div.dcard" + (n.design ? ".owner" : ""), { "data-note": n.id },
    el("div.row",
      n.design ? el("span.yours", "yours · design") : el("span.st.idle.nodot", "engineering"),
      n.blocking ? el("span.st.err.nodot", { title: "its scope's work waits on the answer" }, "blocking") : null,
      scope ? el("a.small.mono", { href: scopeHref(scope), title: "the scope it lives in" }, scope) : null,
      el("span.small.k", [...where, "note"].join(" · ")),
      el("span.grow"),
      el("span.small.k", ago(n.createdAt))),
    el("div.q", n.text),
    el("div.small.k", el("span.mono", n.id), " · asked by " + n.by.toLowerCase(), " · ", deleteLink("note", n.id, { onDeleted: onAnswered })),
    opts,
    status);
  return card;
}

const decisionLabels = {
  deny: "Deny",
  once: "Allow once",
  session: "Allow for this session",
  forever: "Allow forever",
};

// How "Always allow this" may scope its rule, beyond the kind and subject
// (see RuleScopes in rules.go).
const ruleScopes = [
  { scope: "source", label: (r) => `module ${r.module} from its source, any version`, need: (r) => r.moduleRef },
  { scope: "function", label: (r) => `… and only its function ${r.function}`, need: (r) => r.function },
  { scope: "moduleRef", label: () => "… and only this exact version of it", need: (r) => r.moduleRef },
  { scope: "name", label: (r) => `any module named ${r.module}, from any source`, need: () => true },
];

// alwaysAllowEl is an approval card's "Always allow this": it shows the
// rule it would append to fab.toml (scoped as you pick) and, once you
// save it, answers "session"; prompts like it are answered by the rule
// from then on.
function alwaysAllowEl(p, card, status, onAnswered) {
  const url = `/v1/prompts/${encodeURIComponent(p.ws)}/${encodeURIComponent(p.id)}/rule`;
  const r = p.requester || {};
  const box = el("div.rulebox", { hidden: true });
  let scope = ""; // the server's default, until you pick
  async function preview() {
    try {
      const d = await api(url, { body: { scope } });
      scope = d.scope;
      box.replaceChildren(
        el("div.small", "Append to ", el("span.mono", d.path || "fab.toml"), ", and allow this for the session. Allow this kind and subject for:"),
        el("div.scopes", ruleScopes.filter((s) => s.need(r)).map((s) => el("label.small",
          el("input", { type: "radio", name: "scope-" + p.ws + "-" + p.id, value: s.scope, checked: s.scope === scope,
            onchange: () => { scope = s.scope; preview(); } }), " ", s.label(r)))),
        el("pre.toml", d.toml),
        el("div.opts",
          el("button.btn.pri", { onclick: save, "data-save-rule": "" }, "Save rule and allow"),
          el("button.btn", { onclick: () => { box.hidden = true; } }, "Cancel")));
      box.hidden = false;
    } catch (e) {
      status.textContent = e.message;
    }
  }
  async function save() {
    status.textContent = "saving the rule…";
    card.querySelectorAll("button").forEach((b) => { b.disabled = true; });
    try {
      const d = await api(url, { body: { scope, save: true } });
      box.hidden = true;
      status.textContent = d.error
        ? "rule “" + d.rule.name + "” saved, but: " + d.error
        : "rule “" + d.rule.name + "” saved; allowed for the session";
      card.classList.add("answered");
      onAnswered && onAnswered();
    } catch (e) {
      status.textContent = e.message;
      card.querySelectorAll("button").forEach((b) => { b.disabled = false; });
    }
  }
  return el("div.col-opts",
    el("div", el("a.small", { href: "#", "data-always-allow": "", title: "write a rule to fab.toml that answers prompts like this one",
      onclick: (e) => { e.preventDefault(); if (box.hidden) preview(); else box.hidden = true; } }, "Always allow this…")),
    box);
}

// requesterEl names who asks: the agent (a link to its transcript, via
// onAgent or the workstream page), its module and function.
function requesterEl(p, onAgent) {
  const r = p.requester || {};
  const parts = [];
  if (r.agentHandle || r.agentName) {
    const label = r.agentName ? r.agentName + (r.agentHandle ? " · " + short(r.agentHandle) : "") : short(r.agentHandle);
    const attrs = { title: r.agentHandle ? "agent " + r.agentHandle + ": its transcript" : "agent", "data-agent": r.agentHandle || "" };
    parts.push(el("span", "agent "), r.agentHandle
      ? el("a.mono", { ...attrs, href: wsHref(p.ws) + "?agent=" + encodeURIComponent(r.agentHandle),
          onclick: onAgent ? (e) => { e.preventDefault(); onAgent(r.agentHandle); } : null }, label)
      : el("b", attrs, label));
  }
  if (r.module) parts.push(parts.length ? " · " : "", "module ", el("b", { title: r.moduleRef || r.module }, r.module));
  if (r.function) parts.push(" · ", el("span.mono", r.function));
  return parts.length ? el("div.small.k", "asked by ", ...parts) : el("div.small.k", "asked by the session");
}

// promptKindEl is a prompt's kind as a tag: approvals by what they approve.
function promptKindEl(p) {
  const danger = p.approval && p.approval.danger;
  const what = p.type === "approval" ? (p.kind || "approval") : p.type + (p.kind && p.kind !== "prompt" && p.kind !== p.type ? " · " + p.kind : "");
  return el("span.st.nodot." + (danger ? "err" : p.type === "approval" ? "park" : "you"), what);
}

// promptCard renders a prompt queued in a workstream's session, answered
// per its type: yes/no, text, a secret, a choice (or other text, and
// notes), or an approval's decisions. Answering removes it, as its
// "removed" event does.
export function promptCard(p, { showWS = false, onAnswered, onAgent } = {}) {
  const status = el("div.small.k");
  const card = el("div.dcard.prompt" + (p.approval && p.approval.danger ? ".danger" : ""), { "data-prompt": p.id, "data-type": p.type });
  async function answer(body, what) {
    status.textContent = "sending…";
    card.querySelectorAll("button").forEach((b) => { b.disabled = true; });
    try {
      await api(`/v1/prompts/${encodeURIComponent(p.ws)}/${encodeURIComponent(p.id)}`, { body });
      status.textContent = "answered" + (what ? ": " + what : "");
      card.classList.add("answered");
      onAnswered && onAnswered();
    } catch (e) {
      status.textContent = e.message;
      card.querySelectorAll("button").forEach((b) => { b.disabled = false; });
    }
  }
  let controls;
  switch (p.type) {
    case "boolean": {
      const def = p.boolean ? p.boolean.default : null;
      controls = el("div.opts",
        el("button.btn" + (def === true ? ".pri" : ""), { onclick: () => answer({ boolean: true }, "yes"), title: def === true ? "the default" : null }, "Yes"),
        el("button.btn" + (def === false ? ".pri" : ""), { onclick: () => answer({ boolean: false }, "no"), title: def === false ? "the default" : null }, "No"));
      break;
    }
    case "string": {
      const s = p.string || {};
      const input = s.multiline
        ? el("textarea", { rows: 3, "aria-label": "answer" })
        : el("input", { "aria-label": "answer", placeholder: "Write…" });
      input.value = s.default || "";
      const send = () => answer({ string: input.value });
      if (!s.multiline) input.addEventListener("keydown", (e) => { if (e.key === "Enter") send(); });
      controls = el("div.opts", input, el("button.btn.pri", { onclick: send }, "Send"));
      break;
    }
    case "secret": {
      const multiline = p.secret && p.secret.multiline;
      const input = multiline
        ? el("textarea.secret", { rows: 3, autocomplete: "off", spellcheck: "false", "aria-label": "secret" })
        : el("input", { type: "password", autocomplete: "new-password", "aria-label": "secret", placeholder: "Secret…" });
      const send = () => { const v = input.value; input.value = ""; answer({ secret: v }, "sent, not kept"); };
      if (!multiline) input.addEventListener("keydown", (e) => { if (e.key === "Enter") send(); });
      controls = el("div.col-opts",
        el("div.opts", input, el("button.btn.pri", { onclick: send }, "Send")),
        el("div.small.k", "Sent to the session only: fab never stores or logs it."));
      break;
    }
    case "choice": {
      const c = p.choice || { choices: [] };
      const notes = c.allowNotes ? el("input", { placeholder: "Notes (optional)", "aria-label": "notes" }) : null;
      const withNotes = (choice) => (notes && notes.value.trim() ? { ...choice, notes: notes.value.trim() } : choice);
      const other = c.allowOther ? el("input", { placeholder: "Something else…", "aria-label": "other answer" }) : null;
      const sendOther = () => other.value.trim() && answer({ choice: withNotes({ other: other.value.trim() }) }, other.value.trim());
      if (other) other.addEventListener("keydown", (e) => { if (e.key === "Enter") sendOther(); });
      controls = el("div.col-opts",
        el("div.choices", (c.choices || []).map((o) => {
          const rec = o.id === c.recommended;
          const def = o.id === c.default;
          return el("button.btn.choice" + (rec ? ".pri" : ""), {
            onclick: () => answer({ choice: withNotes({ id: o.id }) }, o.label || o.id),
            title: [rec ? "recommended" : null, def ? "the default" : null].filter(Boolean).join(", ") || null,
          }, el("span", o.label || o.id, rec ? el("span.k", " · recommended") : null), o.description ? el("span.desc", o.description) : null);
        })),
        other ? el("div.opts", other, el("button.btn", { onclick: sendOther }, "Answer")) : null,
        notes ? el("div.opts", notes) : null);
      break;
    }
    case "approval": {
      const a = p.approval || { decisions: [] };
      const r = p.requester || {};
      const ruleable = !a.danger && r.module && (a.decisions || []).includes("session");
      controls = el("div.col-opts",
        el("div.opts", (a.decisions || []).map((d) =>
          el("button.btn" + (d === "deny" ? "" : a.danger ? ".dangerous" : d === "session" ? ".pri" : ""), {
            onclick: () => answer({ approval: d }, decisionLabels[d] || d),
            title: d === "forever" ? "fab remembers this grant (in fab.db) and allows the same request by this module in every session from now on" : null,
            "data-decision": d,
          }, decisionLabels[d] || d, d === "forever" ? el("span.k", " · remembered by fab") : null))),
        ruleable ? alwaysAllowEl(p, card, status, onAnswered) : null);
      break;
    }
    default:
      controls = el("div.small.k", "fab can't answer a " + p.type + " prompt.");
  }
  card.append(...[
    el("div.row",
      promptKindEl(p),
      showWS ? el("span.small.k", p.ws) : null,
      el("span.grow"),
      el("span.small.k", { title: p.createdAt }, ago(p.createdAt))),
    p.title ? el("div.q", p.title) : null,
    p.type === "approval"
      ? [
          el("div.q", (p.approval && p.approval.question) || p.message),
          p.approval && p.approval.subject ? el("div.subject.mono", p.approval.subject) : null,
          p.approval && p.approval.danger ? el("div.small.dangertext", "Destructive: fab never offers to remember this.") : null,
        ]
      : el("div" + (p.title ? ".msg-text" : ".q.msg-text"), p.message),
    requesterEl(p, onAgent),
    controls,
    p.traceId || p.spanId
      ? el("div.small.k.mono.ids", { title: `trace ${p.traceId || "?"} · span ${p.spanId || "?"}` },
          "trace " + (p.traceId || "?").slice(0, 12) + "… · span " + (p.spanId || "?"))
      : null,
    status].flat().filter(Boolean));
  return card;
}

// Cards you can type into are built once and reused on every reload while
// they are pending, so what you are typing into them survives the page's
// live updates. A card's key changes when what it shows does (a note's new
// revision, a question answered), which builds it anew. Answering a card
// forgets it too: a question reopened when its answer's step fails comes
// back under its old key, and must ask again, not say "answered".
const cards = new Map();
function cardFor(key, opts, build) {
  let card = cards.get(key);
  if (!card) {
    card = build({ ...opts, onAnswered: () => {
      cards.delete(key);
      opts && opts.onAnswered && opts.onAnswered();
    } });
    cards.set(key, card);
  }
  return card;
}

// promptCardFor is p's card, the same one on every reload while it is
// pending.
export function promptCardFor(p, opts) {
  return cardFor("prompt:" + p.ws + "/" + p.id, opts, (o) => promptCard(p, o));
}

// questionCardFor is q's card, the same one on every reload while it is
// open.
export function questionCardFor(q, opts) {
  return cardFor(["question", q.id, q.answer ?? "", q.closedAt || ""].join(":"), opts, (o) => questionCard(q, o));
}

// noteCardFor is n's card, the same one on every reload until the note is
// revised.
export function noteCardFor(n, opts) {
  return cardFor("note:" + n.id + "@" + n.rev, opts, (o) => noteCard(n, o));
}

// keepFocus runs render, which may move the field you are typing in (a
// reused card, re-parented by a reload): a moved node loses focus, so the
// field gets it back, with its caret where it was.
export function keepFocus(render) {
  const f = document.activeElement;
  const field = f && f.matches && f.matches("input, textarea") ? f : null;
  let sel = null;
  try { sel = field && field.selectionStart !== null ? [field.selectionStart, field.selectionEnd, field.selectionDirection] : null; } catch { /* no selection */ }
  try {
    return render();
  } finally {
    if (field && field.isConnected && document.activeElement !== field) {
      field.focus({ preventScroll: true });
      try { if (sel) field.setSelectionRange(...sel); } catch { /* no selection */ }
    }
  }
}

// promptLine is a resolved prompt, for the workstream page's history.
export function promptLine(p) {
  const what = p.type === "approval" ? (p.approval && p.approval.subject) || p.message : p.title || p.message;
  return el("div.small",
    promptKindEl(p), " ", clip(what, 120), " ",
    el("span.k", "→ " + resolutionText(p)));
}

function resolutionText(d) {
  const reason = d.resolution || d.reason;
  if (reason === "answered") {
    const by = d.answeredBy !== undefined ? d.answeredBy : d.by;
    const who = by === "you" ? "you answered" : by === "fab" ? "auto-answered" : "answered outside fab";
    return who + (d.answer ? " “" + d.answer + "”" : "") + (by === "fab" && d.why ? " by " + d.why : "");
  }
  return (reason || "gone") + (d.why ? ": " + d.why : "");
}

// Deleting what should never have existed: a note, a workstream or a scope.
// The dialog shows the preview (DELETE ...?preview=1): exactly what goes,
// what refers to it from outside, and what GitHub has of it, which is
// touched only if you tick it. A workstream or scope is confirmed by typing
// its path. If the set changed since the preview, fab refuses and the
// dialog shows the new one.
const deleteURLs = { note: "/v1/notes/", workstream: "/v1/workstreams/", scope: "/v1/scopes/" };

// deleteLink is a small "delete…" link that opens the dialog.
export function deleteLink(kind, root, opts = {}) {
  return el("a.small.del-link", { href: "#", title: `delete this ${kind}: a preview first`, "data-delete": kind + ":" + root,
    onclick: (e) => { e.preventDefault(); e.stopPropagation(); deleteDialog(kind, root, opts); } }, opts.label || "delete…");
}

function plural(n, one, many) {
  return n + " " + (n === 1 ? one : many || one + "s");
}

// deleteDialog opens the deletion dialog for kind ("note", "workstream" or
// "scope") at root; onDeleted(result) runs once it is gone.
export function deleteDialog(kind, root, { onDeleted } = {}) {
  const url = deleteURLs[kind] + encodeURIComponent(root);
  const dlg = el("dialog.del", { "aria-label": `delete ${kind} ${root}` });
  const body = el("div.del-body", el("div.small.k", "Reading what would go…"));
  const status = el("div.small.k.del-status");
  const close = () => { dlg.close(); dlg.remove(); };
  dlg.append(
    el("div.del-head", el("b", "Delete " + kind + " "), el("span.mono", root), el("span.grow"),
      el("button.copy", { onclick: close, title: "close", "aria-label": "close" }, "✕")),
    body, status);
  dlg.addEventListener("cancel", (e) => { e.preventDefault(); close(); });
  document.body.append(dlg);
  dlg.showModal();

  async function preview(note) {
    try {
      const { preview: p } = await api(url + "?preview=1", { method: "DELETE", body: {} });
      render(p, note);
    } catch (e) {
      body.replaceChildren(el("div.err-banner", e.message), el("div.opts", el("button.btn", { onclick: close }, "Close")));
    }
  }

  function render(p, note) {
    const c = p.counts;
    const sec = (title, n, ...rows) => n ? el("div.del-sec", el("h6.h", el("span", title), el("span", n)), ...rows) : null;
    const gh = p.github || { pulls: [], branches: [] };
    const closable = gh.pulls.filter((x) => x.closable);
    const deletable = gh.branches.filter((b) => b.deletable);
    const closeBox = el("input", { type: "checkbox", "data-opt": "closeDraftPRs", disabled: !gh.checked || !closable.length });
    const branchBox = el("input", { type: "checkbox", "data-opt": "deleteBranches", disabled: !gh.checked || !deletable.length });
    const typed = kind === "note" ? null : el("input.mono", { placeholder: root, "aria-label": "type the path to confirm", autocomplete: "off", spellcheck: "false" });
    const go = el("button.btn.dangerous", { "data-confirm-delete": "", disabled: !!typed }, "Delete " + kind);
    if (typed) typed.addEventListener("input", () => { go.disabled = typed.value.trim() !== root; });
    go.onclick = () => run(p, { closeDraftPRs: closeBox.checked, deleteBranches: branchBox.checked });

    const summary = [
      c.notes ? plural(c.notes, "note") + ` (${plural(c.revisions, "revision")})` : null,
      c.workstreams ? plural(c.workstreams, "workstream") : null,
      c.agents ? plural(c.agents, "agent") : null,
      c.prompts ? plural(c.prompts, "prompt") : null,
      c.questions ? plural(c.questions, "question") : null,
      c.events || c.steps ? `${plural(c.events, "event")} · ${plural(c.steps, "step")}` : null,
      c.feed ? plural(c.feed, "log entry", "log entries") : null,
      c.files ? plural(c.files, "file") : null,
      c.grants ? plural(c.grants, "grant") : null,
      c.rules ? plural(c.rules, "fab.toml rule") : null,
    ].filter(Boolean).join(" · ");
    body.replaceChildren(...[
      note ? el("div.err-banner", note) : null,
      el("div", el("b", "This goes for good: "), summary || "nothing", el("span.k", ". No undo, no trash: only a line in the log says it happened.")),
      sec("Notes, with every revision", p.notes.length, el("div.del-list", p.notes.map((n) => el("div.del-row",
        el("span.mono", n.id), " ", el("span.st.nodot.q", n.kind.toLowerCase() + (n.status !== "OPEN" ? " · " + n.status.toLowerCase() : "")),
        n.workstream ? [" ", el("span.st.nodot.work", "workstream")] : null,
        el("span.k", ` ${plural(n.revisions, "rev")} · `), clip(n.title, 90))))),
      sec("Workstreams, stopped first", p.workstreams.length, ...p.workstreams.map((w) => el("div.del-ws",
        el("div", el("span.mono", w.id), " ", phaseTag(w.phase), " ", clip(w.title, 80)),
        el("ul.small",
          w.stepping ? el("li", el("b", "a step is running: "), "it is cancelled") : null,
          w.held ? el("li", el("b", "its session is held: "), "it is released (the session ends)") : el("li.k", plural(w.sessions, "session") + " recorded, none held"),
          w.agents.length ? el("li", plural(w.agents.length, "agent") + ": ", w.agents.flatMap((a, i) => [i ? ", " : "",
            el("span.mono", { title: a.handle }, short(a.handle)), " ", el("span.k", a.role), " ", stateTag(a.state), a.live ? el("b", " stopped first") : null])) : null,
          w.prompts ? el("li", plural(w.prompts, "prompt"), w.pendingPrompts.length ? el("b", ` (${w.pendingPrompts.length} pending: cancelled)`) : null) : null,
          w.questions ? el("li", plural(w.questions, "question") + (w.openQuestions ? ` (${w.openQuestions} open)` : "")) : null,
          el("li", `${plural(w.events, "event")} · ${plural(w.steps, "step")} · ${plural(w.feed, "log entry", "log entries")}`),
          w.reports.length ? el("li", "reports: " + w.reports.join(", ")) : null,
          w.files.length ? el("li", plural(w.files.length, "file") + " under $FAB_HOME:", el("div.del-list", w.files.map((f) => el("div.mono", f)))) : null)))),
      sec("Forever grants only it used", p.grants.length, el("div.del-list", p.grants.map((g) => el("div.del-row",
        el("span.mono", g.subject || g.persistentKey), el("span.k", " · " + [g.kind, g.module].filter(Boolean).join(" · ")))))),
      sec("fab.toml rules only its branches match", p.rules.length, el("div.del-list", p.rules.map((r) => el("div.del-row",
        el("b", r.name), el("span.k", " · " + r.kind + " · "), el("span.mono", [].concat(r.subject || []).join(", ")))))),
      sec("Referring to it from outside", p.blockedBy.length + p.labelled.length + (p.quotes || []).length, el("div.del-list",
        p.blockedBy.map((ref) => el("div.del-row", el("span.mono", ref.id), " waits on ", el("span.mono", ref.drops.join(", ")), el("span.k", ": loses that edge"))),
        p.labelled.map((ref) => el("div.del-row", el("span.mono", ref.id), el("span.k", " loses its label "), el("span.mono", ref.label))),
        (p.quotes || []).map((q) => el("div.del-row", q.via === "steer" ? ["the steer into ", el("span.mono", q.ws)] : ["the message to an agent", q.ws ? [" of ", el("span.mono", q.ws)] : ""],
          " answering ", el("span.mono", q.note), el("span.k", ": loses the question and the answer"))))),
      p.workstreams.length ? el("div.del-sec",
        el("h6.h", el("span", "On GitHub"), el("span", gh.checked ? "as GitHub has it now" : "as fab recorded it")),
        gh.error ? el("div.small.dangertext", gh.error) : null,
        gh.pulls.length || gh.branches.length ? el("div.del-list",
          gh.pulls.map((x) => el("div.del-row", x.url ? el("a", { href: x.url, target: "_blank", rel: "noopener" }, x.repo + "#" + x.number) : el("span", x.repo + "#" + x.number),
            " ", el("span.st.nodot." + (x.state === "MERGED" ? "park" : x.state === "OPEN" ? "work" : "q"), x.state.toLowerCase() + (x.draft ? " · draft" : "")),
            " ", el("span.mono.k", x.branch))),
          gh.branches.map((b) => el("div.del-row", el("span.mono", b.name), " ",
            b.deletable ? el("span.st.nodot.q", "can go") : el("span.st.nodot.done", "kept"), b.why ? el("span.k", " " + b.why) : null)))
          : el("div.small.k", "No branches or pull requests."),
        el("div.small", el("b", "Nothing changes on GitHub unless you tick it:")),
        el("label.small", closeBox, ` Close its open draft pull requests (${closable.length})`),
        el("label.small", branchBox, ` Delete its fab/ branches (${deletable.length}); never one with an open non-draft or merged pull request`)) : null,
      el("div.del-confirm",
        typed ? el("label.small", "Type ", el("span.mono", root), " to confirm:") : null,
        el("div.opts", typed, go, el("button.btn", { onclick: close }, "Cancel")))].filter(Boolean));
    if (typed) typed.focus();
  }

  async function run(p, o) {
    body.querySelectorAll("button, input").forEach((b) => { b.disabled = true; });
    status.textContent = p.workstreams.length ? "Stopping what it runs, then deleting…" : "Deleting…";
    try {
      const { result } = await api(url, { method: "DELETE", body: { token: p.token, ...o } });
      const d = result.deleted.counts;
      status.textContent = "";
      body.replaceChildren(...[
        el("div", el("b", "Deleted. "), [plural(d.notes, "note"), d.workstreams ? plural(d.workstreams, "workstream") : null, d.files ? plural(d.files, "file") : null,
          d.references ? plural(d.references, "note") + " outside rewritten" : null].filter(Boolean).join(" · ")),
        result.closed.length ? el("div.small", "Closed on GitHub: " + result.closed.map((x) => x.repo + "#" + x.number).join(", ")) : null,
        result.deletedBranches.length ? el("div.small", "Deleted branches: " + result.deletedBranches.map((b) => b.name).join(", ")) : null,
        result.errors.length ? el("div.err-banner", result.errors.join("\n")) : null,
        el("div.opts", el("button.btn.pri", { onclick: () => { close(); onDeleted && onDeleted(result); }, "data-deleted": "" }, "Done"))].filter(Boolean));
    } catch (e) {
      status.textContent = "";
      if (e.data && e.data.preview) {
        render(e.data.preview, "It changed since this preview, so nothing was deleted. Here is what would go now.");
      } else {
        body.querySelectorAll("button, input").forEach((b) => { b.disabled = false; });
        status.textContent = e.message;
      }
    }
  }
  preview();
  return dlg;
}

// live keeps a page current: it reloads on every feed event (debounced) and
// shows the stream's health in the indicator.
export function live(indicator, reload, ws) {
  let timer = null;
  const kick = () => { clearTimeout(timer); timer = setTimeout(reload, 150); };
  const src = new EventSource("/v1/events" + (ws ? "?ws=" + encodeURIComponent(ws) : ""));
  src.onopen = () => { indicator.className = "live on"; indicator.textContent = "live"; };
  src.onerror = () => { indicator.className = "live"; indicator.textContent = "reconnecting"; };
  src.onmessage = kick;
  for (const t of ["workstream.created", "workstream.error", "event", "step", "step.refused", "transition",
    "agent.added", "agent.state", "agent.sent", "agent.paused", "agent.stopped", "question.asked", "question.answered", "question.closed",
    "question.reopened", "report.added", "note", "note.recorded", "note.answered", "note.ready", "note.relay-failed",
    "prompt.added", "prompt.removed", "deleted"]) {
    src.addEventListener(t, kick);
  }
  setInterval(reload, 30000); // keep "ago" fresh
  return src;
}

// describe renders a feed entry as a line of the event log.
export function describe(e) {
  const d = e.data || {};
  switch (e.type) {
    case "workstream.created": return ["Workstream created: ", el("b", d.title)];
    case "workstream.error": return d.error ? el("span.k", "error: " + d.error) : "error cleared";
    case "event": {
      const b = d.body || {};
      const extra = b.kind === "agent-settled" ? ` ${short(b.handle || "")} ${b.state || ""}`
        : b.kind === "answered" ? ` ${b.question}: “${b.answer}”`
        : b.kind === "steer" ? ` “${b.text}”` : "";
      return ["event #" + d.seq + " ", el("b", b.kind), extra];
    }
    case "step": return ["stepped event #" + d.event + " (" + d.kind + "), now in ", el("b", d.phase)];
    case "step.refused": return [el("span.st.err.nodot", "refused"), " event #" + d.event + " (" + d.kind + "): " + d.error];
    case "transition": return [el("b", d.from), " → ", el("b", d.to), d.reason ? el("span.k", " · " + d.reason) : null];
    case "agent.added": return ["spawned ", el("b", role(d)), " ", el("span.mono.k", short(d.handle))];
    case "agent.state": return [el("span.mono", short(d.handle)), " ", stateTag(d.state), d.error ? el("span.k", " " + d.error) : null];
    case "agent.sent": return [(d.by || "you") + " → ", el("span.mono", short(d.handle)), (d.ref ? " " + d.ref : "") + (d.resume ? " (resumed)" : "") + ": “" + d.text + "”"];
    case "agent.paused": return [(d.by || "you") + " paused ", el("span.mono", short(d.handle))];
    case "agent.stopped": return [(d.by || "you") + " stopped ", el("span.mono", short(d.handle))];
    case "question.asked": return ["asked ", el("b", d.key), d.kind ? el("span.k", " (" + d.kind + ")") : null, ": " + d.text];
    case "question.answered": return ["answered ", el("b", d.key), ": “" + d.answer + "”"];
    case "question.closed": return ["closed ", el("b", d.key), el("span.k", " unanswered")];
    case "question.reopened": return ["reopened ", el("b", d.key), el("span.k", ": the answer's step failed")];
    case "report.added": return ["report ", el("a", { href: d.url, target: "_blank" }, d.name)];
    case "note": return [el("span.k", "note: "), typeof d === "string" ? d : JSON.stringify(d)];
    case "note.recorded": return [el("b", d.kind), " ", el("span.mono", d.id), " " + d.status.toLowerCase() + " by " + d.by.toLowerCase() + ": " + d.text];
    case "note.answered": return ["you decided ", el("span.mono", d.id), ": “" + d.text + "”"];
    case "note.ready": return readyLine(d);
    case "note.relay-failed": return [el("span.st.err.nodot", "not sent"), " answer to ", el("span.mono", d.note), " → " + short(d.handle) + ": " + d.error];
    case "prompt.added": return [promptKindEl(d), " ", d.agent ? el("span.mono", short(d.agent)) : "the session", " asks: ",
      clip(d.subject || d.title || d.message, 160)];
    case "prompt.removed": return [promptKindEl(d), " prompt ", el("span.mono.k", d.id), ": " + resolutionText(d)];
    case "deleted": return ["deleted ", d.kind, " ", el("span.mono", d.root), el("span.k", ` (${(d.counts && d.counts.notes) || 0} notes, ${(d.counts && d.counts.workstreams) || 0} workstreams)`)];
  }
  return JSON.stringify(d);
}
