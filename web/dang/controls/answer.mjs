// Only a status crosses back, never response content (including errors).
// A resolved chief record is a tombstone, not an echo of the live card.
export async function answer({ws, id, type, createdAt, seenAt, body}) {
  if (!ws.startsWith('chief@') || !id || id === '.' || id === '..') throw Error('Invalid target');
  const res = await fetch(`/v1/prompts/${encodeURIComponent(ws)}/${encodeURIComponent(id)}`, {
    method: 'POST', mode: 'same-origin', credentials: 'same-origin', redirect: 'error',
    headers: {Accept: 'application/json', 'Content-Type': 'application/json'},
    cache: 'no-store', signal: AbortSignal.timeout(30000), body,
  });
  const data = await res.json();
  if (res.status !== 200) return typeof data?.error === 'string' && data.error ? res.status : 0;
  const p = data?.prompt;
  return p && p.ws === ws && p.id === id && p.type === type && createdAt && p.createdAt === createdAt &&
    (p.seenAt ?? '') === seenAt && p.resolution === 'answered' && p.answeredBy === 'you' &&
    typeof p.resolvedAt === 'string' && Number.isFinite(Date.parse(p.resolvedAt)) &&
    !p.approval && !p.choice && !p.boolean && !p.string && !p.secret && !p.requester ? 200 : 0;
}
