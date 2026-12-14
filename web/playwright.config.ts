import { defineConfig, devices } from "@playwright/test";

// Frontend E2E smoke (A4, doc/33 Sprint P1-2).
//
// The spec runs against the production bundle served by `vite preview` and
// mocks all `/api/v1/**` traffic in-page, so the suite is self-contained and
// CI-safe: no live ragflow-x backend or RAGFlow instance is required. It
// complements the backend e2e_test.go suite at the HTTP/SSE layer.
export default defineConfig({
  testDir: "./e2e",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 2 : 0,
  // The defaults (5s per assertion, 30s per test) assume a machine with a core to spare. This
  // suite runs a real Chromium app boot per test, twice (desktop and phone), and the CI runner has
  // two cores serving two workers: on 2026-12-14 the same 102 tests took 3–8s each under twelve
  // workers and 1s alone, and the fe-e2e job's failures (runs 189–198) were all `toBeVisible` /
  // `getByText` timing out at 5s plus one `selectOption` hitting the 30s test timeout — none of them
  // was a missing element once the box was idle. A wrong page still fails: at 15s a locator that
  // never resolves is a real failure, not a slow render.
  expect: { timeout: 15_000 },
  timeout: 60_000,
  reporter: [
    [process.env.CI ? "github" : "list"],
    ["json", { outputFile: "../test-results/playwright.json" }],
  ],
  use: {
    baseURL: "http://localhost:4173",
    trace: "on-first-retry",
  },
  projects: [
    {
      name: "chromium",
      use: { ...devices["Desktop Chrome"] },
    },
    {
      name: "mobile-chrome",
      use: { ...devices["Pixel 7"] },
    },
  ],
  webServer: {
    command: "npm run build && npm run preview -- --port 4173 --strictPort",
    url: "http://localhost:4173",
    reuseExistingServer: !process.env.CI && !process.env.RGX_LIVE_E2E,
    timeout: 180_000,
  },
});
