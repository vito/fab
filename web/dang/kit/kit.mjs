// Where the reader was in each entry of the history, by the id the entry's state has
// for it: Firefox scrolls to where an entry was left before the page is there, and
// so to the end of a shorter one. Another document of the tab has them too.
const stored = 'dang-places';
let places = new Map();
// Where the entry they went Back or Forward to was left, until they are there again,
// or do something else.
let going = null;

// Not where the browser alone went meanwhile, nor in an entry whose state is another's.
const note = () => {
  if (going) return;
  if (history.state === null) history.replaceState({ place: Math.random().toString(36).slice(2) }, '');
  const { place } = history.state;
  if (place) places.set(place, [scrollX, scrollY]);
};
// Where they are is their place now, if they scroll no more.
const stay = () => {
  if (!going) return;
  going = null;
  note();
};
// A link may be followed before the last scroll is heard of.
const leave = () => { stay(); note(); };
const arrive = () => { going = places.get(history.state?.place) ?? null; };
const store = () => { try { sessionStorage.setItem(stored, JSON.stringify([...places])); } catch {} };

export const keepPlaces = () => {
  try { places = new Map(JSON.parse(sessionStorage.getItem(stored))); } catch {}
  addEventListener('scroll', note, { passive: true });
  // Before what follows the address, or a link, hears of it.
  const first = { capture: true, passive: true };
  addEventListener('popstate', arrive, first);
  for (const type of ['click', 'submit']) addEventListener(type, leave, first);
  for (const type of ['wheel', 'touchmove', 'pointerdown', 'keydown']) addEventListener(type, stay, first);
  addEventListener('pagehide', store);
  // A reload, or Back from another document, is to an entry there was.
  arrive();
};

export const toTop = () => {
  stay();
  scrollTo({ top: 0, left: 0, behavior: 'instant' });
};

export const toPlace = () => {
  if (!going) return;
  const [left, top] = going;
  scrollTo({ top, left, behavior: 'instant' });
  if (Math.abs(scrollY - top) <= 1) stay();
};

export const follow = ({ href }) => {
  const link = document.createElement('a');
  link.href = href;
  document.body.append(link);
  link.click();
  link.remove();
};
