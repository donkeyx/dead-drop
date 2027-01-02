const { defineConfig } = require("@playwright/test");

const baseURL = process.env.SMOKE_URL;
if (!baseURL) {
  throw new Error("SMOKE_URL is required for the live smoke (e.g. https://drop.donkeyx.dev)");
}

const bypass = process.env.SMOKE_BYPASS || "";
const extraHTTPHeaders = bypass ? { "x-dead-drop-smoke": bypass } : {};

// staging sits behind Cloudflare Access. CI gets through with the service token.
if (process.env.CF_ACCESS_CLIENT_ID && process.env.CF_ACCESS_CLIENT_SECRET) {
  extraHTTPHeaders["CF-Access-Client-Id"] = process.env.CF_ACCESS_CLIENT_ID;
  extraHTTPHeaders["CF-Access-Client-Secret"] = process.env.CF_ACCESS_CLIENT_SECRET;
}

module.exports = defineConfig({
  testDir: "./tests/browser",
  testMatch: "smoke.spec.js",
  timeout: 60_000,
  expect: { timeout: 15_000 },
  retries: 1,
  use: {
    baseURL,
    browserName: "chromium",
    headless: true,
    extraHTTPHeaders,
    trace: "retain-on-failure",
  },
});
