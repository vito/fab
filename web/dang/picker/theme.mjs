// Deliver the preference and system appearance together, including on first
// connection. boot.js owns both listeners and applies the actual colours.
class ThemeChanges extends HTMLElement {
  connectedCallback() {
    this.stop = window.fab.watchTheme((slug, dark) => {
      this.value = slug;
      this.checked = dark;
      this.dispatchEvent(new Event('change', { bubbles: true }));
    });
  }

  disconnectedCallback() { this.stop(); }
}

export function begin() {
  if (!customElements.get('theme-changes')) customElements.define('theme-changes', ThemeChanges);
  return window.FAB_THEMES;
}

export const pick = ({slug}) => window.fab.setTheme(slug);
