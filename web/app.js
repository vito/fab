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
  if (!resp.ok) throw new Error((data && data.error) || resp.status + " " + text);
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
    return el("a.chip." + (merged ? "merged" : closed ? "planned" : "open"), { href: pr.url, target: "_blank", title: `${pr.branch || ""} · ${what}` },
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
    case "question.answered": {
      const q = questions[d.key];
      return ["you answered ", el("b", d.key), ": “" + (q ? answerText({ answer: d.answer, options: q.options }) : d.answer) + "”"];
    }
  }
  return describe(e);
}

function clip(s, n) {
  s = String(s || "");
  return s.length > n ? s.slice(0, n) + "…" : s;
}

export function role(a) {
  return [a.role || "agent", a.unit].filter(Boolean).join(" ");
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
            el("button.btn" + (o === q.recommended ? ".pri" : ""), { onclick: () => answer(o), title: o === q.recommended ? "recommended" : null }, o)),
          input),
    status);
}

// answerText is an answer as the owner meant it: a letter ("A") names an
// option, as the factory reads it.
export function answerText(q) {
  const a = (q.answer || "").trim();
  const i = /^[a-f]$/i.test(a) ? a.toLowerCase().charCodeAt(0) - 97 : -1;
  const opts = q.options || [];
  return i >= 0 && i < opts.length ? `${opts[i]} (${a.toUpperCase()})` : a;
}

// noteCard renders an open QUESTION note: answering it writes a DECISION by
// you, which fab sends on to the agent holding on it.
export function noteCard(n, { onAnswered } = {}) {
  const status = el("div.small.k");
  async function answer(text) {
    if (!text) return;
    status.textContent = "sending…";
    try {
      const { steered, sentTo } = await api(`/v1/notes/${encodeURIComponent(n.id)}/answer`, { body: { answer: text } });
      status.textContent = steered ? "answered; steered into " + steered
        : sentTo.length ? "answered; sent to " + sentTo.map(short).join(", ") : "answered";
      onAnswered && onAnswered();
    } catch (e) {
      status.textContent = e.message;
    }
  }
  const input = el("input", { placeholder: "Write…", "aria-label": "answer " + n.id });
  input.addEventListener("keydown", (e) => { if (e.key === "Enter") answer(input.value.trim()); });
  const where = n.labels.filter((l) => l.startsWith("ws:") || l.startsWith("pr:")).map((l) => l.replace(/^ws:/, ""));
  return el("div.dcard" + (n.design ? ".owner" : ""), { "data-note": n.id },
    el("div.row",
      n.design ? el("span.yours", "yours · design") : el("span.st.idle.nodot", "engineering"),
      el("span.small.k", [...where, "note"].join(" · ")),
      el("span.grow"),
      el("span.small.k", ago(n.createdAt))),
    el("div.q", n.text),
    el("div.small.k", el("span.mono", n.id), " · asked by " + n.by.toLowerCase()),
    el("div.opts",
      n.options.map((o) => el("button.btn" + (o === n.recommended ? ".pri" : ""), { onclick: () => answer(o), title: o === n.recommended ? "recommended" : null }, o)),
      input),
    status);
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
    "agent.added", "agent.state", "agent.sent", "question.asked", "question.answered", "question.closed",
    "question.reopened", "report.added", "note", "note.recorded", "note.answered", "note.relay-failed"]) {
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
    case "question.asked": return ["asked ", el("b", d.key), d.kind ? el("span.k", " (" + d.kind + ")") : null, ": " + d.text];
    case "question.answered": return ["answered ", el("b", d.key), ": “" + d.answer + "”"];
    case "question.closed": return ["closed ", el("b", d.key), el("span.k", " unanswered")];
    case "question.reopened": return ["reopened ", el("b", d.key), el("span.k", ": the answer's step failed")];
    case "report.added": return ["report ", el("a", { href: d.url, target: "_blank" }, d.name)];
    case "note": return [el("span.k", "note: "), typeof d === "string" ? d : JSON.stringify(d)];
    case "note.recorded": return [el("b", d.kind), " ", el("span.mono", d.id), " " + d.status.toLowerCase() + " by " + d.by.toLowerCase() + ": " + d.text];
    case "note.answered": return ["you decided ", el("span.mono", d.id), ": “" + d.text + "”"];
    case "note.relay-failed": return [el("span.st.err.nodot", "not sent"), " answer to ", el("span.mono", d.note), " → " + short(d.handle) + ": " + d.error];
  }
  return JSON.stringify(d);
}
