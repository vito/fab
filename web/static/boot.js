import { rememberPopupClick, repeatsClick } from './repeat-click.js';

// A backdrop click sends what Escape does, a cancel event: Elm decides.
// Clicks on a dialog's padding target it too, as does the click after
// dragging across its edge. Both ends must be outside the panel.
function closeOnBackdrop(el, panel = el) {
  const outside = e => {
    const r = panel.getBoundingClientRect();
    return e.target === el &&
      (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom);
  };
  let pressed;
  el.onpointerdown = e => {
    // An open model menu closes on this press, before the click. The second
    // half of a double-click belongs to what opened or covered this dialog.
    pressed = outside(e) && !repeatsClick(e) && !el.querySelector('model-menu');
  };
  el.onclick = e => {
    if (!pressed || !outside(e)) return;
    rememberPopupClick(e);
    el.dispatchEvent(new Event('cancel', {cancelable:true}));
  };
}
// Delete and Abandon (Cleanup.elm).
customElements.define('modal-backdrop', class extends HTMLElement {
  connectedCallback() { closeOnBackdrop(this, this.firstElementChild); }
});

// When.local, in the reader's time zone (Ui.elm).
customElements.define('local-time', class extends HTMLElement {
  static observedAttributes = ['at'];
  attributeChangedCallback() {
    this.textContent = new Date(+this.getAttribute('at')).toLocaleString('en-US',
      {month:'short', day:'numeric', hour:'2-digit', minute:'2-digit', hourCycle:'h23'});
  }
});

// Let the browser handle modal focus, Escape and nested image previews.
// Elm owns the URL and the lifetime of the dialog.
class AppDialog extends HTMLElement {
  connectedCallback() {
    this.opener = document.activeElement;
    const dialog = this.querySelector('dialog');
    closeOnBackdrop(dialog);
    dialog.showModal();
  }
  disconnectedCallback() {
    this.opener?.focus({preventScroll:true});
  }
}
customElements.define('app-dialog', AppDialog);
// On popstate the URL has already changed, but the departing reader is
// still mounted. Keep its final position by entry until the next visit.
const departingReaders = new Map();
customElements.define('note-reader', class extends AppDialog {
  static observedAttributes = ['data-id'];
  connectedCallback() {
    super.connectedCallback();
    const dialog = this.querySelector('dialog');
    // Back to #answer-… can scroll the underlying dialog to the top
    // of the question, hiding the very link we restore focus to.
    this.scrolls = [];
    for (let el = this.opener; el; el = el.parentElement) {
      if (el.scrollTop) this.scrolls.push([el, el.scrollTop]);
    }
    const origin = this.opener?.closest('.inline-note');
    if (origin && !matchMedia('(prefers-reduced-motion: reduce)').matches) {
      const from = origin.getBoundingClientRect();
      const to = dialog.getBoundingClientRect();
      const x = from.left + from.width / 2 - to.left - to.width / 2;
      const y = from.top + from.height / 2 - to.top - to.height / 2;
      dialog.animate([
        {transform: `translate(${x}px,${y}px) scale(${from.width/to.width},${from.height/to.height})`, opacity: .45},
        {transform: 'none', opacity: 1}
      ], {duration: 185, easing: 'ease-out'});
    }
    // Nested citations replace the contents, not the dialog. Remember only
    // presentation state; Elm always requests the actual revision again.
    this.restorePosition(dialog);
    const position = target => {
      const link = target?.closest('a[href]');
      return {
        top: dialog.scrollTop, href: link?.href,
        occurrence: link ? [...dialog.querySelectorAll('a')].filter(a => a.href === link.href).indexOf(link) : -1,
        summary: target?.closest('summary')?.parentElement.dataset.fold,
        folds: [...dialog.querySelectorAll('details[open]')].map(el => el.dataset.fold)
      };
    };
    this.addEventListener('click', e => {
      // Save before Elm pushes either a nested citation or another page
      // (Open scope, Discussions, etc.). Neither push fires popstate.
      if (e.target.closest('a[href]:not([target="_blank"])')) {
        history.replaceState({...history.state, position: position(e.target)}, '');
      }
    }, {capture:true});
    // Sample synchronously on traversal, not on every scroll or Tab and
    // not on deferred toggle/scrollend events that may arrive too late.
    this.leaving = () => {
      if (!this.restoring && dialog.querySelector('.history')) {
        departingReaders.set(this.visit, position(document.activeElement));
        // A new branch can discard forward entries without revisiting them.
        if (departingReaders.size > 100) departingReaders.delete(departingReaders.keys().next().value);
      }
    };
    window.addEventListener('popstate', this.leaving, true);
  }
  attributeChangedCallback(_, previous, id) {
    if (!previous || previous === id) return;
    this.restore?.disconnect();
    const dialog = this.querySelector('dialog');
    dialog.scrollTop = 0;
    dialog.querySelector('button').focus({preventScroll:true});
    this.restorePosition(dialog);
  }
  restorePosition(dialog) {
    const state = history.state || {};
    this.visit = state.readerVisit || crypto.getRandomValues(new Uint32Array(4)).join('-');
    const saved = departingReaders.get(this.visit) || state.position;
    if (!state.readerVisit || departingReaders.delete(this.visit)) {
      history.replaceState({...state, readerVisit:this.visit, position:saved}, '');
    }
    this.restoring = !!saved;
    if (!saved) return;
    const apply = () => {
      if (!this.restoring || !dialog.querySelector('.history')) return;
      this.restore.disconnect();
      for (const fold of dialog.querySelectorAll('[data-fold]')) {
        fold.open = saved.folds.includes(fold.dataset.fold);
      }
      dialog.scrollTop = saved.top;
      const links = [...dialog.querySelectorAll('a')].filter(a => a.href === saved.href);
      const summary = saved.summary && dialog.querySelector(`[data-fold="${CSS.escape(saved.summary)}"] > summary`);
      (summary || links[saved.occurrence])?.focus({preventScroll:true});
      this.restoring = false;
    };
    this.restore = new MutationObserver(apply);
    this.restore.observe(dialog, {childList:true, subtree:true});
    // A fast response can arrive before Elm's first paint of the dialog.
    queueMicrotask(apply);
  }
  disconnectedCallback() {
    window.removeEventListener('popstate', this.leaving, true);
    this.restore?.disconnect();
    super.disconnectedCallback();
    if (this.opener?.isConnected) {
      for (const [el, top] of this.scrolls) el.scrollTop = top;
    }
  }
});

// A branch or count link can replace a long index with one short row.
// Native Back restoration then runs before Elm puts the tall page back.
// Remember the specific link (a latest note can appear at several levels),
// not the note data, and wait for the collection on cross-page returns.
// Home's cards need the same: each lane grows with the work in it.
function notesLinks({row, start, href}) {
  const scope = row ? `.notes [data-note="${CSS.escape(row)}"]` : ':is(.notes, .floor-cards)';
  const attr = start ? 'data-start' : 'href';
  return document.querySelectorAll(`${scope} a[${attr}="${CSS.escape(start || href)}"]`);
}
let restoringNotes;
// A delayed queue may still be loading when the user moves on.
for (const event of ['pointerdown', 'keydown', 'focusin']) {
  document.addEventListener(event, e => {
    if (event !== 'focusin' || e.target.closest('.notes, .floor')) restoringNotes?.disconnect();
  }, true);
}
document.addEventListener('click', e => {
  if (e.button || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
  const link = e.target.closest(':is(.notes, .floor-cards) a[href]:not([target])');
  if (!link) return;
  // A prefill URL contains the full brief. Its task ID alone identifies
  // the button, even if the brief changes before Back.
  const start = link.dataset.start;
  const href = start ? undefined : link.getAttribute('href');
  const row = link.closest('[data-note]')?.dataset.note;
  const notesPosition = {top:scrollY, start, href, row};
  notesPosition.index = [...notesLinks(notesPosition)].indexOf(link);
  history.replaceState({...history.state, notesPosition}, '');
}, true);
window.addEventListener('popstate', e => {
  restoringNotes?.disconnect();
  const saved = e.state?.notesPosition;
  if (!saved) return;
  const entry = location.href;
  const restore = () => {
    if (location.href !== entry) return observer.disconnect();
    const link = notesLinks(saved)[saved.index];
    if (!link || document.querySelector('dialog[open]')) return;
    observer.disconnect();
    link.focus({preventScroll:true});
    window.scrollTo(0, saved.top);
    // A fresh queue may have grown or shrunk during the detour.
    const bounds = link.getBoundingClientRect();
    if (bounds.top < 0 || bounds.bottom > innerHeight) link.scrollIntoView({block:'center'});
  };
  const observer = restoringNotes = new MutationObserver(restore);
  observer.observe(document.body, {childList:true, subtree:true});
  setTimeout(() => observer.disconnect(), 5000);
});

// The compact picker owns focus across search, effort and reset. Elm
// removes the whole menu on selection, cancellation or navigation.
customElements.define('model-menu', class extends HTMLElement {
  connectedCallback() {
    const picker = this.parentElement;
    this.trigger = this.previousElementSibling;
    this.listeners = new AbortController();
    const {signal} = this.listeners;
    const dismiss = () => this.dispatchEvent(new Event('dismiss'));
    const outside = e => { if (!picker.contains(e.target)) dismiss(); };
    document.addEventListener('pointerdown', outside, {signal});
    document.addEventListener('focusin', outside, {signal});
    picker.addEventListener('keydown', e => {
      if (e.key !== 'Escape' || e.isComposing) return;
      e.preventDefault(); // not the dialog around it too
      dismiss();
    }, {signal});
    // The top layer floats it outside the thread footer's scroll clip.
    // Hang it off the trigger's right edge, growing away from it.
    this.popover = 'manual';
    this.showPopover();
    const place = () => {
      const rect = picker.getBoundingClientRect();
      const page = document.documentElement;
      const above = rect.top - visualViewport.offsetTop;
      const below = visualViewport.height + visualViewport.offsetTop - rect.bottom;
      const up = below < Math.min(260, above);
      this.style.setProperty('--room', Math.max(172, (up ? above : below) - 12) + 'px');
      this.style.right = page.clientWidth - rect.right + 'px';
      this.style.top = up ? 'auto' : rect.bottom + 5 + 'px';
      this.style.bottom = up ? page.clientHeight - rect.top + 5 + 'px' : 'auto';
    };
    visualViewport.addEventListener('resize', place, {signal});
    visualViewport.addEventListener('scroll', place, {signal});
    document.addEventListener('scroll', place, {signal, capture: true});
    // A warning or a new reply can move the trigger under an open menu.
    this.resized = new ResizeObserver(place);
    for (const el of [picker, picker.closest('form') ?? picker, document.body]) this.resized.observe(el);
    place();
    this.querySelector('input').focus({preventScroll:true});
  }
  disconnectedCallback() {
    this.listeners.abort();
    this.resized.disconnect();
    if (document.activeElement === document.body) this.trigger.focus({preventScroll:true});
  }
});

// A conversation's menu (Sidebar.elm). Its row can move under it, which takes
// it out and puts it back: it stays open, with the same item focused.
customElements.define('row-menu', class extends HTMLElement {
  at = 0;
  connectedCallback() {
    const trigger = this.trigger = this.previousElementSibling;
    this.listeners = new AbortController();
    const {signal} = this.listeners;
    const dismiss = () => this.dispatchEvent(new Event('dismiss'));
    const mine = target => trigger.contains(target) || this.contains(target);
    const items = () => [...this.querySelectorAll('[role=menuitem]')];
    document.addEventListener('pointerdown', e => {
      if (mine(e.target)) return;
      dismiss();
      // Only to close it, as anywhere: not to open what was under it too.
      if (!e.target.closest?.('.chat-index') || e.target.closest('.r-more')) return;
      const swallow = new AbortController();
      document.addEventListener('click', click => {
        click.preventDefault();
        click.stopImmediatePropagation();
        swallow.abort();
      }, {capture: true, signal: swallow.signal});
      // A drag or a scroll ends without one.
      for (const end of ['pointerup', 'pointercancel']) {
        document.addEventListener(end, () => setTimeout(() => swallow.abort(), 50), {signal: swallow.signal});
      }
    }, {signal, capture: true});
    document.addEventListener('focusin', e => { if (!mine(e.target)) dismiss(); }, {signal});
    this.addEventListener('focusin', e => { this.at = Math.max(0, items().indexOf(e.target)); }, {signal});
    this.addEventListener('click', rememberPopupClick, {signal});
    for (const el of [trigger, this]) el.addEventListener('keydown', e => {
      if (e.isComposing) return;
      const all = items();
      const to = {ArrowDown: this.at + 1, ArrowUp: this.at - 1, Home: 0, End: -1}[e.key];
      if (to !== undefined) {
        e.preventDefault();
        all.at(to % all.length).focus({preventScroll: true});
      } else if (e.key === 'Escape' || e.key === 'Tab') {
        if (e.key === 'Escape') e.preventDefault(); // Tab goes on from the button
        trigger.focus({preventScroll: true});
        dismiss();
      }
    }, {signal});
    // The top layer takes it out of the list's scroll clip.
    this.popover = 'manual';
    this.showPopover();
    const place = () => {
      const rect = trigger.getBoundingClientRect();
      const page = document.documentElement;
      const up = visualViewport.height + visualViewport.offsetTop - rect.bottom < this.offsetHeight + 12 && rect.top > this.offsetHeight + 12;
      this.style.right = Math.max(8, page.clientWidth - rect.right) + 'px';
      this.style.top = up ? 'auto' : rect.bottom + 3 + 'px';
      this.style.bottom = up ? page.clientHeight - rect.top + 3 + 'px' : 'auto';
    };
    place();
    for (const event of ['resize', 'scroll']) visualViewport.addEventListener(event, place, {signal});
    document.addEventListener('scroll', e => { if (e.target.contains(this)) place(); }, {signal, capture: true});
    // What grows above it moves its row.
    this.moved = new ResizeObserver(place);
    for (const row of this.closest('.chat-list, .chat-results')?.children ?? []) this.moved.observe(row);
    items().at(this.at)?.focus({preventScroll: true});
  }
  disconnectedCallback() {
    this.listeners.abort();
    this.moved.disconnect();
    // Not while its row only moves.
    queueMicrotask(() => {
      if (!this.isConnected && document.activeElement === document.body) this.trigger.focus({preventScroll: true});
    });
  }
});
// The second click of a double one: Undo is where Dismiss was, and a filter
// or a menu can move what's under it.
document.addEventListener('click', e => {
  if (e.target.closest?.('.r button, .r-more, .chat-filters button, .chat-archive, .since button')) rememberPopupClick(e);
}, true);

// Arrow keys move the active descendant, not DOM focus. Reveal it after
// Elm has replaced the results, without moving the input or its dialog.
customElements.define('model-options', class extends HTMLElement {
  static observedAttributes = ['data-index', 'data-query'];
  attributeChangedCallback() {
    requestAnimationFrame(() => {
      if (!this.isConnected) return;
      const active = this.querySelector('[aria-selected=true]');
      if (!active) return;
      const bottom = active.offsetTop + active.offsetHeight;
      if (active.offsetTop < this.scrollTop) this.scrollTop = active.offsetTop;
      else if (bottom > this.scrollTop + this.clientHeight) this.scrollTop = bottom - this.clientHeight;
    });
  }
});

// Don't scroll an approval out from under a pointer or a keyboard reviewer.
function reviewing(history) {
  if (history.querySelector('.chat-document :is(button, input, select, textarea, summary, a[href], label):hover')) return true;
  const focus = document.activeElement;
  return history.contains(focus) && !!focus.closest('.chat-document');
}

// Earlier messages were added above what's being read, or left out: hold
// what is being read, or follow the end. Elm sets data-start (conversation
// and messages left out) before it touches the rows, so measure here. A port
// can arrive after the paint, when there's nothing left to measure.
customElements.define('chat-history', class extends HTMLElement {
  static observedAttributes = ['data-start'];
  // data-below offers the way back to the end. Elm doesn't know the
  // attribute, so it leaves it alone. A reply that grows is followed a
  // moment later, so only offer once the end stays out of view. The margin
  // is the one Elm stops following at.
  offer = 0;
  check = () => {
    if (this.scrollTop + this.clientHeight >= this.scrollHeight - 24) {
      clearTimeout(this.offer);
      this.offer = 0;
      this.toggleAttribute('data-below', false);
    } else this.offer ||= setTimeout(() => this.toggleAttribute('data-below', true), 150);
  };
  height = 0;
  sizes = new ResizeObserver(() => {
    // Something over or under it grew: stay at the end if he was there.
    const atEnd = this.scrollTop + this.height >= this.scrollHeight - 24;
    if (this.clientHeight < this.height && atEnd && !reviewing(this)) this.scrollTop = this.scrollHeight;
    this.height = this.clientHeight;
    this.check();
  });
  watch = () => { for (const el of [this, ...this.children]) this.sizes.observe(el); };
  rows = new MutationObserver(this.watch);
  connectedCallback() {
    this.addEventListener('scroll', this.check, {passive: true});
    this.rows.observe(this, {childList: true});
    this.watch();
  }
  disconnectedCallback() {
    this.sizes.disconnect();
    this.rows.disconnect();
  }
  attributeChangedCallback(_, previous, start) {
    const thread = value => value?.slice(0, value.lastIndexOf('/'));
    if (previous === start || thread(previous) !== thread(start)) return;
    const stay = reviewing(this);
    const view = this.getBoundingClientRect().top;
    // Put the first row that survives back where it was: not the opener at
    // the top or a reply's name, which stay above the messages that come
    // and go.
    const rows = [];
    for (const el of this.querySelectorAll('.chat-transcript .chat-message:not(.chat-source:first-of-type) > :not(strong), .chat-document, .chat-refs')) {
      const box = el.getBoundingClientRect();
      if (box.height && box.bottom > view) rows.push([el, box.top]);
    }
    const below = this.scrollHeight - this.scrollTop;
    const focus = this.contains(document.activeElement) ? document.activeElement : null;
    // The browser would hold on to the opener too.
    this.style.overflowAnchor = 'none';
    // Once Elm has changed the rows, before the browser shows them.
    queueMicrotask(() => {
      if (!this.isConnected) return;
      const follow = this.dataset.follow === 'true';
      const kept = rows.find(([el]) => this.contains(el));
      if (follow && !stay) this.scrollTop = this.scrollHeight;
      else if (kept) this.scrollTop += kept[0].getBoundingClientRect().top - kept[1];
      else this.scrollTop = this.scrollHeight - below;
      // Moving a row, or removing the last button, drops its focus.
      if (focus && document.activeElement === document.body) {
        (focus.isConnected ? focus : this).focus({ preventScroll: true });
      }
      requestAnimationFrame(() => { this.style.overflowAnchor = ''; });
    });
  }
});

// The open proposal. Elm sets data-view (what it shows, and which version)
// before it touches the text, so measure here. A new version, or its edits
// shown in place, keep the passage being read where it is. The history and
// the editor start at the top, and leave the text where it was.
customElements.define('draft-scroll', class extends HTMLElement {
  static observedAttributes = ['data-view'];
  place = 0;
  attributeChangedCallback(_, previous, view) {
    if (!previous || previous === view || !this.isConnected) return;
    const kind = value => value.slice(0, value.indexOf('/'));
    if (kind(previous) !== kind(view)) {
      if (kind(previous) === 'reading') this.place = this.scrollTop;
      queueMicrotask(() => { this.scrollTop = kind(view) === 'reading' ? this.place : 0; });
      return;
    }
    if (kind(view) !== 'reading') return;
    const passages = () => [...this.querySelectorAll('.markdown :is(p, h1, h2, h3, h4, li, tr, pre)')].filter(el => el.textContent.trim());
    const top = this.getBoundingClientRect().top;
    const before = passages().map(el => ({ text: el.textContent, box: el.getBoundingClientRect() }))
      .filter(({ box }) => box.bottom > top).map(({ text, box }) => [text, box.top]);
    const atTop = this.scrollTop === 0;
    this.style.overflowAnchor = 'none';
    queueMicrotask(() => {
      const after = passages().map(el => [el.textContent, el.getBoundingClientRect().top]);
      for (const [text, y] of atTop ? [] : before) {
        const same = after.filter(([t]) => t === text).map(([, now]) => now - y).sort((a, b) => Math.abs(a) - Math.abs(b));
        if (!same.length) continue;
        this.scrollTop += same[0];
        break;
      }
      requestAnimationFrame(() => { this.style.overflowAnchor = ''; });
    });
  }
});

// Deciding, saving or closing something in the panel removes the control
// that did it. Leave the focus with the proposal, not on the page.
let reviewed = null;
const reviewLeft = new MutationObserver(() => {
  if (!reviewed || reviewed.isConnected || document.activeElement !== document.body) return;
  reviewed = null;
  document.querySelector('.review .draft-scroll')?.focus({ preventScroll: true });
});
document.addEventListener('focusin', ({target}) => {
  const panel = target.closest('.review');
  reviewed = panel && target;
  reviewLeft.disconnect();
  if (panel) reviewLeft.observe(panel, { childList: true, subtree: true });
});

// Its two menus close on using anything else, and on Escape.
function closeDraftMenus(target) {
  for (const more of document.querySelectorAll('.draft-more[open]')) if (!more.contains(target) || target.closest('.menu')) more.open = false;
  const history = document.querySelector('.draft-history[aria-expanded=true]');
  if (history && !history.parentElement.contains(target)) history.click();
}
document.addEventListener('click', ({target, isTrusted}) => { if (isTrusted && target.isConnected) closeDraftMenus(target); });
document.addEventListener('keydown', e => {
  if (e.key !== 'Escape' || e.defaultPrevented || e.isComposing || document.querySelector('dialog[open]')) return;
  const open = document.querySelector('.draft-more[open] > summary, .draft-history[aria-expanded=true]');
  if (open) { open.focus(); closeDraftMenus(document.body); }
});

// Keyed reorders preserve the link, but moving it via remove/insert can
// blur it. Restore focus only for a reinserted link, never a replacement,
// and don't scroll: Home is long, and the reader may be far from the card.
document.addEventListener('focusin', ({target}) => {
  if (!target.matches('.floor-updates a, .floor-cards > :is(a, button), .inbox-hits a')) return;
  const list = target.parentNode;
  const observer = new MutationObserver(records => {
    if (document.activeElement === document.body && target.parentNode === list &&
        records.some(r => Array.from(r.removedNodes).includes(target))) {
      observer.disconnect();
      target.focus({preventScroll:true});
    }
  });
  observer.observe(list, {childList:true});
  target.addEventListener('blur', () => setTimeout(() => observer.disconnect(), 0), {once:true});
});

// The same for anything in a conversation's row. One that leaves the list,
// as when it is archived, passes the focus to the one that takes its place.
document.addEventListener('focusin', ({target}) => {
  const row = target.closest('.chat-list > .r'), list = row?.parentNode;
  if (!row) return;
  const at = [...list.querySelectorAll('.r')].indexOf(row);
  const observer = new MutationObserver(records => {
    if (document.activeElement !== document.body || !records.some(r => Array.from(r.removedNodes).includes(row))) return;
    observer.disconnect();
    const rows = list.querySelectorAll('.r');
    // A menu that closed as its row moved gives it back to its button.
    const next = target.isConnected ? target
      : row.isConnected ? row.querySelector(target.closest('row-menu') ? '.r-more' : '.r-title')
      : rows[Math.min(at, rows.length - 1)]?.querySelector('.r-title');
    next?.focus({preventScroll: true});
  });
  observer.observe(list, {childList: true});
  target.addEventListener('blur', () => setTimeout(() => observer.disconnect(), 0), {once: true});
});

// A note can move between Needs you and Open questions while typing.
// Only follow the same revision in the same rail, never a replacement
// question, a navigation or an explicit change of focus.
document.addEventListener('focusin', ({target}) => {
  const rail = target.closest('.question-sections');
  if (!rail || !target.matches('[data-note] textarea[data-answer-key]')) return;
  const key = target.dataset.answerKey;
  const observer = new MutationObserver(records => {
    if (document.activeElement !== document.body ||
        !records.some(r => Array.from(r.removedNodes).some(node => node.contains(target)))) return;
    const field = rail.querySelector(`textarea[data-answer-key="${CSS.escape(key)}"]`);
    if (!field?.isConnected || field.value !== target.value) return;
    observer.disconnect();
    field.focus();
    field.setSelectionRange(target.selectionStart, target.selectionEnd, target.selectionDirection);
  });
  observer.observe(rail, {childList:true, subtree:true});
  target.addEventListener('blur', () => setTimeout(() => observer.disconnect(), 0), {once:true});
});

// Keep / available for typing paths, and don't steal it from another overlay.
document.addEventListener('keydown', e => {
  if (e.key !== '/' || e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || e.isComposing ||
      e.target.isContentEditable || e.target.closest?.('input, textarea, select') ||
      document.querySelector('dialog[open], .modal-backdrop, :popover-open, .picker')) return;
  const search = document.getElementById('note-search');
  if (search) {
    e.preventDefault();
    search.focus();
    search.select();
    return;
  }
  const find = document.getElementById('find-work');
  if (find) {
    e.preventDefault();
    find.click();
  }
});

import './viewer.js';

// Native popovers handle Escape and outside clicks. Also dismiss on SPA
// navigation and when tabbing out into the page underneath the history.
function closeActivity() {
  document.getElementById('recent-activity')?.hidePopover?.();
}
window.addEventListener('popstate', closeActivity);
document.addEventListener('click', e => {
  if (e.target.closest('#recent-activity a')) closeActivity();
});
document.addEventListener('focusin', e => {
  if (!e.target.closest('#recent-activity, .live')) closeActivity();
});

// A count's panel covers the thread, so it closes on Escape, on using
// anything else on the page, and on following it to a turn below it.
function closeCounts(keep) {
  for (const panel of document.querySelectorAll('.chat-count[open]')) if (!panel.contains(keep)) panel.open = false;
}
for (const event of ['click', 'focusin']) document.addEventListener(event, ({target}) => {
  if (target.isConnected && !target.closest('dialog')) closeCounts(target);
});
document.addEventListener('click', ({target}) => {
  if (target.closest('.chat-count a[href^="/conversations/"]')) closeCounts();
});
document.addEventListener('keydown', e => {
  if (e.key !== 'Escape' || e.defaultPrevented || e.isComposing || document.querySelector('dialog[open]')) return;
  const summary = document.querySelector('.chat-count[open] > summary');
  if (summary?.parentElement.contains(document.activeElement)) summary.focus();
  closeCounts();
});

// Only the in-memory draft sees file contents, never session storage.
async function attachImages(input, files) {
  const draft = input.dataset.draft;
  if (input.dataset.reading) {
    alert('These images were not added. Wait for the previous previews, then select or paste again.');
    return;
  }
  if (input.disabled) return;
  if (files.length + input.form.querySelectorAll('.private-thumb').length > 16 ||
      files.some(f => !['image/png', 'image/jpeg'].includes(f.type) || f.size > 5242880)) {
    alert('Choose up to 16 PNG or JPEG images of at most 5 MiB each.');
    return;
  }
  input.dataset.reading = 'true';
  try {
    const detail = await Promise.all(files.map(file => new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result);
      reader.onerror = reject;
      reader.readAsDataURL(file);
    })));
    if (input.isConnected && input.dataset.draft === draft) {
      input.dispatchEvent(new CustomEvent('images', {detail}));
    }
  } catch {
    alert('Could not read the selected images.');
  } finally {
    delete input.dataset.reading;
  }
}
document.addEventListener('change', e => {
  if (!e.target.matches('.private-upload input')) return;
  attachImages(e.target, Array.from(e.target.files));
  e.target.value = '';
});
document.addEventListener('paste', e => {
  const input = e.target.closest('.chat-composer')?.querySelector('.private-upload input');
  if (input && e.clipboardData.files.length) {
    e.preventDefault();
    attachImages(input, Array.from(e.clipboardData.files));
  }
});
for (const name of ['submit', 'keydown']) {
  document.addEventListener(name, e => {
    if (name === 'keydown' && (e.key !== 'Enter' || e.target.closest?.('a'))) return;
    if (e.target.closest?.('.chat-composer')?.querySelector('[data-reading]')) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, true);
}

// The mirror gives us the typed path's actual line boxes, even inside a
// wrapped, scrolling draft. Float the list outside the footer's scroll clip.
function positionNoteOptions() {
  const list = document.getElementById('note-options');
  if (!list) return;
  const mirror = list.parentElement.querySelector('.note-mirror');
  const box = list.parentElement.querySelector('textarea');
  mirror.style.width = box.clientWidth + 'px';
  mirror.scrollTop = box.scrollTop;
  const anchor = mirror.querySelector('.chat-object');
  const lastLine = () => Array.from(anchor.getClientRects()).at(-1);
  let line = lastLine();
  const bounds = box.getBoundingClientRect();
  // A preview can lower the reply's height cap without scrolling its caret.
  // Correct only on shrink, never when the user scrolls away from the token.
  if (line && box === document.activeElement && bounds.height < Number(mirror.dataset.fieldHeight) && line.bottom > bounds.bottom) {
    box.scrollTop += Math.ceil(line.bottom - bounds.bottom);
    mirror.scrollTop = box.scrollTop;
    line = lastLine();
  }
  mirror.dataset.fieldHeight = bounds.height;
  const top = window.visualViewport.offsetTop;
  const bottom = top + window.visualViewport.height;
  if (!line || line.bottom < Math.max(top, bounds.top) || line.top > Math.min(bottom, bounds.bottom)) {
    // Release arrow keys as well as Enter once the anchor has scrolled away.
    box.dispatchEvent(new Event('dismisspaths'));
    return;
  }
  const above = line.top - top;
  const below = bottom - line.bottom;
  const up = below < Math.min(innerHeight * 0.28 + 12, above);
  list.style.setProperty('--room', Math.max(0, (up ? above : below) - 12) + 'px');
  list.style.left = Math.max(8, Math.min(line.left - 28, document.documentElement.clientWidth - list.offsetWidth - 8)) + 'px';
  list.style.top = (up ? line.top - list.offsetHeight - 4 : line.bottom + 4) + 'px';
  list.style.visibility = 'visible';
}
document.addEventListener('scroll', e => {
  if (e.target.id !== 'note-options') positionNoteOptions();
}, true);
window.visualViewport.addEventListener('resize', positionNoteOptions);
window.visualViewport.addEventListener('scroll', positionNoteOptions);

// Replace synchronously: a round trip through an Elm port can race the next
// keystroke. Keep the textarea focused and take the normal draft input path.
function insertNotePath(event, option) {
  const box = document.querySelector('.chat-composer textarea:focus');
  const {start, caret, end} = option.parentElement.dataset;
  if (!box || box.disabled || box.selectionStart !== +caret || box.selectionEnd !== +caret) return;
  event.preventDefault();
  if (event.type === 'click') rememberPopupClick(event);

  // Unlike setRangeText, native insertText participates in undo/redo.
  // Mark its synchronous input so the inserted slash doesn't reopen the list.
  box.setSelectionRange(+start, +end);
  const completed = e => { e.completed = true; };
  box.addEventListener('input', completed, true);
  try {
    if (document.execCommand?.('insertText', false, option.dataset.path)) return;
  } finally {
    box.removeEventListener('input', completed, true);
  }
  box.setRangeText(option.dataset.path, +start, +end, 'end');
  box.dispatchEvent(Object.assign(new Event('input', {bubbles:true}), {completed:true}));
}
// Capture before Elm commits a model or reset and removes the menu.
document.addEventListener('click', e => {
  const control = e.target.closest('model-menu button, model-menu [role=option]');
  if (control) rememberPopupClick(e, control);
}, true);
document.addEventListener('mousedown', e => {
  if (e.target.closest('#note-options')) e.preventDefault();
});
document.addEventListener('click', e => {
  const option = e.target.closest('#note-options [role=option]');
  if (option) insertNotePath(e, option);
});
document.addEventListener('keydown', e => {
  if (e.key !== 'Enter' || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey || e.isComposing ||
      !e.target.matches?.('.chat-composer textarea')) return;
  const option = document.querySelector('#note-options [aria-selected=true]');
  if (option && getComputedStyle(option).visibility === 'visible') insertNotePath(e, option);
});

// boot.js: what fab's Elm app can't do itself. Loaded in <head>, after
// themes.js, so the page paints in its colour scheme; fab.start() runs the
// app once app.js is loaded and wires its ports:
//
//   setTheme   a scheme's slug ("" follows the system: Rosé Pine, or Rosé
//              Pine Dawn in light mode), kept in localStorage
//   listen     follow GET /v1/events (?ws= for one workstream's); each
//              entry's type goes to `feed`, the stream's health to `live`
//   systemDark the system's light or dark preference, as it changes
//   themeChanged a scheme picked in another tab
//
// A page without the Elm app (web/dang) has the scheme alone, and follows it.
(function () {
  "use strict";
  var KEY = "fab-theme";
  var themes = window.FAB_THEMES || [];
  var bySlug = {};
  themes.forEach(function (t) { bySlug[t.slug] = t; });
  var dark = window.matchMedia("(prefers-color-scheme: dark)");
  var root = document.documentElement;

  function stored() {
    try { return localStorage.getItem(KEY) || ""; } catch (e) { return ""; }
  }
  var choice = stored();

  function resolve(c) {
    return bySlug[c] || bySlug[dark.matches ? "rose-pine" : "rose-pine-dawn"] || themes[0];
  }

  // The favicon is Lucide's factory, in the scheme's accent on its
  // background, so it reads on any tab strip.
  function favicon(t) {
    var c = t.colors;
    var svg = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">' +
      '<rect width="24" height="24" rx="6" fill="' + c[13] + '"/>' +
      '<g transform="translate(4 4) scale(.667)" fill="none" stroke="' + c[0] + '" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">' +
      '<path d="M12 16h.01"/><path d="M16 16h.01"/><path d="M8 16h.01"/>' +
      '<path d="M3 19a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V8.5a.5.5 0 0 0-.769-.422l-4.462 2.844A.5.5 0 0 1 15 10.5v-2a.5.5 0 0 0-.769-.422L9.77 10.922A.5.5 0 0 1 9 10.5V5a2 2 0 0 0-2-2H5a2 2 0 0 0-2 2z"/>' +
      "</g></svg>";
    var link = document.querySelector("link[rel=icon]");
    if (!link) {
      link = document.createElement("link");
      link.rel = "icon";
      link.type = "image/svg+xml";
      document.head.appendChild(link);
    }
    link.href = "data:image/svg+xml," + encodeURIComponent(svg);
  }

  function apply() {
    var t = resolve(choice);
    if (!t) return;
    t.colors.forEach(function (hex, i) {
      root.style.setProperty("--base0" + i.toString(16).toUpperCase(), hex);
    });
    root.dataset.variant = t.variant;
    root.style.colorScheme = t.variant;
    var meta = document.querySelector("meta[name=theme-color]");
    if (!meta) {
      meta = document.createElement("meta");
      meta.name = "theme-color";
      document.head.appendChild(meta);
    }
    meta.content = t.colors[0];
    favicon(t);
  }
  apply();
  dark.addEventListener("change", apply);

  // A scheme picked in another tab. The Elm app, if any, is told. A page in the
  // back/forward cache gets the event once it is shown again.
  var tellApp = null;
  window.addEventListener("storage", function (e) {
    if (e.key !== KEY) return;
    choice = e.newValue || "";
    apply();
    if (tellApp) tellApp(choice);
  });

  // Every feed entry type the API streams (see Broker in the runner).
  var FEED = ["workstream.created", "workstream.models", "workstream.error", "event", "step", "step.refused", "transition",
    "agent.added", "agent.state", "agent.sent", "agent.paused", "agent.resumed", "agent.resume-failed", "agent.stopped", "question.asked",
    "question.answered", "question.closed", "question.reopened", "report.added", "note", "note.recorded",
    "delivery.receipt", "delivery.plan", "delivery.open", "delivery.withdraw", "delivery.update", "delivery.close", "delivery.answer", "delivery.report", "delivery.finish",
    "notification.recorded", "notification.delivered", "notification.withdrawn", "notification.refused",
    "note.answered", "note.ready", "note.relay-failed", "prompt.added", "prompt.removed", "deleted", "scope.moved"];

  // Tab-local: reloading one conversation must not pick up another tab's edits.
  var DRAFTS = "fab-conversation-drafts";
  function drafts() {
    try { return JSON.parse(sessionStorage.getItem(DRAFTS) || "{}"); }
    catch (e) { return null; }
  }

  const PANELS = 'fab-closed-panels';
  function closedPanels() {
    try { return JSON.parse(localStorage.getItem(PANELS) || '[]'); }
    catch (e) { return []; }
  }

  // What the owner has typed and ticked to open pull requests with, by workstream
  // (Opening.elm). Outlives the tab, for the next time fab asks.
  const OPENINGS = 'fab-openings', KEPT_OPENINGS = 30;
  function openings() {
    try { return JSON.parse(localStorage.getItem(OPENINGS) || '{}'); }
    catch (e) { return {}; }
  }
  function saveOpening(ws, fields) {
    const all = openings();
    delete all[ws]; // so that the oldest come first
    all[ws] = fields;
    for (const old of Object.keys(all).slice(0, -KEPT_OPENINGS)) delete all[old];
    try { localStorage.setItem(OPENINGS, JSON.stringify(all)); } catch (e) { /* for this page only */ }
    return all;
  }

  window.fab = {
    start: function () {
      // Review controls can move between the clicks of one double-click
      // (saving an edit reveals Accept, accepting leaves a link to the note,
      // answering the chief reveals its next request). Browsers
      // can reset click.detail when the target changes. Also check position
      // and time across controls. Keyboard clicks have no pointer detail.
      // Paging and picking from the list are meant to be clicked quickly, but
      // opening one can put its Accept under the second click. Folding the
      // list and showing the edits are switches: a second click undoes the first.
      let reviewClick;
      document.addEventListener("click", function (e) {
        const previous = reviewClick;
        reviewClick = null;
        const opens = e.target.closest?.(".review-open, .chat-ref, #review-toggle, #review-bar, .review-fold, .draft-changed");
        if (!e.detail || !opens && !e.target.closest?.(".chat-document button, .review :is(button:not(.draft-pager *, .draft-viewing *), .proposal-receipt a), .chat-prompts .need button")) return;
        reviewClick = { x: e.clientX, y: e.clientY, at: e.timeStamp };
        if (opens) return;
        if (e.detail > 1 || (previous && e.timeStamp - previous.at < 600 &&
            Math.hypot(e.clientX - previous.x, e.clientY - previous.y) < 12)) {
          e.preventDefault();
          e.stopImmediatePropagation();
        }
      }, true);

      var app = window.Elm.Main.init({
        node: document.getElementById("app"),
        flags: { readerDepth: history.state?.readerDepth || 0, themes: themes, theme: choice, dark: dark.matches, now: Date.now(), drafts: drafts(),
          width: innerWidth, closedPanels: closedPanels(),
          documentId: crypto.getRandomValues(new Uint32Array(4)).join("-") },
      });
      // Reader pushes retain the public deep link. Traversing an entry
      // restores its own depth and presentation, even for A → B → A.
      app.ports.pushReader.subscribe(([url, readerDepth]) => {
        history.pushState({readerDepth}, '', url);
      });
      window.addEventListener('popstate', e => app.ports.readerDepth.send(e.state?.readerDepth || 0));
      // A cached document has an older Elm model than the tab's storage.
      window.addEventListener("pageshow", function (e) {
        if (e.persisted) app.ports.restoreDrafts.send(drafts());
      });
      // Image previews can move the field without a scroll or viewport change.
      // Observe the list too, so its removal ends the observation.
      const noteLayout = new ResizeObserver(revealNoteOption);
      function revealNoteOption() {
        const list = document.getElementById('note-options');
        if (!list) return noteLayout.disconnect();
        noteLayout.observe(list);
        noteLayout.observe(list.closest('.chat-composer'));
        noteLayout.observe(list.parentElement);
        positionNoteOptions();
        list.querySelector('[aria-selected=true]')?.scrollIntoView({block:'nearest'});
      }
      app.ports.revealNoteOption.subscribe(() => requestAnimationFrame(revealNoteOption));
      // An Elm port runs a timer after the update that sent it, or many on a
      // busy page, which can be unloaded first. So keep what was typed until
      // its save arrives, and store it on the way out if it hasn't.
      let typed = null;
      document.addEventListener("input", ({target}) => {
        if (!target.matches(".chat-composer textarea")) return;
        typed = { key: target.form.querySelector("[data-draft]").dataset.draft, draft: { body: target.value } };
      }, true);
      // Sent by now, for all this page will know: come back with a warning.
      for (const name of ["submit", "keydown"]) document.addEventListener(name, e => {
        if (name === "keydown" && !(e.key === "Enter" && e.ctrlKey)) return;
        if (typed && e.target.closest?.(".chat-composer")) typed.draft.uncertain = true;
      }, true);
      window.addEventListener("pagehide", function () {
        const current = drafts();
        if (!typed || !current) return;
        const { key, draft } = typed;
        typed = null;
        current[key] = { choice: {}, uncertain: false, ...current[key], ...draft, submission: "" };
        try { sessionStorage.setItem(DRAFTS, JSON.stringify(current)); }
        catch (e) { /* the page is going, with nobody to tell */ }
      });
      app.ports.saveDraft.subscribe(function ([key, draft, expected]) {
        if (typed?.key === key && (!draft || draft.body === typed.draft.body)) typed = null;
        try {
          var current = drafts();
          // A receipt may run before pageshow restores the newer document's edits.
          if (expected && current[key]?.submission !== expected) {
            app.ports.restoreDrafts.send(current);
            return;
          }
          if (draft === null) delete current[key];
          else current[key] = draft;
          sessionStorage.setItem(DRAFTS, JSON.stringify(current));
        } catch (e) { app.ports.draftStorageFailed.send(null); }
      });
      // As above: an edit can be typed and its save not have arrived.
      let edited = null;
      document.addEventListener('input', ({target}) => {
        if (target.matches('[data-opening] [data-field]')) edited = target;
      }, true);
      window.addEventListener('pagehide', () => {
        if (!edited) return;
        const ws = edited.closest('[data-opening]')?.dataset.opening, {field, base} = edited.dataset;
        if (!ws) return;
        const fields = openings()[ws] || {}, was = fields[field];
        const earlier = !was ? [] : was.base === base || was.text === base ? was.earlier : [was.text, ...was.earlier];
        const text = edited.type === 'checkbox' ? (edited.checked ? 'on' : 'off') : edited.value;
        saveOpening(ws, { ...fields, [field]: { base, text, earlier } });
      });
      app.ports.saveOpening.subscribe(([ws, fields]) => {
        edited = null;
        app.ports.openings.send(saveOpening(ws, fields));
      });
      app.ports.openings.send(openings());
      window.addEventListener('storage', e => { if (e.key === OPENINGS) app.ports.openings.send(openings()); });
      dark.addEventListener("change", function () { app.ports.systemDark.send(dark.matches); });

      app.ports.setTheme.subscribe(function (slug) {
        choice = slug || "";
        try {
          if (choice) localStorage.setItem(KEY, choice);
          else localStorage.removeItem(KEY);
        } catch (e) { /* kept for this page only */ }
        apply();
      });
      tellApp = app.ports.themeChanged.send;

      // One replaceable tail for the visible running conversation. Ignore
      // callbacks queued by a previous stream, even after A → B → A.
      var reply = null, watching = null;
      function watchReply(target) {
        // The third component counts accepted inputs. A 204 or terminal
        // event ends this turn, not a follow-up sent by another device.
        if (reply && target && target.every((part, i) => part === watching[i])) return;
        if (reply) reply.close();
        reply = null;
        watching = target;
        if (!target || document.hidden) return;
        const [name, generation] = target;
        const current = reply = new EventSource('/v1/conversations/' + encodeURIComponent(name) + '/live');
        current.onmessage = function (e) {
          if (reply !== current) return;
          const frame = JSON.parse(e.data);
          if (!frame) current.close();
          app.ports.replyFrame.send([generation, frame]);
        };
        current.onerror = function () {
          if (reply === current) app.ports.replyFrame.send([generation, false]);
        };
      }
      app.ports.watchReply.subscribe(watchReply);

      // Check on both sides of the paint: a live update can move or disable
      // the control, and focus can arrive after the request.
      app.ports.followChat.subscribe(function (name) {
        const history = document.getElementById('history-' + name);
        if (!history || reviewing(history)) return;
        requestAnimationFrame(() => {
          if (history.isConnected && !reviewing(history)) history.scrollTop = history.scrollHeight;
        });
      });

      // After Elm paints, reveal the match through both disclosure levels
      // and any nested scrollers (e.g. a long result inside the history).
      app.ports.revealChat.subscribe(function (id) {
        requestAnimationFrame(function () {
          const target = document.getElementById(id);
          if (!target) return;
          for (let node = target.parentElement; node; node = node.parentElement) {
            if (node.tagName === 'DETAILS') node.open = true;
          }
          target.focus({ preventScroll: true });
          target.scrollIntoView({ block: 'center' });
        });
      });

      app.ports.savePanels.subscribe(ids => {
        try { localStorage.setItem(PANELS, JSON.stringify(ids)); } catch (e) { /* for this page only */ }
      });

      // Scroll the list, never the page around it.
      app.ports.revealDraft.subscribe(([slot, focus]) => requestAnimationFrame(() => {
        const row = document.querySelector(`.review-row[data-slot="${slot}"]`), list = row?.closest('.review-rows');
        if (list) {
          const at = row.getBoundingClientRect(), view = list.getBoundingClientRect();
          if (at.top < view.top) list.scrollTop += at.top - view.top - 30; // its group's name
          else if (at.bottom > view.bottom) list.scrollTop += at.bottom - view.bottom + 6;
        }
        if (focus) document.getElementById('draft-' + slot)?.focus({ preventScroll: true });
      }));

      // Keep the requested scope even when navigating in a hidden tab.
      var source = null, stream = null, catchUp = false;
      // How far the feed had got when the page was served, then as heard.
      // The server says "resume" if it has moved on: a change made between
      // a page's first reads and its stream is not missed.
      var seen = document.querySelector('meta[name="fab-cursor"]').content;
      app.ports.listen.subscribe(listen);
      function listen(ws) {
        if (source && stream === ws) return;
        stream = ws;
        if (document.hidden) return suspend();
        if (source) source.close();
        const current = source = new EventSource("/v1/events?" + (ws ? "ws=" + encodeURIComponent(ws) + "&" : "") + "seen=" + seen);
        current.onopen = function () {
          if (source !== current) return;
          // Live catches up the chat index. The new stream has no cursor,
          // so refresh the current page too, once we're listening again.
          app.ports.live.send(true);
          app.ports.questionChange.send("");
          if (catchUp) {
            catchUp = false;
            app.ports.feed.send("resume");
          }
        };
        current.onerror = function () {
          if (source === current) app.ports.live.send(false);
        };
        var kick = function (e) {
          if (source !== current) return;
          seen = Math.max(seen, e.lastEventId);
          if (e.type === 'cursor') return;
          if (['note', 'note.recorded', 'note.answered'].includes(e.type)) {
            // Only the path is needed for targeted inline question reads.
            let path;
            try { path = JSON.parse(e.data).data.id; } catch (_) {}
            app.ports.questionChange.send(typeof path === 'string' ? path : '');
          } else if (e.type === 'scope.moved' || e.type === 'deleted') {
            app.ports.questionChange.send('');
          }
          if (['transition', 'workstream.created'].includes(e.type)) {
            try {
              const {ws, data} = JSON.parse(e.data);
              const phase = data.to ?? data.phase;
              if (ws && phase) app.ports.phaseChange.send([ws, phase]);
            } catch (_) {}
          } else if (['resume', 'scope.moved', 'deleted'].includes(e.type)) {
            // Some were missed, or a path now names something else.
            app.ports.phaseChange.send(['', '']);
          }
          app.ports.feed.send(e.type || "message");
        };
        // A new consumer can write several events in the same batch.
        let needsTimer;
        current.addEventListener('needs.changed', e => {
          clearTimeout(needsTimer);
          needsTimer = setTimeout(() => kick(e), 150);
        });
        current.onmessage = kick;
        ["cursor", "resume"].concat(FEED).forEach(function (t) { current.addEventListener(t, kick); });
      }

      // Leave HTTP/1.1 connection slots for reads and controls across tabs.
      function suspend() {
        if (source) source.close();
        source = null;
        catchUp = true;
        app.ports.live.send(false);
        if (reply) {
          reply.close();
          reply = null;
          app.ports.replyFrame.send([watching[1], false]);
        }
      }
      function resume() {
        if (document.hidden) return;
        if (stream !== null) listen(stream);
        watchReply(watching);
      }
      document.addEventListener('visibilitychange', function () {
        if (document.hidden) suspend();
        else resume();
      });
      window.addEventListener('pagehide', suspend);
      window.addEventListener('pageshow', function (e) {
        if (e.persisted) resume();
      });
    },
  };
})();
