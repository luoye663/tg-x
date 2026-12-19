import { defineConfig } from "@playwright/test";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
const dir = mkdtempSync(join(tmpdir(), "tgx-browser-"));
const baseURL = "http://127.0.0.1:18372";
export default defineConfig({
  testDir: "./tests",
  workers: 1,
  webServer: {
    command: process.env.TGX_TEST_BINARY || "../tg-x",
    url: baseURL + "/api/v1/auth",
    env: {
      TGX_DATA: dir + "/data",
      TGX_ROOT: dir + "/files",
      TGX_SETUP_KEY: "playwright-local-only",
      TGX_SECURE: "0",
      TGX_ADDR: "127.0.0.1:18372",
    },
  },
  use: {
    baseURL,
    viewport: { width: 1366, height: 864 },
    screenshot: "only-on-failure",
  },
});
