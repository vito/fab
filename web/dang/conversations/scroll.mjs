// Visibility owns both subscriptions even on the index or during a GET.
export function visibility({visit, restored}) {
  if (!customElements.get('chat-visibility')) customElements.define('chat-visibility', class extends HTMLElement {
    connectedCallback() { document.addEventListener('visibilitychange', this); }
    disconnectedCallback() { document.removeEventListener('visibilitychange', this); }
    handleEvent() { this.sample(false); }
    sample(restored) {
      this.value = document.hidden ? 'hidden' : restored ? 'restored' : 'visible';
      this.dispatchEvent(new Event('change', {bubbles: true}));
    }
  });
  document.getElementById('visibility-' + visit)?.sample(restored);
}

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
      h.addEventListener('focusin', this);
      h.addEventListener('focusout', this);
      h.addEventListener('click', this, true);
      this.port = h;
      this.preview = h.querySelector('.chat-preview');
      this.changes = new MutationObserver(() => {
        this.restoreSelection();
        // Observe the clamp now: a checkpoint can expand the range again
        // before the browser delivers either scroll or ResizeObserver.
        if (this.anchor?.base) this.restore();
      });
      this.changes.observe(this.preview, {subtree: true, characterData: true, childList: true, attributeFilter: ['data-base']});
      document.addEventListener('selectionchange', this);
    }
    disconnectedCallback() {
      this.observer.disconnect();
      this.changes.disconnect();
      this.port.removeEventListener('scroll', this);
      this.port.removeEventListener('focusin', this);
      this.port.removeEventListener('focusout', this);
      this.port.removeEventListener('click', this, true);
      document.removeEventListener('selectionchange', this);
    }
    // Replacing a single growing text node collapses a browser selection
    // even if the selected passage hasn't changed. Remember text offsets
    // only within this preview. Never map them to a different reply.
    rememberSelection() {
      const s = getSelection(), p = this.preview;
      // Removing the preview can itself fire selectionchange. Keep the
      // original offsets only while that interim range is untouched.
      const gap = this.selection?.gap;
      if (gap && gap.anchor === s.anchorNode && gap.a === s.anchorOffset &&
          gap.focus === s.focusNode && gap.b === s.focusOffset) return;
      this.selection = null;
      if (s.isCollapsed || !this.port.contains(s.anchorNode) || !this.port.contains(s.focusNode) ||
          !p.contains(s.anchorNode) && !p.contains(s.focusNode)) return;
      const endpoint = (node, i) => {
        if (!p.contains(node)) return {node, i};
        const r = new Range();
        r.selectNodeContents(p);
        r.setEnd(node, i);
        return {offset: r.toString().length};
      };
      const a = endpoint(s.anchorNode, s.anchorOffset), b = endpoint(s.focusNode, s.focusOffset);
      this.selection = {a, b, base: p.dataset.base, prefix: p.textContent.slice(0, Math.max(a.offset || 0, b.offset || 0))};
    }
    restoreSelection() {
      if (!this.selection) return;
      const {a, b, base, prefix} = this.selection, p = this.preview;
      const s = getSelection();
      const matches = (pt, node, i) => pt.node ? pt.node === node && pt.i === i && this.port.contains(node) : p.contains(node);
      const target = this.replyAt(base);
      if (!p.isConnected || !matches(a, s.anchorNode, s.anchorOffset) || !matches(b, s.focusNode, s.focusOffset)) {
        this.selection = null;
        return;
      }
      // A preview may vanish or shrink before its checkpoint arrives.
      // Never carry its offsets into the next step's reused preview.
      const text = target?.textContent ?? '';
      if ((!target && p.dataset.base === '-1') || (target === p && text.length < prefix.length && prefix.startsWith(text))) {
        this.selection.gap = {anchor: s.anchorNode, a: s.anchorOffset, focus: s.focusNode, b: s.focusOffset};
        return;
      }
      if (!target || !text.startsWith(prefix)) {
        this.selection = null;
        return;
      }
      if (target === p) this.selection.gap = null;
      else this.selection = null;
      const point = pt => {
        if (pt.node) return [pt.node, pt.i];
        let n = pt.offset;
        const walker = document.createTreeWalker(target, NodeFilter.SHOW_TEXT);
        while (walker.nextNode()) {
          const node = walker.currentNode;
          if (n <= node.length) return [node, n];
          n -= node.length;
        }
      };
      const start = point(a), end = point(b);
      if (start && end) s.setBaseAndExtent(...start, ...end);
    }
    replyAt(base) {
      return base === this.preview.dataset.base ? this.preview : this.port.querySelector(`article.committed-${base}`);
    }
    report(h, force = false) {
      // A same-base frame can be empty or shorter even though the reader
      // never scrolled. Only navigation or a checkpoint releases that pin.
      const pinned = this.anchor?.base && this.anchor.pinned;
      const below = pinned || h.scrollHeight - h.clientHeight - h.scrollTop > 24 || this.engaged();
      if (!force && below === this.below) return;
      if (!below) this.anchor = null;
      this.below = below;
      this.value = below ? 'below' : 'end';
      this.dispatchEvent(new Event('change', {bubbles: true}));
    }
    engaged() {
      const h = this.port, sel = getSelection();
      return h.contains(document.activeElement) && h !== document.activeElement ||
        !sel.isCollapsed && h.contains(sel.anchorNode);
    }
    reviewing() { return this.engaged() || this.port.querySelector('.chat-document:hover'); }
    handleEvent(e) {
      const h = this.port;
      if (e?.type === 'selectionchange' || e?.type === 'focusin' || e?.type === 'focusout') {
        if (e.type === 'selectionchange') this.rememberSelection();
        // A selected passage or focused link can extend into history even
        // with the scrollbar at the bottom. Protect it from compaction.
        return this.report(h);
      }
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
      // Losing the stream can temporarily remove several screens of
      // preview. The browser clamping the scroll range isn't user input.
      if (this.anchor?.base && this.top > h.scrollTop && h.scrollHeight - h.clientHeight - h.scrollTop <= 1) {
        this.top = h.scrollTop;
        return;
      }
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
      if (row) this.anchor = {row, dy: row.getBoundingClientRect().top - r.top,
        pinned: h.scrollHeight - h.clientHeight - h.scrollTop > 24,
        base: row === this.preview && row.dataset.base !== '-1' ? row.dataset.base : null};
    }
    restore() {
      if (!this.isConnected) return;
      const h = this.port;
      // A checkpoint can arrive while disconnected, with no preview mutation.
      if (this.selection?.gap && this.preview.dataset.base === '-1') this.restoreSelection();
      // A scroll may already have happened but its event not yet fired.
      this.handleEvent();
      if (this.anchor) {
        let {row, dy, base} = this.anchor;
        // The preview node is reused for the next reply. Follow its
        // committed position instead, including across a gap in streaming.
        if (base === this.preview.dataset.base && !this.preview.hasChildNodes()) return;
        if (base && base !== this.preview.dataset.base) {
          row = this.replyAt(base);
          if (!row && this.preview.dataset.base === '-1') return;
          if (!row) return this.seek('latest');
          this.anchor.base = null;
        }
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
      if (action === 'latest' || action === 'follow') {
        if (action === 'follow') {
          // Explicit Latest exits review. A button click need not clear
          // the browser selection; don't let it silently veto following.
          const s = getSelection();
          this.selection = null;
          if (!s.isCollapsed && (h.contains(s.anchorNode) || h.contains(s.focusNode))) s.removeAllRanges();
        }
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
      // Acknowledge the model's explicit reset even if focus still pins us.
      this.report(h, action === 'follow');
    }
  });
  document.getElementById('position-' + visit)?.seek(action);
}
