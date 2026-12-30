// What page.dang asks of the document.

export const locationSearch = () => location.search;

export const returning = () => {
  const [entry] = performance.getEntriesByType('navigation');
  return entry?.type === 'back_forward' || entry?.type === 'reload';
};

const filters = () => document.querySelector('#app .filters');

export const typed = () => {
  if (!filters()) return null;
  const { scope, q, all } = filters().elements;
  return { scope: scope.value, words: q.value, all: all.checked };
};

export const drafted = () => {
  const form = document.querySelector('#app .follow-up');
  if (!form) return null;
  return { task: form.querySelector('input').value, text: form.querySelector('textarea')?.value ?? null };
};

export const requiring = () => {
  addEventListener('input', e => {
    const form = e.target.closest('.follow-up');
    if (!form) return;
    const blank = Array.from(form.elements).some(field => field.required && !field.value.trim());
    form.querySelector('[type=submit]').disabled = blank;
  });
};

export const unfolded = () =>
  Array.from(document.querySelectorAll('#app details[open]'), el => el.dataset.fold);

export const retryFocused = () => !!document.activeElement?.matches('#app .finding-notice button');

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
  // Not the follow-up form's, which goes nowhere.
  addEventListener('submit', e => { if (e.target === filters()) searched = true; }, { signal });
  addEventListener('pageshow', e => {
    if (!e.persisted) return;
    until.abort();
    if (searched) {
      const { scope, q, all } = filters().elements;
      scope.value = applied.scope;
      q.value = applied.words;
      all.checked = applied.all;
    }
    resolve(true);
  }, { signal });
});
