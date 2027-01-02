// A child of the scrollport, so observation lives exactly as long as it
// does. Keep a real DOM anchor; no scroll messages or document reads in view.
export function place({visit, action}) {
  if (!customElements.get('chat-position')) customElements.define('chat-position', class extends HTMLElement {
    connectedCallback() {
      const h = this.parentElement;
      this.top = h.scrollTop;
      this.observer = new ResizeObserver(() => this.restore());
      this.observer.observe(h);
      this.observer.observe(h.querySelector('.chat-transcript'));
      h.addEventListener('scroll', this);
      this.port = h;
    }
    disconnectedCallback() {
      this.observer.disconnect();
      this.port.removeEventListener('scroll', this);
    }
    reviewing() {
      const h = this.port, sel = getSelection();
      return h.contains(document.activeElement) && h !== document.activeElement ||
        !sel.isCollapsed && h.contains(sel.anchorNode) || h.querySelector('.chat-document:hover');
    }
    handleEvent() {
      const h = this.port;
      if (h.scrollTop === this.top) return;
      this.anchor = null;
      if (h.scrollHeight - h.clientHeight - h.scrollTop > 24 || this.reviewing()) this.remember();
      this.top = h.scrollTop;
    }
    remember() {
      const h = this.port, r = h.getBoundingClientRect();
      const el = document.elementFromPoint(r.left + r.width / 2, r.top + 5);
      let row = el?.closest('article,section,.chat-preview');
      if (!row || !h.contains(row)) {
        row = Array.from(h.querySelectorAll('article,section,.chat-preview')).find(x => x.getBoundingClientRect().bottom > r.top);
      }
      if (row) this.anchor = {row, dy: row.getBoundingClientRect().top - r.top};
    }
    restore() {
      if (!this.isConnected) return;
      const h = this.port;
      // A scroll may already have happened but its event not yet fired.
      this.handleEvent();
      if (this.anchor) {
        const {row, dy} = this.anchor;
        if (h.contains(row)) h.scrollTop += row.getBoundingClientRect().top - h.getBoundingClientRect().top - dy;
        else this.remember();
      } else if (this.reviewing()) this.remember();
      else h.scrollTop = h.scrollHeight;
      this.top = h.scrollTop;
    }
    seek(action) {
      const h = this.port;
      if (action === 'latest') {
        this.anchor = null;
        h.scrollTop = h.scrollHeight;
      } else if (action === 'earlier') {
        this.restore();
      } else {
        const row = document.getElementById(action);
        if (!row || !h.contains(row)) return;
        const target = row.querySelector('mark') || row;
        target.focus({preventScroll: true});
        h.scrollTop += target.getBoundingClientRect().top - h.getBoundingClientRect().top - 12;
        this.remember();
      }
      this.top = h.scrollTop;
    }
  });
  document.getElementById('position-' + visit)?.seek(action);
}
