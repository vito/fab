// The browser's part of the editor. The application sees values and object
// URLs, never Files, clipboard handles, local paths or the encoded upload.
const pictures = new Map();

export function release({urls}) {
  for (const url of urls) {
    pictures.delete(url);
    URL.revokeObjectURL(url);
  }
}

function attach({target, detail}) {
  if (!target.matches?.('[data-blob-preview]') || !target.isConnected || target.disabled) return;
  const urls = [];
  try {
    for (const blob of detail) {
      const url = URL.createObjectURL(blob);
      pictures.set(url, {key: target.dataset.draft, blob});
      urls.push(url);
    }
    tell(target.form, 'images', {urls});
  } catch {
    release({urls});
    alert('Could not preview the selected images.');
  }
}

function upload(key, url, signal) {
  const image = pictures.get(url);
  if (!image || image.key !== key) throw Error('Image no longer available');
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    const abort = () => reader.abort();
    signal.addEventListener('abort', abort, {once: true});
    reader.onloadend = () => signal.removeEventListener('abort', abort);
    reader.onerror = reader.onabort = () => reject(Error('Image unavailable'));
    reader.onload = () => resolve({type: image.blob.type, data: reader.result.split(',')[1]});
    reader.readAsDataURL(image.blob);
  });
}

// One request, including the images, as in Api.actOnConversation. The host
// must supply the bytes here rather than send them through command history.
export async function post({key, path, body, urls, keepGoing}) {
  const fields = JSON.parse(body);
  if (path === '' && keepGoing === true) fields.keepGoing = true;
  const controller = new AbortController();
  const signal = controller.signal;
  const timer = setTimeout(() => controller.abort(), 20000);
  try {
    if (urls.length) fields.uploads = await Promise.all(urls.map(url => upload(key, url, signal)));
    const response = await fetch('/v1/conversations' + path, {
      method: 'POST', mode: 'same-origin', redirect: 'error', signal,
      headers: {'Content-Type': 'application/json'}, body: JSON.stringify(fields),
    });
    return {status: response.status, body: await response.text(), statusText: response.statusText};
  } finally {
    clearTimeout(timer);
    controller.abort();
  }
}

// Elm and Dang share the actual tab store and conditional update in boot.js.
// Older drafts may have just a model at top level. Don't rewrite other keys.
function decoded(current) {
  if (!current || typeof current !== 'object' || Array.isArray(current)) throw Error('No drafts');
  return Object.fromEntries(Object.entries(current).map(([key, d]) => {
    const {model = '', provider = '', effort = ''} = d.choice ?? d;
    return [key, {body: d.body, uncertain: d.uncertain, choice: {model, provider, effort},
      submission: d.submission ?? '', keepGoing: d.keepGoing ?? false}];
  }));
}

export function save({key, draft, expected}) {
  const conflict = window.fab.saveDraft(key, draft, expected);
  return {conflict: conflict && decoded(conflict)};
}

export function restore() {
  return decoded(window.fab.drafts());
}

// Selection offsets and replacement (boot.js) both count UTF-16 units.
function at(box) {
  const {selectionStart: caret, selectionEnd, value} = box;
  if (caret !== selectionEnd) return null;
  const left = value.slice(0, caret);
  const path = /(?:^|[\s([{<`'"“‘])(\/(?:[a-zA-Z0-9._-]+\/)*[a-zA-Z0-9._-]*)$/.exec(left)?.[1];
  if (!path || /\/\/\S*$/.test(left)) return null;
  const right = value.slice(caret);
  const rest = /^[a-zA-Z0-9._/-]*[a-zA-Z0-9_/-]/.exec(right)?.[0] ?? '';
  if ((path + rest).includes('//')) return null;
  const start = caret - path.length;
  return {start, caret, end: caret + rest.length, before: left.slice(0, start), path, right};
}

function tell(form, kind, fields = {}) {
  const port = form.querySelector('fab-edit');
  port.value = JSON.stringify({kind, ...fields});
  port.dispatchEvent(new Event('change', {bubbles: true}));
  port.value = '';
}

function editing(e) {
  const box = e.target;
  const form = box.form;
  if (!form?.matches('.chat-composer') || !box.matches('textarea')) return;
  switch (e.type) {
    case 'input':
      tell(form, 'input', {body: box.value, token: e.completed || e.isComposing || e.inputType?.startsWith('history') ? null : at(box)});
      break;
    case 'selectionchange':
      if (!box.hasAttribute('data-suggesting')) return;
      // fall through
    case 'click':
      if (box === document.activeElement) tell(form, 'cursor', {token: at(box)});
      break;
    case 'blur':
    case 'dismisspaths':
      if (box.hasAttribute('data-suggesting')) tell(form, 'cursor');
  }
}

function keys(e) {
  const form = e.target.closest?.('.chat-composer');
  if (!form || e.target.closest('a') || e.isComposing || e.keyCode === 229 || e.metaKey || e.altKey || e.shiftKey) return;
  if (e.ctrlKey) {
    if (e.key === 'Enter') {
      e.preventDefault();
      if (!e.repeat) form.requestSubmit();
    }
  } else if (e.target.matches('textarea[data-suggesting]')) {
    const list = form.querySelector('#note-options');
    if (e.key === 'Escape' || (list && ['ArrowUp', 'ArrowDown'].includes(e.key))) {
      e.preventDefault();
      tell(form, e.key);
    }
  }
}

// A streamed update may reconcile away the list's inline placement.
export function reveal() {
  window.fab.revealNoteOption();
}

export function begin() {
  document.addEventListener('images', attach, true);
  for (const type of ['readingimages', 'finishedimages']) {
    document.addEventListener(type, e => {
      if (e.target.matches('[data-blob-preview]')) tell(e.target.form, type);
    }, true);
  }
  document.addEventListener('keydown', keys, true);
  for (const type of ['input', 'selectionchange', 'click', 'dismisspaths', 'blur']) {
    document.addEventListener(type, editing, type === 'dismisspaths' || type === 'blur');
  }
  if (!customElements.get('fab-edit')) customElements.define('fab-edit', class extends HTMLElement {
    connectedCallback() {
      this.observer = new MutationObserver(() => {
        const list = document.getElementById('note-options');
        if (list && !list.style.visibility) reveal();
      });
      this.observer.observe(this.closest('form'), {subtree: true, attributes: true, attributeFilter: ['style']});
    }
    disconnectedCallback() { this.observer.disconnect(); }
  });
  return crypto.getRandomValues(new Uint32Array(4)).join('-');
}
