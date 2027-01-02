async function get(path) {
  const r = await fetch('/v1/' + path, {signal: AbortSignal.timeout(5000), cache: 'no-store'});
  if (!r.ok) {
    await r.body?.cancel();
    throw Error(`${path}: ${r.status}`);
  }
  return r.json();
}

const local = new Intl.DateTimeFormat(undefined, {month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit'});
const stamp = at => at ? local.format(new Date(at)) : '';

// Read the clock with the snapshot. The regular refresh updates ages
// without a second timer, or calling out to the host during a render.
function age(now, at) {
  if (!at) return '';
  const seconds = Math.floor((now - Date.parse(at)) / 1000);
  if (seconds < 10) return 'just now';
  if (seconds < 60) return `${seconds}s ago`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)}h ago`;
  return `${Math.floor(seconds / 86400)}d ago`;
}

export async function activity() {
  const rows = await get('activity?live=1');
  return rows.map(e => ({...e, when: stamp(e.at)}));
}

// Preserve raw creation times, including work that finished after selection.
const identities = rows => Object.fromEntries(rows.map(w => [w.id, w.createdAt ?? '']));
export async function recipients() {
  return identities((await get('workstreams')).workstreams);
}

// One answer per refresh. A failed GET must not leave three siblings running
// past completion. There is no common database version across the answers.
export async function read() {
  const results = await Promise.allSettled([get('workstreams'), get('needs'), get('ready'), activity()]);
  const [{workstreams}, {needs, otherQuestions = []}, {ready}, changes] = results.map(r => {
    if (r.status === 'rejected') throw r.reason;
    return r.value;
  });
  if (![workstreams, needs, otherQuestions, ready].every(Array.isArray)) throw Error('Incomplete floor');
  const now = Date.now();
  for (const n of [...needs, ...otherQuestions]) {
    n.when = age(now, n.at);
    if (!['prompt', 'question', 'note'].includes(n.kind) || !n[n.kind]) throw Error('Invalid need');
  }
  const work = workstreams.filter(w => w.phase !== 'abandoned');
  for (const w of work) {
    w.when = age(now, w.updatedAt);
    w.started = stamp(w.createdAt);
    w.changed = stamp(w.updatedAt);
    w.updated = Date.parse(w.updatedAt);
  }
  work.sort((a, b) => b.updated - a.updated);
  return {workstreams: work, created: identities(workstreams), needs, otherQuestions, ready, activity: changes};
}
