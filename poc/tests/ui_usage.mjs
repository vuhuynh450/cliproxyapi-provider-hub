#!/usr/bin/env node
// ui_usage.mjs — unit tests for the pure helpers embedded in the
// management UI's usage analytics module (internal/management/assets/app.js).
//
// The real functions are extracted from app.js source and executed in a
// node:vm sandbox (same technique as ui_cpamc_decode.mjs), so drift between
// the shipped code and these expectations fails here, not in the browser.
//
// Run: node poc/tests/ui_usage.mjs   (no browser needed)

import fs from 'node:fs';
import vm from 'node:vm';

const APP = new URL('../../internal/management/assets/app.js', import.meta.url).pathname;
const src = fs.readFileSync(APP, 'utf8');

// Extract `function name(` … up to the next top-level `function`/`/*` block.
function extractFn(name) {
  const start = src.indexOf('function ' + name + '(');
  if (start < 0) throw new Error(name + ' not found in app.js — test needs updating');
  let end = src.indexOf('\nfunction ', start + 1);
  const c = src.indexOf('\n/*', start + 1);
  if (c > -1 && (end === -1 || c < end)) end = c;
  if (end < 0) end = src.length;
  return src.slice(start, end);
}
function extractVar(name) {
  const start = src.indexOf('var ' + name + ' ');
  if (start < 0) throw new Error(name + ' not found');
  const end = src.indexOf(';', start);
  return src.slice(start, end + 1);
}

// Shared sandbox: `hub` is a module-level var in the browser script; the
// extract order below defines it as a context property before use.
const ctx = {
  String, Number, Math, Date, JSON, Intl,
  isFinite, isNaN, encodeURIComponent, decodeURIComponent,
  t: (k, vars) => { // minimal i18n stub: return "key{v=v}" so tests can grep
    let s = k;
    if (vars) for (const kk of Object.keys(vars)) s += '|' + kk + '=' + vars[kk];
    return s;
  },
  sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
};
ctx.hub = {
  usageFilter: {
    range: '7d', from: '', to: '',
    virtual_model: '', target_model: '', provider: '', status: '',
    timezone: '',
  },
  usageStatus: null,
};
vm.createContext(ctx);

const prologue = [
  extractVar('USAGE_COLOR_FB'),
  extractVar('USAGE_N_COLORS'),
  extractFn('usageIsoDay'),
  extractFn('usageDayAfter'),
  extractFn('usageParseDay'),
  extractFn('usageTz'),
  extractFn('usageRangeParams'),
  extractFn('fmtTokens'),
  extractFn('usageExact'),
  extractFn('usageHash'),
  extractFn('usageColorFor'),
  extractFn('csvFilename'),
  extractFn('usageSharePct'),
  extractFn('usageOldest'),
  extractFn('usageQuery'),
  extractFn('usageRowsPayload'),
  extractFn('usageReqTotals'),
].join('\n');
vm.runInContext(prologue, ctx);
const run1 = (expr) => vm.runInContext(expr, ctx);

let pass = 0, fail = 0;
const run = (name, got, want) => {
  const ok = got === want;
  console.log((ok ? 'PASS  ' : 'FAIL  ') + name +
    (ok ? '' : ` got=${JSON.stringify(got)} want=${JSON.stringify(want)}`));
  ok ? pass++ : fail++;
};

/* ---------- fmtTokens: 850 / 12.5K / 256K / 1.25M / 42.85M / 1.02B ---------- */
run('fmtTokens 850', run1('fmtTokens(850)'), '850');
run('fmtTokens 0', run1('fmtTokens(0)'), '0');
run('fmtTokens 12500', run1('fmtTokens(12500)'), '12.5K');
run('fmtTokens 256000', run1('fmtTokens(256000)'), '256K');
run('fmtTokens 1250000', run1('fmtTokens(1250000)'), '1.25M');
run('fmtTokens 42850000', run1('fmtTokens(42850000)'), '42.85M');
run('fmtTokens 1020000000', run1('fmtTokens(1020000000)'), '1.02B');
run('fmtTokens 999 (no unit promotion)', run1('fmtTokens(999)'), '999');
run('fmtTokens 999999 promotes to M', run1('fmtTokens(999999)'), '1M');
run('fmtTokens null stays missing (—), never 0', run1('fmtTokens(null)'), '—');
run('fmtTokens undefined stays missing', run1('fmtTokens(undefined)'), '—');
run('fmtTokens NaN stays missing', run1('fmtTokens("x")'), '—');

/* ---------- usageRangeParams: to is EXCLUSIVE (backend contract) ---------- */
// Pin "now" to a fixed local date; all returns are local YYYY-MM-DD.
const NOW = 'new Date(2026, 10, 28, 15, 30)'; // Sat 2026-11-28 15:30 local
run('today → [today, tomorrow)', run1(`JSON.stringify(usageRangeParams("today", ${NOW}))`),
  JSON.stringify({ from: '2026-11-28', to: '2026-11-29' }));
run('yesterday → [yesterday, today)', run1(`JSON.stringify(usageRangeParams("yesterday", ${NOW}))`),
  JSON.stringify({ from: '2026-11-27', to: '2026-11-28' }));
run('7d covers 7 calendar days', run1(`JSON.stringify(usageRangeParams("7d", ${NOW}))`),
  JSON.stringify({ from: '2026-11-22', to: '2026-11-29' }));
run('30d covers 30 calendar days', run1(`JSON.stringify(usageRangeParams("30d", ${NOW}))`),
  JSON.stringify({ from: '2026-10-30', to: '2026-11-29' }));
run('this month starts on the 1st', run1(`JSON.stringify(usageRangeParams("month", ${NOW}))`),
  JSON.stringify({ from: '2026-11-01', to: '2026-11-29' }));
run('all uses oldest_retained_at', run1(
  `JSON.stringify(usageRangeParams("all", ${NOW}, "2026-09-05T08:00:00Z"))`),
  JSON.stringify({ from: '2026-09-05', to: '2026-11-29' }));
run('all without oldest falls back to ~1 year', run1(
  `JSON.stringify(usageRangeParams("all", ${NOW}, ""))`),
  JSON.stringify({ from: '2025-11-29', to: '2026-11-29' }));
run('custom to-date is inclusive → exclusive+1d', run1(
  `JSON.stringify(usageRangeParams("custom", ${NOW}, "", "2026-11-01", "2026-11-10"))`),
  JSON.stringify({ from: '2026-11-01', to: '2026-11-11' }));
run('custom same day still yields from<to', run1(
  `JSON.stringify(usageRangeParams("custom", ${NOW}, "", "2026-11-10", "2026-11-10"))`),
  JSON.stringify({ from: '2026-11-10', to: '2026-11-11' }));
run('custom inverted range collapses to one day', run1(
  `JSON.stringify(usageRangeParams("custom", ${NOW}, "", "2026-11-10", "2026-11-05"))`),
  JSON.stringify({ from: '2026-11-10', to: '2026-11-11' }));
run('unknown range normalizes to 7d', run1(`JSON.stringify(usageRangeParams("bogus", ${NOW}))`),
  JSON.stringify({ from: '2026-11-22', to: '2026-11-29' }));

/* ---------- usageQuery: shared filter → query string ---------- */
ctx.hub.usageFilter = {
  range: 'custom', from: '2026-11-01', to: '2026-11-10',
  virtual_model: 'vm 1', target_model: '', provider: 'prov a', status: 'success',
  timezone: 'Asia/Ho_Chi_Minh',
};
const q = run1('usageQuery()');
run('query carries filters', q.includes('virtual_model=vm%201') &&
  q.includes('provider=prov%20a') && q.includes('status=success'), true);
run('query carries custom window', q.includes('from=2026-11-01') &&
  q.includes('to=2026-11-11'), true);
run('query carries timezone', q.includes('timezone=Asia%2FHo_Chi_Minh'), true);
run('empty filters omitted', q.includes('target_model='), false);
ctx.hub.usageFilter = {
  range: '7d', from: '', to: '',
  virtual_model: '', target_model: '', provider: '', status: '',
  timezone: '',
};
run('timezone falls back to Intl/UTC', run1('usageQuery()').match(/timezone=[^&]+/) !== null, true);
run('extra params appended', run1('usageQuery({limit:"50",cursor:"a b"})')
  .includes('limit=50&cursor=a%20b'), true);

/* ---------- usageColorFor: stable hash → CSS var with fallback ---------- */
const c1 = run1('usageColorFor("gpt-5-codex")');
const c2 = run1('usageColorFor("gpt-5-codex")');
run('color is stable for a model id', c1 === c2, true);
run('color is a var(--chart-N, hex) token', /^var\(--chart-[1-8], #[0-9a-f]{6}\)$/i.test(c1), true);
run('explicit slot index honored', run1('usageColorFor("anything", 2)'),
  run1('"var(--chart-3, " + USAGE_COLOR_FB[2] + ")"'));
run('other ids spread across palette', run1(
  'new Set(["a","b","c","d","e","f"].map(usageColorFor)).size >= 3'), true);

/* ---------- csvFilename ---------- */
run('server Content-Disposition wins',
  run1('csvFilename(\'attachment; filename="provider-hub-usage-requests-2026-11-28.csv"\', "models")'),
  'provider-hub-usage-requests-2026-11-28.csv');
run('fallback builds documented pattern',
  run1('csvFilename(null, "requests", "2026-11-28")'),
  'provider-hub-usage-requests-2026-11-28.csv');
run('filename* RFC5987 decoded',
  run1('csvFilename("attachment; filename*=UTF-8\'\'usage%20x.csv", "models")'),
  'usage x.csv');
run('path separators sanitized',
  run1('csvFilename(\'attachment; filename="../evil/x.csv"\', "requests")'),
  '.._evil_x.csv');
run('csv extension enforced', run1('csvFilename("attachment; filename=weird", "models")'),
  'weird.csv');

/* ---------- usageSharePct / usageReqTotals / usageRowsPayload ---------- */
run('share 0..1 → percent', run1('usageSharePct(0.425)'), 42.5);
run('share already percent', run1('usageSharePct(64)'), 64);
run('missing attempt counters never sum to 0',
  run1('usageReqTotals({attempts:[{input_tokens:null},{input_tokens:null}]}, "input_tokens")'),
  null);
run('present counters sum', run1(
  'usageReqTotals({attempts:[{input_tokens:10},{input_tokens:null},{input_tokens:5}]}, "input_tokens")'),
  15);
run('wrapped rows payload', run1('usageRowsPayload({rows:[1,2]})').length, 2);
run('bare array payload tolerated', run1('usageRowsPayload([1,2,3])').length, 3);
run('junk payload → empty rows', run1('usageRowsPayload("x")').length, 0);

console.log(`pass=${pass} fail=${fail}`);
process.exit(fail ? 1 : 0);
