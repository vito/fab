// Bridge events outside the client's vocabulary. boot.js already owns
// modal focus, the backdrop, and positioning and dismissal of model-menu.
let installed = false;
export function begin() {
  if (installed) return;
  installed = true;
  document.addEventListener('dismiss', e => {
    if (e.target.matches('model-menu')) e.target.querySelector('.dismiss-menu')?.click();
  }, true);
  document.addEventListener('cancel', e => {
    const close = e.target.closest('dialog')?.querySelector('.inbox-close');
    if (!close) return;
    e.preventDefault();
    close.click();
  }, true);
  document.addEventListener('mousedown', e => {
    if (e.target.closest('model-options')) e.preventDefault();
  });
  document.addEventListener('keydown', e => {
    if (e.isComposing && e.key === 'Enter') e.stopPropagation();
    if (e.key === 'Enter' && e.ctrlKey && e.target.closest('model-menu')) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, true);
  customElements.define('private-entry', PrivateEntry);
}

// Never reflect a secret into HTML, a view or a draft. The one change
// event is an explicit submission; the host forgets it synchronously.
class PrivateEntry extends HTMLElement {
  connectedCallback() {
    if (this.shadowRoot) return;
    const multiline = this.dataset.lines === 'true';
    const field = document.createElement(multiline ? 'textarea' : 'input');
    field.setAttribute('aria-label', 'secret');
    field.spellcheck = false;
    field.autocomplete = multiline ? 'off' : 'new-password';
    if (!multiline) field.type = 'password';
    else field.rows = 3;
    const send = document.createElement('button');
    send.textContent = 'Send';
    send.type = 'button';
    send.disabled = true;
    field.oninput = () => { send.disabled = !field.value; };
    field.onkeydown = e => {
      if (!multiline && e.key === 'Enter' && !e.isComposing) send.click();
    };
    send.onclick = () => {
      if (!field.value) return;
      this.value = field.value;
      field.value = '';
      send.disabled = true;
      try { this.dispatchEvent(new Event('change', {bubbles:true})); }
      finally { this.value = ''; }
    };
    const style = document.createElement('style');
    style.textContent = `:host{display:flex;gap:8px} input,textarea,button{font:inherit;color:var(--fg);background:var(--bg);padding:9px;border:1px solid var(--border);border-radius:8px}input,textarea{min-width:0;flex:1}textarea{-webkit-text-security:disc}button:disabled{opacity:.45}`;
    this.attachShadow({mode:'open'}).append(style, field, send);
  }
}
