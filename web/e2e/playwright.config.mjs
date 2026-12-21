// The web UI's browser tests. `dagger check playwright` runs them in the
// image fab-dev/browser-base builds (fab with its UI, seeded ledgers); each
// spec starts its own `fab serve --demo` (see fixtures.mjs).
import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: 'tests',
  // A spec is one long walk through the UI against its own demo ledger.
  timeout: 15 * 60_000,
  // Each worker runs one spec, and its own fab, at a time.
  workers: 4,
  forbidOnly: true,
  use: {
    // Full Chromium in its new headless mode, not the headless shell: the
    // conversations spec relies on the back/forward cache.
    browserName: 'chromium',
    channel: 'chromium',
  },
});
