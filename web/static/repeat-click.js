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
export function rememberPopupClick(e, control) {
  if (e.detail) {
    popupClick = { x: e.clientX, y: e.clientY, at: e.timeStamp, bounds: control?.getBoundingClientRect() };
  }
}
for (const name of ['mousedown', 'click']) {
  document.addEventListener(name, e => {
    if (!popupClick || !e.detail || e.timeStamp - popupClick.at >= 600) return;
    const r = popupClick.bounds;
    // Neither the message field nor a reopened menu can submit the draft.
    if (r && e.target.closest('model-menu, .chat-composer textarea')) return;
    // WebKit can report two single taps inside Reset, including integer
    // coordinates just outside its fractional layout bounds.
    const exposed = r && e.clientX >= Math.floor(r.left) && e.clientX <= Math.ceil(r.right) &&
      e.clientY >= Math.floor(r.top) && e.clientY <= Math.ceil(r.bottom);
    if (!exposed && e.detail === 1 && !near(popupClick, e)) return;
    e.preventDefault();
    e.stopImmediatePropagation();
  }, true);
}
