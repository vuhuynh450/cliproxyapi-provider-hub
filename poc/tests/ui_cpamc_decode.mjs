#!/usr/bin/env node
// ui_cpamc_decode.mjs — regression test for the CPAMC session decoder
// embedded in the management UI.
//
// CPAMC persists `localStorage["cli-proxy-auth"]` as an obfuscated blob.
// The format changed from `enc::v1::` (XOR, salt `...|host|UA`) to
// `enc::v2::` (XOR, salt `...|host`) — the v2 rollout broke the plugin's
// "import from CPAMC session" until the decoder handled both prefixes.
// This script extracts the *real* cpamcDecode() out of
// internal/management/assets/app.js and exercises it against blobs
// produced by CPAMC's own algorithm, so a future format drift fails here
// before it fails in production.
//
// Run: node poc/tests/ui_cpamc_decode.mjs  (no browser needed)

import fs from 'node:fs';
import vm from 'node:vm';

const APP = new URL('../../internal/management/assets/app.js', import.meta.url).pathname;
const src = fs.readFileSync(APP, 'utf8');
const start = src.indexOf('function cpamcDecode(raw) {');
const end = src.indexOf('\nfunction cpamcSessionKey()', start);
if (start < 0 || end < 0) {
  console.error('FAIL  cpamcDecode not found in app.js — test needs updating');
  process.exit(1);
}
const fnSrc = src.slice(start, end);

const HOST = '127.0.0.1:18317';
const UA = 'Mozilla/5.0 (test)';
const SALT = 'cli-proxy-api-webui::secure-storage';

function obfuscateWith(key, value) {
  const kb = new TextEncoder().encode(key);
  const data = new TextEncoder().encode(value);
  const out = new Uint8Array(data.length);
  for (let i = 0; i < data.length; i++) out[i] = data[i] ^ kb[i % kb.length];
  return Buffer.from(out).toString('base64');
}
function obfuscate(value, version) {
  return 'enc::v' + version + '::' + obfuscateWith(
    version === 1 ? `${SALT}|${HOST}|${UA}` : `${SALT}|${HOST}`, value);
}

function decode(raw) {
  const ctx = {
    location: { host: HOST },
    navigator: { userAgent: UA },
    atob: (s) => Buffer.from(s, 'base64').toString('binary'),
    TextEncoder, Uint8Array, String,
  };
  vm.createContext(ctx);
  vm.runInContext(fnSrc, ctx);
  return ctx.cpamcDecode(raw);
}

const auth = JSON.stringify({
  state: { apiBase: 'http://' + HOST, managementKey: 'poc-mgmt-key', rememberPassword: true },
  version: 0,
});

let pass = 0, fail = 0;
const run = (name, got, want) => {
  const ok = got === want;
  console.log((ok ? 'PASS  ' : 'FAIL  ') + name + (ok ? '' : ` got=${JSON.stringify(got)} want=${JSON.stringify(want)}`));
  ok ? pass++ : fail++;
};

run('v2 decodes current CPAMC auth blob', decode(obfuscate(auth, 2)), auth);
run('v1 decodes legacy CPAMC auth blob', decode(obfuscate(auth, 1)), auth);
run('plain JSON is not treated as obfuscated', decode(auth), null);
run('garbage prefix returns null', decode('enc::v9::xxxx'), null);
run('non-string returns null', decode(null), null);
run('wrong host salt does not yield the auth JSON',
  decode('enc::v2::' + obfuscateWith(`${SALT}|other.host`, auth)) === auth, false);

console.log(`pass=${pass} fail=${fail}`);
process.exit(fail ? 1 : 0);
