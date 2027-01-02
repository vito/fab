// A popup can appear or vanish between the clicks of one double-click, so
// the second lands on something else. That target change can also reset
// click.detail to 1, so compare time and position too.
const near = (a, b) => b.timeStamp - a.at < 600 && Math.hypot(b.clientX - a.x, b.clientY - a.y) < 12;

// Does this press repeat the last click, whatever that did?
let lastClick;
export function repeatsClick(e) {
  return !!lastClick && near(lastClick, e);
}
document.addEventListener('click', e => {
  if (e.detail) lastClick = { x: e.clientX, y: e.clientY, at: e.timeStamp };
}, true);

// A second click can land on Send (or another action) as a popup vanishes.
// Leave keyboard clicks alone.
let popupClick;
export function rememberPopupClick(e, control, incoming) {
  if (e.detail) {
    popupClick = { x: e.clientX, y: e.clientY, at: e.timeStamp, bounds: control?.getBoundingClientRect(), incoming };
  }
}
// WebKit can report two single taps, including integer coordinates just
// outside a control's fractional layout bounds.
const covers = (r, x, y) => r && x >= Math.floor(r.left) && x <= Math.ceil(r.right) &&
  y >= Math.floor(r.top) && y <= Math.ceil(r.bottom);
for (const name of ['mousedown', 'click']) {
  document.addEventListener(name, e => {
    if (!popupClick || !e.detail || e.timeStamp - popupClick.at >= 600) return;
    const r = popupClick.bounds;
    // Neither the message field nor a reopened menu can submit the draft.
    if (r && e.target.closest('model-menu, .chat-composer textarea')) return;
    if (e.detail === 1 && !near(popupClick, e)) {
      const {incoming, x, y} = popupClick;
      const action = incoming && e.target.closest(incoming.selector);
      if (action) {
        // Navigation can leave a gap between hits. Guard taps one target
        // apart, even across that gap. Bound the row by the action's size
        // so a wide result or a tall activity list never locks out a
        // separate press at the other end.
        const button = action.getBoundingClientRect();
        if (Math.abs(e.clientX - x) > Math.min(incoming.region.width, button.width) ||
            Math.abs(e.clientY - y) > Math.min(incoming.region.height, button.height)) return;
      } else if (!covers(r, e.clientX, e.clientY)) return;
    }
    e.preventDefault();
    e.stopImmediatePropagation();
  }, true);
}
