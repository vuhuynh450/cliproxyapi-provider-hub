// ui_reasoning.mjs — browser verification of the Smart Routing management
// UI reasoning surface (CLOSEOUT §4.4). Drives the real composed UI
// (internal/management/assets/*) against the zero-dep mock backend in
// ui_reasoning_server.mjs — no host, no network, no quota.
//
// Run:  cd poc/tests && PLAYWRIGHT_DIR=/home/vuhuynh450/projects/webmisa node ui_reasoning.mjs
//   (or NODE_PATH=/home/vuhuynh450/projects/webmisa/node_modules)
// Env: PORT (default 18211), SHOTS (default /tmp/opencode/ui-shots),
//      CHROMIUM_PATH (override browser binary)
// Exit code: 0 = all PASS, 1 = any FAIL.

import { createRequire } from "node:module";
import fs from "node:fs";
import path from "node:path";
import { startServer } from "./ui_reasoning_server.mjs";

const requireFrom = createRequire(
  (process.env.PLAYWRIGHT_DIR || process.cwd()) + "/noop.js",
);
const { chromium } = requireFrom("playwright");

const PORT = Number(process.env.PORT || 18211);
const SHOTS = process.env.SHOTS || "/tmp/opencode/ui-shots";
fs.mkdirSync(SHOTS, { recursive: true });

let pass = 0, fail = 0;
const ok = (n, extra) => { pass++; console.log("PASS  " + n + (extra ? " — " + extra : "")); };
const bad = (n, d) => { fail++; console.log("FAIL  " + n + (d ? " — " + d : "")); };
const shot = async (page, name) => {
  try { await page.screenshot({ path: path.join(SHOTS, name + ".png"), fullPage: false }); }
  catch (e) { console.log("  (screenshot failed: " + e.message + ")"); }
};

// Selectors — scoped so per-target chips (nested .rt-lvls inside
// .rt-chain-row .rt-cmeta) never leak into alias-level assertions. The
// alias-level meta row is the DIRECT .rt-cmeta child of .rt-card-main.
//   shared level chips:    .rt-card-main > .rt-cmeta > .rt-lvls > .rt-lvl
//   card badges:           .rt-card-main > .rt-cmeta > .badge
//   preview shared chips:  #rtReasonPreview .rt-rprev-lvls > .rt-lvl
const LVLS_OF = (alias) =>
  `.rt-card[data-alias="${alias}"] .rt-card-main > .rt-cmeta > .rt-lvls > .rt-lvl`;
const BADGES_OF = (alias) =>
  `.rt-card[data-alias="${alias}"] .rt-card-main > .rt-cmeta > .badge`;
const PREVIEW_LVLS = "#rtReasonPreview .rt-rprev-lvls > .rt-lvl";

async function chipTexts(scope, sel) {
  return scope.locator(sel).allTextContents();
}
async function chipSet(scope, sel) {
  const t = await chipTexts(scope, sel);
  return [...t].map((s) => s.trim()).sort();
}
async function waitChips(scope, sel, want, timeout = 15000) {
  const wantSorted = [...want].sort().join("|");
  try {
    await scope.waitForFunction(
      ({ sel, wantSorted }) => {
        const els = [...document.querySelectorAll(sel)];
        const got = els.map((e) => e.textContent.trim()).sort().join("|");
        return got === wantSorted;
      },
      { sel, wantSorted },
      { timeout },
    );
    return true;
  } catch { return false; }
}
async function waitText(scope, sel, text, timeout = 15000) {
  try {
    await scope.waitForFunction(
      ({ sel, text }) => {
        const els = [...document.querySelectorAll(sel)];
        return els.some((el) => el.textContent.includes(text));
      },
      { sel, text },
      { timeout },
    );
    return true;
  } catch { return false; }
}
async function badgeTexts(scope, sel) {
  return (await scope.locator(sel).allTextContents()).map((s) => s.trim());
}

// NOTE (2026-12-29 follow-up): the aliasCard targets-hoist bug this suite
// originally probed in case 0 has been FIXED in the repo — `var targets`
// now precedes its first use (~app.js L5669). No serve-time patch is
// applied anymore; every case runs against the unmodified UI.

const srv = await startServer({ port: PORT });
const base = srv.url;
console.log("mock backend: " + base);

// The shared playwright install (webmisa) pins chromium revision 1248 while
// the local browser cache carries 1259 — point at the cached binary
// explicitly instead of relying on the revision lookup.
const CHROMIUM = process.env.CHROMIUM_PATH ||
  `${process.env.HOME}/.cache/ms-playwright/chromium-1259/chrome-linux64/chrome`;
const browser = await chromium.launch(
  fs.existsSync(CHROMIUM) ? { executablePath: CHROMIUM } : {});

async function newPage(query = "", viewport = { width: 1280, height: 900 }) {
  const ctx = await browser.newContext({ viewport });
  await ctx.addInitScript(() => {
    try {
      sessionStorage.setItem("provider-hub-mgmt-key", "ui-test-key");
      sessionStorage.setItem("provider-hub-key-src", "manual");
      sessionStorage.setItem("provider-hub-lang", "en");
    } catch (e) {}
  });
  const page = await ctx.newPage();
  page.on("pageerror", (e) => console.log("  [pageerror] " + (e.stack || e.message)));
  await page.goto(base + "/ui" + (query ? "?" + query : ""), { waitUntil: "domcontentloaded" });
  await page.waitForSelector("body.authed", { timeout: 20000 });
  await page.locator("#hubtab-routing").click();
  await page.waitForSelector(".rt-card", { timeout: 20000 });
  // Let /routing/models + model-definitions land before form tests.
  await page.waitForTimeout(800);
  return { ctx, page };
}

const drawerOpen = (page) =>
  page.waitForSelector("#routeDrawer[aria-hidden='false']", { state: "attached", timeout: 10000 });
const drawerClosed = (page) =>
  page.waitForSelector("#routeDrawer[aria-hidden='true']", { state: "attached", timeout: 15000 });

// The app closes an open menu on pointerdown outside it — dispatch
// pointerdown ON the item first so menuEl.contains(target) holds, then
// click. A plain Playwright click races the document pointerdown handler.
async function menuItemClick(page, text) {
  const item = page.locator(".menu .menu-item", { hasText: text }).first();
  await item.waitFor({ state: "attached", timeout: 10000 });
  await item.dispatchEvent("pointerdown", { bubbles: true });
  await item.dispatchEvent("click", { bubbles: true });
}

async function openEdit(page, alias) {
  const card = page.locator(`.rt-card[data-alias="${alias}"]`);
  const btn = card.locator('[data-fid^="rt-menu-"]');
  // Cards below the fold have off-viewport menu buttons — scrollIntoView
  // first or Playwright's hit-test click times out.
  await btn.scrollIntoViewIfNeeded();
  await btn.click();
  await menuItemClick(page, "Edit");
  await drawerOpen(page);
  await page.waitForSelector("#rtRows .rt-trow", { state: "attached", timeout: 10000 });
  await page.waitForTimeout(600); // first preview debounce (400ms) + RTT
}

async function closeDrawer(page) {
  await page.locator("#routeClose").click();
  const modal = page.locator("#modal[aria-hidden='false']");
  if (await modal.count()) {
    await page.locator("#modal .btn.primary-danger, #modal .btn.primary").last().click();
  }
  await drawerClosed(page).catch(() => {});
}

const results = [];
function record(name, passed, detail) {
  results.push({ name, passed, detail });
  if (passed) ok(name, detail); else bad(name, detail);
}
function recordError(name, e) {
  record(name, false, "EXCEPTION: " + String(e && e.message || e).slice(0, 300));
}

async function runCase(name, flags, fn) {
  srv.reset(); // deterministic alias state per case
  srv.setFlags(flags || {});
  try { await fn(); }
  catch (e) { recordError(name, e); }
}

// ===========================================================================
// (0) REGRESSION PROBE — aliasCard targets-hoist fix (BUG-1, fixed in repo)
//     The unpatched UI must render alias cards with no pageerror.
// ===========================================================================
await runCase("0.aliascard-render", {}, async () => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  await ctx.addInitScript(() => {
    try {
      sessionStorage.setItem("provider-hub-mgmt-key", "ui-test-key");
      sessionStorage.setItem("provider-hub-key-src", "manual");
      sessionStorage.setItem("provider-hub-lang", "en");
    } catch (e) {}
  });
  const page = await ctx.newPage();
  let sawFilterErr = false;
  page.on("pageerror", (e) => { if (/reading 'filter'/.test(e.message)) sawFilterErr = true; });
  await page.goto(base + "/ui", { waitUntil: "domcontentloaded" });
  await page.waitForSelector("body.authed", { timeout: 20000 });
  await page.locator("#hubtab-routing").click();
  await page.waitForTimeout(3000);
  const cards = await page.locator(".rt-card").count();
  // Fixed UI: cards render AND no targets.filter TypeError. Before the
  // repo fix this was cards=0 + pageerror — that state is now a FAIL.
  const ok = !sawFilterErr && cards > 0;
  record("0.aliascard-renders-unpatched", ok,
    `pageerror(filter)=${sawFilterErr} rt-cards=${cards} — ` +
    (ok ? "PASS: unpatched UI renders alias cards (BUG-1 fixed)"
        : "FAIL: aliasCard still broken on unpatched UI"));
  await shot(page, "0-bug-probe");
  await ctx.close();
});

// ===========================================================================
// (a) auto alias card: badge Auto + shared chips [low,high]
// ===========================================================================
await runCase("a.auto-card", {}, async () => {
  const { ctx, page } = await newPage("");
  const badges = await badgeTexts(page, BADGES_OF("auto-chain"));
  record("a.auto-card-badge", badges.some((b) => /Auto/.test(b)),
    "badges=" + JSON.stringify(badges));
  const chips = await chipSet(page, LVLS_OF("auto-chain"));
  record("a.auto-card-levels", JSON.stringify(chips) === JSON.stringify(["high", "low"]),
    "chips=" + JSON.stringify(chips));
  await shot(page, "a-auto-card");
  await ctx.close();
});

// ===========================================================================
// (b) disable target C in form (no save) -> preview shared [low,high,max]
// ===========================================================================
await runCase("b.preview-disable-c", {}, async () => {
  const { ctx, page } = await newPage("");
  await openEdit(page, "auto-chain");
  const rows = page.locator("#rtRows .rt-trow");
  const n = await rows.count();
  if (n !== 3) record("b.row-count", false, "expected 3 target rows, got " + n);
  else {
    await rows.nth(2).locator("input.rt-f-enabled").click();
    const got = await waitChips(page, PREVIEW_LVLS, ["low", "high", "max"], 15000);
    const chips = await chipTexts(page, PREVIEW_LVLS);
    record("b.preview-after-disable-c", got,
      got ? "chips=" + JSON.stringify(chips)
          : "chips=" + JSON.stringify(chips) + " (expected low,high,max)");
  }
  await shot(page, "b-preview-ab");
  await ctx.close();
});

// ===========================================================================
// (c) stale preview: rapid toggles, server reverses response order
// ===========================================================================
await runCase("c.stale-preview", { pdelay: true }, async () => {
  const { ctx, page } = await newPage("");
  await openEdit(page, "auto-chain");
  const rows = page.locator("#rtRows .rt-trow");
  const en3 = rows.nth(2).locator("input.rt-f-enabled");
  // disable C -> {A,B} (delayed response)
  await en3.click();
  await page.waitForTimeout(150);
  // re-enable C -> {A,B,C} (fast response lands first)
  await en3.click();
  await page.waitForTimeout(150);
  // disable C again -> {A,B} final state
  await en3.click();
  await page.waitForTimeout(3000); // all in-flight previews settle
  const chips = await chipSet(page, PREVIEW_LVLS);
  const finalOk = JSON.stringify(chips) === JSON.stringify(["high", "low", "max"]);
  const log = srv.state.previewLog.slice(-8)
    .map((l) => `${l.seq}${l.delayed ? "*" : ""}`).join(" ");
  record("c.stale-preview-final-state", finalOk,
    `final chips=${JSON.stringify(chips)} (want high,low,max); preview seqs=[${log}]`);
  await shot(page, "c-stale-preview");
  await ctx.close();
});

// ===========================================================================
// (d) fixed mode: effort select limited to shared levels; missing metadata
//     disables it with explanation
// ===========================================================================
await runCase("d.fixed-mode", {}, async () => {
  const { ctx, page } = await newPage("");
  await openEdit(page, "auto-chain");
  // Disable target C first -> shared set becomes A∩B = low,high,max so the
  // fixed-effort select has a non-trivial valid set (A∩B∩C would be
  // low,high only — still valid, but less discriminating for the options).
  await page.locator("#rtRows .rt-trow").nth(2).locator("input.rt-f-enabled").click();
  await page.locator("#rReasonMode").selectOption("fixed");
  const lvlsOk = await waitChips(page, PREVIEW_LVLS, ["low", "high", "max"], 15000);
  record("d.fixed-preview-levels", lvlsOk,
    "preview chips=" + JSON.stringify(await chipTexts(page, PREVIEW_LVLS)));
  let opts = [];
  try {
    await page.waitForFunction(() => {
      const s = document.querySelector("#rFixedEffort");
      return s && !s.disabled && s.options.length > 0;
    }, null, { timeout: 10000 });
    opts = await page.locator("#rFixedEffort option").evaluateAll(
      (os) => os.map((o) => o.value));
  } catch {}
  // rtSyncFixedEffort emits ONLY the shared levels — no placeholder option.
  const optsOk = JSON.stringify([...opts].sort()) ===
      JSON.stringify(["high", "low", "max"].sort()) &&
    !opts.includes("") && !opts.includes("medium") && !opts.includes("xhigh");
  record("d.fixed-effort-options", optsOk, "options=" + JSON.stringify(opts));
  if (optsOk) {
    await page.locator("#rFixedEffort").selectOption("high");
    await page.waitForTimeout(600);
  }
  await shot(page, "d-fixed-mode");
  await ctx.close();
});

await runCase("d2.fixed-missing", { missing: true }, async () => {
  const { ctx, page } = await newPage("");
  // missing=1 makes model-d report missing_data -> the missing-d alias
  // (targets model-a + model-d) previews state=missing_data.
  await openEdit(page, "missing-d");
  await page.locator("#rReasonMode").selectOption("fixed");
  let disabled = null, optText = "", prevTxt = "";
  try {
    await page.waitForFunction(() => {
      const s = document.querySelector("#rFixedEffort");
      return s && s.disabled;
    }, null, { timeout: 15000 });
    disabled = await page.locator("#rFixedEffort").isDisabled();
    optText = await page.locator("#rFixedEffort option").first().textContent();
    prevTxt = await page.locator("#rtReasonPreview").textContent();
  } catch {}
  record("d2.fixed-disabled-on-missing", disabled === true,
    `disabled=${disabled} firstOption=${JSON.stringify(optText)} previewHasMissing=${/missing/i.test(prevTxt || "")}`);
  // The preview should also surface the non-ok state reason.
  const prevHasState = /missing metadata/i.test(prevTxt || "");
  record("d2.preview-shows-missing-state", prevHasState,
    "preview=" + JSON.stringify((prevTxt || "").slice(0, 160)));
  await shot(page, "d2-fixed-missing");
  await ctx.close();
});

// ===========================================================================
// (e) legacy alias card: Legacy badge + per-target override warning,
//     no shared level chips
// ===========================================================================
await runCase("e.legacy-card", {}, async () => {
  const { ctx, page } = await newPage("");
  const badges = await badgeTexts(page, BADGES_OF("legacy-ovr"));
  record("e.legacy-badge", badges.some((b) => /Legacy/.test(b)),
    "badges=" + JSON.stringify(badges));
  const warns = await page.locator(
    '.rt-card[data-alias="legacy-ovr"] .rt-cmeta .rt-rbadge-warn').allTextContents();
  record("e.legacy-override-warning", warns.some((w) => /override/i.test(w)),
    "warnings=" + JSON.stringify(warns.map((s) => s.trim())));
  // Legacy effective mode still renders the PARTIAL intersection as level
  // chips (spec: levels carries the known-targets intersection even when
  // state != ok) — the contract is "no SHARED-STATE claim", not "no chips".
  // Assert instead that the mode badge + override warning carry the signal.
  const lvls = await chipSet(page, LVLS_OF("legacy-ovr"));
  record("e.legacy-partial-levels-visible", lvls.length > 0,
    "partial chips=" + JSON.stringify(lvls));
  await shot(page, "e-legacy-card");
  await ctx.close();
});

// ===========================================================================
// (e2) REGRESSION — legacy-unset alias edit-save must NOT convert to
//      explicit auto (oracle blocker B1 / closeout §3): an unset mode
//      select sends reasoning_mode:"" so the backend keeps deriving
//      "legacy" from the live per-target overrides.
// ===========================================================================
await runCase("e2.legacy-edit-save-preserves", {}, async () => {
  const { ctx, page } = await newPage("");
  // Capture the PUT body — the wire contract is the whole point here.
  let putBody = null;
  page.on("request", (r) => {
    if (r.method() === "PUT" && r.url().includes("/routing/aliases")) {
      try { putBody = JSON.parse(r.postData() || "{}"); } catch (e) {}
    }
  });

  // 1) open edit form on legacy-ovr (mode unset + reasoning:"high" on
  //    target model-a). Do NOT touch the mode select.
  await openEdit(page, "legacy-ovr");
  const modeBefore = await page.locator("#rReasonMode").inputValue();
  const reasonBefore = await page.locator(
    '#rtRows .rt-trow .rt-f-reason').first().inputValue();
  record("e2.form-prefill-unset", modeBefore === "" && reasonBefore === "high",
    `mode=${JSON.stringify(modeBefore)} firstOverride=${JSON.stringify(reasonBefore)}`);
  const warnHiddenBefore = await page.locator("#rtReasonWarn")
    .evaluate((el) => el.classList.contains("hidden"));
  record("e2.warn-box-hidden-legacy", warnHiddenBefore === true,
    "rtReasonWarn hidden=" + warnHiddenBefore);

  // 2) edit an unrelated field only, then save.
  await page.locator("#rName").fill("Legacy OVR Test");
  await page.locator("#routeSubmit").click();
  await drawerClosed(page);

  // 3) wire + persisted-state assertions.
  record("e2.put-reasoning-mode-empty",
    putBody && putBody.reasoning_mode === "" && putBody.fixed_effort === "",
    "PUT reasoning_mode=" + JSON.stringify(putBody && putBody.reasoning_mode) +
    " fixed_effort=" + JSON.stringify(putBody && putBody.fixed_effort));
  const stored = srv.state.aliases["legacy-ovr"];
  const t0reason = stored && stored.targets && stored.targets[0] &&
    stored.targets[0].reasoning;
  record("e2.stored-mode-unset-override-kept",
    stored && stored.reasoning_mode === "" && stored.reasoning_mode !== "auto" &&
    t0reason === "high",
    `stored.mode=${JSON.stringify(stored && stored.reasoning_mode)} ` +
    `target0.reasoning=${JSON.stringify(t0reason)}`);

  // 4) reload: card badge Legacy + form keeps override + unset mode.
  await page.reload({ waitUntil: "domcontentloaded" });
  await page.waitForSelector("body.authed", { timeout: 20000 });
  await page.locator("#hubtab-routing").click();
  await page.waitForSelector('.rt-card[data-alias="legacy-ovr"]',
    { state: "attached", timeout: 20000 });
  const badges = await badgeTexts(page, BADGES_OF("legacy-ovr"));
  record("e2.reload-legacy-badge", badges.some((b) => /Legacy/.test(b)),
    "badges=" + JSON.stringify(badges));

  await openEdit(page, "legacy-ovr");
  const modeAfter = await page.locator("#rReasonMode").inputValue();
  const reasons = await page.locator('#rtRows .rt-trow .rt-f-reason')
    .evaluateAll((els) => els.map((e) => e.value));
  const warnHiddenAfter = await page.locator("#rtReasonWarn")
    .evaluate((el) => el.classList.contains("hidden"));
  record("e2.reload-form-unset-and-overrides",
    modeAfter === "" && JSON.stringify(reasons) === JSON.stringify(["high", ""]),
    `mode=${JSON.stringify(modeAfter)} overrides=${JSON.stringify(reasons)}`);
  record("e2.reload-warn-box-hidden", warnHiddenAfter === true,
    "rtReasonWarn hidden=" + warnHiddenAfter);
  await shot(page, "e2-legacy-edit-save");
  await ctx.close();
});

// ===========================================================================
// (f) save -> reload persistence (edit + create + delete)
// ===========================================================================
// rtSyncFixedEffort rebuilds #rFixedEffort on EVERY preview response and
// resets the value to levels[0] when the current pick isn't in the new
// set — a selectOption("high") can be clobbered by a late preview. This
// helper waits for the final preview chips, picks the effort, then polls
// until the value survives a settle window (re-picking if a stale preview
// reset it).
async function settleFixedEffort(page, want, chips, timeout = 20000) {
  const chipsOk = await waitChips(page, PREVIEW_LVLS, chips, timeout);
  if (!chipsOk) return { chipsOk: false, value: await page.locator("#rFixedEffort").inputValue().catch(() => "") };
  const deadline = Date.now() + timeout;
  let value = "";
  while (Date.now() < deadline) {
    const sel = page.locator("#rFixedEffort");
    if (await sel.isDisabled().catch(() => true)) { await page.waitForTimeout(200); continue; }
    const has = await sel.locator(`option[value="${want}"]`).count();
    if (has) await sel.selectOption(want);
    await page.waitForTimeout(700); // let any in-flight preview land
    value = await sel.inputValue();
    if (value === want) return { chipsOk: true, value };
  }
  return { chipsOk: true, value };
}

await runCase("f.save-reload", {}, async () => {
  const { ctx, page } = await newPage("");
  // --- edit auto-chain: disable C -> A∩B = {low,high,max}; fixed/high ---
  await openEdit(page, "auto-chain");
  const rows = page.locator("#rtRows .rt-trow");
  await rows.nth(2).locator("input.rt-f-enabled").click();
  await page.locator("#rReasonMode").selectOption("fixed");
  const settled = await settleFixedEffort(page, "high", ["low", "high", "max"]);
  record("f.fixed-effort-settled", settled.value === "high",
    `chipsOk=${settled.chipsOk} effort=${settled.value}`);
  await page.locator("#routeSubmit").click();
  await drawerClosed(page);
  // The fixed-effort chip renders in the alias meta row (.rt-card-main >
  // .rt-cmeta) — per-target rows carry their own chips under .rt-chain-row.
  await page.waitForSelector(
    '.rt-card[data-alias="auto-chain"] .rt-card-main > .rt-cmeta > .rt-lvl-fixed',
    { state: "attached", timeout: 15000 });
  const fixedChip = (await page.locator(
    '.rt-card[data-alias="auto-chain"] .rt-card-main > .rt-cmeta > .rt-lvl-fixed').first().textContent()).trim();
  record("f.edit-saved-fixed-chip", fixedChip === "high", "fixed chip=" + JSON.stringify(fixedChip));

  // --- create uitest-save: auto mode, targets A+B (explicit providers so
  // the mock's per-provider fixtures resolve deterministically) ---
  await page.locator("#btnCreateRoute").click();
  await drawerOpen(page);
  await page.locator("#rAlias").fill("uitest-save");
  const fillTarget = async (i, model, prov) => {
    const row = page.locator("#rtRows .rt-trow").nth(i);
    await row.locator(".rt-f-model").fill(model);
    await row.locator(".rt-f-model").dispatchEvent("change"); // datalist-commit path
    // Provider options come from /routing/models providers[] — wait until
    // the wanted provider is selectable, then pick it explicitly.
    const ps = row.locator(".rt-f-prov");
    await ps.locator(`option[value="${prov}"]`)
      .waitFor({ state: "attached", timeout: 10000 });
    await ps.selectOption(prov);
  };
  await fillTarget(0, "model-a", "prov-a");
  await page.locator("#rtAddRow").click();
  await fillTarget(1, "model-b", "prov-b");
  await page.locator("#rReasonMode").selectOption("auto");
  // A∩B = {low,high,max} — "max" is in BOTH fixtures (B has xhigh+max too).
  const sharedOk = await waitChips(page, PREVIEW_LVLS, ["low", "high", "max"], 15000);
  record("f.create-preview-shared", sharedOk,
    "shared chips=" + JSON.stringify(await chipTexts(page, PREVIEW_LVLS)));
  await page.locator("#routeSubmit").click();
  await drawerClosed(page);
  await page.waitForSelector('.rt-card[data-alias="uitest-save"]', { state: "attached", timeout: 15000 });

  // --- reload and verify both aliases round-trip ---
  await page.reload({ waitUntil: "domcontentloaded" });
  await page.waitForSelector("body.authed", { timeout: 20000 });
  await page.locator("#hubtab-routing").click();
  await page.waitForSelector('.rt-card[data-alias="auto-chain"]', { state: "attached", timeout: 20000 });
  await page.waitForSelector('.rt-card[data-alias="uitest-save"]', { state: "attached", timeout: 20000 });

  const savedChips = await chipSet(page, LVLS_OF("uitest-save"));
  record("f.created-alias-levels", JSON.stringify(savedChips) === JSON.stringify(["high", "low", "max"]),
    "chips=" + JSON.stringify(savedChips));

  await openEdit(page, "uitest-save");
  const modeVal = await page.locator("#rReasonMode").inputValue();
  const m0 = await page.locator("#rtRows .rt-trow").nth(0).locator(".rt-f-model").inputValue();
  const m1 = await page.locator("#rtRows .rt-trow").nth(1).locator(".rt-f-model").inputValue();
  const p0 = await page.locator("#rtRows .rt-trow").nth(0).locator(".rt-f-prov").inputValue();
  const p1 = await page.locator("#rtRows .rt-trow").nth(1).locator(".rt-f-prov").inputValue();
  record("f.reload-mode", modeVal === "auto", "mode=" + modeVal);
  record("f.reload-targets", m0 === "model-a" && m1 === "model-b" && p0 === "prov-a" && p1 === "prov-b",
    `targets=${m0}@${p0},${m1}@${p1}`);
  await closeDrawer(page);

  // reopen auto-chain edit: fixed mode + effort + disabled C persist.
  await openEdit(page, "auto-chain");
  // Wait for THIS session's first preview before reading the effort select —
  // rtSyncFixedEffort only enables+populates it once preview state=ok lands.
  await page.waitForFunction(() => {
    const s = document.getElementById("rFixedEffort");
    return s && !s.disabled && s.options.length > 0;
  }, null, { timeout: 15000 });
  await page.waitForTimeout(300); // let any trailing preview settle
  const mode2 = await page.locator("#rReasonMode").inputValue();
  const eff2 = await page.locator("#rFixedEffort").inputValue();
  const enStates = await page.locator("#rtRows .rt-trow input.rt-f-enabled")
    .evaluateAll((els) => els.map((e) => e.checked));
  // BUG-2 regression: stored fixed/high must survive edit-form reopen.
  // Fixed in repo via rtFixedEffortPreferred — rtSyncFixedEffort claims
  // the parked value when it repopulates options after the first preview.
  record("f.reload-fixed", mode2 === "fixed" && eff2 === "high",
    `mode=${mode2} effort=${eff2} (stored=fixed/high)`);
  record("f.reload-target-enabled", JSON.stringify(enStates) === JSON.stringify([true, true, false]),
    "enabled=" + JSON.stringify(enStates));
  await closeDrawer(page);

  // delete uitest-save via card menu -> confirm (DELETE carries {"alias":…}
  // in the JSON body — the mock accepts both body and ?alias=)
  const delCard = page.locator('.rt-card[data-alias="uitest-save"]');
  const delBtn = delCard.locator('[data-fid^="rt-menu-"]');
  await delBtn.scrollIntoViewIfNeeded();
  await delBtn.click();
  await menuItemClick(page, "Delete");
  await page.locator("#modal .btn.primary-danger, #modal .btn.primary").last().click();
  await page.waitForFunction(() =>
    !document.querySelector('.rt-card[data-alias="uitest-save"]'),
    null, { timeout: 15000 }).catch(() => {});
  const stillThere = await page.locator('.rt-card[data-alias="uitest-save"]').count();
  record("f.delete-alias", stillThere === 0, "remaining=" + stillThere);
  await shot(page, "f-after-save-reload");
  await ctx.close();
});

// ===========================================================================
// (g) narrow viewport 375px: no horizontal overflow, chips wrap
// ===========================================================================
await runCase("g.narrow-375", {}, async () => {
  const { ctx, page } = await newPage("", { width: 375, height: 720 });
  // Force the chip strip narrower than its content so flex-wrap is actually
  // exercised (at 375px the two chips fit on one line otherwise).
  await page.addStyleTag({ content:
    '.rt-card[data-alias="auto-chain"] .rt-card-main > .rt-cmeta > .rt-lvls { width: 30px !important; }' });
  const m = await page.evaluate(() => {
    const de = document.documentElement;
    const card = document.querySelector('.rt-card[data-alias="auto-chain"]');
    const lvls = card && card.querySelector(".rt-card-main > .rt-cmeta > .rt-lvls");
    const chips = lvls ? [...lvls.querySelectorAll(":scope > .rt-lvl")] : [];
    const tops = chips.map((c) => Math.round(c.getBoundingClientRect().top));
    return {
      scrollW: de.scrollWidth, innerW: window.innerWidth,
      bodyScrollW: document.body.scrollWidth,
      lvlsW: lvls ? Math.round(lvls.getBoundingClientRect().width) : -1,
      flexWrap: lvls ? getComputedStyle(lvls).flexWrap : "",
      chipTops: tops,
      chipCount: chips.length,
    };
  });
  const noOverflow = m.scrollW <= m.innerW + 2 && m.bodyScrollW <= m.innerW + 2;
  record("g.narrow-no-h-overflow", noOverflow,
    `scrollW=${m.scrollW} innerW=${m.innerW} body=${m.bodyScrollW}`);
  const wrapped = m.chipCount >= 2 && new Set(m.chipTops).size >= 2;
  record("g.narrow-chips-wrap", wrapped,
    `chips=${m.chipCount} tops=${JSON.stringify(m.chipTops)}`);
  await shot(page, "g-narrow-375");
  await ctx.close();
});

// ===========================================================================
// (h) missing_data / unsupported targets -> badges + per-target "?" chip
// ===========================================================================
await runCase("h.missing-unsupported", {}, async () => {
  const { ctx, page } = await newPage("");
  const missBadges = await badgeTexts(page, BADGES_OF("missing-d"));
  record("h.missing-data-badge",
    missBadges.some((b) => /missing metadata/i.test(b)),
    "badges=" + JSON.stringify(missBadges));
  const qCount = await page.locator(
    '.rt-card[data-alias="missing-d"] .rt-chain-row .rt-lvl-q').count();
  record("h.missing-data-target-chip", qCount >= 1, "? chips=" + qCount);
  const unsBadges = await badgeTexts(page, BADGES_OF("unsupported-e"));
  record("h.unsupported-badge",
    unsBadges.some((b) => /unsupported/i.test(b)),
    "badges=" + JSON.stringify(unsBadges));
  await shot(page, "h-missing-unsupported");
  await ctx.close();
});

// ===========================================================================
await browser.close();
await srv.close();

console.log(`\n== ${pass} PASS / ${fail} FAIL`);
for (const r of results) {
  console.log(`  ${r.passed ? "PASS" : "FAIL"}  ${r.name}${r.detail ? " — " + r.detail : ""}`);
}
process.exit(fail ? 1 : 0);
