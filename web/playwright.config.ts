import { defineConfig } from "@playwright/test";
import { existsSync } from "node:fs";

const browserPath =
  process.env.FOFA_BROWSER_PATH ||
  [
    "C:/Program Files/Google/Chrome/Application/chrome.exe",
    "C:/Program Files/Microsoft/Edge/Application/msedge.exe",
    "C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"
  ].find(path => existsSync(path));
const baseURL = process.env.FOFA_UI_URL || "http://127.0.0.1:5173";
const targetName = new URL(baseURL).host.replace(/[^a-zA-Z0-9.-]/g, "_");

export default defineConfig({
  testDir: "./tests",
  testMatch: "panel.spec.ts",
  outputDir: `./test-results/panel-${targetName}`,
  fullyParallel: true,
  workers: process.env.CI ? 1 : 2,
  forbidOnly: Boolean(process.env.CI),
  retries: 0,
  timeout: 45_000,
  expect: { timeout: 10_000 },
  reporter: [["list"]],
  use: {
    baseURL,
    browserName: "chromium",
    headless: true,
    launchOptions: browserPath ? { executablePath: browserPath } : {},
    viewport: { width: 1440, height: 1000 },
    locale: "zh-CN",
    timezoneId: "Asia/Hong_Kong",
    actionTimeout: 10_000,
    navigationTimeout: 30_000,
    serviceWorkers: "block",
    storageState: { cookies: [], origins: [] },
    // Every test uses an isolated profile and synthetic credentials only.
    screenshot: "only-on-failure",
    trace: "retain-on-failure",
    video: "off"
  }
  // Vite is started separately by the caller; no backend is started here.
});
