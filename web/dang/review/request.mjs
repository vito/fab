// The API takes one segment even for paths with slashes. No redirects,
// automatic retries, or user-supplied URLs. DELETE here can only preview.
const segment = value => {
  if (!value || value === '.' || value === '..') throw new Error('Missing target');
  return encodeURIComponent(value);
};

const send = (path, method, body) => fetch(path, {
  method, mode: 'same-origin', credentials: 'same-origin', redirect: 'error',
  headers: {Accept: 'application/json', 'Content-Type': 'application/json'},
  cache: 'no-store', signal: AbortSignal.timeout(30000), body,
});

export async function history({path}) {
  const res = await send(`/v1/notes/${segment(path)}`, 'GET');
  if (!res.ok) throw new Error('Could not read question');
  return res.json();
}

export async function prompts({thread}) {
  const res = await send(`/v1/conversations/${segment(thread)}/prompts`, 'GET');
  if (!res.ok) throw new Error('Could not read requests');
  return res.json();
}

// No response content (even errors) crosses back into page state.
export async function answer({ws, id, body}) {
  const res = await send(`/v1/prompts/${segment(ws)}/${segment(id)}`, 'POST', body);
  return res.status;
}

export function newKey() {
  return Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-');
}

export async function request({thread, preview, action, body}) {
  let path, method;
  if (preview) {
    path = `/v1/notes/${segment(preview)}?preview=1`;
    method = 'DELETE';
  } else if (action === 'start') {
    path = '/v1/workstreams';
    method = 'POST';
  } else {
    if (!/^(?:proposals\?readiness=|proposals\/\d+\/versions|proposals\/(?:accept|dismiss|edit|seen)|steers\/(?:edit|dismiss|send)|rename|organize|keep-going|watches\/\d+\/cancel|updates\/(?:dismiss|undo))$/.test(action)) throw new Error('Unknown action');
    path = `/v1/conversations/${segment(thread)}/${action}`;
    method = action.endsWith('/versions') || action.endsWith('?readiness=') ? 'GET' : 'POST';
  }
  const res = await send(path, method, method === 'GET' ? undefined : body);
  return {status: res.status, body: await res.text()};
}
