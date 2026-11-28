// Phase F — full layout verification, framed + standalone, all viewports.
// Reproduces the CPAMC shell (fixed header + sidebar + same-origin iframe)
// and asserts: one scroll owner (.page), no content in the host-chrome band,
// no horizontal overflow and page width == iframe width at every viewport.
//
// Prerequisite: PoC host on :18317 (poc/host/start_host.sh) with a build
// that embeds the current UI assets.
// Usage: cd <dir with playwright installed> && node poc/tests/ui_layout_shell.mjs
//   PLAYWRIGHT_DIR=/home/vuhuynh450/projects/webmisa  (where node_modules lives)
// Env: ORIGIN (default http://127.0.0.1:18317)
import { createRequire } from "node:module";
import fs from "node:fs";
// Playwright is not a repo dependency: resolve it from PLAYWRIGHT_DIR
// (the checkout that has node_modules/playwright) or the current cwd.
const requireFrom = createRequire(
  (process.env.PLAYWRIGHT_DIR || process.cwd()) + "/noop.js",
);
const { chromium } = requireFrom("playwright");

const ORIGIN = process.env.ORIGIN || "http://127.0.0.1:18317";
const UI = "/v0/resource/plugins/provider-hub/ui";
const MGMT = "poc-mgmt-key";
const OUT = "/tmp/opencode/layout-after";
fs.mkdirSync(OUT, { recursive: true });

const VIEWPORTS = [
  [1920, 1080], [1600, 900], [1440, 900], [1366, 768], [1024, 768], [390, 844],
];
const SIDEBAR = 216, HEADER_H = 80;

const SHELL = (opts) => `<!doctype html><html lang="vi" data-theme="${opts.theme || "light"}"><head><meta charset="utf-8">
<title>CPAMC</title><style>
html,body{height:100%;margin:0;overflow:hidden;font-family:system-ui,sans-serif}
${opts.theme === "dark" ? "html{background:#161513;color:#eee}" : ""}
.main-header{position:fixed;top:0;left:0;right:0;height:${HEADER_H}px;z-index:1001;pointer-events:none;
  display:flex;align-items:center;gap:10px;padding:0 24px 0 18px;
  background:linear-gradient(180deg,${opts.theme === "dark" ? "rgba(21,20,18,.9)" : "rgba(246,244,241,.9)"},${opts.theme === "dark" ? "rgba(21,20,18,0)" : "rgba(246,244,241,0)"})}
.main-header .pill{pointer-events:auto;background:${opts.theme === "dark" ? "#2a2723" : "#fff"};border:1px solid ${opts.theme === "dark" ? "#4a453f" : "#ddd"};border-radius:16px;padding:6px 12px;font:600 12px system-ui}
.sidebar{position:fixed;left:${opts.offCanvas ? "-100%" : "0"};top:0;bottom:0;width:${opts.collapsed ? 60 : SIDEBAR}px;background:${opts.theme === "dark" ? "#1d1b18" : "#fff"};border-right:1px solid ${opts.theme === "dark" ? "#3a3530" : "#e5e5e5"};z-index:1000;transition:width .2s ease,left .2s ease}
.main{position:fixed;top:0;left:${opts.offCanvas ? 0 : (opts.collapsed ? 60 : SIDEBAR)}px;right:0;bottom:0;overflow:hidden;transition:left .2s ease}
iframe{display:block;width:100%;height:100%;border:0}
body.collapsed .sidebar{${opts.offCanvas ? "left:0;width:216px" : "width:60px"}}
body.collapsed .main{${opts.offCanvas ? "left:0" : "left:60px"}}
</style></head><body>
<header class="main-header"><span class="pill">CPAMC</span><span class="pill" style="margin-left:auto">VI</span><span class="pill">☾</span></header>
<aside class="sidebar"></aside>
<div class="main"><iframe id="hub" src="${UI}"></iframe></div>
<script>window.__setSidebar=(c)=>document.body.classList.toggle("collapsed",!!c)</script>
</body></html>`;

let pass = 0, fail = 0;
const ok = (n) => { pass++; console.log("PASS  " + n); };
const bad = (n, d) => { fail++; console.log("FAIL  " + n + (d ? " — " + d : "")); };
const report = {};

const browser = await chromium.launch();

async function newPage(vw, vh, opts) {
  const ctx = await browser.newContext({ viewport: { width: vw, height: vh }, colorScheme: opts.theme === "dark" ? "dark" : "light" });
  await ctx.addInitScript(({ MGMT, usageFilter }) => {
    try {
      sessionStorage.setItem("provider-hub-mgmt-key", MGMT);
      sessionStorage.setItem("provider-hub-key-src", "manual");
      sessionStorage.setItem("provider-hub-usage-filter", JSON.stringify(usageFilter));
    } catch (e) {}
  }, { MGMT, usageFilter: opts.usageFilter || { range: "all", virtual_model: "", target_model: "", provider: "", status: "" } });
  const page = await ctx.newPage();
  if (opts.framed) {
    await page.route("**/__frame*", (r) => r.fulfill({ status: 200, contentType: "text/html", body: SHELL(opts) }));
    await page.goto(ORIGIN + "/__frame", { waitUntil: "domcontentloaded" });
  } else {
    await page.goto(ORIGIN + UI, { waitUntil: "domcontentloaded" });
  }
  return { ctx, page };
}

function frameOf(page) { return page.frames().find((f) => f.url().includes("provider-hub/ui")); }

async function waitAuthed(page, framed) {
  let scope = framed ? frameOf(page) : page;
  for (let i = 0; i < 50 && !scope; i++) { await page.waitForTimeout(100); scope = frameOf(page); }
  if (!scope) throw new Error("iframe frame not found");
  await scope.waitForSelector("body.authed", { timeout: 25000 });
  return scope;
}

async function measure(scope) {
  return scope.evaluate(() => {
    const q = (s) => document.querySelector(s);
    const rect = (s) => { const e = q(s); if (!e) return null; const r = e.getBoundingClientRect(); return { x: +r.x.toFixed(1), y: +r.y.toFixed(1), w: +r.width.toFixed(1), h: +r.height.toFixed(1), bottom: +r.bottom.toFixed(1) }; };
    const cs = (s, p) => getComputedStyle(q(s))[p];
    const de = document.documentElement, pg = q(".page");
    // deep overflow audit: find elements wider than the page content box
    const contentW = pg ? pg.clientWidth : 0;
    const over = [];
    // Elements inside an intentional horizontal scroller (table wrapper,
    // mobile chart) are wider than the page by design — not layout overflow.
    const inXScroll = (el) => {
      for (let n = el.parentElement; n && n !== pg; n = n.parentElement) {
        const ox = getComputedStyle(n).overflowX;
        if (ox === "auto" || ox === "scroll") return true;
      }
      return false;
    };
    document.querySelectorAll(".page *").forEach((e) => {
      const r = e.getBoundingClientRect();
      if (r.width > contentW + 2 && r.height > 0 && !inXScroll(e))
        over.push((e.id ? "#" + e.id : e.className && typeof e.className === "string" ? "." + e.className.split(" ")[0] : e.tagName) + " w=" + Math.round(r.width));
    });
    const topR = rect(".top");
    const yBand = topR ? Math.max(1, topR.y - 4) : 2;
    const bandEl = document.elementFromPoint(40, yBand);
    const inPage = (el) => { for (let n = el; n; n = n.parentElement) if (n === pg) return true; return false; };
    const bandEl2 = document.elementFromPoint(Math.min(innerWidth - 40, 700), yBand);
    return {
      viewport: { w: innerWidth, h: innerHeight },
      framed: de.classList.contains("framed"),
      chromeTop: parseFloat(getComputedStyle(de).getPropertyValue("--chrome-top")) || 0,
      docOverflow: de.scrollWidth <= de.clientWidth,
      bodyOverflow: document.body.scrollWidth <= document.body.clientWidth,
      pageW: pg.clientWidth, pageInnerW: contentW,
      pageScrollX: pg.scrollWidth <= pg.clientWidth,
      winY: scrollY, htmlST: de.scrollTop, bodyST: document.body.scrollTop, pageST: pg.scrollTop,
      top: topR, page: rect(".page"), shell: rect(".shell"),
      topPos: cs(".top", "position"), topZ: cs(".top", "zIndex"),
      pageBelowTop: topR ? Math.abs(rect(".page").y - (topR.y + topR.h)) : null,
      bandContent: (bandEl && inPage(bandEl)) ? "content-in-band" : (bandEl2 && inPage(bandEl2) ? "content-in-band-right" : null),
      overwide: [...new Set(over)].slice(0, 6),
      zIndex: {
        drawer: cs("#drawer", "zIndex"), modal: cs("#modal", "zIndex"), toasts: cs("#toasts", "zIndex"),
      },
      summaryCols: q(".summary") ? getComputedStyle(q(".summary")).gridTemplateColumns.split(" ").length : 0,
      cardCount: document.querySelectorAll(".grid .pcard").length,
      firstCard: rect(".grid .pcard"),
      seg: rect(".seg"),
      filters: rect(".usage-filters"),
      bodyScrollable: document.body.scrollHeight > document.body.clientHeight + 2,
      docScrollable: de.scrollHeight > de.clientHeight + 2,
      pageScrollable: pg.scrollHeight > pg.clientHeight + 2,
    };
  });
}

function checkCommon(name, m, opts) {
  if (!m.docOverflow || !m.bodyOverflow) bad(name + " horizontal-overflow", `doc=${m.docOverflow} body=${m.bodyOverflow} overwide=${JSON.stringify(m.overwide)}`);
  else ok(name + " no-horizontal-overflow");
  if (m.overwide.length) bad(name + " overwide-elements", JSON.stringify(m.overwide)); else ok(name + " no-overwide-children");
  if (Math.abs(m.page.y - (m.top.y + m.top.h)) < 1) ok(name + " page-begins-under-header");
  else bad(name + " page-not-under-header", `page.y=${m.page.y} top.bottom=${m.top.bottom}`);
  const wantTop = opts.framed ? HEADER_H : 0;
  if (Math.abs(m.top.y - wantTop) <= 1) ok(name + ` header-at-y${m.top.y}`);
  else bad(name + " header-offset", `top.y=${m.top.y} expected ${wantTop}`);
  if (m.framed === opts.framed) ok(name + ` framed=${m.framed}`);
  else bad(name + " framed-flag", String(m.framed));
  if (opts.framed && Math.abs(m.chromeTop - HEADER_H) <= 1) ok(name + " chrome-top=" + m.chromeTop);
  else if (opts.framed) bad(name + " chrome-top", String(m.chromeTop));
  if (!m.docScrollable && m.pageScrollable) ok(name + " single-scroll-owner(page)");
  else if (!m.pageScrollable && !m.docScrollable) ok(name + " no-scroll-needed");
  else if (m.docScrollable) bad(name + " doc-scrolls", `docSH>${m.docScrollable}`);
  if (m.pageW === m.viewport.w) ok(name + ` page-full-width=${m.pageW}`);
  else bad(name + " page-width", `${m.pageW} vs ${m.viewport.w}`);
  if (m.winY === 0 && m.htmlST === 0 && m.bodyST === 0) ok(name + " doc-not-scrolled");
  else bad(name + " doc-scrolled", `winY=${m.winY} htmlST=${m.htmlST} bodyST=${m.bodyST}`);
  if (opts.scrollCheck === false) return;
  // generic: content must never be hit-tested inside the band above .top
  if (opts.framed && m.top.y > 4 && m.bandContent) bad(name + " content-above-header", m.bandContent);
  else if (opts.framed && m.top.y > 4) ok(name + " band-clean");
}

async function scrollAndCheck(scope, name, opts) {
  // scroll the one scroll owner (.page) to middle and bottom via wheel
  const st = await scope.evaluate(() => { const p = document.querySelector(".page"); p.scrollTop = 0; return p.scrollHeight - p.clientHeight; });
  if (st <= 0) return;
  await scope.evaluate(() => { const p = document.querySelector(".page"); p.scrollTop = Math.floor((p.scrollHeight - p.clientHeight) / 2); });
  await scope.waitForTimeout(200);
  const mid = await measure(scope);
  await scope.evaluate(() => { const p = document.querySelector(".page"); p.scrollTop = p.scrollHeight; });
  await scope.waitForTimeout(200);
  const bot = await measure(scope);
  for (const [tag, m] of [["mid", mid], ["bottom", bot]]) {
    if (m.top.y < opts.framedTop - 1 || Math.abs(m.top.y - opts.framedTop) > 1) bad(name + "-" + tag + " header-drift", `top.y=${m.top.y}`);
    else ok(name + "-" + tag + ` header-pinned(y=${m.top.y})`);
    if (opts.framed && m.bandContent) bad(name + "-" + tag + " band-content", m.bandContent);
    else if (opts.framed) ok(name + "-" + tag + " band-clean");
    if (m.pageST <= 0) bad(name + "-" + tag + " page-not-scrolled", "pageST=0");
  }
  await scope.evaluate(() => { const p = document.querySelector(".page"); p.scrollTop = 0; });
}

// ============================== framed matrix ==============================
for (const [w, h] of VIEWPORTS) {
  const name = `framed-${w}x${h}`;
  // CPAMC mobile (≤768): sidebar is off-canvas, iframe fills the width.
  const { ctx, page } = await newPage(w, h, { framed: true, offCanvas: w <= 768 });
  const scope = await waitAuthed(page, true);
  await scope.waitForSelector("#usageStats .stat-value:not(:empty)", { timeout: 20000 }).catch(() => {});
  await page.waitForTimeout(400);
  await scope.evaluate(() => document.querySelector("#hubtab-usage").click());
  await scope.waitForTimeout(600);

  const m = await measure(scope);
  checkCommon(name + ":usage", m, { framed: true });
  report[name] = m;
  await scrollAndCheck(scope, name + ":usage", { framedTop: HEADER_H });
  await page.screenshot({ path: `${OUT}-framed-${w}x${h}-usage.png` });

  // switch through the other tabs
  for (const tab of ["providers", "routing"]) {
    await scope.evaluate((t) => document.querySelector("#hubtab-" + t).click(), tab);
    await scope.waitForTimeout(600);
    const mm = await measure(scope);
    checkCommon(name + ":" + tab, mm, { framed: true });
    if (tab === "providers" && w >= 1366 && mm.firstCard && mm.cardCount >= 1) {
      // grid: no single stretched card on wide frames
      if (mm.cardCount >= 2 && mm.firstCard.w < mm.pageW * 0.7) ok(name + ":cards-grid-multi-col");
      else if (mm.cardCount >= 2) bad(name + ":card-stretched", `w=${mm.firstCard.w} page=${mm.pageW}`);
      else ok(name + ":card-single-ok");
    }
    await scrollAndCheck(scope, name + ":" + tab, { framedTop: HEADER_H });
  }
  await page.screenshot({ path: `${OUT}-framed-${w}x${h}-providers.png` });

  // sidebar collapse re-layout
  await page.evaluate(() => window.__setSidebar(true));
  await page.waitForTimeout(500);
  const mc = await measure(scope);
  if (mc.pageW === mc.viewport.w) ok(name + ":collapsed full-width=" + mc.pageW);
  else bad(name + ":collapsed", `${mc.pageW} vs ${mc.viewport.w}`);
  if (!mc.docOverflow) bad(name + ":collapsed h-overflow", "");
  await page.screenshot({ path: `${OUT}-framed-${w}x${h}-collapsed.png` });
  await page.evaluate(() => window.__setSidebar(false));
  await ctx.close();
}

// ============================== standalone matrix ===========================
for (const [w, h] of VIEWPORTS) {
  const name = `standalone-${w}x${h}`;
  const { ctx, page } = await newPage(w, h, { framed: false });
  const scope = await waitAuthed(page, false);
  await scope.waitForSelector("#usageStats .stat-value:not(:empty)", { timeout: 20000 }).catch(() => {});
  await page.waitForTimeout(400);
  await scope.evaluate(() => document.querySelector("#hubtab-usage").click());
  await scope.waitForTimeout(600);
  const m = await measure(scope);
  checkCommon(name + ":usage", m, { framed: false });
  report[name] = m;
  await scrollAndCheck(scope, name + ":usage", { framedTop: 0 });
  await page.screenshot({ path: `${OUT}-standalone-${w}x${h}-usage.png` });
  for (const tab of ["providers", "routing"]) {
    await scope.evaluate((t) => document.querySelector("#hubtab-" + t).click(), tab);
    await scope.waitForTimeout(500);
    checkCommon(name + ":" + tab, await measure(scope), { framed: false });
  }
  await ctx.close();
}

// ============================== layers / overlays ===========================
{
  const { ctx, page } = await newPage(1440, 900, { framed: true });
  const scope = await waitAuthed(page, true);
  await page.waitForTimeout(500);

  // provider card menu (z-menu over header)
  await scope.evaluate(() => document.querySelector("#hubtab-providers").click());
  await page.waitForTimeout(500);
  const menuBtn = scope.locator(".pcard .card-btn.menu-btn").first();
  if (await menuBtn.count()) {
    await menuBtn.click();
    await page.waitForTimeout(300);
    const mm = await scope.evaluate(() => {
      const m = document.querySelector(".menu");
      if (!m) return null;
      const r = m.getBoundingClientRect();
      const top = document.querySelector(".top").getBoundingClientRect();
      const at = document.elementFromPoint(r.x + 10, r.y + 10);
      return { z: getComputedStyle(m).zIndex, y: r.y, w: r.width, hit: at && (at.closest(".menu") ? "menu" : (at.id || at.className)) };
    });
    if (mm && mm.hit === "menu") ok("menu-over-page hit=" + mm.hit); else bad("menu-hit", JSON.stringify(mm));
    await page.screenshot({ path: `${OUT}-framed-1440-menu.png` });
    await page.keyboard.press("Escape");
    await page.waitForTimeout(200);
  } else bad("menu-btn", "none");

  // detail drawer
  const detailBtn = scope.locator(".pcard .card-btn").first();
  if (await detailBtn.count()) {
    await detailBtn.click();
    await page.waitForTimeout(600);
    const d = await scope.evaluate(() => {
      const dr = document.querySelector("#drawer");
      const r = dr.getBoundingClientRect();
      const panel = document.querySelector("#drawerPanel");
      const pr = panel.getBoundingClientRect();
      const head = document.querySelector("#drawer .drawer-head").getBoundingClientRect();
      const at = document.elementFromPoint(pr.x + 30, head.y + 10);
      return { top: r.y, open: dr.classList.contains("open"), z: getComputedStyle(dr).zIndex,
        panelW: pr.width, hit: at && (at.closest("#drawer") ? "drawer" : at.id || at.className),
        bodyScrollable: document.querySelector("#drawerBody").scrollHeight > document.querySelector("#drawerBody").clientHeight };
    });
    if (d.open && Math.abs(d.top - HEADER_H) <= 1) ok("drawer-top=" + d.top); else bad("drawer-top", JSON.stringify(d));
    if (d.hit === "drawer") ok("drawer-over-header"); else bad("drawer-hit", JSON.stringify(d));
    await page.screenshot({ path: `${OUT}-framed-1440-drawer.png` });
    await page.keyboard.press("Escape");
    await page.waitForTimeout(300);
  } else bad("detail-btn", "none");

  // toast
  await scope.evaluate(() => toast("Thử nghiệm toast dài: kiểm tra vị trí không che header", "info"));
  await page.waitForTimeout(300);
  const t = await scope.evaluate(() => {
    const box = document.getElementById("toasts");
    const r = box.getBoundingClientRect();
    const top = document.querySelector(".top").getBoundingClientRect();
    const at = document.elementFromPoint(r.x + 20, r.y + 10);
    return { y: r.y, z: getComputedStyle(box).zIndex, belowTop: r.y >= top.bottom, hit: at && (at.closest("#toasts") ? "toast" : at.id || at.className) };
  });
  if (t.belowTop && t.y > 0) ok("toast-below-header y=" + t.y); else bad("toast", JSON.stringify(t));
  await page.screenshot({ path: `${OUT}-framed-1440-toast.png` });
  await ctx.close();
}

// ============================== dark theme ==================================
for (const framed of [true, false]) {
  const name = (framed ? "framed" : "standalone") + "-dark-1440";
  const { ctx, page } = await newPage(1440, 900, { framed, theme: "dark" });
  const scope = await waitAuthed(page, framed);
  await page.waitForTimeout(600);
  await scope.evaluate(() => document.querySelector("#hubtab-usage").click());
  await scope.waitForTimeout(600);
  const m = await measure(scope);
  checkCommon(name, m, { framed });
  const theme = await scope.evaluate(() => document.documentElement.getAttribute("data-theme"));
  if (theme === "dark") ok(name + " data-theme=dark"); else bad(name + " theme", String(theme));
  await page.screenshot({ path: `${OUT}-${name}.png` });
  await ctx.close();
}

// ============================== empty usage =================================
{
  const { ctx, page } = await newPage(1440, 900, { framed: true, usageFilter: { range: "custom", from: "2020-01-01", to: "2020-01-02", virtual_model: "", target_model: "", provider: "", status: "" } });
  const scope = await waitAuthed(page, true);
  await scope.evaluate(() => document.querySelector("#hubtab-usage").click());
  await scope.waitForSelector("#usageStats .stat", { timeout: 20000 }).catch(() => {});
  await page.waitForTimeout(800);
  const m = await measure(scope);
  checkCommon("usage-empty", m, { framed: true });
  await scrollAndCheck(scope, "usage-empty", { framedTop: HEADER_H });
  await page.screenshot({ path: `${OUT}-framed-1440-usage-empty.png` });
  await ctx.close();
}

await browser.close();
fs.writeFileSync(OUT + "-report.json", JSON.stringify({ pass, fail, report }, null, 2));
console.log(`\n== ${pass} PASS / ${fail} FAIL — report ${OUT}-report.json`);
process.exit(fail ? 1 : 0);
