// What page.dang asks of the document, and the element that hears of links.

export const reloaded = () => {
  const [entry] = performance.getEntriesByType('navigation');
  return entry?.type === 'back_forward' || entry?.type === 'reload';
};

export const titled = ({ title }) => { document.title = title; };

export const load = ({ to }) => location.assign(to);

export const begin = () => {
  if (!customElements.get('fab-following')) customElements.define('fab-following', Following);
  if (!customElements.get('fab-scheme')) customElements.define('fab-scheme', class extends HTMLElement {
    constructor() {
      super();
      const select = document.createElement('select');
      select.title = 'Colour scheme';
      select.setAttribute('aria-label', select.title);
      select.style.cssText = 'width:100%;padding:5px;background:var(--surface);color:var(--fg);border:1px solid var(--border);border-radius:8px';
      window.fab.picker(select);
      this.attachShadow({ mode: 'open' }).append(select);
    }
  });
};

const events = ['click', 'submit', 'pageshow'];

class Following extends HTMLElement {
  connectedCallback() {
    for (const type of events) addEventListener(type, this);
  }

  disconnectedCallback() {
    for (const type of events) removeEventListener(type, this);
  }

  handleEvent(e) {
    if (e.type === 'pageshow') return e.persisted ? this.tell('') : undefined;
    const to = e.defaultPrevented ? null : e.type === 'click' ? linked(e) : asked(e);
    if (!to) return;
    e.preventDefault();
    this.tell(to);
  }

  tell(to) {
    this.value = to;
    this.dispatchEvent(new Event('change', { bubbles: true }));
  }
}

// What of the address a URL changes, "?" for no query, or null if it is another page.
const within = url => url.origin === location.origin && url.pathname === location.pathname ? (url.search || '?') + url.hash : null;

function linked(e) {
  if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return null;
  const link = e.target.closest?.('a[href]');
  if (!link || (link.target && link.target !== '_self') || link.hasAttribute('download')) return null;
  const url = new URL(link.href);
  // The browser goes to a place in the page.
  return url.hash && url.search === location.search ? null : within(url);
}

function asked(e) {
  const form = e.target;
  if (form.method !== 'get' || (form.target && form.target !== '_self')) return null;
  const url = new URL(form.action);
  url.search = new URLSearchParams(new FormData(form, e.submitter));
  return within(url);
}
