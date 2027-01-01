import { existsSync } from "node:fs";
import { chromium, defineConfig } from "@playwright/test";

function resolveBrowserLaunchOptions() {
  const args = ["--host-resolver-rules=MAP pgone.lan 127.0.0.1"];
  if (process.env.PLAYWRIGHT_EXECUTABLE_PATH) {
    return { executablePath: process.env.PLAYWRIGHT_EXECUTABLE_PATH, args };
  }

  try {
    const defaultPath = chromium.executablePath();
    if (defaultPath && existsSync(defaultPath)) {
      return { args };
    }
  } catch {
    // Fall through to system Chrome/Edge on macOS when Playwright Chromium isn't installed locally
  }

  for (const candidate of [
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
  ]) {
    if (existsSync(candidate)) {
      return { executablePath: candidate, args };
    }
  }
  return { args };
}

export default defineConfig({
  testDir: "./specs",
  globalSetup: "./global-setup.ts",
  fullyParallel: true,
  workers: process.env.CI ? 2 : 5,
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 1 : 0,
  reporter: "list",
  timeout: 30_000,
  use: {
    locale: "en-US",
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    viewport: { width: 1440, height: 900 },
    launchOptions: resolveBrowserLaunchOptions(),
  },
});
