// One attempt. server.events writes LF-delimited, single-line JSON frames,
// starting with a cursor even when ?seen is ahead of a restored ledger.
export async function events({ws, page}, {from, signal, opened, push}) {
  const params = new URLSearchParams({seen: from ?? '0'});
  if (ws) params.set('ws', ws);
  const res = await fetch('/v1/events?' + params, {signal, cache: 'no-store'});
  if (!res.ok || !res.headers.get('content-type')?.startsWith('text/event-stream')) {
    await res.body?.cancel();
    throw Error('No event stream');
  }
  let first = true, buf = '';
  const reader = res.body.pipeThrough(new TextDecoderStream('utf-8', {fatal: true})).getReader();
  try {
    while (!signal.aborted) {
      const {value, done} = await reader.read();
      if (done) return;
      buf += value;
      let i;
      while ((i = buf.indexOf('\n\n')) >= 0) {
        const frame = buf.slice(0, i);
        buf = buf.slice(i + 2);
        if (!frame || frame.split('\n').every(l => l.startsWith(':') || /^retry: \d+$/.test(l))) continue;
        const [, id, kind, data] = /^id: (\d+)\nevent: (.+)\ndata: (.+)$/.exec(frame) || [];
        if (!Number.isSafeInteger(+id)) throw Error('Invalid event cursor');
        const row = JSON.parse(data);
        if (first) {
          if (!['cursor', 'resume'].includes(kind) || !row || typeof row !== 'object' || Array.isArray(row)) throw Error('Expected cursor');
          first = false;
          opened();
        } else if (row.seq !== +id || row.type !== kind || ['cursor', 'resume'].includes(kind)) {
          throw Error('Invalid event');
        }
        const phase = row.data?.to ?? row.data?.phase;
        const message = page === 'conversations' ? JSON.stringify({kind, ws: row.ws || '', phase: typeof phase === 'string' ? phase : ''}) : kind;
        if (!(await push(message, id))) return;
      }
      if (buf.length > 4 * 1024 * 1024) throw Error('Oversized event');
    }
  } finally {
    await reader.cancel();
  }
}

// Conversation completions in /activity need not write a feed entry.
export async function clock(_, {signal, opened, push}) {
  opened();
  let ticks = 0;
  while (!signal.aborted) {
    await new Promise(resolve => {
      const stop = () => { clearTimeout(timer); resolve(); };
      const timer = setTimeout(() => { signal.removeEventListener('abort', stop); resolve(); }, 3000);
      signal.addEventListener('abort', stop, {once: true});
    });
    // Main.elm's safety refresh also covers a silently stalled stream.
    if (signal.aborted || !(await push(++ticks % 10 ? 'poll' : 'refresh'))) return;
  }
}
