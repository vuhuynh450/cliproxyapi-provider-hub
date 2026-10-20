package management

// uiHTML is the single-file Provider Manager UI (no framework, no external
// resources — CSP allows inline script/style only).
//
// Auth UX (Option C — same-origin session integration):
// When this page runs inside CPAMC's plugin-resource iframe it shares the
// host origin, so it can read the *same* localStorage entries CPAMC itself
// writes on login. On boot it tries, in order:
//  1. a key already entered earlier in this tab (sessionStorage), then
//  2. the CPAMC persisted session ("cli-proxy-auth" blob + "isLoggedIn").
//
// The CPAMC blob is decoded with CPAMC's own client-side obfuscation
// (enc::v1:: base64 + XOR keyed by a fixed salt + host + user agent).
// This is a credential REUSE mechanism — the host Management API still
// authenticates every request. Only the two named keys are read; storage
// is never enumerated or scanned, the key never enters URLs/logs, and it
// is kept in this tab's sessionStorage only. Sessions not persisted by
// CPAMC (login without "remember me") cannot be recovered client-side —
// the manual key form remains as a documented fallback.
const uiHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Provider Hub</title>
<style>
:root { --bg:#0f1115; --card:#171a21; --line:#262b36; --fg:#e6e9ef; --dim:#9aa3b2; --ok:#3fb27f; --warn:#d9a13c; --err:#e05d5d; --accent:#4f8cff; }
@media (prefers-color-scheme: light) {
  :root { --bg:#f6f7f9; --card:#ffffff; --line:#e2e5ea; --fg:#1a1d23; --dim:#5c6470; }
}
* { box-sizing:border-box; }
body { font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif; background:var(--bg); color:var(--fg); margin:0; padding:24px 16px 48px; }
.wrap { max-width:960px; margin:0 auto; }
h1 { font-size:20px; margin:0 0 4px; }
h2 { font-size:15px; margin:0 0 10px; }
.sub { color:var(--dim); font-size:13px; margin-bottom:18px; }
.card { background:var(--card); border:1px solid var(--line); border-radius:10px; padding:16px; margin-bottom:16px; }
.row { display:flex; flex-wrap:wrap; gap:12px; align-items:center; }
.grow { flex:1; min-width:160px; }
label { display:block; font-size:12px; color:var(--dim); margin-bottom:4px; }
input[type=text], input[type=password], input[type=number], select, textarea {
  width:100%; background:var(--bg); color:var(--fg); border:1px solid var(--line); border-radius:6px; padding:7px 9px; font:inherit; font-size:13px; }
textarea { min-height:64px; font-family:ui-monospace,monospace; }
button { background:var(--accent); color:#fff; border:0; border-radius:6px; padding:7px 13px; font:inherit; font-size:13px; cursor:pointer; }
button.ghost { background:transparent; color:var(--fg); border:1px solid var(--line); }
button.danger { background:transparent; color:var(--err); border:1px solid var(--err); }
button:disabled { opacity:.5; cursor:default; }
table { width:100%; border-collapse:collapse; font-size:13px; }
th, td { text-align:left; padding:7px 8px; border-bottom:1px solid var(--line); vertical-align:top; }
th { color:var(--dim); font-weight:500; font-size:12px; }
code { background:var(--bg); border:1px solid var(--line); border-radius:4px; padding:1px 5px; font-size:12px; }
.pill { display:inline-block; padding:1px 8px; border-radius:99px; font-size:11px; border:1px solid var(--line); color:var(--dim); }
.pill.ok { color:var(--ok); border-color:var(--ok); }
.pill.off { color:var(--err); border-color:var(--err); }
.pill.stale { color:var(--warn); border-color:var(--warn); }
.msg { font-size:13px; padding:8px 10px; border-radius:6px; margin-bottom:10px; display:none; }
.msg.err { display:block; background:rgba(224,93,93,.12); color:var(--err); }
.msg.ok { display:block; background:rgba(63,178,127,.12); color:var(--ok); }
details { margin-top:8px; }
summary { cursor:pointer; color:var(--dim); font-size:12px; }
.mono { font-family:ui-monospace,monospace; font-size:12px; white-space:pre-wrap; word-break:break-all; }
.hidden { display:none !important; }
.actions button { margin-right:6px; margin-bottom:4px; }
.spin { display:inline-block; width:14px; height:14px; border:2px solid var(--line); border-top-color:var(--accent); border-radius:50%; animation:phspin .8s linear infinite; vertical-align:-2px; margin-right:8px; }
@keyframes phspin { to { transform:rotate(360deg); } }
.srclabel { font-size:11px; color:var(--dim); border:1px solid var(--line); border-radius:99px; padding:1px 8px; }
</style>
</head>
<body>
<div class="wrap">
  <h1>Provider Hub</h1>
  <div class="sub">Manage upstream provider instances. Authenticated calls go to
    <code>/v0/management/plugins/provider-hub</code> with the management key.</div>

  <div id="connCard" class="card hidden">
    <h2>Connecting</h2>
    <div class="sub"><span class="spin"></span><span id="connText">checking session…</span></div>
  </div>

  <div id="keyCard" class="card hidden">
    <h2>Management key</h2>
    <div id="keyMsg" class="msg err"></div>
    <div class="row">
      <div class="grow"><label>Key (kept in this tab's sessionStorage only)</label>
        <input id="keyInput" type="password" placeholder="management.secret-key" autocomplete="off"></div>
      <div><label>&nbsp;</label><button id="keySave">Connect</button></div>
      <div><label>&nbsp;</label><button id="cpamcImport" class="ghost">Import from CPAMC session</button></div>
    </div>
    <div class="sub" style="margin-top:10px">When opened inside CPAMC this page reuses the persisted CPAMC
      session automatically. Standalone users paste the key here, or import it explicitly.
      Only CPAMC's own "cli-proxy-auth"/"isLoggedIn" entries are read — nothing else.</div>
  </div>

  <div id="app" class="hidden">
    <div class="card">
      <div class="row">
        <h2 class="grow">Instances <span id="srcLabel" class="srclabel hidden"></span></h2>
        <button class="ghost" id="reload">Reload</button>
        <button class="ghost" id="logout">Disconnect</button>
      </div>
      <div id="msg" class="msg"></div>
      <div id="meta" class="sub"></div>
      <table><thead><tr>
        <th>ID</th><th>Adapter</th><th>Base URL</th><th>Keys</th><th>Models</th><th>State</th><th>Actions</th>
      </tr></thead><tbody id="instBody"></tbody></table>
    </div>

    <div class="card">
      <h2>Add provider instance</h2>
      <div class="row">
        <div class="grow"><label>ID (letters, digits, - _ .)</label><input id="fId" type="text" placeholder="my-provider"></div>
        <div class="grow"><label>Adapter</label><select id="fAdapter"></select></div>
      </div>
      <div class="row">
        <div class="grow"><label>Base URL (https, public host — or check "allow private")</label>
          <input id="fBase" type="text" placeholder="https://api.example.com"></div>
        <div style="width:150px"><label>Refresh interval</label><input id="fRefresh" type="text" placeholder="5m"></div>
      </div>
      <div class="row">
        <div class="grow"><label>Upstream API keys (one per line)</label><textarea id="fKeys" placeholder="sk-..."></textarea></div>
      </div>
      <div class="row">
        <div class="grow"><label>Include models (comma-separated, empty = publish discovered)</label><input id="fModels" type="text"></div>
        <div class="grow"><label>Exclude models (comma-separated)</label><input id="fExclude" type="text"></div>
      </div>
      <div class="row">
        <label style="margin:0"><input id="fPrivate" type="checkbox"> allow private upstream (http / private IP — dev only)</label>
        <button id="addBtn">Add instance</button>
      </div>
    </div>
  </div>
</div>

<script>
"use strict";
var API = "/v0/management/plugins/provider-hub";
var KEY_STORE = "provider-hub-mgmt-key";
var SRC_STORE = "provider-hub-key-src"; // "cpamc" | "manual"
var $ = function(id) { return document.getElementById(id); };
var watchTimer = null;

function mgmtKey() { return sessionStorage.getItem(KEY_STORE) || ""; }
function keySrc() { return sessionStorage.getItem(SRC_STORE) || "manual"; }
function setKey(k, src) {
  if (k) {
    sessionStorage.setItem(KEY_STORE, k);
    sessionStorage.setItem(SRC_STORE, src || "manual");
  } else {
    sessionStorage.removeItem(KEY_STORE);
    sessionStorage.removeItem(SRC_STORE);
  }
}

// ---- CPAMC session decode (enc::v1::) --------------------------------------
// Mirrors CPAMC's client-side obfuscation: atob -> XOR with
// TextEncoder("cli-proxy-api-webui::secure-storage|<host>|<UA>") -> UTF-8
// string -> JSON. Deterministic and identical in a same-origin iframe.
function cpamcDecode(raw) {
  if (typeof raw !== "string" || raw.indexOf("enc::v1::") !== 0) return null;
  var bin = raw.slice(9), bytes, salt, out = "", i;
  try {
    bin = atob(bin);
    bytes = new Uint8Array(bin.length);
    for (i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    salt = new TextEncoder().encode("cli-proxy-api-webui::secure-storage|" + location.host + "|" + navigator.userAgent);
    for (i = 0; i < bytes.length; i++) out += String.fromCharCode(bytes[i] ^ salt[i % salt.length]);
    return out;
  } catch (e) { return null; }
}

// Returns the persisted CPAMC management key, or "" when absent/expired.
// Reads exactly two keys — never enumerates storage.
function cpamcSessionKey() {
  try {
    var raw = localStorage.getItem("cli-proxy-auth");
    if (!raw) return "";
    var dec = cpamcDecode(raw) || raw, blob;
    try { blob = JSON.parse(dec); } catch (e) { blob = null; }
    var state = (blob && blob.state) || blob || {};
    var k = typeof state.managementKey === "string" ? state.managementKey : "";
    if (!k) return "";
    // "isLoggedIn" is only persisted for remembered sessions — exactly the
    // ones we may reuse. When CPAMC logs out it removes both keys.
    var li = localStorage.getItem("isLoggedIn");
    if (li != null && li !== "true") return "";
    return k;
  } catch (e) { return ""; }
}

function cpamcSessionAlive() { return cpamcSessionKey() !== ""; }

// Live logout/expiry: while a CPAMC-derived session is in use, verify the
// persisted session still exists. No retry loop — one clean disconnect.
function watchSession() {
  if (watchTimer) clearInterval(watchTimer);
  watchTimer = setInterval(function() {
    if (keySrc() !== "cpamc") { clearInterval(watchTimer); watchTimer = null; return; }
    var k = cpamcSessionKey();
    if (k !== mgmtKey()) {
      setKey("");
      stopAll();
      showKey("CPAMC session ended — reconnect or paste the management key");
    }
  }, 3000);
}
function stopAll() { if (watchTimer) { clearInterval(watchTimer); watchTimer = null; } }

function api(path, opts) {
  opts = opts || {};
  opts.headers = Object.assign({ "Authorization": "Bearer " + mgmtKey(),
    "Content-Type": "application/json" }, opts.headers || {});
  return fetch(API + path, opts).then(function(r) {
    return r.text().then(function(t) {
      var j = null; try { j = JSON.parse(t); } catch (e) {}
      if (r.status === 401 || r.status === 403) { setKey(""); showKey("key rejected by host — re-enter"); throw new Error("unauthorized"); }
      if (!r.ok) { throw new Error((j && j.error && j.error.message) || ("HTTP " + r.status)); }
      return j;
    });
  });
}

function msg(text, ok) {
  var el = $("msg"); el.textContent = text || "";
  el.className = "msg " + (text ? (ok ? "ok" : "err") : "");
}
function keyMsg(text) {
  var el = $("keyMsg"); el.textContent = text || "";
  el.className = "msg " + (text ? "err" : "");
}

function esc(s) { return String(s == null ? "" : s).replace(/[&<>"']/g, function(c) {
  return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]; }); }

function showOnly(id) {
  ["connCard", "keyCard", "app"].forEach(function(x) { $(x).classList.add("hidden"); });
  if (id) $(id).classList.remove("hidden");
}
function showConnecting(text) { $("connText").textContent = text || "checking session…"; showOnly("connCard"); }
function showKey(err) { showOnly("keyCard"); keyMsg(err || ""); }
function showApp() {
  showOnly("app");
  var s = $("srcLabel");
  if (keySrc() === "cpamc") { s.textContent = "CPAMC session"; s.classList.remove("hidden"); }
  else s.classList.add("hidden");
}

function statePills(inst) {
  var out = "";
  if (inst.disabled) out += ' <span class="pill off">disabled</span>';
  else out += ' <span class="pill ok">enabled</span>';
  var cat = inst.catalog || {};
  if (cat.stale) out += ' <span class="pill stale">stale</span>';
  if (inst.managed) out += ' <span class="pill">ui-managed</span>';
  if (inst.persisted === false) out += ' <span class="pill stale">not persisted</span>';
  return out;
}

function renderInstances(list) {
  var tb = $("instBody"); tb.innerHTML = "";
  list.forEach(function(inst) {
    var tr = document.createElement("tr");
    var keys = (inst.keys || []).map(function(k) { return "<code>" + esc(k.label) + "</code>"; }).join(" ");
    var models = (inst.models || []);
    var cat = inst.catalog || {};
    var modelCell = models.length + " published";
    if (cat.discovered_count != null) modelCell += " / " + cat.discovered_count + " discovered";
    var btns = "";
    if (inst.disabled) {
      btns += '<button class="ghost" data-act="enable">Enable</button>';
    } else {
      btns += '<button class="ghost" data-act="disable">Disable</button>';
      btns += '<button class="ghost" data-act="refresh">Refresh</button>';
    }
    btns += '<button class="ghost" data-act="models">Models</button>';
    btns += '<button class="danger" data-act="delete">Delete</button>';
    tr.innerHTML = "<td><b>" + esc(inst.id) + "</b></td>" +
      "<td>" + esc(inst.adapter) + "</td>" +
      "<td><code>" + esc(inst.base_url) + "</code></td>" +
      "<td>" + (keys || '<span class="pill">none</span>') + "</td>" +
      "<td>" + esc(modelCell) + "</td>" +
      "<td>" + statePills(inst) + "</td>" +
      '<td class="actions">' + btns + "</td>";
    tr.querySelectorAll("button").forEach(function(b) {
      b.addEventListener("click", function() { act(inst.id, b.getAttribute("data-act")); });
    });
    tb.appendChild(tr);
  });
  if (!list.length) tb.innerHTML = '<tr><td colspan="7" class="sub">no instances configured</td></tr>';
}

function load() {
  return api("/status").then(function(st) {
    showApp();
    var meta = "version " + esc(st.version || "?") + " · priority " + esc(st.priority) +
      (st.config_error ? ' · <span class="pill off">config_error</span>' : "");
    $("meta").innerHTML = meta;
    renderInstances(st.instances || []);
    var sel = $("fAdapter");
    if (sel.options.length === 0 && st.adapters) {
      st.adapters.forEach(function(a) {
        var o = document.createElement("option"); o.value = a; o.textContent = a; sel.appendChild(o);
      });
    }
  }).catch(function(e) { if (e.message !== "unauthorized") { showKey(""); msg(e.message); } });
}

function act(id, action) {
  if (action === "delete") {
    if (!confirm("Delete instance '" + id + "'? Its auth files and models are removed.")) return;
    api("/instances?id=" + encodeURIComponent(id), { method: "DELETE" })
      .then(function() { msg("'" + id + "' deleted", true); return load(); })
      .catch(function(e) { msg(e.message); });
    return;
  }
  if (action === "models") {
    api("/instances/models?id=" + encodeURIComponent(id))
      .then(function(v) { alert(id + " models:\n" + (v.models || []).join("\n")); })
      .catch(function(e) { msg(e.message); });
    return;
  }
  if (action === "refresh") {
    api("/instances/refresh?id=" + encodeURIComponent(id), { method: "POST", body: "{}" })
      .then(function() { msg("refresh requested for '" + id + "'", true); })
      .catch(function(e) { msg(e.message); });
    return;
  }
  var sub = action === "disable" ? "/instances/disable" : "/instances/enable";
  api(sub + "?id=" + encodeURIComponent(id), { method: "POST", body: "{}" })
    .then(function() { msg("'" + id + "' " + action + "d", true); return load(); })
    .catch(function(e) { msg(e.message); });
}

$("keySave").addEventListener("click", function() {
  var k = $("keyInput").value.trim(); if (!k) { keyMsg("key required"); return; }
  setKey(k, "manual"); msg(""); load();
});
$("cpamcImport").addEventListener("click", function() {
  var k = cpamcSessionKey();
  if (!k) { keyMsg("no persisted CPAMC session found — paste the management key manually (CPAMC login without 'remember me' cannot be imported)"); return; }
  setKey(k, "cpamc"); msg(""); watchSession(); load();
});
$("keyInput").addEventListener("keydown", function(e) { if (e.key === "Enter") $("keySave").click(); });
$("logout").addEventListener("click", function() { setKey(""); stopAll(); location.reload(); });
$("reload").addEventListener("click", function() { msg(""); load(); });

$("addBtn").addEventListener("click", function() {
  var spec = {
    id: $("fId").value.trim(),
    adapter: $("fAdapter").value,
    "base-url": $("fBase").value.trim(),
    keys: $("fKeys").value.split("\n").map(function(s) { return s.trim(); }).filter(Boolean),
    models: $("fModels").value.split(",").map(function(s) { return s.trim(); }).filter(Boolean),
    exclude: $("fExclude").value.split(",").map(function(s) { return s.trim(); }).filter(Boolean),
    "refresh-interval": $("fRefresh").value.trim(),
    "allow-private-upstream": $("fPrivate").checked
  };
  api("/instances", { method: "POST", body: JSON.stringify(spec) })
    .then(function(v) {
      msg("instance '" + (v.id || spec.id) + "' created" + (v.persisted === false ? " (in-memory only: overlay unwritable)" : ""), true);
      ["fId","fBase","fKeys","fModels","fExclude","fRefresh"].forEach(function(i){ $(i).value=""; });
      $("fPrivate").checked = false;
      return load();
    })
    .catch(function(e) { msg(e.message); });
});

// Boot sequence — no flicker: a "connecting" state is shown while probing.
//  1. key already entered in this tab          -> connect (source kept)
//  2. persisted CPAMC session (same-origin)    -> auto-connect
//  3. neither                                  -> manual key form
(function boot() {
  if (mgmtKey()) {
    if (keySrc() === "cpamc") {
      if (!cpamcSessionAlive()) { setKey(""); showKey("CPAMC session ended — reconnect or paste the management key"); return; }
      watchSession();
    }
    load(); return;
  }
  var k = cpamcSessionKey();
  if (k) {
    showConnecting("CPAMC session detected — connecting…");
    setKey(k, "cpamc");
    load().then(function() {
      if (mgmtKey()) watchSession();
    });
    return;
  }
  showKey("");
})();
</script>
</body>
</html>`
