// fab's theme: Inkstained, light or dark. Each page loads this classic
// script in its <head>, after app.css, so the theme is set before the page
// paints. It follows the system unless you pick one with the header's
// toggle (kept in localStorage).
(() => {
  const root = document.documentElement;
  const KEY = "fab-theme";
  const MODES = { auto: "◐ auto", light: "☀ light", dark: "☾ dark" };
  const system = matchMedia("(prefers-color-scheme: dark)");

  function stored() {
    try { return localStorage.getItem(KEY); } catch { return null; }
  }
  let mode = MODES[stored()] ? stored() : "auto";

  let button = null;

  function apply() {
    const dark = mode === "dark" || (mode === "auto" && system.matches);
    root.dataset.theme = dark ? "dark" : "light";
    if (button) {
      button.textContent = MODES[mode];
      button.title = (mode === "auto" ? "Theme follows the system" : "Theme: " + mode) + "; click for " + nextMode();
    }
  }

  // The toggle goes from auto to the scheme the system isn't showing, then
  // to the one it is, then back to auto: every click but the last changes
  // what you see.
  function nextMode() {
    const sys = system.matches ? "dark" : "light";
    const other = sys === "dark" ? "light" : "dark";
    return { auto: other, [other]: sys, [sys]: "auto" }[mode];
  }

  system.addEventListener("change", () => { if (mode === "auto") apply(); });
  // Another tab picked a theme.
  addEventListener("storage", (e) => {
    if (e.key === KEY) { mode = MODES[e.newValue] ? e.newValue : "auto"; apply(); }
  });
  apply();

  document.addEventListener("DOMContentLoaded", () => {
    const top = document.querySelector(".top");
    if (!top) return;
    button = document.createElement("button");
    button.className = "btn theme";
    button.type = "button";
    button.addEventListener("click", () => {
      mode = nextMode();
      try {
        if (mode === "auto") localStorage.removeItem(KEY);
        else localStorage.setItem(KEY, mode);
      } catch { /* kept for this page only */ }
      apply();
    });
    top.append(button);
    apply();
  });
})();
