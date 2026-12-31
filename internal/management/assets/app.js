"use strict";
/* Provider Hub — management UI (V2)
   Vanilla ES2020, no framework, no external resources.
   Auth/session block below is a binding contract — do not change the
   named functions, constants or ids. */

var API = "/v0/management/plugins/provider-hub";
var KEY_STORE = "provider-hub-mgmt-key";
var SRC_STORE = "provider-hub-key-src"; // "cpamc" | "manual"
var $ = function(id) { return document.getElementById(id); };
var watchTimer = null;

function mgmtKey() { return sessionStorage.getItem(KEY_STORE) || ""; }
function keySrc() { return sessionStorage.getItem(SRC_STORE) || "manual"; }
function setKey(k, src) {
  if (k) { sessionStorage.setItem(KEY_STORE, k);
           sessionStorage.setItem(SRC_STORE, src || "manual"); }
  else { sessionStorage.removeItem(KEY_STORE);
         sessionStorage.removeItem(SRC_STORE); }
}
function cpamcDecode(raw) {
  if (typeof raw !== "string") return null;
  // CPAMC obfuscation formats:
  //   enc::v1:: — XOR salt "...|host|UA" (legacy)
  //   enc::v2:: — XOR salt "...|host"     (current; UA was dropped)
  var legacy = raw.indexOf("enc::v1::") === 0;
  if (!legacy && raw.indexOf("enc::v2::") !== 0) return null;
  var bin = raw.slice(9), bytes, salt, out = "", i;
  try {
    bin = atob(bin);
    bytes = new Uint8Array(bin.length);
    for (i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    salt = new TextEncoder().encode("cli-proxy-api-webui::secure-storage|" +
      location.host + (legacy ? "|" + navigator.userAgent : ""));
    for (i = 0; i < bytes.length; i++)
      out += String.fromCharCode(bytes[i] ^ salt[i % salt.length]);
    return out;
  } catch (e) { return null; }
}
function cpamcSessionKey() {
  try {
    var raw = localStorage.getItem("cli-proxy-auth");
    if (!raw) return "";
    var dec = cpamcDecode(raw) || raw, blob;
    try { blob = JSON.parse(dec); } catch (e) { blob = null; }
    var state = (blob && blob.state) || blob || {};
    var k = typeof state.managementKey === "string" ? state.managementKey : "";
    if (!k) return "";
    var li = localStorage.getItem("isLoggedIn");
    if (li != null && li !== "true") return "";
    return k;
  } catch (e) { return ""; }
}

// Inference base URL from the CPAMC session (not a credential, so no
// isLoggedIn gate): reused to prefill the OpenCode drawer's Base URL.
function cpamcApiBase() {
  try {
    var raw = localStorage.getItem("cli-proxy-auth");
    if (!raw) return "";
    var dec = cpamcDecode(raw) || raw, blob;
    try { blob = JSON.parse(dec); } catch (e) { blob = null; }
    var state = (blob && blob.state) || blob || {};
    return typeof state.apiBase === "string" ? state.apiBase : "";
  } catch (e) { return ""; }
}
function cpamcSessionAlive() { return cpamcSessionKey() !== ""; }
function watchSession() {
  if (watchTimer) clearInterval(watchTimer);
  watchTimer = setInterval(function() {
    if (keySrc() !== "cpamc") { clearInterval(watchTimer); watchTimer=null; return; }
    if (cpamcSessionKey() !== mgmtKey()) {
      setKey(""); stopAll();
      // → show auth-failed state: "CPAMC session ended"
      sessionEnded();
    }
  }, 3000);
}
function stopAll() {
  if (watchTimer) { clearInterval(watchTimer); watchTimer=null; }
  stopRoutePoll();
  stopUsagePoll();
  hub.routing = null; hub.routingLoaded = false; hub.routingError = null;
  hub.rtStatus = null; hub.rtStatusBusy = false;
  hub.modelIds = null; hub.modelIdsAt = 0; hub.modelIdsBusy = false;
  hub.modelDefs = null; hub.modelDefsAt = 0; hub.modelDefsBusy = false;
  hub.usageLoading = false; hub.usageErr = null; hub.usageStale = false;
  hub.usageCollected = false; hub.usageStatus = null; hub.usageSummary = null;
  hub.usageTimeseries = null; hub.usageVirtualModels = null;
  hub.usageModels = null; hub.usageReqRows = []; hub.usageReqCursor = null;
  hub.usageReqMoreLoading = false; hub.usageSig = null;
}

/* ======================================================================
   i18n — en + vi. Resolution order:
   sessionStorage "provider-hub-lang" override → CPAMC "cli-proxy-language"
   (kl blob via cpamcDecode) → parent <html lang> → navigator.language.
   ====================================================================== */

var I18N = {
  en: {
    "common.skip": "Skip to content",
    "common.close": "Close",
    "common.cancel": "Cancel",
    "common.loading": "Loading…",
    "common.never": "Never",
    "common.none": "None",
    "common.yes": "Yes",
    "common.modelsOne": "{n} model",
    "common.modelsMany": "{n} models",
    "common.keysOne": "{n} key",
    "common.keysMany": "{n} keys",
    "common.accountOne": "{n} account",
    "common.accountMany": "{n} accounts",
    "common.discard": "Discard",

    "conn.connected": "Connected",
    "conn.connecting": "Connecting…",
    "conn.offline": "Not connected",

    "page.providers.title": "Providers",
    "page.providers.sub": "Upstream providers publishing their models through this server.",
    "page.providers.add": "Add provider",
    "page.routing.title": "Model routing",
    "page.routing.sub": "Virtual models fan out to preferred targets with automatic fallback.",
    "page.routing.add": "Create virtual model",
    "page.usage.title": "Token usage",
    "page.usage.sub": "Token usage and fallback history for smart routing. Missing usage is never guessed.",
    "page.refreshed": "Data refreshed.",

    "view.switch": "Layout",
    "view.grid": "Grid view",
    "view.list": "List view",
    "sort.label": "Sort by",
    "sort.nameAsc": "Name A–Z",
    "sort.nameDesc": "Name Z–A",
    "sort.statusAsc": "Status: active first",
    "sort.statusDesc": "Status: inactive first",

    "app.subtitle": "Upstream provider manager",
    "app.notifications": "Notifications",
    "header.cpamcSession": "CPAMC session",
    "header.disconnect": "Disconnect",
    "header.refresh": "Refresh",
    "header.add": "Add provider",
    "header.more": "More actions",
    "header.langSwitch": "Switch language",
    "header.themeSwitch": "Toggle theme",

    "auth.title": "Enter the management key",
    "auth.help": "This page manages upstream provider instances through the host Management API. The key is kept in this tab's session only.",
    "auth.label": "Management key",
    "auth.connect": "Connect",
    "auth.importCpamc": "Import from CPAMC session",
    "auth.keyRequired": "Management key is required.",
    "auth.importFail": "No persisted CPAMC session found — a CPAMC login without “remember me” cannot be imported. Paste the management key manually.",
    "auth.connecting": "Connecting…",
    "auth.connectingCpamc": "CPAMC session detected — connecting…",
    "auth.checking": "Checking session…",
    "auth.ended": "CPAMC session ended — reconnect or paste the management key.",
    "auth.rejected": "Key rejected by the host — please re-enter.",
    "auth.networkFail": "Could not reach the management API. Check the connection and try again.",

    "sum.providers": "Providers",
    "sum.active": "Active",
    "sum.models": "Published models",
    "sum.keys": "Accounts / API keys",

    "rt.stats.vms": "Virtual models",
    "rt.stats.on": "Enabled",
    "rt.stats.targets": "Total targets",
    "rt.stats.cooldown": "In cooldown",

    "banner.title": "Attention needed",

    "filter.search": "Search providers…",
    "filter.all": "All",
    "filter.active": "Active",
    "filter.disabled": "Disabled",
    "filter.error": "Error",

    "card.lastSync": "Last sync {t}",
    "card.modelsLbl": "models",
    "card.keysLbl": "keys",
    "card.accountLbl": "account",
    "card.manage": "Manage",
    "card.viewModels": "View models",
    "card.menu": "Actions",
    "card.enable": "Enable",
    "card.disable": "Disable",
    "card.refreshModels": "Refresh models",
    "card.delete": "Delete",

    "status.active": "Active",
    "status.disabled": "Disabled",
    "status.stale": "Stale",
    "status.error": "Error",
    "status.unknown": "Unknown",

    "empty.none.title": "No providers yet",
    "empty.none.sub": "Connect an upstream provider to publish its models through this server.",
    "empty.none.cta": "Add your first provider",
    "empty.search.title": "No matches",
    "empty.search.sub": "No provider matches “{q}”.",
    "empty.search.clear": "Clear search",
    "filter.clear": "Clear search",
    "empty.filter.title": "Nothing matches these filters",
    "empty.filter.sub": "Try another status filter or clear the current selection.",
    "empty.filter.clear": "Clear filters",

    "time.justNow": "just now",
    "time.minAgo": "{n}m ago",
    "time.hourAgo": "{n}h ago",
    "time.dayAgo": "{n}d ago",

    "adapter.ollamacloud.name": "Ollama Cloud",
    "adapter.ollamacloud.desc": "Hosted Ollama models — ollama.com, API key auth.",
    "adapter.openai-compat.name": "OpenAI Compatible",
    "adapter.openai-compat.desc": "Any OpenAI-compatible endpoint (base URL + key).",
    "adapter.commandcode.name": "Command Code",
    "adapter.commandcode.desc": "Command Code account — browser sign-in or a user_… API key.",
    "adapter.generic.desc": "Provider adapter “{id}”.",

    "add.title": "Add provider",
    "add.chooseType": "Choose provider type",
    "add.providerId": "Provider ID",
    "add.idHint": "Letters, digits, “-” and “_”. Used to prefix public model names.",
    "add.baseUrl": "Base URL",
    "add.apiKeys": "Upstream API keys",
    "add.addKey": "Add another key",
    "add.showKey": "Show key",
    "add.hideKey": "Hide key",
    "add.removeKey": "Remove row",
    "add.advanced": "Advanced settings",
    "add.refreshInterval": "Refresh interval",
    "add.includeModels": "Include models",
    "add.includeHint": "Comma-separated. Empty = publish every discovered model.",
    "add.excludeModels": "Exclude models",
    "add.customBase": "Custom base URL (override)",
    "add.private": "Allow private upstream (http / private IP)",
    "add.privateWarn": "Lowers SSRF protection — only enable for trusted networks. The server still validates the address.",
    "add.cancel": "Cancel",
    "add.submit": "Add provider",
    "add.ollamaAuto": "Uses https://ollama.com automatically — override below if needed.",
    "add.ccAuto": "Uses https://api.commandcode.ai automatically — override below if needed.",
    "add.ccKeyLabel": "API key (user_…)",
    "add.ccKeyHint": "Optional — leave it empty and sign in afterwards.",
    "add.ccKeyPh": "user_…",
    "add.err.id": "ID must start with a letter or digit and use only letters, digits, “-”, “_” (max 64).",
    "add.err.idRequired": "Provider ID is required.",
    "add.err.baseRequired": "Base URL is required.",
    "add.err.baseUrl": "Base URL must start with http:// or https://.",
    "add.err.adapter": "Choose a provider type.",
    "add.discard": "Discard changes?",
    "add.created": "Provider “{id}” added.",
    "add.notPersisted": "Saved for this session only — config overlay is not writable (not persisted).",

    "detail.title": "Provider details",
    "detail.managedBy": "managed",
    "detail.notPersisted": "not persisted",

    "tabs.overview": "Overview",
    "tabs.account": "Account",
    "tabs.models": "Models",
    "tabs.keys": "API Keys",
    "tabs.quota": "Quota",
    "tabs.settings": "Settings",

    "ov.groupMain": "Overview",
    "ov.groupConn": "Connection",
    "ov.groupAdv": "Advanced",
    "ov.adapter": "Adapter",
    "ov.baseUrl": "Base URL",
    "ov.copyUrl": "Copy base URL",
    "ov.status": "Status",
    "ov.publishedModels": "Published models",
    "ov.apiKeys": "API keys",
    "ov.lastRefresh": "Last refresh",
    "ov.refreshInterval": "Refresh interval",
    "ov.discovered": "Discovered models",
    "ov.managed": "Managed by this UI",
    "ov.persisted": "Persisted to config",
    "ov.srcLabel": "Config source",
    "ov.srcUi": "UI overlay (this page)",
    "ov.srcConfig": "Config file",
    "ov.catalogError": "Catalog error",
    "ov.refreshBtn": "Refresh models",
    "ov.refreshDisabled": "Enable the instance to refresh models",
    "ov.lastRefreshed": "Last refreshed {t}",
    "ov.refreshDone": "Refresh requested — catalog updates in the background.",

    "models.search": "Search models…",
    "models.empty": "No models published.",
    "models.noMatchTitle": "No matches",
    "models.noMatch": "No model matches “{q}”.",
    "models.copy": "Copy public model ID",
    "models.copied": "Copied",
    "models.include": "Include list",
    "models.exclude": "Exclude list",
    "models.count": "{n} models",
    "models.shown": "{shown} of {total}",
    "models.disabled": "Instance is disabled — models are retracted.",

    "keys.add": "Add key",
    "keys.addPlaceholder": "sk-…",
    "keys.addBtn": "Add",
    "keys.remove": "Remove key",
    "keys.added": "Key added.",
    "keys.removed": "Key removed.",
    "keys.removeConfirmTitle": "Remove this key?",
    "keys.removeConfirm": "Key “{label}” will be removed from “{id}”. This cannot be undone.",
    "keys.lastKey": "Only key — an instance needs at least one",
    "keys.alreadyRemoved": "Key was already removed",
    "keys.removeBtn": "Remove",
    "keys.replaceTitle": "Replace all keys",
    "keys.replaceSub": "Replaces the entire key set — existing keys not pasted here are dropped. One per line.",
    "keys.replaceUnmanaged": "This instance is config-owned — replacing writes a UI-managed override.",
    "keys.replaceBtn": "Replace keys",
    "keys.replaceConfirmTitle": "Replace all keys?",
    "keys.replaceConfirm": "All existing keys for “{id}” will be replaced by the entries you provided.",
    "keys.replaced": "Keys replaced.",
    "keys.empty": "No keys configured.",
    "keys.required": "Enter at least one key.",

    "quota.title": "Upstream quota",
    "quota.snapshot": "Latest snapshot",
    "quota.refresh": "Refresh quota",
    "quota.refreshed": "Quota refreshed.",
    "quota.retry": "Retry",
    "quota.fetchFail": "Couldn't load quota",
    "quota.unsupported": "Quota information is not supported by this provider.",
    "quota.error": "Could not read quota",
    "quota.noKeys": "No quota data available.",
    "quota.sessionRemaining": "Session remaining",
    "quota.weeklyRemaining": "Weekly remaining",
    "quota.balanceUsd": "Balance (USD)",
    "quota.panelTitle": "Usage limits",
    "quota.stale": "Refresh failed — showing the previous snapshot.",
    "quota.usedPct": "{pct}% used",
    "quota.leftPct": "{pct}% left",
    "quota.winSession": "Session",
    "quota.winWeekly": "Weekly",
    "quota.resetIn": "Resets in {t}",
    "quota.resetSoon": "Resets soon",
    "quota.durMin": "{n} min",
    "quota.durHourMin": "{h} h {m} min",
    "quota.durDayHour": "{d} d {h} h",
    "quota.credits": "Credits",
    "quota.creditsRemain": "{usd} left",
    "quota.periodUntil": "Period ends {d}",
    "quota.periodFrom": "Period from {d}",
    "quota.periodRange": "Period {f} – {u}",
    "quota.creditsUsed": "{usd} used",
    "quota.purchased": "Purchased credits",
    "quota.usageTitle": "Last 7 days activity",
    "quota.usageWeeklyTitle": "Models used this quota week",
    "quota.usageWeeklyApprox": "Window start is derived from the reset time; its boundaries are approximate.",
    "quota.usageWeeklyDerived": "Window start is derived from the reset time.",
    "quota.usageHistoryNote": "7-day history may differ from the quota-period figures.",
    "quota.usageShowAll": "Show all ({n})",
    "quota.usageTotal": "Total requests",
    "quota.usageUsd": "Usage (USD)",
    "quota.tokensIn": "Input tokens",
    "quota.tokensOut": "Output tokens",
    "quota.usageFail": "Couldn't load usage data",
    "quota.reqOne": "{n} request",
    "quota.reqMany": "{n} requests",

    "acc.login": "Sign in to Command Code",
    "acc.enterKey": "Enter API key",
    "acc.notConnected": "Not signed in",
    "acc.waiting": "Waiting for sign-in…",
    "acc.waitingSub": "Finish signing in on the Command Code page that just opened.",
    "acc.reopen": "Re-open sign-in page",
    "acc.connected": "Connected",
    "acc.expired": "Sign-in session expired — try again.",
    "acc.error": "Sign-in failed",
    "acc.plan": "Plan",
    "acc.identity": "Account",
    "acc.key": "Key",
    "acc.connectedAt": "Connected at",
    "acc.check": "Check connection",
    "acc.disconnect": "Sign out",
    "acc.disconnectTitle": "Sign out of Command Code?",
    "acc.disconnectText": "The stored credential for “{id}” will be removed. You can sign in again at any time.",
    "acc.disconnected": "Signed out.",
    "acc.disabledNote": "Enable the instance to sign in.",
    "acc.planError": "Could not read the plan",
    "acc.planStale": "previously verified",
    "acc.planUnverified": "not verified",
    "acc.planConfig": "Configured plan",
    "acc.planErrTimeout": "Command Code is responding too slowly",
    "acc.planErrNoCred": "The credential was not accepted",
    "acc.planErrRateLimit": "Rate limited — try again later",
    "acc.planErrNoSub": "No active plan found",
    "acc.planErrUnknownId": "Unrecognized plan",
    "acc.checkFailed": "Check failed — showing the last known account state.",
    "acc.popupBlocked": "Pop-up blocked — use “Re-open sign-in page” to continue.",

    "set.baseUrl": "Base URL",
    "set.refreshInterval": "Refresh interval",
    "set.include": "Include models",
    "set.exclude": "Exclude models",
    "set.private": "Allow private upstream",
    "set.privateWarn": "Lowers SSRF protection — only enable for trusted networks. The server still validates the address.",
    "set.save": "Save changes",
    "set.saved": "Settings saved.",
    "set.unsaved": "Unsaved changes",
    "set.readonlyId": "ID and adapter are read-only — delete and re-add to change.",
    "set.id": "ID",
    "set.adapter": "Adapter",
    "set.danger": "Danger zone",
    "set.dangerSub": "Disabling retracts this provider's credentials and models. Deleting removes its auth files and models.",
    "set.enable": "Enable provider",
    "set.disable": "Disable provider",
    "set.delete": "Delete provider",
    "set.discard": "Discard unsaved changes?",

    "act.enabled": "Provider “{id}” enabled.",
    "act.disabled": "Provider “{id}” disabled.",
    "act.refresh": "Refresh requested for “{id}”.",
    "act.deleted": "Provider “{id}” deleted.",
    "act.gone": "This provider no longer exists.",

    "del.title": "Delete provider?",
    "del.text": "will be deleted. This removes its auth files and models.",
    "del.confirm": "Delete",

    "hubtab.label": "Hub sections",
    "hubtab.providers": "Providers",
    "hubtab.routing": "Routing",
    "hubtab.usage": "Usage",

    "usageTab.refresh": "Refresh",
    "usageTab.refreshed": "Usage data refreshed.",
    "usageTab.export": "Export CSV",
    "usageTab.export.requests": "Requests",
    "usageTab.export.virtual-models": "Virtual models",
    "usageTab.export.models": "Actual models",
    "usageTab.exported": "Exported {kind} CSV.",
    "usageTab.exportFail": "Couldn't export usage CSV.",
    "usageTab.exportClamped": "Exports are limited to 90 days — the file covers the most recent 90 days.",
    "usageTab.fetchFail": "Couldn't load usage data",
    "usageTab.stale": "Couldn't refresh usage — showing the previous data.",
    "usageTab.retry": "Retry",
    "usageTab.storageError": "Couldn't update usage statistics",
    "usageTab.disabled": "Usage analytics is disabled — no new records are being collected.",
    "usageTab.bannerDropped": "{n} records were dropped because the write queue was full.",
    "usageTab.bannerWrite": "{n} write errors were reported while storing usage.",
    "usageTab.collecting": "Collecting since {t}",
    "usageTab.oldest": "Oldest retained data {t}",
    "usageTab.retention": "Retention {n} days",
    "usageTab.partial": "Some requests have no token data. Missing values are shown as “—” and are never counted as zero.",
    "usageTab.totalTokens": "Total tokens",
    "usageTab.totalTokensHint": "Canonical input + output across every attempt in range.",
    "usageTab.requests": "Requests",
    "usageTab.requestsHint": "Logical client requests in range.",
    "usageTab.input": "Input tokens",
    "usageTab.inputHint": "Prompt tokens reported by upstreams; cached tokens are a subset.",
    "usageTab.output": "Output tokens",
    "usageTab.outputHint": "Completion tokens reported by upstreams; reasoning is a subset.",
    "usageTab.cached": "Cached",
    "usageTab.cachedHint": "Prompt tokens served from the upstream cache.",
    "usageTab.reasoning": "Reasoning",
    "usageTab.reasoningHint": "Reasoning tokens included in output.",
    "usageTab.successRate": "Success rate",
    "usageTab.successRateHint": "{ok} successful attempts out of {n}.",
    "usageTab.fallback": "Fallback",
    "usageTab.fallbackHint": "Requests that needed more than one target.",
    "usageTab.missing": "Missing usage",
    "usageTab.missingHint": "Attempts where upstream did not report token usage.",
    "usageTab.coverage": "Coverage",
    "usageTab.coverageHint": "{withUsage} of {total} attempts reported usage.",
    "usageTab.exact": "{label}: {value}",
    "usageTab.unknown": "Unknown",
    "usageTab.filter.label": "Usage filters",
    "usageTab.filter.range": "Time range",
    "usageTab.filter.virtual": "Virtual model",
    "usageTab.filter.target": "Target model",
    "usageTab.filter.provider": "Provider",
    "usageTab.filter.status": "Status",
    "usageTab.filter.all": "All",
    "usageTab.filter.customFrom": "From",
    "usageTab.filter.customTo": "To",
    "usageTab.filter.reset": "Reset filters",
    "usageTab.range.today": "Today",
    "usageTab.range.yesterday": "Yesterday",
    "usageTab.range.7d": "Last 7 days",
    "usageTab.range.30d": "Last 30 days",
    "usageTab.range.month": "This month",
    "usageTab.range.all": "All retained time",
    "usageTab.range.custom": "Custom",
    "usageTab.status.success": "Success",
    "usageTab.status.failed": "Failed",
    "usageTab.status.exhausted": "Exhausted",
    "usageTab.status.interrupted": "Interrupted",
    "usageTab.status.canceled": "Canceled",
    "usageTab.status.in_progress": "In progress",
    "usageTab.chart.title": "Tokens over time",
    "usageTab.chart.sub": "Stacked by actual target model. The top 8 are shown; the rest are grouped as Other.",
    "usageTab.chart.empty": "No time-series data in this range.",
    "usageTab.chart.other": "Other",
    "usageTab.chart.metric.total": "Total",
    "usageTab.chart.metric.input": "Input",
    "usageTab.chart.metric.output": "Output",
    "usageTab.chart.tip": "{model} · {bucket}: {tokens} tokens",
    "usageTab.dist.title": "Token distribution",
    "usageTab.dist.sub": "Share of total tokens per actual model in the selected range.",
    "usageTab.dist.empty": "No model distribution in this range.",
    "usageTab.vm.title": "Virtual models",
    "usageTab.vm.sub": "Expand a virtual model to see its target breakdown, reasoning levels and share.",
    "usageTab.vm.empty": "No virtual-model usage in this range.",
    "usageTab.vm.requests": "{n} requests",
    "usageTab.vm.tokens": "{v} tokens",
    "usageTab.vm.target": "Target model",
    "usageTab.vm.reasoning": "Reasoning",
    "usageTab.vm.share": "Share",
    "usageTab.vm.missing": "{n} missing",
    "usageTab.reasoning.mixed": "Mixed",
    "usageTab.reasoning.default": "Default",
    "usageTab.models.title": "Actual model statistics",
    "usageTab.models.sub": "Per target model and provider; expand a row for the virtual-model breakdown.",
    "usageTab.models.search": "Search models…",
    "usageTab.models.empty": "No actual-model usage in this range.",
    "usageTab.models.model": "Model",
    "usageTab.models.provider": "Provider",
    "usageTab.models.cached": "Cached",
    "usageTab.models.requests": "Requests",
    "usageTab.models.missing": "{n} attempts without usage",
    "usageTab.models.virtuals": "Virtual models",
    "usageTab.models.noVirtuals": "No virtual-model breakdown.",
    "usageTab.req.title": "Request history",
    "usageTab.req.sub": "Newest first. Expand a request to inspect every attempt.",
    "usageTab.req.empty": "No requests recorded in this range.",
    "usageTab.req.time": "Time",
    "usageTab.req.virtual": "Virtual model",
    "usageTab.req.actual": "Actual model",
    "usageTab.req.reasoning": "Reasoning",
    "usageTab.req.duration": "Duration",
    "usageTab.req.status": "Status",
    "usageTab.req.attempts": "Attempts",
    "usageTab.req.attempt": "Attempt",
    "usageTab.req.error": "Error",
    "usageTab.req.usageUnknown": "Usage: Unknown",
    "usageTab.req.mayConsume": "May have consumed",
    "usageTab.req.loadMore": "Load more",
    "usageTab.req.loading": "Loading…",
    "usageTab.req.partialHint": "Some attempts have no token data.",
    "usageTab.req.noAttempts": "No attempts recorded for this request.",
    "usageTab.req.skipped": "{n} skipped targets",
    "usageTab.req.stream": "Stream",
    "usageTab.req.attemptCount": "{n} attempts",
    "usageTab.req.more": "Show attempts",
    "usageTab.durMs": "{n} ms",
    "usageTab.durSec": "{n} s",
    "usageTab.durMinSec": "{m}m {s}s",
    "usageTab.err.quota": "Quota",
    "usageTab.err.transient": "Transient",
    "usageTab.err.fatal": "Fatal",
    "usageTab.err.canceled": "Canceled",
    "usageTab.err.cooldown_skip": "Cooldown skip",
    "usageTab.err.unknown": "Unknown",
    "usageTab.usage.reported": "Reported",
    "usageTab.usage.partial": "Partial",
    "usageTab.usage.missing": "Unknown",

    "rt.enabled": "Smart routing",
    "rt.aliasesOne": "{n} virtual model",
    "rt.aliasesMany": "{n} virtual models",
    "rt.refresh": "Refresh",
    "rt.add": "Add virtual model",
    "rt.fetchFail": "Couldn't load routing",
    "rt.retry": "Retry",
    "rt.empty.title": "No virtual models yet",
    "rt.empty.sub": "An alias fans out to its targets in order, with automatic fallback on failure. Clients call it as <instance>/smart/<alias>.",
    "rt.empty.cta": "Create your first virtual model",
    "rt.copyId": "Copy public model ID",
    "rt.edit": "Edit",
    "rt.enable": "Enable",
    "rt.disable": "Disable",
    "rt.delete": "Delete",
    "rt.delTitle": "Delete virtual model?",
    "rt.delText": "“{alias}” will be removed. Clients using its public model ID stop resolving.",
    "rt.delBtn": "Delete",
    "rt.state.healthy": "Available",
    "rt.state.active": "Active",
    "rt.state.probing": "Recovering",
    "rt.state.cooldown": "Cooldown {t}",
    "rt.state.quota": "Quota exceeded",
    "rt.state.unknown": "Unknown",
    "rt.state.failures": "{n} failed",
    "rt.state.disabled": "Disabled",
    "rt.state.paused": "Paused",
    "rt.role.primary": "Primary",
    "rt.role.fallback": "Fallback",
    "rt.reason": "Reason",
    "rt.publicIds": "Public model ID",
    "rt.noPublicIds": "No public ID yet — enable smart routing and this virtual model to publish it.",
    "rt.chainEmpty": "No targets yet. Add one so this virtual model can route.",
    "rt.aliasToggle": "Enable or disable this virtual model",
    "rt.modelClear": "Clear selected model",
    "rt.smartSub": "Picks targets in order and fails over automatically.",
    "rt.events": "Recent events",
    "rt.evTime": "Time",
    "rt.evAlias": "Alias",
    "rt.evTarget": "Target",
    "rt.evEvent": "Event",
    "rt.evStatus": "Status",
    "rt.evReason": "Reason",
    "rt.evEmpty": "No routing events recorded yet.",
    "rt.evRecentOnly": "Only the {n} most recent events are shown.",
    "rt.evRequestId": "Request ID",
    "rt.evDecision": "Decision",
    "rt.evSkip": "Skip reason",
    "rt.evSkip.context": "context",
    "rt.evSkip.output": "output",
    "rt.evSkip.vision": "missing vision",
    "rt.evSkip.audio": "missing audio",
    "rt.evSkip.tools": "missing tools",
    "rt.evSkip.quota": "quota",
    "rt.evSkip.cooldown": "cooldown",
    "rt.evSkip.error": "error",
    "rt.evSkipped": "Skipped",
    "rt.evSelected": "Selected",
    "rt.evStatsInput": "Estimated input {v}",
    "rt.evStatsOutput": "Output budget {v}",
    "rt.evStatsContext": "Context limit {v}",
    "rt.evOk": "Success",
    "rt.evWarn": "Warning",
    "rt.evError": "Error",
    "rt.evUnknown": "Unknown",
    "rt.evName.success": "Success",
    "rt.evName.fallback": "Fallback",
    "rt.evName.cooldown": "Cooldown",
    "rt.evName.error": "Error",
    "rt.evName.probe_start": "Probe started",
    "rt.evName.probe_fail": "Probe failed",
    "rt.evName.selected": "Selected",
    "rt.evName.ctx_skip": "Context skip",
    "rt.evName.ctx_overflow_skip": "Overflow skip",
    "rt.evName.context_overflow": "Context overflow",
    "rt.reasonUnknown": "Upstream error (no details)",
    "rt.masterOff": "Smart routing is off — virtual models are not served.",
    "rt.sync.step.saved": "Saved",
    "rt.sync.step.syncing": "Syncing",
    "rt.sync.step.published": "Published",
    "rt.sync.step.ready": "Targets ready",
    "rt.sync.step.saved.title": "Configuration is committed to the overlay file.",
    "rt.sync.step.saved.titleDirty": "Configuration saved but durability on disk is not confirmed yet.",
    "rt.sync.step.syncing.title": "The routing record mirrors the current config on the host.",
    "rt.sync.step.syncing.titleActive": "The routing record is being synced to the host (background worker).",
    "rt.sync.step.published.title": "smart/* aliases are registered on the host by the routing record.",
    "rt.sync.step.ready.title": "Every target has metadata — routing and reasoning levels are resolved.",
    "rt.sync.step.ready.titleLoading": "Native provider metadata is still loading — this can take a few minutes after startup.",
    "rt.sync.banner.conflict": "Routing record conflict",
    "rt.sync.banner.conflictBody": "The file “provider-hub.routing.json” exists but is not recognized as plugin-owned — the plugin cannot publish smart/* aliases and will never overwrite or remove it. Back up that file if needed, then move it out of the auth directory; the next sync re-creates the routing record automatically (no restart needed).",
    "rt.sync.banner.saveFailed": "Routing record write failed",
    "rt.sync.banner.saveFailedBody": "The host could not write the routing record. Check the auth directory is writable and retry — the sync worker retries automatically.",
    "rt.sync.banner.authDir": "Credential directory unknown",
    "rt.sync.banner.authDirBody": "No credential has been written yet, so the host auth directory is unknown and smart/* aliases cannot be published. Connect a native credential (add an instance or sign in) — the routing record follows automatically on the next sync.",
    "rt.sync.banner.secretUnbound": "Secret not persisted yet",
    "rt.sync.banner.secretUnboundBody": "The signing secret is not bound to a persisted file yet, so the routing record cannot be signed durably. This usually resolves on its own once the first credential write lands — wait for the next sync.",
    "rt.sync.banner.persistUnconfirmed": "Config save not yet confirmed on disk",
    "rt.sync.banner.persistUnconfirmedBody": "The overlay rename landed but durability was never verified — a restart could lose the last change. Keep the app running and check free disk space; the next successful save clears this.",
    "rt.sync.banner.overlayCorrupt": "Overlay file needs attention",
    "rt.sync.banner.overlayCorruptBody": "The overlay file is missing, corrupt or unreadable — managed changes may not survive a restart. Run a small save (e.g. toggle an alias) to rewrite it, or inspect the file.",
    "rt.sync.banner.independentOff": "smart/* is still published per instance",
    "rt.sync.banner.independentOffBody": "Independent publishing is off: every enabled credential publishes the aliases. To let the plugin own publishing through a single routing record, set “routing.independent: true” in the base config file and save it — the host picks up config changes automatically. This cannot be enabled from the UI.",
    "rt.sync.banner.syncing": "Syncing routing configuration…",
    "rt.sync.banner.syncingBody": "The background worker is applying the committed config to the host — smart/* publishing converges within a few seconds.",
    "rt.sync.banner.syncError": "Last sync pass failed",
    "rt.sync.banner.syncErrorBody": "The last background sync reported an error — publishing may be stale. The worker retries automatically.",
    "rt.sync.banner.notSynced": "Waiting for the first sync",
    "rt.sync.banner.notSyncedBody": "The routing record has not been synced yet — the background worker picks it up within a few seconds.",
    "rt.sync.native.loading": "loading",
    "rt.sync.native.error": "failed",
    "rt.sync.native.empty": "no credential",
    "rt.sync.native.unsupported": "unsupported",
    "rt.sync.metaWait": "Native metadata is loading for {providers} — this can take a few minutes after startup. Reasoning levels and context limits appear automatically when it is ready.",
    "rt.sync.metaWaitErr": "Native metadata for {providers} is not ready yet — this is common right after startup and recovers on its own within a few minutes. Routing uses spec fallbacks until then. If it persists, the provider may be missing a credential.",
    "rt.sync.chipWait": "Metadata is loading — can take a few minutes after startup",
    "rt.sync.catalog.loading": "Loading native metadata…",
    "rt.sync.catalog.empty-no-credential": "Native metadata not ready — possibly no credential for this provider, possibly still syncing after startup",
    "rt.sync.catalog.error-timeout": "Metadata fetch timed out",
    "rt.sync.catalog.error-rpc": "Metadata fetch failed",
    "rt.sync.catalog.pending": "Waiting to load native metadata",
    "rt.sync.catalog.unsupported-callback": "The host cannot provide native metadata",
    "rt.alias": "Alias",
    "rt.aliasHint": "Lowercase letters, digits and “-”. Clients call it as <instance>/smart/<alias>.",
    "rt.aliasLocked": "The alias can't change after creation.",
    "rt.displayName": "Display name",
    "rt.general": "General",
    "rt.advanced": "Advanced",
    "rt.ctx.section": "Context policy",
    "rt.ctx.policy": "Context policy",
    "rt.ctx.legacy": "Legacy — no context gate",
    "rt.ctx.legacyBadge": "Legacy (no context gate)",
    "rt.ctx.safe": "Safe — smallest window across targets",
    "rt.ctx.adaptive": "Adaptive — first fitting target per request",
    "rt.ctx.custom": "Custom — user-set window and output",
    "rt.ctx.policyHint": "Legacy keeps the old behavior. Safe limits every request to the smallest target window; Adaptive picks the first target that fits; Custom uses your own window and output budget.",
    "rt.ctx.policyTitle": "Context policy: {p}",
    "rt.ctx.nameLegacy": "Legacy",
    "rt.ctx.nameSafe": "Safe",
    "rt.ctx.nameAdaptive": "Adaptive",
    "rt.ctx.nameCustom": "Custom",
    "rt.ctx.window": "Context window (tokens)",
    "rt.ctx.windowHint": "Required for Custom. Positive whole number.",
    "rt.ctx.outputBudget": "Output budget (tokens)",
    "rt.ctx.outputHint": "Required for Custom. Positive whole number no larger than the context window.",
    "rt.ctx.overrideWindow": "Context window override",
    "rt.ctx.overrideMax": "Max output override",
    "rt.ctx.overrideWindowPh": "Context window override (optional)",
    "rt.ctx.overrideMaxPh": "Max output override (optional)",
    "rt.ctx.resolved": "Resolved",
    "rt.ctx.advertised": "{ctx} · {out}",
    "rt.ctx.advertisedTitle": "Advertised context: {ctx} · max output: {out}",
    "rt.ctx.contextUnit": "context",
    "rt.ctx.outputUnit": "out",
    "rt.ctx.unknownValue": "—",
    "rt.ctxSrc.verified": "Verified",
    "rt.ctxSrc.catalog": "Catalog",
    "rt.ctxSrc.spec": "Spec",
    "rt.ctxSrc.manual": "Manual",
    "rt.ctxSrc.unknown": "Unknown",
    "rt.cap.legacy": "Legacy (no capability gate)",
    "rt.cap.safe": "Caps: Safe",
    "rt.cap.adaptive": "Caps: Adaptive",
    "rt.cap.nameLegacy": "Legacy",
    "rt.cap.nameSafe": "Safe",
    "rt.cap.nameAdaptive": "Adaptive",
    "rt.cap.policyTitle": "Capability policy: {p}",
    "rt.inputMods": "Input: {list}",
    "rt.err.ctxPositive": "Enter a positive whole number.",
    "rt.err.ctxWindowLtBudget": "Context window must be greater than or equal to the output budget.",
    "rt.err.ctxOverridePositive": "Enter a positive whole number or leave this empty.",
    "rt.targets": "Targets (fallback order)",
    "rt.enabledForm": "Virtual model enabled",
    "rt.providerAuto": "Auto (from model)",
    "rt.targetsHint": "Requests try targets top to bottom and fail over automatically.",
    "rt.usage": "{id} · {e}/{n} targets enabled",
    "rt.targetModel": "Target model",
    "rt.targetModelPh": "Pick a model or type an ID",
    "rt.targetProvider": "Provider (optional)",
    "rt.reasoning": "Reasoning effort",
    "rt.reasoningDefault": "Default",
    "rt.reasoningModelHint": "Follows the selected model. An unsupported effort was reset to Default.",
    "rt.reasoningPickModel": "Pick a model first.",
    "rt.reason.section": "Reasoning mode",
    "rt.reason.mode": "Reasoning mode",
    "rt.reason.modeUnset": "Default — keep current behavior",
    "rt.reason.modeAuto": "Auto — shared levels",
    "rt.reason.modeFixed": "Fixed — one level",
    "rt.reason.modeHint": "Auto exposes only the reasoning levels every enabled target supports; Fixed pins a single level. Unset keeps per-target overrides (legacy).",
    "rt.reason.modeUnsetAuto": "Default — effective Auto",
    "rt.reason.modeUnsetLegacy": "Default — effective Legacy",
    "rt.reason.fixed": "Fixed effort",
    "rt.reason.fixedHint": "Only levels shared by every enabled target are selectable.",
    "rt.reason.fixedNone": "No shared level yet — fix the targets below.",
    "rt.reason.fixedDisabled": "Pick Fixed mode to choose a level.",
    "rt.reason.errInvalid": "This level is not in the current shared set — pick a valid level.",
    "rt.reason.legacyWarn": "Per-target reasoning overrides are set but will be ignored under this mode — remove them or switch back to Default (legacy).",
    "rt.reason.clearOverrides": "Clear overrides",
    "rt.reason.legacyBadge": "Legacy",
    "rt.reason.perTargetWarn": "per-target overrides",
    "rt.reason.legacyTitle": "Legacy mode: per-target reasoning overrides are applied — levels are not shared across targets.",
    "rt.reason.previewTitle": "Reasoning preview",
    "rt.reason.previewLoading": "Computing…",
    "rt.reason.previewUnavailable": "Preview unavailable — the server does not support it yet or the request failed.",
    "rt.reason.previewNoTargets": "No enabled targets — nothing to intersect.",
    "rt.reason.shared": "Shared levels",
    "rt.reason.sharedNone": "No shared levels",
    "rt.reason.targets": "Per target",
    "rt.reason.state.ok": "ok",
    "rt.reason.state.missing_data": "missing metadata",
    "rt.reason.state.unsupported": "unsupported",
    "rt.reason.state.empty_intersection": "no shared level",
    "rt.reason.state.no_targets": "no targets",
    "rt.reason.missingCount": "missing metadata on {n} target(s)",
    "rt.reason.levelsOf": "Levels: {list}",
    "rt.reason.levelsUnknown": "Levels unknown",
    "rt.reason.levelsMissing": "Metadata missing",
    "rt.reason.levelsUnsupported": "No effort levels",
    "rt.reason.levelsNotShared": "Not in the shared set",
    "rt.reason.levelsFixed": "Fixed level",
    "rt.reason.levelsIn": "Shared",
    "rt.targetEnabled": "Enabled",
    "rt.moveUp": "Move target up",
    "rt.moveDown": "Move target down",
    "rt.removeTarget": "Remove target",
    "rt.addTarget": "Add target",
    "rt.createTitle": "Add virtual model",
    "rt.editTitle": "Edit virtual model",
    "rt.createSubmit": "Create virtual model",
    "rt.saveSubmit": "Save changes",
    "rt.discard": "Discard changes?",
    "rt.err.aliasRequired": "Alias is required.",
    "rt.err.alias": "Alias must start with a lowercase letter or digit and use only lowercase letters, digits and “-”.",
    "rt.err.aliasExists": "A virtual model with this alias already exists.",
    "rt.err.targetRequired": "Add at least one target.",
    "rt.err.modelRequired": "Every target needs a model.",
    "rt.err.modelField": "Pick a model for this target.",
    "rt.created": "Virtual model “{alias}” created.",
    "rt.saved": "Virtual model “{alias}” saved.",
    "rt.deleted": "Virtual model “{alias}” deleted.",
    "rt.enabledOk": "Smart routing enabled.",
    "rt.disabledOk": "Smart routing disabled.",
    "rt.aliasEnabled": "Virtual model “{alias}” enabled.",
    "rt.aliasDisabled": "Virtual model “{alias}” disabled.",
    "rt.ocExport": "Copy OpenCode config",
    "rt.oc.title": "OpenCode config — {alias}",
    "rt.oc.provider": "Provider ID",
    "rt.oc.providerHint": "OpenCode provider prefix for the model id (default cliproxy).",
    "rt.oc.base": "Base URL (inference /v1)",
    "rt.oc.baseHint": "CLIProxyAPI inference URL — NOT the management path. /v1 appended once.",
    "rt.oc.env": "Credential env var",
    "rt.oc.envHint": "Set {v} on the OpenCode host; no key is exported.",
    "rt.oc.envHintInline": "Unused — the API key below is written into the config as settings.apiKey.",
    "rt.oc.apiKey": "API key (optional, inline)",
    "rt.oc.apiKeyHint": "Paste the CLIProxyAPI inference key to export it inline as settings.apiKey. Leave empty to keep the env var. The key lives in the config file — anything can read it.",
    "rt.oc.mergeHint": "Merge into {path}",
    "rt.oc.note": "This explicit model config overrides opencode-dynamic-custom-providers-v2 discovery; it does not auto-sync later.",
    "rt.oc.tabId": "Model ID",
    "rt.oc.tabModel": "Model config",
    "rt.oc.tabFull": "Full config",
    "rt.oc.copy": "Copy",
    "rt.oc.copied": "Copied {label}",
    "rt.oc.copyFail": "Clipboard unavailable — select and copy manually.",
    "rt.oc.fullMissing": "Full config unavailable — fill Base URL first.",
    "rt.oc.loading": "Loading…",
    "rt.oc.noMeta": "Metadata not advertised",
    "rt.oc.tools": "Tools",
    "rt.oc.warn.legacy": "Legacy routing policy — no context metadata is advertised; limits are omitted.",
    "rt.oc.warn.ctx": "Context window is unknown — no context limit is advertised.",
    "rt.oc.warn.out": "Max output is unknown — no output budget is advertised.",
    "rt.oc.warn.caps": "Tools capability is not confirmed by every target — capabilities.tools is omitted.",
    "rt.oc.warn.unpub": "This model is not published — clients may not resolve its ID.",
    "rt.oc.warn.base": "Base URL is empty — the full config needs an inference /v1 URL.",

    "toast.dismiss": "Dismiss"
  },

  vi: {
    "common.skip": "Bỏ qua tới nội dung",
    "common.close": "Đóng",
    "common.cancel": "Hủy",
    "common.loading": "Đang tải…",
    "common.never": "Chưa từng",
    "common.none": "Không có",
    "common.yes": "Có",
    "common.modelsOne": "{n} model",
    "common.modelsMany": "{n} model",
    "common.keysOne": "{n} khóa",
    "common.keysMany": "{n} khóa",
    "common.accountOne": "{n} tài khoản",
    "common.accountMany": "{n} tài khoản",
    "common.discard": "Hủy thay đổi",

    "conn.connected": "Đã kết nối",
    "conn.connecting": "Đang kết nối…",
    "conn.offline": "Chưa kết nối",

    "page.providers.title": "Nhà cung cấp",
    "page.providers.sub": "Các nhà cung cấp upstream đang công bố model qua server này.",
    "page.providers.add": "Thêm nhà cung cấp",
    "page.routing.title": "Định tuyến model",
    "page.routing.sub": "Model ảo gọi lần lượt các target ưu tiên và tự chuyển khi lỗi.",
    "page.routing.add": "Tạo model ảo",
    "page.usage.title": "Sử dụng token",
    "page.usage.sub": "Thống kê token và lịch sử fallback của định tuyến thông minh. Dữ liệu thiếu không bị ước lượng.",
    "page.refreshed": "Đã làm mới dữ liệu.",

    "view.switch": "Kiểu hiển thị",
    "view.grid": "Dạng lưới",
    "view.list": "Dạng danh sách",
    "sort.label": "Sắp xếp",
    "sort.nameAsc": "Tên A–Z",
    "sort.nameDesc": "Tên Z–A",
    "sort.statusAsc": "Trạng thái: hoạt động trước",
    "sort.statusDesc": "Trạng thái: không hoạt động trước",

    "app.subtitle": "Quản lý nhà cung cấp upstream",
    "app.notifications": "Thông báo",
    "header.cpamcSession": "Phiên CPAMC",
    "header.disconnect": "Ngắt kết nối",
    "header.refresh": "Làm mới",
    "header.add": "Thêm nhà cung cấp",
    "header.more": "Thao tác khác",
    "header.langSwitch": "Đổi ngôn ngữ",
    "header.themeSwitch": "Đổi giao diện",

    "auth.title": "Nhập management key",
    "auth.help": "Trang này quản lý các provider instance qua Management API của host. Khóa chỉ được giữ trong phiên của tab này.",
    "auth.label": "Khóa quản trị",
    "auth.connect": "Kết nối",
    "auth.importCpamc": "Nhập từ phiên CPAMC",
    "auth.keyRequired": "Cần nhập management key.",
    "auth.importFail": "Không tìm thấy phiên CPAMC đã lưu — đăng nhập CPAMC không chọn “remember me” thì không thể nhập. Hãy dán management key thủ công.",
    "auth.connecting": "Đang kết nối…",
    "auth.connectingCpamc": "Đã phát hiện phiên CPAMC — đang kết nối…",
    "auth.checking": "Đang kiểm tra phiên…",
    "auth.ended": "Phiên CPAMC đã kết thúc — kết nối lại hoặc dán management key.",
    "auth.rejected": "Host từ chối khóa — vui lòng nhập lại.",
    "auth.networkFail": "Không kết nối được tới Management API. Kiểm tra kết nối rồi thử lại.",

    "sum.providers": "Nhà cung cấp",
    "sum.active": "Đang hoạt động",
    "sum.models": "Model đã công bố",
    "sum.keys": "Tài khoản / API keys",

    "rt.stats.vms": "Model ảo",
    "rt.stats.on": "Đang bật",
    "rt.stats.targets": "Tổng target",
    "rt.stats.cooldown": "Đang tạm nghỉ",

    "banner.title": "Cần chú ý",

    "filter.search": "Tìm nhà cung cấp…",
    "filter.all": "Tất cả",
    "filter.active": "Hoạt động",
    "filter.disabled": "Đã tắt",
    "filter.error": "Lỗi",

    "card.lastSync": "Đồng bộ lần cuối {t}",
    "card.modelsLbl": "model",
    "card.keysLbl": "khóa",
    "card.accountLbl": "tài khoản",
    "card.manage": "Quản lý",
    "card.viewModels": "Xem model",
    "card.menu": "Thao tác",
    "card.enable": "Bật",
    "card.disable": "Tắt",
    "card.refreshModels": "Làm mới model",
    "card.delete": "Xóa",

    "status.active": "Hoạt động",
    "status.disabled": "Đã tắt",
    "status.stale": "Dữ liệu cũ",
    "status.error": "Lỗi",
    "status.unknown": "Không rõ",

    "empty.none.title": "Chưa có nhà cung cấp nào",
    "empty.none.sub": "Kết nối một nhà cung cấp upstream để công bố model qua server này.",
    "empty.none.cta": "Thêm nhà cung cấp đầu tiên",
    "empty.search.title": "Không có kết quả",
    "empty.search.sub": "Không có nhà cung cấp nào khớp “{q}”.",
    "empty.search.clear": "Xóa tìm kiếm",
    "filter.clear": "Xóa tìm kiếm",
    "empty.filter.title": "Không có kết quả khớp bộ lọc",
    "empty.filter.sub": "Thử chọn trạng thái khác hoặc xóa bộ lọc hiện tại.",
    "empty.filter.clear": "Xóa bộ lọc",

    "time.justNow": "vừa xong",
    "time.minAgo": "{n} phút trước",
    "time.hourAgo": "{n} giờ trước",
    "time.dayAgo": "{n} ngày trước",

    "adapter.ollamacloud.name": "Ollama Cloud",
    "adapter.ollamacloud.desc": "Model Ollama hosted — ollama.com, xác thực bằng API key.",
    "adapter.openai-compat.name": "OpenAI Compatible",
    "adapter.openai-compat.desc": "Endpoint tương thích OpenAI bất kỳ (base URL + key).",
    "adapter.commandcode.name": "Command Code",
    "adapter.commandcode.desc": "Tài khoản Command Code — đăng nhập qua trình duyệt hoặc API key user_….",
    "adapter.generic.desc": "Adapter nhà cung cấp “{id}”.",

    "add.title": "Thêm nhà cung cấp",
    "add.chooseType": "Chọn loại nhà cung cấp",
    "add.providerId": "ID nhà cung cấp",
    "add.idHint": "Chữ, số, “-” và “_”. Dùng làm tiền tố tên model công khai.",
    "add.baseUrl": "Base URL",
    "add.apiKeys": "Khóa API upstream",
    "add.addKey": "Thêm khóa khác",
    "add.showKey": "Hiện khóa",
    "add.hideKey": "Ẩn khóa",
    "add.removeKey": "Xóa dòng",
    "add.advanced": "Cài đặt nâng cao",
    "add.refreshInterval": "Chu kỳ làm mới",
    "add.includeModels": "Model cho phép (include)",
    "add.includeHint": "Phân tách bằng dấu phẩy. Để trống = công bố mọi model phát hiện được.",
    "add.excludeModels": "Model loại trừ (exclude)",
    "add.customBase": "Base URL tùy chỉnh (ghi đè)",
    "add.private": "Cho phép upstream nội bộ (http / IP private)",
    "add.privateWarn": "Làm giảm bảo vệ SSRF — chỉ bật trong mạng tin cậy. Server vẫn kiểm tra địa chỉ.",
    "add.cancel": "Hủy",
    "add.submit": "Thêm nhà cung cấp",
    "add.ollamaAuto": "Tự động dùng https://ollama.com — có thể ghi đè bên dưới nếu cần.",
    "add.ccAuto": "Tự động dùng https://api.commandcode.ai — có thể ghi đè bên dưới nếu cần.",
    "add.ccKeyLabel": "Khóa API (user_…)",
    "add.ccKeyHint": "Không bắt buộc — để trống và đăng nhập sau.",
    "add.ccKeyPh": "user_…",
    "add.err.id": "ID phải bắt đầu bằng chữ/số, chỉ gồm chữ, số, “-”, “_” (tối đa 64).",
    "add.err.idRequired": "Cần nhập ID nhà cung cấp.",
    "add.err.baseRequired": "Cần nhập Base URL.",
    "add.err.baseUrl": "Base URL phải bắt đầu bằng http:// hoặc https://.",
    "add.err.adapter": "Hãy chọn loại nhà cung cấp.",
    "add.discard": "Hủy các thay đổi?",
    "add.created": "Đã thêm nhà cung cấp “{id}”.",
    "add.notPersisted": "Chỉ lưu cho phiên này — config overlay không ghi được (not persisted).",

    "detail.title": "Chi tiết nhà cung cấp",
    "detail.managedBy": "do UI quản lý",
    "detail.notPersisted": "chưa lưu config",

    "tabs.overview": "Tổng quan",
    "tabs.account": "Tài khoản",
    "tabs.models": "Model",
    "tabs.keys": "Khóa API",
    "tabs.quota": "Hạn mức",
    "tabs.settings": "Cài đặt",

    "ov.groupMain": "Thông tin chính",
    "ov.groupConn": "Kết nối",
    "ov.groupAdv": "Nâng cao",
    "ov.adapter": "Adapter",
    "ov.baseUrl": "Base URL",
    "ov.copyUrl": "Sao chép Base URL",
    "ov.status": "Trạng thái",
    "ov.publishedModels": "Model đã công bố",
    "ov.apiKeys": "Khóa API",
    "ov.lastRefresh": "Làm mới lần cuối",
    "ov.refreshInterval": "Chu kỳ làm mới",
    "ov.discovered": "Model đã phát hiện",
    "ov.managed": "Quản lý bởi UI này",
    "ov.persisted": "Đã ghi vào config",
    "ov.srcLabel": "Nguồn cấu hình",
    "ov.srcUi": "UI overlay (trang này)",
    "ov.srcConfig": "File cấu hình",
    "ov.catalogError": "Lỗi catalog",
    "ov.refreshBtn": "Làm mới model",
    "ov.refreshDisabled": "Bật instance để làm mới model",
    "ov.lastRefreshed": "Làm mới lần cuối {t}",
    "ov.refreshDone": "Đã yêu cầu làm mới — catalog cập nhật nền.",

    "models.search": "Tìm model…",
    "models.empty": "Chưa có model nào được công bố.",
    "models.noMatchTitle": "Không có kết quả",
    "models.noMatch": "Không có model khớp “{q}”.",
    "models.copy": "Sao chép public model ID",
    "models.copied": "Đã chép",
    "models.include": "Chỉ gồm",
    "models.exclude": "Loại trừ",
    "models.count": "{n} model",
    "models.shown": "{shown}/{total}",
    "models.disabled": "Nhà cung cấp đang tắt — model đã bị rút.",

    "keys.add": "Thêm khóa",
    "keys.addPlaceholder": "sk-…",
    "keys.addBtn": "Thêm",
    "keys.remove": "Xóa khóa",
    "keys.added": "Đã thêm khóa.",
    "keys.removed": "Đã xóa khóa.",
    "keys.removeConfirmTitle": "Xóa khóa này?",
    "keys.removeConfirm": "Khóa “{label}” sẽ bị xóa khỏi “{id}”. Không thể hoàn tác.",
    "keys.lastKey": "Khóa cuối cùng — nhà cung cấp cần ít nhất một khóa",
    "keys.alreadyRemoved": "Khóa này đã bị xóa",
    "keys.removeBtn": "Xóa",
    "keys.replaceTitle": "Thay toàn bộ khóa",
    "keys.replaceSub": "Thay thế toàn bộ tập khóa — các khóa hiện có không được dán lại sẽ bị mất. Mỗi dòng một khóa.",
    "keys.replaceUnmanaged": "Instance này thuộc config — thay khóa sẽ tạo override do UI quản lý.",
    "keys.replaceBtn": "Thay khóa",
    "keys.replaceConfirmTitle": "Thay toàn bộ khóa?",
    "keys.replaceConfirm": "Toàn bộ khóa hiện có của “{id}” sẽ bị thay bằng các khóa bạn đã nhập.",
    "keys.replaced": "Đã thay khóa.",
    "keys.empty": "Chưa cấu hình khóa nào.",
    "keys.required": "Nhập ít nhất một khóa.",

    "quota.title": "Hạn mức upstream",
    "quota.snapshot": "Bản ghi gần nhất",
    "quota.refresh": "Làm mới hạn mức",
    "quota.refreshed": "Đã làm mới hạn mức.",
    "quota.retry": "Thử lại",
    "quota.fetchFail": "Không tải được hạn mức",
    "quota.unsupported": "Nhà cung cấp này không hỗ trợ thông tin hạn mức.",
    "quota.error": "Không đọc được hạn mức",
    "quota.noKeys": "Chưa có dữ liệu quota.",
    "quota.sessionRemaining": "Còn lại (session)",
    "quota.weeklyRemaining": "Còn lại (tuần)",
    "quota.balanceUsd": "Số dư (USD)",
    "quota.panelTitle": "Hạn mức sử dụng",
    "quota.stale": "Làm mới thất bại — đang hiển thị snapshot trước đó.",
    "quota.usedPct": "Đã dùng {pct}%",
    "quota.leftPct": "Còn lại {pct}%",
    "quota.winSession": "Phiên",
    "quota.winWeekly": "Tuần",
    "quota.resetIn": "Đặt lại sau {t}",
    "quota.resetSoon": "Sắp đặt lại",
    "quota.durMin": "{n} phút",
    "quota.durHourMin": "{h} giờ {m} phút",
    "quota.durDayHour": "{d} ngày {h} giờ",
    "quota.credits": "Tín dụng",
    "quota.creditsRemain": "Còn {usd}",
    "quota.periodUntil": "Chu kỳ kết thúc {d}",
    "quota.periodFrom": "Chu kỳ từ {d}",
    "quota.periodRange": "Chu kỳ {f} – {u}",
    "quota.creditsUsed": "Đã dùng {usd}",
    "quota.purchased": "Tín dụng đã mua",
    "quota.usageTitle": "Hoạt động 7 ngày gần đây",
    "quota.usageWeeklyTitle": "Model đã dùng trong tuần hạn mức",
    "quota.usageWeeklyApprox": "Mốc bắt đầu được suy ra từ thời điểm reset; khoảng thời gian chỉ gần đúng.",
    "quota.usageWeeklyDerived": "Mốc bắt đầu được suy ra từ thời điểm reset.",
    "quota.usageHistoryNote": "Dữ liệu lịch sử 7 ngày có thể khác thống kê chu kỳ hạn mức.",
    "quota.usageShowAll": "Xem tất cả ({n})",
    "quota.usageTotal": "Tổng request",
    "quota.usageUsd": "Chi phí (USD)",
    "quota.tokensIn": "Token đầu vào",
    "quota.tokensOut": "Token đầu ra",
    "quota.usageFail": "Không tải được dữ liệu sử dụng",
    "quota.reqOne": "{n} yêu cầu",
    "quota.reqMany": "{n} yêu cầu",

    "acc.login": "Đăng nhập Command Code",
    "acc.enterKey": "Nhập API key",
    "acc.notConnected": "Chưa đăng nhập",
    "acc.waiting": "Đang chờ đăng nhập…",
    "acc.waitingSub": "Hoàn tất đăng nhập trên trang Command Code vừa mở.",
    "acc.reopen": "Mở lại trang đăng nhập",
    "acc.connected": "Đã kết nối",
    "acc.expired": "Phiên đăng nhập đã hết hạn — thử lại.",
    "acc.error": "Đăng nhập thất bại",
    "acc.plan": "Gói",
    "acc.identity": "Tài khoản",
    "acc.key": "Key",
    "acc.connectedAt": "Kết nối lúc",
    "acc.check": "Kiểm tra kết nối",
    "acc.disconnect": "Đăng xuất",
    "acc.disconnectTitle": "Đăng xuất Command Code?",
    "acc.disconnectText": "Credential đã lưu của “{id}” sẽ bị xóa. Bạn có thể đăng nhập lại bất cứ lúc nào.",
    "acc.disconnected": "Đã đăng xuất.",
    "acc.disabledNote": "Bật instance để đăng nhập.",
    "acc.planError": "Không đọc được gói",
    "acc.planStale": "lần xác minh trước",
    "acc.planUnverified": "chưa xác minh",
    "acc.planConfig": "Gói cấu hình",
    "acc.planErrTimeout": "Máy chủ Command Code phản hồi quá chậm",
    "acc.planErrNoCred": "Credential không được chấp nhận",
    "acc.planErrRateLimit": "Bị giới hạn tần suất — thử lại sau",
    "acc.planErrNoSub": "Không tìm thấy gói đang hoạt động",
    "acc.planErrUnknownId": "Gói không nhận diện được",
    "acc.checkFailed": "Kiểm tra thất bại — đang hiển thị trạng thái gần nhất.",
    "acc.popupBlocked": "Trình duyệt chặn pop-up — dùng “Mở lại trang đăng nhập” để tiếp tục.",

    "set.baseUrl": "Base URL",
    "set.refreshInterval": "Chu kỳ làm mới",
    "set.include": "Model cho phép (include)",
    "set.exclude": "Model loại trừ (exclude)",
    "set.private": "Cho phép upstream nội bộ",
    "set.privateWarn": "Làm giảm bảo vệ SSRF — chỉ bật trong mạng tin cậy. Server vẫn kiểm tra địa chỉ.",
    "set.save": "Lưu thay đổi",
    "set.saved": "Đã lưu cài đặt.",
    "set.unsaved": "Có thay đổi chưa lưu",
    "set.readonlyId": "ID và adapter là read-only — xóa và thêm lại để thay đổi.",
    "set.id": "ID",
    "set.adapter": "Adapter",
    "set.danger": "Vùng nguy hiểm",
    "set.dangerSub": "Tắt sẽ rút credentials và models của nhà cung cấp. Xóa sẽ gỡ auth files và models của nó.",
    "set.enable": "Bật nhà cung cấp",
    "set.disable": "Tắt nhà cung cấp",
    "set.delete": "Xóa nhà cung cấp",
    "set.discard": "Hủy các thay đổi chưa lưu?",

    "act.enabled": "Đã bật nhà cung cấp “{id}”.",
    "act.disabled": "Đã tắt nhà cung cấp “{id}”.",
    "act.refresh": "Đã yêu cầu làm mới “{id}”.",
    "act.deleted": "Đã xóa nhà cung cấp “{id}”.",
    "act.gone": "Nhà cung cấp này không còn tồn tại.",

    "del.title": "Xóa nhà cung cấp?",
    "del.text": "sẽ bị xóa. Thao tác này gỡ auth files và models của nó.",
    "del.confirm": "Xóa",

    "hubtab.label": "Khu vực hub",
    "hubtab.providers": "Nhà cung cấp",
    "hubtab.routing": "Định tuyến",
    "hubtab.usage": "Sử dụng token",

    "usageTab.refresh": "Làm mới",
    "usageTab.refreshed": "Đã làm mới dữ liệu sử dụng.",
    "usageTab.export": "Xuất CSV",
    "usageTab.export.requests": "Request",
    "usageTab.export.virtual-models": "Model ảo",
    "usageTab.export.models": "Model thực tế",
    "usageTab.exported": "Đã xuất CSV {kind}.",
    "usageTab.exportFail": "Không xuất được CSV sử dụng.",
    "usageTab.exportClamped": "Xuất CSV giới hạn 90 ngày — file gồm 90 ngày gần nhất.",
    "usageTab.fetchFail": "Không tải được dữ liệu sử dụng",
    "usageTab.stale": "Không thể cập nhật thống kê — đang hiển thị dữ liệu trước đó.",
    "usageTab.retry": "Thử lại",
    "usageTab.storageError": "Không thể cập nhật thống kê",
    "usageTab.disabled": "Phân tích sử dụng đang tắt — không thu thập bản ghi mới.",
    "usageTab.bannerDropped": "{n} bản ghi đã bị bỏ vì hàng đợi ghi đầy.",
    "usageTab.bannerWrite": "{n} lỗi ghi khi lưu dữ liệu sử dụng.",
    "usageTab.collecting": "Thu thập từ {t}",
    "usageTab.oldest": "Dữ liệu cũ nhất {t}",
    "usageTab.retention": "Lưu {n} ngày",
    "usageTab.partial": "Một số request không có dữ liệu token. Giá trị thiếu hiển thị “—”, không tính là 0.",
    "usageTab.totalTokens": "Tổng token",
    "usageTab.totalTokensHint": "Input + output chuẩn trên mọi attempt trong khoảng chọn.",
    "usageTab.requests": "Tổng request",
    "usageTab.requestsHint": "Số request logic của client trong khoảng chọn.",
    "usageTab.input": "Token đầu vào",
    "usageTab.inputHint": "Prompt token upstream trả về; token cache là một phần của input.",
    "usageTab.output": "Token đầu ra",
    "usageTab.outputHint": "Completion token upstream trả về; reasoning là một phần của output.",
    "usageTab.cached": "Cached",
    "usageTab.cachedHint": "Prompt token được phục vụ từ cache upstream.",
    "usageTab.reasoning": "Reasoning",
    "usageTab.reasoningHint": "Reasoning token nằm trong output.",
    "usageTab.successRate": "Tỷ lệ thành công",
    "usageTab.successRateHint": "{ok}/{n} attempt thành công.",
    "usageTab.fallback": "Fallback",
    "usageTab.fallbackHint": "Request phải thử hơn một target.",
    "usageTab.missing": "Thiếu usage",
    "usageTab.missingHint": "Attempt không được upstream báo token.",
    "usageTab.coverage": "Độ phủ",
    "usageTab.coverageHint": "{withUsage}/{total} attempt có dữ liệu usage.",
    "usageTab.exact": "{label}: {value}",
    "usageTab.unknown": "Không rõ",
    "usageTab.filter.label": "Bộ lọc sử dụng",
    "usageTab.filter.range": "Khoảng thời gian",
    "usageTab.filter.virtual": "Model ảo",
    "usageTab.filter.target": "Model thực tế",
    "usageTab.filter.provider": "Provider",
    "usageTab.filter.status": "Trạng thái",
    "usageTab.filter.all": "Tất cả",
    "usageTab.filter.customFrom": "Từ ngày",
    "usageTab.filter.customTo": "Đến ngày",
    "usageTab.filter.reset": "Đặt lại bộ lọc",
    "usageTab.range.today": "Hôm nay",
    "usageTab.range.yesterday": "Hôm qua",
    "usageTab.range.7d": "7 ngày qua",
    "usageTab.range.30d": "30 ngày qua",
    "usageTab.range.month": "Tháng này",
    "usageTab.range.all": "Tất cả thời gian còn lưu",
    "usageTab.range.custom": "Tùy chỉnh",
    "usageTab.status.success": "Thành công",
    "usageTab.status.failed": "Thất bại",
    "usageTab.status.exhausted": "Hết target",
    "usageTab.status.interrupted": "Bị ngắt",
    "usageTab.status.canceled": "Đã hủy",
    "usageTab.status.in_progress": "Đang chạy",
    "usageTab.chart.title": "Token theo thời gian",
    "usageTab.chart.sub": "Chồng theo model thực tế. Hiển thị top 8; phần còn lại gộp là Khác.",
    "usageTab.chart.empty": "Chưa có dữ liệu chuỗi thời gian trong khoảng này.",
    "usageTab.chart.other": "Khác",
    "usageTab.chart.metric.total": "Tổng",
    "usageTab.chart.metric.input": "Input",
    "usageTab.chart.metric.output": "Output",
    "usageTab.chart.tip": "{model} · {bucket}: {tokens} token",
    "usageTab.dist.title": "Phân bổ token",
    "usageTab.dist.sub": "Tỷ trọng token tổng của từng model thực tế trong khoảng chọn.",
    "usageTab.dist.empty": "Chưa có dữ liệu phân bổ trong khoảng này.",
    "usageTab.vm.title": "Model ảo",
    "usageTab.vm.sub": "Mở từng model ảo để xem phân rã target, mức suy nghĩ và tỷ trọng.",
    "usageTab.vm.empty": "Chưa có dữ liệu model ảo trong khoảng này.",
    "usageTab.vm.requests": "{n} request",
    "usageTab.vm.tokens": "{v} token",
    "usageTab.vm.target": "Model thực tế",
    "usageTab.vm.reasoning": "Suy nghĩ",
    "usageTab.vm.share": "Tỷ trọng",
    "usageTab.vm.missing": "{n} thiếu usage",
    "usageTab.reasoning.mixed": "Nhiều mức",
    "usageTab.reasoning.default": "Mặc định",
    "usageTab.models.title": "Thống kê model thực tế",
    "usageTab.models.sub": "Theo target model và provider; mở một dòng để xem phân rã model ảo.",
    "usageTab.models.search": "Tìm model…",
    "usageTab.models.empty": "Chưa có dữ liệu model thực tế trong khoảng này.",
    "usageTab.models.model": "Model",
    "usageTab.models.provider": "Provider",
    "usageTab.models.cached": "Cached",
    "usageTab.models.requests": "Request",
    "usageTab.models.missing": "{n} attempt không có usage",
    "usageTab.models.virtuals": "Model ảo",
    "usageTab.models.noVirtuals": "Không có phân rã model ảo.",
    "usageTab.req.title": "Lịch sử request",
    "usageTab.req.sub": "Mới nhất trước. Mở một request để xem từng attempt.",
    "usageTab.req.empty": "Chưa có request nào trong khoảng này.",
    "usageTab.req.time": "Thời gian",
    "usageTab.req.virtual": "Model ảo",
    "usageTab.req.actual": "Model thực tế",
    "usageTab.req.reasoning": "Suy nghĩ",
    "usageTab.req.duration": "Thời gian chạy",
    "usageTab.req.status": "Trạng thái",
    "usageTab.req.attempts": "Attempts",
    "usageTab.req.attempt": "Attempt",
    "usageTab.req.error": "Lỗi",
    "usageTab.req.usageUnknown": "Usage: Không rõ",
    "usageTab.req.mayConsume": "Có thể đã tốn token",
    "usageTab.req.loadMore": "Tải thêm",
    "usageTab.req.loading": "Đang tải…",
    "usageTab.req.partialHint": "Một số attempt không có dữ liệu token.",
    "usageTab.req.noAttempts": "Request này chưa ghi nhận attempt nào.",
    "usageTab.req.skipped": "{n} target bị bỏ qua",
    "usageTab.req.stream": "Stream",
    "usageTab.req.attemptCount": "{n} attempt",
    "usageTab.req.more": "Xem attempts",
    "usageTab.durMs": "{n} ms",
    "usageTab.durSec": "{n} s",
    "usageTab.durMinSec": "{m}m {s}s",
    "usageTab.err.quota": "Quota",
    "usageTab.err.transient": "Lỗi tạm thời",
    "usageTab.err.fatal": "Lỗi nghiêm trọng",
    "usageTab.err.canceled": "Đã hủy",
    "usageTab.err.cooldown_skip": "Bỏ qua do cooldown",
    "usageTab.err.unknown": "Không rõ",
    "usageTab.usage.reported": "Đầy đủ",
    "usageTab.usage.partial": "Một phần",
    "usageTab.usage.missing": "Không rõ",

    "rt.enabled": "Định tuyến thông minh",
    "rt.aliasesOne": "{n} model ảo",
    "rt.aliasesMany": "{n} model ảo",
    "rt.refresh": "Làm mới",
    "rt.add": "Thêm model ảo",
    "rt.fetchFail": "Không tải được định tuyến",
    "rt.retry": "Thử lại",
    "rt.empty.title": "Chưa có model ảo nào",
    "rt.empty.sub": "Model ảo gọi lần lượt các target theo thứ tự và tự chuyển khi lỗi. Client gọi nó bằng <instance>/smart/<alias>.",
    "rt.empty.cta": "Tạo model ảo đầu tiên",
    "rt.copyId": "Sao chép public model ID",
    "rt.edit": "Sửa",
    "rt.enable": "Bật",
    "rt.disable": "Tắt",
    "rt.delete": "Xóa",
    "rt.delTitle": "Xóa model ảo?",
    "rt.delText": "“{alias}” sẽ bị xóa. Client đang dùng public model ID của nó sẽ không resolve được nữa.",
    "rt.delBtn": "Xóa",
    "rt.state.healthy": "Sẵn sàng",
    "rt.state.active": "Hoạt động",
    "rt.state.probing": "Đang chờ phục hồi",
    "rt.state.cooldown": "Tạm nghỉ {t}",
    "rt.state.quota": "Hết quota",
    "rt.state.unknown": "Không rõ",
    "rt.state.failures": "{n} lỗi",
    "rt.state.disabled": "Đã tắt",
    "rt.state.paused": "Tạm dừng",
    "rt.role.primary": "Model chính",
    "rt.role.fallback": "Dự phòng",
    "rt.reason": "Lý do",
    "rt.publicIds": "ID model công khai",
    "rt.noPublicIds": "Chưa có public ID — bật định tuyến thông minh và model ảo này để công bố.",
    "rt.chainEmpty": "Chưa có target. Thêm target để model ảo có thể định tuyến.",
    "rt.aliasToggle": "Bật hoặc tắt model ảo này",
    "rt.modelClear": "Xóa model đã chọn",
    "rt.smartSub": "Tự chọn target theo thứ tự và chuyển dự phòng khi lỗi.",
    "rt.events": "Sự kiện gần đây",
    "rt.evTime": "Thời gian",
    "rt.evAlias": "Alias",
    "rt.evTarget": "Target",
    "rt.evEvent": "Sự kiện",
    "rt.evStatus": "Trạng thái",
    "rt.evReason": "Lý do",
    "rt.evEmpty": "Chưa ghi nhận sự kiện định tuyến nào.",
    "rt.evRecentOnly": "Chỉ hiển thị {n} sự kiện gần nhất.",
    "rt.evRequestId": "Mã request",
    "rt.evDecision": "Quyết định",
    "rt.evSkip": "Lý do bỏ qua",
    "rt.evSkip.context": "ngữ cảnh",
    "rt.evSkip.output": "đầu ra",
    "rt.evSkip.vision": "thiếu vision",
    "rt.evSkip.audio": "thiếu audio",
    "rt.evSkip.tools": "thiếu tools",
    "rt.evSkip.quota": "hạn mức",
    "rt.evSkip.cooldown": "cooldown",
    "rt.evSkip.error": "lỗi",
    "rt.evSkipped": "Đã bỏ qua",
    "rt.evSelected": "Đã chọn",
    "rt.evStatsInput": "Token vào ước tính {v}",
    "rt.evStatsOutput": "Ngân sách đầu ra {v}",
    "rt.evStatsContext": "Giới hạn context {v}",
    "rt.evOk": "Thành công",
    "rt.evWarn": "Cảnh báo",
    "rt.evError": "Lỗi",
    "rt.evUnknown": "Không rõ",
    "rt.evName.success": "Thành công",
    "rt.evName.fallback": "Chuyển dự phòng",
    "rt.evName.cooldown": "Tạm nghỉ",
    "rt.evName.error": "Lỗi",
    "rt.evName.probe_start": "Bắt đầu kiểm tra",
    "rt.evName.probe_fail": "Kiểm tra thất bại",
    "rt.evName.selected": "Đã chọn",
    "rt.evName.ctx_skip": "Bỏ qua do context",
    "rt.evName.ctx_overflow_skip": "Bỏ qua do tràn context",
    "rt.evName.context_overflow": "Tràn context",
    "rt.reasonUnknown": "Lỗi upstream (không có chi tiết)",
    "rt.masterOff": "Định tuyến thông minh đang tắt — model ảo không được phục vụ.",
    "rt.sync.step.saved": "Đã lưu",
    "rt.sync.step.syncing": "Đang đồng bộ",
    "rt.sync.step.published": "Đã công bố",
    "rt.sync.step.ready": "Target sẵn sàng",
    "rt.sync.step.saved.title": "Cấu hình đã ghi vào file overlay.",
    "rt.sync.step.saved.titleDirty": "Cấu hình đã lưu nhưng độ bền trên đĩa chưa được xác nhận.",
    "rt.sync.step.syncing.title": "Routing record trên host đã khớp cấu hình hiện tại.",
    "rt.sync.step.syncing.titleActive": "Routing record đang đồng bộ lên host (worker nền).",
    "rt.sync.step.published.title": "Các alias smart/* đã đăng ký trên host qua routing record.",
    "rt.sync.step.ready.title": "Mọi target đã có metadata — routing và mức reasoning đã được phân giải.",
    "rt.sync.step.ready.titleLoading": "Metadata của provider native vẫn đang nạp — có thể mất vài phút sau khởi động.",
    "rt.sync.banner.conflict": "Routing record bị xung đột",
    "rt.sync.banner.conflictBody": "File “provider-hub.routing.json” đã tồn tại nhưng không được nhận diện là của plugin — plugin không thể công bố alias smart/* và tuyệt đối không ghi đè hay xóa nó. Sao lưu file đó nếu cần, rồi di chuyển nó ra khỏi thư mục auth; lần đồng bộ tiếp theo sẽ tự tạo lại routing record (không cần khởi động lại host).",
    "rt.sync.banner.saveFailed": "Không ghi được routing record",
    "rt.sync.banner.saveFailedBody": "Host không ghi được routing record. Kiểm tra thư mục auth có quyền ghi và thử lại — worker đồng bộ tự thử lại.",
    "rt.sync.banner.authDir": "Chưa biết thư mục credential",
    "rt.sync.banner.authDirBody": "Chưa có credential nào được ghi nên host chưa biết thư mục auth và alias smart/* chưa thể công bố. Kết nối một credential native (thêm instance hoặc đăng nhập) — routing record sẽ tự theo sau ở lần đồng bộ tiếp theo.",
    "rt.sync.banner.secretUnbound": "Khóa ký chưa được lưu bền",
    "rt.sync.banner.secretUnboundBody": "Khóa ký chưa gắn với file lưu bền nên routing record chưa thể ký bền vững. Thường tự hết khi lần ghi credential đầu tiên hoàn tất — chờ lần đồng bộ tiếp theo.",
    "rt.sync.banner.persistUnconfirmed": "Việc lưu cấu hình chưa xác nhận trên đĩa",
    "rt.sync.banner.persistUnconfirmedBody": "File overlay đã đổi tên nhưng độ bền chưa được xác minh — khởi động lại có thể mất thay đổi cuối. Giữ app chạy và kiểm tra dung lượng đĩa; lần lưu thành công tiếp theo sẽ xóa trạng thái này.",
    "rt.sync.banner.overlayCorrupt": "File overlay cần xử lý",
    "rt.sync.banner.overlayCorruptBody": "File overlay bị thiếu, hỏng hoặc không đọc được — thay đổi quản lý có thể không giữ được sau khởi động lại. Lưu một thay đổi nhỏ (ví dụ bật/tắt alias) để ghi lại file, hoặc kiểm tra file trực tiếp.",
    "rt.sync.banner.independentOff": "smart/* vẫn công bố theo từng instance",
    "rt.sync.banner.independentOffBody": "Chế độ công bố độc lập đang tắt: mọi credential đang bật đều công bố alias. Để plugin làm chủ việc công bố qua một routing record duy nhất, đặt “routing.independent: true” trong file config gốc rồi lưu file — host tự nạp lại cấu hình. Không thể bật từ giao diện này.",
    "rt.sync.banner.syncing": "Đang đồng bộ cấu hình routing…",
    "rt.sync.banner.syncingBody": "Worker nền đang áp cấu hình đã commit lên host — việc công bố smart/* hội tụ trong vài giây.",
    "rt.sync.banner.syncError": "Lần đồng bộ cuối thất bại",
    "rt.sync.banner.syncErrorBody": "Lần đồng bộ nền cuối báo lỗi — việc công bố có thể đang cũ. Worker tự thử lại.",
    "rt.sync.banner.notSynced": "Đang chờ lần đồng bộ đầu tiên",
    "rt.sync.banner.notSyncedBody": "Routing record chưa được đồng bộ — worker nền sẽ xử lý trong vài giây.",
    "rt.sync.native.loading": "đang nạp",
    "rt.sync.native.error": "lỗi",
    "rt.sync.native.empty": "thiếu credential",
    "rt.sync.native.unsupported": "không hỗ trợ",
    "rt.sync.metaWait": "Đang nạp metadata native của {providers} — có thể mất vài phút sau khởi động. Mức reasoning và giới hạn context tự hiện khi sẵn sàng.",
    "rt.sync.metaWaitErr": "Metadata native của {providers} chưa sẵn sàng — thường gặp ngay sau khởi động và tự phục hồi trong vài phút. Routing dùng spec dự phòng trong lúc đó. Nếu kéo dài, provider có thể thiếu credential.",
    "rt.sync.chipWait": "Metadata đang nạp — có thể mất vài phút sau khởi động",
    "rt.sync.catalog.loading": "Đang nạp metadata native…",
    "rt.sync.catalog.empty-no-credential": "Metadata native chưa sẵn sàng — có thể thiếu credential, có thể vẫn đang đồng bộ sau khởi động",
    "rt.sync.catalog.error-timeout": "Nạp metadata bị hết thời gian chờ",
    "rt.sync.catalog.error-rpc": "Nạp metadata thất bại",
    "rt.sync.catalog.pending": "Đang chờ nạp metadata native",
    "rt.sync.catalog.unsupported-callback": "Host không cung cấp được metadata native",
    "rt.alias": "Alias",
    "rt.err.aliasExists": "Đã có model ảo dùng alias này.",
    "rt.err.modelField": "Chọn model cho target này.",
    "rt.aliasHint": "Chữ thường, số và “-”. Client gọi nó bằng <instance>/smart/<alias>.",
    "rt.aliasLocked": "Alias không thể đổi sau khi tạo.",
    "rt.displayName": "Tên hiển thị",
    "rt.general": "Chung",
    "rt.advanced": "Nâng cao",
    "rt.ctx.section": "Chính sách context",
    "rt.ctx.policy": "Chính sách context",
    "rt.ctx.legacy": "Legacy — không gate context",
    "rt.ctx.legacyBadge": "Legacy (không gate context)",
    "rt.ctx.safe": "Safe — cửa sổ nhỏ nhất toàn chuỗi",
    "rt.ctx.adaptive": "Adaptive — chọn target đầu tiên vừa context mỗi request",
    "rt.ctx.custom": "Custom — tự đặt window và output",
    "rt.ctx.policyHint": "Legacy giữ hành vi trước đây. Safe giới hạn mọi request theo cửa sổ nhỏ nhất của chuỗi; Adaptive chọn target đầu tiên vừa context; Custom dùng window và output budget do bạn đặt.",
    "rt.ctx.policyTitle": "Chính sách context: {p}",
    "rt.ctx.nameLegacy": "Legacy",
    "rt.ctx.nameSafe": "Safe",
    "rt.ctx.nameAdaptive": "Adaptive",
    "rt.ctx.nameCustom": "Custom",
    "rt.ctx.window": "Context window (token)",
    "rt.ctx.windowHint": "Bắt buộc với Custom. Số nguyên dương.",
    "rt.ctx.outputBudget": "Output budget (token)",
    "rt.ctx.outputHint": "Bắt buộc với Custom. Số nguyên dương và không lớn hơn context window.",
    "rt.ctx.overrideWindow": "Ghi đè context window",
    "rt.ctx.overrideMax": "Ghi đè max output",
    "rt.ctx.overrideWindowPh": "Ghi đè context window (tùy chọn)",
    "rt.ctx.overrideMaxPh": "Ghi đè max output (tùy chọn)",
    "rt.ctx.resolved": "Đã phân giải",
    "rt.ctx.advertised": "{ctx} · {out}",
    "rt.ctx.advertisedTitle": "Context công bố: {ctx} · max output: {out}",
    "rt.ctx.contextUnit": "ngữ cảnh",
    "rt.ctx.outputUnit": "ra",
    "rt.ctx.unknownValue": "—",
    "rt.ctxSrc.verified": "Đã xác minh",
    "rt.ctxSrc.catalog": "Catalog",
    "rt.ctxSrc.spec": "Spec",
    "rt.ctxSrc.manual": "Thủ công",
    "rt.ctxSrc.unknown": "Không rõ",
    "rt.cap.legacy": "Legacy (không gate năng lực)",
    "rt.cap.safe": "Năng lực: Safe",
    "rt.cap.adaptive": "Năng lực: Adaptive",
    "rt.cap.nameLegacy": "Legacy",
    "rt.cap.nameSafe": "Safe",
    "rt.cap.nameAdaptive": "Adaptive",
    "rt.cap.policyTitle": "Chính sách năng lực: {p}",
    "rt.inputMods": "Đầu vào: {list}",
    "rt.err.ctxPositive": "Nhập số nguyên dương.",
    "rt.err.ctxWindowLtBudget": "Context window phải lớn hơn hoặc bằng output budget.",
    "rt.err.ctxOverridePositive": "Nhập số nguyên dương hoặc để trống.",
    "rt.targets": "Chuỗi ưu tiên (thứ tự dự phòng)",
    "rt.enabledForm": "Model ảo đang bật",
    "rt.providerAuto": "Tự động (theo model)",
    "rt.targetsHint": "Request thử target từ trên xuống và tự chuyển dự phòng khi lỗi.",
    "rt.usage": "{id} · {e}/{n} target đang bật",
    "rt.targetModel": "Model chính",
    "rt.targetModelPh": "Chọn model hoặc nhập ID",
    "rt.targetProvider": "Provider (tùy chọn)",
    "rt.reasoning": "Mức suy nghĩ",
    "rt.reasoningDefault": "Mặc định",
    "rt.reasoningModelHint": "Theo model đã chọn. Mức không được hỗ trợ đã đặt lại về Mặc định.",
    "rt.reasoningPickModel": "Chọn model trước.",
    "rt.reason.section": "Chế độ reasoning",
    "rt.reason.mode": "Chế độ reasoning",
    "rt.reason.modeUnset": "Mặc định — giữ hành vi hiện tại",
    "rt.reason.modeAuto": "Auto — mức chung",
    "rt.reason.modeFixed": "Fixed — một mức cố định",
    "rt.reason.modeHint": "Auto chỉ công bố các mức reasoning mà mọi target đang bật đều hỗ trợ; Fixed ghim một mức duy nhất. Mặc định giữ override theo từng target (legacy).",
    "rt.reason.modeUnsetAuto": "Mặc định — hiệu lực Auto",
    "rt.reason.modeUnsetLegacy": "Mặc định — hiệu lực Legacy",
    "rt.reason.fixed": "Mức cố định",
    "rt.reason.fixedHint": "Chỉ chọn được mức chung của mọi target đang bật.",
    "rt.reason.fixedNone": "Chưa có mức chung — kiểm tra các target bên dưới.",
    "rt.reason.fixedDisabled": "Chọn chế độ Fixed để chọn mức.",
    "rt.reason.errInvalid": "Mức này không nằm trong tập chung hiện tại — hãy chọn mức hợp lệ.",
    "rt.reason.legacyWarn": "Đang có override reasoning theo target nhưng sẽ không còn tác dụng ở chế độ này — xóa override hoặc quay về Mặc định (legacy).",
    "rt.reason.clearOverrides": "Xóa override",
    "rt.reason.legacyBadge": "Legacy",
    "rt.reason.perTargetWarn": "override theo target",
    "rt.reason.legacyTitle": "Chế độ legacy: override reasoning theo từng target được áp dụng — mức không dùng chung giữa các target.",
    "rt.reason.previewTitle": "Xem trước reasoning",
    "rt.reason.previewLoading": "Đang tính…",
    "rt.reason.previewUnavailable": "Không xem trước được — server chưa hỗ trợ hoặc request lỗi.",
    "rt.reason.previewNoTargets": "Không có target đang bật — không có gì để giao.",
    "rt.reason.shared": "Mức chung",
    "rt.reason.sharedNone": "Không có mức chung",
    "rt.reason.targets": "Theo từng target",
    "rt.reason.state.ok": "ok",
    "rt.reason.state.missing_data": "thiếu metadata",
    "rt.reason.state.unsupported": "không hỗ trợ",
    "rt.reason.state.empty_intersection": "không có mức chung",
    "rt.reason.state.no_targets": "không có target",
    "rt.reason.missingCount": "thiếu metadata ở {n} target",
    "rt.reason.levelsOf": "Mức: {list}",
    "rt.reason.levelsUnknown": "Chưa rõ mức",
    "rt.reason.levelsMissing": "Thiếu metadata",
    "rt.reason.levelsUnsupported": "Không có mức effort",
    "rt.reason.levelsNotShared": "Không nằm trong tập chung",
    "rt.reason.levelsFixed": "Mức cố định",
    "rt.reason.levelsIn": "Chung",
    "rt.targetEnabled": "Bật",
    "rt.moveUp": "Đưa target lên",
    "rt.moveDown": "Đưa target xuống",
    "rt.removeTarget": "Xóa target",
    "rt.addTarget": "Thêm model dự phòng",
    "rt.createTitle": "Thêm model ảo",
    "rt.editTitle": "Sửa model ảo",
    "rt.createSubmit": "Tạo model ảo",
    "rt.saveSubmit": "Lưu thay đổi",
    "rt.discard": "Hủy các thay đổi?",
    "rt.err.aliasRequired": "Cần nhập alias.",
    "rt.err.alias": "Alias phải bắt đầu bằng chữ thường/số, chỉ gồm chữ thường, số và “-”.",
    "rt.err.targetRequired": "Cần ít nhất một target.",
    "rt.err.modelRequired": "Mọi target đều cần model.",
    "rt.created": "Đã tạo model ảo “{alias}”.",
    "rt.saved": "Đã lưu model ảo “{alias}”.",
    "rt.deleted": "Đã xóa model ảo “{alias}”.",
    "rt.enabledOk": "Đã bật định tuyến thông minh.",
    "rt.disabledOk": "Đã tắt định tuyến thông minh.",
    "rt.aliasEnabled": "Đã bật model ảo “{alias}”.",
    "rt.aliasDisabled": "Đã tắt model ảo “{alias}”.",
    "rt.ocExport": "Sao chép cấu hình OpenCode",
    "rt.oc.title": "Cấu hình OpenCode — {alias}",
    "rt.oc.provider": "Provider ID",
    "rt.oc.providerHint": "Prefix provider của OpenCode cho model ID (mặc định cliproxy).",
    "rt.oc.base": "Base URL (inference /v1)",
    "rt.oc.baseHint": "URL inference của CLIProxyAPI — KHÔNG phải management. /v1 được chuẩn hóa một lần.",
    "rt.oc.env": "Credential env var",
    "rt.oc.envHint": "Đặt {v} trên máy chạy OpenCode; không có key nào được export.",
    "rt.oc.envHintInline": "Không dùng — API key bên dưới được ghi trực tiếp vào config dưới dạng settings.apiKey.",
    "rt.oc.apiKey": "API key (tùy chọn, ghi trực tiếp)",
    "rt.oc.apiKeyHint": "Dán API key inference của CLIProxyAPI để export trực tiếp thành settings.apiKey. Bỏ trống để giữ biến môi trường. Key nằm trong file config — bất kỳ ai đọc được file đều thấy.",
    "rt.oc.mergeHint": "Merge vào {path}",
    "rt.oc.note": "Config explicit này ghi đè discovery của opencode-dynamic-custom-providers-v2; không tự đồng bộ về sau.",
    "rt.oc.tabId": "Model ID",
    "rt.oc.tabModel": "Model config",
    "rt.oc.tabFull": "Full config",
    "rt.oc.copy": "Sao chép",
    "rt.oc.copied": "Đã sao chép {label}",
    "rt.oc.copyFail": "Clipboard không khả dụng — chọn và sao chép thủ công.",
    "rt.oc.fullMissing": "Chưa có full config — nhập Base URL trước.",
    "rt.oc.loading": "Đang tải…",
    "rt.oc.noMeta": "Không quảng bá metadata",
    "rt.oc.tools": "Công cụ",
    "rt.oc.warn.legacy": "Chính sách định tuyến legacy — không quảng bá metadata context; giới hạn bị bỏ qua.",
    "rt.oc.warn.ctx": "Chưa xác định context window — không công bố giới hạn context.",
    "rt.oc.warn.out": "Chưa xác định max output — không công bố ngân sách đầu ra.",
    "rt.oc.warn.caps": "Chưa xác nhận tools trên mọi target — capabilities.tools bị bỏ qua.",
    "rt.oc.warn.unpub": "Model này chưa được công bố — client có thể không resolve được ID.",
    "rt.oc.warn.base": "Base URL đang trống — full config cần URL inference /v1.",

    "toast.dismiss": "Đóng"
  }
};

var LANG = "en";

function cpamcLang() {
  try {
    var raw = localStorage.getItem("cli-proxy-language");
    if (!raw) return null;
    var dec = cpamcDecode(raw) || raw, blob;
    try { blob = JSON.parse(dec); } catch (e) { blob = null; }
    if (typeof blob === "string") return blob;
    if (blob && typeof blob.state === "object" && blob.state) {
      var v = blob.state.language || blob.state.lang;
      if (typeof v === "string") return v;
    }
    if (blob && typeof blob.language === "string") return blob.language;
    if (blob && typeof blob.lang === "string") return blob.lang;
    if (typeof dec === "string" && /^[a-z]{2}([-_][a-zA-Z]{2,4})?$/.test(dec)) return dec;
    return null;
  } catch (e) { return null; }
}
function parentLang() {
  try {
    var l = window.parent && window.parent.document &&
      window.parent.document.documentElement.lang;
    if (typeof l === "string" && l) return l;
  } catch (e) {}
  return null;
}
function normLang(v) {
  return (typeof v === "string" && /^vi/i.test(v)) ? "vi" : "en";
}
function resolveLang() {
  try {
    var ov = sessionStorage.getItem("provider-hub-lang");
    if (ov === "vi" || ov === "en") return ov;
  } catch (e) {}
  var v = cpamcLang();
  if (v) return normLang(v);
  v = parentLang();
  if (v) return normLang(v);
  return normLang(navigator.language || "en");
}
function t(key, vars) {
  var s = (I18N[LANG] && I18N[LANG][key]) || I18N.en[key] || key;
  if (vars) for (var k in vars) s = s.split("{" + k + "}").join(String(vars[k]));
  return s;
}
function applyI18n() {
  document.documentElement.setAttribute("lang", LANG);
  var nodes = document.querySelectorAll("[data-i18n]");
  for (var i = 0; i < nodes.length; i++)
    nodes[i].textContent = t(nodes[i].getAttribute("data-i18n"));
  nodes = document.querySelectorAll("[data-i18n-aria]");
  for (i = 0; i < nodes.length; i++)
    nodes[i].setAttribute("aria-label", t(nodes[i].getAttribute("data-i18n-aria")));
  nodes = document.querySelectorAll("[data-i18n-ph]");
  for (i = 0; i < nodes.length; i++)
    nodes[i].setAttribute("placeholder", t(nodes[i].getAttribute("data-i18n-ph")));
  nodes = document.querySelectorAll("[data-i18n-title]");
  for (i = 0; i < nodes.length; i++)
    nodes[i].setAttribute("title", t(nodes[i].getAttribute("data-i18n-title")));
}

/* ---------- tiny DOM helpers ---------- */

function esc(s) {
  return String(s == null ? "" : s).replace(/[&<>"']/g, function(c) {
    return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
  });
}
function el(tag, cls, txt) {
  var n = document.createElement(tag);
  if (cls) n.className = cls;
  if (txt != null) n.textContent = txt;
  return n;
}
function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }

var ICONS = {
  plus: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><path d="M8 3v10M3 8h10"/></svg>',
  x: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><path d="M4 4l8 8M12 4l-8 8"/></svg>',
  check: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 8.5l3.2 3.2L13 5"/></svg>',
  search: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><circle cx="7" cy="7" r="4.2"/><path d="M10.3 10.3L14 14"/></svg>',
  refresh: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M13.6 8a5.6 5.6 0 1 1-1.6-3.9"/><path d="M13.8 1.6v3h-3"/></svg>',
  sun: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><circle cx="8" cy="8" r="3.1"/><path d="M8 1.4v1.8M8 12.8v1.8M1.4 8h1.8M12.8 8h1.8M3.3 3.3l1.3 1.3M11.4 11.4l1.3 1.3M12.7 3.3l-1.3 1.3M4.6 11.4l-1.3 1.3"/></svg>',
  moon: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M13.6 9.4A5.8 5.8 0 0 1 6.6 2.4a5.8 5.8 0 1 0 7 7z"/></svg>',
  globe: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4"><circle cx="8" cy="8" r="6.2"/><path d="M1.8 8h12.4M8 1.8c1.7 1.7 2.5 3.8 2.5 6.2S9.7 12.5 8 14.2C6.3 12.5 5.5 10.4 5.5 8S6.3 3.5 8 1.8z"/></svg>',
  layers: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"><path d="M8 1.8l6 3.2-6 3.2-6-3.2z"/><path d="M2 8.4l6 3.2 6-3.2"/><path d="M2 11.6l6 3.2 6-3.2"/></svg>',
  key: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><circle cx="5.5" cy="8" r="3.2"/><path d="M8.5 8H15M12.5 8v2.4"/></svg>',
  box: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"><path d="M8 1.6l5.8 2.6v7.6L8 14.4l-5.8-2.6V4.2z"/><path d="M2.2 4.2L8 6.8l5.8-2.6M8 6.8v7.6"/></svg>',
  server: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><rect x="2" y="2.4" width="12" height="4.6" rx="1.2"/><rect x="2" y="9" width="12" height="4.6" rx="1.2"/><path d="M4.8 4.7h.01M4.8 11.3h.01"/></svg>',
  cloud: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M4.4 12.6h7.1a3.1 3.1 0 0 0 .6-6.1 4.2 4.2 0 0 0-8.1-1.3 2.9 2.9 0 0 0 .4 7.4z"/></svg>',
  dots: '<svg viewBox="0 0 16 16" fill="currentColor"><circle cx="3.5" cy="8" r="1.35"/><circle cx="8" cy="8" r="1.35"/><circle cx="12.5" cy="8" r="1.35"/></svg>',
  chevDown: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M4 6l4 4 4-4"/></svg>',
  chevRight: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M6 4l4 4-4 4"/></svg>',
  eye: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M1.6 8s2.4-4.4 6.4-4.4S14.4 8 14.4 8 12 12.4 8 12.4 1.6 8 1.6 8z"/><circle cx="8" cy="8" r="2.2"/></svg>',
  eyeOff: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M3 3l10 10M6.6 4.1A6.8 6.8 0 0 1 8 3.6c4 0 6.4 4.4 6.4 4.4a11.6 11.6 0 0 1-2.1 2.7M9.4 12a6.6 6.6 0 0 1-1.4.4c-4 0-6.4-4.4-6.4-4.4A11.9 11.9 0 0 1 4.2 5M6.9 6.9a2.2 2.2 0 0 0 3.1 3.1"/></svg>',
  warn: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M8 1.8L15 13.6H1z"/><path d="M8 6.2v3.6M8 11.8h.01"/></svg>',
  info: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><circle cx="8" cy="8" r="6.4"/><path d="M8 7.4v4M8 4.6h.01"/></svg>',
  trash: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M2.4 4h11.2M6.4 4V2.6a.8.8 0 0 1 .8-.8h1.6a.8.8 0 0 1 .8.8V4M12.6 4l-.7 8.9a1 1 0 0 1-1 .9H5.1a1 1 0 0 1-1-.9L3.4 4M6.6 7v4M9.4 7v4"/></svg>',
  copy: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><rect x="5.4" y="5.4" width="8" height="8" rx="1.4"/><path d="M10.6 5.4V3.6a1.4 1.4 0 0 0-1.4-1.4H4.4A1.4 1.4 0 0 0 3 3.6v4.8a1.4 1.4 0 0 0 1.4 1.4h1.8"/></svg>',
  code: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M5.4 4.6L2 8l3.4 3.4M10.6 4.6L14 8l-3.4 3.4M9.2 3.2l-2.4 9.6"/></svg>',
  power: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><path d="M8 1.8v5.4"/><path d="M4.5 3.6a5.7 5.7 0 1 0 7 0"/></svg>',
  link: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M6.7 9.3a3 3 0 0 0 4.3.3l2-2a3 3 0 1 0-4.3-4.3l-1.1 1.1"/><path d="M9.3 6.7a3 3 0 0 0-4.3-.3l-2 2a3 3 0 1 0 4.3 4.3l1.1-1.1"/></svg>',
  gauge: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><path d="M2.4 12.6a6.4 6.4 0 1 1 11.2 0"/><path d="M8 8l2.6-2.6"/><circle cx="8" cy="8" r="1" fill="currentColor"/></svg>',
  term: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><rect x="1.8" y="2.4" width="12.4" height="11.2" rx="1.6"/><path d="M4.6 6l2.4 2-2.4 2M8.2 10h3.2"/></svg>',
  user: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><circle cx="8" cy="5.4" r="2.6"/><path d="M3.2 13.4a4.9 4.9 0 0 1 9.6 0"/></svg>',
  route: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><circle cx="4" cy="4" r="1.8"/><circle cx="4" cy="12" r="1.8"/><circle cx="12.4" cy="8" r="1.8"/><path d="M5.5 5.1l4.5 2M5.5 10.9l4.5-2"/></svg>',
  grid: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="2.2" y="2.2" width="4.6" height="4.6" rx="1"/><rect x="9.2" y="2.2" width="4.6" height="4.6" rx="1"/><rect x="2.2" y="9.2" width="4.6" height="4.6" rx="1"/><rect x="9.2" y="9.2" width="4.6" height="4.6" rx="1"/></svg>',
  list: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><path d="M2.4 4h1.2M2.4 8h1.2M2.4 12h1.2M6 4h7.6M6 8h7.6M6 12h7.6"/></svg>',
  chart: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><path d="M2.2 13.4h11.6"/><path d="M4.2 11V8.2M7.1 11V5.4M10 11V3.2M12.9 11V7"/></svg>',
  download: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M8 1.8v8.4M4.6 7l3.4 3.4L11.4 7"/><path d="M2.6 11.2v2a1 1 0 0 0 1 1h8.8a1 1 0 0 0 1-1v-2"/></svg>'
};
function adapterIcon(id) {
  if (id === "ollamacloud") return "cloud";
  if (id === "openai-compat") return "server";
  if (id === "commandcode") return "term";
  return "box";
}

// Issue items from /status are objects {field, message, level?} while
// mint_issues are plain strings — never let "[object Object]" reach the DOM.
function issueText(i) {
  if (typeof i === "string") return i;
  if (i && typeof i === "object") {
    var msg = typeof i.message === "string" ? i.message : "";
    var fld = typeof i.field === "string" ? i.field : "";
    if (msg) return fld ? fld + ": " + msg : msg;
    try { return JSON.stringify(i); } catch (e) { return String(i); }
  }
  return String(i);
}
// Just the message text — for quiet per-instance info notes where the
// "instances.<id>." field prefix is redundant chrome.
function issueMsg(i) {
  if (i && typeof i === "object" && typeof i.message === "string" && i.message)
    return i.message;
  return issueText(i);
}
function issueLevel(i) {
  return (i && typeof i === "object" && i.level === "info") ? "info" : "warn";
}
// "instances.<id>." prefix routes an info issue to one instance card; the
// remainder (after the id) is ignored for display.
function issueInstId(i) {
  if (!i || typeof i !== "object" || typeof i.field !== "string") return null;
  var m = /^instances\.([^.]+)\./.exec(i.field);
  return m ? m[1] : null;
}

/* ---------- host chrome offset (framed inside CPAMC) ---------- */

var chromeTop = 0;
var chromeRO = null, chromeROEl = null;
// The parent CPAMC renders our iframe at y:0 BEHIND its fixed
// header.main-header — measure it and push every top-anchored layer down
// via --chrome-top. Standalone or cross-origin → 0.
function initChromeOffset() {
  var h = 0;
  try {
    if (window.parent && window.parent !== window && window.parent.document) {
      var hd = window.parent.document.querySelector("header.main-header") ||
        window.parent.document.querySelector("header");
      if (hd) {
        // Host chrome can resize (mobile header 74 vs 80, banners): keep the
        // measured offset live without polling.
        if (typeof ResizeObserver === "function") {
          if (!chromeRO) chromeRO = new ResizeObserver(function () { initChromeOffset(); });
          if (chromeROEl !== hd) { chromeRO.disconnect(); chromeRO.observe(hd); chromeROEl = hd; }
        }
        var hr = hd.getBoundingClientRect();
        // The chrome can cover our iframe's top from above the iframe's own
        // origin (CPAMC renders the frame at y:0 behind its fixed header).
        // Measure the covered band in the iframe's viewport, not the header's
        // height — a host that already places the frame below its chrome
        // needs offset 0, and a partial overlap needs only the covered slice.
        var covered = hr && isFinite(hr.bottom) ? hr.bottom : 0;
        var fr = window.frameElement;
        if (fr && fr.getBoundingClientRect) {
          var ir = fr.getBoundingClientRect();
          if (ir && isFinite(ir.top)) covered = hr.bottom - ir.top;
        }
        h = Math.round(covered);
      }
    }
  } catch (e) { h = 0; }
  if (h < 0 || !isFinite(h)) h = 0;
  chromeTop = h;
  document.documentElement.style.setProperty("--chrome-top", h + "px");
  document.documentElement.classList.toggle("framed", h > 0);
}

/* ---------- app state ---------- */

// View/tab preferences persist per-tab like the theme override — writing the
// host's localStorage is off-limits (host-owned namespace, see the
// TestUIAutoConnectDiscipline guard), and storage itself may be unavailable.
function readStore(k) { try { return sessionStorage.getItem(k); } catch (e) { return null; } }
function writeStore(k, v) { try { sessionStorage.setItem(k, v); } catch (e) {} }

var app = {
  status: null,
  adapters: [],
  loading: false,
  filter: "all",   // all | active | disabled | error
  search: "",
  authed: false,
  view: readStore("provider-hub-view") === "list" ? "list" : "grid",
  sort: "name-asc",
  conn: "connecting"   // connected | connecting | offline
};
var detail = {
  open: false,
  id: null,
  inst: null,
  tab: "overview",
  modelsData: null,
  modelsLoaded: false,
  modelsLoading: false,
  settingsDirty: false,
  refreshBusy: false,
  quotaBusy: false,      // forced quota refresh in flight
  quotaTried: false,     // first-open fetch attempted for this instance
  quotaFetchedAt: null,  // Date.now() of the last client-side refresh
  quotaError: null,      // last fetch-level failure (distinct from per-key entry.error)
  keysAddBusy: false,    // add-key submit in flight — guard re-renders
  keysDraft: "",         // in-flight add-key input value, survives re-renders
  conn: null             // commandcode connect session — see account section
};
var statusPollTimer = null;
var menuEl = null, menuAnchor = null, menuSeq = 0;
var layerStack = [];   // {el, kind}
var lastFocus = null;

/* ---------- layer stack (drawer > modal > menu) ---------- */

function pushLayer(el_, kind) {
  layerStack.push({ el: el_, kind: kind });
  el_.classList.add("open");
  el_.setAttribute("aria-hidden", "false");
  syncToastTop();
}
function removeLayer(el_) {
  for (var i = layerStack.length - 1; i >= 0; i--) {
    if (layerStack[i].el === el_) { layerStack.splice(i, 1); break; }
  }
  el_.classList.remove("open");
  el_.setAttribute("aria-hidden", "true");
  syncToastTop();
}
function topLayer() { return layerStack.length ? layerStack[layerStack.length - 1] : null; }

function focusables(container) {
  return Array.prototype.slice.call(container.querySelectorAll(
    'button, [href], input, select, textarea, [tabindex]:not([tabindex="-1"]), summary'
  )).filter(function(n) {
    return !n.disabled && n.getClientRects().length > 0 &&
      !n.closest("[hidden]") && n.getAttribute("aria-hidden") !== "true";
  });
}
function trapKeydown(e) {
  // Floating dropdown sits outside the layer stack; its own keydown
  // handler manages arrows — only intercept Escape here.
  if (menuEl) {
    if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); closeMenu(); }
    return;
  }
  var top = topLayer();
  if (!top) return;
  if (e.key === "Escape") {
    e.preventDefault(); e.stopPropagation();
    closeTop();
    return;
  }
  if (e.key !== "Tab") return;
  var list = focusables(top.el);
  if (!list.length) { e.preventDefault(); return; }
  var first = list[0], last = list[list.length - 1];
  if (e.shiftKey && (document.activeElement === first || !top.el.contains(document.activeElement))) {
    e.preventDefault(); last.focus();
  } else if (!e.shiftKey && document.activeElement === last) {
    e.preventDefault(); first.focus();
  }
}
document.addEventListener("keydown", trapKeydown, true);
document.addEventListener("focusin", function(e) {
  if (menuEl) return; // dropdown floats outside drawers; let it keep focus
  var top = topLayer();
  if (top && !top.el.contains(e.target)) {
    var list = focusables(top.el);
    if (list.length) list[0].focus();
  }
});

/* ---------- toasts ---------- */

// Keep the top-center stack under whatever chrome is visible: the app
// topbar normally, or the open sheet's head (so a toast never covers the
// drawer title). Uses viewport coordinates — no extra chrome offset.
function syncToastTop() {
  var head = document.querySelector(".drawer.open .drawer-head");
  var base = null;
  if (head) base = head.getBoundingClientRect().bottom;
  else {
    var bar = $("topbar");
    if (bar && bar.getClientRects().length) base = bar.getBoundingClientRect().bottom;
  }
  if (base == null) base = chromeTop;
  document.documentElement.style.setProperty(
    "--toast-top", Math.round(base + 12) + "px");
}

function toast(msg, kind) {
  kind = kind || "info";
  syncToastTop();
  var box = $("toasts");
  var t_ = el("div", "toast " + kind);
  t_.setAttribute("role", kind === "err" ? "alert" : "status");
  var ic = el("span", "toast-ic");
  ic.innerHTML = kind === "ok" ? ICONS.check : (kind === "err" ? ICONS.warn : ICONS.info);
  var body = el("div", "toast-msg", msg);
  var x = document.createElement("button");
  x.className = "toast-x"; x.type = "button";
  x.setAttribute("aria-label", t("toast.dismiss"));
  x.innerHTML = ICONS.x;
  x.addEventListener("click", function() { dismiss(); });
  t_.appendChild(ic); t_.appendChild(body); t_.appendChild(x);
  box.appendChild(t_);
  announce(msg);
  var timer = setTimeout(dismiss, 4200);
  function dismiss() {
    clearTimeout(timer);
    if (!t_.parentNode) return;
    t_.classList.add("out");
    setTimeout(function() { if (t_.parentNode) t_.parentNode.removeChild(t_); }, 160);
  }
}
function announce(msg) { $("live").textContent = msg; }

/* ---------- confirm modal ---------- */

function openConfirm(opts) {
  // opts: {title, html (trusted prebuilt nodes), dangerText, onConfirm}
  var panel = $("modalPanel");
  clear(panel);
  var title = el("h3", "modal-title", opts.title);
  title.id = "modalTitle";
  panel.appendChild(title);
  if (opts.nodes) opts.nodes.forEach(function(n) { panel.appendChild(n); });
  else if (opts.text) panel.appendChild(el("p", "modal-text", opts.text));
  var actions = el("div", "modal-actions");
  var cancel = document.createElement("button");
  cancel.className = "btn ghost"; cancel.type = "button";
  cancel.textContent = t("common.cancel");
  var ok = document.createElement("button");
  ok.className = "btn " + (opts.danger ? "primary-danger" : "primary");
  ok.type = "button";
  ok.textContent = opts.dangerText || t("del.confirm");
  actions.appendChild(cancel); actions.appendChild(ok);
  panel.appendChild(actions);
  var m = $("modal");
  var prevFocus = document.activeElement;
  pushLayer(m, "modal");
  function done() {
    removeLayer(m);
    cancel.removeEventListener("click", onCancel);
    ok.removeEventListener("click", onOk);
    if (prevFocus && document.contains(prevFocus)) {
      try { prevFocus.focus(); } catch (e) {}
    }
  }
  function onCancel() { done(); }
  function onOk() { done(); if (opts.onConfirm) opts.onConfirm(); }
  cancel.addEventListener("click", onCancel);
  ok.addEventListener("click", onOk);
  m._cancel = onCancel;
  setTimeout(function() { ok.focus(); }, 30);
}

/* ---------- drawer generic ---------- */

function openDrawer(el_) {
  lastFocus = document.activeElement;
  pushLayer(el_, "drawer");
  var list = focusables(el_);
  setTimeout(function() {
    var f = el_.querySelector("[data-autofocus]") || list[0];
    if (f) f.focus();
  }, 60);
}
function closeDrawer(el_) {
  removeLayer(el_);
  restoreFocus();
}
function restoreFocus() {
  if (lastFocus && document.contains(lastFocus)) {
    try { lastFocus.focus(); } catch (e) {}
  }
  lastFocus = null;
}
function closeTop() {
  var top = topLayer();
  if (!top) return;
  if (top.kind === "menu") { closeMenu(); return; }
  if (top.kind === "modal") { if ($("modal")._cancel) $("modal")._cancel(); return; }
  if (top.kind === "drawer") {
    if (top.el === $("addDrawer")) requestCloseAdd();
    else if (top.el === $("routeDrawer")) requestCloseRoute();
    else if (top.el === $("ocDrawer")) requestCloseOC();
    else if (top.el === $("drawer")) requestCloseDetail();
  }
}

/* ---------- api ---------- */

function api(path, opts) { return apiFetch(API + path, opts); }
// Host-level management API (not the plugin route prefix) — same origin,
// same Bearer mgmt key. Used for /v8/management/routing/model-definitions.
function apiHost(path, opts) { return apiFetch("/v8/management" + path, opts); }
function apiFetch(url, opts) {
  opts = opts || {};
  opts.headers = Object.assign(
    { "Authorization": "Bearer " + mgmtKey(), "Content-Type": "application/json" },
    opts.headers || {});
  return fetch(url, opts).then(function(r) {
    // The host answered — the connection is live regardless of status code.
    setConn("connected");
    return r.text().then(function(txt) {
      var j = null; try { j = JSON.parse(txt); } catch (e) {}
      if (r.status === 401 || r.status === 403) {
        setKey(""); stopAll(); stopStatusPoll();
        detail.open = false; app.status = null;
        closeAllLayers();
        showKey(t("auth.rejected"));
        throw new Error("__auth__");
      }
      if (!r.ok) {
        var msg = (j && j.error && j.error.message) || ("HTTP " + r.status);
        var err = new Error(msg); err.httpStatus = r.status;
        throw err;
      }
      return j;
    });
  }).catch(function(e) {
    // Network failure only: an HTTP error means the host is reachable.
    if (!isAuthErr(e) && !(e && e.httpStatus)) setConn("offline");
    throw e;
  });
}
function isAuthErr(e) { return e && e.message === "__auth__"; }

/* ---------- screens ---------- */

var SCREENS = ["screenBoot", "screenKey", "screenApp"];
function showOnly(id) {
  SCREENS.forEach(function(x) { $(x).classList.add("hidden"); });
  if (id) $(id).classList.remove("hidden");
}
function showConnecting(txt) {
  $("connText").textContent = txt || t("auth.checking");
  showOnly("screenBoot");
  document.body.classList.remove("authed");
  app.authed = false;
}
function showKey(err) {
  showOnly("screenKey");
  document.body.classList.remove("authed");
  app.authed = false;
  var m = $("keyMsg");
  if (err) { m.textContent = err; m.classList.remove("hidden"); }
  else { m.textContent = ""; m.classList.add("hidden"); }
  $("keyInput").value = "";
  setTimeout(function() { try { $("keyInput").focus(); } catch (e) {} }, 50);
}
function showApp() {
  showOnly("screenApp");
  document.body.classList.add("authed");
  app.authed = true;
  var badge = $("cpamcBadge");
  if (keySrc() === "cpamc") badge.classList.remove("hidden");
  else badge.classList.add("hidden");
  // Restore the last-open hub view (persisted across reloads — no secrets).
  // Always run the selector once so tab ARIA state (aria-selected/current,
  // roving tabindex) is initialised even on a first visit.
  var saved = readStore("provider-hub-tab");
  selectHubView(saved === "routing" || saved === "usage" ? saved : "providers");
}
function sessionEnded() {
  closeAllLayers();
  stopStatusPoll();
  detail.open = false;
  app.status = null; app.adapters = [];
  showKey(t("auth.ended"));
}
function closeAllLayers() {
  while (layerStack.length) {
    var top = layerStack[layerStack.length - 1];
    removeLayer(top.el);
  }
  if (menuEl) closeMenu();
  // A layer close ends any in-flight interaction: restart the usage timer
  // so the next tick is a full 30s away (and stop it entirely off-tab).
  stopUsagePoll();
  if (hub && hub.view === "usage" && app && app.authed) startUsagePoll();
}

/* ---------- helpers ---------- */

function relTime(iso) {
  if (!iso) return t("common.never");
  var ts = Date.parse(iso);
  // Go's zero time (0001-01-01T00:00:00Z) means "never fetched" — not 739k days ago.
  if (isNaN(ts) || ts <= 0) return t("common.never");
  var diff = Date.now() - ts;
  if (diff < 0) diff = 0;
  var s = Math.floor(diff / 1000);
  if (s < 60) return t("time.justNow");
  var m = Math.floor(s / 60);
  if (m < 60) return t("time.minAgo", { n: m });
  var h = Math.floor(m / 60);
  if (h < 48) return t("time.hourAgo", { n: h });
  var d = Math.floor(h / 24);
  return t("time.dayAgo", { n: d });
}
function plural(one, many, n) { return t(n === 1 ? one : many, { n: n }); }
function hostOf(url) {
  try { return new URL(url).host; } catch (e) { return url || ""; }
}
function statusOf(inst) {
  if (inst.disabled) return { key: "disabled", cls: "bad", label: t("status.disabled") };
  var cat = inst.catalog || {};
  if (cat.error) return { key: "error", cls: "bad", label: t("status.error") };
  if (cat.stale) return { key: "stale", cls: "stale", label: t("status.stale") };
  if (cat.fetched_at || inst.models) return { key: "active", cls: "ok", label: t("status.active") };
  return { key: "unknown", cls: "", label: t("status.unknown") };
}
function adapterLabel(id) {
  var k = "adapter." + id + ".name";
  return I18N[LANG][k] || I18N.en[k] ? t(k) : id;
}
function instById(id) {
  var list = (app.status && app.status.instances) || [];
  for (var i = 0; i < list.length; i++) if (list[i].id === id) return list[i];
  return null;
}

/* ---------- header ---------- */

function initHeader() {
  $("brandMark").innerHTML = ICONS.layers;
  $("keyMark").innerHTML = ICONS.key;
  $("searchIc").innerHTML = ICONS.search;
  $("searchClearIc").innerHTML = ICONS.x;
  $("drawerIcon").innerHTML = ICONS.box;
  $("addIcon").innerHTML = ICONS.plus;
  $("drawerClose").innerHTML = ICONS.x;
  $("addClose").innerHTML = ICONS.x;
  $("routeClose").innerHTML = ICONS.x;
  $("ocIcon").innerHTML = ICONS.code;
  $("ocClose").innerHTML = ICONS.x;
  $("ocQualCopy").innerHTML = ICONS.copy;
  $("advChev").innerHTML = ICONS.chevRight;
  $("rtAddRowIc").innerHTML = ICONS.plus;
  $("hubIcProviders").innerHTML = ICONS.server;
  $("hubIcRouting").innerHTML = ICONS.route;
  $("hubIcUsage").innerHTML = ICONS.chart;
  $("usageRefreshIc").innerHTML = ICONS.refresh;
  $("usageExportIc").innerHTML = ICONS.download;
  $("btnAddIc").innerHTML = ICONS.plus;
  $("btnRouteIc").innerHTML = ICONS.plus;
  $("btnTheme").innerHTML = themeIsDark() ? ICONS.sun : ICONS.moon;
  $("btnRefresh").innerHTML = ICONS.refresh;
  $("btnMore").innerHTML = ICONS.dots;
  $("btnLang").textContent = LANG === "vi" ? "VI" : "EN";
  $("btnLang").setAttribute("title", t("header.langSwitch"));
  $("btnTheme").setAttribute("title", t("header.themeSwitch"));
  setConn(app.conn);
  renderViewSwitch();
  renderSortSel();
}
function setConn(state) {
  if (state !== "connected" && state !== "connecting") state = "offline";
  app.conn = state;
  var pill = $("connPill"), txt = $("connTxt");
  if (!pill || !txt) return;
  pill.className = "conn-pill " + state;
  txt.textContent = t("conn." + state);
  // The pill itself is aria-live="polite" role="status" — announcing again
  // through #live would read every connection change twice.
}
function themeIsDark() {
  return document.documentElement.getAttribute("data-theme") === "dark";
}
function toggleTheme() {
  var now = themeIsDark() ? "light" : "dark";
  document.documentElement.setAttribute("data-theme", now);
  try { sessionStorage.setItem("provider-hub-theme", now); } catch (e) {}
  $("btnTheme").innerHTML = now === "dark" ? ICONS.sun : ICONS.moon;
}
function cycleLang() {
  LANG = LANG === "vi" ? "en" : "vi";
  try { sessionStorage.setItem("provider-hub-lang", LANG); } catch (e) {}
  applyI18n();
  $("btnLang").textContent = LANG === "vi" ? "VI" : "EN";
  initHeader();
  if (app.authed) { renderSummary(); renderBanner(); renderChips(); renderGrid(); renderRouting(); }
  if (detail.open && detail.inst) renderDetail();
  renderAddStrings();
  if (ocDrawerOpen()) ocRefreshTexts();
}
function doDisconnect() {
  setKey(""); stopAll(); stopStatusPoll();
  closeAllLayers(); detail.open = false;
  app.status = null; app.adapters = [];
  setConn("offline");
  showKey("");
}

/* ---------- load ---------- */

function load() {
  app.loading = true;
  renderSummary(); renderGrid();
  return api("/status").then(function(st) {
    app.status = st;
    app.adapters = st.adapters || [];
    app.loading = false;
    showApp();
    renderAll();
    syncDetailAfterLoad();
  }).catch(function(e) {
    app.loading = false;
    if (isAuthErr(e)) throw e;
    // keep existing data visible, show a toast — also reflect error inline
    if (!app.status) {
      showKey(t("auth.networkFail"));
      throw e;
    }
    toast(e.message || t("auth.networkFail"), "err");
    renderAll();
    throw e;
  });
}

function renderAll() {
  renderBanner();
  renderSummary();
  renderChips();
  renderGrid();
  renderRouting();
}

function syncDetailAfterLoad() {
  if (!detail.open || !detail.id) return;
  var inst = instById(detail.id);
  if (!inst) {
    closeDrawer($("drawer"));
    detail.open = false;
    stopStatusPoll();
    toast(t("act.gone"), "info");
    return;
  }
  detail.inst = inst;
  renderDetailHeader();
  // Avoid clobbering in-progress edits: don't rebuild the active panel
  // while the user is typing in it, settings are dirty, or an add-key
  // submit is in flight (its input must survive the re-render).
  var p = $(panelId(detail.tab));
  var busy = (detail.tab === "settings" && detail.settingsDirty) ||
    (detail.tab === "keys" && detail.keysAddBusy) ||
    (detail.tab === "account" && detail.conn && detail.conn.keyBusy) ||
    (p && p.contains(document.activeElement) &&
     document.activeElement !== document.body);
  if (!busy) renderDetailTab();
}

/* ---------- summary ---------- */

// Shared stat-strip renderer — providers and routing both render 4 tiles.
function renderStatCards(boxId, defs, loading) {
  var box = $(boxId); if (!box) return;
  box.setAttribute("aria-busy", loading ? "true" : "false");
  clear(box);
  defs.forEach(function(d) {
    var card = el("div", "stat" + (loading ? " loading" : ""));
    var ic = el("span", "stat-ic"); ic.innerHTML = ICONS[d.ic];
    var mid = el("div");
    mid.appendChild(el("div", "stat-label", d.label));
    var v = el("div", "stat-value");
    if (loading) v.innerHTML = '<span class="skel s-val">&nbsp;</span>';
    else v.textContent = typeof d.val === "number" ? fmtNum(d.val) : d.val;
    mid.appendChild(v);
    if (d.title) {
      card.title = d.title;
      card.setAttribute("aria-label", d.label + " — " + d.title);
    }
    card.appendChild(ic); card.appendChild(mid);
    box.appendChild(card);
  });
}

function renderSummary() {
  var defs = [
    { label: t("sum.providers"), ic: "layers", val: "—" },
    { label: t("sum.active"), ic: "power", val: "—" },
    { label: t("sum.models"), ic: "box", val: "—" },
    { label: t("sum.keys"), ic: "key", val: "—" }
  ];
  if (app.status) {
    var list = app.status.instances || [];
    var active = 0, models = 0, creds = 0;
    list.forEach(function(i) {
      if (!i.disabled) active++;
      models += (i.models || []).length;
      creds += credentialCount(i);
    });
    defs[0].val = list.length;
    defs[1].val = active;
    defs[2].val = models;
    defs[3].val = creds;
  }
  renderStatCards("summary", defs, app.loading && !app.status);
}

// Routing stats live on the routing panel — never next to provider stats.
function renderRouteSummary() {
  var box = $("rtSummary"); if (!box) return;
  var rt = hub.routing || {};
  var aliases = routingAliases(rt);
  var on = 0, targets = 0, cool = 0;
  aliases.forEach(function(vm) {
    if (vm.enabled !== false) on++;
    (Array.isArray(vm.targets) ? vm.targets : []).forEach(function(tgt, i) {
      targets++;
      var st = liveTargetState(tgt, i, vm, rt);
      var until = st && st.cooldown_until ? Date.parse(st.cooldown_until) : NaN;
      if (!isNaN(until) && until > Date.now()) cool++;
    });
  });
  renderStatCards("rtSummary", [
    { label: t("rt.stats.vms"), ic: "route", val: aliases.length },
    { label: t("rt.stats.on"), ic: "power", val: on },
    { label: t("rt.stats.targets"), ic: "layers", val: targets },
    { label: t("rt.stats.cooldown"), ic: "gauge", val: cool }
  ], !hub.routingLoaded);
}

/* ---------- banner ---------- */

// Split /status issues: level:"info" items describe expected behavior and
// must NOT shout in the attention banner — they surface as quiet per-instance
// notes (see renderOverview) or, when not tied to an instance, one subdued
// line under the banner. Missing/unknown level = warn (pre-change behavior).
function splitIssues(st) {
  var out = { warn: [], infos: [], byInst: {} };
  ((st && st.issues) || []).forEach(function(i) {
    if (issueLevel(i) === "info") {
      var id = issueInstId(i);
      if (id) (out.byInst[id] = out.byInst[id] || []).push(i);
      else out.infos.push(i);
    } else out.warn.push(i);
  });
  return out;
}
function infoNotesFor(id) {
  var st = app.status; if (!st) return [];
  return splitIssues(st).byInst[id] || [];
}

function renderBanner() {
  var slot = $("bannerSlot"); clear(slot);
  var st = app.status; if (!st) return;
  var items = [];
  if (st.config_error) items.push(String(st.config_error));
  var split = splitIssues(st);
  split.warn.forEach(function(i) { items.push(issueText(i)); });
  (st.mint_issues || []).forEach(function(i) { items.push(issueText(i)); });
  if (items.length) {
    var b = el("div", "banner"); b.setAttribute("role", "status");
    var ic = el("span"); ic.innerHTML = ICONS.warn;
    var body = el("div");
    body.appendChild(el("strong", null, t("banner.title") + " — "));
    body.appendChild(document.createTextNode(items.join("; ")));
    b.appendChild(ic); b.appendChild(body);
    slot.appendChild(b);
  }
  // Info items without an instance target still deserve a whisper.
  split.infos.forEach(function(i) {
    var note = el("div", "banner-note");
    var ic2 = el("span"); ic2.innerHTML = ICONS.info;
    note.appendChild(ic2);
    note.appendChild(document.createTextNode(issueMsg(i)));
    slot.appendChild(note);
  });
}

// Merge a fresh instance view (POST .../quota, POST .../refresh, PUT, etc.)
// into app.status + detail.inst. Accepts either the bare instance object or
// a {instances:[...]} payload; returns true when a view was applied.
function mergeInstanceView(view) {
  if (!view || typeof view !== "object") return false;
  var inst = null;
  if (view.id) inst = view;
  else if (view.instance && view.instance.id) inst = view.instance;
  else if (view.instances) {
    for (var i = 0; i < view.instances.length; i++) {
      if (view.instances[i].id === detail.id) { inst = view.instances[i]; break; }
    }
  }
  if (!inst || !inst.id) return false;
  var list = (app.status && app.status.instances) || [];
  for (var i = 0; i < list.length; i++) {
    if (list[i].id === inst.id) { list[i] = inst; break; }
  }
  if (detail.open && detail.id === inst.id) {
    detail.inst = inst;
    renderDetailHeader();
  }
  return true;
}

/* ---------- chips / search ---------- */

function hasInstanceError(inst) {
  return !!(inst && inst.catalog && inst.catalog.error);
}

function renderChips() {
  var box = $("statusChips"); if (!box) return;
  var tk = captureFocusToken(box);
  clear(box);
  var pairs = [["all", "filter.all"], ["active", "filter.active"],
    ["disabled", "filter.disabled"]];
  var anyErr = ((app.status && app.status.instances) || []).some(hasInstanceError);
  if (anyErr) pairs.push(["error", "filter.error"]);
  if (app.filter === "error" && !anyErr) app.filter = "all";
  pairs.forEach(function(pair) {
    var b = document.createElement("button");
    b.className = "chip" + (pair[0] === "error" ? " is-error" : "");
    b.type = "button";
    b.textContent = t(pair[1]);
    b.setAttribute("data-fid", "chip-" + pair[0]);
    b.setAttribute("aria-pressed", app.filter === pair[0] ? "true" : "false");
    b.addEventListener("click", function() {
      app.filter = pair[0]; renderChips(); renderGrid();
    });
    box.appendChild(b);
  });
  restoreFocusToken(box, tk);
}

var searchDebounce = null;
// Status sort order: healthy first, then stale, error, disabled, unknown.
function statusRank(inst) {
  if (hasInstanceError(inst)) return 2;
  if (inst.disabled) return 3;
  var cat = inst.catalog || {};
  if (cat.stale) return 1;
  if (cat.fetched_at || inst.models) return 0;
  return 4;
}
function sortInstances(list) {
  var out = list.slice();
  function byName(a, b) {
    return String(a.id).localeCompare(String(b.id), undefined, { sensitivity: "base" });
  }
  if (app.sort === "name-desc") out.sort(function(a, b) { return byName(b, a); });
  else if (app.sort === "status-asc")
    out.sort(function(a, b) { return statusRank(a) - statusRank(b) || byName(a, b); });
  else if (app.sort === "status-desc")
    out.sort(function(a, b) { return statusRank(b) - statusRank(a) || byName(a, b); });
  else out.sort(byName);
  return out;
}
function filteredInstances() {
  var list = (app.status && app.status.instances) || [];
  var q = app.search.trim().toLowerCase();
  var out = list.filter(function(i) {
    if (app.filter === "active" && i.disabled) return false;
    if (app.filter === "disabled" && !i.disabled) return false;
    if (app.filter === "error" && !hasInstanceError(i)) return false;
    if (!q) return true;
    var hay = [i.id, i.adapter, adapterLabel(i.adapter), i.base_url, hostOf(i.base_url)]
      .join(" ").toLowerCase();
    return hay.indexOf(q) !== -1;
  });
  return sortInstances(out);
}
function resetFilters() {
  app.filter = "all";
  app.search = "";
  var si = $("searchInput"); if (si) si.value = "";
  renderChips(); renderGrid();
}

/* ---------- provider grid ---------- */

function skeletonCards(n) {
  var frag = document.createDocumentFragment();
  for (var i = 0; i < n; i++) {
    var c = el("div", "pcard");
    c.innerHTML =
      '<div class="pcard-top">' +
        '<span class="skel" style="width:38px;height:38px;border-radius:10px"></span>' +
        '<div class="pcard-names"><span class="skel" style="width:120px;height:14px;display:block"></span>' +
        '<span class="skel" style="width:80px;height:11px;display:block;margin-top:6px"></span></div>' +
      '</div>' +
      '<span class="skel" style="width:60%;height:12px;display:block"></span>' +
      '<span class="skel" style="width:40%;height:12px;display:block"></span>';
    frag.appendChild(c);
  }
  return frag;
}

function skeletonRows(n) {
  var frag = document.createDocumentFragment();
  for (var i = 0; i < n; i++) {
    var row = el("div", "lrow");
    row.innerHTML =
      '<span class="skel s-logo"></span>' +
      '<div class="lrow-main"><span class="skel s-name"></span>' +
      '<span class="skel s-sub"></span></div>' +
      '<span class="skel s-l40"></span><span class="skel s-l40"></span>';
    frag.appendChild(row);
  }
  return frag;
}

/* ---------- view switch (grid | list) + sort ---------- */

function renderViewSwitch() {
  var box = $("viewSwitch"); if (!box) return; clear(box);
  [["grid", "view.grid"], ["list", "view.list"]].forEach(function(pair) {
    var b = document.createElement("button");
    b.className = "vs-btn"; b.type = "button";
    b.setAttribute("data-view", pair[0]);
    b.setAttribute("aria-pressed", app.view === pair[0] ? "true" : "false");
    b.setAttribute("aria-label", t(pair[1]));
    b.setAttribute("title", t(pair[1]));
    b.innerHTML = ICONS[pair[0]];
    box.appendChild(b);
  });
}
function selectView(v) {
  app.view = v === "list" ? "list" : "grid";
  writeStore("provider-hub-view", app.view);
  renderViewSwitch();
  renderGrid();
}
function renderSortSel() {
  var sel = $("sortSel"); if (!sel) return; clear(sel);
  [["name-asc", "sort.nameAsc"], ["name-desc", "sort.nameDesc"],
   ["status-asc", "sort.statusAsc"], ["status-desc", "sort.statusDesc"]]
    .forEach(function(pair) {
      var o = document.createElement("option");
      o.value = pair[0]; o.textContent = t(pair[1]);
      sel.appendChild(o);
    });
  sel.value = app.sort;
}

/* ---------- provider grid / list ---------- */

function renderGrid() {
  var grid = $("grid"), list = $("list");
  if (!grid || !list) return;
  var listMode = app.view === "list";
  grid.classList.toggle("hidden", listMode);
  list.classList.toggle("hidden", !listMode);
  var tools = $("listTools");
  if (tools) tools.classList.toggle("hidden", !listMode);
  var x = $("searchClear");
  if (x) x.classList.toggle("hidden", !app.search.trim());
  var host = listMode ? list : grid;
  host.setAttribute("aria-busy",
    app.loading && !app.status ? "true" : "false");

  // Rebuilding the whole grid every status poll would drop focus/hover —
  // skip when the rendered state is unchanged (fields the cards read).
  var insts = ((app.status && app.status.instances) || []).map(function(i) {
    var cat = i.catalog || {};
    return [i.id, i.disabled, i.managed, i.adapter, i.base_url,
      (i.models || []).length, (i.keys || []).length, acctCount(i),
      cat.error, cat.stale, cat.fetched_at,
      i.account && i.account.connected];
  });
  var sig = viewSig({ lang: LANG, filter: app.filter, q: app.search,
    view: app.view, sort: app.sort, skel: app.loading && !app.status,
    // relative "last sync" labels advance by the minute, not by the poll
    min: Math.floor(Date.now() / 60000), insts: insts });
  if (sig === app.gridSig && host.childNodes.length) return;
  app.gridSig = sig;
  var tk = captureFocusToken(host);
  if (menuEl && host.contains(menuAnchor)) {
    closeMenu(); tk = captureFocusToken(host);
  }
  clear(grid); clear(list);

  if (app.loading && !app.status) {
    host.appendChild(listMode ? skeletonRows(6) : skeletonCards(6));
    restoreFocusToken(host, tk);
    return;
  }
  var total = insts.length;
  var items = filteredInstances();
  if (!total) {
    host.appendChild(emptyState("layers", t("empty.none.title"), t("empty.none.sub"),
      t("empty.none.cta"), function() { openAdd(); }));
    restoreFocusToken(host, tk);
    return;
  }
  if (!items.length) {
    if (app.search.trim()) {
      host.appendChild(emptyState("search", t("empty.search.title"),
        t("empty.search.sub", { q: app.search.trim() }),
        t("empty.search.clear"), resetFilters));
    } else {
      host.appendChild(emptyState("search", t("empty.filter.title"),
        t("empty.filter.sub"), t("empty.filter.clear"), resetFilters));
    }
    restoreFocusToken(host, tk);
    return;
  }
  items.forEach(function(inst) {
    host.appendChild(listMode ? listRow(inst) : providerCard(inst));
  });
  restoreFocusToken(host, tk);
}

function emptyState(icn, title, sub, ctaLabel, onCta) {
  var box = el("div", "empty");
  box.style.gridColumn = "1 / -1";
  var ic = el("span", "empty-ic"); ic.innerHTML = ICONS[icn];
  box.appendChild(ic);
  box.appendChild(el("div", "empty-title", title));
  box.appendChild(el("div", "empty-sub", sub));
  if (ctaLabel) {
    var b = document.createElement("button");
    b.className = "btn primary"; b.type = "button";
    b.textContent = ctaLabel;
    b.addEventListener("click", onCta);
    box.appendChild(b);
  }
  return box;
}

// Status pill — dot + text inside a tinted badge; also used on list rows.
function statusPill(st) {
  var p = el("span", "status-pill " + st.cls);
  p.appendChild(el("span", "dot"));
  p.appendChild(document.createTextNode(st.label));
  return p;
}

function menuBtnFor(inst) {
  var menuBtn = document.createElement("button");
  menuBtn.className = "card-btn menu-btn"; menuBtn.type = "button";
  menuBtn.innerHTML = ICONS.dots;
  menuBtn.setAttribute("aria-label", t("card.menu"));
  menuBtn.setAttribute("aria-haspopup", "menu");
  menuBtn.setAttribute("aria-expanded", "false");
  menuBtn.addEventListener("click", function(e) {
    e.stopPropagation();
    openMenu(menuBtn, inst);
  });
  return menuBtn;
}

// Account-capable adapters (commandcode): inst.account is an object carrying
// {connected, ...}. Credential metrics count API keys AND connected accounts —
// a connected account is one credential; "0 keys" must not hide it.
function acctOf(inst) {
  return (inst && inst.adapter === "commandcode" && inst.account &&
    typeof inst.account === "object") ? inst.account : null;
}
function acctCount(inst) {
  var a = acctOf(inst);
  return a && a.connected ? 1 : 0;
}
function credentialCount(inst) {
  return (inst.keys || []).length + acctCount(inst);
}

function pmMetric(icn, n, lblKey) {
  var m = el("span", "pm");
  var ic = el("span", "pm-ic"); ic.innerHTML = ICONS[icn];
  m.appendChild(ic);
  m.appendChild(el("span", "pm-num", String(n)));
  m.appendChild(el("span", "pm-lbl", t(lblKey)));
  return m;
}

function providerCard(inst) {
  var card = el("div", "pcard");
  card.setAttribute("role", "listitem");
  card.setAttribute("data-inst", inst.id);

  var top = el("div", "pcard-top");
  var logo = el("span", "glogo"); logo.innerHTML = ICONS[adapterIcon(inst.adapter)];
  var names = el("div", "pcard-names");
  names.appendChild(el("div", "pcard-name", adapterLabel(inst.adapter)));
  names.appendChild(el("div", "pcard-id", inst.id));
  var right = el("div", "pcard-right");
  right.appendChild(statusPill(statusOf(inst)));
  top.appendChild(logo); top.appendChild(names); top.appendChild(right);

  var url = el("div", "pcard-url");
  var uic = el("span"); uic.innerHTML = ICONS.link;
  url.appendChild(uic);
  var host = el("span", null, hostOf(inst.base_url) || "—");
  host.title = inst.base_url || "";
  url.appendChild(host);

  var metrics = el("div", "pcard-metrics");
  metrics.appendChild(pmMetric("box", (inst.models || []).length, "card.modelsLbl"));
  if (acctOf(inst))
    metrics.appendChild(pmMetric("user", acctCount(inst), "card.accountLbl"));
  if (!acctOf(inst) || (inst.keys || []).length)
    metrics.appendChild(pmMetric("key", (inst.keys || []).length, "card.keysLbl"));

  var cat = inst.catalog || {};
  var sync = el("div", "pcard-sync", t("card.lastSync", { t: relTime(cat.fetched_at) }));

  card.appendChild(top);
  card.appendChild(url);
  card.appendChild(metrics);
  card.appendChild(sync);
  if (cat.error) {
    var err = el("div", "pcard-error");
    var eic = el("span"); eic.innerHTML = ICONS.warn;
    err.appendChild(eic);
    err.appendChild(el("span", null, String(cat.error)));
    card.appendChild(err);
  }

  var foot = el("div", "pcard-foot");
  var view = document.createElement("button");
  view.className = "card-btn"; view.type = "button";
  view.textContent = t("card.viewModels");
  view.addEventListener("click", function() { openDetail(inst.id, "models"); });
  var manage = document.createElement("button");
  manage.className = "card-btn primary-act"; manage.type = "button";
  manage.textContent = t("card.manage");
  manage.addEventListener("click", function() { openDetail(inst.id, "overview"); });
  foot.appendChild(view); foot.appendChild(manage); foot.appendChild(menuBtnFor(inst));
  card.appendChild(foot);
  return card;
}

// Compact row for the list layout — same actions as the card.
function listRow(inst) {
  var row = el("div", "lrow");
  row.setAttribute("role", "listitem");
  row.setAttribute("data-inst", inst.id);

  var logo = el("span", "glogo"); logo.innerHTML = ICONS[adapterIcon(inst.adapter)];
  var main = el("div", "lrow-main");
  var head = el("div", "lrow-head");
  head.appendChild(el("div", "lrow-name", adapterLabel(inst.adapter)));
  head.appendChild(statusPill(statusOf(inst)));
  main.appendChild(head);
  // Split the identity line into non-breaking tokens so a narrow row
  // wraps at the "·" separator (host / instance), never inside a token.
  var sub = el("div", "lrow-sub");
  sub.appendChild(el("span", "lrow-tok", hostOf(inst.base_url) || "—"));
  sub.appendChild(document.createTextNode(" · "));
  sub.appendChild(el("span", "lrow-tok", inst.id));
  sub.title = inst.base_url || "";
  main.appendChild(sub);
  row.appendChild(logo);
  row.appendChild(main);

  var cat = inst.catalog || {};
  var meta = el("div", "lrow-meta");
  var parts = [plural("common.modelsOne", "common.modelsMany", (inst.models || []).length)];
  if (acctOf(inst))
    parts.push(plural("common.accountOne", "common.accountMany", acctCount(inst)));
  if (!acctOf(inst) || (inst.keys || []).length)
    parts.push(plural("common.keysOne", "common.keysMany", (inst.keys || []).length));
  meta.appendChild(el("span", null, parts.join(" · ")));
  meta.appendChild(el("span", "lrow-sync",
    t("card.lastSync", { t: relTime(cat.fetched_at) })));

  var side = el("div", "lrow-side");
  side.appendChild(meta);
  if (cat.error) {
    side.appendChild(el("span", "badge bad",
      String(cat.error).length > 60 ? String(cat.error).slice(0, 57) + "…" : String(cat.error)));
  }

  var acts = el("div", "lrow-actions");
  var view = document.createElement("button");
  view.className = "card-btn"; view.type = "button";
  view.textContent = t("card.viewModels");
  view.addEventListener("click", function() { openDetail(inst.id, "models"); });
  var manage = document.createElement("button");
  manage.className = "card-btn primary-act"; manage.type = "button";
  manage.textContent = t("card.manage");
  manage.addEventListener("click", function() { openDetail(inst.id, "overview"); });
  acts.appendChild(view); acts.appendChild(manage); acts.appendChild(menuBtnFor(inst));
  side.appendChild(acts);
  row.appendChild(side);
  return row;
}

/* ---------- dropdown menu ---------- */

// Position a floating menu near its anchor (viewport-flipping).
// Focus without scrolling — plain focus() scrolls the element into view,
// and the capture scroll listener reads that as "the page moved" and
// closes the menu instantly (flaky: depended on the anchor's viewport
// position). Menus are always opened fully clamped inside the viewport,
// so no scroll is ever needed for the focus itself.
function focusNoScroll(node) {
  if (!node || !node.focus) return;
  try { node.focus({ preventScroll: true }); }
  catch (e) { try { node.focus(); } catch (e2) {} }
}
function positionMenu(m, anchor) {
  document.body.appendChild(m);
  var r = anchor.getBoundingClientRect();
  var mw = Math.min(220, m.offsetWidth || 200);
  var mh = m.offsetHeight || 150;
  var x = Math.min(r.right - mw, window.innerWidth - mw - 8);
  if (x < 8) x = 8;
  var y = r.bottom + 6;
  if (y + mh > window.innerHeight - 8) y = Math.max(8, r.top - mh - 6);
  // never slide under the host chrome when framed
  if (y < chromeTop + 6) y = chromeTop + 6;
  // Final clamp: on short viewports neither below nor above the anchor
  // may fit — the flip above can still overflow the bottom edge and push
  // menu items outside the clickable area. Cap the bottom, then re-apply
  // the top bound (a menu taller than the viewport is out of scope here).
  var maxY = window.innerHeight - mh - 8;
  if (y > maxY) y = Math.max(chromeTop + 6, maxY);
  m.style.left = x + "px"; m.style.top = y + "px";
}
function showMenu(m, anchor) {
  positionMenu(m, anchor);
  m.id = "hub-menu-" + (++menuSeq);
  pushLayer(m, "menu");
  menuEl = m; menuAnchor = anchor;
  anchor.setAttribute("aria-expanded", "true");
  anchor.setAttribute("aria-controls", m.id);
  focusNoScroll(m.querySelector(".menu-item"));
}
function menuItem(icon, label, danger, cb) {
  var b = document.createElement("button");
  b.className = "menu-item" + (danger ? " danger" : "");
  b.type = "button"; b.setAttribute("role", "menuitem");
  var ic = el("span"); ic.innerHTML = ICONS[icon];
  b.appendChild(ic); b.appendChild(document.createTextNode(label));
  b.addEventListener("click", function() { closeMenu(); cb(); });
  return b;
}

function openMenu(anchor, inst) {
  if (menuEl && menuAnchor === anchor) { closeMenu(); return; }
  closeMenu();
  var m = el("div", "menu");
  m.setAttribute("role", "menu");
  var items = [];
  if (inst.disabled) items.push({ icon: "power", label: t("card.enable"), act: "enable" });
  else items.push({ icon: "power", label: t("card.disable"), act: "disable" });
  // Disabled instance can't refresh — the API answers 409, so don't offer it.
  if (!inst.disabled) items.push({ icon: "refresh", label: t("card.refreshModels"), act: "refresh" });
  items.push({ sep: true });
  items.push({ icon: "trash", label: t("card.delete"), act: "delete", danger: true });
  items.forEach(function(it) {
    if (it.sep) { m.appendChild(el("div", "menu-sep")); return; }
    m.appendChild(menuItem(it.icon, it.label, it.danger, function() {
      runAction(inst, it.act);
    }));
  });
  showMenu(m, anchor);
}
function openTopMenu(anchor) {
  if (menuEl && menuAnchor === anchor) { closeMenu(); return; }
  closeMenu();
  var m = el("div", "menu");
  m.setAttribute("role", "menu");
  m.appendChild(menuItem("power", t("header.disconnect"), true, doDisconnect));
  showMenu(m, anchor);
}
function closeMenu(opts) {
  var refocus = !opts || opts.refocus !== false;
  var fromRender = !!(opts && opts.fromRender);
  var routingMenu = !!(menuAnchor && menuAnchor.closest &&
    menuAnchor.closest("#rtBody"));
  if (menuEl) {
    if (menuEl.parentNode) menuEl.parentNode.removeChild(menuEl);
    removeLayer(menuEl);
  }
  if (menuAnchor) {
    menuAnchor.setAttribute("aria-expanded", "false");
    menuAnchor.removeAttribute("aria-controls");
    // Refocus restores keyboard continuity — but NEVER scroll (the close
    // often happens BECAUSE of a scroll/outside interaction, and scrolling
    // back would fight the user) and skip it entirely when the close was
    // triggered by pointer interaction outside the menu: the pointer's
    // click target should receive focus, not the anchor.
    if (refocus) focusNoScroll(menuAnchor);
  }
  menuEl = null; menuAnchor = null;
  // Routing-poll completions defer their re-render while a routing menu is
  // open (rebuilding #rtBody would otherwise close the menu right after
  // the click — the flaky-menu vector). Apply the deferred render when the
  // menu closes; the sig check makes it a no-op when nothing changed.
  // Skipped when this close IS the rebuild, which would recurse.
  if (!fromRender && routingMenu && hub.view === "routing") renderRouting();
}
document.addEventListener("pointerdown", function(e) {
  // Clicking the anchor is handled by its own click (toggle), not as "outside".
  if (menuEl && !menuEl.contains(e.target) &&
      !(menuAnchor && menuAnchor.contains(e.target))) closeMenu({ refocus: false });
});
// fixed-position menu would detach from its anchor — close instead of drift
window.addEventListener("scroll", function() { if (menuEl) closeMenu({ refocus: false }); }, true);
window.addEventListener("resize", function() { if (menuEl) closeMenu({ refocus: false }); });
document.addEventListener("keydown", function(e) {
  if (!menuEl) return;
  var items = menuEl.querySelectorAll(".menu-item");
  var idx = -1;
  for (var i = 0; i < items.length; i++) if (items[i] === document.activeElement) idx = i;
  if (e.key === "ArrowDown") { e.preventDefault(); items[(idx + 1) % items.length].focus(); }
  else if (e.key === "ArrowUp") { e.preventDefault(); items[(idx - 1 + items.length) % items.length].focus(); }
  else if (e.key === "Escape") { e.preventDefault(); closeMenu(); }
  else if (e.key === "Tab") { closeMenu(); }
});

/* ---------- instance actions ---------- */

function runAction(inst, act, opts) {
  var id = inst.id;
  if (act === "delete") {
    var nodes = [];
    var p = el("p", "modal-text");
    var strong = el("span", "mname", "“" + id + "”");
    p.appendChild(strong);
    p.appendChild(document.createTextNode(" " + t("del.text")));
    nodes.push(p);
    openConfirm({ title: t("del.title"), nodes: nodes, danger: true,
      dangerText: t("del.confirm"), onConfirm: function() {
        api("/instances?id=" + encodeURIComponent(id), { method: "DELETE" })
          .then(function() {
            if (detail.open && detail.id === id) {
              closeDrawer($("drawer")); detail.open = false; stopStatusPoll();
            }
            toast(t("act.deleted", { id: id }), "ok");
            return load().catch(function(){});
          })
          .catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); });
      }});
    return;
  }
  var path;
  if (act === "enable") path = "/instances/enable?id=" + encodeURIComponent(id);
  else if (act === "disable") path = "/instances/disable?id=" + encodeURIComponent(id);
  else if (act === "refresh") path = "/instances/refresh?id=" + encodeURIComponent(id);
  else return;
  api(path, { method: "POST", body: "{}" }).then(function() {
    var key = act === "enable" ? "act.enabled" : act === "disable" ? "act.disabled" : "act.refresh";
    toast(t(key, { id: id }), "ok");
    return load().catch(function(){});
  }).catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); });
}

/* ======================================================================
   Add provider drawer
   ====================================================================== */

var addState = { adapter: null, dirty: false, submitting: false, idEdited: false, ac: null };

function renderAddStrings() {
  if (!$("addDrawer").classList.contains("open")) return;
  renderAdapterCards();
  applyAdapterMode();
}

function openAdd() {
  addState = { adapter: app.adapters[0] || null, dirty: false, submitting: false,
    idEdited: false, ac: new AbortController() };
  var drawer = $("addDrawer");
  clearAddForm();
  renderAdapterCards();
  applyAdapterMode();
  $("addSubmit").disabled = false;
  $("addSubmit").textContent = t("add.submit");
  hideAddAlert();
  openDrawer(drawer);
  setTimeout(function() { try { $("fId").focus(); } catch (e) {} }, 80);
}

function clearAddForm() {
  $("fId").value = "";
  $("fBase").value = "";
  $("fRefresh").value = "";
  $("fInclude").value = "";
  $("fExclude").value = "";
  $("fCustomBase").value = "";
  $("fPrivate").checked = false;
  ["fIdErr", "fBaseErr", "fCustomBaseErr"].forEach(function(i) { $(i).classList.add("hidden"); $(i).textContent = ""; });
  ["fId", "fBase", "fCustomBase"].forEach(function(i) { $(i).removeAttribute("aria-invalid"); $(i).removeAttribute("aria-describedby"); });
  var rows = $("keyRows"); clear(rows);
  addKeyRow("");
  $("advDetails").removeAttribute("open");
}

function renderAdapterCards() {
  var box = $("adCards"); clear(box);
  var list = app.adapters.length ? app.adapters : ["ollamacloud", "openai-compat"];
  list.forEach(function(a) {
    var b = document.createElement("button");
    b.className = "sel-card"; b.type = "button";
    b.setAttribute("aria-pressed", addState.adapter === a ? "true" : "false");
    var ic = el("span", "sel-ic"); ic.innerHTML = ICONS[adapterIcon(a)];
    var mid = el("div");
    mid.appendChild(el("div", "sel-name", adapterLabel(a)));
    var descKey = "adapter." + a + ".desc";
    var desc = (I18N[LANG][descKey] || I18N.en[descKey]) ? t(descKey) : t("adapter.generic.desc", { id: a });
    mid.appendChild(el("div", "sel-desc", desc));
    b.appendChild(ic); b.appendChild(mid);
    var chk = el("span", "sel-check"); chk.setAttribute("aria-hidden", "true");
    chk.innerHTML = ICONS.check;
    b.appendChild(chk);
    b.addEventListener("click", function() {
      if (addState.adapter === a) return;
      addState.adapter = a; addState.dirty = true;
      renderAdapterCards(); applyAdapterMode();
    });
    box.appendChild(b);
  });
  // "+ Add another key" label
  var kr = $("addKeyRow"); clear(kr);
  var ki = el("span"); ki.innerHTML = ICONS.plus;
  kr.appendChild(ki);
  kr.appendChild(document.createTextNode(" " + t("add.addKey")));
}

function applyAdapterMode() {
  var a = addState.adapter;
  var ollama = (a === "ollamacloud");
  var cc = (a === "commandcode");
  var hasDefault = ollama || cc;
  $("fHintAuto").classList.toggle("hidden", !hasDefault);
  if (ollama) $("fHintAuto").textContent = t("add.ollamaAuto");
  else if (cc) $("fHintAuto").textContent = t("add.ccAuto");
  $("fBaseWrap").classList.toggle("hidden", hasDefault);
  $("fCustomBaseWrap").classList.toggle("hidden", !hasDefault);
  // commandcode keys are optional (connect flow supplies the credential) —
  // relabel the shared key block instead of hiding it.
  $("keysLbl").textContent = cc ? t("add.ccKeyLabel") : t("add.apiKeys");
  $("fKeyOpt").classList.toggle("hidden", !cc);
  if (cc) $("fKeyOpt").textContent = t("add.ccKeyHint");
  var rows = $("keyRows").querySelectorAll("input");
  for (var i = 0; i < rows.length; i++) {
    rows[i].placeholder = cc ? t("add.ccKeyPh") : t("keys.addPlaceholder");
    rows[i].setAttribute("aria-label", cc ? t("add.ccKeyLabel") : t("add.apiKeys"));
  }
  if (!addState.idEdited) $("fId").value =
    ollama ? "ollama-cloud" : cc ? "commandcode"
    : (a || "").replace(/[^a-zA-Z0-9_-]+/g, "-");
}

function addKeyRow(val) {
  var row = el("div", "krow");
  var inp = document.createElement("input");
  inp.className = "input mono-input"; inp.type = "password";
  inp.autocomplete = "off"; inp.spellcheck = false;
  inp.placeholder = addState.adapter === "commandcode"
    ? t("add.ccKeyPh") : t("keys.addPlaceholder");
  inp.name = "key";
  inp.setAttribute("aria-label",
    addState.adapter === "commandcode" ? t("add.ccKeyLabel") : t("add.apiKeys"));
  if (val) inp.value = val;
  var eye = document.createElement("button");
  eye.className = "btn icon"; eye.type = "button";
  eye.innerHTML = ICONS.eye;
  eye.setAttribute("aria-label", t("add.showKey"));
  var visible = false;
  eye.addEventListener("click", function() {
    visible = !visible;
    inp.type = visible ? "text" : "password";
    eye.innerHTML = visible ? ICONS.eyeOff : ICONS.eye;
    eye.setAttribute("aria-label", visible ? t("add.hideKey") : t("add.showKey"));
  });
  var del = document.createElement("button");
  del.className = "btn icon"; del.type = "button";
  del.innerHTML = ICONS.x;
  del.setAttribute("aria-label", t("add.removeKey"));
  del.addEventListener("click", function() {
    var rows = $("keyRows");
    if (rows.children.length > 1) row.parentNode.removeChild(row);
    else inp.value = "";
    addState.dirty = true;
  });
  inp.addEventListener("input", function() { addState.dirty = true; });
  row.appendChild(inp); row.appendChild(eye); row.appendChild(del);
  $("keyRows").appendChild(row);
}

function hideAddAlert() { var a = $("addAlert"); a.classList.add("hidden"); a.textContent = ""; }
function showAddAlert(msg) {
  var a = $("addAlert"); a.textContent = msg; a.classList.remove("hidden");
}

function fieldErr(input, errEl, msg) {
  if (msg) {
    errEl.textContent = msg; errEl.classList.remove("hidden");
    input.setAttribute("aria-invalid", "true");
    input.setAttribute("aria-describedby", errEl.id);
    return true;
  }
  errEl.classList.add("hidden"); errEl.textContent = "";
  input.removeAttribute("aria-invalid"); input.removeAttribute("aria-describedby");
  return false;
}

function collectKeys() {
  var out = [];
  var rows = $("keyRows").querySelectorAll("input");
  for (var i = 0; i < rows.length; i++) {
    var v = rows[i].value.trim();
    if (v) out.push(v);
  }
  return out;
}

function submitAdd() {
  if (addState.submitting) return;
  hideAddAlert();
  var bad = null;
  var id = $("fId").value.trim();
  var ok = true;
  ok = !fieldErr($("fId"), $("fIdErr"),
    !id ? t("add.err.idRequired") :
    !/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/.test(id) ? t("add.err.id") : null) && ok;
  var ollama = (addState.adapter === "ollamacloud");
  var cc = (addState.adapter === "commandcode");
  var base;
  if (ollama || cc) {
    // Both adapters carry a baked-in default endpoint; custom base is optional.
    base = ($("fCustomBase").value.trim() ||
      (ollama ? "https://ollama.com" : ""));
    ok = !fieldErr($("fCustomBase"), $("fCustomBaseErr"),
      base && !/^https?:\/\//i.test(base) ? t("add.err.baseUrl") : null) && ok;
  } else {
    base = $("fBase").value.trim();
    ok = !fieldErr($("fBase"), $("fBaseErr"),
      !base ? t("add.err.baseRequired") :
      !/^https?:\/\//i.test(base) ? t("add.err.baseUrl") : null) && ok;
  }
  if (!addState.adapter) { showAddAlert(t("add.err.adapter")); ok = false; }
  if (!ok) {
    var firstBad = $("addDrawer").querySelector('[aria-invalid="true"]');
    if (firstBad) firstBad.focus();
    return;
  }
  var spec = {
    id: id,
    adapter: addState.adapter,
    base_url: base,
    keys: collectKeys(),
    models: csv($("fInclude").value),
    exclude: csv($("fExclude").value),
    refresh_interval: $("fRefresh").value.trim(),
    allow_private_upstream: $("fPrivate").checked
  };
  addState.submitting = true;
  var btn = $("addSubmit");
  btn.disabled = true;
  btn.innerHTML = '<span class="spinner"></span> ' + esc(t("common.loading"));
  api("/instances", { method: "POST", body: JSON.stringify(spec),
    signal: addState.ac ? addState.ac.signal : undefined }).then(function(view) {
    var notPersisted = view && view.persisted === false;
    clearAddForm();
    addState.submitting = false; addState.dirty = false;
    btn.disabled = false; btn.textContent = t("add.submit");
    removeLayer($("addDrawer")); restoreFocus();
    toast(t("add.created", { id: spec.id }), "ok");
    if (notPersisted) toast(t("add.notPersisted"), "info");
    return load().then(function() {
      if (cc) openDetail(spec.id, "account"); // land on the sign-in card
      else scrollToCard(spec.id);
    }).catch(function(){});
  }).catch(function(e) {
    addState.submitting = false;
    btn.disabled = false; btn.textContent = t("add.submit");
    if (e && e.name === "AbortError") return;
    if (isAuthErr(e)) return;
    showAddAlert(e.message || String(e));
  });
}
function csv(s) {
  return String(s || "").split(",").map(function(x) { return x.trim(); }).filter(Boolean);
}
function scrollToCard(id) {
  var n = document.querySelector('[data-inst="' + cssEsc(id) + '"]');
  if (n) {
    try { n.scrollIntoView({ block: "nearest", behavior: "smooth" }); } catch (e) {}
    n.classList.add("flash");
    setTimeout(function() { n.classList.remove("flash"); }, 1800);
  }
}
function cssEsc(s) {
  if (window.CSS && CSS.escape) return CSS.escape(s);
  return String(s).replace(/["\\\]]/g, "\\$&");
}

function requestCloseAdd() {
  var btn = $("addSubmit");
  if (addState.submitting) {
    // Aborting an in-flight submit — close without a discard prompt.
    if (addState.ac) addState.ac.abort();
    addState.submitting = false;
    btn.disabled = false; btn.textContent = t("add.submit");
    removeLayer($("addDrawer")); restoreFocus();
    return;
  }
  if (addState.dirty) {
    openConfirm({
      title: t("add.discard"),
      danger: true, dangerText: t("common.discard"),
      onConfirm: function() {
        btn.disabled = false; btn.textContent = t("add.submit");
        removeLayer($("addDrawer")); restoreFocus();
      }
    });
    return;
  }
  btn.disabled = false; btn.textContent = t("add.submit");
  removeLayer($("addDrawer")); restoreFocus();
}

/* ======================================================================
   Detail drawer
   ====================================================================== */

var TABS = ["overview", "models", "keys", "quota", "settings"];
var TABS_ALL = TABS.concat(["account"]);   // every panel, incl. adapter-specific
// The account tab exists only for adapters with an account-connect flow
// (currently commandcode). Order puts it next to overview.
function tabsFor(inst) {
  if (inst && inst.adapter === "commandcode")
    return ["overview", "account", "models", "keys", "quota", "settings"];
  return TABS;
}
function connState() {
  if (!detail.conn) {
    detail.conn = { instId: null, phase: "idle", expiresAt: null,
      authorizeUrl: null, deadline: 0, error: null,
      cancelledFor: null, keyBusy: false, keyDraft: "", keyOpen: false,
      checkBusy: false };
  }
  return detail.conn;
}
var connPollTimer = null;

function openDetail(id, tab) {
  var inst = instById(id);
  if (!inst) { toast(t("act.gone"), "info"); return; }
  var alreadyOpen = $("drawer").classList.contains("open");
  ccStopPoll();            // a pending tick from a previous instance must not leak
  detail.conn = null;
  detail.open = true;
  detail.id = id;
  detail.inst = inst;
  detail.tab = tabsFor(inst).indexOf(tab) >= 0 ? tab : "overview";
  detail.modelsData = null; detail.modelsLoaded = false; detail.modelsLoading = false;
  detail.settingsDirty = false; detail.refreshBusy = false;
  detail.quotaBusy = false; detail.quotaTried = false; detail.quotaFetchedAt = null;
  detail.quotaError = null;
  detail.keysAddBusy = false; detail.keysDraft = "";
  modelQuery = "";
  renderDetailHeader();
  renderTabs();
  // selectTab (not a bare renderDetailTab) guarantees exactly one panel is
  // visible and carries the right aria-labelledby — stale panels from a
  // previous open must not leak through.
  selectTab(detail.tab);
  if (!alreadyOpen) openDrawer($("drawer"));
  startStatusPoll();
}
function requestCloseDetail() {
  if (detail.settingsDirty) {
    openConfirm({
      title: t("set.discard"),
      danger: true, dangerText: t("common.discard"),
      onConfirm: function() {
        detail.open = false;
        stopStatusPoll();
        removeLayer($("drawer")); restoreFocus();
      }
    });
    return;
  }
  detail.open = false;
  stopStatusPoll();
  removeLayer($("drawer")); restoreFocus();
}

function renderDetailHeader() {
  var inst = detail.inst; if (!inst) return;
  $("drawerIcon").innerHTML = ICONS[adapterIcon(inst.adapter)];
  $("drawerTitle").textContent = adapterLabel(inst.adapter);
  var sub = $("drawerSub"); clear(sub);
  var chip = el("span", "chip-id", inst.id);
  sub.appendChild(chip);
  var st = statusOf(inst);
  var badge = el("span", "status-badge");
  badge.appendChild(el("span", "dot " + st.cls));
  badge.appendChild(document.createTextNode(st.label));
  sub.appendChild(badge);
  if (inst.managed) sub.appendChild(el("span", "chip-id", t("detail.managedBy")));
  if (inst.persisted === false) sub.appendChild(el("span", "chip-id", t("detail.notPersisted")));
}

function renderTabs() {
  var list = $("tablist"); clear(list);
  var tabs = tabsFor(detail.inst);
  tabs.forEach(function(name, idx) {
    var b = document.createElement("button");
    b.className = "tab"; b.type = "button"; b.id = "tab-" + name;
    b.setAttribute("role", "tab");
    b.setAttribute("aria-selected", detail.tab === name ? "true" : "false");
    b.setAttribute("aria-controls", panelId(name));
    b.tabIndex = detail.tab === name ? 0 : -1;
    b.textContent = t("tabs." + name);
    b.addEventListener("click", function() { selectTab(name); });
    b.addEventListener("keydown", function(e) {
      var dir = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
      if (!dir) {
        if (e.key === "Home") { e.preventDefault(); selectTab(tabs[0], true); }
        else if (e.key === "End") { e.preventDefault(); selectTab(tabs[tabs.length - 1], true); }
        return;
      }
      e.preventDefault();
      var next = (idx + dir + tabs.length) % tabs.length;
      selectTab(tabs[next], true);
    });
    list.appendChild(b);
  });
}
function panelId(name) {
  return "panel" + name.charAt(0).toUpperCase() + name.slice(1);
}
function selectTab(name, focusTab) {
  if (tabsFor(detail.inst).indexOf(name) < 0) name = "overview";
  var leaving = detail.tab;
  detail.tab = name;
  var tabs = $("tablist").children;
  for (var i = 0; i < tabs.length; i++) {
    var sel = tabs[i].id === "tab-" + name;
    tabs[i].setAttribute("aria-selected", sel ? "true" : "false");
    tabs[i].tabIndex = sel ? 0 : -1;
    if (sel && focusTab) tabs[i].focus();
  }
  TABS_ALL.forEach(function(n) {
    var p = $(panelId(n));
    p.classList.toggle("hidden", n !== name);
    p.setAttribute("aria-labelledby", "tab-" + n);
  });
  // Leaving the account tab drops the connect-status poll — an open poll on a
  // hidden panel is wasted traffic; re-entering resumes it if still waiting.
  if (leaving === "account" && name !== "account") ccStopPoll();
  // Each tab starts at the top of the single scroll container.
  var body = $("drawerBody");
  if (body) body.scrollTop = 0;
  // Kick lazy loads BEFORE the first paint so the quota tab shows the
  // skeleton on first open instead of flashing the unsupported state.
  if (name === "models") ensureModels();
  if (name === "quota") ensureQuota();
  renderDetailTab();
}

function renderDetailTab() {
  var inst = detail.inst; if (!inst) return;
  var p = $(panelId(detail.tab));
  if (detail.tab === "overview") renderOverview(inst, p);
  else if (detail.tab === "account") renderAccount(inst, p);
  else if (detail.tab === "models") renderModels(inst, p);
  else if (detail.tab === "keys") renderKeys(inst, p);
  else if (detail.tab === "quota") renderQuota(inst, p);
  else if (detail.tab === "settings") renderSettings(inst, p);
}
function renderDetail() {
  renderDetailHeader();
  renderTabs();
  renderDetailTab();
}

/* ---- overview ---- */

function defRows(rows) {
  var defs = el("div", "defs");
  rows.forEach(function(r) {
    var row = el("div", "def-row");
    row.appendChild(el("span", "dt", r.label));
    var dd = el("span", "dd" + (r.mono ? " mono" : ""));
    if (r.kind === "status") {
      var st = statusOf(r.inst);
      var sb = el("span", "status-badge");
      sb.appendChild(el("span", "dot " + st.cls));
      sb.appendChild(document.createTextNode(st.label));
      dd.appendChild(sb);
    } else if (r.kind === "copyable") {
      var wrap = el("span", "dd-copy");
      wrap.appendChild(el("span", null, r.value));
      var cp = document.createElement("button");
      cp.className = "cp"; cp.type = "button";
      cp.innerHTML = ICONS.copy;
      cp.setAttribute("aria-label", t("ov.copyUrl"));
      cp.setAttribute("title", t("ov.copyUrl"));
      cp.addEventListener("click", function() {
        copyText(r.value, function() {
          cp.innerHTML = ICONS.check; cp.classList.add("copied");
          announce(t("models.copied"));
          setTimeout(function() { cp.innerHTML = ICONS.copy; cp.classList.remove("copied"); }, 1500);
        });
      });
      wrap.appendChild(cp);
      dd.appendChild(wrap);
    } else dd.textContent = r.value;
    if (r.suffix) {
      dd.appendChild(document.createTextNode(" "));
      dd.appendChild(el("span", "muted", r.suffix));
    }
    row.appendChild(dd);
    defs.appendChild(row);
  });
  return defs;
}

// ccPlanRow builds the account "Plan" def-row for the overview and the
// account tab: the verified live plan shows plainly (title-cased SKU
// label), a stale fallback gets a muted "(previously verified)" hint, and
// a config-pinned plan that was never verified reads as "Configured plan:
// <pin> (not verified)" instead of implying a live read.
function ccPlanRow(inst, acct) {
  var cfg = inst.plan ? String(inst.plan) : "";
  if (cfg && acct.plan_status !== "verified") {
    return { label: t("acc.planConfig"), value: cfg.charAt(0).toUpperCase() + cfg.slice(1),
      suffix: "(" + t("acc.planUnverified") + ")" };
  }
  var p = acct.plan ? String(acct.plan) : "";
  return { label: t("acc.plan"),
    value: p ? p.charAt(0).toUpperCase() + p.slice(1) : "—",
    suffix: acct.plan_stale ? "(" + t("acc.planStale") + ")" : null };
}

// ccPlanErrText maps a plan_error code to a friendly message; the raw
// code stays in a muted detail line below, never as the primary text.
function ccPlanErrText(code) {
  switch (code) {
    case "billing_timeout": return t("acc.planErrTimeout");
    case "billing_unauthorized":
    case "billing_forbidden":
    case "credential_invalid": return t("acc.planErrNoCred");
    case "billing_rate_limited": return t("acc.planErrRateLimit");
    case "subscription_missing":
    case "subscription_inactive": return t("acc.planErrNoSub");
    case "unknown_plan_id": return t("acc.planErrUnknownId");
    default: return t("acc.planError");
  }
}

function renderOverview(inst, p) {
  clear(p);
  var cat = inst.catalog || {};

  // --- Group 1: main info (status, counts, last sync + inline refresh) ---
  var g1 = el("section", "ovgroup");
  g1.appendChild(el("h3", "sec-label", t("ov.groupMain")));
  g1.appendChild(defRows([
    { label: t("ov.status"), kind: "status", inst: inst },
    { label: t("ov.publishedModels"), value: String((inst.models || []).length) },
    { label: t("ov.apiKeys"), value: String((inst.keys || []).length) },
    { label: t("ov.lastRefresh"), value: relTime(cat.fetched_at) }
  ]));
  var actions = el("div", "line-actions");
  var rb = document.createElement("button");
  rb.className = "btn ghost sm"; rb.type = "button";
  rb.innerHTML = (detail.refreshBusy ? '<span class="spinner"></span> ' : '') + esc(t("ov.refreshBtn"));
  rb.disabled = detail.refreshBusy || !!inst.disabled;
  if (inst.disabled) rb.title = t("ov.refreshDisabled");
  rb.addEventListener("click", function() { doRefreshModels(inst); });
  var lr = el("span", "hint", t("ov.lastRefreshed", { t: relTime(cat.fetched_at) }));
  lr.style.alignSelf = "center";
  actions.appendChild(rb); actions.appendChild(lr);
  g1.appendChild(actions);
  p.appendChild(g1);

  // --- Group 2: connection ---
  var g2 = el("section", "ovgroup");
  g2.appendChild(el("h3", "sec-label", t("ov.groupConn")));
  g2.appendChild(defRows([
    { label: t("ov.adapter"), value: adapterLabel(inst.adapter) },
    { label: t("ov.baseUrl"), value: inst.base_url || "—", mono: true, kind: inst.base_url ? "copyable" : undefined },
    { label: t("ov.refreshInterval"), value: cat.refresh_interval || "—" },
    { label: t("ov.discovered"), value: cat.discovered_count != null ? String(cat.discovered_count) : "—" }
  ]));
  p.appendChild(g2);

  // --- Account status card (commandcode only; account block is optional) ---
  if (inst.adapter === "commandcode") {
    var gAcc = el("section", "ovgroup");
    gAcc.appendChild(el("h3", "sec-label", t("tabs.account")));
    var acct = (inst.account && typeof inst.account === "object") ? inst.account : {};
    var conn = connState();
    var accRows = [{ label: t("ov.status"), value: acct.connected ? t("acc.connected")
      : (conn.phase === "waiting" || acct.connect_state === "waiting") ? t("acc.waiting")
      : t("acc.notConnected") }];
    if (acct.connected) {
      accRows.push(ccPlanRow(inst, acct));
      if (acct.identity) accRows.push({ label: t("acc.identity"), value: String(acct.identity) });
      if (acct.key_masked) accRows.push({ label: t("acc.key"), value: String(acct.key_masked), mono: true });
    }
    gAcc.appendChild(defRows(accRows));
    var accAct = el("div", "line-actions");
    var accBtn = document.createElement("button");
    accBtn.className = "btn ghost sm"; accBtn.type = "button";
    var accWaiting = conn.phase === "waiting" || acct.connect_state === "waiting";
    accBtn.textContent = (!acct.connected && !accWaiting) ? t("acc.login") : t("tabs.account");
    accBtn.addEventListener("click", function() {
      selectTab("account");
      if (!acct.connected && !accWaiting && !inst.disabled) ccConnect();
    });
    accAct.appendChild(accBtn);
    gAcc.appendChild(accAct);
    p.appendChild(gAcc);
  }

  // --- Group 3: advanced (collapsed diagnostics) ---
  var adv = el("details", "adv ovadv");
  var sum = el("summary", "adv-sum");
  var chev = el("span", "adv-chev"); chev.innerHTML = ICONS.chevRight;
  sum.appendChild(chev);
  sum.appendChild(el("span", null, t("ov.groupAdv")));
  adv.appendChild(sum);
  var advBody = el("div", "adv-body");
  advBody.appendChild(defRows([
    { label: t("ov.managed"), value: inst.managed ? t("common.yes") : t("common.none") },
    { label: t("ov.persisted"), value: inst.persisted === false ? t("common.none") : t("common.yes") },
    { label: t("ov.srcLabel"), value: inst.managed ? t("ov.srcUi") : t("ov.srcConfig") }
  ]));
  if (cat.error) {
    var errRow = el("div", "def-row");
    errRow.appendChild(el("span", "dt", t("ov.catalogError")));
    var edd = el("span", "dd"); edd.style.color = "var(--danger-text)";
    edd.textContent = String(cat.error);
    errRow.appendChild(edd);
    advBody.lastChild.appendChild(errRow);
  }
  // Per-instance "info" issues (expected-behavior notices from /status)
  // live here quietly — never in the attention banner.
  var infos = infoNotesFor(inst.id);
  if (infos.length) {
    var nbox = el("div");
    infos.forEach(function(i) {
      var note = el("div", "info-note");
      var nic = el("span"); nic.innerHTML = ICONS.info;
      note.appendChild(nic);
      note.appendChild(document.createTextNode(issueMsg(i)));
      nbox.appendChild(note);
    });
    advBody.appendChild(nbox);
  }
  adv.appendChild(advBody);
  p.appendChild(adv);
}

function doRefreshModels(inst) {
  if (detail.refreshBusy) return;
  detail.refreshBusy = true;
  renderOverview(inst, $(panelId("overview")));
  api("/instances/refresh?id=" + encodeURIComponent(inst.id), { method: "POST", body: "{}" })
    .then(function() {
      detail.refreshBusy = false;
      toast(t("ov.refreshDone"), "ok");
      detail.modelsLoaded = false;
      return load().catch(function(){});
    })
    .catch(function(e) {
      detail.refreshBusy = false;
      if (detail.open && detail.tab === "overview") renderOverview(detail.inst, $(panelId("overview")));
      if (!isAuthErr(e)) toast(e.message, "err");
    });
}

/* ---- models ---- */

function ensureModels() {
  if (detail.modelsLoaded || detail.modelsLoading) return;
  detail.modelsLoading = true;
  api("/instances/models?id=" + encodeURIComponent(detail.id)).then(function(v) {
    detail.modelsData = v; detail.modelsLoaded = true; detail.modelsLoading = false;
    if (detail.open && detail.tab === "models") renderModels(detail.inst, $(panelId("models")));
  }).catch(function(e) {
    detail.modelsLoading = false;
    if (!isAuthErr(e)) {
      detail.modelsData = { error: e.message };
      detail.modelsLoaded = true;
      if (detail.open && detail.tab === "models") renderModels(detail.inst, $(panelId("models")));
    }
  });
}

var modelSearchTimer = null, modelQuery = "";

function renderModels(inst, p) {
  clear(p);
  if (!detail.modelsLoaded) {
    var spin = el("div", "boot-card");
    spin.appendChild(el("span", "spinner"));
    spin.appendChild(el("span", "boot-text", t("common.loading")));
    p.appendChild(spin);
    return;
  }
  var data = detail.modelsData || {};
  if (data.error) {
    p.appendChild(el("p", "err", String(data.error)));
    return;
  }
  if (data.disabled || inst.disabled) {
    var w = el("p", "warn");
    var ic = el("span"); ic.innerHTML = ICONS.warn;
    w.appendChild(ic); w.appendChild(document.createTextNode(t("models.disabled")));
    p.appendChild(w);
  }
  var includes = data.include || inst.include_models || [];
  var excludes = data.exclude || inst.exclude_models || [];
  if (includes.length || excludes.length) {
    var chips = el("div", "chips-info");
    includes.forEach(function(m) { chips.appendChild(el("span", "info-chip", t("models.include") + ": " + m)); });
    excludes.forEach(function(m) { chips.appendChild(el("span", "info-chip", t("models.exclude") + ": " + m)); });
    p.appendChild(chips);
  }
  var searchWrap = el("div", "model-search");
  var sic = el("span", "search-ic"); sic.setAttribute("aria-hidden", "true");
  sic.innerHTML = ICONS.search;
  var inp = document.createElement("input");
  inp.className = "input search-input"; inp.type = "search";
  inp.placeholder = t("models.search");
  inp.value = modelQuery;
  inp.setAttribute("aria-label", t("models.search"));
  inp.addEventListener("input", function() {
    modelQuery = inp.value;
    clearTimeout(modelSearchTimer);
    modelSearchTimer = setTimeout(function() {
      renderModelRows(inst, p);
    }, 200);
  });
  searchWrap.appendChild(sic);
  searchWrap.appendChild(inp);
  p.appendChild(searchWrap);
  p.appendChild(el("div", "model-count muted"));
  var rowsBox = el("div", "model-rows");
  p.appendChild(rowsBox);
  renderModelRows(inst, p);
}

// A "/" path wraps at its own separators — "/" or "-" — never mid-word:
// "cc-demo/MiniMaxAI/" + "MiniMax-M2.5" instead of "cc-\ndemo/…" or
// "ollama-\ncloud". Zero-width spaces keep the rendered text identical.
function modelPathBox(cls, text) {
  var box = el("div", cls);
  box.textContent = String(text).replace(/([\/\-])/g, "$1\u200B");
  return box;
}

function renderModelRows(inst, p) {
  var rowsBox = p.querySelector(".model-rows");
  if (!rowsBox) return;
  clear(rowsBox);
  var data = detail.modelsData || {};
  var models = data.models || [];
  var q = modelQuery.trim().toLowerCase();
  var cat = data.catalog || inst.catalog || {};
  var ctx = cat.context_lengths || {};
  var shown = 0;
  var countEl = p.querySelector(".model-count");
  models.forEach(function(m) {
    var upstream = String(m);
    if (upstream.indexOf(inst.id + "/") === 0) upstream = upstream.slice(inst.id.length + 1);
    var pub = String(m);
    if (q && (upstream.toLowerCase().indexOf(q) === -1 && pub.toLowerCase().indexOf(q) === -1)) return;
    shown++;
    var row = el("div", "model-row");
    var ic = el("span", "model-ic"); ic.innerHTML = ICONS.box;
    var names = el("div", "model-names");
    names.appendChild(modelPathBox("model-name", upstream));
    names.appendChild(modelPathBox("model-pub", pub));
    row.appendChild(ic); row.appendChild(names);
    var ctxVal = ctx[upstream] || ctx[pub];
    if (typeof ctxVal === "number" && ctxVal > 0) {
      row.appendChild(el("span", "model-ctx", fmtNumCompact(ctxVal) + " ctx"));
    }
    var copy = document.createElement("button");
    copy.className = "btn icon copy-btn"; copy.type = "button";
    copy.innerHTML = ICONS.copy;
    copy.setAttribute("aria-label", t("models.copy"));
    copy.setAttribute("title", t("models.copy"));
    copy.addEventListener("click", function() {
      copyText(pub, function() {
        copy.innerHTML = ICONS.check;
        copy.classList.add("copied");
        announce(t("models.copied") + ": " + pub);
        toast(t("models.copied") + ": " + pub, "ok");
        setTimeout(function() {
          copy.innerHTML = ICONS.copy; copy.classList.remove("copied");
        }, 1500);
      });
    });
    row.appendChild(copy);
    rowsBox.appendChild(row);
  });
  if (countEl) {
    countEl.textContent = shown === models.length
      ? t("models.count", { n: models.length })
      : t("models.shown", { shown: shown, total: models.length });
  }
  if (!shown) {
    if (models.length) {
      rowsBox.appendChild(emptyState("search", t("models.noMatchTitle"),
        t("models.noMatch", { q: modelQuery.trim() }),
        t("empty.search.clear"), function() {
          modelQuery = "";
          var si = p.querySelector(".model-search input");
          if (si) si.value = "";
          renderModelRows(inst, p);
        }));
    } else {
      rowsBox.appendChild(el("p", "muted", t("models.empty")));
    }
  }
}
// Compact token-count format for the models tab ("262k", "1.5M"). Kept
// separate from the locale-aware fmtNum below — a second top-level
// `function fmtNum` here would silently shadow it in sloppy mode and is a
// hard SyntaxError under module/strict parsing.
function fmtNumCompact(n) {
  if (n >= 1000000) return (n / 1000000).toFixed(1).replace(/\.0$/, "") + "M";
  if (n >= 1000) return Math.round(n / 1000) + "k";
  return String(n);
}
function copyText(str, done, fail) {
  function fallback() {
    var ta = document.createElement("textarea");
    ta.value = str;
    ta.style.position = "fixed"; ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } catch (e) {}
    document.body.removeChild(ta);
    // Existing callers pass no fail handler: keep their optimistic "copied"
    // state. The OpenCode drawer passes one and reports the failure instead.
    if (!ok && fail) { fail(); return; }
    done();
  }
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(str).then(done, fallback);
  } else fallback();
}

/* ---- keys ---- */

function renderKeys(inst, p) {
  clear(p);
  // Shared target for the last-key buttons' aria-describedby (visually hidden).
  var hint = el("span", "hidden", t("keys.lastKey"));
  hint.id = "keys-lastkey-hint";
  p.appendChild(hint);
  var keys = inst.keys || [];
  var listBox = el("div", "key-list");
  if (!keys.length) listBox.appendChild(el("p", "muted", t("keys.empty")));
  keys.forEach(function(k) {
    var row = el("div", "key-row");
    var ic = el("span", "key-ic"); ic.innerHTML = ICONS.key;
    var main = el("div", "key-main");
    // masked label is the primary text; auth_file stays a small mono
    // secondary line — it's internal bookkeeping, not the headline.
    main.appendChild(el("div", "key-label", k.label || ("key " + k.index)));
    if (k.auth_file) main.appendChild(el("div", "key-file", k.auth_file));
    row.appendChild(ic); row.appendChild(main);
    if (k.status) row.appendChild(el("span", "key-badge", String(k.status)));
    var del = document.createElement("button");
    del.className = "btn icon"; del.type = "button";
    del.innerHTML = ICONS.trash;
    del.setAttribute("aria-label", t("keys.remove") + " " + (k.label || k.index));
    if (keys.length <= 1) {
      del.disabled = true;
      del.title = t("keys.lastKey");
      del.setAttribute("aria-describedby", "keys-lastkey-hint");
    }
    del.addEventListener("click", function() {
      openConfirm({
        title: t("keys.removeConfirmTitle"),
        text: t("keys.removeConfirm", { label: k.label || k.index, id: inst.id }),
        danger: true, dangerText: t("keys.removeBtn"),
        onConfirm: function() {
          // Positional index is TOCTOU-fragile — re-resolve by stable
          // auth_file against a fresh fetch before deleting.
          var removeAt = function(idx) {
            return api("/instances/keys?id=" + encodeURIComponent(inst.id) + "&index=" + encodeURIComponent(idx),
              { method: "DELETE" })
              .then(function() {
                toast(t("keys.removed"), "ok");
                return load().catch(function(){});
              })
              .catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); });
          };
          api("/instances").then(function(fresh) {
            var cur = null, list = (fresh && fresh.instances) || [];
            for (var i = 0; i < list.length; i++) if (list[i].id === inst.id) { cur = list[i]; break; }
            var idx = -1;
            if (cur) {
              var ks = cur.keys || [];
              for (var j = 0; j < ks.length; j++) {
                if (k.auth_file && ks[j].auth_file === k.auth_file) { idx = ks[j].index; break; }
              }
              if (idx < 0) {
                for (var j2 = 0; j2 < ks.length; j2++) {
                  if (ks[j].index === k.index) { idx = ks[j].index; break; }
                }
              }
            }
            if (idx < 0) {
              toast(t("keys.alreadyRemoved"), "info");
              return load().catch(function(){});
            }
            return removeAt(idx);
          }).catch(function() { removeAt(k.index); }); // refetch failed — fall back to the stale index
        }
      });
    });
    row.appendChild(del);
    listBox.appendChild(row);
  });
  p.appendChild(listBox);

  // Add-key: masked input + busy submit. detail.keysAddBusy both locks the
  // button and tells syncDetailAfterLoad not to wipe this draft mid-flight.
  var addRow = el("div", "key-add");
  var inp = document.createElement("input");
  inp.className = "input mono-input"; inp.type = "password";
  inp.autocomplete = "off"; inp.spellcheck = false;
  inp.placeholder = t("keys.addPlaceholder");
  inp.name = "key";
  if (detail.keysDraft) inp.value = detail.keysDraft;
  inp.addEventListener("input", function() { detail.keysDraft = inp.value; });
  inp.setAttribute("aria-label", t("keys.add"));
  var eye = document.createElement("button");
  eye.className = "btn icon"; eye.type = "button"; eye.innerHTML = ICONS.eye;
  eye.setAttribute("aria-label", t("add.showKey"));
  var vis = false;
  eye.addEventListener("click", function() {
    vis = !vis; inp.type = vis ? "text" : "password";
    eye.innerHTML = vis ? ICONS.eyeOff : ICONS.eye;
    eye.setAttribute("aria-label", vis ? t("add.hideKey") : t("add.showKey"));
  });
  var addBtn = document.createElement("button");
  addBtn.className = "btn primary sm"; addBtn.type = "button";
  addBtn.textContent = t("keys.addBtn");
  function doAdd() {
    if (detail.keysAddBusy) return; // double-Enter/double-click must not re-POST
    var v = inp.value.trim();
    if (!v) { inp.focus(); return; }
    detail.keysAddBusy = true;
    addBtn.disabled = true;
    addBtn.innerHTML = '<span class="spinner"></span>';
    api("/instances/keys?id=" + encodeURIComponent(inst.id),
      { method: "POST", body: JSON.stringify({ keys: [v] }) })
      .then(function() {
        detail.keysDraft = "";
        toast(t("keys.added"), "ok");
        return load().catch(function(){});
      })
      .catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); })
      .then(function() {
        detail.keysAddBusy = false;
        if (detail.open && detail.tab === "keys")
          renderKeys(detail.inst, $(panelId("keys")));
      });
  }
  addBtn.addEventListener("click", doAdd);
  inp.addEventListener("keydown", function(e) { if (e.key === "Enter") doAdd(); });
  addRow.appendChild(inp); addRow.appendChild(eye); addRow.appendChild(addBtn);
  p.appendChild(addRow);

  // Replace-all is destructive → collapsed danger zone at the bottom,
  // same visual language as the settings danger zone.
  var dz = el("details", "danger-zone keys-dz");
  var sum = el("summary", "adv-sum");
  var chev = el("span", "adv-chev"); chev.innerHTML = ICONS.chevRight;
  sum.appendChild(chev);
  sum.appendChild(el("span", "dz-title", t("keys.replaceTitle")));
  dz.appendChild(sum);
  var dzBody = el("div", "adv-body");
  dzBody.appendChild(el("div", "dz-sub", t("keys.replaceSub")));
  if (!inst.managed) {
    // API still allows it, but the result is a UI-managed override —
    // say so plainly inside the danger zone.
    var warnLine = el("p", "warn");
    var wic = el("span"); wic.innerHTML = ICONS.warn;
    warnLine.appendChild(wic);
    warnLine.appendChild(document.createTextNode(t("keys.replaceUnmanaged")));
    dzBody.appendChild(warnLine);
  }
  var ta = document.createElement("textarea");
  ta.className = "input mono-input"; ta.rows = 4;
  ta.setAttribute("aria-label", t("keys.replaceTitle"));
  ta.placeholder = t("keys.addPlaceholder");
  ta.style.resize = "vertical";
  dzBody.appendChild(ta);
  var rb = document.createElement("button");
  rb.className = "btn danger sm mtb"; rb.type = "button";
  rb.textContent = t("keys.replaceBtn");
  rb.addEventListener("click", function() {
    var list = ta.value.split("\n").map(function(s) { return s.trim(); }).filter(Boolean);
    if (!list.length) { toast(t("keys.required"), "err"); return; }
    openConfirm({
      title: t("keys.replaceConfirmTitle"),
      text: t("keys.replaceConfirm", { id: inst.id }),
      danger: true, dangerText: t("keys.replaceBtn"),
      onConfirm: function() {
        api("/instances?id=" + encodeURIComponent(inst.id),
          { method: "PUT", body: JSON.stringify({ keys: list }) })
          .then(function() {
            ta.value = ""; toast(t("keys.replaced"), "ok");
            return load().catch(function(){});
          })
          .catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); });
      }
    });
  });
  dzBody.appendChild(rb);
  dz.appendChild(dzBody);
  p.appendChild(dz);
}

/* ---- account (Command Code browser connect) ---- */

// connect-status poll, 2s cadence, ends on a terminal state, expires_at, or a
// hard 5-minute cap (whichever comes first). Module-level timer — only one
// instance can be in flight (detail.inst is single).
var CONN_POLL_MS = 2000, CONN_CAP_MS = 5 * 60 * 1000;

function ccStopPoll() {
  if (connPollTimer) { clearInterval(connPollTimer); connPollTimer = null; }
}
function renderAccountPanel() {
  if (detail.open && detail.tab === "account" && detail.inst)
    renderAccount(detail.inst, $(panelId("account")));
}
function ccExpired(conn) {
  if (conn.expiresAt != null && !isNaN(conn.expiresAt) && Date.now() > conn.expiresAt)
    return true;
  return conn.deadline > 0 && Date.now() > conn.deadline;
}
function ccTerminal(state, conn) {
  var s = String(state || "");
  if (s === "connected") {
    conn.phase = "connected";
    ccStopPoll();
    toast(t("acc.connected"), "ok");
    // Refresh the view — inst.account now carries plan/identity/key_masked.
    api("/instances").then(function(list) {
      if (mergeInstanceView(list)) renderAccountPanel();
    }).catch(function() { load().catch(function(){}); });
    return true;
  }
  if (s === "expired" || s === "error") {
    conn.phase = s;   // tick already captured r.detail into conn.error
    ccStopPoll();
    renderAccountPanel();
    return true;
  }
  if (s === "idle") {
    // server says the session is over without a credential — treat as cancel
    conn.phase = "idle"; conn.authorizeUrl = null;
    ccStopPoll();
    renderAccountPanel();
    return true;
  }
  return false;
}
function ccTick() {
  var conn = detail.conn;
  if (!conn || !conn.instId || connPollTimer == null) return;
  if (!detail.open || detail.id !== conn.instId) { ccStopPoll(); return; }
  if (ccExpired(conn)) {
    conn.phase = "expired";
    ccStopPoll();
    renderAccountPanel();
    return;
  }
  api("/instances/connect-status?id=" + encodeURIComponent(conn.instId))
    .then(function(r) {
      if (!detail.conn || detail.conn !== conn) return;
      var state = r && r.state;
      if (state === "error" && r && r.detail) conn.error = String(r.detail);
      if (ccTerminal(state, conn)) return;
      if (conn.phase !== "waiting") { conn.phase = "waiting"; renderAccountPanel(); }
    })
    .catch(function(e) {
      if (isAuthErr(e)) { ccStopPoll(); return; }
      // transient poll failure: keep polling; the deadline still applies
    });
}
function ccBeginPoll(inst) {
  var conn = connState();
  ccStopPoll();
  if (conn.deadline <= 0) conn.deadline = Date.now() + CONN_CAP_MS;
  connPollTimer = setInterval(ccTick, CONN_POLL_MS);
  ccTick(); // immediate first probe — connect may have completed already
}
// Starts the browser-connect flow: POST connect → open authorize_url → poll.
// window.open must run with transient user activation — the async gap after
// POST connect may already exceed it in some browsers, so a null return only
// earns a hint + a manual re-open button, not an error state.
function ccConnect() {
  var inst = detail.inst;
  if (!inst || inst.disabled) return;
  var conn = connState();
  ccStopPoll();
  conn.instId = inst.id;
  conn.phase = "connecting";
  conn.expiresAt = null; conn.authorizeUrl = null; conn.error = null;
  conn.cancelledFor = null; conn.deadline = 0;
  renderAccountPanel();
  api("/instances/connect?id=" + encodeURIComponent(inst.id),
    { method: "POST", body: "{}" }).then(function(r) {
    if (!detail.conn || detail.conn.instId !== inst.id) return;
    if (conn.cancelledFor === inst.id) return; // cancelled while POST in flight
    var url = (r && typeof r.authorize_url === "string") ? r.authorize_url : "";
    var exp = (r && typeof r.expires_at === "string") ? Date.parse(r.expires_at) : NaN;
    conn.expiresAt = isNaN(exp) ? null : exp;
    if (url && /^https?:\/\//i.test(url)) {
      conn.authorizeUrl = url;
      var w = null;
      try { w = window.open(url, "_blank"); } catch (e) { w = null; }
      if (w) { try { w.opener = null; } catch (e) {} }
      else toast(t("acc.popupBlocked"), "info");
    }
    conn.phase = "waiting";
    conn.deadline = Date.now() + CONN_CAP_MS;
    ccBeginPoll(inst);
    renderAccountPanel();
  }).catch(function(e) {
    if (!detail.conn || detail.conn.instId !== inst.id) return;
    if (conn.cancelledFor === inst.id) return; // cancelled while POST in flight
    if (isAuthErr(e)) { conn.phase = "idle"; renderAccountPanel(); return; }
    conn.phase = "error";
    conn.error = e && e.message ? String(e.message) : t("acc.error");
    renderAccountPanel();
  });
}
function ccCancelWait() {
  var conn = connState();
  ccStopPoll();
  conn.phase = "idle";
  conn.authorizeUrl = null;
  // user cancelled — do not auto-resume from a stale server "waiting" state
  conn.cancelledFor = conn.instId;
  renderAccountPanel();
  // Best-effort: kill the in-flight backend session now instead of letting it
  // run out the 5-minute TTL. Fire-and-forget — 404 (no_session) and any other
  // failure are tolerated; the local cancel above is the source of truth.
  if (conn.instId) {
    api("/instances/connect-cancel?id=" + encodeURIComponent(conn.instId),
      { method: "POST", body: "{}" }).catch(function() {});
  }
}
function ccCheck(inst) {
  var conn = connState();
  if (conn.checkBusy) return;
  conn.checkBusy = true;
  renderAccountPanel();
  var instId = inst.id;
  api("/instances/connect-status?id=" + encodeURIComponent(instId))
    .then(function(r) {
      var state = r && r.state;
      // Force-refresh the plan read too — a live check is what the button
      // promises. The endpoint answers {account:{...}}; on failure keep
      // the last-known-good account view untouched and say so.
      return api("/instances/plan-refresh?id=" + encodeURIComponent(instId),
        { method: "POST", body: "{}" })
        .then(function(v) {
          conn.checkBusy = false;
          var acctNow = v && v.account;
          if (detail.open && detail.id === instId && acctNow &&
              detail.inst && typeof detail.inst === "object") {
            var merged = {};
            for (var k in detail.inst) merged[k] = detail.inst[k];
            merged.account = acctNow;
            mergeInstanceView(merged);
          }
          renderAccountPanel();
          if (acctNow && acctNow.connected) toast(t("acc.connected"), "ok");
          else if (state === "waiting") toast(t("acc.waiting"), "info");
          else if (state === "expired") toast(t("acc.expired"), "err");
          else if (state === "error") toast(t("acc.error"), "err");
          else toast(t("acc.notConnected"), "info");
        })
        .catch(function(e) {
          conn.checkBusy = false;
          renderAccountPanel();
          if (!isAuthErr(e)) toast(t("acc.checkFailed"), "err");
        });
    })
    .catch(function(e) {
      conn.checkBusy = false;
      renderAccountPanel();
      if (!isAuthErr(e)) toast(e.message, "err");
    });
}
function ccDisconnect(inst) {
  var nodes = [el("p", "modal-text", t("acc.disconnectText", { id: inst.id }))];
  openConfirm({
    title: t("acc.disconnectTitle"),
    nodes: nodes,
    danger: true,
    dangerText: t("acc.disconnect"),
    onConfirm: function() {
      ccStopPoll();
      api("/instances/disconnect?id=" + encodeURIComponent(inst.id),
        { method: "POST", body: "{}" })
        .then(function() {
          var conn = connState();
          conn.phase = "idle"; conn.authorizeUrl = null;
          toast(t("acc.disconnected"), "ok");
          return load().catch(function(){});
        })
        .catch(function(e) {
          if (isAuthErr(e)) return;
          if (e && e.httpStatus === 404) {
            // no stored credential — the desired end state already holds
            toast(t("acc.disconnected"), "info");
            return load().catch(function(){});
          }
          toast(e.message, "err");
        });
    }
  });
}
function ccSubmitKey(inst, inp, btn) {
  var conn = connState();
  if (conn.keyBusy) return;
  var v = inp.value.trim();
  if (!v) { inp.focus(); return; }
  conn.keyBusy = true;
  btn.disabled = true;
  btn.innerHTML = '<span class="spinner"></span>';
  api("/instances/keys?id=" + encodeURIComponent(inst.id),
    { method: "POST", body: JSON.stringify({ keys: [v] }) })
    .then(function() {
      conn.keyDraft = ""; conn.keyOpen = false;
      toast(t("keys.added"), "ok");
      return load().catch(function(){});
    })
    .catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); })
    .then(function() {
      conn.keyBusy = false;
      renderAccountPanel();
    });
}
function fmtDateTime(iso) {
  var d = new Date(iso);
  if (isNaN(d.getTime())) return null;
  try {
    return d.toLocaleString(LANG === "vi" ? "vi-VN" : "en-US",
      { day: "numeric", month: "short", year: "numeric",
        hour: "2-digit", minute: "2-digit" });
  } catch (e) { return String(iso).slice(0, 40); }
}

function renderAccount(inst, p) {
  clear(p);
  var acct = (inst.account && typeof inst.account === "object") ? inst.account : {};
  var conn = connState();
  var connected = !!acct.connected;
  // local session state wins while it's live; server connect_state resumes it
  var phase = connected ? "connected"
    : (conn.phase !== "idle" ? conn.phase
      : (acct.connect_state === "waiting" ? "waiting" : "idle"));

  // Auto-resume polling when the server reports an in-flight session and the
  // user didn't explicitly cancel it here.
  if (phase === "waiting" && !connPollTimer && conn.cancelledFor !== inst.id) {
    conn.instId = inst.id;
    if (conn.deadline <= 0) conn.deadline = Date.now() + CONN_CAP_MS;
    ccBeginPoll(inst);
  }

  var card = el("div", "qcard");
  var head = el("div", "qhead");
  var ic = el("span", "key-ic"); ic.innerHTML = ICONS.user;
  head.appendChild(ic);
  head.appendChild(el("span", "qtitle", t("tabs.account")));
  if (connected) {
    var badge = el("span", "badge ok");
    badge.style.marginLeft = "auto";
    badge.textContent = t("acc.connected");
    head.appendChild(badge);
  }
  card.appendChild(head);

  if (inst.disabled) {
    var note = el("p", "warn");
    var nic = el("span"); nic.innerHTML = ICONS.warn;
    note.appendChild(nic);
    note.appendChild(document.createTextNode(t("acc.disabledNote")));
    card.appendChild(note);
  }

  var actions = el("div", "line-actions");

  if (connected) {
    card.appendChild(defRows([
      ccPlanRow(inst, acct),
      acct.identity ? { label: t("acc.identity"), value: String(acct.identity) } : null,
      acct.key_masked ? { label: t("acc.key"), value: String(acct.key_masked), mono: true } : null,
      acct.connected_at ? { label: t("acc.connectedAt"),
        value: fmtDateTime(acct.connected_at) || String(acct.connected_at).slice(0, 40) } : null
    ].filter(Boolean)));
    if (acct.plan_error) {
      var pe = el("p", "warn");
      var peic = el("span"); peic.innerHTML = ICONS.warn;
      pe.appendChild(peic);
      pe.appendChild(document.createTextNode(ccPlanErrText(String(acct.plan_error))));
      card.appendChild(pe);
      // raw code + upstream detail stay visible, but small and muted —
      // diagnostics, never the primary message.
      var raw = String(acct.plan_error) +
        (acct.plan_error_detail ? " · " + String(acct.plan_error_detail) : "");
      card.appendChild(el("p", "muted", raw));
    }
    var chk = document.createElement("button");
    chk.className = "btn ghost sm"; chk.type = "button";
    chk.innerHTML = (conn.checkBusy ? '<span class="spinner"></span> ' : '') +
      esc(t("acc.check"));
    chk.disabled = conn.checkBusy || !!inst.disabled;
    chk.addEventListener("click", function() { ccCheck(inst); });
    var rm = document.createElement("button");
    rm.className = "btn ghost sm"; rm.type = "button";
    rm.innerHTML = (detail.refreshBusy ? '<span class="spinner"></span> ' : '') +
      esc(t("card.refreshModels"));
    rm.disabled = detail.refreshBusy || !!inst.disabled;
    rm.addEventListener("click", function() { doRefreshModels(inst); });
    var dc = document.createElement("button");
    dc.className = "btn danger sm"; dc.type = "button";
    dc.textContent = t("acc.disconnect");
    // disconnect is cleanup — allowed even while the instance is disabled
    dc.addEventListener("click", function() { ccDisconnect(inst); });
    actions.appendChild(chk); actions.appendChild(rm); actions.appendChild(dc);
  } else if (phase === "waiting" || phase === "connecting") {
    var wait = el("div", "acc-wait");
    wait.setAttribute("role", "status");
    var wsp = el("span", "spinner");
    var wtx = el("div");
    wtx.appendChild(el("div", null, t("acc.waiting")));
    wtx.appendChild(el("div", "muted", t("acc.waitingSub")));
    wait.appendChild(wsp); wait.appendChild(wtx);
    card.appendChild(wait);
    if (conn.authorizeUrl) {
      var re = document.createElement("button");
      re.className = "btn ghost sm"; re.type = "button";
      re.textContent = t("acc.reopen");
      re.addEventListener("click", function() {
        var w = null;
        try { w = window.open(conn.authorizeUrl, "_blank"); } catch (e) { w = null; }
        if (w) { try { w.opener = null; } catch (e) {} }
        else toast(t("acc.popupBlocked"), "info");
      });
      actions.appendChild(re);
    }
    var cx = document.createElement("button");
    cx.className = "btn ghost sm"; cx.type = "button";
    cx.textContent = t("common.cancel");
    cx.addEventListener("click", ccCancelWait);
    actions.appendChild(cx);
  } else {
    // idle / error / expired
    if (phase === "error" || phase === "expired") {
      var eb = el("div", "qerror-box");
      var etxt = el("span", "qerror",
        phase === "expired" ? t("acc.expired")
          : (conn.error ? t("acc.error") + ": " + conn.error : t("acc.error")));
      eb.appendChild(etxt);
      card.appendChild(eb);
    } else {
      card.appendChild(el("p", "muted", t("acc.notConnected")));
    }
    var lg = document.createElement("button");
    lg.className = "btn primary sm"; lg.type = "button";
    lg.innerHTML = (phase === "connecting" ? '<span class="spinner"></span> ' : '') +
      esc(t("acc.login"));
    lg.disabled = !!inst.disabled || phase === "connecting";
    lg.addEventListener("click", ccConnect);
    actions.appendChild(lg);
  }
  if (actions.children.length) card.appendChild(actions);

  // Manual key entry — a commandcode instance may also take a user_… key
  // directly; the input stays password-type and is cleared after submit.
  if (!connected) {
    var toggle = document.createElement("button");
    toggle.className = "btn link"; toggle.type = "button";
    toggle.textContent = t("acc.enterKey");
    toggle.addEventListener("click", function() {
      conn.keyOpen = !conn.keyOpen;
      renderAccountPanel();
    });
    card.appendChild(toggle);
    if (conn.keyOpen) {
      var kw = el("div", "key-add");
      var inp = document.createElement("input");
      inp.className = "input mono-input"; inp.type = "password";
      inp.autocomplete = "off"; inp.spellcheck = false;
      inp.placeholder = t("add.ccKeyPh");
      inp.name = "cckey";
      inp.setAttribute("aria-label", t("add.ccKeyLabel"));
      if (conn.keyDraft) inp.value = conn.keyDraft;
      inp.addEventListener("input", function() { conn.keyDraft = inp.value; });
      var eye = document.createElement("button");
      eye.className = "btn icon"; eye.type = "button";
      eye.innerHTML = ICONS.eye;
      eye.setAttribute("aria-label", t("add.showKey"));
      var vis = false;
      eye.addEventListener("click", function() {
        vis = !vis; inp.type = vis ? "text" : "password";
        eye.innerHTML = vis ? ICONS.eyeOff : ICONS.eye;
        eye.setAttribute("aria-label", vis ? t("add.hideKey") : t("add.showKey"));
      });
      var sb = document.createElement("button");
      sb.className = "btn primary sm"; sb.type = "button";
      sb.textContent = t("keys.addBtn");
      sb.disabled = conn.keyBusy || !!inst.disabled;
      function doSubmit() { ccSubmitKey(inst, inp, sb); }
      sb.addEventListener("click", doSubmit);
      inp.addEventListener("keydown", function(e) { if (e.key === "Enter") doSubmit(); });
      kw.appendChild(inp); kw.appendChild(eye); kw.appendChild(sb);
      card.appendChild(kw);
    }
  }
  p.appendChild(card);
}

/* ---- quota ---- */

// First-open forced refresh: POST /instances/quota returns a fresh instance
// view. The endpoint lands in parallel — a 404 degrades to GET /instances.
function ensureQuota() {
  if (detail.quotaTried || detail.quotaBusy) return;
  detail.quotaTried = true;
  doQuotaRefresh(true);
}
function doQuotaRefresh(silentFirst) {
  if (!detail.inst || detail.quotaBusy) return;
  var inst = detail.inst;
  var instId = inst.id; // the drawer may close or switch instance mid-flight
  detail.quotaBusy = true;
  detail.quotaError = null;
  if (detail.tab === "quota") renderQuota(inst, $(panelId("quota")));
  var stillCurrent = function() {
    return detail.open && detail.id === instId;
  };
  api("/instances/quota?id=" + encodeURIComponent(instId), { method: "POST", body: "{}" })
    .then(function(view) {
      detail.quotaBusy = false;
      detail.quotaFetchedAt = Date.now();
      detail.quotaError = null;
      if (!stillCurrent()) return; // stale view — don't touch shared/detail state
      var merged = mergeInstanceView(view);
      if (!merged) load().catch(function(){}); // unexpected shape → full reload
      else renderQuotaPanel();
      if (!silentFirst) toast(t("quota.refreshed"), "ok");
    })
    .catch(function(e) {
      if (e && e.httpStatus === 404) {
        // endpoint not landed yet — degrade to a plain re-fetch
        api("/instances").then(function(list) {
          detail.quotaBusy = false;
          detail.quotaFetchedAt = Date.now();
          if (!stillCurrent()) return; // don't merge into a closed/switched drawer
          mergeInstanceView(list);
          renderQuotaPanel();
          if (!silentFirst) toast(t("quota.refreshed"), "ok");
        }).catch(function(e2) { quotaFail(e2, instId); });
      } else quotaFail(e, instId);
    });
}
function quotaFail(e, instId) {
  detail.quotaBusy = false;
  // Only surface the error state while this instance's drawer still owns it.
  if (detail.open && detail.id === instId) {
    detail.quotaError = isAuthErr(e) ? null : (e && e.message ? String(e.message) : t("quota.fetchFail"));
    renderQuotaPanel();
  }
  if (!isAuthErr(e)) toast(e.message, "err");
}
function renderQuotaPanel() {
  if (detail.open && detail.tab === "quota" && detail.inst)
    renderQuota(detail.inst, $(panelId("quota")));
}

function renderQuota(inst, p) {
  p.setAttribute("aria-busy", detail.quotaBusy ? "true" : "false");
  clear(p);
  var q = inst.quota;
  var has = q && typeof q === "object" && Object.keys(q).length;

  // Top bar: title + snapshot note (last client-side refresh — no invented
  // server timestamps) + refresh action (right).
  var top = el("div", "quota-top");
  top.appendChild(el("span", "qtitle", t("quota.panelTitle")));
  var note = el("p", "qnote");
  if (detail.quotaFetchedAt) {
    note.appendChild(document.createTextNode(t("quota.snapshot") + " · "));
    var tt = el("span", "mono", relTime(new Date(detail.quotaFetchedAt).toISOString()));
    note.appendChild(tt);
  } else {
    note.textContent = t("quota.snapshot");
  }
  top.appendChild(note);
  var qrefresh = document.createElement("button");
  qrefresh.className = "btn ghost sm"; qrefresh.type = "button";
  qrefresh.innerHTML = (detail.quotaBusy ? '<span class="spinner"></span> ' : '') + esc(t("quota.refresh"));
  qrefresh.disabled = detail.quotaBusy;
  qrefresh.addEventListener("click", function() { doQuotaRefresh(false); });
  top.appendChild(qrefresh);
  p.appendChild(top);

  if (detail.quotaBusy && !has) {
    var sk = el("div", "qcard");
    sk.innerHTML = '<span class="skel" style="width:50%;height:14px;display:block"></span>' +
      '<span class="skel" style="width:80%;height:10px;display:block;margin-top:10px"></span>' +
      '<span class="skel" style="width:65%;height:10px;display:block;margin-top:8px"></span>';
    p.appendChild(sk);
    return;
  }
  if (!has) {
    if (detail.quotaError) {
      // Fetch-level failure (endpoint error, network) is not the same as the
      // provider having no quota surface — show a real error + retry.
      p.appendChild(emptyState("warn", t("quota.fetchFail"), detail.quotaError,
        t("quota.retry"), function() { doQuotaRefresh(false); }));
    } else {
      p.appendChild(emptyState("gauge", t("quota.title"), t("quota.unsupported"), null, null));
    }
    return;
  }
  // Stale state: the last refresh failed but we still hold a previous
  // snapshot — keep it on screen with a hint instead of blanking the tab.
  if (detail.quotaError) {
    var stale = el("div", "qstale");
    var sic = el("span", "qstale-ic"); sic.innerHTML = ICONS.warn;
    stale.appendChild(sic);
    var stxt = el("div", "qstale-txt");
    stxt.appendChild(el("span", null, t("quota.stale")));
    stxt.appendChild(el("div", "muted", String(detail.quotaError)));
    stale.appendChild(stxt);
    p.appendChild(stale);
  }
  Object.keys(q).forEach(function(masked) {
    var entry = q[masked] || {};
    var card = el("div", "qcard");
    var head = el("div", "qhead");
    var ic = el("span", "key-ic"); ic.innerHTML = ICONS.key;
    head.appendChild(ic);
    head.appendChild(el("span", "qkey", masked));
    card.appendChild(head);
    var drew = false;
    if (entry.error) {
      var eb = el("div", "qerror-box");
      eb.appendChild(el("span", "qerror", t("quota.error") + ": " + String(entry.error)));
      var retry = document.createElement("button");
      retry.className = "btn ghost sm"; retry.type = "button";
      retry.textContent = t("quota.retry");
      retry.disabled = detail.quotaBusy;
      retry.addEventListener("click", function() { doQuotaRefresh(false); });
      eb.appendChild(retry);
      card.appendChild(eb);
      drew = true;
    } else {
      // Normalized contract (backend ≥0.1.6); fall back to the old flat
      // key path when `normalized` is absent (pre-0.1.6 backend).
      if (entry.normalized && typeof entry.normalized === "object")
        drew = renderNormalized(card, entry.normalized, inst.served_at) || drew;
      else
        drew = renderBalance(card,
          (entry.balance && typeof entry.balance === "object") ? entry.balance : entry) || drew;
    }
    // Usage is a sibling of error/balance in the contract — it renders for
    // both branches (an erroring balance may still carry valid usage).
    drew = renderUsageSec(card, entry) || drew;
    if (!drew) card.appendChild(el("p", "muted", t("quota.noKeys")));
    p.appendChild(card);
  });
}

/* ---- normalized quota (frozen contract: every field optional) ---- */

function numOrNull(v) { return (typeof v === "number" && isFinite(v)) ? v : null; }
// Locale-aware display number (stat tiles, percentages). Falls back to a
// plain string when Intl is unavailable.
function fmtNum(v) {
  try { return Number(v).toLocaleString(LANG === "vi" ? "vi-VN" : "en-US"); }
  catch (e) { return String(v); }
}
function fmtUsd(v) { return "$" + v.toFixed(2); }
function fmtPct(v) { return fmtNum(Math.round(v * 10) / 10); }
// toLocaleDateString failure is near-impossible; the raw server string is
// still truncated so it can't blow out unconstrained layouts.
function isoFallback(iso) { return String(iso).slice(0, 40); }
function fmtDay(iso) {
  var d = new Date(iso);
  if (isNaN(d.getTime())) return null;
  try {
    return d.toLocaleDateString(LANG === "vi" ? "vi-VN" : "en-US",
      { day: "numeric", month: "short" });
  } catch (e) { return isoFallback(iso); }
}
function fmtDayLong(iso) {
  var d = new Date(iso);
  if (isNaN(d.getTime())) return null;
  try {
    return d.toLocaleDateString(LANG === "vi" ? "vi-VN" : "en-US",
      { day: "numeric", month: "short", year: "numeric" });
  } catch (e) { return isoFallback(iso); }
}
// Precise duration, always floored — never rounds up into the next unit.
// >=24h → "4 ngày 20 giờ"; 1h–24h → "3 giờ 25 phút"; <60m → "45 phút" (min 1).
function fmtCountdown(ms) {
  var m = Math.floor(ms / 60000);
  if (m >= 1440) return t("quota.durDayHour", { d: Math.floor(m / 1440), h: Math.floor((m % 1440) / 60) });
  if (m >= 60) return t("quota.durHourMin", { h: Math.floor(m / 60), m: m % 60 });
  return t("quota.durMin", { n: Math.max(1, m) });
}
// Forward-looking relative duration ("4 ngày 20 giờ") for resets_at.
// Computed against the view's server clock (served_at) when present so a
// skewed client clock can't distort the countdown; falls back to Date.now().
// Returns null for unparseable dates — the caller hides the row.
function resetIn(iso, servedAt) {
  var ts = Date.parse(iso);
  if (isNaN(ts)) return null;
  var now = (typeof servedAt === "string" && servedAt) ? Date.parse(servedAt) : NaN;
  if (isNaN(now)) now = Date.now();
  var ms = ts - now;
  if (ms <= 0) return t("quota.resetSoon");
  return t("quota.resetIn", { t: fmtCountdown(ms) });
}
// Read-only probe for the headless fixture.
window.__phResetIn = resetIn;
function qkvRow(k, v) {
  var row = el("div", "qkv");
  row.appendChild(el("span", "k", k));
  row.appendChild(el("span", "v", v));
  return row;
}
function qprog(pct, ariaLabel) {
  var bar = el("div", "qbar");
  bar.setAttribute("role", "progressbar");
  bar.setAttribute("aria-valuemin", "0");
  bar.setAttribute("aria-valuemax", "100");
  bar.setAttribute("aria-valuenow",
    String(Math.round(Math.max(0, Math.min(100, pct)) * 10) / 10));
  if (ariaLabel) bar.setAttribute("aria-label", ariaLabel);
  var fill = el("div", "qbar-fill" + (pct >= 85 ? " low" : pct >= 60 ? " mid" : ""));
  fill.style.width = Math.max(0, Math.min(100, pct)) + "%";
  bar.appendChild(fill);
  return bar;
}
// One percent window (session | weekly). The bar fill is used_percent —
// the pre-v2.2 code painted remaining, which read backwards.
function qWindowEl(label, w, servedAt) {
  if (!w || typeof w !== "object") return null;
  var used = numOrNull(w.used_percent);
  var rem = numOrNull(w.remaining_percent);
  if (used == null && rem != null) used = Math.max(0, Math.min(100, 100 - rem));
  if (rem == null && used != null) rem = Math.max(0, Math.min(100, 100 - used));
  var reset = (typeof w.resets_at === "string" && w.resets_at) ? resetIn(w.resets_at, servedAt) : null;
  if (used == null && !reset) return null;
  var box = el("div", "qwin");
  box.appendChild(el("div", "qwin-label", label));
  if (used != null) {
    var head = el("div", "qwin-head");
    head.appendChild(el("span", "qwin-used", t("quota.usedPct", { pct: fmtPct(used) })));
    if (rem != null)
      head.appendChild(el("span", "qwin-rem", t("quota.leftPct", { pct: fmtPct(rem) })));
    box.appendChild(head);
    box.appendChild(qprog(used, label + " — " + t("quota.usedPct", { pct: fmtPct(used) })));
  }
  if (reset) box.appendChild(el("div", "qwin-reset", reset));
  return box;
}
// Credits plan window: used_usd vs allowance_usd bar + remaining balance.
function qCreditsEl(c) {
  if (!c || typeof c !== "object") return null;
  var used = numOrNull(c.used_usd), alw = numOrNull(c.allowance_usd),
    bal = numOrNull(c.balance_usd);
  var hasBar = used != null && alw != null && alw > 0;
  var from = (typeof c.period_from === "string" && c.period_from) ? fmtDay(c.period_from) : null;
  var until = (typeof c.period_until === "string" && c.period_until) ? fmtDay(c.period_until) : null;
  if (!hasBar && used == null && bal == null && !until && !from) return null;
  var box = el("div", "qwin");
  box.appendChild(el("div", "qwin-label", t("quota.credits")));
  if (hasBar) {
    var head = el("div", "qwin-head");
    head.appendChild(el("span", "qwin-used", fmtUsd(used) + " / " + fmtUsd(alw)));
    box.appendChild(head);
    box.appendChild(qprog(used / alw * 100, t("quota.credits")));
  } else if (used != null) {
    // used_usd without an allowance still renders — a number, not a bar
    var uhead = el("div", "qwin-head");
    uhead.appendChild(el("span", "qwin-used", t("quota.creditsUsed", { usd: fmtUsd(used) })));
    box.appendChild(uhead);
  }
  if (bal != null) {
    var rem = el("div", "qwin-head");
    rem.appendChild(el("span", "qwin-rem", t("quota.creditsRemain", { usd: fmtUsd(bal) })));
    box.appendChild(rem);
  }
  if (from && until) box.appendChild(el("div", "qwin-reset", t("quota.periodRange", { f: from, u: until })));
  else if (until) box.appendChild(el("div", "qwin-reset", t("quota.periodUntil", { d: until })));
  else if (from) box.appendChild(el("div", "qwin-reset", t("quota.periodFrom", { d: from })));
  return box;
}
// Purchased credits render verbatim — $0.00 is real data, not absence.
function qPurchasedEl(pd) {
  if (!pd || typeof pd !== "object" || numOrNull(pd.balance_usd) == null) return null;
  var box = el("div", "qwin");
  box.appendChild(el("div", "qwin-label", t("quota.purchased")));
  var amt = el("div", "qwin-head");
  amt.appendChild(el("span", "qwin-usd", fmtUsd(pd.balance_usd)));
  box.appendChild(amt);
  return box;
}
function renderNormalized(card, nb, servedAt) {
  var drew = false;
  [qWindowEl(t("quota.winSession"), nb.session, servedAt),
   qWindowEl(t("quota.winWeekly"), nb.weekly, servedAt),
   qCreditsEl(nb.credits),
   qPurchasedEl(nb.purchased)].forEach(function(node) {
    if (node) { card.appendChild(node); drew = true; }
  });
  return drew;
}

/* ---- usage (quota-week window + trailing-7d history) ---- */

// Per-model request-count rows; >5 rows collapse into a "show all" details.
function usageGroupRows(groups) {
  var wrap = el("div", "quse-rows");
  var valid = [];
  var gmax = 0;
  (Array.isArray(groups) ? groups : []).forEach(function(g) {
    if (!g || typeof g !== "object") return;
    var rc = numOrNull(g.request_count);
    if (rc == null) return;
    valid.push(g);
    if (rc > gmax) gmax = rc;
  });
  var extra = null;
  valid.forEach(function(g, i) {
    var rc = numOrNull(g.request_count);
    var name = (typeof g.model === "string" && g.model) ? g.model : "—";
    var row = el("div", "quse-row");
    row.title = name + " — " + plural("quota.reqOne", "quota.reqMany", rc) +
      (numOrNull(g.usage_usd) != null ? " · " + fmtUsd(g.usage_usd) : "");
    row.appendChild(el("span", "quse-model", name));
    // decorative spark-bar — the count + title carry the value
    var mbar = el("div", "qbar");
    mbar.setAttribute("aria-hidden", "true");
    var mfill = el("div", "qbar-fill");
    mfill.style.width = (gmax > 0 ? Math.max(2, rc / gmax * 100) : 0) + "%";
    mbar.appendChild(mfill);
    row.appendChild(mbar);
    row.appendChild(el("span", "quse-val", fmtNum(rc)));
    if (i < 5) {
      wrap.appendChild(row);
    } else {
      if (!extra) {
        extra = el("details", "quse-more");
        var sum = el("summary", "quse-more-sum");
        var chev = el("span", "adv-chev"); chev.innerHTML = ICONS.chevRight;
        sum.appendChild(chev);
        sum.appendChild(el("span", null, t("quota.usageShowAll", { n: valid.length })));
        extra.appendChild(sum);
        wrap.appendChild(extra);
      }
      extra.appendChild(row);
    }
  });
  return valid.length ? wrap : null;
}

// Quota-week window (usage.weekly, derived server-side from resets_at−7d).
// Header + window range are honest about derivation: assumed_start gets a
// quiet caveat, approximate gets the stronger boundary note.
function usageWeeklyBlock(w) {
  if (!w || typeof w !== "object") return null;
  var sec = el("div", "quse");
  var head = el("div", "quse-head");
  head.appendChild(el("span", "qwin-label", t("quota.usageWeeklyTitle")));
  var f = fmtDay(w.from), un = fmtDay(w.until);
  if (f && un) head.appendChild(el("span", "qnote", f + " – " + un));
  else if (un) head.appendChild(el("span", "qnote", un));
  sec.appendChild(head);
  var rows = 0;
  var g = usageGroupRows(w.groups);
  if (g) { sec.appendChild(g); rows++; }
  var rc = numOrNull(w.request_count);
  if (rc != null) { sec.appendChild(qkvRow(t("quota.usageTotal"), fmtNum(rc))); rows++; }
  if (rows && (w.approximate === true || w.assumed_start === true))
    sec.appendChild(el("div", "quse-note qnote",
      t(w.approximate === true ? "quota.usageWeeklyApprox" : "quota.usageWeeklyDerived")));
  return rows ? sec : null;
}

// Trailing-7d history (usage.from/until + per-model groups + day buckets).
// When a quota-week block rendered above it, a quiet note keeps the two
// windows from being read as the same number.
function usageHistoryBlock(u, hasWeekly) {
  var sec = el("div", "quse");
  var head = el("div", "quse-head");
  head.appendChild(el("span", "qwin-label", t("quota.usageTitle")));
  var f = fmtDay(u.from), un = fmtDay(u.until);
  if (f && un) head.appendChild(el("span", "qnote", f + " – " + un));
  else if (un) head.appendChild(el("span", "qnote", un));
  sec.appendChild(head);
  var rows = 0;
  var g = usageGroupRows(u.groups);
  if (g) { sec.appendChild(g); rows++; }
  var buckets = Array.isArray(u.buckets) ? u.buckets : [];
  if (buckets.length) {
    var bmax = 0;
    buckets.forEach(function(b) {
      var c = b && numOrNull(b.request_count);
      if (c != null && c > bmax) bmax = c;
    });
    var strip = el("div", "qbuckets");
    strip.setAttribute("aria-hidden", "true");
    buckets.forEach(function(b) {
      if (!b || typeof b !== "object") return;
      var d = el("div", "qbucket");
      var c = numOrNull(b.request_count) || 0;
      d.style.height = (bmax > 0 && c > 0 ? Math.max(2, Math.round(c / bmax * 8)) : 1) + "px";
      if (!c) d.style.opacity = ".3";
      var day = fmtDayLong(b.from) || String(b.from || "");
      d.title = day + " — " + plural("quota.reqOne", "quota.reqMany", c);
      strip.appendChild(d);
    });
    sec.appendChild(strip);
    rows++;
  }
  var rc = numOrNull(u.request_count);
  if (rc != null) { sec.appendChild(qkvRow(t("quota.usageTotal"), fmtNum(rc))); rows++; }
  if (numOrNull(u.usage_usd) != null) { sec.appendChild(qkvRow(t("quota.usageUsd"), fmtUsd(u.usage_usd))); rows++; }
  if (numOrNull(u.input_tokens) != null) { sec.appendChild(qkvRow(t("quota.tokensIn"), fmtNum(u.input_tokens))); rows++; }
  if (numOrNull(u.output_tokens) != null) { sec.appendChild(qkvRow(t("quota.tokensOut"), fmtNum(u.output_tokens))); rows++; }
  if (!rows) return null;
  if (hasWeekly) sec.appendChild(el("div", "quse-note qnote", t("quota.usageHistoryNote")));
  return sec;
}

function renderUsageSec(card, entry) {
  var u = entry.usage;
  var drew = false;
  if (u && typeof u === "object") {
    var wk = usageWeeklyBlock(u.weekly);
    if (wk) { card.appendChild(wk); drew = true; }
    var hist = usageHistoryBlock(u, !!wk);
    if (hist) { card.appendChild(hist); drew = true; }
  }
  // A usage fetch failure must not mark the whole entry failed — the
  // balance card still renders; the usage error is a quiet line. It still
  // counts as drawn so the card doesn't also print the empty state.
  if (entry.usage_error) {
    card.appendChild(el("div", "err", t("quota.usageFail") + ": " + String(entry.usage_error)));
    drew = true;
  }
  return drew;
}

// Legacy fallback: pre-0.1.6 backends expose flat keys (session_remaining_pct
// etc.) directly. Returns whether anything was drawn.
function renderBalance(card, bal) {
  var pcts = [
    ["session_remaining_pct", t("quota.sessionRemaining")],
    ["weekly_remaining_pct", t("quota.weeklyRemaining")]
  ];
  var drawn = false;
  pcts.forEach(function(pair) {
    var v = bal[pair[0]];
    if (typeof v !== "number") return;
    var pct = v > 1 ? Math.min(100, Math.round(v)) : Math.round(v * 100);
    var row = el("div", "qbar-row");
    row.appendChild(el("span", "qbar-label", pair[1]));
    var bar = el("div", "qbar");
    bar.setAttribute("role", "progressbar");
    bar.setAttribute("aria-valuemin", "0");
    bar.setAttribute("aria-valuemax", "100");
    bar.setAttribute("aria-valuenow", String(pct));
    bar.setAttribute("aria-label", pair[1]);
    var fill = el("div", "qbar-fill" + (pct < 15 ? " low" : pct < 40 ? " mid" : ""));
    fill.style.width = pct + "%";
    bar.appendChild(fill);
    row.appendChild(bar);
    row.appendChild(el("span", "qbar-val", pct + "%"));
    card.appendChild(row);
    drawn = true;
  });
  var shown = { session_remaining_pct: 1, weekly_remaining_pct: 1,
    error: 1, usage_error: 1, usage: 1, normalized: 1 };
  var kv = [];
  Object.keys(bal).forEach(function(k) {
    if (shown[k]) return;
    var v = bal[k];
    if (typeof v === "number" || typeof v === "string" || typeof v === "boolean") {
      var label = k === "balance_amount" ? t("quota.balanceUsd") : k.replace(/_/g, " ");
      var val = (k === "balance_amount" && typeof v === "number") ? "$" + v.toFixed(2) : String(v);
      kv.push([label, val]);
    }
  });
  kv.forEach(function(pair) {
    card.appendChild(qkvRow(pair[0], pair[1]));
    drawn = true;
  });
  return drawn;
}

/* ---- settings ---- */

var setBaseline = null;

function renderSettings(inst, p) {
  clear(p);
  var cat = inst.catalog || {};
  var defs = el("div", "defs");
  [[t("set.id"), inst.id], [t("set.adapter"), adapterLabel(inst.adapter)]].forEach(function(r) {
    var row = el("div", "def-row");
    row.appendChild(el("span", "dt", r[0]));
    row.appendChild(el("span", "dd mono", r[1]));
    defs.appendChild(row);
  });
  p.appendChild(defs);
  p.appendChild(el("p", "hint", t("set.readonlyId")));

  var f1 = field(t("set.baseUrl"), "setBase", inst.base_url || "", "text");
  var f2 = field(t("set.refreshInterval"), "setRefresh", cat.refresh_interval || inst.refresh_interval || "", "text", "5m");
  var inc = (inst.include_models || inst.include || []).join(", ");
  var exc = (inst.exclude_models || inst.exclude || []).join(", ");
  var f3 = field(t("set.include"), "setInclude", inc, "text");
  var f4 = field(t("set.exclude"), "setExclude", exc, "text");
  [f1, f2, f3, f4].forEach(function(f) { p.appendChild(f); });

  var chk = el("label", "check mtb");
  var cb = document.createElement("input");
  cb.type = "checkbox"; cb.id = "setPrivate";
  cb.checked = !!inst.allow_private_upstream;
  chk.appendChild(cb);
  chk.appendChild(document.createTextNode(t("set.private")));
  p.appendChild(chk);
  var warn = el("p", "warn");
  var wic = el("span"); wic.innerHTML = ICONS.warn;
  warn.appendChild(wic); warn.appendChild(document.createTextNode(t("set.privateWarn")));
  p.appendChild(warn);

  var dirty = el("p", "warn hidden");
  dirty.id = "setDirtyMark";
  var dic = el("span", "savedot");
  dirty.appendChild(dic); dirty.appendChild(document.createTextNode(t("set.unsaved")));
  p.appendChild(dirty);

  var save = document.createElement("button");
  save.className = "btn primary mtb"; save.type = "button";
  save.textContent = t("set.save");
  save.disabled = true;
  p.appendChild(save);

  setBaseline = {
    base: inst.base_url || "",
    refresh: cat.refresh_interval || inst.refresh_interval || "",
    inc: inc, exc: exc,
    priv: !!inst.allow_private_upstream
  };
  function isDirty() {
    return $("setBase").value !== setBaseline.base ||
      $("setRefresh").value !== setBaseline.refresh ||
      $("setInclude").value !== setBaseline.inc ||
      $("setExclude").value !== setBaseline.exc ||
      cb.checked !== setBaseline.priv;
  }
  function update() {
    detail.settingsDirty = isDirty();
    save.disabled = !detail.settingsDirty;
    dirty.classList.toggle("hidden", !detail.settingsDirty);
  }
  ["setBase", "setRefresh", "setInclude", "setExclude"].forEach(function(id) {
    $(id).addEventListener("input", update);
  });
  cb.addEventListener("change", update);

  save.addEventListener("click", function() {
    var patch = {};
    var base = $("setBase").value.trim();
    if (base !== setBaseline.base.trim()) patch.base_url = base;
    var refr = $("setRefresh").value.trim();
    if (refr !== setBaseline.refresh.trim()) patch.refresh_interval = refr;
    var incL = csv($("setInclude").value);
    if ($("setInclude").value.trim() !== setBaseline.inc.trim()) patch.models = incL;
    var excL = csv($("setExclude").value);
    if ($("setExclude").value.trim() !== setBaseline.exc.trim()) patch.exclude = excL;
    if (cb.checked !== setBaseline.priv) patch.allow_private_upstream = cb.checked;
    if (base && !/^https?:\/\//i.test(base)) {
      toast(t("add.err.baseUrl"), "err"); return;
    }
    save.disabled = true;
    api("/instances?id=" + encodeURIComponent(inst.id), { method: "PUT", body: JSON.stringify(patch) })
      .then(function() {
        detail.settingsDirty = false;
        toast(t("set.saved"), "ok");
        return load().catch(function(){});
      })
      .catch(function(e) {
        save.disabled = false;
        if (!isAuthErr(e)) toast(e.message, "err");
      });
  });

  var dz = el("div", "danger-zone");
  dz.appendChild(el("div", "dz-title", t("set.danger")));
  dz.appendChild(el("div", "dz-sub", t("set.dangerSub")));
  var acts = el("div", "dz-actions");
  var tog = document.createElement("button");
  tog.className = "btn ghost sm"; tog.type = "button";
  tog.textContent = inst.disabled ? t("set.enable") : t("set.disable");
  tog.addEventListener("click", function() {
    runAction(inst, inst.disabled ? "enable" : "disable");
  });
  var del = document.createElement("button");
  del.className = "btn danger sm"; del.type = "button";
  del.textContent = t("set.delete");
  del.addEventListener("click", function() { runAction(inst, "delete"); });
  acts.appendChild(tog); acts.appendChild(del);
  dz.appendChild(acts);
  p.appendChild(dz);
}

function field(label, id, val, type, ph) {
  var f = el("div", "field");
  var l = document.createElement("label");
  l.className = "lbl"; l.setAttribute("for", id); l.textContent = label;
  var i = document.createElement("input");
  i.className = "input" + (id === "setBase" ? " mono-input" : "");
  i.id = id; i.name = id; i.type = type || "text";
  i.autocomplete = "off"; i.spellcheck = false;
  i.value = val || "";
  if (ph) i.placeholder = ph;
  f.appendChild(l); f.appendChild(i);
  return f;
}

/* ======================================================================
   Routing (hub-level) — virtual model aliases with live fallback state
   ====================================================================== */

// OpenCode export preferences — non-secret (provider prefix + inference URL),
// stored per-tab via sessionStorage like the theme/view prefs: writing host
// localStorage is off-limits (auth binding contract). Never stores credentials.
var OC_PREF_KEY = "ph_oc_pref";
function loadOCPref() {
  try {
    var raw = readStore(OC_PREF_KEY);
    var o = raw ? JSON.parse(raw) : null;
    if (!o || typeof o !== "object") return { provider: "", base: "" };
    return {
      provider: typeof o.provider === "string" ? o.provider : "",
      base: typeof o.base === "string" ? o.base : ""
    };
  } catch (e) { return { provider: "", base: "" }; }
}
function saveOCPref() {
  writeStore(OC_PREF_KEY, JSON.stringify({
    provider: hub.oc.provider, base: hub.oc.base
  }));
}

var hub = {
  view: "providers",      // providers | routing
  routing: null,          // last /routing payload
  routingLoaded: false,
  routingError: null,
  routingBusy: false,
  modelIds: null,         // [{id, providers[]}] from /routing/models
  modelIdsAt: 0,          // Date.now() of last successful fetch (TTL'd)
  modelIdsBusy: false,
  modelDefs: null,        // {modelId: {levels[], zeroAllowed}} from model-definitions
  modelDefsAt: 0,         // Date.now() of last defs sweep (TTL'd)
  modelDefsBusy: false,
  eventsOpen: false,
  pubOpen: {},             // per-alias "Public model ID" disclosure state
  routingSig: null,        // skip list rebuilds when poll data is unchanged
  rtStatus: null,          // extracted routing-relevant /status surface (P04)
  rtStatusBusy: false,
  pubIds: loadPubIds(),    // last known public IDs per alias
  oc: {                    // OpenCode export drawer state
    alias: "",
    provider: "",
    base: "",
    tab: "id",             // id | model | full
    data: null             // last /routing/opencode response (cache)
  },
  ocPref: loadOCPref(),  // persisted provider/base defaults
  // --- usage tab: wipeable view state, rebuilt on each fetch ---
  usageFilter: loadUsageFilter(), // persisted via provider-hub-usage-filter
  usageLoading: false,
  usageErr: null,        // first-load error (empty state with retry)
  usageStale: false,     // refresh failed after data was shown -> .qstale card
  usageCollected: false, // true once real data rendered; enables qstale path
  usageStatus: null,
  usageSummary: null,
  usageTimeseries: null,
  usageVirtualModels: null,
  usageModels: null,
  usageReqRows: [],
  usageReqCursor: null,  // next_cursor; null = exhausted or first page pending
  usageReqMoreLoading: false,
  usageReqMoreLoaded: false, // true once "load more" appended a page
  usageChartMetric: "total",
  usageModelSort: { key: "total_tokens", dir: -1 },
  usageModelSearch: "",
  usageVmOpen: {},       // expanded virtual-model cards, keyed by model id
  usageModelOpen: {},    // expanded actual-model rows, keyed model+provider
  usageReqOpen: {},      // expanded request rows, keyed by request id
  usageSig: null,        // skip list rebuilds when poll data is unchanged
  usageFilterSig: null,  // filter bar rebuild only when options change
  usageExporting: false
};
var usagePollTimer = null;
var USAGE_POLL_MS = 30000; // poll only while tab active + document visible
function loadUsageFilter() {
  var def = {
    range: "7d", from: "", to: "",
    virtual_model: "", target_model: "", provider: "", status: "",
    timezone: ""
  };
  try {
    var raw = sessionStorage.getItem("provider-hub-usage-filter");
    var o = raw ? JSON.parse(raw) : null;
    if (!o || typeof o !== "object" || Array.isArray(o)) return def;
    for (var k in def) {
      if (typeof o[k] === "string") def[k] = o[k];
    }
    return def;
  } catch (e) { return def; }
}
function saveUsageFilter() {
  try { sessionStorage.setItem("provider-hub-usage-filter", JSON.stringify(hub.usageFilter)); } catch (e) {}
}
// sessionStorage cache (per tab — auth binding contract allows it): the
// server clears public_ids while routing is paused, so a page opened while
// paused would otherwise fall back to the "smart/<alias>" template.
function loadPubIds() {
  try {
    var raw = sessionStorage.getItem("provider-hub-pubids");
    var o = raw ? JSON.parse(raw) : null;
    return (o && typeof o === "object" && !Array.isArray(o)) ? o : {};
  } catch (e) { return {}; }
}
function savePubIds() {
  try { sessionStorage.setItem("provider-hub-pubids", JSON.stringify(hub.pubIds)); } catch (e) {}
}
var routePollTimer = null;
var RT_POLL_MS = 5000;
var RT_MODELS_TTL_MS = 30000;

function renderHubTabs() {
  var tabs = $("hubTabs");
  if (!tabs) return;
  var kids = tabs.querySelectorAll(".tab");
  for (var i = 0; i < kids.length; i++) {
    var v = kids[i].id.replace(/^hubtab-/, "");
    var sel = hub.view === v;
    kids[i].setAttribute("aria-selected", sel ? "true" : "false");
    if (sel) kids[i].setAttribute("aria-current", "page");
    else kids[i].removeAttribute("aria-current");
    kids[i].tabIndex = sel ? 0 : -1;
  }
}
function selectHubView(v, focusTab) {
  if (v !== "routing" && v !== "usage") v = "providers";
  var leaving = hub.view;
  hub.view = v;
  writeStore("provider-hub-tab", v);
  renderHubTabs();
  $("viewProviders").classList.toggle("hidden", v !== "providers");
  $("viewRouting").classList.toggle("hidden", v !== "routing");
  $("viewUsage").classList.toggle("hidden", v !== "usage");
  if (v === "routing") {
    stopUsagePoll();
    if (!hub.routingLoaded && !hub.routingBusy) fetchRouting(true);
    startRoutePoll();
    renderRouting();
  } else if (v === "usage") {
    stopRoutePoll();
    if (!hub.usageCollected && !hub.usageLoading) fetchUsageAll(false);
    startUsagePoll();
    renderUsage();
  } else {
    stopRoutePoll();
    stopUsagePoll();
  }
  if (focusTab && leaving !== v) {
    var b = $("hubtab-" + v); if (b) b.focus();
  }
}

// Live-state poll — 5s while the routing view is active. Silent refresh:
// a transient failure keeps the last view; the error line only shows when
// there is no data at all.
function startRoutePoll() {
  stopRoutePoll();
  routePollTimer = setInterval(rtTick, RT_POLL_MS);
}
function stopRoutePoll() {
  if (routePollTimer) { clearInterval(routePollTimer); routePollTimer = null; }
}
function rtTick() {
  if (hub.view !== "routing" || !app.authed) { stopRoutePoll(); return; }
  if (menuEl) return; // keep an open overflow menu anchored — poll next tick
  fetchRouting(true);
  fetchRouteStatus();
}

/* ---------- routing sync status surface (P04) ----------
   GET /routing/status is the slim routing-only payload: routing.record
   (state+reason+published), the sync worker flag, overlay durability,
   per-provider native-catalog state and bare instance ids — WITHOUT the
   per-instance views, so the 5s poll never triggers host.auth.list scans
   or per-key upstream quota RPCs (P04-R M1). The full /status stays the
   source for the other tabs. The fetch rides the routing poll cadence
   (5s, never faster): it is kicked in parallel with every fetchRouting
   call and guarded against overlap. */
function fetchRouteStatus() {
  if (!app.authed || hub.rtStatusBusy) return;
  hub.rtStatusBusy = true;
  api("/routing/status").then(function(st) {
    hub.rtStatusBusy = false;
    hub.rtStatus = rtStatusExtract(st || {});
    // Deferred while a routing menu is open: a sig-changing rebuild would
    // destroy the anchor and close the menu right after the user's click
    // (closeMenu applies the deferred render when the menu closes).
    if (hub.view === "routing" && !menuEl) renderRouting();
  }).catch(function(e) {
    hub.rtStatusBusy = false;
    if (isAuthErr(e)) { stopRoutePoll(); return; }
    // Silent: the strip simply keeps the last snapshot — it is advisory.
  });
}

// Extract only the routing-relevant branches of the (slim) status payload
// and normalize them into plain scalars/arrays so the view signature
// compares cheaply and missing branches stay distinguishable from empty
// ones. `instances` arrives as a bare id list on /routing/status (and as
// full view objects on the legacy /status shape) — both normalize to
// instIds for native/custom target classification.
function rtStatusExtract(st) {
  var routing = st && st.routing && typeof st.routing === "object" ? st.routing : null;
  var rec = routing && routing.record && typeof routing.record === "object"
    ? routing.record : null;
  var instIds = [];
  var instRaw = st && st.instances;
  if (Array.isArray(instRaw)) {
    instRaw.forEach(function(it) {
      var id = typeof it === "string" ? it : (it && typeof it === "object" ? it.id : "");
      if (typeof id === "string" && id) instIds.push(id);
    });
  }
  var out = {
    instIds: instIds,
    record: rec ? {
      state: typeof rec.state === "string" ? rec.state : "",
      reason: typeof rec.reason === "string" ? rec.reason : "",
      published: Array.isArray(rec.published)
        ? rec.published.filter(function(a) { return typeof a === "string"; }) : [],
      file: typeof rec.file === "string" ? rec.file : ""
    } : null,
    sync: st && st.sync && typeof st.sync === "object" ? {
      pending: !!st.sync.pending,
      lastError: typeof st.sync.last_error === "string" ? st.sync.last_error : ""
    } : { pending: false, lastError: "" },
    overlay: st && st.overlay && typeof st.overlay === "object" ? {
      state: typeof st.overlay.state === "string" ? st.overlay.state : "",
      unconfirmed: !!st.overlay.unconfirmed,
      lastPersistError: typeof st.overlay.last_persist_error === "string"
        ? st.overlay.last_persist_error : ""
    } : { state: "", unconfirmed: false, lastPersistError: "" },
    catalog: {}
  };
  var cat = st && st.catalog_native && typeof st.catalog_native === "object"
    ? st.catalog_native : null;
  if (cat) {
    Object.keys(cat).forEach(function(p) {
      var c = cat[p];
      if (!c || typeof c !== "object") return;
      out.catalog[p] = {
        state: typeof c.state === "string" ? c.state : "",
        models: typeof c.models === "number" ? c.models : 0,
        error: typeof c.error === "string" ? c.error : ""
      };
    });
  }
  return out;
}

// Independent mode inference: the backend only surfaces routing.record when
// independent is ON or a record was previously seen. The true OFF signal is
// reason==="independent_off" — state==="disabled" ALSO occurs while
// independent is ON but every alias is disabled (the record converges to
// disabled with an empty reason), so keying on state alone would show the
// "bật independent" banner to users who already enabled it (P04-R L1). A
// missing record object means OFF with no record history (fresh install).
function rtIndependentOn(s) {
  if (!s || !s.record) return false;
  if (s.record.reason === "independent_off") return false;
  return true;
}

// Native catalog lookup for one routing target: the provider pin wins; an
// unpinned "prov/model" id derives the key from its leading segment — the
// exact derivation NativeProviders applies on the backend, including the
// instance-id exclusion (a pin/segment naming a configured instance is a
// custom target, never native). Instance ids come from the slim status
// payload's bare id list (fresh every poll), falling back to the last full
// /status snapshot only while it has not landed yet. Returns null for
// targets that carry no native signal.
function rtNativeKeyOf(tgt) {
  if (!tgt || typeof tgt !== "object") return null;
  var inst = {};
  // instIds is authoritative once present — an EMPTY list means "zero
  // configured instances" and must not fall back to a stale /status
  // snapshot; only a missing field (pre-first-poll) falls back.
  var ids = (hub.rtStatus && hub.rtStatus.instIds) || null;
  if (ids === null) {
    var list = (app.status && app.status.instances) || [];
    ids = [];
    for (var i = 0; i < list.length; i++) {
      if (list[i] && list[i].id) ids.push(String(list[i].id));
    }
  }
  for (var j = 0; j < ids.length; j++) inst[ids[j]] = true;
  var pin = String(tgt.provider || "").trim();
  if (pin && pin !== "provider-hub") {
    return inst[pin] ? null : pin.toLowerCase();
  }
  var model = String(tgt.model || "").trim();
  var slash = model.indexOf("/");
  if (slash > 0) {
    var seg = model.slice(0, slash);
    // Backend parity (P04-R L2): nativeProviderSet rejects a target when
    // the model is "smart/..." OR contains "/smart/" at ANY position —
    // not just a leading "smart" segment.
    if (seg.toLowerCase() === "smart" ||
        model.toLowerCase().indexOf("/smart/") !== -1) return null;
    if (seg === "provider-hub") return null;
    if (inst[seg]) return null;
    return seg.toLowerCase();
  }
  return null;
}

// Metadata-load verdict for one target, or null when nothing is pending:
// kind wait (fetching/pending/never-fetched) | error (fetch failed) |
// empty (no credential) | unsupported. Only fires while the target's own
// reasoning state reports missing metadata — a resolved target needs no
// explanation.
function rtNativeWait(tgt) {
  var s = hub.rtStatus;
  var state = String(tgt && tgt.reasoning_state || "").trim();
  if (state !== "missing_data" && state !== "") return null;
  var key = rtNativeKeyOf(tgt);
  if (!key) return null;
  var c = s && s.catalog && s.catalog[key];
  if (!c) return { key: key, kind: "wait", label: t("rt.sync.catalog.loading") };
  switch (c.state) {
    case "ok":
      return null;
    case "fetching":
    case "pending":
      return { key: key, kind: "wait", label: t("rt.sync.catalog." + c.state) };
    case "empty-no-credential":
      return { key: key, kind: "empty", label: t("rt.sync.catalog.empty-no-credential") };
    case "unsupported-callback":
      return { key: key, kind: "unsupported", label: t("rt.sync.catalog.unsupported-callback") };
    case "error-timeout":
    case "error-rpc":
      // With last-known-good data the backend resolves the target anyway —
      // reaching here means there is no data, so the error explains the gap.
      return { key: key, kind: "error",
        label: t("rt.sync.catalog." + c.state) + (c.error ? " — " + c.error : "") };
    default:
      return null;
  }
}

// API-SHAPE: verify — landed shape: GET /routing → {enabled,
// virtual_models:[{alias,display_name,enabled,targets(cooldown_until /
// failures / probing embedded),public_ids[],recent_events[]}], stream_reads,
// recent}. Contract said public_id / top-level recent_events — tolerated.
function fetchRouting(silent) {
  if (hub.routingBusy) return;
  hub.routingBusy = true;
  if (!silent) { hub.routingError = null; renderRouting(); }
  api("/routing").then(function(r) {
    hub.routingBusy = false;
    hub.routing = r || {};
    // Server clears public_ids while routing is paused; keep the last known
    // real IDs so cards still show/copy "<instance>/smart/<alias>" (the IDs
    // themselves don't change when routing is paused — only serving stops).
    var vms = routingAliases(hub.routing);
    for (var i = 0; i < vms.length; i++) {
      var vm = vms[i], alias = vm && String(vm.alias || "");
      var ids = vm && Array.isArray(vm.public_ids) ? vm.public_ids.filter(Boolean) : [];
      if (ids.length) hub.pubIds[alias] = ids;
      else if (alias && hub.pubIds[alias] && hub.pubIds[alias].length)
        vm.public_ids = hub.pubIds[alias];
    }
    savePubIds();
    hub.routingLoaded = true;
    hub.routingError = null;
    fetchRouteModels();
    // Deferred while a menu is open — see fetchRouteStatus.
    if (hub.view === "routing" && !menuEl) renderRouting();
  }).catch(function(e) {
    hub.routingBusy = false;
    if (isAuthErr(e)) { stopRoutePoll(); return; }
    hub.routingError = e && e.message ? String(e.message) : t("rt.fetchFail");
    if (hub.view === "routing" && !menuEl) renderRouting();
  });
  // The status surface rides the same cadence — silent + advisory, never
  // faster than the routing poll itself.
  fetchRouteStatus();
}

// API-SHAPE: verified contract — GET /routing/models →
// {models:[{id,providers[]}]}: union of every credential's models on the
// host, smart/ ids already excluded, sorted. The server caches ~15-30s;
// client-side TTL keeps a drawer open from refetching and a failure applies
// the same TTL as a backoff so a broken endpoint is not hammered.
function fetchRouteModels() {
  if (hub.modelIdsBusy) return;
  if (hub.modelIdsAt && Date.now() - hub.modelIdsAt < RT_MODELS_TTL_MS) return;
  if (!app.authed) return;
  hub.modelIdsBusy = true;
  api("/routing/models").then(function(r) {
    hub.modelIdsBusy = false;
    hub.modelIdsAt = Date.now();
    var raw = r && (Array.isArray(r) ? r : r.models);
    if (!Array.isArray(raw)) return;
    var out = [], seen = {};
    raw.forEach(function(m) {
      var id = m && typeof m === "object" ? String(m.id || "") : String(m || "");
      if (!id || seen[id]) return;
      seen[id] = 1;
      var provs = m && Array.isArray(m.providers)
        ? m.providers.filter(function(p) { return typeof p === "string" && p; })
        : [];
      out.push({ id: id, providers: provs });
    });
    out.sort(function(a, b) { return a.id < b.id ? -1 : a.id > b.id ? 1 : 0; });
    hub.modelIds = out;
    fetchRouteModelDefs();
    if (routeDrawerOpen()) { rtResetDatalists(); rtRefreshProvRows(); rtRefreshReasonRows(); }
  }).catch(function(e) {
    hub.modelIdsBusy = false;
    // Same TTL as a backoff — keep the last good list when it exists.
    hub.modelIdsAt = Date.now();
    if (isAuthErr(e)) return;
  });
}

// API-SHAPE: verified on host v8.0.35 + v8.1.4 — GET
// /v8/management/routing/model-definitions/<channel> →
// {channel, models:[{id, thinking?:{zero_allowed,dynamic_allowed,levels[]}}]}.
// channel == a provider id from /routing/models. Definitions make the
// reasoning dropdown model-aware: only the levels a model really supports.
// A provider that fails is skipped; everything else still lands, and models
// without thinking levels stay on the generic fallback list.
function fetchRouteModelDefs() {
  if (hub.modelDefsBusy) return;
  if (hub.modelDefsAt && Date.now() - hub.modelDefsAt < RT_MODELS_TTL_MS) return;
  if (!app.authed) return;
  var provs = [], seen = {};
  (hub.modelIds || []).forEach(function(m) {
    (m.providers || []).forEach(function(p) {
      p = String(p || "").trim();
      if (!p || seen[p]) return;
      seen[p] = 1; provs.push(p);
    });
  });
  if (!provs.length) return; // candidate models not loaded yet — retried on arrival
  hub.modelDefsBusy = true;
  var jobs = provs.map(function(p) {
    return apiHost("/routing/model-definitions/" + encodeURIComponent(p))
      .catch(function() { return null; });
  });
  Promise.all(jobs).then(function(results) {
    hub.modelDefsBusy = false;
    hub.modelDefsAt = Date.now();
    // Start from the last good map: one failing provider keeps its previous
    // levels (stale-while-error) instead of dropping its models to generic.
    var map = {};
    var old = hub.modelDefs || {};
    Object.keys(old).forEach(function(k) { map[k] = old[k]; });
    results.forEach(function(r) {
      var models = r && (Array.isArray(r) ? r : r.models);
      if (!Array.isArray(models)) return;
      models.forEach(function(m) {
        if (!m || typeof m !== "object" || !m.id) return;
        var th = m.thinking;
        if (!th || typeof th !== "object" || !Array.isArray(th.levels)) return;
        var levels = [];
        th.levels.forEach(function(lv) {
          lv = String(lv || "").trim();
          if (lv && levels.indexOf(lv) < 0) levels.push(lv);
        });
        if (!levels.length) return; // no level info → generic fallback
        map[String(m.id)] = {
          levels: levels,
          zeroAllowed: th.zero_allowed === true
        };
      });
    });
    hub.modelDefs = map;
    if (routeDrawerOpen()) rtRefreshReasonRows();
  }).catch(function() {
    hub.modelDefsBusy = false;
    // Same TTL as a backoff — keep the last good map when it exists.
    hub.modelDefsAt = Date.now();
  });
}
function routeDrawerOpen() {
  var d = $("routeDrawer");
  return !!(d && d.getAttribute("aria-hidden") === "false");
}

// API-SHAPE: verify — landed shape is the array virtual_models:[{alias,…}];
// the config-map {alias:{…}} and the status-surface "models" key are
// tolerated fallbacks.
function routingAliases(rt) {
  var raw = rt && (rt.virtual_models || rt.models);
  var out = [];
  if (Array.isArray(raw)) {
    raw.forEach(function(vm) {
      if (vm && typeof vm === "object") out.push(vm);
    });
  } else if (raw && typeof raw === "object") {
    Object.keys(raw).sort().forEach(function(alias) {
      var vm = raw[alias] || {};
      out.push({
        alias: alias,
        public_id: vm.public_id,
        public_ids: vm.public_ids,
        canonical_id: vm.canonical_id,
        display_name: vm.display_name,
        context_policy: vm.context_policy,
        context_window: vm.context_window,
        output_budget: vm.output_budget,
        max_output: vm.max_output,
        context_source: vm.context_source,
        max_output_source: vm.max_output_source,
        enabled: vm.enabled != null ? vm.enabled : !vm.disabled,
        targets: vm.targets,
        state: vm.state
      });
    });
  }
  return out;
}
// API-SHAPE: verify — landed shape is top-level "recent" (contract said
// recent_events); per-alias views also embed recent_events.
function routingEvents(rt) {
  var ev = rt && (rt.recent_events || rt.recent);
  return Array.isArray(ev) ? ev.slice(0, 50) : [];
}

// --- context metadata labels/formatting (Adaptive Context Routing) ---
// The server reports provenance as runtime/catalog/spec/override/unknown;
// the UI reads runtime as Verified and override as Manual.
function rtPolicyKey(v) {
  var s = String(v == null ? "" : v).trim().toLowerCase();
  return (s === "safe" || s === "adaptive" || s === "custom") ? s : "";
}
// Capability policy (independent gate from context): legacy|safe|adaptive.
// "" means "not reported" — older backends omit it and the card shows no badge.
function rtCapPolicyKey(v) {
  var s = String(v == null ? "" : v).trim().toLowerCase();
  return (s === "legacy" || s === "safe" || s === "adaptive") ? s : "";
}
function rtCapPolicyName(v) {
  var s = rtCapPolicyKey(v);
  if (s === "safe") return t("rt.cap.nameSafe");
  if (s === "adaptive") return t("rt.cap.nameAdaptive");
  return t("rt.cap.nameLegacy");
}
function rtPolicyName(v) {
  var s = rtPolicyKey(v);
  if (s === "safe") return t("rt.ctx.nameSafe");
  if (s === "adaptive") return t("rt.ctx.nameAdaptive");
  if (s === "custom") return t("rt.ctx.nameCustom");
  return t("rt.ctx.nameLegacy");
}
function rtSourceKey(v) {
  var s = String(v == null ? "" : v).trim().toLowerCase();
  if (s === "runtime" || s === "verified") return "verified";
  if (s === "catalog") return "catalog";
  if (s === "spec") return "spec";
  if (s === "override" || s === "manual") return "manual";
  return "unknown";
}
function rtSourceLabel(v) { return t("rt.ctxSrc." + rtSourceKey(v)); }
// 262144 → "262K", 1000000 → "1M", 64000 → "64K"; full values stay in titles.
function rtCompactTokens(v) {
  var n = Number(v);
  if (!isFinite(n) || n <= 0) return t("rt.ctx.unknownValue");
  var loc = LANG === "vi" ? "vi-VN" : "en-US";
  var render = function(x, suffix) {
    var digits = x >= 100 ? 0 : 1;
    var s;
    try { s = x.toLocaleString(loc, { maximumFractionDigits: digits }); }
    catch (e) { s = String(Math.round(x * 10) / 10); }
    return s + suffix;
  };
  if (n >= 999500) return render(n / 1000000, "M");
  if (n >= 1000) return render(n / 1000, "K");
  return String(Math.round(n));
}
function rtHasContextMeta(o) {
  return !!o && (Number(o.context_window) > 0 || Number(o.max_output) > 0);
}
function rtAdvertisedLabel(vm) {
  var ctx = rtCompactTokens(vm && vm.context_window) + " " + t("rt.ctx.contextUnit");
  var out = rtCompactTokens(vm && vm.max_output) + " " + t("rt.ctx.outputUnit");
  return t("rt.ctx.advertised", { ctx: ctx, out: out });
}
function rtAdvertisedTitle(vm) {
  var ctx = vm && Number(vm.context_window) > 0 ? fmtNum(vm.context_window) : t("rt.ctx.unknownValue");
  var out = vm && Number(vm.max_output) > 0 ? fmtNum(vm.max_output) : t("rt.ctx.unknownValue");
  return t("rt.ctx.advertisedTitle", {
    ctx: ctx + " (" + rtSourceLabel(vm && vm.context_source) + ")",
    out: out + " (" + rtSourceLabel(vm && vm.max_output_source) + ")"
  });
}
function rtParsePositiveInt(raw) {
  var s = String(raw == null ? "" : raw).trim();
  if (!/^\d+$/.test(s)) return 0;
  var n = parseInt(s, 10);
  return isFinite(n) && n > 0 ? n : 0;
}
// Only an override-backed value belongs in the override input. Resolved
// values from runtime/catalog/spec must never round-trip as a new override.
function rtTargetOverride(tgt, kind) {
  if (!tgt) return 0;
  var src = kind === "context" ? tgt.context_source : tgt.max_output_source;
  if (rtSourceKey(src) !== "manual") return 0;
  var n = Number(kind === "context" ? tgt.context_window : tgt.max_output);
  return isFinite(n) && n > 0 ? Math.floor(n) : 0;
}
function rtResolvedTargetField(tgt, row, kind) {
  var input = row ? row.querySelector(kind === "context" ? ".rt-f-ctxwin" : ".rt-f-maxout") : null;
  var typed = input ? rtParsePositiveInt(input.value) : 0;
  if (typed > 0) return { value: typed, source: "manual" };
  var src = rtSourceKey(kind === "context" ? tgt.context_source : tgt.max_output_source);
  // A cleared manual override resolves from unknown until the save returns
  // fresh /routing metadata; do not present the stale value as current.
  if (src === "manual") return { value: 0, source: "unknown" };
  var n = Number(kind === "context" ? tgt.context_window : tgt.max_output);
  return { value: isFinite(n) && n > 0 ? n : 0, source: src };
}
function rtRenderTargetMeta(line, tgt, row) {
  if (!line) return;
  clear(line);
  line.appendChild(el("span", null, t("rt.ctx.resolved") + ":"));
  var fields = [
    { f: rtResolvedTargetField(tgt, row, "context"), unit: "rt.ctx.contextUnit" },
    { f: rtResolvedTargetField(tgt, row, "output"), unit: "rt.ctx.outputUnit" }
  ];
  // One compact chip per field: "Source · 262K context" — chip edges keep
  // the source↔value pairing unambiguous without another divider.
  fields.forEach(function(item) {
    var v = item.f.value > 0 ? rtCompactTokens(item.f.value) : t("rt.ctx.unknownValue");
    var chip = el("span", "rt-prov",
      rtSourceLabel(item.f.source) + " · " + v + " " + t(item.unit));
    chip.title = rtSourceLabel(item.f.source) + " · " +
      (item.f.value > 0 ? fmtNum(item.f.value) : t("rt.ctx.unknownValue"));
    line.appendChild(chip);
  });
}
function rtShortRequestId(v) {
  var s = String(v == null ? "" : v);
  if (!s) return "";
  return s.length > 12 ? s.slice(0, 10) + "…" : s;
}
// Localized label for a skip bucket (context|output + capability skips
// vision|audio|tools and quota|cooldown|error). "" when the value is not a
// known bucket — callers fall back to the raw string.
function rtEvSkipLabel(v) {
  var s = String(v == null ? "" : v).trim().toLowerCase();
  if (!s) return "";
  if (s === "ctx") s = "context"; // alias for the legacy bucket name
  var k = "rt.evSkip." + s;
  return (I18N[LANG][k] || I18N.en[k]) ? t(k) : "";
}
function rtEvStats(ev, full) {
  var out = [];
  var push = function(n, compact, key) {
    if (!isFinite(n) || n <= 0) return;
    out.push(full ? t(key, { v: fmtNum(n) }) : compact + " " + rtCompactTokens(n));
  };
  push(Number(ev && ev.input_tokens), "E", "rt.evStatsInput");
  push(Number(ev && ev.output_budget), "O", "rt.evStatsOutput");
  push(Number(ev && ev.context_limit), "C", "rt.evStatsContext");
  return out.join(" · ");
}

// Upstream errors arrive as prose with an embedded JSON blob:
//   '... stream error: {"message":"insufficient_quota: ...","type":"..."}'
// Never show the raw object. Pull `.message` (also nested error.message /
// detail), squeeze whitespace, and keep the raw string for title/tooltip.
// Unparseable JSON -> a short generic summary; plain prose -> one line,
// truncated for the row with the full text still in title.
function jsonErrMessage(raw) {
  var start = raw.indexOf("{"), end = raw.lastIndexOf("}");
  if (start >= 0 && end > start) {
    try {
      var o = JSON.parse(raw.slice(start, end + 1));
      var m = "";
      if (o && typeof o === "object") {
        if (typeof o.message === "string") m = o.message;
        else if (typeof o.detail === "string") m = o.detail;
        else if (typeof o.error === "string") m = o.error;
        else if (o.error && typeof o.error === "object" &&
                 typeof o.error.message === "string") m = o.error.message;
      }
      if (m) return m;
    } catch (e) { /* fall through to the quoted-message regex */ }
  }
  var q = /"message"\s*:\s*"((?:[^"\\]|\\.)*)"/.exec(raw);
  if (q) {
    try { return JSON.parse('"' + q[1] + '"'); } catch (e2) { return q[1]; }
  }
  return "";
}
function humanizeReason(raw) {
  var s = String(raw == null ? "" : raw).replace(/\s+/g, " ").trim();
  if (!s) return { text: "", raw: "" };
  var msg = jsonErrMessage(s);
  if (msg) return { text: msg.trim(), raw: s };
  // JSON without a message (or an empty object) must not leak braces.
  if (s.indexOf("{") >= 0) return { text: t("rt.reasonUnknown"), raw: s };
  var short = s.length > 180 ? s.slice(0, 177).replace(/[ ,;:]+$/, "") + "…" : s;
  return { text: short, raw: s };
}

function targetStateOf(tgt, vmState) {
  var st = tgt && tgt.state;
  if (st && typeof st === "object") return st;
  // Embedded fields (the /status surface nests them on the target itself).
  if (tgt && (tgt.cooldown_until || tgt.probing || tgt.failures))
    return { cooldown_until: tgt.cooldown_until, probing: tgt.probing,
      failures: tgt.failures };
  return null;
}
// Live-state resolution: the landed shape embeds cooldown_until / probing /
// failures on the target itself (router.Status). A separate "state" map
// (contract) is still consulted first — keyed "provider|model" /
// "provider\x00model" / model / index.
function liveTargetState(tgt, i, vm, rt) {
  var maps = [];
  if (vm && vm.state) maps.push(vm.state);
  if (rt && rt.state) maps.push(rt.state);
  var model = tgt && tgt.model ? String(tgt.model) : "";
  var prov = tgt && tgt.provider ? String(tgt.provider) : "";
  for (var m = 0; m < maps.length; m++) {
    var map = maps[m];
    if (!map || typeof map !== "object") continue;
    if (Array.isArray(map)) {
      var s = targetStateOf(map[i], null);
      if (s) return s;
      continue;
    }
    var keys = prov
      ? [prov + "|" + model, prov + "" + model, prov + "/" + model, model, String(i)]
      : [model, String(i)];
    for (var k = 0; k < keys.length; k++) {
      var st = map[keys[k]];
      if (st && typeof st === "object") return st;
    }
    // A nested {"targets":[…]} sub-map.
    if (Array.isArray(map.targets)) {
      var s2 = targetStateOf(map.targets[i], null);
      if (s2) return s2;
    }
  }
  return targetStateOf(tgt, null);
}
function stateNum(v) {
  var n = Number(v);
  return (isFinite(n) && n > 0) ? Math.floor(n) : 0;
}
// JSON.stringify is a stable signature here (plain API payloads); if it ever
// throws, a time-based fallback still lets the view rebuild rather than
// silently freezing on a stale signature.
function viewSig(obj) {
  try { return JSON.stringify(obj); } catch (e) { return "sig" + Date.now(); }
}
// Focus preservation across poll-driven rebuilds: remember the focused
// element by data-fid (routing controls) or by card id + class (provider
// cards/list rows) and restore to the rebuilt counterpart.
function captureFocusToken(root) {
  var a = document.activeElement;
  if (!a || a === document.body || !root.contains(a)) return null;
  var fid = a.getAttribute ? a.getAttribute("data-fid") : null;
  var inst = a.closest ? a.closest("[data-inst]") : null;
  var cls = a.className && typeof a.className === "string" ? a.className : "";
  return { fid: fid || null,
    inst: inst ? inst.getAttribute("data-inst") : null, cls: cls };
}
function restoreFocusToken(root, tk) {
  if (!tk) return;
  var n = null;
  if (tk.fid) {
    n = root.querySelector('[data-fid="' + tk.fid.replace(/"/g, "") + '"]');
  }
  if (!n && tk.inst) {
    var scope = root.querySelector(
      '[data-inst="' + tk.inst.replace(/"/g, "") + '"]');
    if (scope) {
      var cls = (tk.cls || "").split(/\s+/).filter(Boolean);
      n = cls.length ? scope.querySelector("." + cls[0]) : scope;
    }
  }
  if (n && n.focus) {
    try { n.focus({ preventScroll: true }); }
    catch (e) { try { n.focus(); } catch (e2) {} }
  }
}

/* Derivation + rendering of the routing sync surface (P04): a compact
   4-stage strip (Saved → Syncing → Published → Targets ready) plus at most
   one attention banner carrying the concrete reason and remediation.
   States derive from /status only — routing.record (state+reason), the
   sync worker flags, overlay durability and the native-catalog states. */
function rtSyncSurface(rt, aliases) {
  var s = hub.rtStatus;
  if (!s || !aliases.length) return null;
  var rec = s.record;
  var independent = rtIndependentOn(s);
  var routingOn = rt.enabled !== false;
  var anyEnabled = aliases.some(function(vm) { return vm && vm.enabled !== false; });

  // --- stage verdicts: done | active | warn | off ---
  var overlayBad = s.overlay.unconfirmed || !!s.overlay.lastPersistError;
  var savedSt = overlayBad ? "warn" : "done";

  var syncSt = "off", pubSt = "off";
  if (independent) {
    if (rec && rec.state === "synced") syncSt = "done";
    else if (rec && (rec.state === "conflict" || rec.reason === "save_failed")) syncSt = "warn";
    else syncSt = "active";
    if (!routingOn || !anyEnabled) pubSt = "off";
    else if (rec && rec.state === "synced" && rec.published.length) pubSt = "done";
    else pubSt = "active";
  }

  // Targets-ready: scan enabled targets for metadata gaps and classify
  // them — waiting on native metadata (fetching/pending/never fetched) is
  // a transient "active", a gap with no pending load is a real "warn".
  var anyWait = false, anyMissing = false;
  aliases.forEach(function(vm) {
    if (!vm || vm.enabled === false) return;
    (Array.isArray(vm.targets) ? vm.targets : []).forEach(function(tgt) {
      if (!tgt || tgt.enabled === false) return;
      var st = String(tgt.reasoning_state || "").trim();
      if (st !== "missing_data" && st !== "") return;
      if (rtNativeWait(tgt)) anyWait = true;
      else anyMissing = true;
    });
  });
  var readySt = anyWait ? "active" : anyMissing ? "warn" : "done";

  // --- strip ---
  var strip = el("div", "rt-sync");
  strip.setAttribute("role", "status");
  var cells = [
    { key: "saved", st: savedSt,
      title: t(overlayBad ? "rt.sync.step.saved.titleDirty" : "rt.sync.step.saved.title") },
    { key: "syncing", st: syncSt,
      title: t(syncSt === "active" ? "rt.sync.step.syncing.titleActive" : "rt.sync.step.syncing.title") },
    { key: "published", st: pubSt, title: t("rt.sync.step.published.title") },
    { key: "ready", st: readySt,
      title: t(readySt === "active" ? "rt.sync.step.ready.titleLoading" : "rt.sync.step.ready.title") }
  ];
  cells.forEach(function(c, i) {
    if (i) {
      var sep = el("span", "rt-sync-sep"); sep.innerHTML = ICONS.chevRight;
      strip.appendChild(sep);
    }
    var cell = el("span", "rt-sync-cell rt-sync-" + c.st);
    cell.appendChild(el("span", "rt-sync-dot"));
    cell.appendChild(document.createTextNode(
      c.st === "off" ? t("rt.sync.step." + c.key) + " —" : t("rt.sync.step." + c.key)));
    cell.title = c.title;
    strip.appendChild(cell);
  });

  // --- attention banner: first matching problem wins; severity picks the
  // tone (warn = action needed soon, info = transient or guidance). ---
  var sel = null;
  function pick(kind, key, detail) { if (!sel) sel = { kind: kind, key: key, detail: detail }; }
  var reason = rec ? String(rec.reason || "") : "";
  if (rec && rec.state === "conflict") pick("warn", "conflict", rec.file || "");
  if (rec && rec.state === "pending" && reason === "save_failed") pick("warn", "saveFailed", "");
  if (s.overlay.state === "corrupt" || s.overlay.state === "read_error" ||
      s.overlay.state === "missing") pick("warn", "overlayCorrupt", "");
  if (overlayBad) pick("warn", "persistUnconfirmed", s.overlay.lastPersistError);
  if (rec && rec.state === "pending" && reason === "auth_dir_unknown") pick("info", "authDir", "");
  if (rec && rec.state === "pending" && reason === "secret_unbound") pick("info", "secretUnbound", "");
  if (s.sync.lastError) pick("warn", "syncError", s.sync.lastError);
  if (independent && rec && rec.state === "pending" && !sel) {
    pick("info", s.sync.pending ? "syncing" : "notSynced", "");
  } else if (independent && s.sync.pending && !sel) {
    pick("info", "syncing", "");
  }
  if (!independent) pick("info", "independentOff", "");

  var banner = null;
  if (sel) {
    banner = el("div", "rt-note rt-note-" + sel.kind);
    banner.setAttribute("role", "status");
    var ic = el("span", "rt-note-ic");
    ic.innerHTML = sel.kind === "warn" ? ICONS.warn : ICONS.info;
    banner.appendChild(ic);
    var txt = el("div", "rt-note-txt");
    var head = el("div", "rt-note-title", t("rt.sync.banner." + sel.key));
    txt.appendChild(head);
    var body = el("div", "rt-note-body", t("rt.sync.banner." + sel.key + "Body"));
    txt.appendChild(body);
    if (sel.detail) {
      var det = el("div", "rt-note-detail", String(sel.detail));
      det.title = String(sel.detail);
      txt.appendChild(det);
    }
    banner.appendChild(txt);
  }
  return { strip: strip, banner: banner };
}

function renderRouting() {
  if (hub.view !== "routing") return;
  var p = $("rtBody");
  if (!p) return;
  p.setAttribute("aria-busy", !hub.routingLoaded ? "true" : "false");
  renderRouteSummary();
  // After a re-auth the poll is dead and routingLoaded was reset — the
  // first paint after load() must re-arm the fetch itself.
  if (!hub.routingLoaded && !hub.routingBusy && !hub.routingError && app.authed) {
    fetchRouting(true);
    startRoutePoll();
  }
  var rt = hub.routing || {};
  var aliases = routingAliases(rt);
  // Poll data is often identical between ticks (5s cadence): rebuilding the
  // DOM would drop focus/hover and re-announce. Skip when the rendered state
  // did not change; the minute bucket lets a cooldown countdown refresh
  // without a new event. Language/view are part of the signature.
  var sig = viewSig({
    lang: LANG, loaded: hub.routingLoaded, busy: hub.routingBusy,
    err: hub.routingError, rt: rt, sts: hub.rtStatus,
    min: Math.floor(Date.now() / 60000)
  });
  if (sig === hub.routingSig && p.childNodes.length) return;
  hub.routingSig = sig;
  var tk = captureFocusToken(p);
  if (menuEl && p.contains(menuAnchor)) { closeMenu({ fromRender: true }); tk = captureFocusToken(p); }
  clear(p);

  // --- Header: master switch + count + refresh ---
  var top = el("div", "rt-top");
  var togWrap = el("div", "rt-toggle");
  var tog = el("label", "tswitch");
  var tcb = document.createElement("input");
  tcb.type = "checkbox";
  tcb.checked = !!rt.enabled;
  tcb.disabled = hub.routingBusy && !hub.routingLoaded;
  tcb.setAttribute("aria-label", t("rt.enabled"));
  tcb.setAttribute("data-fid", "rt-master");
  tcb.addEventListener("change", function() {
    var want = tcb.checked;
    tcb.disabled = true;
    api("/routing", { method: "PUT", body: JSON.stringify({ enabled: want }) })
      .then(function() {
        toast(t(want ? "rt.enabledOk" : "rt.disabledOk"), "ok");
        fetchRouting(true);
      })
      .catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); fetchRouting(true); });
  });
  tog.appendChild(tcb);
  tog.appendChild(el("span", "tsw"));
  tog.appendChild(document.createTextNode(t("rt.enabled")));
  togWrap.appendChild(tog);
  togWrap.appendChild(el("div", "rt-toggle-sub", t("rt.smartSub")));
  top.appendChild(togWrap);
  top.appendChild(el("span", "rt-count muted",
    plural("rt.aliasesOne", "rt.aliasesMany", aliases.length)));
  var ref = document.createElement("button");
  ref.className = "btn icon"; ref.type = "button";
  ref.innerHTML = ICONS.refresh;
  ref.setAttribute("aria-label", t("rt.refresh"));
  ref.setAttribute("title", t("rt.refresh"));
  ref.setAttribute("data-fid", "rt-refresh");
  ref.addEventListener("click", function() {
    ref.classList.add("spin-ic");
    var done = function() { ref.classList.remove("spin-ic"); };
    if (hub.routingBusy) { done(); return; }
    hub.routingBusy = true;
    api("/routing").then(function(r) {
      hub.routingBusy = false; hub.routing = r || {};
      hub.routingLoaded = true; hub.routingError = null;
      renderRouting();
    }).catch(function(e) {
      hub.routingBusy = false;
      if (!isAuthErr(e)) {
        hub.routingError = e && e.message ? String(e.message) : t("rt.fetchFail");
        renderRouting();
      }
    }).then(done);
  });
  top.appendChild(ref);
  p.appendChild(top);

  // Master switch off is a page-level state: alias config is untouched but
  // nothing is served. Say so, and let aliasCard render Paused (not Active).
  if (rt.enabled === false) {
    var offNote = el("div", "rt-master-off");
    offNote.setAttribute("role", "status");
    var offIc = el("span"); offIc.innerHTML = ICONS.warn;
    offNote.appendChild(offIc);
    offNote.appendChild(el("span", null, t("rt.masterOff")));
    p.appendChild(offNote);
  }

  // --- Sync status surface (P04): the 4-stage strip plus, when something
  // needs attention, one banner with the reason and concrete remediation.
  // Everything is derived from the /status poll — no extra host calls.
  var syncSurf = rtSyncSurface(rt, aliases);
  if (syncSurf) {
    p.appendChild(syncSurf.strip);
    if (syncSurf.banner) p.appendChild(syncSurf.banner);
  }

  // --- Body states ---
  if (!hub.routingLoaded) {
    var sk = el("div", "rt-skel");
    sk.appendChild(skeletonCards(2));
    p.appendChild(sk);
    restoreFocusToken(p, tk);
    return;
  }
  if (hub.routingError && !aliases.length) {
    p.appendChild(emptyState("warn", t("rt.fetchFail"), hub.routingError,
      t("rt.retry"), function() { hub.routingError = null; fetchRouting(false); }));
    restoreFocusToken(p, tk);
    return;
  }
  if (hub.routingError) {
    var stale = el("div", "qstale");
    var sic2 = el("span", "qstale-ic"); sic2.innerHTML = ICONS.warn;
    stale.appendChild(sic2);
    var stxt = el("div", "qstale-txt");
    stxt.appendChild(el("span", null, t("rt.fetchFail")));
    stxt.appendChild(el("div", "muted", String(hub.routingError)));
    stale.appendChild(stxt);
    p.appendChild(stale);
  }
  if (!aliases.length) {
    p.appendChild(emptyState("route", t("rt.empty.title"), t("rt.empty.sub"),
      t("rt.empty.cta"), function() { openRouteCreate(); }));
    restoreFocusToken(p, tk);
    return;
  }
  aliases.forEach(function(vm) { p.appendChild(aliasCard(vm, rt)); });
  p.appendChild(eventsSection(rt));
  restoreFocusToken(p, tk);
}

// Last recorded event for one alias+target — the cooldown "reason" the
// status surface does not carry itself.
function rtLastEventFor(rt, alias, target) {
  var evs = routingEvents(rt);
  var model = target && target.model ? String(target.model) : "";
  var prov = target && target.provider ? String(target.provider) : "";
  for (var i = evs.length - 1; i >= 0; i--) {
    var ev = evs[i] || {};
    if (ev.alias !== alias) continue;
    var et = String(ev.target || "");
    if (et === model || (prov && et === prov + "/" + model) ||
        (model && et.slice(-model.length - 1) === "/" + model) ||
        (model && et === model)) return ev;
  }
  return null;
}

// Per-target live badge — always dot + text (never color-only):
// disabled | cooldown(+countdown) | quota | recovering | failures | available.
function rtTargetPill(st, now) {
  if (!st || typeof st !== "object") {
    return statusPill({ cls: "ok", label: t("rt.state.healthy") });
  }
  if (!Object.keys(st).length) {
    return statusPill({ cls: "stale", label: t("rt.state.unknown") });
  }
  var fails = stateNum(st.failures);
  var until = st.cooldown_until ? Date.parse(st.cooldown_until) : NaN;
  var inCool = !isNaN(until) && until > now;
  if (st.probing) return statusPill({ cls: "stale", label: t("rt.state.probing") });
  if (inCool) return statusPill({ cls: "bad",
    label: t("rt.state.cooldown", { t: fmtCountdown(until - now) }) });
  if (fails > 0) return statusPill({ cls: "stale",
    label: t("rt.state.failures", { n: fails }) });
  return statusPill({ cls: "ok", label: t("rt.state.healthy") });
}

function rtAliasMenu(anchor, vm) {
  if (menuEl && menuAnchor === anchor) { closeMenu(); return; }
  closeMenu();
  var m = el("div", "menu");
  m.setAttribute("role", "menu");
  m.appendChild(menuItem("route", t("rt.edit"), false, function() { openRouteEdit(vm); }));
  m.appendChild(menuItem("code", t("rt.ocExport"), false, function() { openOCExport(vm); }));
  m.appendChild(el("div", "menu-sep"));
  m.appendChild(menuItem("trash", t("rt.delete"), true, function() { deleteAlias(vm); }));
  showMenu(m, anchor);
}

function deleteAlias(vm) {
  var alias = String(vm.alias || "");
  openConfirm({
    title: t("rt.delTitle"),
    text: t("rt.delText", { alias: alias }),
    danger: true, dangerText: t("rt.delBtn"),
    onConfirm: function() {
      // DELETE takes the alias via ?alias= or a {"alias":…} body.
      api("/routing/aliases", { method: "DELETE",
        body: JSON.stringify({ alias: alias }) })
        .then(function() {
          delete hub.pubIds[alias];
          delete hub.pubOpen[alias];
          savePubIds();
          toast(t("rt.deleted", { alias: alias }), "ok");
          fetchRouting(true);
        })
        .catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); });
    }
  });
}

/* Virtual-model card = the alias + its ordered fallback chain: name row
   (icon · alias · display name · status · enable switch · copy · overflow),
   then numbered target rows joined by a dashed connector, then the public
   id inside a <details> so multi-instance cards stay short. */
function aliasCard(vm, rt) {
  var alias = String(vm.alias || "");
  var vmOff = vm.enabled === false;
  var routingOff = !!(rt && rt.enabled === false);
  // Master switch off: an enabled alias is paused by the page switch —
  // the card dims and its pill says Paused instead of claiming Active.
  var paused = !vmOff && routingOff;
  var card = el("div",
    "rt-card" + (vmOff ? " rt-off" : paused ? " rt-paused" : ""));
  card.setAttribute("data-alias", alias);

  var pubIds = Array.isArray(vm.public_ids) ? vm.public_ids : [];
  // The canonical "smart/<alias>" id is THE public identity — the only one
  // rendered (older backends only send public_id/public_ids — tolerated).
  var pub = (typeof vm.canonical_id === "string" && vm.canonical_id)
    ? vm.canonical_id
    : ((typeof vm.public_id === "string" && vm.public_id)
      ? vm.public_id : (pubIds[0] || "smart/" + alias));

  var head = el("div", "rt-card-head");
  var ic = el("span", "rt-card-ic"); ic.innerHTML = ICONS.route;
  head.appendChild(ic);
  var main = el("div", "rt-card-main");
  var nameRow = el("div", "rt-card-name");
  nameRow.appendChild(el("span", "rt-alias", "smart/" + (alias || "—")));
  if (vm.display_name) nameRow.appendChild(el("span", "rt-dname", String(vm.display_name)));
  nameRow.appendChild(statusPill(vmOff
    ? { cls: "bad", label: t("rt.state.disabled") }
    : paused
    ? { cls: "paused", label: t("rt.state.paused") }
    : { cls: "ok", label: t("rt.state.active") }));
  main.appendChild(nameRow);
  var targets = Array.isArray(vm.targets) ? vm.targets : [];
  var nEnabled = targets.filter(function(tg) { return !tg || tg.enabled !== false; }).length;
  main.appendChild(el("div", "rt-card-sub",
    t("rt.usage", { id: pub, e: nEnabled, n: targets.length })));
  // Context policy + advertised window/output (Adaptive Context Routing):
  // a compact meta row under the usage line — no extra columns. Legacy
  // aliases announce "no context gate" and carry no advertised values.
  var policy = rtPolicyKey(vm.context_policy);
  var ctxMeta = el("div", "rt-cmeta");
  var policyBadge = el("span", "badge soft",
    policy === "" ? t("rt.ctx.legacyBadge") : rtPolicyName(policy));
  policyBadge.title = t("rt.ctx.policyTitle", { p: rtPolicyName(policy) });
  ctxMeta.appendChild(policyBadge);
  if (policy !== "") {
    var adv = el("span", "chip-id", rtAdvertisedLabel(vm));
    adv.title = rtAdvertisedTitle(vm);
    ctxMeta.appendChild(adv);
  }
  // Reasoning mode (Auto/Fixed/Legacy) + shared-level chips. Absent fields
  // mean an older backend — nothing renders then.
  var rbInfo = rtReasonBadgeInfo(vm);
  if (rbInfo) {
    var rb = el("span", rbInfo.cls, rbInfo.label);
    rb.title = rbInfo.title;
    ctxMeta.appendChild(rb);
    if (rbInfo.mode === "fixed" && vm.fixed_effort) {
      var fx = rtReasonLevelChip(String(vm.fixed_effort), { fixed: true });
      ctxMeta.appendChild(fx);
    } else {
      var rState = vm.reasoning && typeof vm.reasoning === "object"
        ? rtReasonStateKey(vm.reasoning.state) : "";
      var sharedLvls = rtReasonLevelsShared(vm);
      if (rState === "ok" && sharedLvls.length) {
        var lvWrap = el("span", "rt-lvls");
        sharedLvls.forEach(function(lv) {
          lvWrap.appendChild(rtReasonLevelChip(lv));
        });
        ctxMeta.appendChild(lvWrap);
      } else if (rState && rState !== "ok") {
        // Non-ok states surface the reason instead of a level list — the
        // admin sees WHY the intersection collapsed without opening the
        // drawer. Warning tone, full text in the tooltip.
        var st = el("span", "badge soft rt-rbadge rt-rbadge-warn",
          rtReasonStateLabel(vm.reasoning));
        st.title = rtReasonStateTitle(vm.reasoning);
        ctxMeta.appendChild(st);
      }
    }
    // Legacy mode with live per-target overrides: warn that levels are not
    // shared (spec §4 — the warning must be visible on the card). Auto/Fixed
    // modes make overrides inert, which the form warns about instead.
    if (rbInfo.mode === "legacy") {
      var hasOvr = targets.some(function(tg) {
        return tg && typeof tg.reasoning === "string" &&
          tg.reasoning.trim() !== "";
      });
      if (hasOvr) {
        var lw = el("span", "badge soft rt-rbadge rt-rbadge-warn",
          t("rt.reason.perTargetWarn"));
        lw.title = t("rt.reason.legacyTitle");
        ctxMeta.appendChild(lw);
      }
    }
    // Alias-level reasoning warnings from the API ride the same row.
    var rw = Array.isArray(vm.reasoning_warnings)
      ? vm.reasoning_warnings.filter(function(w) {
          return typeof w === "string" && w.trim() !== "";
        }) : [];
    rw.forEach(function(w) {
      var wc = el("span", "chip-id rt-lvl rt-lvl-out", w);
      wc.title = w;
      ctxMeta.appendChild(wc);
    });
  }
  // Cold start / native metadata pending: the alias may sit in missing_data
  // for minutes after boot. Explain WHY instead of leaving "missing
  // metadata" unexplained — one note line listing the providers still
  // loading, or in error (empty-no-credential/fetch failure).
  if (!vmOff) {
    var waitKeys = {}, errKeys = {};
    targets.forEach(function(tgt) {
      if (!tgt || tgt.enabled === false) return;
      var w = rtNativeWait(tgt);
      if (!w) return;
      if (w.kind === "error" || w.kind === "empty") errKeys[w.key] = 1;
      else if (w.kind === "wait") waitKeys[w.key] = 1;
    });
    var waitList = Object.keys(waitKeys).sort().join(", ");
    var errList = Object.keys(errKeys).sort().join(", ");
    if (errList) {
      var mw = el("div", "rt-metawait rt-metawait-err");
      var mwIc = el("span", "rt-note-ic"); mwIc.innerHTML = ICONS.warn;
      mw.appendChild(mwIc);
      mw.appendChild(el("span", null, t("rt.sync.metaWaitErr", { providers: errList })));
      ctxMeta.appendChild(mw);
    } else if (waitList) {
      var mw2 = el("div", "rt-metawait");
      var mwIc2 = el("span", "rt-note-ic"); mwIc2.innerHTML = ICONS.info;
      mw2.appendChild(mwIc2);
      mw2.appendChild(el("span", null, t("rt.sync.metaWait", { providers: waitList })));
      ctxMeta.appendChild(mw2);
    }
  }
  // Capability policy is a separate gate (legacy|safe|adaptive). Older
  // backends omit it — then the whole badge disappears instead of
  // advertising an assumed "legacy".
  var capPolicy = rtCapPolicyKey(vm.capability_policy);
  if (capPolicy !== "") {
    var capBadge = el("span", "badge soft", t("rt.cap." + capPolicy));
    capBadge.title = t("rt.cap.policyTitle", { p: rtCapPolicyName(capPolicy) });
    ctxMeta.appendChild(capBadge);
  }
  // Advertised input modalities (text/image/audio) — informational, no
  // gate claim; an empty list stays hidden on legacy payloads.
  var mods = Array.isArray(vm.input_modalities)
    ? vm.input_modalities.filter(function(m) {
        return typeof m === "string" && m.trim() !== "";
      }) : [];
  if (mods.length) {
    var modsChip = el("span", "chip-id", t("rt.inputMods", { list: mods.join(", ") }));
    modsChip.title = modsChip.textContent;
    ctxMeta.appendChild(modsChip);
  }
  main.appendChild(ctxMeta);
  head.appendChild(main);

  var acts = el("div", "rt-card-actions");
  // Enable switch — optimistic with rollback on error. When the master
  // switch is off this stays editable config (not a served-state claim).
  var tog = el("label", "tswitch");
  var tin = document.createElement("input");
  tin.type = "checkbox"; tin.checked = !vmOff;
  tin.setAttribute("aria-label", t("rt.aliasToggle"));
  tin.setAttribute("data-fid", "rt-tog-" + alias);
  tog.appendChild(tin); tog.appendChild(el("span", "tsw"));
  tin.addEventListener("change", function() {
    var want = tin.checked;
    tin.disabled = true;
    api("/routing/aliases", { method: "PUT",
      body: JSON.stringify({ alias: alias, enabled: want }) })
      .then(function() {
        toast(t(want ? "rt.aliasEnabled" : "rt.aliasDisabled", { alias: alias }), "ok");
        fetchRouting(true);
      })
      .catch(function(e) {
        tin.checked = !want;             // rollback
        tin.disabled = false;
        if (!isAuthErr(e)) toast(e.message, "err");
      });
  });
  acts.appendChild(tog);

  var cp = document.createElement("button");
  cp.className = "btn icon copy-btn"; cp.type = "button";
  cp.innerHTML = ICONS.copy;
  cp.setAttribute("aria-label", t("rt.copyId"));
  cp.setAttribute("title", t("rt.copyId"));
  cp.setAttribute("data-fid", "rt-copy-" + alias);
  cp.addEventListener("click", function() {
    copyText(pub, function() {
      cp.innerHTML = ICONS.check; cp.classList.add("copied");
      announce(t("models.copied") + ": " + pub);
      setTimeout(function() { cp.innerHTML = ICONS.copy; cp.classList.remove("copied"); }, 1500);
    });
  });
  acts.appendChild(cp);

  // OpenCode export — the same qualified id lives in the drawer's preview;
  // this button only opens it (no copy on click itself).
  var ocb = document.createElement("button");
  ocb.className = "btn icon"; ocb.type = "button";
  ocb.innerHTML = ICONS.code;
  ocb.setAttribute("aria-label", t("rt.ocExport"));
  ocb.setAttribute("title", t("rt.ocExport"));
  ocb.setAttribute("data-fid", "rt-oc-" + alias);
  ocb.addEventListener("click", function(e) {
    e.stopPropagation();
    openOCExport(vm);
  });
  acts.appendChild(ocb);

  var ov = document.createElement("button");
  ov.className = "btn icon"; ov.type = "button";
  ov.innerHTML = ICONS.dots;
  ov.setAttribute("aria-label", t("card.menu"));
  ov.setAttribute("aria-haspopup", "menu");
  ov.setAttribute("aria-expanded", "false");
  ov.setAttribute("data-fid", "rt-menu-" + alias);
  ov.addEventListener("click", function(e) {
    e.stopPropagation();
    rtAliasMenu(ov, vm);
  });
  acts.appendChild(ov);
  head.appendChild(acts);
  card.appendChild(head);

  // --- priority chain: ordered targets with a connector line ---
  var now = Date.now();
  var chain = el("div", "rt-chain");
  if (!targets.length) chain.appendChild(el("div", "rt-chain-empty", t("rt.chainEmpty")));
  targets.forEach(function(tgt, i) {
    tgt = tgt || {};
    var tOff = tgt.enabled === false;
    var row = el("div", "rt-chain-row" + (tOff ? " rt-off" : ""));
    row.appendChild(el("span", "rt-prio", String(i + 1)));
    var cn = el("div", "rt-cname");
    cn.appendChild(el("span", "rt-cmodel", String(tgt.model || "—")));
    var meta = el("span", "rt-cmeta");
    meta.appendChild(el("span", "rt-role",
      t(i === 0 ? "rt.role.primary" : "rt.role.fallback")));
    if (tgt.provider) meta.appendChild(el("span", "rt-prov", rtProvName(String(tgt.provider))));
    if (tgt.reasoning) meta.appendChild(el("span", "chip-id", String(tgt.reasoning)));
    // This target's own reasoning levels — absent on old backends. Levels
    // outside the shared intersection are dimmed+struck so the admin sees
    // which level each target costs; "?" marks missing metadata.
    var tgtLvls = rtReasonTargetLevels(tgt, vm);
    if (tgtLvls) meta.appendChild(tgtLvls);
    // Resolved context metadata stays factual per target (no eligibility
    // claim). Legacy aliases have no gate, so only advertise it on gated
    // policies where the value actually drives routing.
    if (policy !== "" && rtHasContextMeta(tgt)) {
      var tmeta = el("span", "chip-id", rtAdvertisedLabel(tgt));
      tmeta.title = rtAdvertisedTitle(tgt);
      meta.appendChild(tmeta);
    }
    cn.appendChild(meta);
    row.appendChild(cn);
    var stBox = el("span", "rt-cstatus");
    if (tOff) {
      stBox.appendChild(statusPill({ cls: "bad", label: t("rt.state.disabled") }));
    } else {
      var st = liveTargetState(tgt, i, vm, rt);
      var lev = rtLastEventFor(rt, alias, tgt);
      var reason = lev && lev.reason ? String(lev.reason) : "";
      var until = st && st.cooldown_until ? Date.parse(st.cooldown_until) : NaN;
      var inCool = st && st.probing ? true : (!isNaN(until) && until > now);
      if (inCool && reason.toLowerCase().indexOf("quota") !== -1) {
        stBox.appendChild(statusPill({ cls: "bad", label: t("rt.state.quota") }));
      } else {
        stBox.appendChild(rtTargetPill(st, now));
      }
      var hrc = humanizeReason(reason);
      var showReason = inCool || stateNum(st && st.failures) > 0;
      if (showReason && hrc.text) {
        var rl = el("span", "rt-creason", t("rt.reason") + ": " + hrc.text);
        rl.title = hrc.raw || hrc.text;
        stBox.appendChild(rl);
      }
    }
    row.appendChild(stBox);
    chain.appendChild(row);
  });
  card.appendChild(chain);

  // --- public id: the canonical id is the only public identity — one
  // copyable row, no count and no compatibility list. Open state survives
  // poll rebuilds (same as the events disclosure). ---
  // Routing paused: the server clears the published ids, so keep the empty
  // hint instead of advertising a canonical id that is not being served.
  var published = (typeof vm.canonical_id === "string" && vm.canonical_id) || pubIds.length > 0;
  var pubDet = el("details", "adv rt-pub");
  if (hub.pubOpen[alias]) pubDet.setAttribute("open", "");
  pubDet.addEventListener("toggle", function() { hub.pubOpen[alias] = pubDet.open; });
  var pubSum = el("summary", "adv-sum");
  pubSum.setAttribute("data-fid", "rt-pub-" + alias);
  var pubChev = el("span", "adv-chev"); pubChev.innerHTML = ICONS.chevRight;
  pubSum.appendChild(pubChev);
  pubSum.appendChild(el("span", null, t("rt.publicIds")));
  pubDet.appendChild(pubSum);
  var pubBody = el("div", "adv-body");
  if (!published) {
    pubBody.appendChild(el("p", "muted", t("rt.noPublicIds")));
  } else {
    pubBody.appendChild(rtPubRow(pub, "rt-copy-" + alias));
  }
  pubDet.appendChild(pubBody);
  card.appendChild(pubDet);
  return card;
}

// One copyable public-id row (canonical id only).
function rtPubRow(id, fid) {
  var prow = el("div", "rt-pub-row");
  prow.appendChild(el("span", "rt-pub-id", String(id)));
  var pb = document.createElement("button");
  pb.className = "btn icon copy-btn"; pb.type = "button";
  if (fid) pb.setAttribute("data-fid", fid);
  pb.innerHTML = ICONS.copy;
  pb.setAttribute("aria-label", t("rt.copyId"));
  pb.setAttribute("title", t("rt.copyId"));
  pb.addEventListener("click", function() {
    copyText(String(id), function() {
      pb.innerHTML = ICONS.check; pb.classList.add("copied");
      announce(t("models.copied") + ": " + id);
      setTimeout(function() { pb.innerHTML = ICONS.copy; pb.classList.remove("copied"); }, 1500);
    });
  });
  prow.appendChild(pb);
  return prow;
}

function rtProvName(id) {
  var list = (app.status && app.status.instances) || [];
  for (var i = 0; i < list.length; i++) {
    if (list[i] && list[i].id === id) return list[i].display_name || list[i].id;
  }
  return id;
}

/* Recent routing events — grid rows (TIME / ALIAS / TARGET / EVENT /
   STATUS / REASON) collapsing to compact 3-line rows on phones; reason
   clamps with the full text on title. Lives in a disclosure. */
// Known event names get a localized label; unknown values stay raw (tech
// detail, never invented). The raw status code stays in the row title.
function evEventLabel(v) {
  var s = String(v || "").trim();
  if (!s) return "—";
  var k = "rt.evName." + s.toLowerCase();
  return (I18N[LANG][k] || I18N.en[k]) ? t(k) : s;
}
function evStatusInfo(ev) {
  var raw = String((ev && ev.status) || "").trim();
  var s = raw.toLowerCase();
  var name = String((ev && ev.event) || "").trim().toLowerCase();
  // A context skip is a decision, not an upstream failure: show "Skipped"
  // instead of the generic Unknown that an empty status would imply.
  if (name === "ctx_skip" || name === "ctx_overflow_skip")
    return { cls: "stale", label: t("rt.evSkipped"), raw: raw };
  if (!s) {
    if (name === "selected")
      return { cls: "ok", label: t("rt.evSelected"), raw: "" };
    return { cls: "stale", label: t("rt.evUnknown"), raw: "" };
  }
  if (s === "ok" || s === "success" || s === "stream" || /^2\d\d$/.test(s))
    return { cls: "ok", label: t("rt.evOk"), raw: raw };
  if (s === "fallback" || s === "warn" || s === "warning" || s === "429")
    return { cls: "stale", label: t("rt.evWarn"), raw: raw };
  return { cls: "bad", label: t("rt.evError"), raw: raw };
}

function eventsSection(rt) {
  var evs = routingEvents(rt);
  var det = el("details", "adv rt-events");
  if (hub.eventsOpen) det.setAttribute("open", "");
  det.addEventListener("toggle", function() { hub.eventsOpen = det.open; });
  var sum = el("summary", "adv-sum");
  sum.setAttribute("data-fid", "rt-events");
  var chev = el("span", "adv-chev"); chev.innerHTML = ICONS.chevRight;
  sum.appendChild(chev);
  sum.appendChild(el("span", null, t("rt.events") + " (" + evs.length + ")"));
  det.appendChild(sum);
  var body = el("div", "adv-body");
  if (!evs.length) {
    body.appendChild(el("p", "muted", t("rt.evEmpty")));
  } else {
    // The payload is a bounded recent-events list, not paginated history —
    // say so instead of faking a history screen.
    body.appendChild(el("p", "rt-events-note", t("rt.evRecentOnly", { n: evs.length })));
    var wrap = el("div", "rt-scroll");
    var grid = el("div", "rt-evgrid");
    var headRow = el("div", "evhead");
    ["rt.evTime", "rt.evAlias", "rt.evTarget", "rt.evEvent", "rt.evStatus", "rt.evReason"]
      .forEach(function(k) { headRow.appendChild(el("span", null, t(k))); });
    grid.appendChild(headRow);
    evs.forEach(function(ev) {
      ev = ev || {};
      var row = el("div", "evrow");
      var stInfo = evStatusInfo(ev);
      var st = el("span", "ev-status " + stInfo.cls);
      st.appendChild(el("span", "dot " + stInfo.cls));
      st.appendChild(document.createTextNode(stInfo.label));
      if (stInfo.raw) st.title = stInfo.raw;
      // Request-scoped fields land on the existing six columns: a shortened
      // request id on time, E/O/C stats + skip reason appended to the reason
      // cell (full values and decision stay in the titles). Legacy events
      // carry none of these fields and render exactly as before.
      var compactStats = rtEvStats(ev, false);
      var fullStats = rtEvStats(ev, true);
      var skipLabel = rtEvSkipLabel(ev.skip_reason) || String(ev.skip_reason || "");
      var h = humanizeReason(ev.reason);
      // A ctx_skip records the same bucket in reason AND skip_reason — the
      // bucket is localized, then "Skip reason: X" is only appended when it
      // adds information (reason and bucket differ).
      var baseReason = rtEvSkipLabel(ev.reason) || h.text;
      var reasonParts = [];
      if (baseReason) reasonParts.push(baseReason);
      if (compactStats) reasonParts.push(compactStats);
      if (skipLabel && skipLabel !== baseReason)
        reasonParts.push(t("rt.evSkip") + ": " + skipLabel);
      var reasonText = reasonParts.length ? reasonParts.join(" · ") : "—";
      var reason = el("span", "ev-r", reasonText);
      var reasonTitle = [];
      if (h.raw) reasonTitle.push(h.raw);
      if (fullStats) reasonTitle.push(fullStats);
      if (ev.decision) reasonTitle.push(t("rt.evDecision") + ": " + evEventLabel(ev.decision));
      if (skipLabel) reasonTitle.push(t("rt.evSkip") + ": " + skipLabel);
      if (reasonTitle.length) reason.title = reasonTitle.join(" · ");
      var evLabel = evEventLabel(ev.event);
      // Decision stays in the tooltip: appending it to the nowrap event
      // track would widen the grid on localized labels.
      var eventCell = el("span", "ev-event", evLabel);
      var eventTitle = [];
      if (ev.decision) eventTitle.push(t("rt.evDecision") + ": " + evEventLabel(ev.decision));
      if (skipLabel) eventTitle.push(t("rt.evSkip") + ": " + skipLabel);
      if (eventTitle.length) eventCell.title = eventTitle.join(" · ");
      var flow = el("span", "ev-flow");
      flow.appendChild(el("span", "mono", ev.alias || "—"));
      flow.appendChild(el("span", "ev-flow-arrow", " → "));
      flow.appendChild(el("span", "mono", ev.target || "—"));
      // The event column is redundant when its label already equals the
      // status ("… · Success" next to a Success dot) — keep it only for
      // meaningful transitions like fallback/cooldown/probe.
      if (evLabel !== "—" && evLabel !== stInfo.label)
        flow.appendChild(el("span", "ev-flow-ev", " · " + evLabel));
      // On phones the reason cell clamps to one line — the merged flow line
      // carries the compact request stats and skip reason instead.
      if (compactStats)
        flow.appendChild(el("span", "ev-flow-ev", " · " + compactStats));
      if (skipLabel)
        flow.appendChild(el("span", "ev-flow-ev",
          " · " + t("rt.evSkip") + ": " + skipLabel));
      var timeCell = el("span", "ev-time", relTime(ev.ts));
      if (ev.request_id) {
        timeCell.appendChild(el("span", "muted", " #" + rtShortRequestId(ev.request_id)));
        timeCell.title = t("rt.evRequestId") + ": " + ev.request_id;
      }
      row.appendChild(timeCell);
      row.appendChild(el("span", "mono ev-alias", ev.alias || "—"));
      row.appendChild(el("span", "mono ev-target", ev.target || "—"));
      row.appendChild(eventCell);
      row.appendChild(st);
      row.appendChild(reason);
      row.appendChild(flow);
      grid.appendChild(row);
    });
    wrap.appendChild(grid);
    body.appendChild(wrap);
  }
  det.appendChild(body);
  return det;
}

/* ---- virtual model create/edit drawer ---- */

var routeState = { mode: "create", alias: null, dirty: false, submitting: false };
var RT_REASONING = ["", "none", "low", "high", "max"]; // generic fallback list

// Context-policy fields: Custom is the only policy with extra inputs. Their
// values are kept while hidden (no surprise loss on a misclick), but the
// submit always sends context_window (0 off Custom, clearing a stale pair)
// and omits output_budget off Custom so a stored default budget survives.
function rtSyncCtxPolicy() {
  var sel = $("rContextPolicy");
  var custom = rtPolicyKey(sel && sel.value) === "custom";
  var wrap = $("rCtxCustom");
  if (wrap) wrap.classList.toggle("hidden", !custom);
  return custom;
}
function rtResetCtxErrors() {
  var win = $("rContextWindow"), out = $("rOutputBudget");
  var winErr = $("rContextWindowErr"), outErr = $("rOutputBudgetErr");
  if (win && winErr) fieldErr(win, winErr, null);
  if (out && outErr) fieldErr(out, outErr, null);
}
function rtCtxFormValues() {
  var sel = $("rContextPolicy");
  var policy = rtPolicyKey(sel && sel.value);
  var winEl = $("rContextWindow"), outEl = $("rOutputBudget");
  var winErr = $("rContextWindowErr"), outErr = $("rOutputBudgetErr");
  var win = rtParsePositiveInt(winEl && winEl.value);
  var out = rtParsePositiveInt(outEl && outEl.value);
  var ok = true, bad = null;
  if (policy === "custom") {
    // Client-side structural check mirrors config.BuildRouting: both values
    // positive and window >= budget. Service-layer "≤ chain" errors still
    // come back through the route alert like every other backend message.
    if (!win) {
      fieldErr(winEl, winErr, t("rt.err.ctxPositive")); bad = winEl; ok = false;
    } else fieldErr(winEl, winErr, null);
    if (!out) {
      fieldErr(outEl, outErr, t("rt.err.ctxPositive"));
      if (!bad) bad = outEl;
      ok = false;
    } else fieldErr(outEl, outErr, null);
    if (win && out && win < out) {
      fieldErr(winEl, winErr, t("rt.err.ctxWindowLtBudget"));
      if (!bad) bad = winEl;
      ok = false;
    }
  } else {
    rtResetCtxErrors();
    win = 0; out = 0;
  }
  return { policy: policy, window: win, budget: out, ok: ok, bad: bad };
}
// One row error line serves model + context overrides: rtRowIssue finds the
// first invalid field (model required, overrides positive-or-empty) and
// rtRefreshRowErr repaints the shared .rt-row-err so re-editing any field
// never loses another field's message.
function rtRowIssue(rowEl) {
  var model = rowEl.querySelector(".rt-f-model");
  var cw = rowEl.querySelector(".rt-f-ctxwin");
  var mo = rowEl.querySelector(".rt-f-maxout");
  if (model && !model.value.trim())
    return { input: model, msg: t("rt.err.modelField") };
  if (cw && cw.value.trim() && !rtParsePositiveInt(cw.value))
    return { input: cw, msg: t("rt.err.ctxOverridePositive") };
  if (mo && mo.value.trim() && !rtParsePositiveInt(mo.value))
    return { input: mo, msg: t("rt.err.ctxOverridePositive") };
  return null;
}
function rtRefreshRowErr(rowEl) {
  var err = rowEl.querySelector(".rt-row-err");
  if (!err) return null;
  var issue = rtRowIssue(rowEl);
  if (issue) { fieldErr(issue.input, err, issue.msg); return issue; }
  var fs = rowEl.querySelectorAll(".rt-f-model, .rt-f-ctxwin, .rt-f-maxout");
  for (var i = 0; i < fs.length; i++) fieldErr(fs[i], err, null);
  return null;
}

// Levels for the reasoning dropdown of a row: the model's declared
// thinking.levels when definitions were fetched for its provider channel —
// plus "none" appended when zero_allowed and the catalog forgot it.
// Models with no thinking info (undeclared or defs unreachable) keep the
// generic list so a valid effort can still be typed via datalist/select.
function rtReasonLevelsFor(id) {
  var def = id && hub.modelDefs ? hub.modelDefs[id] : null;
  if (!def || !def.levels || !def.levels.length) return RT_REASONING.slice(1);
  var levels = def.levels.slice();
  if (def.zeroAllowed && levels.indexOf("none") < 0) levels.push("none");
  return levels;
}
// Rebuild the options of a reasoning select. `current` is preserved when it
// is one of the levels; when it is not, keepExtra controls whether it is
// kept as an extra option (initial render / defs refresh → round-trip the
// stored override) or reset to "" (user picked a different model).
// Returns true when `current` survived.
function rtFillReason(rs, levels, current, keepExtra) {
  clear(rs);
  var add = function(v) {
    var o = document.createElement("option");
    o.value = v;
    o.textContent = v === "" ? t("rt.reasoningDefault") : v;
    rs.appendChild(o);
  };
  add("");
  levels.forEach(function(lv) { add(lv); });
  var cur = current == null ? "" : String(current);
  var valid = !cur || levels.indexOf(cur) >= 0;
  // A stored level outside this model's list still round-trips — dropping it
  // silently on edit would clear the override on save.
  if (!valid && keepExtra) add(cur);
  rs.value = valid ? cur : "";
  return valid;
}
// One row's reasoning select follows its model field. Blank model → disabled
// with only Default: a generic list there would read as the model's levels.
// A model (picked or hand-typed) → enabled with its levels/generic fallback.
// Returns true when `current` survived (see rtFillReason).
function rtSyncReason(row, current, keepExtra) {
  var mi = row ? row.querySelector(".rt-f-model") : null;
  var rs = row ? row.querySelector(".rt-f-reason") : null;
  if (!mi || !rs) return true;
  var id = mi.value.trim();
  if (!id) {
    rs.disabled = true;
    rs.setAttribute("title", t("rt.reasoningPickModel"));
    rtFillReason(rs, [], "", false);
    return false;
  }
  rs.disabled = false;
  rs.removeAttribute("title");
  var cur = current == null ? rs.value : current;
  return rtFillReason(rs, rtReasonLevelsFor(id), cur, keepExtra);
}
// Rebuild every open row's provider select — a late /routing/models
// arrival adds native-provider options without touching the current pick.
function rtRefreshProvRows() {
  var box = $("rtRows");
  if (!box) return;
  var sels = box.querySelectorAll(".rt-f-prov");
  for (var i = 0; i < sels.length; i++) rtFillProv(sels[i], sels[i].value);
}
// Rebuild every open row's select — after a defs sweep lands the options
// become model-aware without touching what the user picked.
function rtRefreshReasonRows() {
  var box = $("rtRows");
  if (!box) return;
  var rows = box.querySelectorAll(".rt-trow");
  for (var i = 0; i < rows.length; i++) {
    var rs = rows[i].querySelector(".rt-f-reason");
    if (!rs) continue;
    rtSyncReason(rows[i], rs.value, true);
    var hint = rows[i].querySelector(".rt-f-reason-hint");
    if (hint) hint.classList.add("hidden");
  }
}

// Provider choices for one row's select: instance ids + every provider
// named by /routing/models (a forced_provider may be a native provider
// with no provider-hub instance). `current` is kept as an extra option
// when the stored pick isn't in the known list.
function rtProvChoices(current) {
  var out = [], seen = {};
  var push = function(p) {
    p = String(p || "").trim();
    if (!p || seen[p]) return;
    seen[p] = 1; out.push(p);
  };
  var list = (app.status && app.status.instances) || [];
  list.forEach(function(inst) { push(inst.id); });
  (hub.modelIds || []).forEach(function(m) {
    (m.providers || []).forEach(push);
  });
  out.sort(function(a, b) { return a < b ? -1 : a > b ? 1 : 0; });
  if (current && !seen[current]) out.unshift(current);
  return out;
}
// Rebuild a provider select's options, preserving its current value.
function rtFillProv(sel, keep) {
  var cur = keep == null ? sel.value : keep;
  clear(sel);
  var auto = document.createElement("option");
  auto.value = ""; auto.textContent = t("rt.providerAuto");
  sel.appendChild(auto);
  rtProvChoices(cur).forEach(function(p) {
    var o = document.createElement("option");
    o.value = p; o.textContent = rtProvName(p);
    sel.appendChild(o);
  });
  sel.value = cur || "";
}

function rtRow(target, idx) {
  target = target || {};
  var row = el("div", "rt-trow");
  var top = el("div", "rt-trow-top");
  top.appendChild(el("span", "rt-prio", String(idx + 1)));
  // Searchable model picker: input + shared datalist (filters on type,
  // no dependency) + clear button.
  var mwrap = el("span", "rt-mwrap");
  var model = document.createElement("input");
  model.className = "input mono-input rt-f-model"; model.type = "text";
  model.autocomplete = "off"; model.spellcheck = false;
  model.placeholder = t("rt.targetModelPh");
  model.setAttribute("list", "rtModelList");
  model.setAttribute("aria-label", t("rt.targetModel"));
  model.value = target.model || "";
  mwrap.appendChild(model);
  var mclear = document.createElement("button");
  mclear.className = "rt-mclear"; mclear.type = "button";
  mclear.innerHTML = ICONS.x;
  mclear.setAttribute("aria-label", t("rt.modelClear"));
  mclear.setAttribute("title", t("rt.modelClear"));
  mwrap.appendChild(mclear);
  top.appendChild(mwrap);
  var mv = el("span", "rt-rowmove");
  var up = document.createElement("button");
  up.className = "btn icon rt-up"; up.type = "button"; up.innerHTML = ICONS.chevDown;
  up.setAttribute("aria-label", t("rt.moveUp"));
  up.disabled = idx === 0;
  up.addEventListener("click", function() { rtMoveRow(row, -1); });
  var dn = document.createElement("button");
  dn.className = "btn icon"; dn.type = "button"; dn.innerHTML = ICONS.chevDown;
  dn.setAttribute("aria-label", t("rt.moveDown"));
  dn.addEventListener("click", function() { rtMoveRow(row, 1); });
  mv.appendChild(up); mv.appendChild(dn);
  var rm = document.createElement("button");
  rm.className = "btn icon"; rm.type = "button"; rm.innerHTML = ICONS.x;
  rm.setAttribute("aria-label", t("rt.removeTarget"));
  rm.addEventListener("click", function() {
    var box = $("rtRows");
    if (box.children.length > 1) { box.removeChild(row); rtRenumber(box); }
    else { model.value = ""; rtSyncReason(row, "", false); mclear.classList.remove("vis"); }
    routeState.dirty = true;
    // Structural row mutations feed the live preview + warnings exactly
    // like rtMoveRow/rtAddRow do — otherwise deleting the last override
    // leaves a stale legacy→auto verdict until the next edit.
    rtSyncReasoningMode();
    rtRenderReasonWarn();
    rtSchedulePreview();
  });
  top.appendChild(mv); top.appendChild(rm);
  row.appendChild(top);
  var sub = el("div", "rt-trow-sub");
  var prov = document.createElement("select");
  prov.className = "input rt-f-prov";
  prov.setAttribute("aria-label", t("rt.targetProvider"));
  prov.title = t("rt.providerAuto");
  rtFillProv(prov, target.provider || "");
  var rs = document.createElement("select");
  rs.className = "input rt-f-reason";
  rs.setAttribute("aria-label", t("rt.reasoning"));
  var en = el("label", "tswitch");
  var enc = document.createElement("input");
  enc.type = "checkbox"; enc.className = "rt-f-enabled";
  enc.checked = target.enabled !== false;
  en.appendChild(enc);
  en.appendChild(el("span", "tsw"));
  en.appendChild(document.createTextNode(t("rt.targetEnabled")));
  sub.appendChild(prov); sub.appendChild(rs); sub.appendChild(en);
  row.appendChild(sub);
  // Optional context overrides (Adaptive Context Routing). The inputs carry
  // the user's override only — the /routing view reports resolved metadata,
  // so an override input is prefilled only when that field's source is the
  // override itself; anything else would round-trip as a spurious override.
  var ovr = el("div", "rt-trow-sub rt-f-ctxrow");
  var ctxIn = document.createElement("input");
  ctxIn.className = "input mono-input rt-f-ctxwin"; ctxIn.type = "number";
  ctxIn.min = "1"; ctxIn.step = "1"; ctxIn.inputMode = "numeric";
  ctxIn.autocomplete = "off"; ctxIn.spellcheck = false;
  ctxIn.placeholder = t("rt.ctx.overrideWindowPh");
  ctxIn.setAttribute("aria-label", t("rt.ctx.overrideWindow"));
  ctxIn.title = t("rt.ctx.overrideWindow");
  var maxIn = document.createElement("input");
  maxIn.className = "input mono-input rt-f-maxout"; maxIn.type = "number";
  maxIn.min = "1"; maxIn.step = "1"; maxIn.inputMode = "numeric";
  maxIn.autocomplete = "off"; maxIn.spellcheck = false;
  maxIn.placeholder = t("rt.ctx.overrideMaxPh");
  maxIn.setAttribute("aria-label", t("rt.ctx.overrideMax"));
  maxIn.title = t("rt.ctx.overrideMax");
  var ovCtx = rtTargetOverride(target, "context");
  var ovOut = rtTargetOverride(target, "output");
  if (ovCtx > 0) ctxIn.value = String(ovCtx);
  if (ovOut > 0) maxIn.value = String(ovOut);
  ovr.appendChild(ctxIn); ovr.appendChild(maxIn);
  row.appendChild(ovr);
  var metaLine = el("div", "rt-mhint rt-target-meta");
  rtRenderTargetMeta(metaLine, target, row);
  row.appendChild(metaLine);
  var reasonHint = el("p", "hint rt-f-reason-hint hidden", t("rt.reasoningModelHint"));
  row.appendChild(reasonHint);
  var rowErr = el("p", "err rt-row-err hidden");
  rowErr.id = "rt-row-err-" + (++rtRowErrSeq);
  row.appendChild(rowErr);
  mclear.classList.toggle("vis", !!model.value.trim());
  rtSyncReason(row, target.reasoning || "", true);
  model.addEventListener("input", function() {
    routeState.dirty = true;
    mclear.classList.toggle("vis", !!model.value.trim());
    // A visible row error repaints from the current fields — never lose one
    // field's message by clearing another's.
    if (!rowErr.classList.contains("hidden")) rtRefreshRowErr(row);
    else { model.removeAttribute("aria-invalid"); model.removeAttribute("aria-describedby"); }
    // Typing is also "picking": enable/disable the reasoning select on the
    // fly so a fully typed (not datalist-committed) id already unlocks it.
    var id = model.value.trim();
    if (!id && !rs.disabled) rtSyncReason(row, "", false);
    else if (id && rs.disabled) rtSyncReason(row, rs.value, true);
    else if (id) autofillProv(id);
  });
  mclear.addEventListener("click", function() {
    model.value = ""; mclear.classList.remove("vis");
    if (!rowErr.classList.contains("hidden")) rtRefreshRowErr(row);
    else { model.removeAttribute("aria-invalid"); model.removeAttribute("aria-describedby"); }
    rtSyncReason(row, "", false);
    model.focus();
    routeState.dirty = true;
    // Clearing the model can drop the row's reasoning override — refresh
    // the live preview + warnings like every other field edit does.
    rtSyncReasoningMode();
    rtRenderReasonWarn();
    rtSchedulePreview();
  });
  var metaChanged = function(input) {
    routeState.dirty = true;
    if (!rowErr.classList.contains("hidden")) rtRefreshRowErr(row);
    else { input.removeAttribute("aria-invalid"); input.removeAttribute("aria-describedby"); }
    rtRenderTargetMeta(metaLine, target, row);
  };
  ctxIn.addEventListener("input", function() { metaChanged(ctxIn); });
  maxIn.addEventListener("input", function() { metaChanged(maxIn); });
  prov.addEventListener("change", function() { routeState.dirty = true; });
  // Model matched by the models union with exactly one provider → prefill
  // that provider (still an explicit Auto pick; editable afterwards).
  var autofillProv = function(id) {
    if (prov.value || !hub.modelIds) return;
    for (var i = 0; i < hub.modelIds.length; i++) {
      var m = hub.modelIds[i];
      if (m.id === id && m.providers && m.providers.length === 1) {
        rtFillProv(prov, m.providers[0]);
        prov.value = m.providers[0];
        routeState.dirty = true;
        break;
      }
    }
  };
  // Model picked (datalist commits via "change"): sync the reasoning select
  // for that model — blank model disables it, an unsupported effort resets
  // to Default with a hint — then autofill a single-serving provider.
  model.addEventListener("change", function() {
    var id = model.value.trim();
    var cur = rs.value;
    rtSyncReason(row, cur, false);
    // A reset is only worth a hint while a model is still selected; a
    // cleared field already carries its own "pick a model" title.
    reasonHint.classList.toggle("hidden", !id || !cur || rs.value !== "");
    if (id && cur && rs.value === "") routeState.dirty = true;
    autofillProv(id);
  });
  rs.addEventListener("change", function() {
    reasonHint.classList.add("hidden");
    routeState.dirty = true;
  });
  enc.addEventListener("change", function() { routeState.dirty = true; });
  return row;
}
var rtRowErrSeq = 0;
function rtRenumber(box) {
  var rows = box.querySelectorAll(".rt-trow");
  for (var i = 0; i < rows.length; i++) {
    var prios = rows[i].querySelectorAll(".rt-prio");
    if (prios[0]) prios[0].textContent = String(i + 1);
    var btns = rows[i].querySelectorAll(".rt-rowmove .btn");
    if (btns[0]) btns[0].disabled = (i === 0);
    if (btns[1]) btns[1].disabled = (i === rows.length - 1);
  }
}
function rtMoveRow(row, dir) {
  var box = $("rtRows");
  if (dir < 0 && row.previousElementSibling)
    box.insertBefore(row, row.previousElementSibling);
  else if (dir > 0 && row.nextElementSibling)
    box.insertBefore(row.nextElementSibling, row);
  rtRenumber(box);
  routeState.dirty = true;
  rtSchedulePreview();
}

/* ---------- reasoning mode (alias-level Auto/Fixed/Legacy) ----------
   Contract: GET /routing virtual_models entries may carry reasoning_mode
   (effective "auto"|"fixed"|"legacy"), reasoning_mode_configured (raw,
   "" = unset), fixed_effort, reasoning {state, levels, reason, targets[]}
   and reasoning_warnings. Older backends omit all of it — every consumer
   below degrades to "no reasoning UI" when the contract is absent. */
function rtHasReasoningContract(vm) {
  return !!vm && (vm.reasoning != null || vm.reasoning_mode != null);
}
// Form select value: "" (unset/default), "auto" or "fixed". Anything else
// the API might send is treated as unset so the form never invents a mode.
function rtReasonModeOf(v) {
  var s = String(v == null ? "" : v).trim().toLowerCase();
  return (s === "auto" || s === "fixed") ? s : "";
}
// Effective mode for display: the API's effective value wins; a configured
// value is the fallback; "" means the contract did not say (treated auto).
function rtReasonEffectiveMode(vm) {
  var m = String(vm && vm.reasoning_mode || "").trim().toLowerCase();
  if (m === "auto" || m === "fixed" || m === "legacy") return m;
  var c = rtReasonModeOf(vm && vm.reasoning_mode_configured);
  return c || "auto";
}
// Mode badge info for the card meta row — null when the contract is absent.
function rtReasonBadgeInfo(vm) {
  if (!rtHasReasoningContract(vm)) return null;
  var eff = rtReasonEffectiveMode(vm);
  var configured = rtReasonModeOf(vm && vm.reasoning_mode_configured);
  var cls = "badge soft rt-rbadge";
  var label, title;
  if (eff === "fixed") {
    label = t("rt.reason.modeFixed");
    title = t("rt.reason.modeFixed") + (vm.fixed_effort
      ? " · " + String(vm.fixed_effort) : "");
  } else if (eff === "legacy") {
    cls += " rt-rbadge-warn";
    label = t("rt.reason.legacyBadge");
    title = t("rt.reason.legacyTitle");
  } else {
    label = configured === "auto"
      ? t("rt.reason.modeAuto") : t("rt.reason.modeUnsetAuto");
    title = configured === "auto"
      ? t("rt.reason.modeAuto")
      : t("rt.reason.modeUnsetAuto") + " — " + t("rt.reason.modeHint");
  }
  return { cls: cls, label: label, title: title, mode: eff };
}
// Localized state label for one reasoning state; the API's reason text is
// appended separately by rtReasonStateTitle.
function rtReasonStateKey(state) {
  var s = String(state == null ? "" : state).trim();
  return (s === "ok" || s === "missing_data" || s === "unsupported" ||
    s === "empty_intersection" || s === "no_targets") ? s : "";
}
function rtReasonMissingCount(reasoning) {
  var ts = reasoning && Array.isArray(reasoning.targets) ? reasoning.targets : [];
  var n = 0;
  for (var i = 0; i < ts.length; i++) {
    var st = ts[i] && ts[i].state;
    if (st === "missing_data" || st === "") n++;
  }
  return n;
}
// Compact one-line state text for the card badge (state + reason tail).
function rtReasonStateLabel(reasoning) {
  var r = reasoning || {};
  var key = rtReasonStateKey(r.state);
  var label = "";
  if (key === "missing_data") {
    var n = rtReasonMissingCount(r);
    label = n > 0 ? t("rt.reason.missingCount", { n: n })
      : t("rt.reason.state.missing_data");
  } else if (key) {
    label = t("rt.reason.state." + key);
  }
  var reason = String(r.reason || "").replace(/\s+/g, " ").trim();
  if (reason) label = label ? label + " — " + reason : reason;
  return label;
}
// Full tooltip for a state badge: state label plus the API reason verbatim.
function rtReasonStateTitle(reasoning) {
  var r = reasoning || {};
  var parts = [];
  var key = rtReasonStateKey(r.state);
  if (key) parts.push(t("rt.reason.state." + key));
  var reason = String(r.reason || "").replace(/\s+/g, " ").trim();
  if (reason) parts.push(reason);
  return parts.join(" — ");
}
// Shared intersection levels of an alias (only meaningful when state ok).
function rtReasonLevelsShared(vm) {
  var r = vm && vm.reasoning;
  if (!r || typeof r !== "object") return [];
  if (rtReasonStateKey(r.state) !== "ok") return [];
  return Array.isArray(r.levels) ? r.levels.filter(function(l) {
    return typeof l === "string" && l.trim() !== "";
  }) : [];
}
function rtReasonLevelChip(level, opts) {
  opts = opts || {};
  var c = el("span", "chip-id rt-lvl" +
    (opts.out ? " rt-lvl-out" : "") + (opts.fixed ? " rt-lvl-fixed" : ""),
    String(level));
  var tip = [];
  if (opts.fixed) tip.push(t("rt.reason.levelsFixed"));
  if (opts.out) tip.push(t("rt.reason.levelsNotShared"));
  if (opts.title) tip.push(String(opts.title));
  if (tip.length) c.title = tip.join(" — ");
  return c;
}
// One target's own reasoning levels as compact chips. Returns null when the
// payload carries no per-target reasoning data (old backend). State
// missing_data shows a "?" chip; unsupported shows nothing (confirmed
// negative); ok shows chips, levels outside the shared set dimmed+struck
// when the alias mode is auto.
function rtReasonTargetLevels(tgt, vm) {
  if (!rtHasReasoningContract(vm) || !tgt) return null;
  var state = String(tgt.reasoning_state || "").trim();
  var levels = Array.isArray(tgt.reasoning_levels)
    ? tgt.reasoning_levels.filter(function(l) {
        return typeof l === "string" && l.trim() !== "";
      }) : null;
  if (!state && !levels) return null; // backend predates per-target fields
  var shared = rtReasonLevelsShared(vm);
  var mode = rtReasonEffectiveMode(vm);
  var box = el("span", "rt-lvls");
  if (state === "missing_data" || (state === "" && !levels)) {
    // Missing metadata splits into "waiting on the native catalog load"
    // (transient — cold start can take minutes) vs a real gap (no load in
    // flight). The wait chip is dimmer and explains itself in the title.
    var wait = rtNativeWait(tgt);
    var q = el("span", "chip-id rt-lvl rt-lvl-q" + (wait ? " rt-lvl-wait" : ""), "?");
    q.title = wait
      ? t("rt.sync.chipWait") + " — " + wait.label
      : t("rt.reason.levelsMissing");
    box.appendChild(q);
    return box;
  }
  if (state === "unsupported") {
    var u = el("span", "chip-id rt-lvl rt-lvl-out", "—");
    u.title = t("rt.reason.levelsUnsupported");
    box.appendChild(u);
    return box;
  }
  if (!levels || !levels.length) return null;
  var fixed = String(vm.fixed_effort || "").trim();
  levels.forEach(function(lv) {
    var out = mode === "auto" && shared.length > 0 && shared.indexOf(lv) < 0;
    box.appendChild(rtReasonLevelChip(lv, {
      out: out,
      fixed: mode === "fixed" && fixed !== "" && lv === fixed
    }));
  });
  return box;
}

/* ---------- reasoning preview (POST /routing/aliases/preview) ----------
   Live "what would the shared levels be" while editing — never persisted.
   A sequence counter drops stale responses: only the newest request may
   repaint the panel. */
var rtReasonSeq = 0;
var rtReasonTimer = null;
var rtReasonState = { status: "idle", data: null }; // idle|loading|ok|error

// Live "would-be" effective mode of the form: explicit selection wins;
// unset resolves like the backend — any per-target reasoning override on
// the CURRENT rows means legacy, otherwise auto. routeEditVm is only the
// fallback for a form with no rows at all.
function rtFormReasoningEffective() {
  var modeEl = $("rReasonMode");
  var sel = modeEl ? rtReasonModeOf(modeEl.value) : "";
  if (sel) return sel;
  var rows = $("rtRows") ? $("rtRows").querySelectorAll(".rt-trow") : [];
  for (var i = 0; i < rows.length; i++) {
    var rs = rows[i].querySelector(".rt-f-reason");
    if (rs && rs.value) return "legacy";
  }
  if (routeState.mode === "edit" && routeEditVm && !rows.length)
    return rtReasonEffectiveMode(routeEditVm);
  return "auto";
}
// The reasoning_mode/fixed_effort the form's save AND preview must agree
// on. Explicit auto/fixed selections ride verbatim. An UNSET selection
// sends "" — on create the backend derives legacy/auto from the targets;
// on edit "" CLEARS the stored mode back to unset and the alias derives
// legacy/auto from the override rows. This is deliberate (PROMPT §4): an
// edit of an unrelated field must NEVER convert a legacy alias to
// explicit auto — the per-target overrides stay live because the stored
// mode stays unset. (An earlier revision resolved unset edits to the
// effective mode, which persisted "auto" and killed the overrides — the
// oracle's closeout blocker B1.) A stored-fixed alias never takes this
// path because openRouteForm initializes the select to "fixed".
function rtReasonSaveMode() {
  var sel = rtReasonModeOf($("rReasonMode") && $("rReasonMode").value);
  if (sel) return { mode: sel, fixed: sel === "fixed"
    ? String($("rFixedEffort") && $("rFixedEffort").value || "") : "" };
  return { mode: "", fixed: "" };
}
// The preview body mirrors the save payload so the server computes exactly
// what a save would publish — rtReasonSaveMode is the shared resolver, so
// an unset edit selection previews the same effective mode submitRoute
// will store (never ""-as-keep vs ""-as-clear divergence).
function rtReasonPreviewPayload() {
  var isEdit = routeState.mode === "edit" && !!routeState.alias;
  var rm = rtReasonSaveMode();
  var ctx = rtCtxFormValues();
  var body = {
    alias: isEdit
      ? String(routeState.alias || "") : String($("rAlias").value || "").trim(),
    display_name: String($("rName").value || "").trim(),
    enabled: !!($("rEnabled") && $("rEnabled").checked),
    context_policy: ctx.policy,
    context_window: ctx.window,
    targets: collectRouteTargets(),
    reasoning_mode: rm.mode
  };
  // fixed_effort only rides along when the mode resolves to fixed —
  // mirrors submitRoute (and avoids clearing a stored effort under
  // auto/legacy resolutions).
  if (rm.mode === "fixed") body.fixed_effort = rm.fixed;
  // output_budget only rides under custom — mirroring submitRoute, where it
  // stays out of the patch off custom so a stored budget survives. Without
  // it an update-shaped preview falls back to the STORED budget and can
  // disagree with what a save would validate (window >= budget).
  if (ctx.policy === "custom") body.output_budget = ctx.budget;
  return body;
}
// Cheap fingerprint of everything the preview depends on — a response that
// arrives after the form drifted is discarded even when it is the newest
// request (the user typed during the round-trip).
function rtReasonSnapshot() {
  var snap = {
    alias: $("rAlias") ? $("rAlias").value : "",
    name: $("rName") ? $("rName").value : "",
    mode: $("rReasonMode") ? $("rReasonMode").value : "",
    fixed: $("rFixedEffort") ? $("rFixedEffort").value : "",
    enabled: $("rEnabled") ? $("rEnabled").checked : true,
    policy: $("rContextPolicy") ? $("rContextPolicy").value : "",
    // The budget now rides the preview payload — fingerprint it too or a
    // response computed before a budget edit would still apply.
    budget: rtParsePositiveInt($("rOutputBudget") && $("rOutputBudget").value),
    rows: []
  };
  var rows = $("rtRows") ? $("rtRows").querySelectorAll(".rt-trow") : [];
  for (var i = 0; i < rows.length; i++) {
    var q = function(sel) {
      var n = rows[i].querySelector(sel);
      return n ? (n.type === "checkbox" ? n.checked : n.value) : "";
    };
    snap.rows.push([q(".rt-f-model"), q(".rt-f-prov"), q(".rt-f-reason"),
      q(".rt-f-enabled"), q(".rt-f-ctxwin"), q(".rt-f-maxout")]);
  }
  return JSON.stringify(snap);
}
function rtSchedulePreview() {
  if (rtReasonTimer) clearTimeout(rtReasonTimer);
  rtReasonTimer = setTimeout(rtRunPreview, 400);
}
function rtRunPreview() {
  rtReasonTimer = null;
  if (!routeDrawerOpen()) return;
  var seq = ++rtReasonSeq;
  var snap = rtReasonSnapshot();
  // A create-shaped preview needs a concrete alias for the backend's
  // existence rules — but the name is irrelevant to the level
  // intersection, and a placeholder can collide with a real alias.
  // Skip the request until the user types one; edits always carry
  // routeState.alias via ?alias=.
  var isEdit = routeState.mode === "edit" && routeState.alias;
  var payload = rtReasonPreviewPayload();
  if (!isEdit && !payload.alias) {
    rtReasonState = { status: "idle", data: null };
    rtRenderPreview();
    return;
  }
  rtReasonState = { status: "loading", data: null };
  rtRenderPreview();
  var url = "/routing/aliases/preview" +
    (isEdit ? "?alias=" + encodeURIComponent(routeState.alias) : "");
  api(url, {
    method: "POST",
    body: JSON.stringify(payload)
  }).then(function(r) {
    if (seq !== rtReasonSeq || !routeDrawerOpen() ||
        rtReasonSnapshot() !== snap) return; // stale request or stale form
    rtReasonState = { status: "ok", data: r || {} };
    rtRenderPreview();
    rtSyncFixedEffort();
  }).catch(function(e) {
    if (seq !== rtReasonSeq || !routeDrawerOpen() ||
        rtReasonSnapshot() !== snap) return;
    if (isAuthErr(e)) return;
    // A backend without the endpoint (404) or any network failure: show a
    // soft "unavailable" note — the form stays fully usable.
    rtReasonState = { status: "error", data: null };
    rtRenderPreview();
  });
}
var routeEditVm = null; // vm being edited — drives unset-mode preview labels

// Rebuild the Fixed-effort select from the latest preview: enabled only
// when mode=fixed AND the preview reports a usable level list; otherwise
// disabled with an explanatory title. The current pick survives while it
// stays valid; an out-of-set stored value is kept as an extra option so a
// save-time 400 can point at it instead of silently dropping it.
// Preferred fixed effort for the CURRENT form session: the stored value
// when opening an edit. openRouteForm cannot write it into the select
// directly — the select has no options until the first preview repopulates
// it, and an out-of-options assignment is silently swallowed by the DOM —
// so the value is parked here and claimed by rtSyncFixedEffort once.
var rtFixedEffortPreferred = "";
function rtSyncFixedEffort() {
  var sel = $("rFixedEffort");
  if (!sel) return;
  var wrap = $("rFixedWrap");
  var modeEl = $("rReasonMode");
  var mode = modeEl ? rtReasonModeOf(modeEl.value) : "";
  var fixed = mode === "fixed";
  if (wrap) wrap.classList.toggle("hidden", !fixed);
  if (!fixed) { sel.disabled = true; return; }
  var levels = [];
  var st = rtReasonState;
  var rr = st.status === "ok" && st.data && st.data.reasoning;
  if (rr && rtReasonStateKey(rr.state) === "ok" &&
      Array.isArray(rr.levels)) {
    levels = rr.levels.filter(function(l) {
      return typeof l === "string" && l.trim() !== "";
    });
  }
  var cur = sel.value;
  // The parked form-session value wins over the select's transient state
  // exactly once (the swallow it compensates for leaves cur === ""). A
  // manual user change clears the park (see the rFixedEffort listener)
  // so a late claim can never overwrite a deliberate choice.
  if (!cur && rtFixedEffortPreferred) {
    cur = rtFixedEffortPreferred;
    rtFixedEffortPreferred = "";
  }
  clear(sel);
  if (!levels.length) {
    sel.disabled = true;
    var o = document.createElement("option");
    o.value = ""; o.textContent = t("rt.reason.fixedNone");
    sel.appendChild(o);
    // A stored fixed_effort survives as an extra (invalid) option — the
    // save would 400 on it anyway, hiding it would silently drop config.
    if (cur) {
      var kept = document.createElement("option");
      kept.value = cur; kept.textContent = cur + " ⚠";
      sel.appendChild(kept);
      sel.value = cur;
    } else {
      sel.value = "";
    }
    sel.title = t("rt.reason.fixedNone");
    return;
  }
  levels.forEach(function(lv) {
    var op = document.createElement("option");
    op.value = lv; op.textContent = lv;
    sel.appendChild(op);
  });
  // A stored/current effort outside the shared set stays visible (marked
  // invalid) — the save would 400 anyway, better shown than hidden.
  if (cur && levels.indexOf(cur) < 0) {
    var extra = document.createElement("option");
    extra.value = cur; extra.textContent = cur + " ⚠";
    sel.appendChild(extra);
    sel.value = cur;
  } else {
    sel.value = levels.indexOf(cur) >= 0 ? cur : levels[0];
  }
  sel.disabled = false;
  sel.removeAttribute("title");
}
// Per-target override conflict + legacy→auto/fixed migration warning.
// Rendered inside the reasoning section so it is impossible to miss before
// saving; the "Clear overrides" button resets only the reasoning selects.
function rtRenderReasonWarn() {
  var box = $("rtReasonWarn");
  if (!box) return;
  clear(box);
  // Per-target overrides are inert whenever the mode that would APPLY
  // after save is auto or fixed — an explicit selection, or the derived
  // mode of an unset selection whose form rows carry no overrides
  // (auto). A legacy derivation keeps overrides live, so only that case
  // skips the warning. (Uses the effective mode, not the wire value:
  // unset edits save "" yet derive legacy/auto from the rows.)
  var chosen = rtFormReasoningEffective();
  if (chosen !== "auto" && chosen !== "fixed") {
    box.classList.add("hidden"); return;
  }
  var rows = $("rtRows") ? $("rtRows").querySelectorAll(".rt-trow") : [];
  var n = 0;
  for (var i = 0; i < rows.length; i++) {
    var rs = rows[i].querySelector(".rt-f-reason");
    if (rs && rs.value) n++;
  }
  if (!n) { box.classList.add("hidden"); return; }
  var item = el("div", "oc-warn-item");
  var ic = el("span", "oc-warn-ic"); ic.innerHTML = ICONS.warn;
  var txt = el("span", "oc-warn-txt",
    t("rt.reason.legacyWarn") + " (" + n + ")");
  item.appendChild(ic); item.appendChild(txt);
  var btn = document.createElement("button");
  btn.className = "btn link rt-warn-clear"; btn.type = "button";
  btn.textContent = t("rt.reason.clearOverrides");
  btn.addEventListener("click", function() {
    for (var j = 0; j < rows.length; j++) {
      var r2 = rows[j].querySelector(".rt-f-reason");
      if (r2 && r2.value) { r2.value = ""; routeState.dirty = true; }
    }
    rtRenderReasonWarn();
    rtSchedulePreview();
  });
  item.appendChild(btn);
  box.appendChild(item);
  box.classList.remove("hidden");
}
function rtRenderPreview() {
  var box = $("rtReasonPreview");
  if (!box) return;
  clear(box);
  var st = rtReasonState;
  if (st.status === "loading") {
    box.appendChild(el("p", "muted rt-rprev-note",
      t("rt.reason.previewLoading")));
    return;
  }
  if (st.status === "error") {
    box.appendChild(el("p", "muted rt-rprev-note",
      t("rt.reason.previewUnavailable")));
    return;
  }
  if (st.status !== "ok" || !st.data) return;
  var d = st.data;
  // Hard validation errors ride the same panel — the admin sees them
  // BEFORE save instead of only in the route alert afterwards.
  var errs = Array.isArray(d.errors) ? d.errors : [];
  errs.forEach(function(er) {
    var msg = er && typeof er === "object"
      ? String(er.message || "") : String(er || "");
    if (!msg) return;
    var fld = er && typeof er === "object" && er.field
      ? String(er.field) + ": " : "";
    var item = el("div", "oc-warn-item");
    var ic = el("span", "oc-warn-ic"); ic.innerHTML = ICONS.warn;
    var txt = el("span", "oc-warn-txt", fld + msg);
    item.appendChild(ic); item.appendChild(txt);
    box.appendChild(item);
  });
  var rr = d.reasoning && typeof d.reasoning === "object" ? d.reasoning : null;
  // Mode line: what the preview computed as effective.
  var modeLine = el("div", "rt-rprev-mode");
  var modeEff = rr && typeof rr.mode === "string" ? rr.mode : "";
  var modeSel = $("rReasonMode");
  var modeSelV = modeSel ? rtReasonModeOf(modeSel.value) : "";
  var modeTxt = modeSelV === "fixed" ? t("rt.reason.modeFixed")
    : modeSelV === "auto" ? t("rt.reason.modeAuto")
    : modeEff === "legacy" ? t("rt.reason.modeUnsetLegacy")
    : modeEff === "fixed" ? t("rt.reason.modeFixed")
    : t("rt.reason.modeUnsetAuto");
  if (modeSelV === "fixed" && $("rFixedEffort") && $("rFixedEffort").value)
    modeTxt += " · " + $("rFixedEffort").value;
  modeLine.appendChild(el("span", "badge soft", modeTxt));
  box.appendChild(modeLine);
  // Shared levels / state.
  var lv = el("div", "rt-rprev-lvls");
  lv.appendChild(el("span", "rt-rprev-lbl", t("rt.reason.shared") + ":"));
  var stateKey = rr ? rtReasonStateKey(rr.state) : "";
  var levels = rr && Array.isArray(rr.levels)
    ? rr.levels.filter(function(l) { return typeof l === "string" && l.trim(); })
    : [];
  if (stateKey === "ok" && levels.length) {
    levels.forEach(function(l) { lv.appendChild(rtReasonLevelChip(l)); });
  } else if (stateKey === "ok") {
    lv.appendChild(el("span", "muted", "—"));
  } else {
    if (rr) {
      var stLbl = el("span",
        "badge soft rt-rbadge rt-rbadge-warn",
        rtReasonStateLabel(rr));
      stLbl.title = rtReasonStateTitle(rr);
      lv.appendChild(stLbl);
    } else {
      // No reasoning report at all (validation failed) — the errors list
      // above already explains; don't invent a state.
      lv.appendChild(el("span", "muted", "—"));
    }
  }
  box.appendChild(lv);
  // Per-target breakdown.
  var tt = rr && Array.isArray(rr.targets) ? rr.targets : [];
  if (tt.length) {
    var tbox = el("div", "rt-rprev-targets");
    tbox.appendChild(el("div", "rt-rprev-lbl", t("rt.reason.targets") + ":"));
    tt.forEach(function(tg) {
      var row = el("div", "rt-rprev-t");
      var name = el("span", "rt-rprev-tname",
        String(tg && (tg.model || tg.label) || "—"));
      name.title = name.textContent;
      row.appendChild(name);
      var tst = tg && typeof tg.state === "string" ? tg.state : "";
      var tlv = Array.isArray(tg && tg.levels)
        ? tg.levels.filter(function(l) { return typeof l === "string" && l.trim(); })
        : [];
      if (tst === "missing_data" || (!tst && !tlv.length)) {
        row.appendChild(el("span", "chip-id rt-lvl rt-lvl-q", "?"));
      } else if (tst === "unsupported") {
        row.appendChild(el("span", "muted", t("rt.reason.levelsUnsupported")));
      } else if (tlv.length) {
        tlv.forEach(function(l) {
          var shared = stateKey === "ok" && levels.indexOf(l) >= 0;
          row.appendChild(rtReasonLevelChip(l, {
            out: stateKey === "ok" && !shared && levels.length > 0
          }));
        });
      }
      tbox.appendChild(row);
    });
    box.appendChild(tbox);
  } else if (stateKey === "no_targets") {
    box.appendChild(el("p", "muted rt-rprev-note",
      t("rt.reason.previewNoTargets")));
  }
  // fixed_effort verdict + warnings.
  if (d.fixed_effort_valid === false) {
    box.appendChild(el("p", "err rt-rprev-note",
      d.fixed_effort_error || t("rt.reason.errInvalid")));
  }
  var warns = [];
  if (Array.isArray(d.warnings)) warns = warns.concat(d.warnings);
  if (rr && Array.isArray(rr.reasoning_warnings))
    warns = warns.concat(rr.reasoning_warnings);
  if (Array.isArray(d.reasoning_warnings))
    warns = warns.concat(d.reasoning_warnings);
  warns.forEach(function(w) {
    var msg = "", fld = "";
    if (typeof w === "string") msg = w;
    else if (w && typeof w === "object") {
      msg = typeof w.message === "string" ? w.message : "";
      fld = typeof w.field === "string" && w.field ? w.field + ": " : "";
    }
    if (!msg) return;
    var item = el("div", "oc-warn-item");
    var ic = el("span", "oc-warn-ic"); ic.innerHTML = ICONS.warn;
    var txt = el("span", "oc-warn-txt", fld + msg);
    item.appendChild(ic); item.appendChild(txt);
    box.appendChild(item);
  });
}
function rtSyncReasoningMode() {
  var modeEl = $("rReasonMode");
  if (!modeEl) return;
  var unset = rtReasonModeOf(modeEl.value) === "";
  if (unset) {
    // Unset keeps the stored behavior — relabel the option with the
    // effective mode the form currently resolves to (auto/legacy from
    // live target overrides, or the stored fixed mode).
    var eff = rtFormReasoningEffective();
    modeEl.options[0].textContent = eff === "legacy"
      ? t("rt.reason.modeUnsetLegacy")
      : eff === "fixed" ? t("rt.reason.modeFixed")
      : t("rt.reason.modeUnsetAuto");
  } else {
    modeEl.options[0].textContent = t("rt.reason.modeUnset");
  }
}
function rtClearReasoningErrors() {
  var fe = $("rFixedEffort"), fee = $("rFixedEffortErr");
  if (fe && fee) fieldErr(fe, fee, null);
}
function rtResetDatalists() {
  // Model ids: /routing/models is the host-wide union of every credential's
  // models (smart/ already excluded server-side), so it also lists models
  // that were never published by a provider-hub instance. Before that list
  // lands — or when the endpoint fails — fall back to the instance-published
  // ids so the drawer stays usable. Those entries already carry the
  // "<inst>/" prefix (they ARE the published ids).
  var list = (app.status && app.status.instances) || [];
  var ids = [], seen = {};
  var push = function(id) {
    if (!id || seen[id] || /(^|\/)smart\//.test(id)) return;
    seen[id] = 1; ids.push(id);
  };
  if (hub.modelIds) {
    hub.modelIds.forEach(function(m) { push(m.id); });
  } else {
    list.forEach(function(inst) {
      (inst.models || []).forEach(function(m) {
        var id = String(m);
        var rest = id.indexOf(inst.id + "/") === 0 ? id.slice(inst.id.length + 1) : id;
        if (rest.indexOf("smart/") === 0) return;
        push(id);
      });
    });
  }
  ids.sort(function(a, b) { return a < b ? -1 : a > b ? 1 : 0; });
  var ml = $("rtModelList"); if (!ml) return;
  clear(ml);
  ids.forEach(function(id) {
    var o = document.createElement("option"); o.value = id;
    ml.appendChild(o);
  });
}
function openRouteForm(mode, vm) {
  routeState = { mode: mode, alias: vm ? String(vm.alias || "") : null,
    dirty: false, submitting: false };
  routeEditVm = vm || null;
  // New form session = new preview session: drop any pending debounce and
  // invalidate in-flight responses from the previous alias/create so their
  // late replies can never repaint this form. rtReasonState goes straight
  // to "loading" — the panel shows the neutral "Computing…" note and the
  // fixed-effort select disables until THIS session's first preview lands.
  if (rtReasonTimer) { clearTimeout(rtReasonTimer); rtReasonTimer = null; }
  rtReasonSeq++;
  rtReasonState = { status: "loading", data: null };
  rtRenderPreview();
  rtSyncFixedEffort();
  $("routeTitle").textContent = t(mode === "edit" ? "rt.editTitle" : "rt.createTitle");
  $("routeIcon").innerHTML = ICONS.route;
  var a = $("rAlias");
  a.value = vm ? String(vm.alias || "") : "";
  a.disabled = (mode === "edit");
  $("rName").value = vm && vm.display_name ? String(vm.display_name) : "";
  $("rEnabled").checked = vm ? vm.enabled !== false : true;
  // Alias-level context policy. The /routing view exposes the alias's own
  // declared window/budget only under "custom" (advertised aggregates under
  // safe/adaptive would be mistaken for a stored override).
  var policy = rtPolicyKey(vm && vm.context_policy);
  $("rContextPolicy").value = policy;
  var declaredWin = policy === "custom" && vm && Number(vm.context_window) > 0
    ? Math.floor(Number(vm.context_window)) : 0;
  // Status advertises the custom OutputBudget as max_output (source
  // "override"); the config-map fallback shape carries output_budget.
  var budgetSrc = vm && Number(vm.max_output) > 0 ? vm.max_output : vm && vm.output_budget;
  var declaredOut = policy === "custom" && Number(budgetSrc) > 0
    ? Math.floor(Number(budgetSrc)) : 0;
  $("rContextWindow").value = declaredWin > 0 ? String(declaredWin) : "";
  $("rOutputBudget").value = declaredOut > 0 ? String(declaredOut) : "";
  rtSyncCtxPolicy();
  rtResetCtxErrors();
  $("rAliasErr").classList.add("hidden"); $("rAliasErr").textContent = "";
  a.removeAttribute("aria-invalid"); a.removeAttribute("aria-describedby");
  var lock = $("rAliasLocked");
  if (lock) lock.classList.toggle("hidden", mode !== "edit");
  var rowsErr = $("rtRowsErr");
  rowsErr.classList.add("hidden"); rowsErr.textContent = "";
  hideRouteAlert();
  rtResetDatalists();
  fetchRouteModels(); // lazy: fills #rtModelList with the host-wide union
  fetchRouteModelDefs(); // lazy: model-aware reasoning levels (TTL'd)
  var box = $("rtRows"); clear(box);
  var targets = vm && Array.isArray(vm.targets) && vm.targets.length
    ? vm.targets : [{}];
  targets.forEach(function(tgt, i) { box.appendChild(rtRow(tgt, i)); });
  rtRenumber(box);
  // Reasoning mode select + fixed effort prefill from the stored config.
  rtSyncReasoningMode();
  var rModeEl = $("rReasonMode");
  if (rModeEl) {
    rModeEl.value = rtReasonModeOf(vm && vm.reasoning_mode_configured);
    rtSyncReasoningMode();
    var fe = $("rFixedEffort");
    // Park the stored effort for rtSyncFixedEffort to claim after the
    // first preview populates the options — assigning sel.value while the
    // select is empty would be swallowed silently (f.reload-fixed).
    rtFixedEffortPreferred = String(vm && vm.fixed_effort || "");
    if (fe && fe.options.length) fe.value = rtFixedEffortPreferred;
    rtSyncFixedEffort();
  }
  rtClearReasoningErrors();
  rtRenderReasonWarn();
  var btn = $("routeSubmit");
  btn.disabled = false;
  btn.textContent = t(mode === "edit" ? "rt.saveSubmit" : "rt.createSubmit");
  openDrawer($("routeDrawer"));
  setTimeout(function() {
    try { (mode === "edit" ? $("rName") : a).focus(); } catch (e) {}
  }, 80);
  // First live preview — the endpoint may not exist on older backends; the
  // soft "unavailable" note covers that.
  rtSchedulePreview();
}
function openRouteCreate() { openRouteForm("create", null); }
function openRouteEdit(vm) { openRouteForm("edit", vm); }
function hideRouteAlert() {
  var a = $("routeAlert"); a.classList.add("hidden"); a.textContent = "";
}
function showRouteAlert(msg) {
  var a = $("routeAlert"); a.textContent = msg; a.classList.remove("hidden");
}
function collectRouteTargets() {
  var out = [];
  var rows = $("rtRows").querySelectorAll(".rt-trow");
  for (var i = 0; i < rows.length; i++) {
    var model = rows[i].querySelector(".rt-f-model").value.trim();
    var prov = rows[i].querySelector(".rt-f-prov").value.trim();
    var reason = rows[i].querySelector(".rt-f-reason").value;
    var en = rows[i].querySelector(".rt-f-enabled").checked;
    // Optional metadata overrides: 0/absent means "use resolved metadata".
    var cwEl = rows[i].querySelector(".rt-f-ctxwin");
    var moEl = rows[i].querySelector(".rt-f-maxout");
    var cw = rtParsePositiveInt(cwEl ? cwEl.value : "");
    var mo = rtParsePositiveInt(moEl ? moEl.value : "");
    if (!model && !prov && !reason && !cw && !mo) continue; // a fully blank row is ignored
    out.push({ model: model });
    var last = out.length - 1;
    if (prov) out[last].provider = prov;
    if (reason) out[last].reasoning = reason;
    if (!en) out[last].enabled = false;
    if (cw > 0) out[last].context_window = cw;
    if (mo > 0) out[last].max_output = mo;
  }
  return out;
}
function submitRoute() {
  if (routeState.submitting) return;
  hideRouteAlert();
  var alias = routeState.mode === "edit"
    ? routeState.alias : $("rAlias").value.trim();
  var ok = true;
  if (routeState.mode === "create") {
    var msg = !alias ? t("rt.err.aliasRequired")
      : !/^[a-z0-9][a-z0-9-]*$/.test(alias) ? t("rt.err.alias")
      : routingAliases(hub.routing || {}).some(function(vm) {
          return String(vm.alias || "") === alias;
        }) ? t("rt.err.aliasExists")
      : null;
    ok = !fieldErr($("rAlias"), $("rAliasErr"), msg) && ok;
  }
  // Alias-level Custom validation (positive, window >= budget). The server
  // still owns the "within chain capability" check and its error lands in
  // the route alert through the normal API error path.
  var ctxForm = rtCtxFormValues();
  if (!ctxForm.ok) ok = false;
  // Per-target inline validation: every row must carry a model; optional
  // context overrides must be positive whole numbers when present.
  var rowEls = $("rtRows").querySelectorAll(".rt-trow");
  var firstBad = ctxForm.bad || null;
  for (var i = 0; i < rowEls.length; i++) {
    var issue = rtRowIssue(rowEls[i]);
    var me = rowEls[i].querySelector(".rt-row-err");
    if (issue) {
      if (me) fieldErr(issue.input, me, issue.msg);
      else issue.input.setAttribute("aria-invalid", "true");
      if (!firstBad) firstBad = issue.input;
      ok = false;
    } else if (me) {
      // Clear the shared row error from every field it may have flagged.
      var fs = rowEls[i].querySelectorAll(".rt-f-model, .rt-f-ctxwin, .rt-f-maxout");
      for (var j = 0; j < fs.length; j++) fieldErr(fs[j], me, null);
    }
  }
  var targets = collectRouteTargets();
  var rowsErr = $("rtRowsErr");
  var rowsMsg = null;
  // A blank row is already flagged inline ("Pick a model for this target");
  // only complain about the group when the editor has no row at all.
  if (!rowEls.length) rowsMsg = t("rt.err.targetRequired");
  if (rowsMsg) {
    rowsErr.textContent = rowsMsg; rowsErr.classList.remove("hidden");
    ok = false;
  } else { rowsErr.classList.add("hidden"); rowsErr.textContent = ""; }
  if (!ok) {
    var bad = firstBad || $("routeDrawer").querySelector('[aria-invalid="true"]');
    if (bad) { bad.focus(); bad.scrollIntoView({ block: "nearest" }); }
    else if (rowsMsg) $("rtRows").scrollIntoView({ block: "nearest" });
    return;
  }
  // POST create / PUT partial update — a non-nil targets replaces the
  // whole target list (RoutingAliasPatch semantics). context_policy and
  // context_window always ride (window 0 clears a stale custom pair);
  // output_budget stays out of the patch under non-custom policies so a
  // previously stored budget is kept rather than silently cleared — the
  // form only edits it under Custom.
  var rm = rtReasonSaveMode();
  var body = { alias: alias, display_name: $("rName").value.trim(),
    enabled: $("rEnabled").checked,
    context_policy: ctxForm.policy,
    context_window: ctxForm.window,
    targets: targets,
    // Reasoning mode: "" = unset — on create the backend derives
    // legacy/auto; on edit it clears the stored mode so the alias
    // derives legacy/auto from the override rows (PROMPT §4: editing
    // unrelated fields must never convert a legacy alias). A non-empty
    // mode always carries fixed_effort ("" clears it) — required when
    // leaving fixed since fixed_effort is only valid under
    // reasoning_mode=fixed.
    reasoning_mode: rm.mode,
    fixed_effort: rm.mode !== "" ? rm.fixed : "" };
  if (ctxForm.policy === "custom") body.output_budget = ctxForm.budget;
  routeState.submitting = true;
  var btn = $("routeSubmit");
  btn.disabled = true;
  btn.innerHTML = '<span class="spinner"></span> ' + esc(t("common.loading"));
  api("/routing/aliases", {
    method: routeState.mode === "edit" ? "PUT" : "POST",
    body: JSON.stringify(body)
  }).then(function() {
    routeState.submitting = false;
    routeState.dirty = false;
    btn.disabled = false;
    btn.textContent = t(routeState.mode === "edit" ? "rt.saveSubmit" : "rt.createSubmit");
    removeLayer($("routeDrawer")); restoreFocus();
    toast(t(routeState.mode === "edit" ? "rt.saved" : "rt.created", { alias: alias }), "ok");
    fetchRouting(true);
  }).catch(function(e) {
    routeState.submitting = false;
    btn.disabled = false;
    btn.textContent = t(routeState.mode === "edit" ? "rt.saveSubmit" : "rt.createSubmit");
    if (isAuthErr(e)) return;
    // invalid_fixed_effort lands on the fixed-effort field, not the generic
    // alert — the admin sees exactly which control to fix.
    var code = String(e && (e.code || e.error_code || e.error) || "");
    var msg = String(e && e.message || e || "");
    if (code === "invalid_fixed_effort" ||
        msg.indexOf("invalid_fixed_effort") >= 0 ||
        msg.indexOf("fixed_effort") >= 0) {
      var fe = $("rFixedEffort"), fee = $("rFixedEffortErr");
      if (fe && fee) {
        fieldErr(fe, fee, t("rt.reason.errInvalid") +
          (msg && msg !== code ? " — " + msg : ""));
        fe.focus();
        return;
      }
    }
    showRouteAlert(e.message || String(e));
  });
}
function requestCloseRoute() {
  var btn = $("routeSubmit");
  if (routeState.submitting) return; // let the submit land — POST in flight
  if (routeState.dirty) {
    openConfirm({
      title: t("rt.discard"),
      danger: true, dangerText: t("common.discard"),
      onConfirm: function() {
        btn.disabled = false;
        btn.textContent = t(routeState.mode === "edit" ? "rt.saveSubmit" : "rt.createSubmit");
        routeEditVm = null;
        removeLayer($("routeDrawer")); restoreFocus();
      }
    });
    return;
  }
  btn.disabled = false;
  btn.textContent = t(routeState.mode === "edit" ? "rt.saveSubmit" : "rt.createSubmit");
  routeEditVm = null;
  removeLayer($("routeDrawer")); restoreFocus();
}

/* ---------- OpenCode config export (routing alias) ---------- */

var ocDebounce = null;
var ocSeq = 0;
var ocBusy = false;
var OC_WARN_KEYS = {
  legacy_policy: "rt.oc.warn.legacy",
  context_unknown: "rt.oc.warn.ctx",
  output_unknown: "rt.oc.warn.out",
  capabilities_unknown: "rt.oc.warn.caps",
  not_published: "rt.oc.warn.unpub",
  base_url_missing: "rt.oc.warn.base"
};

function ocDrawerOpen() {
  var d = $("ocDrawer");
  return !!(d && d.getAttribute("aria-hidden") === "false");
}

function openOCExport(vm) {
  var alias = String((vm && vm.alias) || "");
  if (!alias) return;
  if (ocDebounce) { clearTimeout(ocDebounce); ocDebounce = null; }
  var wasOpen = ocDrawerOpen();
  ocSeq++;
  hub.oc.alias = alias;
  hub.oc.provider = hub.ocPref.provider || "cliproxy";
  // Base URL priority: a user-edited pref > the CPAMC session apiBase > empty.
  // No origin guess: the management UI origin is not necessarily the public
  // inference host (and may be embedded behind another domain). An empty
  // base keeps the full config off with a base_url_missing warning until the
  // user types the real inference URL.
  hub.oc.base = hub.ocPref.base || cpamcApiBase() || "";
  hub.oc.tab = "id";
  hub.oc.data = null;
  ocBusy = false;
  $("ocProvider").value = hub.oc.provider;
  $("ocBase").value = hub.oc.base;
  $("ocEnv").value = "";
  $("ocApiKey").value = "";
  ocHideAlert();
  ocRefreshTexts();
  ocLoad();
  if (!wasOpen) openDrawer($("ocDrawer"));
}

function ocHideAlert() {
  var a = $("ocAlert");
  if (!a) return;
  a.classList.add("hidden"); a.textContent = "";
}
function ocShowAlert(msg) {
  var a = $("ocAlert");
  if (!a) return;
  a.textContent = String(msg || t("rt.fetchFail"));
  a.classList.remove("hidden");
}

function ocRefreshTexts() {
  if (!hub.oc.alias) return;
  $("ocTitle").textContent = t("rt.oc.title", { alias: hub.oc.alias });
  ocRenderAll();
}

function ocRenderAll() {
  ocRenderFields();
  ocRenderSummary();
  ocRenderTabs();
  ocRenderPreview();
}

function ocRenderFields() {
  var d = hub.oc.data || {};
  var env = typeof d.env_var === "string" ? d.env_var : "";
  var inp = $("ocEnv");
  if (inp.value !== env) inp.value = env;
  inp.placeholder = "—";
  inp.title = env;
  $("ocEnvHint").textContent = ocApiKeyValue()
    ? t("rt.oc.envHintInline")
    : t("rt.oc.envHint", { v: env || "—" });
  var qc = $("ocQualCopy");
  if (qc) {
    qc.setAttribute("aria-label", t("rt.copyId"));
    qc.setAttribute("title", t("rt.copyId"));
  }
}

function ocQualifiedId() {
  var d = hub.oc.data || {};
  var id = (typeof d.qualified_model_id === "string" && d.qualified_model_id) ||
    (typeof d.public_model_id === "string" && d.public_model_id) || "";
  return id || (hub.oc.alias ? "smart/" + hub.oc.alias : "");
}

function ocRenderSummary() {
  var qual = ocQualifiedId();
  var q = $("ocQualified");
  q.textContent = qual || "—";
  q.title = qual;
  ocRenderMeta();
  ocRenderWarnings();
}

function ocRenderMeta() {
  var box = $("ocMeta");
  clear(box);
  var d = hub.oc.data;
  var m = d && d.metadata;
  var has = false;
  if (m && typeof m === "object") {
    var ctx = Number(m.context);
    if (isFinite(ctx) && ctx > 0) {
      has = true;
      var c = el("span", "chip-id", rtCompactTokens(ctx) + " " + t("rt.ctx.contextUnit"));
      c.title = fmtNum(ctx) + " (" + rtSourceLabel(m.context_source) + ")";
      box.appendChild(c);
    }
    var out = Number(m.output);
    if (isFinite(out) && out > 0) {
      has = true;
      var o = el("span", "chip-id", rtCompactTokens(out) + " " + t("rt.ctx.outputUnit"));
      o.title = fmtNum(out) + " (" + rtSourceLabel(m.output_source) + ")";
      box.appendChild(o);
    }
    var mods = Array.isArray(m.input_modalities) ? m.input_modalities.filter(function(x) {
      return typeof x === "string" && x.trim() !== "";
    }) : [];
    if (mods.length) {
      has = true;
      var mc = el("span", "chip-id", t("rt.inputMods", { list: mods.join(", ") }));
      mc.title = mc.textContent;
      box.appendChild(mc);
    }
    if (m.tools === true) {
      has = true;
      box.appendChild(el("span", "chip-id", t("rt.oc.tools")));
    }
    if (m.advertised === false) {
      has = true;
      var lb = el("span", "badge soft", t("rt.ctx.nameLegacy"));
      lb.title = t("rt.oc.noMeta");
      box.appendChild(lb);
    }
  }
  if (!has) box.appendChild(el("span", "oc-nometa muted", t("rt.oc.noMeta")));
}

function ocWarnText(code, message) {
  var key = OC_WARN_KEYS[String(code || "")];
  if (key && (I18N[LANG][key] || I18N.en[key])) return t(key);
  return message ? String(message) : String(code || "");
}

function ocRenderWarnings() {
  var box = $("ocWarn");
  clear(box);
  var d = hub.oc.data;
  var warns = d && Array.isArray(d.warnings) ? d.warnings : [];
  warns.forEach(function(w) {
    var code = w && typeof w === "object" ? String(w.code || "") : "";
    var rawMsg = w && typeof w === "object" && typeof w.message === "string" ? w.message : "";
    var text = ocWarnText(code, rawMsg);
    if (!text) return;
    var row = el("div", "oc-warn-item");
    var ic = el("span", "oc-warn-ic"); ic.innerHTML = ICONS.warn;
    var txt = el("span", "oc-warn-txt", text);
    if (rawMsg && rawMsg !== text) txt.title = rawMsg;
    row.appendChild(ic); row.appendChild(txt);
    box.appendChild(row);
  });
  box.classList.toggle("hidden", !box.childNodes.length);
}

function ocRenderTabs() {
  var pairs = [
    ["id", $("ocTabId")],
    ["model", $("ocTabModel")],
    ["full", $("ocTabFull")]
  ];
  var active = null;
  pairs.forEach(function(p) {
    var on = hub.oc.tab === p[0];
    p[1].setAttribute("aria-selected", on ? "true" : "false");
    p[1].tabIndex = on ? 0 : -1;
    if (on) active = p[1];
  });
  if (active) $("ocPreview").setAttribute("aria-labelledby", active.id);
}

// The pasted API key stays client-side: it never rides the management
// request or touches storage. When present it rewrites the exported full
// config — env var removed, settings.apiKey set — so the copied JSON is
// drop-in for a host without env wiring.
function ocApiKeyValue() {
  var inp = $("ocApiKey");
  return inp ? String(inp.value || "").trim() : "";
}

function ocFullConfigObj() {
  var d = hub.oc.data;
  if (!d || !d.full_config || typeof d.full_config !== "object") return null;
  var obj = JSON.parse(JSON.stringify(d.full_config));
  var key = ocApiKeyValue();
  if (!key) return obj;
  var prov = hub.oc.provider || d.provider_id || "cliproxy";
  var provs = obj.providers;
  var p = provs && provs[prov];
  if (!p || typeof p !== "object") return obj;
  var settings = (p.settings && typeof p.settings === "object") ? p.settings : {};
  settings.apiKey = key;
  p.settings = settings;
  delete p.env;
  return obj;
}

function ocTabText() {
  var d = hub.oc.data;
  if (!d) return "";
  if (hub.oc.tab === "id") return ocQualifiedId();
  if (hub.oc.tab === "model") return d.models_fragment ? JSON.stringify(d.models_fragment, null, 2) : "";
  if (hub.oc.tab === "full") {
    var fc = ocFullConfigObj();
    return fc ? JSON.stringify(fc, null, 2) : "";
  }
  return "";
}

function ocRenderMergeHint() {
  var hint = $("ocMergeHint");
  var d = hub.oc.data;
  var prov = hub.oc.provider || (d && d.provider_id) || "cliproxy";
  var path = (d && d.provider_id === prov && typeof d.models_path === "string" && d.models_path)
    ? d.models_path : "providers." + prov + ".models";
  hint.textContent = t("rt.oc.mergeHint", { path: path });
  hint.classList.toggle("hidden", hub.oc.tab !== "model");
}

function ocRenderPreview() {
  var code = $("ocPre");
  if (!code) return;
  var d = hub.oc.data;
  var tab = hub.oc.tab;
  var text = "";
  var obj = null;
  if (!d) {
    text = ocBusy ? t("rt.oc.loading") : "";
  } else if (tab === "id") {
    text = ocQualifiedId();
  } else if (tab === "model") {
    if (d.models_fragment) obj = d.models_fragment;
    else text = t("rt.oc.noMeta");
  } else if (tab === "full") {
    obj = ocFullConfigObj();
    if (!obj) {
      text = t("rt.oc.fullMissing");
      var bm = ocWarnMessage("base_url_missing");
      if (bm) text += "\n" + bm;
    }
  }
  if (obj) code.innerHTML = ocHighlight(obj, 2);
  else code.textContent = text;
  ocRenderMergeHint();
  ocRenderActions();
}

function ocRenderActions() {
  var btn = $("ocCopy");
  if (!btn) return;
  btn.disabled = !hub.oc.data || !ocTabText();
}

function ocWarnMessage(code) {
  var d = hub.oc.data;
  var warns = d && Array.isArray(d.warnings) ? d.warnings : [];
  for (var i = 0; i < warns.length; i++) {
    var w = warns[i];
    if (w && typeof w === "object" && String(w.code || "") === code)
      return ocWarnText(w.code, w.message);
  }
  return "";
}

// Highlight a JSON value without ever injecting unescaped text: every
// literal chunk and every token is passed through esc() first.
function ocHighlight(value, indent) {
  indent = indent == null ? 2 : indent;
  var raw;
  try {
    raw = typeof value === "string" ? value : JSON.stringify(value, null, indent);
  } catch (e) { raw = String(value); }
  if (raw == null) return "";
  var re = /"(?:\\u[a-fA-F0-9]{4}|\\[^u]|[^\\"])*"|-?\d+(?:\.\d+)?(?:[eE][+\-]?\d+)?|\b(?:true|false|null)\b/g;
  var out = "", last = 0, m;
  while ((m = re.exec(raw))) {
    out += esc(raw.slice(last, m.index));
    var tok = m[0], cls;
    if (tok.charAt(0) === '"') {
      cls = /^\s*:/.test(raw.slice(m.index + tok.length)) ? "oc-tok-k" : "oc-tok-s";
    } else if (/^(true|false|null)$/.test(tok)) {
      cls = "oc-tok-b";
    } else {
      cls = "oc-tok-n";
    }
    out += '<span class="' + cls + '">' + esc(tok) + "</span>";
    last = m.index + tok.length;
  }
  out += esc(raw.slice(last));
  return out;
}

function ocSelectTab(tab, focusTab) {
  if (tab !== "id" && tab !== "model" && tab !== "full") return;
  hub.oc.tab = tab;
  ocRenderTabs();
  ocRenderPreview();
  if (focusTab) {
    var b = tab === "id" ? $("ocTabId") : tab === "model" ? $("ocTabModel") : $("ocTabFull");
    if (b) b.focus();
  }
}

function ocScheduleLoad() {
  if (ocDebounce) clearTimeout(ocDebounce);
  ocDebounce = setTimeout(function() {
    ocDebounce = null;
    ocLoad();
  }, 350);
}

function ocLoad() {
  if (!hub.oc.alias) return;
  if (ocDebounce) { clearTimeout(ocDebounce); ocDebounce = null; }
  var seq = ++ocSeq;
  var dr = $("ocDrawer");
  ocBusy = true;
  if (dr) dr.setAttribute("aria-busy", "true");
  ocHideAlert();
  ocRenderPreview();
  var path = "/routing/opencode?alias=" + encodeURIComponent(hub.oc.alias) +
    "&provider=" + encodeURIComponent(hub.oc.provider) +
    "&baseURL=" + encodeURIComponent(hub.oc.base);
  api(path).then(function(d) {
    if (seq !== ocSeq) return;
    ocBusy = false;
    if (dr) dr.setAttribute("aria-busy", "false");
    hub.oc.data = (d && typeof d === "object") ? d : {};
    if (!ocDrawerOpen()) return;
    ocRenderAll();
  }).catch(function(e) {
    if (seq !== ocSeq) return;
    ocBusy = false;
    if (dr) dr.setAttribute("aria-busy", "false");
    if (isAuthErr(e)) return;
    if (!ocDrawerOpen()) return;
    // Keep the last good payload/preview; only the alert is replaced.
    ocShowAlert(e && e.message ? String(e.message) : t("rt.fetchFail"));
    ocRenderPreview();
  });
}

function ocSyncPrefs() {
  hub.ocPref = { provider: hub.oc.provider, base: hub.oc.base };
  saveOCPref();
}

function ocCopyFail() {
  toast(t("rt.oc.copyFail"), "err");
  ocShowAlert(t("rt.oc.copyFail"));
}

function ocCopyCurrent() {
  var txt = ocTabText();
  if (!hub.oc.data || !txt) return;
  var modeKey = hub.oc.tab === "id" ? "rt.oc.tabId"
    : hub.oc.tab === "model" ? "rt.oc.tabModel" : "rt.oc.tabFull";
  var label = t(modeKey);
  var qual = ocQualifiedId();
  if (qual) label += " · " + qual;
  copyText(txt, function() {
    toast(t("rt.oc.copied", { label: label }), "ok");
  }, ocCopyFail);
}

function ocCopyQualified() {
  var qual = ocQualifiedId();
  if (!qual) return;
  copyText(qual, function() {
    toast(t("rt.oc.copied", { label: qual }), "ok");
  }, ocCopyFail);
}

function requestCloseOC() {
  if (ocDebounce) { clearTimeout(ocDebounce); ocDebounce = null; }
  ocSeq++;
  ocBusy = false;
  var dr = $("ocDrawer");
  if (dr) dr.setAttribute("aria-busy", "false");
  hub.ocPref = { provider: hub.oc.provider, base: hub.oc.base };
  saveOCPref();
  removeLayer($("ocDrawer"));
  restoreFocus();
}

/* ---------- status poll (only while detail open) ---------- */

function startStatusPoll() {
  stopStatusPoll();
  statusPollTimer = setInterval(function() {
    if (!detail.open) { stopStatusPoll(); return; }
    // An open dropdown lives outside the layer re-render; rebuilding now
    // would detach its anchor. Let the user finish, poll next tick.
    if (menuEl) return;
    api("/status").then(function(st) {
      app.status = st;
      app.adapters = st.adapters || [];
      renderAll();
      syncDetailAfterLoad();
    }).catch(function() {});
  }, 15000);
}
function stopStatusPoll() {
  if (statusPollTimer) { clearInterval(statusPollTimer); statusPollTimer = null; }
  ccStopPoll();
}

/* ======================================================================
   usage analytics — frozen GET /usage/* contract (docs/USAGE_ANALYTICS_PLAN §8)
   Read-only: fetch + cursor pagination + CSV download. All token math is
   display-only; missing counters stay null and render as "—", never 0.
   ====================================================================== */

var usageSeq = 0; // invalidates in-flight responses after filter/tab reset
// Chart palette: var(--ug-cN, fallback) so themes can override; fallbacks
// are the CPAMC warm-neutral tones tuned for both light and dark.
var USAGE_N_COLORS = 8;
var USAGE_COLOR_FB = [
  "#b5623f", "#5f7f5b", "#54748f", "#a37a36",
  "#7f6394", "#8a6a52", "#4f857d", "#a15572"
];
var USAGE_RANGES = ["today", "yesterday", "7d", "30d", "month", "all", "custom"];
var USAGE_STATUSES = ["success", "failed", "exhausted", "interrupted"];

/* ---------- pure helpers (extracted by poc/tests/ui_usage.mjs) ---------- */

function usageIsoDay(d) {
  var m = d.getMonth() + 1, dd = d.getDate();
  return d.getFullYear() + "-" + (m < 10 ? "0" : "") + m +
    "-" + (dd < 10 ? "0" : "") + dd;
}
function usageDayAfter(day) {
  var d = new Date(day + "T00:00:00");
  if (isNaN(d.getTime())) return day;
  d.setDate(d.getDate() + 1);
  return usageIsoDay(d);
}
function usageParseDay(s) {
  var d = new Date(s + "T00:00:00");
  return isNaN(d.getTime()) ? null : d;
}
function usageTz() {
  var tz = hub && hub.usageFilter && hub.usageFilter.timezone;
  if (tz) return tz;
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch (e) { return "UTC"; }
}
// The backend interprets a date-only "from" as 00:00 in `timezone`, and a
// date-only "to" as that day at 00:00. Presets ending today therefore send
// to=now (RFC3339); a custom end date sends the day *after* so the chosen
// day is fully included. `oldest` is status.oldest_retained_at ("all").
function usageRangeParams(range, now, oldest, customFrom, customTo) {
  now = now || new Date();
  var today = usageIsoDay(now);
  var tomorrow = usageDayAfter(today); // "to" is exclusive on the backend
  var day = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  var out = null;
  if (range === "today") {
    out = { from: today, to: tomorrow };
  } else if (range === "yesterday") {
    day.setDate(day.getDate() - 1);
    out = { from: usageIsoDay(day), to: today };
  } else if (range === "30d") {
    day.setDate(day.getDate() - 29);
    out = { from: usageIsoDay(day), to: tomorrow };
  } else if (range === "month") {
    out = { from: usageIsoDay(new Date(now.getFullYear(), now.getMonth(), 1)), to: tomorrow };
  } else if (range === "all") {
    var oldTs = oldest ? Date.parse(oldest) : NaN;
    if (isNaN(oldTs) || oldTs <= 0) {
      day.setDate(day.getDate() - 364);
      out = { from: usageIsoDay(day), to: tomorrow };
    } else {
      out = { from: usageIsoDay(new Date(oldTs)), to: tomorrow };
    }
  } else if (range === "custom") {
    var f = customFrom || today;
    var t2 = customTo || today;
    out = { from: f, to: usageDayAfter(t2) };
  } else { // 7d default, also normalizes unknown values
    day.setDate(day.getDate() - 6);
    out = { from: usageIsoDay(day), to: tomorrow };
  }
  // Backend requires from < to: collapse to a single day window.
  var fd = usageParseDay(out.from);
  var td = usageParseDay(out.to);
  if (fd && td && fd.getTime() >= td.getTime()) out.to = usageDayAfter(out.from);
  return out;
}
// Token compaction: up to 2 decimals, trailing zeros trimmed.
// 850 → "850", 12500 → "12.5K", 256000 → "256K", 1250000 → "1.25M",
// 42850000 → "42.85M", 1020000000 → "1.02B". Exact value goes in title.
function fmtTokens(n) {
  if (n === null || n === undefined || n === "") return "—";
  n = Number(n);
  if (!isFinite(n)) return "—";
  var sign = n < 0 ? "-" : "";
  var v = Math.abs(n);
  var units = ["", "K", "M", "B", "T"];
  var u = 0;
  while (u < units.length - 1 && Math.round(v * 100) / 100 >= 1000) {
    v = v / 1000; u++;
  }
  var s = v.toFixed(2);
  if (s.indexOf(".") !== -1) s = s.replace(/0+$/, "").replace(/\.$/, "");
  return sign + s + units[u];
}
// Exact-value tooltip text: "Input tokens: 12,500".
function usageExact(label, v) {
  var num;
  try { num = Number(v).toLocaleString("en-US"); }
  catch (e) { num = String(v); }
  return label + ": " + num;
}
// Stability: one model always hashes to one palette slot.
function usageHash(s) {
  var h = 0;
  for (var i = 0; i < String(s).length; i++) {
    h = ((h << 5) - h + String(s).charCodeAt(i)) | 0;
  }
  return h < 0 ? -h : h;
}
function usageColorFor(modelId, idx) {
  var i = typeof idx === "number" ? idx : usageHash(modelId) % USAGE_N_COLORS;
  var n = (i % USAGE_N_COLORS + USAGE_N_COLORS) % USAGE_N_COLORS + 1;
  return "var(--chart-" + n + ", " + USAGE_COLOR_FB[n - 1] + ")";
}
// CSV download name: server Content-Disposition wins, else the documented
// provider-hub-usage-<kind>-<date>.csv pattern.
function csvFilename(disposition, kind, dateStr) {
  var name = "";
  if (disposition) {
    var m = /filename\*?=(?:UTF-8'')?["']?([^;"']+)/i.exec(disposition);
    if (m) { try { name = decodeURIComponent(m[1].trim()); } catch (e) { name = m[1].trim(); } }
  }
  name = name.replace(/[\\/:*?"<>|]/g, "_");
  if (!name) name = "provider-hub-usage-" + kind + "-" + (dateStr || usageIsoDay(new Date())) + ".csv";
  if (!/\.csv$/i.test(name)) name += ".csv";
  return name;
}
// Backend share is 0..1; tolerate 0..100 sources.
function usageSharePct(v) {
  v = Number(v);
  if (!isFinite(v)) return 0;
  if (v <= 1) v = v * 100;
  return Math.round(v * 10) / 10;
}
function usageDur(ms) {
  ms = Math.max(0, Number(ms) || 0);
  if (ms < 1000) return t("usageTab.durMs", { n: Math.round(ms) });
  if (ms < 60000) return t("usageTab.durSec", { n: Math.round(ms / 100) / 10 });
  var m = Math.floor(ms / 60000);
  var s = Math.round((ms - m * 60000) / 1000);
  return t("usageTab.durMinSec", { m: m, s: s });
}
// Sum one token field over attempts; null everywhere means "unknown" (—).
function usageReqTotals(row, field) {
  var seen = false, sum = 0;
  (row.attempts || []).forEach(function(a) {
    if (typeof a[field] === "number") { seen = true; sum += a[field]; }
  });
  return seen ? sum : null;
}
// Distinct reasoning levels across a request's attempts → single level,
// "Mixed", or "" when upstream reported none.
function usageReqReasoning(attempts) {
  var set = {};
  (attempts || []).forEach(function(a) {
    var r = a.reasoning || "default";
    set[r] = true;
  });
  var keys = Object.keys(set);
  if (!keys.length) return "";
  if (keys.length > 1) return t("usageTab.reasoning.mixed");
  return keys[0] === "default" ? t("usageTab.reasoning.default") : keys[0];
}
function usageReqStatusOf(row) {
  var st = row.status || "";
  var m = { cls: "", label: t("usageTab.unknown") };
  if (st === "success") m = { cls: "ok", label: t("usageTab.status.success") };
  else if (st === "failed") m = { cls: "bad", label: t("usageTab.status.failed") };
  else if (st === "exhausted") m = { cls: "bad", label: t("usageTab.status.exhausted") };
  else if (st === "interrupted") m = { cls: "stale", label: t("usageTab.status.interrupted") };
  else if (st === "canceled" || st === "cancelled") m = { cls: "stale", label: t("usageTab.status.canceled") };
  else if (st === "in_progress") m = { cls: "paused", label: t("usageTab.status.in_progress") };
  return m;
}

/* ---------- api ---------- */

function usageOldest() {
  var st = hub.usageStatus;
  return st && st.oldest_retained_at ? st.oldest_retained_at : "";
}
function usageQuery(extra) {
  var f = hub.usageFilter;
  var r = usageRangeParams(f.range, new Date(), usageOldest(), f.from, f.to);
  var pairs = [];
  function add(k, v) {
    if (v !== undefined && v !== null && v !== "") {
      pairs.push(encodeURIComponent(k) + "=" + encodeURIComponent(v));
    }
  }
  add("from", r.from); add("to", r.to); add("timezone", usageTz());
  add("virtual_model", f.virtual_model);
  add("target_model", f.target_model);
  add("provider", f.provider);
  add("status", f.status);
  if (extra) Object.keys(extra).forEach(function(k) { add(k, extra[k]); });
  return pairs.length ? "?" + pairs.join("&") : "";
}
function usageRowsPayload(v) {
  // Current shape {from,to,timezone,rows:[]}; tolerate a bare array.
  if (Array.isArray(v)) return v;
  if (v && Array.isArray(v.rows)) return v.rows;
  return [];
}
function resetUsageData() {
  usageSeq++; // stale responses must not overwrite the new filter's data
  hub.usageLoading = false;
  hub.usageErr = null; hub.usageStale = false; hub.usageCollected = false;
  hub.usageSummary = null; hub.usageTimeseries = null;
  hub.usageVirtualModels = null; hub.usageModels = null;
  hub.usageReqRows = []; hub.usageReqCursor = null;
  hub.usageReqMoreLoading = false; hub.usageReqMoreLoaded = false;
}
// Full refresh of every usage section. opts.req=false skips the request
// history page-1 reload (polls keep the user's loaded "more" pages).
function fetchUsageAll(silent, opts) {
  if (hub.usageLoading) return;
  opts = opts || {};
  var seq = ++usageSeq;
  hub.usageLoading = true;
  if (!silent) { hub.usageErr = null; renderUsage(true); }
  var tasks = [
    api("/usage/status"),
    api("/usage/summary" + usageQuery()),
    api("/usage/timeseries" + usageQuery({ granularity: "auto" })),
    api("/usage/virtual-models" + usageQuery()),
    api("/usage/models" + usageQuery({ virtuals: "1" }))
  ];
  // Polls pass req=false once the user paged forward, so loaded "more"
  // pages are not yanked away every 30s.
  var wantReq = opts.req !== false;
  tasks.push(wantReq ? api("/usage/requests" + usageQuery({ limit: "50" })) : null);
  Promise.all(tasks.map(function(p) {
    if (!p) return { ok: true, skip: true };
    return p.then(function(v) { return { ok: true, v: v }; },
      function(e) { return { ok: false, e: e }; });
  })).then(function(res) {
    if (seq !== usageSeq) return;
    hub.usageLoading = false;
    if (res.some(function(r) { return !r.ok && isAuthErr(r.e); })) return;
    if (res[0].ok) hub.usageStatus = res[0].v || {};
    if (res[1].ok) {
      hub.usageSummary = res[1].v || {};
      hub.usageErr = null; hub.usageStale = false;
      hub.usageCollected = true;
    } else if (!res[1].skip) {
      if (hub.usageCollected) hub.usageStale = true;
      else hub.usageErr = res[1].e;
    }
    if (res[2].ok) hub.usageTimeseries = res[2].v || {};
    if (res[3].ok) hub.usageVirtualModels = usageRowsPayload(res[3].v);
    if (res[4].ok) hub.usageModels = usageRowsPayload(res[4].v);
    if (res[5].ok && !res[5].skip) {
      var page = res[5].v || {};
      hub.usageReqRows = Array.isArray(page.rows) ? page.rows : [];
      hub.usageReqCursor = page.next_cursor || null;
      hub.usageReqMoreLoaded = false;
    }
    renderUsage(false);
  });
}
function loadMoreUsageRequests() {
  if (hub.usageReqMoreLoading || !hub.usageReqCursor) return;
  hub.usageReqMoreLoading = true;
  var seq = usageSeq;
  renderUsage(true);
  api("/usage/requests" + usageQuery({ limit: "50", cursor: hub.usageReqCursor }))
    .then(function(page) {
      if (seq !== usageSeq) return;
      hub.usageReqMoreLoading = false;
      page = page || {};
      (Array.isArray(page.rows) ? page.rows : []).forEach(function(r) {
        hub.usageReqRows.push(r);
      });
      hub.usageReqCursor = page.next_cursor || null;
      hub.usageReqMoreLoaded = true;
      renderUsage(true);
    }).catch(function(e) {
      if (seq !== usageSeq) return;
      hub.usageReqMoreLoading = false;
      toast(e && e.message ? e.message : t("usageTab.fetchFail"), "error");
      renderUsage(true);
    });
}

/* ---------- poll: 30s, active tab + visible document only ---------- */

function startUsagePoll() {
  stopUsagePoll();
  usagePollTimer = setInterval(usageTick, USAGE_POLL_MS);
}
function stopUsagePoll() {
  if (usagePollTimer) { clearInterval(usagePollTimer); usagePollTimer = null; }
}
function usageTick() {
  if (hub.view !== "usage" || !app.authed ||
      document.visibilityState !== "visible") { stopUsagePoll(); return; }
  // Never poll while a CSV export or a "load more" fetch is in flight, and
  // don't yank a menu/list selection mid-click.
  if (menuEl || hub.usageExporting || hub.usageReqMoreLoading) return;
  fetchUsageAll(true, { req: !hub.usageReqMoreLoaded });
}
function usageVisibility() {
  if (document.visibilityState === "visible") {
    if (hub.view === "usage" && app.authed) {
      startUsagePoll();
      fetchUsageAll(true, { req: false });
    }
  } else {
    stopUsagePoll();
  }
}

/* ---------- csv export ---------- */

// Raw fetch for the CSV endpoint: same Bearer scoping as apiFetch but keeps
// the response blob + Content-Disposition for the download.
function apiFetchRaw(url, opts) {
  opts = opts || {};
  opts.headers = Object.assign(
    { "Authorization": "Bearer " + mgmtKey() }, opts.headers || {});
  return fetch(url, opts).then(function(r) {
    setConn("connected");
    if (r.status === 401 || r.status === 403) {
      return r.text().then(function() {
        setKey(""); stopAll(); stopStatusPoll();
        detail.open = false; app.status = null;
        closeAllLayers();
        showKey(t("auth.rejected"));
        throw new Error("__auth__");
      });
    }
    if (!r.ok) {
      return r.text().then(function(txt) {
        var j = null; try { j = JSON.parse(txt); } catch (e) {}
        var msg = (j && j.error && j.error.message) || ("HTTP " + r.status);
        var err = new Error(msg); err.httpStatus = r.status;
        throw err;
      });
    }
    return r.blob().then(function(b) {
      return { blob: b, disposition: r.headers.get("Content-Disposition") };
    });
  }).catch(function(e) {
    if (!isAuthErr(e) && !(e && e.httpStatus)) setConn("offline");
    throw e;
  });
}
// The export endpoint caps the window at 90 days (plan §8); clamp "all"
// and note the clamp so the file's range is never silently wrong.
function usageExportClamped() {
  var r = usageRangeParams(hub.usageFilter.range, new Date(), usageOldest(),
    hub.usageFilter.from, hub.usageFilter.to);
  var from = Date.parse(r.from);
  var to = Date.parse(r.to);
  var clamped = false;
  if (isNaN(from)) { from = Date.parse(usageIsoDay(new Date())) - 7 * 864e5; }
  if (isNaN(to)) to = Date.now();
  var max = 89 * 864e5;
  if (to - from > max) { from = to - max; clamped = true; }
  return {
    from: usageIsoDay(new Date(from)),
    // RFC3339 to passes through; date-only stays date-only (backend reads
    // it as 00:00 in `timezone`, matching the display range).
    to: r.to.length === 10 ? r.to : new Date(to).toISOString(),
    clamped: clamped
  };
}
function exportUsage(kind) {
  if (hub.usageExporting) return;
  hub.usageExporting = true;
  var er = usageExportClamped();
  var f = hub.usageFilter;
  var pairs = [];
  function add(k, v) {
    if (v !== undefined && v !== null && v !== "") {
      pairs.push(encodeURIComponent(k) + "=" + encodeURIComponent(v));
    }
  }
  add("from", er.from); add("to", er.to); add("timezone", usageTz());
  add("virtual_model", f.virtual_model); add("target_model", f.target_model);
  add("provider", f.provider); add("status", f.status);
  add("kind", kind); add("format", "csv");
  var q = "?" + pairs.join("&");
  var btn = $("usageExport");
  if (btn) btn.disabled = true;
  apiFetchRaw(API + "/usage/export" + q).then(function(res) {
    var name = csvFilename(res.disposition, kind);
    var url = URL.createObjectURL(res.blob);
    var a = document.createElement("a");
    a.href = url; a.download = name;
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(function() { URL.revokeObjectURL(url); }, 1500);
    toast(t("usageTab.exported", { kind: t("usageTab.export." + kind) }), "ok");
    if (er.clamped) toast(t("usageTab.exportClamped"), "info");
  }).catch(function(e) {
    if (!isAuthErr(e)) {
      toast((e && e.message) || t("usageTab.exportFail"), "error");
    }
  }).then(function() {
    hub.usageExporting = false;
    if (btn) btn.disabled = false;
  });
}
function openUsageExportMenu(anchor) {
  if (menuEl && menuAnchor === anchor) { closeMenu(); return; }
  closeMenu();
  var m = el("div", "menu");
  m.setAttribute("role", "menu");
  ["requests", "virtual-models", "models"].forEach(function(k) {
    m.appendChild(menuItem("download", t("usageTab.export." + k), false, function() {
      exportUsage(k);
    }));
  });
  showMenu(m, anchor);
}

/* ---------- render: orchestration ---------- */

function renderUsage(force) {
  var panel = $("viewUsage");
  if (!panel) return;
  var sig = viewSig({
    f: hub.usageFilter, s: hub.usageStatus, sum: hub.usageSummary,
    ts: hub.usageTimeseries, vm: hub.usageVirtualModels,
    m: hub.usageModels, r: hub.usageReqRows, c: hub.usageReqCursor,
    err: hub.usageErr, st: hub.usageStale, load: hub.usageLoading,
    lang: LANG
  });
  if (!force && sig === hub.usageSig) return;
  hub.usageSig = sig;
  var tk = captureFocusToken(panel);
  renderUsageFilters(false);
  renderUsageNotes();
  renderUsageStats();
  renderUsageBody();
  restoreFocusToken(panel, tk);
}

/* ---------- render: shared filter bar ---------- */

function usageFilterSig() {
  return viewSig({
    f: hub.usageFilter, lang: LANG,
    v: (hub.usageVirtualModels || []).map(function(r) {
      return r.virtual_model_id + "|" + (r.virtual_model_name || "");
    }),
    m: (hub.usageModels || []).map(function(r) {
      return r.target_model_id + "|" + (r.target_provider || "");
    })
  });
}
function renderUsageFilters(force) {
  var host = $("usageFilters");
  if (!host) return;
  var sig = usageFilterSig();
  if (!force && sig === hub.usageFilterSig && host.childNodes.length) return;
  hub.usageFilterSig = sig;
  var f = hub.usageFilter;
  var tk = captureFocusToken(host);
  clear(host);

  var row1 = el("div", "ug-filter-row");
  var presets = el("div", "chips ug-presets");
  USAGE_RANGES.forEach(function(r) {
    var b = document.createElement("button");
    b.type = "button"; b.className = "chip";
    b.textContent = t("usageTab.range." + r);
    b.setAttribute("aria-pressed", f.range === r ? "true" : "false");
    b.setAttribute("data-fid", "usage-range-" + r);
    b.addEventListener("click", function() { usageSetRange(r); });
    presets.appendChild(b);
  });
  row1.appendChild(presets);
  if (f.range === "custom") {
    var custom = el("div", "ug-custom");
    custom.appendChild(usageDateField("usageTab.filter.customFrom",
      "usage-from", f.from, function(v) { usageSetCustom("from", v); }));
    custom.appendChild(usageDateField("usageTab.filter.customTo",
      "usage-to", f.to, function(v) { usageSetCustom("to", v); }));
    row1.appendChild(custom);
  }
  host.appendChild(row1);

  var row2 = el("div", "ug-selects");
  row2.appendChild(usageSel("usageTab.filter.virtual", "usage-virtual",
    f.virtual_model, usageVirtualOptions(), function(v) {
      usageSetFilter("virtual_model", v);
    }));
  row2.appendChild(usageSel("usageTab.filter.target", "usage-target",
    f.target_model, usageTargetOptions(), function(v) {
      usageSetFilter("target_model", v);
    }));
  row2.appendChild(usageSel("usageTab.filter.provider", "usage-provider",
    f.provider, usageProviderOptions(), function(v) {
      usageSetFilter("provider", v);
    }));
  var statOpts = USAGE_STATUSES.map(function(s) {
    return { value: s, label: t("usageTab.status." + s) };
  });
  row2.appendChild(usageSel("usageTab.filter.status", "usage-status",
    f.status, statOpts, function(v) { usageSetFilter("status", v); }));
  var reset = document.createElement("button");
  reset.className = "btn secondary sm ug-reset";
  reset.type = "button"; reset.setAttribute("data-fid", "usage-reset");
  reset.textContent = t("usageTab.filter.reset");
  reset.addEventListener("click", usageResetFilters);
  row2.appendChild(reset);
  host.appendChild(row2);
  restoreFocusToken(host, tk);
}
function usageDateField(labelKey, fid, value, onChange) {
  var lab = el("label", "ug-field");
  lab.appendChild(el("span", "ug-field-label", t(labelKey)));
  var inp = document.createElement("input");
  inp.className = "input"; inp.type = "date";
  inp.value = value || "";
  inp.setAttribute("data-fid", fid);
  inp.addEventListener("change", function() { onChange(inp.value); });
  lab.appendChild(inp);
  return lab;
}
function usageSel(labelKey, fid, value, options, onChange) {
  var lab = el("label", "ug-field");
  lab.appendChild(el("span", "ug-field-label", t(labelKey)));
  var sel = document.createElement("select");
  sel.className = "input"; sel.setAttribute("data-fid", fid);
  var all = document.createElement("option");
  all.value = ""; all.textContent = t("usageTab.filter.all");
  sel.appendChild(all);
  var seen = {};
  options.forEach(function(o) {
    if (!o.value || seen[o.value]) return;
    seen[o.value] = true;
    var op = document.createElement("option");
    op.value = o.value; op.textContent = o.label || o.value;
    sel.appendChild(op);
  });
  // Keep a persisted selection visible even when the current window has
  // no rows for it — otherwise the select would lie by showing "All".
  if (value && !seen[value]) {
    var op = document.createElement("option");
    op.value = value; op.textContent = value;
    sel.appendChild(op);
  }
  sel.value = value || "";
  if (sel.value !== (value || "")) sel.value = ""; // unreachable value → All
  sel.addEventListener("change", function() { onChange(sel.value); });
  lab.appendChild(sel);
  return lab;
}
function usageVirtualOptions() {
  return (hub.usageVirtualModels || []).map(function(r) {
    return {
      value: r.virtual_model_id || "",
      label: (r.virtual_model_name || r.virtual_model_id) +
        (r.virtual_model_name && r.virtual_model_name !== r.virtual_model_id
          ? " (" + r.virtual_model_id + ")" : "")
    };
  });
}
function usageTargetOptions() {
  var seen = {}, out = [];
  (hub.usageModels || []).forEach(function(r) {
    var id = r.target_model_id || "";
    if (id && !seen[id]) { seen[id] = true; out.push({ value: id, label: id }); }
  });
  return out;
}
function usageProviderOptions() {
  var seen = {}, out = [];
  (hub.usageModels || []).forEach(function(r) {
    var p = r.target_provider || "";
    if (p && !seen[p]) { seen[p] = true; out.push({ value: p, label: p }); }
  });
  return out;
}
function usageSetRange(r) {
  if (hub.usageFilter.range === r) {
    renderUsageFilters(true);
    return;
  }
  hub.usageFilter.range = r;
  saveUsageFilter();
  resetUsageData();
  renderUsageFilters(true);
  renderUsage(true);
  fetchUsageAll(false);
}
function usageSetCustom(key, v) {
  hub.usageFilter[key] = v;
  // Keep the window ordered: a start after the end (or vice versa) moves
  // the other bound to the same day instead of silently submitting an
  // inverted range the backend would reject.
  if (key === "from" && hub.usageFilter.to && v && hub.usageFilter.to < v) {
    hub.usageFilter.to = v;
  }
  if (key === "to" && hub.usageFilter.from && v && v < hub.usageFilter.from) {
    hub.usageFilter.from = v;
  }
  saveUsageFilter();
  resetUsageData();
  renderUsage(true);
  fetchUsageAll(false);
}
function usageSetFilter(key, v) {
  hub.usageFilter[key] = v;
  saveUsageFilter();
  resetUsageData();
  renderUsage(true);
  fetchUsageAll(false);
}
function usageResetFilters() {
  var tz = hub.usageFilter.timezone;
  hub.usageFilter = {
    range: "7d", from: "", to: "",
    virtual_model: "", target_model: "", provider: "", status: "",
    timezone: tz
  };
  saveUsageFilter();
  resetUsageData();
  renderUsageFilters(true);
  renderUsage(true);
  fetchUsageAll(false);
}

/* ---------- render: banners / notes ---------- */

function usageBanner(cls, icon, text) {
  var b = el("div", "qstale" + (cls ? " " + cls : ""));
  var ic = el("span", "qstale-ic"); ic.innerHTML = icon;
  var txt = el("div", "qstale-txt"); txt.textContent = text;
  b.appendChild(ic); b.appendChild(txt);
  return b;
}
function renderUsageNotes() {
  var host = $("usageNotes");
  if (!host) return;
  clear(host);
  var st = hub.usageStatus || {};
  if (hub.usageStale) {
    host.appendChild(usageBanner("", ICONS.warn, t("usageTab.stale")));
  }
  if (st.enabled === false) {
    host.appendChild(usageBanner("", ICONS.power, t("usageTab.disabled")));
  }
  if (st.error) {
    host.appendChild(usageBanner("ug-banner-err", ICONS.warn,
      t("usageTab.storageError") + ": " + String(st.error).slice(0, 200)));
  }
  if (st.dropped_records > 0) {
    host.appendChild(usageBanner("", ICONS.warn,
      t("usageTab.bannerDropped", { n: fmtNum(st.dropped_records) })));
  }
  if (st.write_errors > 0) {
    host.appendChild(usageBanner("", ICONS.warn,
      t("usageTab.bannerWrite", { n: fmtNum(st.write_errors) })));
  }
  var meta = [];
  if (st.collecting_since) meta.push(t("usageTab.collecting", { t: fmtDateTime(st.collecting_since) }));
  if (st.oldest_retained_at) meta.push(t("usageTab.oldest", { t: fmtDateTime(st.oldest_retained_at) }));
  if (st.retention_days) meta.push(t("usageTab.retention", { n: fmtNum(st.retention_days) }));
  var sum = hub.usageSummary;
  var cov = sum && sum.coverage;
  if (cov && cov.attempts_total > 0 && cov.attempts_with_usage < cov.attempts_total) {
    host.appendChild(usageBanner("ug-banner-info", ICONS.info, t("usageTab.partial")));
  }
  if (meta.length) {
    var p = el("p", "ug-meta");
    p.textContent = meta.join(" · ");
    host.appendChild(p);
  }
}

/* ---------- render: stat cards + secondary row ---------- */

function usageTotals() {
  return (hub.usageSummary && hub.usageSummary.totals) || {};
}
function renderUsageStats() {
  var box = $("usageStats");
  if (!box) return;
  var loading = hub.usageLoading && !hub.usageSummary;
  var tt = usageTotals();
  var defs = [
    { label: t("usageTab.totalTokens"), ic: "gauge",
      val: "—", title: t("usageTab.totalTokensHint") },
    { label: t("usageTab.requests"), ic: "list",
      val: "—", title: t("usageTab.requestsHint") },
    { label: t("usageTab.input"), ic: "download",
      val: "—", title: t("usageTab.inputHint") },
    { label: t("usageTab.output"), ic: "chart",
      val: "—", title: t("usageTab.outputHint") }
  ];
  if (hub.usageSummary) {
    defs[0].val = fmtTokens(tt.total_tokens);
    defs[0].title = usageExact(defs[0].label, tt.total_tokens) +
      " — " + defs[0].title;
    defs[1].val = fmtNum(tt.requests || 0);
    defs[1].title = usageExact(defs[1].label, tt.requests || 0) +
      " — " + defs[1].title;
    defs[2].val = fmtTokens(tt.input_tokens);
    defs[2].title = usageExact(defs[2].label, tt.input_tokens) +
      " — " + defs[2].title;
    defs[3].val = fmtTokens(tt.output_tokens);
    defs[3].title = usageExact(defs[3].label, tt.output_tokens) +
      " — " + defs[3].title;
  }
  renderStatCards("usageStats", defs, loading);
  renderUsageMini();
}
function usageMiniItem(label, val, hint) {
  var it = el("span", "ug-mini-item");
  it.appendChild(el("span", "ug-mini-label", label));
  var v = el("span", "ug-mini-val", val);
  if (hint) it.title = hint;
  it.appendChild(v);
  return it;
}
function renderUsageMini() {
  var host = $("usageMini");
  if (!host) return;
  clear(host);
  if (!hub.usageSummary) { host.hidden = true; return; }
  var tt = usageTotals();
  var cov = hub.usageSummary.coverage || {};
  var rate = tt.attempts > 0 ? Math.round((tt.success / tt.attempts) * 1000) / 10 : null;
  var items = [
    usageMiniItem(t("usageTab.cached"), fmtTokens(tt.cached_tokens),
      usageExact(t("usageTab.cached"), tt.cached_tokens) + " — " + t("usageTab.cachedHint")),
    usageMiniItem(t("usageTab.reasoning"), fmtTokens(tt.reasoning_tokens),
      usageExact(t("usageTab.reasoning"), tt.reasoning_tokens) + " — " + t("usageTab.reasoningHint")),
    usageMiniItem(t("usageTab.successRate"), rate === null ? "—" : fmtNum(rate) + "%",
      t("usageTab.successRateHint", { ok: fmtNum(tt.success || 0), n: fmtNum(tt.attempts || 0) })),
    usageMiniItem(t("usageTab.fallback"), fmtNum(tt.fallback_requests || 0),
      t("usageTab.fallbackHint")),
    usageMiniItem(t("usageTab.missing"), fmtNum(tt.missing_usage_attempts || 0),
      t("usageTab.missingHint")),
    usageMiniItem(t("usageTab.coverage"),
      cov.attempts_total ? fmtNum(Math.round((cov.ratio || 0) * 1000) / 10) + "%" : "—",
      t("usageTab.coverageHint", {
        withUsage: fmtNum(cov.attempts_with_usage || 0),
        total: fmtNum(cov.attempts_total || 0)
      }))
  ];
  items.forEach(function(i) { host.appendChild(i); });
  host.hidden = false;
}

/* ---------- render: body sections ---------- */

function usageCard(titleKey, subKey, head) {
  var card = el("section", "ug-card");
  var hd = el("div", "ug-card-head");
  var tx = el("div", "ug-card-text");
  tx.appendChild(el("h3", "ug-card-title", t(titleKey)));
  if (subKey) tx.appendChild(el("p", "ug-card-sub", t(subKey)));
  hd.appendChild(tx);
  if (head) hd.appendChild(head);
  card.appendChild(hd);
  return card;
}
function renderUsageBody() {
  var body = $("usageBody");
  if (!body) return;
  clear(body);
  var loading = hub.usageLoading && !hub.usageSummary;
  if (hub.usageErr && !hub.usageCollected) {
    var err = hub.usageErr;
    body.appendChild(emptyState("chart", t("usageTab.fetchFail"),
      (err && err.message && String(err.message).slice(0, 300)) || "",
      t("usageTab.retry"), function() { fetchUsageAll(false); }));
    return;
  }
  if (loading) {
    var sk = el("div", "ug-skel-wrap");
    var c1 = el("div", "ug-card");
    c1.appendChild(skeletonRows(1));
    sk.appendChild(c1);
    var c2 = el("div", "ug-card");
    c2.appendChild(skeletonRows(5));
    sk.appendChild(c2);
    body.appendChild(sk);
    return;
  }
  body.appendChild(usageChartCard());
  body.appendChild(usageDistCard());
  body.appendChild(usageVirtualCard());
  body.appendChild(usageModelsCard());
  body.appendChild(usageRequestsCard());
}

/* ---------- render: stacked token chart (inline SVG, no CDN) ---------- */

// Per-bucket stacked series keyed by target model; top 8 by range total,
// the remainder folded into "Other". Returns the same shape for all
// metric choices so the SVG builder stays dumb.
function usageChartData() {
  var ts = hub.usageTimeseries || {};
  var rows = Array.isArray(ts.buckets) ? ts.buckets : [];
  var metric = hub.usageChartMetric || "total";
  var field = metric === "input" ? "input_tokens"
    : metric === "output" ? "output_tokens" : "total_tokens";
  var models = {}, order = [], keys = [];
  rows.forEach(function(b) {
    var id = b.target_model_id || "?";
    if (!models[id]) { models[id] = { id: id, sum: 0, vals: {} }; order.push(id); }
    var v = Number(b[field]) || 0;
    models[id].sum += v;
    models[id].vals[b.bucket] = (models[id].vals[b.bucket] || 0) + v;
    if (keys.indexOf(b.bucket) === -1) keys.push(b.bucket);
  });
  keys.sort();
  var sorted = order.map(function(id) { return models[id]; })
    .sort(function(a, b) { return b.sum - a.sum; });
  var top = sorted.slice(0, USAGE_N_COLORS);
  var rest = sorted.slice(USAGE_N_COLORS);
  var series = top.map(function(m) {
    return { id: m.id, name: m.id, color: usageColorFor(m.id), vals: m.vals };
  });
  if (rest.length) {
    var vals = {};
    rest.forEach(function(m) {
      Object.keys(m.vals).forEach(function(k) { vals[k] = (vals[k] || 0) + m.vals[k]; });
    });
    series.push({ id: "__other", name: t("usageTab.chart.other"),
      color: "var(--text-tertiary, #a29c95)", vals: vals });
  }
  var max = 0;
  keys.forEach(function(k) {
    var s = 0;
    series.forEach(function(sr) { s += sr.vals[k] || 0; });
    if (s > max) max = s;
  });
  return { keys: keys, series: series, max: max, granularity: ts.granularity };
}
function usageBucketLabel(bucket, granularity) {
  var d = new Date(bucket);
  if (isNaN(d.getTime())) return String(bucket).slice(0, 16);
  try {
    var tz = usageTz();
    if (granularity === "hour") {
      return new Intl.DateTimeFormat(LANG === "vi" ? "vi-VN" : "en-US",
        { day: "numeric", month: "short", hour: "2-digit", timeZone: tz }).format(d);
    }
    return new Intl.DateTimeFormat(LANG === "vi" ? "vi-VN" : "en-US",
      { day: "numeric", month: "short", timeZone: tz }).format(d);
  } catch (e) { return String(bucket).slice(0, 10); }
}
function usageChartCard() {
  var head = el("div", "ug-metric");
  ["total", "input", "output"].forEach(function(m) {
    var b = document.createElement("button");
    b.type = "button"; b.className = "chip sm";
    b.textContent = t("usageTab.chart.metric." + m);
    b.setAttribute("aria-pressed", hub.usageChartMetric === m ? "true" : "false");
    b.setAttribute("data-fid", "usage-metric-" + m);
    b.addEventListener("click", function() {
      if (hub.usageChartMetric === m) return;
      hub.usageChartMetric = m;
      renderUsage(true);
    });
    head.appendChild(b);
  });
  var card = usageCard("usageTab.chart.title", "usageTab.chart.sub", head);
  var data = usageChartData();
  if (!data.keys.length) {
    card.appendChild(el("p", "muted ug-empty-line", t("usageTab.chart.empty")));
    return card;
  }
  var SVG = "http://www.w3.org/2000/svg";
  var W = 720, H = 250, padL = 46, padR = 8, padT = 8, padB = 26;
  var plotW = W - padL - padR, plotH = H - padT - padB;
  var nice = usageNiceMax(data.max);
  var svg = document.createElementNS(SVG, "svg");
  svg.setAttribute("viewBox", "0 0 " + W + " " + H);
  svg.setAttribute("class", "ug-chart-svg");
  svg.setAttribute("role", "img");
  svg.setAttribute("aria-label", t("usageTab.chart.title"));
  // horizontal gridlines + y labels
  for (var g = 0; g <= 4; g++) {
    var gy = padT + plotH - (plotH * g / 4);
    var line = document.createElementNS(SVG, "line");
    line.setAttribute("x1", padL); line.setAttribute("x2", W - padR);
    line.setAttribute("y1", gy); line.setAttribute("y2", gy);
    line.setAttribute("class", "ug-grid" + (g === 0 ? " ug-grid-base" : ""));
    svg.appendChild(line);
    var lbl = document.createElementNS(SVG, "text");
    lbl.setAttribute("x", padL - 6); lbl.setAttribute("y", gy + 4);
    lbl.setAttribute("class", "ug-ylab");
    lbl.textContent = fmtTokens(nice * g / 4);
    svg.appendChild(lbl);
  }
  var wrap = el("div", "ug-chart-wrap");
  var tip = el("div", "ug-tip"); tip.hidden = true;
  var n = data.keys.length;
  var slot = plotW / n;
  var barW = Math.min(36, slot * 0.7);
  var halfSlot = slot / 2;
  function showTip(ev, txt) {
    tip.textContent = txt;
    tip.hidden = false;
    var r = wrap.getBoundingClientRect();
    var x = ev.clientX - r.left + 10;
    var y = ev.clientY - r.top - 8;
    if (x > r.width - 160) x -= 170;
    if (y < 4) y = 4;
    tip.style.left = x + "px"; tip.style.top = y + "px";
  }
  data.keys.forEach(function(k, ki) {
    var x = padL + ki * slot + (slot - barW) / 2;
    var y = padT + plotH;
    data.series.forEach(function(sr) {
      var v = sr.vals[k] || 0;
      if (!v) return;
      var h = nice ? (v / nice) * plotH : 0;
      if (h > 0 && h < 1) h = 1;
      y -= h;
      var rect = document.createElementNS(SVG, "rect");
      rect.setAttribute("x", x.toFixed(2)); rect.setAttribute("y", y.toFixed(2));
      rect.setAttribute("width", barW.toFixed(2));
      rect.setAttribute("height", h.toFixed(2));
      rect.setAttribute("class", "ug-bar");
      rect.style.fill = sr.color;
      var ttl = document.createElementNS(SVG, "title");
      ttl.textContent = t("usageTab.chart.tip", {
        model: sr.name, bucket: usageBucketLabel(k, data.granularity),
        tokens: fmtNum(v)
      });
      rect.appendChild(ttl);
      (function(txt) {
        rect.addEventListener("pointerenter", function(ev) { showTip(ev, txt); });
        rect.addEventListener("pointermove", function(ev) { showTip(ev, txt); });
        rect.addEventListener("pointerleave", function() { tip.hidden = true; });
      })(ttl.textContent);
      svg.appendChild(rect);
    });
  });
  // x labels: first/middle/last buckets so wide ranges stay readable
  var xmarks = [0, Math.floor((n - 1) / 2), n - 1];
  xmarks.forEach(function(ki) {
    var k = data.keys[ki];
    if (k === undefined) return;
    var lbl = document.createElementNS(SVG, "text");
    lbl.setAttribute("x", padL + ki * slot + halfSlot);
    lbl.setAttribute("y", H - 6);
    lbl.setAttribute("class", "ug-xlab");
    lbl.setAttribute("text-anchor", ki === 0 ? "start" : (ki === n - 1 ? "end" : "middle"));
    lbl.textContent = usageBucketLabel(k, data.granularity);
    svg.appendChild(lbl);
  });
  wrap.appendChild(svg);
  wrap.appendChild(tip);
  card.appendChild(wrap);
  var leg = el("div", "ug-legend");
  data.series.forEach(function(sr) {
    var it = el("span", "ug-legend-item");
    var sw = el("span", "ug-swatch");
    sw.style.background = sr.color;
    it.appendChild(sw);
    it.appendChild(el("span", "ug-legend-name", sr.name));
    leg.appendChild(it);
  });
  card.appendChild(leg);
  return card;
}
// Round the y-max up to a display-friendly step (1/2/5 × 10^k).
function usageNiceMax(max) {
  max = Number(max) || 0;
  if (max <= 0) return 10;
  var mag = Math.pow(10, Math.floor(Math.log10(max)));
  var f = max / mag;
  var nice = f <= 1 ? 1 : f <= 2 ? 2 : f <= 5 ? 5 : 10;
  return nice * mag;
}

/* ---------- render: token distribution ---------- */

function usageDistCard() {
  var card = usageCard("usageTab.dist.title", "usageTab.dist.sub", null);
  var rows = (hub.usageModels || []).slice();
  var total = 0;
  rows.forEach(function(r) { total += Number(r.total_tokens) || 0; });
  if (!rows.length || !total) {
    card.appendChild(el("p", "muted ug-empty-line", t("usageTab.dist.empty")));
    return card;
  }
  rows.sort(function(a, b) { return (b.total_tokens || 0) - (a.total_tokens || 0); });
  var box = el("div", "ug-dist");
  rows.slice(0, 12).forEach(function(r, i) {
    var v = Number(r.total_tokens) || 0;
    var pct = Math.round(v / total * 1000) / 10;
    var row = document.createElement("button");
    row.type = "button";
    row.className = "ug-dist-row";
    row.title = usageExact(r.target_model_id || "", v) +
      " — " + fmtNum(pct) + "%";
    row.setAttribute("data-fid", "usage-dist-" + i);
    row.addEventListener("click", function() {
      usageSetFilter("target_model", r.target_model_id || "");
    });
    row.appendChild(el("span", "ug-dist-label", r.target_model_id || "?"));
    var track = el("span", "ug-dist-track");
    var fill = el("span", "ug-dist-fill");
    fill.style.width = Math.max(pct, v ? 0.5 : 0) + "%";
    fill.style.background = usageColorFor(r.target_model_id || "?");
    track.appendChild(fill);
    row.appendChild(track);
    row.appendChild(el("span", "ug-dist-val",
      fmtNum(pct) + "% · " + fmtTokens(v)));
    box.appendChild(row);
  });
  card.appendChild(box);
  return card;
}

/* ---------- render: virtual models ---------- */

function usageVirtualCard() {
  var card = usageCard("usageTab.vm.title", "usageTab.vm.sub", null);
  var rows = hub.usageVirtualModels || [];
  if (!rows.length) {
    card.appendChild(el("p", "muted ug-empty-line", t("usageTab.vm.empty")));
    return card;
  }
  var box = el("div", "ug-vms");
  rows.forEach(function(vm, i) {
    var id = vm.virtual_model_id || ("vm" + i);
    var open = !!hub.usageVmOpen[id];
    var item = el("div", "ug-vm" + (open ? " open" : ""));
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "ug-vm-head";
    btn.setAttribute("aria-expanded", open ? "true" : "false");
    btn.setAttribute("data-fid", "usage-vm-" + i);
    var chev = el("span", "adv-chev"); chev.innerHTML = ICONS.chevRight;
    btn.appendChild(chev);
    var name = el("span", "ug-vm-name", vm.virtual_model_name || id);
    name.title = id;
    btn.appendChild(name);
    var stats = el("span", "ug-vm-stats");
    stats.appendChild(el("span", "ug-vm-stat",
      t("usageTab.vm.requests", { n: fmtNum(vm.requests || 0) })));
    var tok = el("span", "ug-vm-stat ug-vm-tokens",
      t("usageTab.vm.tokens", { v: fmtTokens(vm.total_tokens) }));
    tok.title = usageExact(vm.virtual_model_name || id, vm.total_tokens);
    stats.appendChild(tok);
    if (vm.missing_usage) {
      var miss = el("span", "ug-vm-stat ug-warn",
        t("usageTab.vm.missing", { n: fmtNum(vm.missing_usage) }));
      stats.appendChild(miss);
    }
    btn.appendChild(stats);
    btn.addEventListener("click", function() {
      hub.usageVmOpen[id] = !hub.usageVmOpen[id];
      renderUsage(true);
    });
    item.appendChild(btn);
    if (open) {
      var body = el("div", "ug-vm-body");
      var targets = vm.targets || [];
      if (!targets.length) {
        body.appendChild(el("p", "muted", t("usageTab.vm.empty")));
      } else {
        // Group rows by model+provider: multiple reasoning levels under one
        // target collapse to "Mixed" (spec §9).
        var groups = {}, gorder = [];
        targets.forEach(function(tg) {
          var k = (tg.target_model_id || "?") + "" + (tg.target_provider || "");
          if (!groups[k]) {
            groups[k] = {
              model: tg.target_model_id || "?", prov: tg.target_provider || "",
              levels: {}, in: 0, out: 0, cached: 0, reasoning: 0,
              total: 0, attempts: 0, share: 0, missing: 0
            };
            gorder.push(k);
          }
          var g = groups[k];
          g.levels[tg.reasoning || "default"] = true;
          g.in += Number(tg.input_tokens) || 0;
          g.out += Number(tg.output_tokens) || 0;
          g.cached += Number(tg.cached_tokens) || 0;
          g.reasoning += Number(tg.reasoning_tokens) || 0;
          g.total += Number(tg.total_tokens) || 0;
          g.attempts += Number(tg.attempts) || 0;
          g.share += usageSharePct(tg.share);
          g.missing += Number(tg.missing_usage) || 0;
        });
        var hdr = el("div", "ug-vm-trow ug-vm-thdr");
        [t("usageTab.vm.target"), t("usageTab.vm.reasoning"),
         t("usageTab.input"), t("usageTab.output"),
         t("usageTab.totalTokens"), t("usageTab.vm.share")].forEach(function(h) {
          hdr.appendChild(el("span", null, h));
        });
        body.appendChild(hdr);
        gorder.forEach(function(k) {
          var g = groups[k];
          var tr = el("div", "ug-vm-trow");
          var md = el("span", "ug-vm-model");
          md.appendChild(document.createTextNode(g.model));
          if (g.prov) md.appendChild(el("span", "ug-vm-prov", g.prov));
          tr.appendChild(md);
          var keys = Object.keys(g.levels);
          tr.appendChild(el("span", null,
            keys.length > 1 ? t("usageTab.reasoning.mixed")
              : keys[0] === "default" ? t("usageTab.reasoning.default") : keys[0]));
          var ic = el("span", "ug-num", fmtTokens(g.in));
          ic.title = usageExact(g.model, g.in);
          tr.appendChild(ic);
          var oc = el("span", "ug-num", fmtTokens(g.out));
          oc.title = usageExact(g.model, g.out);
          tr.appendChild(oc);
          var tc = el("span", "ug-num", fmtTokens(g.total));
          tc.title = usageExact(g.model, g.total);
          tr.appendChild(tc);
          tr.appendChild(el("span", "ug-num", fmtNum(Math.round(g.share * 10) / 10) + "%"));
          body.appendChild(tr);
        });
      }
      item.appendChild(body);
    }
    box.appendChild(item);
  });
  card.appendChild(box);
  return card;
}

/* ---------- render: actual model statistics ---------- */

function usageModelsCard() {
  var head = el("div", "ug-models-tools");
  var inp = document.createElement("input");
  inp.className = "input ug-model-search";
  inp.type = "search";
  inp.placeholder = t("usageTab.models.search");
  inp.value = hub.usageModelSearch;
  inp.setAttribute("data-fid", "usage-model-search");
  inp.addEventListener("input", function() {
    hub.usageModelSearch = inp.value;
    renderUsageModelList();
  });
  head.appendChild(inp);
  var card = usageCard("usageTab.models.title", "usageTab.models.sub", head);
  var list = el("div");
  list.id = "ugModelList";
  card.appendChild(list);
  renderUsageModelList(list);
  return card;
}
function usageModelsFiltered() {
  var q = (hub.usageModelSearch || "").trim().toLowerCase();
  var rows = (hub.usageModels || []).filter(function(r) {
    if (!q) return true;
    var hay = ((r.target_model_id || "") + " " + (r.target_provider || "")).toLowerCase();
    return hay.indexOf(q) !== -1;
  });
  var sk = hub.usageModelSort.key, dir = hub.usageModelSort.dir;
  rows.sort(function(a, b) {
    var d = (Number(b[sk]) || 0) - (Number(a[sk]) || 0);
    if (!d) d = String(a.target_model_id).localeCompare(String(b.target_model_id));
    return dir * d;
  });
  return rows;
}
function usageSortHeader(label, key) {
  var b = document.createElement("button");
  b.type = "button"; b.className = "ug-sort";
  var active = hub.usageModelSort.key === key;
  b.setAttribute("aria-pressed", active ? "true" : "false");
  b.appendChild(document.createTextNode(label));
  var ic = el("span", "ug-sort-ic");
  if (active) {
    ic.innerHTML = ICONS.chevDown;
    if (hub.usageModelSort.dir > 0) ic.style.transform = "rotate(180deg)";
  }
  b.appendChild(ic);
  b.addEventListener("click", function() {
    if (hub.usageModelSort.key === key) hub.usageModelSort.dir *= -1;
    else { hub.usageModelSort.key = key; hub.usageModelSort.dir = -1; }
    renderUsageModelList();
  });
  return b;
}
function renderUsageModelList(hostEl) {
  var host = hostEl || $("ugModelList");
  if (!host) return;
  var rows = usageModelsFiltered();
  clear(host);
  if (!rows.length) {
    host.appendChild(el("p", "muted ug-empty-line", t("usageTab.models.empty")));
    return;
  }
  var scroll = el("div", "ug-scroll");
  var grid = el("div", "ug-grid ug-mgrid");
  var hdr = el("div", "ug-grow ug-ghead");
  var hmodel = el("span", null, t("usageTab.models.model"));
  hdr.appendChild(hmodel);
  hdr.appendChild(usageSortHeader(t("usageTab.input"), "input_tokens"));
  hdr.appendChild(usageSortHeader(t("usageTab.output"), "output_tokens"));
  hdr.appendChild(usageSortHeader(t("usageTab.models.cached"), "cached_tokens"));
  hdr.appendChild(usageSortHeader(t("usageTab.totalTokens"), "total_tokens"));
  hdr.appendChild(usageSortHeader(t("usageTab.req.attempts"), "attempts"));
  hdr.appendChild(el("span", null, ""));
  grid.appendChild(hdr);
  rows.forEach(function(r, i) {
    var key = (r.target_model_id || "?") + "" + (r.target_provider || "");
    var open = !!hub.usageModelOpen[key];
    var tr = document.createElement("button");
    tr.type = "button";
    tr.className = "ug-grow ug-mrow";
    tr.setAttribute("aria-expanded", open ? "true" : "false");
    tr.setAttribute("data-fid", "usage-mrow-" + i);
    tr.title = (r.missing_usage
      ? t("usageTab.models.missing", { n: fmtNum(r.missing_usage) })
      : "");
    var md = el("span", "ug-mcell ug-model");
    md.appendChild(document.createTextNode(r.target_model_id || "?"));
    if (r.target_provider) {
      md.appendChild(el("span", "ug-prov", r.target_provider));
    }
    tr.appendChild(md);
    tr.appendChild(usageNumCell(r.target_model_id, r.input_tokens));
    tr.appendChild(usageNumCell(r.target_model_id, r.output_tokens));
    tr.appendChild(usageNumCell(r.target_model_id, r.cached_tokens));
    var tc = usageNumCell(r.target_model_id, r.total_tokens);
    tc.classList.add("ug-strong");
    tr.appendChild(tc);
    var ac = el("span", "ug-mcell ug-num", fmtNum(r.attempts || 0));
    tr.appendChild(ac);
    var chev = el("span", "ug-mcell ug-chev");
    chev.innerHTML = ICONS.chevRight;
    tr.appendChild(chev);
    tr.addEventListener("click", function() {
      hub.usageModelOpen[key] = !hub.usageModelOpen[key];
      renderUsageModelList();
    });
    grid.appendChild(tr);
    if (open) {
      var det = el("div", "ug-mdetail");
      var vs = r.virtuals || [];
      if (!vs.length) {
        det.appendChild(el("span", "muted", t("usageTab.models.noVirtuals")));
      } else {
        var vhdr = el("div", "ug-mvdet-head", t("usageTab.models.virtuals"));
        det.appendChild(vhdr);
        var vg = el("div", "ug-mvgrid");
        vs.forEach(function(v) {
          var vr = el("div", "ug-mvrow");
          vr.appendChild(el("span", "ug-mvname",
            v.virtual_model_name || v.virtual_model_id || "?"));
          var tv = el("span", "ug-num", fmtTokens(v.total_tokens));
          tv.title = usageExact(v.virtual_model_name || "", v.total_tokens);
          vr.appendChild(tv);
          vr.appendChild(el("span", "ug-num", fmtNum(v.attempts || 0)));
          vg.appendChild(vr);
        });
        det.appendChild(vg);
      }
      grid.appendChild(det);
    }
  });
  scroll.appendChild(grid);
  host.appendChild(scroll);
}
function usageNumCell(label, v) {
  var c = el("span", "ug-mcell ug-num", fmtTokens(v));
  if (v !== null && v !== undefined) c.title = usageExact(label || "", v);
  return c;
}

/* ---------- render: request history ---------- */

function usageReqActual(row) {
  if (row.selected_target) return row.selected_target;
  var at = row.attempts || [];
  for (var i = at.length - 1; i >= 0; i--) {
    if (at[i].target_model_id) return at[i].target_model_id;
  }
  return "";
}
function usageRequestsCard() {
  var card = usageCard("usageTab.req.title", "usageTab.req.sub", null);
  var rows = hub.usageReqRows || [];
  if (!rows.length) {
    card.appendChild(el("p", "muted ug-empty-line", t("usageTab.req.empty")));
  } else {
    var scroll = el("div", "ug-scroll");
    var grid = el("div", "ug-grid ug-rgrid");
    var hdr = el("div", "ug-grow ug-ghead");
    [t("usageTab.req.time"), t("usageTab.req.virtual"), t("usageTab.req.actual"),
     t("usageTab.req.reasoning"), t("usageTab.input"), t("usageTab.output"),
     t("usageTab.totalTokens"), t("usageTab.req.duration"),
     t("usageTab.req.status"), t("usageTab.req.attempts"), ""
    ].forEach(function(h) { hdr.appendChild(el("span", null, h)); });
    grid.appendChild(hdr);
    rows.forEach(function(r, i) {
      grid.appendChild(usageReqRow(r, i));
      if (hub.usageReqOpen[r.request_id || i]) {
        grid.appendChild(usageReqDetail(r));
      }
    });
    scroll.appendChild(grid);
    card.appendChild(scroll);
    var foot = el("div", "ug-req-foot");
    var more = document.createElement("button");
    more.className = "btn secondary sm";
    more.type = "button";
    more.setAttribute("data-fid", "usage-req-more");
    more.textContent = hub.usageReqMoreLoading
      ? t("usageTab.req.loading") : t("usageTab.req.loadMore");
    more.disabled = !hub.usageReqCursor || hub.usageReqMoreLoading;
    more.addEventListener("click", loadMoreUsageRequests);
    foot.appendChild(more);
    card.appendChild(foot);
  }
  return card;
}
function usageReqRow(r, i) {
  var open = !!hub.usageReqOpen[r.request_id || i];
  var tr = document.createElement("button");
  tr.type = "button";
  tr.className = "ug-grow ug-rrow";
  tr.setAttribute("aria-expanded", open ? "true" : "false");
  tr.setAttribute("data-fid", "usage-req-" + i);
  var time = el("span", "ug-mcell ug-rtime",
    fmtDateTime(r.started_at) || t("usageTab.unknown"));
  tr.appendChild(time);
  tr.appendChild(el("span", "ug-mcell",
    r.virtual_model_name || r.virtual_model_id || "—"));
  tr.appendChild(el("span", "ug-mcell ug-model", usageReqActual(r) || "—"));
  tr.appendChild(el("span", "ug-mcell",
    usageReqReasoning(r.attempts) || "—"));
  var inp = usageReqTotals(r, "input_tokens");
  var outp = usageReqTotals(r, "output_tokens");
  var tot = usageReqTotals(r, "total_tokens");
  tr.appendChild(usageTokCell(inp));
  tr.appendChild(usageTokCell(outp));
  tr.appendChild(usageTokCell(tot));
  var dur = el("span", "ug-mcell ug-num", usageDur(r.duration_ms));
  dur.title = fmtNum(r.duration_ms || 0) + " ms";
  tr.appendChild(dur);
  var st = el("span", "ug-mcell");
  st.appendChild(statusPill(usageReqStatusOf(r)));
  tr.appendChild(st);
  tr.appendChild(el("span", "ug-mcell ug-num",
    t("usageTab.req.attemptCount", { n: fmtNum(r.attempt_count || (r.attempts || []).length) })));
  var chev = el("span", "ug-mcell ug-chev");
  chev.innerHTML = ICONS.chevRight;
  tr.appendChild(chev);
  tr.addEventListener("click", function() {
    var k = r.request_id || i;
    hub.usageReqOpen[k] = !hub.usageReqOpen[k];
    renderUsage(true);
  });
  return tr;
}
function usageTokCell(v) {
  var c = el("span", "ug-mcell ug-num", v === null ? "—" : fmtTokens(v));
  if (v !== null) c.title = usageExact("", v).replace(/^: /, "");
  else c.title = t("usageTab.req.usageUnknown");
  return c;
}
function usageReqDetail(r) {
  var det = el("div", "ug-rdetail");
  var at = r.attempts || [];
  if (!at.length) {
    det.appendChild(el("p", "muted", t("usageTab.req.noAttempts")));
    return det;
  }
  var meta = el("div", "ug-rdetail-meta");
  if (r.stream) meta.appendChild(el("span", "badge soft", t("usageTab.req.stream")));
  if (r.skipped_targets) {
    meta.appendChild(el("span", "badge soft",
      t("usageTab.req.skipped", { n: fmtNum(r.skipped_targets) })));
  }
  if (r.fallback_reason) {
    var fk = "usageTab.err." + r.fallback_reason;
    var fl = t(fk);
    meta.appendChild(el("span", "badge", fl === fk ? r.fallback_reason : fl));
  }
  if (at.some(function(a) { return a.total_tokens === null || a.total_tokens === undefined; })) {
    meta.appendChild(el("span", "badge", t("usageTab.req.partialHint")));
  }
  if (meta.childNodes.length) det.appendChild(meta);
  var g = el("div", "ug-agrids");
  var hdr = el("div", "ug-grow ug-ghead ug-arow");
    ["#", t("usageTab.models.model"),
     t("usageTab.models.provider"), t("usageTab.req.reasoning"),
     t("usageTab.input"), t("usageTab.output"), t("usageTab.totalTokens"),
     t("usageTab.req.duration"), t("usageTab.req.status"), t("usageTab.req.error")]
    .forEach(function(h) { hdr.appendChild(el("span", null, h)); });
  g.appendChild(hdr);
  at.forEach(function(a) {
    var tr = el("div", "ug-grow ug-arow");
    tr.appendChild(el("span", "ug-mcell ug-num", "#" + (a.index + 1)));
    tr.appendChild(el("span", "ug-mcell ug-model", a.target_model_id || "—"));
    tr.appendChild(el("span", "ug-mcell", a.target_provider || "—"));
    tr.appendChild(el("span", "ug-mcell",
      a.reasoning === "default" ? t("usageTab.reasoning.default") : (a.reasoning || "—")));
    tr.appendChild(usageTokCell(a.input_tokens === undefined ? null : a.input_tokens));
    tr.appendChild(usageTokCell(a.output_tokens === undefined ? null : a.output_tokens));
    tr.appendChild(usageTokCell(a.total_tokens === undefined ? null : a.total_tokens));
    var d = el("span", "ug-mcell ug-num", usageDur(a.duration_ms));
    tr.appendChild(d);
    var st = el("span", "ug-mcell");
    st.appendChild(statusPill(usageReqStatusOf(a)));
    if (a.may_have_consumed) {
      st.appendChild(el("span", "ug-may", "· " + t("usageTab.req.mayConsume")));
    }
    tr.appendChild(st);
    var err = el("span", "ug-mcell ug-err");
    if (a.error_category) {
      var k = "usageTab.err." + a.error_category;
      var lbl = t(k);
      err.textContent = (lbl === k ? a.error_category : lbl) +
        (a.error_status ? " (" + a.error_status + ")" : "");
    } else err.textContent = "—";
    tr.appendChild(err);
    g.appendChild(tr);
  });
  det.appendChild(g);
  return det;
}

/* ---------- wire ---------- */

function initUsageEvents() {
  $("usageRefresh").addEventListener("click", function() {
    var b = $("usageRefresh");
    b.classList.add("spin-ic");
    fetchUsageAll(false);
    setTimeout(function() { b.classList.remove("spin-ic"); }, 600);
    toast(t("usageTab.refreshed"), "ok");
  });
  $("usageExport").addEventListener("click", function(e) {
    e.stopPropagation();
    openUsageExportMenu($("usageExport"));
  });
  document.addEventListener("visibilitychange", usageVisibility);
}

/* ======================================================================
   events + boot
   ====================================================================== */

function initEvents() {
  $("btnTheme").addEventListener("click", toggleTheme);
  $("btnLang").addEventListener("click", cycleLang);
  $("btnRefresh").addEventListener("click", function() {
    var b = $("btnRefresh");
    b.classList.add("spin-ic");
    var ok = false;
    load().then(function() { ok = true; }).catch(function(){}).then(function() {
      b.classList.remove("spin-ic");
      if (ok) announce(t("page.refreshed"));
    });
  });
  $("btnMore").addEventListener("click", function(e) {
    e.stopPropagation();
    var b = $("btnMore");
    if (menuAnchor === b && menuEl) { closeMenu(); return; }
    openTopMenu(b);
  });
  $("btnAdd").addEventListener("click", openAdd);
  $("btnCreateRoute").addEventListener("click", function() { openRouteCreate(); });

  $("keyConnect").addEventListener("click", doConnect);
  $("keyInput").addEventListener("keydown", function(e) {
    if (e.key === "Enter") doConnect();
  });
  $("cpamcImport").addEventListener("click", function() {
    var k = cpamcSessionKey();
    if (!k) { showKey(t("auth.importFail")); return; }
    setKey(k, "cpamc");
    showConnecting(t("auth.connectingCpamc"));
    load().then(function() { if (mgmtKey()) watchSession(); })
      .catch(function(e) { /* api()/load already surfaced state */ });
  });

  var si = $("searchInput");
  si.addEventListener("input", function() {
    var x = $("searchClear");
    if (x) x.classList.toggle("hidden", !si.value.trim());
    clearTimeout(searchDebounce);
    searchDebounce = setTimeout(function() {
      app.search = si.value; renderGrid();
    }, 200);
  });
  $("searchClear").addEventListener("click", function() {
    si.value = ""; app.search = "";
    si.focus();
    renderGrid();
  });
  $("viewSwitch").addEventListener("click", function(e) {
    var b = e.target.closest && e.target.closest(".vs-btn");
    if (b && b.getAttribute("data-view")) selectView(b.getAttribute("data-view"));
  });
  $("sortSel").addEventListener("change", function() {
    app.sort = $("sortSel").value; renderGrid();
  });

  $("drawerClose").addEventListener("click", requestCloseDetail);
  $("addClose").addEventListener("click", requestCloseAdd);
  $("addCancel").addEventListener("click", requestCloseAdd);
  $("addSubmit").addEventListener("click", submitAdd);
  $("addKeyRow").addEventListener("click", function() { addKeyRow(""); addState.dirty = true; });
  $("fId").addEventListener("input", function() {
    addState.idEdited = true; addState.dirty = true;
    fieldErr($("fId"), $("fIdErr"), null);
  });
  ["fBase", "fRefresh", "fInclude", "fExclude", "fCustomBase"].forEach(function(id) {
    $(id).addEventListener("input", function() {
      addState.dirty = true;
      var errId = id + "Err";
      if ($(errId)) fieldErr($(id), $(errId), null);
    });
  });
  $("fPrivate").addEventListener("change", function() { addState.dirty = true; });

  // backdrop clicks close the drawer on top (with dirty-check for add)
  // hub-level tab switcher (Providers | Routing) — same keyboard pattern
  // as the detail drawer tablist.
  var hubTabsEl = $("hubTabs");
  if (hubTabsEl) {
    var hubOrder = ["providers", "routing", "usage"];
    hubTabsEl.addEventListener("click", function(e) {
      var b = e.target.closest && e.target.closest(".tab");
      if (!b) return;
      selectHubView(b.id.replace(/^hubtab-/, ""));
    });
    hubTabsEl.addEventListener("keydown", function(e) {
      var dir = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
      if (!dir) {
        if (e.key === "Home") { e.preventDefault(); selectHubView(hubOrder[0], true); }
        else if (e.key === "End") { e.preventDefault(); selectHubView(hubOrder[hubOrder.length - 1], true); }
        return;
      }
      e.preventDefault();
      var cur = hubOrder.indexOf(hub.view);
      selectHubView(hubOrder[(cur + dir + hubOrder.length) % hubOrder.length], true);
    });
  }
  initUsageEvents();
  $("routeClose").addEventListener("click", requestCloseRoute);
  $("routeCancel").addEventListener("click", requestCloseRoute);
  $("routeSubmit").addEventListener("click", submitRoute);
  $("rtAddRow").addEventListener("click", function() {
    var box = $("rtRows");
    box.appendChild(rtRow({}, box.children.length));
    rtRenumber(box);
    var err = $("rtRowsErr");
    if (err) { err.classList.add("hidden"); err.textContent = ""; }
    routeState.dirty = true;
    rtRenderReasonWarn();
    rtSchedulePreview();
    var inputs = box.lastChild.querySelectorAll("input");
    if (inputs[0]) inputs[0].focus();
  });
  $("rAlias").addEventListener("input", function() {
    routeState.dirty = true;
    // a stale required/regex/duplicate error clears as soon as it is re-edited
    fieldErr($("rAlias"), $("rAliasErr"), null);
    // The create-shaped preview is gated on a non-empty alias — typing
    // the first character is what starts it.
    rtSchedulePreview();
  });
  $("rName").addEventListener("input", function() {
    routeState.dirty = true;
    rtSchedulePreview();
  });
  $("rEnabled").addEventListener("change", function() {
    routeState.dirty = true;
    rtSchedulePreview();
  });
  $("rReasonMode").addEventListener("change", function() {
    routeState.dirty = true;
    rtClearReasoningErrors();
    rtSyncReasoningMode();
    rtSyncFixedEffort();
    rtRenderReasonWarn();
    rtSchedulePreview();
  });
  $("rFixedEffort").addEventListener("change", function() {
    routeState.dirty = true;
    // A deliberate pick supersedes the parked open-time value — without
    // this a later sync could still claim it and overwrite the choice.
    rtFixedEffortPreferred = "";
    rtClearReasoningErrors();
    rtSchedulePreview();
  });
  // Any edit inside a target row (model/provider/effort/enable/ctx) feeds
  // the live preview — delegated so rtRow internals stay untouched. The
  // unset option's effective-mode label also follows override edits.
  $("rtRows").addEventListener("input", function() {
    routeState.dirty = true;
    rtSyncReasoningMode();
    rtRenderReasonWarn();
    rtSchedulePreview();
  });
  $("rtRows").addEventListener("change", function() {
    routeState.dirty = true;
    rtSyncReasoningMode();
    rtRenderReasonWarn();
    rtSchedulePreview();
  });
  $("rContextPolicy").addEventListener("change", function() {
    rtSyncCtxPolicy();
    rtResetCtxErrors();
    routeState.dirty = true;
    rtSchedulePreview();
  });
  ["rContextWindow", "rOutputBudget"].forEach(function(id) {
    var inp = $(id), err = $(id + "Err");
    var onEdit = function() {
      if (err) fieldErr(inp, err, null);
      routeState.dirty = true;
    };
    inp.addEventListener("input", onEdit);
    inp.addEventListener("change", onEdit);
  });
  $("routeDrawer").addEventListener("pointerdown", function(e) {
    if (e.target.classList && e.target.classList.contains("backdrop")) requestCloseRoute();
  });

  $("ocClose").addEventListener("click", requestCloseOC);
  $("ocCancel").addEventListener("click", requestCloseOC);
  $("ocCopy").addEventListener("click", ocCopyCurrent);
  $("ocQualCopy").addEventListener("click", ocCopyQualified);
  $("ocProvider").addEventListener("input", function() {
    hub.oc.provider = $("ocProvider").value.trim();
    ocRenderMergeHint();
    ocScheduleLoad();
  });
  $("ocBase").addEventListener("input", function() {
    hub.oc.base = $("ocBase").value.trim();
    ocScheduleLoad();
  });
  $("ocApiKey").addEventListener("input", function() {
    ocRenderFields();
    ocRenderPreview();
  });
  $("ocProvider").addEventListener("blur", function() {
    hub.oc.provider = $("ocProvider").value.trim();
    ocSyncPrefs();
  });
  $("ocBase").addEventListener("blur", function() {
    hub.oc.base = $("ocBase").value.trim();
    ocSyncPrefs();
  });
  var ocTabsEl = $("ocTabs");
  ocTabsEl.addEventListener("click", function(e) {
    var b = e.target.closest && e.target.closest(".tab");
    if (b) ocSelectTab(b.id.replace(/^ocTab/, "").toLowerCase());
  });
  ocTabsEl.addEventListener("keydown", function(e) {
    var order = ["id", "model", "full"];
    var dir = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
    if (!dir) {
      if (e.key === "Home") { e.preventDefault(); ocSelectTab(order[0], true); }
      else if (e.key === "End") { e.preventDefault(); ocSelectTab(order[order.length - 1], true); }
      return;
    }
    e.preventDefault();
    var cur = order.indexOf(hub.oc.tab);
    ocSelectTab(order[(cur + dir + order.length) % order.length], true);
  });
  $("ocDrawer").addEventListener("pointerdown", function(e) {
    if (e.target.classList && e.target.classList.contains("backdrop")) requestCloseOC();
  });

  $("drawer").addEventListener("pointerdown", function(e) {
    if (e.target.classList && e.target.classList.contains("backdrop")) requestCloseDetail();
  });
  $("addDrawer").addEventListener("pointerdown", function(e) {
    if (e.target.classList && e.target.classList.contains("backdrop")) requestCloseAdd();
  });
  $("modal").addEventListener("pointerdown", function(e) {
    if (e.target.classList && e.target.classList.contains("backdrop") && $("modal")._cancel) $("modal")._cancel();
  });

  // live lang sync from parent <html lang> when framed same-origin
  try {
    var pel = window.parent.document.documentElement;
    if (pel && window.parent !== window && window.MutationObserver) {
      new MutationObserver(function(muts) {
        for (var i = 0; i < muts.length; i++) {
          if (muts[i].attributeName === "lang") {
            var ov = null;
            try { ov = sessionStorage.getItem("provider-hub-lang"); } catch (e) {}
            if (!ov) {
              LANG = resolveLang(); applyI18n(); initHeader();
              if (app.authed) renderAll();
              // Same follow-up renders as cycleLang(): open drawers would
              // otherwise keep the previous language until reopened.
              if (detail.open && detail.inst) renderDetail();
              renderAddStrings();
              if (ocDrawerOpen()) ocRefreshTexts();
            }
            break;
          }
        }
      }).observe(pel, { attributes: true });
    }
  } catch (e) {}
}

function doConnect() {
  var k = $("keyInput").value.trim();
  if (!k) { showKey(t("auth.keyRequired")); return; }
  setKey(k, "manual");
  showConnecting(t("auth.connecting"));
  load().catch(function() {});
}

/* Boot (3-state, no flicker):
   1. existing sessionStorage key → connect (cpamc source re-verified)
   2. persisted CPAMC session → connecting spinner → auto-connect
   3. else → manual key form */
(function boot() {
  LANG = resolveLang();
  applyI18n();
  initHeader();
  initEvents();
  initChromeOffset();
  window.addEventListener("resize", initChromeOffset);
  // The band we offset by is measured in the parent's viewport: the parent
  // scrolling or resizing its window changes it without firing our resize.
  try {
    if (window.parent && window.parent !== window) {
      window.parent.addEventListener("scroll", initChromeOffset, true);
      window.parent.addEventListener("resize", initChromeOffset);
    }
  } catch (e) {}
  window.addEventListener("resize", syncToastTop);
  syncToastTop();

  if (mgmtKey()) {
    if (keySrc() === "cpamc") {
      if (!cpamcSessionAlive()) {
        setKey("");
        showKey(t("auth.ended"));
        return;
      }
      watchSession();
    }
    showConnecting(t("auth.connecting"));
    load().catch(function() {});
    return;
  }
  var k = cpamcSessionKey();
  if (k) {
    showConnecting(t("auth.connectingCpamc"));
    setKey(k, "cpamc");
    load().then(function() { if (mgmtKey()) watchSession(); })
      .catch(function() {});
    return;
  }
  showKey("");
})();
