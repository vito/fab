// The web UI's browser tests. `dagger check playwright` runs them in the
// image fab-dev/browser-base builds (fab with its UI, seeded ledgers); each
// spec starts its own `fab serve --demo` (see fixtures.mjs).
import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: 'tests',
  // Generous: a few tests walk through a whole lifecycle, on a busy runner. The
  // slowest takes about a minute locally, and Cloud a bit over twice as long.
  timeout: 5 * 60_000,
  // Each worker runs one spec, and its own fab, at a time.
  workers: 4,
  forbidOnly: true,
  use: {
    // Full Chromium in its new headless mode, not the headless shell: the
    // conversation specs rely on the back/forward cache (see chat.mjs).
    browserName: 'chromium',
    channel: 'chromium',
  },
});
