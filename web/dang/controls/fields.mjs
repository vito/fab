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
    // Holding Enter across a focus change isn't a second activation. Cover
    // implicit form submission as well as buttons, but leave newlines alone.
    if (e.key === 'Enter' && e.repeat && e.target.closest('.floor button, .floor form.composer input, .chief-prompts button, .chief-notices button, [data-prompt] input, private-entry[data-lines=false]')) {
      e.preventDefault();
      e.stopPropagation(); // The model picker also selects on keydown.
    }
    if (e.isComposing && e.key === 'Enter' && e.target.closest('.need,model-menu')) e.stopPropagation();
    if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey && !e.isComposing &&
        !document.querySelector('dialog[open]') && !e.target.closest('input,textarea,select,[contenteditable]')) {
      const find = document.getElementById('find-work');
      if (find) { e.preventDefault(); find.click(); }
    }
    if (e.key === 'Enter' && e.ctrlKey && e.target.closest('model-menu')) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, true);
  customElements.define('private-entry', PrivateEntry);
  addEventListener('pagehide', () => {
    for (const entry of document.querySelectorAll('private-entry')) entry.clear();
  });
  // Dang owns the open attribute, including on later patches. Let
  // app-dialog open it modally (not as a second, nonmodal window).
  customElements.define('floor-dialog', class extends customElements.get('app-dialog') {
    connectedCallback() {
      this.querySelector('dialog').removeAttribute('open');
      super.connectedCallback();
    }
  });
}

// Never reflect a secret into HTML, a view or a draft. The one change
// event is an explicit submission; the host forgets it synchronously.
class PrivateEntry extends HTMLElement {
  static observedAttributes = ['data-busy'];
  attributeChangedCallback(name, before, after) { if (before !== after) this.sync?.(); }
  connectedCallback() {
    if (this.shadowRoot) return;
    const multiline = this.dataset.lines === 'true';
    const field = document.createElement(multiline ? 'textarea' : 'input');
    field.setAttribute('aria-label', 'secret');
    field.spellcheck = false;
    field.autocomplete = multiline ? 'off' : 'new-password';
    if (!multiline) field.type = 'password';
    else field.rows = 3;
    let send;
    const submit = e => {
      if (e.currentTarget !== send || !field.value) return;
      this.value = field.value;
      this.clear();
      try { this.dispatchEvent(new Event('change', {bubbles:true})); }
      finally { this.value = ''; }
    };
    this.sync = () => {
      field.disabled = this.dataset.busy === 'true';
      // Retire the press, not the editor. The document sees only the
      // shadow host, so cancel a retired Send's touch here as well.
      const next = document.createElement('button');
      next.append(document.createElement('slot'), ' Send');
      next.type = 'button';
      const disabled = field.disabled || !field.value;
      next.disabled = disabled;
      if (!disabled) next.onclick = submit;
      next.addEventListener('touchend', e => {
        if (next !== send) e.preventDefault();
      }, {passive: false});
      send?.replaceWith(next);
      send = next;
    };
    this.clear = () => { field.value = ''; this.sync(); };
    this.sync();
    field.oninput = this.sync;
    field.onkeydown = e => {
      if (!multiline && e.key === 'Enter' && !e.isComposing) send.click();
    };
    const style = document.createElement('style');
    style.textContent = `:host{display:flex;gap:8px} input,textarea,button{font:inherit;color:var(--fg);background:var(--bg);padding:9px;border:1px solid var(--border);border-radius:8px}input,textarea{min-width:0;flex:1}textarea{-webkit-text-security:disc}button:disabled{opacity:.45}::slotted(svg){pointer-events:none}`;
    this.attachShadow({mode:'open'}).append(style, field, send);
  }
}
