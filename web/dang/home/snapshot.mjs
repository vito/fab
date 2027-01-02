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

export async function activity() {
  const rows = await get('activity?live=1');
  return rows.map(e => ({...e, when: stamp(e.at)}));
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
  for (const n of [...needs, ...otherQuestions]) {
    n.when = stamp(n.at);
    if (!['prompt', 'question', 'note'].includes(n.kind) || !n[n.kind]) throw Error('Invalid need');
  }
  const work = workstreams.filter(w => w.phase !== 'abandoned');
  for (const w of work) {
    w.when = stamp(w.updatedAt);
    w.updated = Date.parse(w.updatedAt);
  }
  work.sort((a, b) => b.updated - a.updated);
  return {workstreams: work, needs, otherQuestions, ready, activity: changes};
}
