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
    if (e.detail === 1 && !near(popupClick, e) && !covers(r, e.clientX, e.clientY)) {
      // A tap can cross the opener's edge but both taps still fall on
      // the newly exposed action. Measure the button, not its icon.
      const action = popupClick.incoming && e.target.closest(popupClick.incoming);
      if (!action || !covers(action.getBoundingClientRect(), popupClick.x, popupClick.y)) return;
    }
    e.preventDefault();
    e.stopImmediatePropagation();
  }, true);
}
