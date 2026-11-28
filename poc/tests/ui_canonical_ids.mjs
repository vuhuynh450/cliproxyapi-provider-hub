// Canonical-only virtual model IDs — UI smoke (standalone UI, not embedded).
// Asserts the Routing Card shows exactly one canonical id ("smart/<alias>"),
// a count-free "Public model ID" title, no legacy section/text/copy row,
// and that the Usage tab shows no "<inst>/smart/<alias>" text.
//
// Prerequisite: PoC host on :18317 (poc/host/start_host.sh) with a build
// that embeds the current UI assets; mgmt key poc-mgmt-key.
// Usage: node poc/tests/ui_canonical_ids.mjs
//   PLAYWRIGHT_DIR=/home/vuhuynh450/projects/webmisa  (where node_modules lives)
// Env: ORIGIN (default http://127.0.0.1:18317), MGMT_KEY (default poc-mgmt-key)
import { createRequire } from "node:module";
const requireFrom = createRequire(
  (process.env.PLAYWRIGHT_DIR || process.cwd()) + "/noop.js",
);
const { chromium } = requireFrom("playwright");

const ORIGIN = process.env.ORIGIN || "http://127.0.0.1:18317";
const KEY = process.env.MGMT_KEY || "poc-mgmt-key";

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
const errors = [];
page.on("pageerror", e => errors.push(String(e)));
const R = [];
const rec = (n, ok, d) => R.push(`${ok ? "PASS" : "FAIL"}  ${n}  ${d ?? ""}`);

await page.goto(ORIGIN + "/v0/resource/plugins/provider-hub/ui", { waitUntil: "networkidle" });
await page.waitForTimeout(1500);
if (!(await page.evaluate(() => document.body.classList.contains("authed")))) {
  await page.locator("#keyInput").fill(KEY);
  await page.locator("button", { hasText: "Connect" }).click();
  await page.waitForTimeout(1800);
}
await page.locator("#hubtab-routing").click();
await page.waitForTimeout(1200);

await page.evaluate(() => {
  const c = document.querySelector(".rt-card[data-alias='coding-auto']") || document.querySelector(".rt-card");
  const det = c && c.querySelector(".rt-pub");
  if (det && !det.open) c.querySelector(".rt-pub summary")?.click();
});
await page.waitForTimeout(400);
const ids = await page.evaluate(() => {
  const c = document.querySelector(".rt-card");
  if (!c) return null;
  const labels = [...c.querySelectorAll(".rt-pub *")].map(e => (e.textContent || "").trim().toLowerCase());
  return {
    rows: [...c.querySelectorAll(".rt-pub-row .rt-pub-id")].map(e => e.textContent.trim()),
    summary: c.querySelector(".rt-pub summary")?.textContent.trim(),
    legacyDet: !!c.querySelector(".rt-pub-legacy"),
    hasLegacyText: labels.some(s => s.includes("tương thích") || s.includes("legacy compatible")),
  };
});
rec("canonical id shown once", ids && ids.rows.length === 1 && ids.rows[0] === "smart/coding-auto", JSON.stringify(ids && ids.rows));
rec("title has no count", ids && (ids.summary === "ID model công khai" || ids.summary === "Public model ID"), ids && ids.summary);
rec("no legacy section/list", ids && !ids.legacyDet && !ids.hasLegacyText, "");
await page.locator(".rt-card .rt-pub-row .copy-btn").first().click();
await page.waitForTimeout(300);
rec("copy canonical shows feedback", await page.evaluate(() => !!document.querySelector(".rt-card .rt-pub-row .copy-btn.copied")), "");

await page.locator("#hubtab-usage").click();
await page.waitForTimeout(1800);
rec("usage tab: no legacy id text", !(await page.evaluate(() => /[\w-]+\/smart\//.test(document.body.innerText))), "");
rec("no page errors", errors.length === 0, errors.slice(0, 2).join("|"));
console.log(R.join("\n"));
console.log(`== ${R.filter(x => x.startsWith("PASS")).length} PASS / ${R.filter(x => x.startsWith("FAIL")).length} FAIL`);
await browser.close();
