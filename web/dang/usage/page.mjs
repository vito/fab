// What page.dang asks of the document, and the element that hears the chart.

const scroller = () => document.querySelector('#app #usage-scroll');

export const standing = () => {
  const page = document.querySelector('#app .usage');
  if (!page) return null;
  const folds = Array.from(page.querySelectorAll('details[data-fold]'));
  const names = all => all.map(el => el.dataset.fold);
  return { folds: names(folds), unfolded: names(folds.filter(el => el.open)), offset: scroller()?.scrollLeft ?? null };
};

export const scrollChart = ({ offset }) => { if (scroller()) scroller().scrollLeft = offset; };

export const begin = () => {
  if (!customElements.get('usage-pointing')) customElements.define('usage-pointing', Pointing);
};

// Where the mouse last was, whatever the chart then. Parked, it can enter another
// column after Back or a tap, and WebKit even sends a mousemove at the old place.
let mouse = null;
// Whether a finger or a pen began the click to come: WebKit can say a tap's is a
// mouse's.
let touched = false;

const events = ['mousemove', 'mouseenter', 'mouseleave', 'wheel', 'focus', 'pointerdown', 'mousedown', 'click'];

class Pointing extends HTMLElement {
  connectedCallback() {
    this.plot = this.parentElement;
    // As they come down to a column: some don't bubble.
    for (const type of events) this.plot.addEventListener(type, this, { capture: true, passive: type !== 'mousedown' });
  }

  disconnectedCallback() {
    for (const type of events) this.plot.removeEventListener(type, this, { capture: true });
  }

  handleEvent(e) {
    const hovering = this.getAttribute('hovering');
    if (e.type === 'mouseleave') {
      if (!e.target.matches('.usage-columns') || !hovering) return;
      mouse = null;
      return this.tell({ on: 'leave' });
    }
    const column = e.target.closest?.('.usage-column');
    if (!column) return;
    const index = Number(column.value);
    const hover = () => { if (hovering !== column.value) this.tell({ on: 'hover', index }); };
    switch (e.type) {
      case 'mousemove': {
        const at = `${e.clientX},${e.clientY}`;
        if (at === mouse) return;
        mouse = at;
        return hover();
      }
      // Scrolling moves columns under a mouse that stays. A wheel previews again
      // after a pin, and then it is the column entered: the wheel's target can stay
      // the same throughout.
      case 'mouseenter': return hovering && e.target === column ? hover() : undefined;
      case 'wheel': return hovering ? undefined : hover();
      case 'focus': return hovering || column.getAttribute('aria-pressed') !== 'true' ? this.tell({ on: 'focus', index }) : undefined;
      case 'pointerdown': touched = e.pointerType !== 'mouse'; return;
      // The focus would pin the column, and grow what is said of it, moving the
      // column from under the mouse before the click.
      case 'mousedown': if (e.button === 0 && this.getAttribute('drills') === 'true') e.preventDefault(); return;
      // A key's click has no count. Older clicks have one, and no pointerType.
      case 'click': {
        const by = touched ? 'touch' : (e.pointerType ?? 'mouse') === 'mouse' && e.detail > 0 ? 'mouse' : 'key';
        touched = false;
        return this.tell({ on: 'press', index, by });
      }
    }
  }

  tell(what) {
    this.value = JSON.stringify(what);
    this.dispatchEvent(new Event('change', { bubbles: true }));
  }
}
