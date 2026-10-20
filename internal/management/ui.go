package management

// uiHTML is the single-file Provider Manager UI (no framework, no external
// resources — CSP allows inline script/style only).
//
// Auth UX: the management-key form is the only path; the entered key is
// kept in this tab's sessionStorage only. The page never reads CPAMC's
// localStorage on its own: importing a key from the CPAMC session happens
// ONLY when the user explicitly clicks "Import from CPAMC session"
// (unversioned CPAMC internals, best-effort — failure shows a hint).
// The page never embeds or ships a key.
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
</style>
</head>
<body>
<div class="wrap">
  <h1>Provider Hub</h1>
  <div class="sub">Manage upstream provider instances. Authenticated calls go to
    <code>/v0/management/plugins/provider-hub</code> with the management key.</div>

  <div id="keyCard" class="card hidden">
    <h2>Management key</h2>
    <div id="keyMsg" class="msg err"></div>
    <div class="row">
      <div class="grow"><label>Key (kept in this tab's sessionStorage only)</label>
        <input id="keyInput" type="password" placeholder="management.secret-key" autocomplete="off"></div>
      <div><label>&nbsp;</label><button id="keySave">Connect</button></div>
      <div><label>&nbsp;</label><button id="cpamcImport" class="ghost">Import from CPAMC session</button></div>
    </div>
    <div class="sub" style="margin-top:10px">The key is read from CPAMC's localStorage only when you click
      "Import from CPAMC session" — nothing is read or stored without that explicit action.
      Standalone users paste the key here.</div>
  </div>

  <div id="app" class="hidden">
    <div class="card">
      <div class="row">
        <h2 class="grow">Instances</h2>
        <button class="ghost" id="reload">Reload</button>
        <button class="ghost" id="logout">Forget key</button>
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
var $ = function(id) { return document.getElementById(id); };

function mgmtKey() { return sessionStorage.getItem(KEY_STORE) || ""; }
function setKey(k) { if (k) sessionStorage.setItem(KEY_STORE, k); else sessionStorage.removeItem(KEY_STORE); }

// Opt-in import: CPAMC persists its key in localStorage when the user
// chose "remember". These are unversioned CPAMC internals — best effort,
// and only ever called from the explicit button click below.
function importCpamcKey() {
  try {
    var k = localStorage.getItem("managementKey");
    if (k) return k;
    var blob = localStorage.getItem("cli-proxy-auth");
    if (blob) {
      var s = blob;
      try { s = atob(blob); } catch (e) {}
      var m = s.match(/"?(?:managementKey|management_key|key)"?\s*:\s*"([^"]{4,})"/);
      if (m) return m[1];
    }
  } catch (e) {}
  return "";
}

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

function showKey(err) {
  $("keyCard").classList.remove("hidden");
  $("app").classList.add("hidden");
  keyMsg(err || "");
}
function showApp() {
  $("keyCard").classList.add("hidden");
  $("app").classList.remove("hidden");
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
    tr.innerHTML = "<td><b>" + esc(inst.id) + "</b>" + (inst.disabled ? "" : "") + "</td>" +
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
  setKey(k); msg(""); load();
});
$("cpamcImport").addEventListener("click", function() {
  var k = importCpamcKey();
  if (!k) { keyMsg("no CPAMC session key found — paste the management key manually"); return; }
  $("keyInput").value = k;
  keyMsg("key imported from CPAMC session — click Connect to use it");
});
$("keyInput").addEventListener("keydown", function(e) { if (e.key === "Enter") $("keySave").click(); });
$("logout").addEventListener("click", function() { setKey(""); location.reload(); });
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

// Boot: a session key (this tab, entered earlier) wins; otherwise the form
// is shown. CPAMC's localStorage is NEVER probed automatically — importing
// it requires the explicit button click above.
(function boot() {
  if (mgmtKey()) { load(); return; }
  showKey("");
})();
</script>
</body>
</html>`
