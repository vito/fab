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
      // Saved rows and preview, turn summaries, and trailing receipts
      // each contribute independently to the outer scroll extent.
      for (const child of h.children) if (child !== this) this.observer.observe(child);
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
        if (this.anchor) this.restore();
      });
      this.changes.observe(h, {subtree: true, characterData: true, childList: true, attributeFilter: ['data-base', 'data-next']});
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
    // The browser adjusts a live Range for patches (even removing a whole
    // row), but not for a new selection. Never restore over a user edit.
    unchanged(s) {
      const saved = this.selection;
      if (!saved || s.rangeCount !== 1) return false;
      const {range: r, reverse} = saved;
      const current = s.getRangeAt(0);
      const backwards = current.startContainer !== s.anchorNode || current.startOffset !== s.anchorOffset;
      return (s.isCollapsed || backwards === reverse) && r.startContainer === current.startContainer &&
        r.startOffset === current.startOffset && r.endContainer === current.endContainer && r.endOffset === current.endOffset;
    }
    rememberSelection() {
      const s = getSelection(), p = this.preview;
      if (this.unchanged(s)) return;
      this.selection = null;
      if (s.rangeCount !== 1 || s.isCollapsed || !this.port.contains(s.anchorNode) || !this.port.contains(s.focusNode)) return;
      const endpoint = (node, i) => {
        const live = p.contains(node);
        const element = node.nodeType === Node.TEXT_NODE ? node.parentElement : node;
        const row = live ? p : element.closest('article');
        if (!row) return {node, i};
        const r = new Range();
        r.selectNodeContents(row);
        r.setEnd(node, i);
        // End of the previous paragraph and start of the next have the
        // same text offset but copy different text (a newline).
        const right = i === 0 || (node.nodeType !== Node.TEXT_NODE && i < node.childNodes.length);
        return {node, i, offset: r.toString().length, right, live, id: row.id, text: live ? null : row.textContent};
      };
      const a = endpoint(s.anchorNode, s.anchorOffset), b = endpoint(s.focusNode, s.focusOffset);
      const range = s.getRangeAt(0).cloneRange();
      const reverse = range.startContainer !== s.anchorNode || range.startOffset !== s.anchorOffset;
      const base = a.live || b.live ? p.dataset.base : null;
      const prefix = base && p.textContent.slice(0, Math.max(a.live ? a.offset : 0, b.live ? b.offset : 0));
      this.selection = {a, b, range, reverse, base, prefix};
    }
    restoreSelection() {
      if (!this.selection) return;
      const {a, b, base, prefix} = this.selection, p = this.preview;
      const s = getSelection();
      if (!p.isConnected || !this.unchanged(s)) {
        this.selection = null;
        return;
      }
      // A saved range normally needs no work. Revealing an earlier card
      // can split a run and replace even rows that haven't changed.
      const intact = (pt, node, i) => pt.node === node && pt.i === i;
      if (!base && intact(a, s.anchorNode, s.anchorOffset) && intact(b, s.focusNode, s.focusOffset)) return;
      const target = base && this.replyAt(base);
      if (base) {
        // Wait through a temporary gap, never into another reply.
        const text = target?.textContent ?? '';
        if ((!target && p.dataset.next === base) || (target === p && text.length < prefix.length && prefix.startsWith(text))) return;
        if (!target || !text.startsWith(prefix)) { this.selection = null; return; }
      }
      this.selection = null;
      const point = (pt, node, i) => {
        if (!pt.live && intact(pt, node, i)) return [node, i];
        if (!pt.live && !pt.id) return;
        const row = pt.live ? target : document.getElementById(pt.id);
        if (!this.port.contains(row) || (!pt.live && row.textContent !== pt.text)) return;
        let n = pt.offset;
        const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
        while (walker.nextNode()) {
          const node = walker.currentNode;
          if (n < node.length || (n === node.length && !pt.right)) return [node, n];
          n -= node.length;
        }
      };
      const start = point(a, s.anchorNode, s.anchorOffset), end = point(b, s.focusNode, s.focusOffset);
      if (start && end) {
        s.setBaseAndExtent(...start, ...end);
        this.rememberSelection();
      }
    }
    replyAt(base) {
      return base === this.preview.dataset.base ? this.preview : this.port.querySelector(`article.committed-${base}`);
    }
    report(h, force = false) {
      // The row being read and the live tail supporting the scroll range
      // are independent. A shorter frame can clamp even a *saved* row to
      // the bottom. Remember that range only until navigation or commit.
      const away = h.scrollHeight - h.clientHeight - h.scrollTop > 24;
      const p = this.preview, next = p.dataset.next;
      if (this.tail?.next !== next) this.tail = null;
      if (away && this.anchor && next !== 'ended') {
        const height = p.offsetHeight;
        this.tail = {next, height, without: h.scrollHeight - h.clientHeight - height};
      }
      const clamped = this.tail && p.offsetHeight < this.tail.height;
      const below = away || clamped || this.engaged();
      if (!force && below === this.below) return;
      if (!below) this.anchor = this.tail = null;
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
          this.tail = null;
          const row = h.querySelectorAll('article')[1];
          if (row) this.anchor = {row, dy: row.getBoundingClientRect().top - h.getBoundingClientRect().top};
        }
        return;
      }
      if (h.scrollTop === this.top) return;
      // WebKit can also clamp partway through one patch: the shorter
      // preview is in place but its predecessor isn't a saved row yet.
      // Only treat movement to an actual scroll limit as a clamp.
      if (this.anchor && this.top > h.scrollTop) {
        const atLimit = max => Math.abs(Math.max(0, max) - h.scrollTop) <= 1;
        const handoff = this.tail && this.tail.next !== this.preview.dataset.next;
        if (atLimit(h.scrollHeight - h.clientHeight) || (handoff && atLimit(this.tail.without + this.preview.offsetHeight))) {
          this.top = h.scrollTop;
          return;
        }
      }
      this.anchor = this.tail = null;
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
        base: row === this.preview && row.dataset.base !== '-1' ? row.dataset.base : null};
    }
    restore() {
      if (!this.isConnected) return;
      const h = this.port;
      // A scroll may already have happened but its event not yet fired.
      this.handleEvent();
      if (this.anchor) {
        let {row, dy, base} = this.anchor;
        // The preview node is reused for the next reply. Follow its
        // committed position instead, including across a gap in streaming.
        if (base === this.preview.dataset.base && !this.preview.hasChildNodes()) return;
        if (base && base !== this.preview.dataset.base) {
          row = this.replyAt(base);
          if (!row && this.preview.dataset.next === base) return;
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
      this.tail = null;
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
        // A same-thread reveal can finish after the user has moved on to
        // editing. Still show the match, but don't end an IME session
        // or redirect the next keystroke away from the focused editor.
        if (!document.activeElement?.closest('.conversation-reader :is(.chat-foot, .chief-notices, .review, .chat-title)')) {
          target.focus({preventScroll: true});
        }
        if (target.matches('mark')) target.scrollIntoView({block: 'center', inline: 'nearest'});
        else h.scrollTop += target.getBoundingClientRect().top - h.getBoundingClientRect().top - 12;
        this.remember();
      }
      this.top = h.scrollTop;
      // Acknowledge the model's explicit reset even if focus still pins us.
      this.report(h, action === 'follow');
    }
  });
  document.getElementById('position-' + visit)?.seek(action);
}
