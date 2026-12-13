// themes.mjs writes themes.js: every base16 (and base24, mapped down to its
// base16 slots) scheme of tinted-theming/schemes, as window.FAB_THEMES.
// Usage: node build/themes.mjs <schemes dir> <out file>
//
// The UI is coloured through --base00..--base0F only; boot.js sets them
// from the chosen scheme (Rosé Pine, or Rosé Pine Dawn in light mode, by
// default).
import { readFileSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [, , dir, out] = process.argv;
if (!dir || !out) {
  console.error("usage: node build/themes.mjs <schemes dir> <out file>");
  process.exit(2);
}

const SLOTS = [..."0123456789ABCDEF"].map((c) => "base0" + c);
const themes = new Map();
// base16 last, so it wins a name both systems have.
for (const system of ["base24", "base16"]) {
  for (const f of readdirSync(join(dir, system)).filter((f) => f.endsWith(".yaml")).sort()) {
    const y = readFileSync(join(dir, system, f), "utf8");
    const slug = f.replace(/\.yaml$/, "");
    const name = (y.match(/^name:\s*"?(.+?)"?\s*$/m) || [, slug])[1];
    let variant = (y.match(/^variant:\s*"?(\w+)"?/m) || [])[1];
    const colors = SLOTS.map((s) => {
      const m = y.match(new RegExp(`^\\s*${s}:\\s*"?#?([0-9a-fA-F]{6})"?`, "m"));
      return m ? "#" + m[1].toLowerCase() : null;
    });
    if (colors.includes(null)) {
      console.error(`skipping ${system}/${f}: not every base16 slot`);
      continue;
    }
    if (variant !== "light" && variant !== "dark") variant = luma(colors[0]) > 0.5 ? "light" : "dark";
    themes.set(slug, { slug, name, variant, colors });
  }
}

function luma(hex) {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255);
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

for (const want of ["rose-pine", "rose-pine-dawn"]) {
  if (!themes.has(want)) throw new Error(`no ${want} scheme`);
}

const list = [...themes.values()].sort((a, b) => a.name.localeCompare(b.name));
writeFileSync(out, "window.FAB_THEMES=" + JSON.stringify(list) + ";\n");
console.log(`wrote ${list.length} schemes to ${out}`);
