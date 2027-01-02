// A child of the scrollport, so observation lives exactly as long as it
// does. Keep a real DOM anchor; no scroll messages or document reads in view.
export function place({visit, action}) {
  if (!customElements.get('chat-position')) customElements.define('chat-position', class extends HTMLElement {
    connectedCallback() {
      const h = this.parentElement;
      this.top = h.scrollTop;
      this.below = false;
      this.observer = new ResizeObserver(() => this.restore());
      this.observer.observe(h);
      this.observer.observe(h.querySelector('.chat-transcript'));
      h.addEventListener('scroll', this);
      h.addEventListener('click', this, true);
      this.port = h;
      this.preview = h.querySelector('.chat-preview');
      this.changes = new MutationObserver(() => this.restoreSelection());
      this.changes.observe(this.preview, {subtree: true, characterData: true, childList: true});
      document.addEventListener('selectionchange', this);
      document.addEventListener('visibilitychange', this);
    }
    disconnectedCallback() {
      this.observer.disconnect();
      this.changes.disconnect();
      this.port.removeEventListener('scroll', this);
      this.port.removeEventListener('click', this, true);
      document.removeEventListener('selectionchange', this);
      document.removeEventListener('visibilitychange', this);
    }
    // Replacing a single growing text node collapses a browser selection
    // even if the selected passage hasn't changed. Remember text offsets
    // only within this preview. Never map them to a different reply.
    rememberSelection() {
      const s = getSelection(), p = this.preview;
      this.selection = null;
      if (s.isCollapsed || !p.contains(s.anchorNode) || !p.contains(s.focusNode)) return;
      const offset = (node, i) => {
        const r = new Range();
        r.selectNodeContents(p);
        r.setEnd(node, i);
        return r.toString().length;
      };
      const a = offset(s.anchorNode, s.anchorOffset), b = offset(s.focusNode, s.focusOffset);
      this.selection = {a, b, base: p.dataset.base, prefix: p.textContent.slice(0, Math.max(a, b))};
    }
    restoreSelection() {
      if (!this.selection) return;
      const {a, b, base, prefix} = this.selection, p = this.preview;
      if (!p.isConnected || p.dataset.base !== base || !p.textContent.startsWith(prefix)) {
        this.selection = null;
        return;
      }
      const point = n => {
        const walker = document.createTreeWalker(p, NodeFilter.SHOW_TEXT);
        while (walker.nextNode()) {
          const node = walker.currentNode;
          if (n <= node.length) return [node, n];
          n -= node.length;
        }
      };
      if (p.contains(getSelection().anchorNode)) getSelection().setBaseAndExtent(...point(a), ...point(b));
    }
    report(h) {
      const below = h.scrollHeight - h.clientHeight - h.scrollTop > 24;
      if (below === this.below) return;
      this.below = below;
      this.value = below ? 'below' : 'end';
      this.dispatchEvent(new Event('change', {bubbles: true}));
    }
    reviewing() {
      const h = this.port, sel = getSelection();
      return h.contains(document.activeElement) && h !== document.activeElement ||
        !sel.isCollapsed && h.contains(sel.anchorNode) || h.querySelector('.chat-document:hover');
    }
    handleEvent(e) {
      if (e?.type === 'selectionchange') return this.rememberSelection();
      if (e?.type === 'visibilitychange') {
        this.value = document.visibilityState;
        this.dispatchEvent(new Event('change', {bubbles: true}));
        return;
      }
      const h = this.port;
      if (e?.type === 'click') {
        // A compaction can leave its opener above a gap: anchor the
        // first reply, never the opener that precedes the insertion.
        if (e.target.closest('#earlier')) {
          const row = h.querySelectorAll('article')[1];
          if (row) this.anchor = {row, dy: row.getBoundingClientRect().top - h.getBoundingClientRect().top};
        }
        return;
      }
      if (h.scrollTop === this.top) return;
      this.anchor = null;
      if (h.scrollHeight - h.clientHeight - h.scrollTop > 24 || this.reviewing()) this.remember();
      this.top = h.scrollTop;
      this.report(h);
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
        let {row, dy} = this.anchor;
        // A newly inserted card can split a run and move the row to a
        // different parent. Its absolute transcript position stays put.
        if (!h.contains(row) && row.id) row = document.getElementById(row.id);
        if (row && h.contains(row)) {
          this.anchor.row = row;
          h.scrollTop += row.getBoundingClientRect().top - h.getBoundingClientRect().top - dy;
        } else this.remember();
      } else if (this.reviewing()) this.remember();
      else h.scrollTop = h.scrollHeight;
      this.top = h.scrollTop;
      this.report(h);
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
      this.report(h);
    }
  });
  document.getElementById('position-' + visit)?.seek(action);
}
