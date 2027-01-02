// Transport and projection of untrusted wire data. Only Part values cross
// the Markdown boundary; never HTML, tag names for Element, or attributes.
const md = globalThis.markdownit({html: false});
const node = (kind, value = '', kids = []) => ({kind, value, kids});
const encode = encodeURIComponent;
function segment(name) {
  if (!name || name === '.' || name === '..') throw Error('Invalid name');
  return encode(name);
}
function destination(raw) {
  try {
    if (!raw || /[\\\s]/.test(raw) || raw.startsWith('//')) return null;
    const u = new URL(raw, location.origin + '/');
    if (!['http:', 'https:'].includes(u.protocol) || u.username || u.password) return null;
    if (u.origin !== location.origin) return /^https?:\/\//i.test(raw) ? u.href : null;
    const path = decodeURIComponent(u.pathname);
    if (/[\\\x00-\x1f]|\/\/|\/(?:\.|\.\.)(?:\/|$)/.test(path)) return null;
    if (/^\/v1(?:\/|$)/.test(path)) return null;
    if (/^\/r(?:\/|$)/.test(path) && !/^\/r\/[\w./-]+\/report\.html$/.test(path)) return null;
    const thread = /^\/conversations\/([^/]+)$/.exec(u.pathname);
    if (thread) {
      const turn = u.searchParams.get('turn');
      return '?page=conversations&thread=' + segment(decodeURIComponent(thread[1])) + (/^\d+$/.test(turn) ? '&turn=' + turn : '');
    }
    return u.pathname + u.search + u.hash;
  } catch { return null; }
}
function mentioned(text, refs) {
  if (!refs?.size) return [node('text', text)];
  const out = [];
  let start = 0;
  for (const m of text.matchAll(/(?:[a-zA-Z][\w+.-]*:)?\/\/\S+|[\w./~\u0080-\uFFFF-]+/g)) {
    const token = m[0].replace(/\.+$/, '');
    const ref = refs.get(token);
    if (!ref) continue;
    if (start < m.index) out.push(node('text', text.slice(start, m.index)));
    const href = ref.phase ? '/ws/' + ref.path.split('/').map(encode).join('/') :
      (ref.kind === 'scope' ? '/notes?scope=' : '/notes#note=') + encode(ref.path);
    out.push({...node('mention', destination(href) || '/notes', [node('text', token)]),
      objectKind: ref.kind || '', phase: ref.phase || '',
      label: ref.phase ? `Workstream /${ref.path} · ${ref.phase} at last read` : `${ref.kind || 'Note'} /${ref.path}`});
    start = m.index + token.length;
  }
  if (start < text.length) out.push(node('text', text.slice(start)));
  return out;
}
function parse(source, refs) {
  const root = node('root'), stack = [root];
  let links = 0;
  function walk(tokens) {
    for (const t of tokens) {
      if (t.hidden) continue;
      const out = stack.at(-1).kids;
      if (t.type === 'inline') { walk(t.children); continue; }
      if (t.nesting === -1) { if (t.tag === 'a') links--; stack.pop(); continue; }
      if (t.nesting === 1) {
        const n = node(t.tag);
        if (t.tag === 'a') {
          const href = !links && destination(t.attrGet('href'));
          links++;
          n.kind = !href ? 'span' : href.startsWith('http') || href.startsWith('/r/') ? 'a' : 'inside';
          n.value = href || '';
        }
        if (t.tag === 'ol') {
          const start = String(t.attrGet('start') ?? 1);
          if (!/^\d{1,9}$/.test(start)) throw Error('Invalid list start');
          n.start = Number(start);
        }
        out.push(n); stack.push(n); continue;
      }
      switch (t.type) {
        case 'text': out.push(...mentioned(t.content, !links && refs)); break;
        case 'image': out.push(node('text', t.content)); break;
        case 'softbreak': out.push(node('text', '\n')); break;
        case 'code_inline': out.push(node('code', '', mentioned(t.content, !links && refs))); break;
        case 'fence': case 'code_block': out.push(node('pre', t.content)); break;
        case 'hr': case 'hardbreak': out.push(node(t.tag)); break;
        default: throw Error('Unsupported token');
      }
    }
  }
  try {
    walk(md.parse(source, {}));
    if (root.kids.length) return root.kids;
  } catch { /* Preserve the source on parse failure. */ }
  return [node('literal', source)];
}

function block(b, refs, match) {
  const a = b.activity || {};
  const label = [b.toolName || b.kind, b.errored && 'Error', a.verb, a.path].filter(Boolean).join(' · ');
  const args = typeof b.arguments === 'string' ? b.arguments : JSON.stringify(b.arguments);
  const text = b.kind === 'TEXT' ? b.text || '' : [b.toolName, args, b.text].filter(Boolean).join('\n');
  const i = match ? text.indexOf(match) : -1;
  const parts = i >= 0 ? [node('literal', '', [node('text', text.slice(0, i)), node('mark', match), node('text', text.slice(i + match.length))])] :
    b.kind === 'TEXT' ? parse(text, refs) : [node('pre', text)];
  return {kind: b.kind, label, parts, path: a.path, proposal: a.proposal, question: a.question, later: a.later, matched: i >= 0};
}
const images = xs => (xs || []).flatMap((x, i) => typeof x.id === 'string' && /^[\w-]+$/.test(x.id)
  ? [{src: '/v1/images/' + x.id, caption: x.caption, label: `${i + 1} · ${x.caption}`}] : []);
const get = async path => {
  const r = await fetch('/v1/' + path, {mode: 'same-origin', redirect: 'error', cache: 'no-store', signal: AbortSignal.timeout(20000)});
  if (!r.ok) { await r.body?.cancel(); throw Error(`Read failed (${r.status})`); }
  return r.json();
};
export async function list() { return (await get('conversations')).conversations; }
export async function search({query, path, activity, offset}) {
  const params = new URLSearchParams({offset});
  if (path) params.set('path', path); else params.set('q', query);
  if (activity) params.set('activity', 'true');
  return get('conversations/search?' + params);
}
export async function related({name}) {
  const d = await get('conversations/' + segment(name) + '/related');
  return [...d.related || [], ...d.workstreams || []];
}
export async function recorded({path}) {
  const {note, history = []} = await get('notes/' + segment(path));
  if (note.id !== path || !['QUESTION', 'DECISION'].includes(note.kind)) throw Error('Question unavailable');
  const current = {id: note.id, rev: note.rev, createdAt: note.createdAt, kind: note.kind, status: note.status};
  if (note.kind === 'QUESTION') return {...current, parts: parse(note.text), images: images(note.images),
    options: note.options, recommended: note.recommended};

  // Only the head has NoteView context. For a later edit find the last
  // adjacent question → decision pair in this instance's stored history.
  const answer = (r, question) => ({...current, answerRev: r.rev, answer: r.text,
    parts: parse(question), images: images(r.images)});
  if (note.answeredQuestion) return answer(note, note.answeredQuestion);
  const same = r => r.id === path && r.createdAt === note.createdAt;
  for (let i = history.length - 1; i > 0; i--) {
    const r = history[i], q = history[i - 1];
    if (r.rev < note.rev && same(r) && same(q) && r.kind === 'DECISION' &&
        q.rev + 1 === r.rev && q.kind === 'QUESTION' && q.status === 'OPEN') return answer(r, q.text);
  }
  return {...current, parts: []};
}

export async function detail({name, omit, turn, message, followup, block: selected, match, slots}) {
  const q = new URLSearchParams();
  if (slots.length) q.set('slots', slots.join(','));
  if (omit >= 0) q.set('omit', omit);
  if (turn > 0) q.set('turn', turn);
  if (message >= 0) q.set('message', message);
  if (followup > 0) q.set('followup', followup);
  const d = await get('conversations/' + segment(name) + (q.size ? '?' + q : ''));
  if (d.conversation.id !== name) throw Error('Received a different conversation');
  return project(d, message, followup, selected, match);
}

export function receipt({body, message, followup, block, match}) {
  return project(JSON.parse(body), message, followup, block, match);
}

function project(d, message, followup, selected, match) {
  const name = d.conversation.id;
  const o = d.omitted || {}, refs = new Map();
  for (const r of d.related || []) for (const token of r.mentions || []) refs.set(token, r);
  let number = o.turns || 0, sends = o.followups || 0, base = o.committed || 0;
  const lines = d.messages.map((m, i) => {
    const opener = !!m.turnState, summary = m.role === 'SUMMARY';
    const result = m.blocks?.some(b => b.kind === 'TOOL_RESULT');
    const mine = m.role === 'USER' && !result && !m.event;
    const receipt = !!m.sendState && m.sendState !== 'confirmed';
    if (!receipt) base++;
    if (opener) number++;
    if (m.sendState) sends++;
    const index = (o.messages || 0) + i - (i ? 0 : o.gap || 0);
    const hit = m.sendState ? followup === sends : !followup && message === index;
    const id = m.sendState ? `send-${sends}` : `row-${index}`;
    if (m.role === 'SYSTEM') return null;
    let author = m.event ? 'Fab' : mine ? 'You' : summary ? 'Context compacted' : result ? 'Tool result' : 'Chief';
    if (m.ref) author += ' · ' + m.ref;
    if (m.sendState) author += ' · ' + m.sendState;
    if (['failed','interrupted'].includes(m.turnState)) author += ' · ' + m.turnState;
    const blocks = summary ? [] : m.blocks?.length ? m.blocks : [{kind: 'TEXT', text: m.text}];
    return {id, turn: number, turnLabel: `Turn ${number}`, turnId: `turn-${number}`, opener, author, receipt, sendIndex: m.sendIndex, images: images(m.images),
      href: opener ? `?page=conversations&thread=${encode(name)}&turn=${number}` : '',
      style: 'chat-message' + (receipt ? '' : ` committed-${base - 1}`) + (m.event ? ' fab-event' : mine ? ' mine' : summary ? ' muted' : ''),
      blocks: blocks.map((b, j) => block(b, refs, hit && j === selected && match))};
  }).filter(Boolean);
  const proposals = (d.proposals || []).map((p, slot) => {
    const content = p.steer || p.note;
    return {slot: Number.isSafeInteger(p.slot) && p.slot >= 0 ? p.slot : -1 - slot, version: p.version, state: p.state, turns: p.turns || [], earlier: p.earlier,
      kind: p.operation || p.note.kind, path: p.steer?.workstream || p.note.id,
      createdAt: p.note.createdAt, rev: p.note.rev, options: p.note.options, recommended: p.note.recommended,
      parts: parse([content.text, p.move?.to, p.reason].filter(Boolean).join('\n\n'), refs),
      images: images(content.images), unread: p.state === 'pending' && p.seen !== p.version};
  });
  const cards = [];
  for (const w of d.watches || []) {
    cards.push({kind: 'watch', ended: w.ended, turn: w.turn, title: 'Watch · ' + (w.ended || 'active'), path: w.workstream, text: w.reason, to: w.delivered});
    for (const r of w.returns || []) cards.push({kind: 'phase', turn: r.turn, title: r.phase, path: w.workstream, text: r.label, to: w.turn});
  }
  for (const g of d.grants || []) for (const a of g.actions || []) {
    cards.push({kind: 'grant', turn: a.turn, title: `Keep going · ${a.verb} ${a.target || ''}`, path: a.workstream, text: a.reason || ''});
  }
  // Older replies without a durable slot can still be read, not acted on.
  const drafts = (d.proposals || []).filter(p => Number.isSafeInteger(p.slot) && p.slot >= 0);
  const watches = (d.watches || []).filter(w => Number.isSafeInteger(w.id) && w.id > 0);
  return {thread: d.conversation, lines, turn: number, base, sends, omitted: o, related: [...d.related || [], ...d.workstreams || []],
    proposals, drafts, watches, cards, error: d.error};
}

// One attempt, no Last-Event-ID. Every frame is a complete replacement.
export async function live({name}, {signal, opened, push}) {
  const r = await fetch('/v1/conversations/' + segment(name) + '/live', {signal, redirect: 'error', cache: 'no-store'});
  if (r.status === 204) return 'ended';
  if (!r.ok || !r.headers.get('content-type')?.startsWith('text/event-stream')) {
    await r.body?.cancel(); throw Error('No reply stream');
  }
  opened();
  const reader = r.body.pipeThrough(new TextDecoderStream('utf-8', {fatal: true})).getReader();
  let buf = '';
  try {
    while (!signal.aborted) {
      const {done, value} = await reader.read();
      if (done) return;
      buf += value;
      let i;
      while ((i = buf.indexOf('\n\n')) >= 0) {
        const raw = buf.slice(0, i); buf = buf.slice(i + 2);
        if (!raw.startsWith('data: ')) continue;
        const frame = JSON.parse(raw.slice(6));
        if (frame === null) return 'ended';
        const c = frame.compaction;
        if (!Number.isSafeInteger(frame.base) || frame.base < 0) throw Error('Invalid base');
        const compacting = c ? `Compacting · ${c.mode || 'auto'} · ${c.before || 0} tokens · ${c.seconds}s` : '';
        if (!await push(JSON.stringify({base: frame.base, tools: frame.tools, blocks: frame.blocks.map(b => block(b)), compacting}))) return;
      }
      if (buf.length > 4 * 1024 * 1024) throw Error('Oversized preview');
    }
  } finally { await reader.cancel(); }
}
