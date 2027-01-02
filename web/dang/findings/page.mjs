// What page.dang asks of the document.

export const locationSearch = () => location.search;

export const returning = () => {
  const [entry] = performance.getEntriesByType('navigation');
  return entry?.type === 'back_forward' || entry?.type === 'reload';
};

const form = () => document.querySelector('#app form');

export const typed = () => {
  if (!form()) return null;
  const { scope, q, all } = form().elements;
  return { scope: scope.value, words: q.value, all: all.checked };
};

export const unfolded = () =>
  Array.from(document.querySelectorAll('#app details[open]'), el => el.dataset.fold);

export const focusInResults = () =>
  !!document.querySelector('#app .review-history')?.contains(document.activeElement);

// The view is on the page by now. The reader's place in it stays.
export const keepFocus = () => {
  if (document.activeElement === document.body) {
    document.querySelector('#app .finding-count')?.focus({ preventScroll: true });
  }
};

export const kept = applied => new Promise(resolve => {
  const until = new AbortController();
  const { signal } = until;
  let searched = false;
  addEventListener('submit', () => { searched = true; }, { signal });
  addEventListener('pageshow', e => {
    if (!e.persisted) return;
    until.abort();
    if (searched) {
      const { scope, q, all } = form().elements;
      scope.value = applied.scope;
      q.value = applied.words;
      all.checked = applied.all;
    }
    resolve(true);
  }, { signal });
});
