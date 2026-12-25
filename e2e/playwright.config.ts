import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { defineConfig, devices } from "@playwright/test";

// The suite runs against the real Go binary over a real socket: the
// fixture DB from testdata/upgrade seeds a throwaway state dir, so
// every run also exercises the v1 -> HEAD upgrade path on boot.
// aria2 is pointed at a nonexistent path so the no-aria2 surface is
// deterministic on every machine (CI included).
const stateRoot = fs.mkdtempSync(path.join(os.tmpdir(), "circleflix-e2e-"));
const port = Number(process.env.CIRCLEFLIX_E2E_PORT ?? 18799);
const env = {
  CIRCLEFLIX_PORT: String(port),
  CIRCLEFLIX_CONFIG_DIR: path.join(stateRoot, "config"),
  CIRCLEFLIX_STATE_DIR: path.join(stateRoot, "state"),
  CIRCLEFLIX_LIBRARY: path.join(stateRoot, "library"),
  CIRCLEFLIX_DB_PATH: path.join(stateRoot, "state", "circleflix.db"),
  CIRCLEFLIX_UPDATE_CHECK_ENABLED: "0",
  CIRCLEFLIX_ARIA2C_PATH: "/nonexistent/aria2c",
  // The seeded DB simulates an upgraded install: installers seed
  // onboarded=true on upgrade, so the home route must not redirect
  // to the first-run wizard here.
  CIRCLEFLIX_ONBOARDED: "1",
};

export default defineConfig({
  testDir: ".",
  testMatch: "smoke.spec.ts",
  timeout: 60_000,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? "list" : "line",
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    trace: "retain-on-failure",
  },
  projects: [
    {
      name: "chromium",
      use: {
        ...devices["Desktop Chrome"],
        launchOptions: process.env.CIRCLEFLIX_E2E_CHROMIUM
          ? { executablePath: process.env.CIRCLEFLIX_E2E_CHROMIUM }
          : undefined,
      },
    },
  ],
  webServer: {
    command:
      `mkdir -p ${env.CIRCLEFLIX_CONFIG_DIR} ${env.CIRCLEFLIX_STATE_DIR} ${env.CIRCLEFLIX_LIBRARY}` +
      ` && cp ../testdata/upgrade/v1.db ${env.CIRCLEFLIX_DB_PATH}` +
      ` && exec ./bin/circleflix --console`,
    url: `http://127.0.0.1:${port}/api/health`,
    env,
    reuseExistingServer: false,
    timeout: 30_000,
  },
});
