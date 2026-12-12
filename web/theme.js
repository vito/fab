// fab's theme: Inkstained, light or dark. Each page loads this classic
// script in its <head>, after app.css, so the theme is set before the page
// paints. It follows the system unless you pick one with the header's
// toggle (kept in localStorage), and draws fab's pixel-art logo and favicon
// in the active palette.
(() => {
  const root = document.documentElement;
  const KEY = "fab-theme";
  const MODES = { auto: "◐ auto", light: "☀ light", dark: "☾ dark" };
  const system = matchMedia("(prefers-color-scheme: dark)");

  function stored() {
    try { return localStorage.getItem(KEY); } catch { return null; }
  }
  let mode = MODES[stored()] ? stored() : "auto";

  // A 16×16 factory under a puff of smoke: b body, d door, s smoke. "." is
  // see-through, windows included, so they show whatever is behind.
  const FACTORY = [
    ".............ss.",
    "............ss..",
    "............s...",
    "...........bb...",
    "...........bb...",
    "...b..b..b.bb...",
    "..bb.bb.bb.bb...",
    ".bbbbbbbbb.bb...",
    ".bbbbbbbbbbbbbb.",
    ".b..b..b..bbbbb.",
    ".b..b..b..bbbbb.",
    ".bbbbbbbbbbbbbb.",
    ".bbbbbbbbbbbbbb.",
    ".bbbbbbbbbbddbb.",
    ".bbbbbbbbbbddbb.",
    ".bbbbbbbbbbddbb.",
  ];
  // Each pixel's colour is one of the theme's variables.
  const INK = { b: "--strong", d: "--red", s: "--sub" };

  // pixels is the factory as SVG, one rect per run of a colour; fill maps
  // a pixel to its colour, and tile, when set, fills the square behind it
  // (its corners cut).
  function pixels(fill, tile) {
    let out = tile ? `<path fill="${tile}" d="M1 0h14v1h1v14h-1v1H1v-1H0V1h1z"/>` : "";
    FACTORY.forEach((row, y) => {
      for (const m of row.matchAll(/b+|d+|s+/g)) {
        out += `<rect x="${m.index}" y="${y}" width="${m[0].length}" height="1" ${fill(m[0][0])}/>`;
      }
    });
    return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" shape-rendering="crispEdges">${out}</svg>`;
  }

  // The favicon is drawn with the active palette's colours on its
  // background, so it reads on a light or dark tab strip alike.
  function favicon() {
    const css = getComputedStyle(root);
    const v = (name) => css.getPropertyValue(name).trim();
    let link = document.querySelector("link[rel=icon]");
    if (!link) {
      link = document.createElement("link");
      link.rel = "icon";
      link.type = "image/svg+xml";
      document.head.append(link);
    }
    link.href = "data:image/svg+xml," + encodeURIComponent(pixels((p) => `fill="${v(INK[p])}"`, v("--bg")));
  }

  let button = null;

  function apply() {
    const dark = mode === "dark" || (mode === "auto" && system.matches);
    root.dataset.theme = dark ? "dark" : "light";
    favicon();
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

  // Pinned or not, the toggle's next step depends on the system's scheme.
  system.addEventListener("change", apply);
  // Another tab picked a theme.
  addEventListener("storage", (e) => {
    if (e.key === KEY) { mode = MODES[e.newValue] ? e.newValue : "auto"; apply(); }
  });
  apply();

  document.addEventListener("DOMContentLoaded", () => {
    // The logo's pixels use the theme's variables, so they follow it.
    const logo = document.querySelector(".top .logo");
    if (logo) logo.insertAdjacentHTML("afterbegin", pixels((p) => `style="fill:var(${INK[p]})"`).replace("<svg ", '<svg aria-hidden="true" '));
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
