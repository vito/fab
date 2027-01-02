// HTTP's portable path contract rejects encoded slashes. These endpoints
// specifically require a whole id, slashes and all, in one path segment.
export async function request({segments, body = null}) {
  const path = segments.map(s => {
    if (!s || s === '.' || s === '..') throw Error('Invalid segment');
    return encodeURIComponent(s);
  }).join('/');
  const response = await fetch('/v1/' + path, {
    method: body === null ? 'GET' : 'POST', body,
    headers: {'Content-Type': 'application/json'},
    mode: 'same-origin', credentials: 'same-origin', cache: 'no-store',
    redirect: 'error', signal: AbortSignal.timeout(30000),
  });
  return {status: response.status, statusText: response.statusText, body: await response.text()};
}
