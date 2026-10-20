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
  if (typeof raw !== "string" || raw.indexOf("enc::v1::") !== 0) return null;
  var bin = raw.slice(9), bytes, salt, out = "", i;
  try {
    bin = atob(bin);
    bytes = new Uint8Array(bin.length);
    for (i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    salt = new TextEncoder().encode("cli-proxy-api-webui::secure-storage|" +
      location.host + "|" + navigator.userAgent);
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
function stopAll() { if (watchTimer) { clearInterval(watchTimer); watchTimer=null; } }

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

    "app.subtitle": "Upstream provider manager",
    "app.notifications": "Notifications",
    "header.cpamcSession": "CPAMC session",
    "header.disconnect": "Disconnect",
    "header.refresh": "Refresh",
    "header.add": "Add provider",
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
    "sum.keys": "API keys",

    "banner.title": "Attention needed",

    "filter.search": "Search providers…",
    "filter.all": "All",
    "filter.active": "Active",
    "filter.disabled": "Disabled",

    "card.lastSync": "Last sync {t}",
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
    "status.unknown": "Unknown",

    "empty.none.title": "No providers yet",
    "empty.none.sub": "Connect an upstream provider to publish its models through this server.",
    "empty.none.cta": "Add your first provider",
    "empty.search.title": "No matches",
    "empty.search.sub": "No provider matches “{q}”.",
    "empty.search.clear": "Clear search",

    "app.addAnother": "Add another provider",

    "time.justNow": "just now",
    "time.minAgo": "{n}m ago",
    "time.hourAgo": "{n}h ago",
    "time.dayAgo": "{n}d ago",

    "adapter.ollamacloud.name": "Ollama Cloud",
    "adapter.ollamacloud.desc": "Hosted Ollama models — ollama.com, API key auth.",
    "adapter.openai-compat.name": "OpenAI Compatible",
    "adapter.openai-compat.desc": "Any OpenAI-compatible endpoint (base URL + key).",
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
    "tabs.models": "Models",
    "tabs.keys": "API Keys",
    "tabs.quota": "Quota",
    "tabs.settings": "Settings",

    "ov.adapter": "Adapter",
    "ov.baseUrl": "Base URL",
    "ov.status": "Status",
    "ov.publishedModels": "Published models",
    "ov.apiKeys": "API keys",
    "ov.lastRefresh": "Last refresh",
    "ov.refreshInterval": "Refresh interval",
    "ov.discovered": "Discovered models",
    "ov.managed": "Managed by this UI",
    "ov.persisted": "Persisted to config",
    "ov.catalogError": "Catalog error",
    "ov.refreshBtn": "Refresh models",
    "ov.refreshDisabled": "Enable the instance to refresh models",
    "ov.lastRefreshed": "Last refreshed {t}",
    "ov.refreshDone": "Refresh requested — catalog updates in the background.",

    "models.search": "Search models…",
    "models.empty": "No models published.",
    "models.noMatch": "No model matches “{q}”.",
    "models.copy": "Copy public model ID",
    "models.copied": "Copied",
    "models.include": "Include list",
    "models.exclude": "Exclude list",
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
    "keys.replaceBtn": "Replace keys",
    "keys.replaceConfirmTitle": "Replace all keys?",
    "keys.replaceConfirm": "All existing keys for “{id}” will be replaced by the entries you provided.",
    "keys.replaced": "Keys replaced.",
    "keys.empty": "No keys configured.",
    "keys.required": "Enter at least one key.",

    "quota.title": "Upstream quota",
    "quota.snapshot": "Latest snapshot",
    "quota.unsupported": "Quota information is not supported by this provider.",
    "quota.error": "Could not read quota",
    "quota.noKeys": "No quota data available.",
    "quota.sessionRemaining": "Session remaining",
    "quota.weeklyRemaining": "Weekly remaining",
    "quota.balanceUsd": "Balance (USD)",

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

    "app.subtitle": "Quản lý nhà cung cấp upstream",
    "app.notifications": "Thông báo",
    "header.cpamcSession": "Phiên CPAMC",
    "header.disconnect": "Ngắt kết nối",
    "header.refresh": "Làm mới",
    "header.add": "Thêm nhà cung cấp",
    "header.langSwitch": "Đổi ngôn ngữ",
    "header.themeSwitch": "Đổi giao diện",

    "auth.title": "Nhập management key",
    "auth.help": "Trang này quản lý các provider instance qua Management API của host. Khóa chỉ được giữ trong phiên của tab này.",
    "auth.label": "Management key",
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
    "sum.models": "Models đã publish",
    "sum.keys": "Khóa API",

    "banner.title": "Cần chú ý",

    "filter.search": "Tìm nhà cung cấp…",
    "filter.all": "Tất cả",
    "filter.active": "Hoạt động",
    "filter.disabled": "Đã tắt",

    "card.lastSync": "Đồng bộ {t}",
    "card.manage": "Quản lý",
    "card.viewModels": "Xem models",
    "card.menu": "Thao tác",
    "card.enable": "Bật",
    "card.disable": "Tắt",
    "card.refreshModels": "Làm mới models",
    "card.delete": "Xóa",

    "status.active": "Hoạt động",
    "status.disabled": "Đã tắt",
    "status.stale": "Dữ liệu cũ",
    "status.unknown": "Không rõ",

    "empty.none.title": "Chưa có nhà cung cấp nào",
    "empty.none.sub": "Kết nối một nhà cung cấp upstream để publish models qua server này.",
    "empty.none.cta": "Thêm nhà cung cấp đầu tiên",
    "empty.search.title": "Không có kết quả",
    "empty.search.sub": "Không có nhà cung cấp nào khớp “{q}”.",
    "empty.search.clear": "Xóa tìm kiếm",

    "app.addAnother": "Thêm nhà cung cấp khác",

    "time.justNow": "vừa xong",
    "time.minAgo": "{n} phút trước",
    "time.hourAgo": "{n} giờ trước",
    "time.dayAgo": "{n} ngày trước",

    "adapter.ollamacloud.name": "Ollama Cloud",
    "adapter.ollamacloud.desc": "Models Ollama hosted — ollama.com, xác thực bằng API key.",
    "adapter.openai-compat.name": "OpenAI Compatible",
    "adapter.openai-compat.desc": "Endpoint tương thích OpenAI bất kỳ (base URL + key).",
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
    "add.includeModels": "Models cho phép (include)",
    "add.includeHint": "Phân tách bằng dấu phẩy. Để trống = publish mọi model phát hiện được.",
    "add.excludeModels": "Models loại trừ (exclude)",
    "add.customBase": "Base URL tùy chỉnh (ghi đè)",
    "add.private": "Cho phép upstream nội bộ (http / IP private)",
    "add.privateWarn": "Làm giảm bảo vệ SSRF — chỉ bật trong mạng tin cậy. Server vẫn kiểm tra địa chỉ.",
    "add.cancel": "Hủy",
    "add.submit": "Thêm nhà cung cấp",
    "add.ollamaAuto": "Tự động dùng https://ollama.com — có thể ghi đè bên dưới nếu cần.",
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
    "tabs.models": "Models",
    "tabs.keys": "Khóa API",
    "tabs.quota": "Hạn mức",
    "tabs.settings": "Cài đặt",

    "ov.adapter": "Adapter",
    "ov.baseUrl": "Base URL",
    "ov.status": "Trạng thái",
    "ov.publishedModels": "Models đã publish",
    "ov.apiKeys": "Khóa API",
    "ov.lastRefresh": "Làm mới lần cuối",
    "ov.refreshInterval": "Chu kỳ làm mới",
    "ov.discovered": "Models phát hiện được",
    "ov.managed": "Quản lý bởi UI này",
    "ov.persisted": "Đã ghi vào config",
    "ov.catalogError": "Lỗi catalog",
    "ov.refreshBtn": "Làm mới models",
    "ov.refreshDisabled": "Bật instance để làm mới models",
    "ov.lastRefreshed": "Làm mới lần cuối {t}",
    "ov.refreshDone": "Đã yêu cầu làm mới — catalog cập nhật nền.",

    "models.search": "Tìm model…",
    "models.empty": "Chưa có model nào được publish.",
    "models.noMatch": "Không có model khớp “{q}”.",
    "models.copy": "Sao chép public model ID",
    "models.copied": "Đã chép",
    "models.include": "Chỉ gồm",
    "models.exclude": "Loại trừ",
    "models.disabled": "Instance đang tắt — models đã bị rút.",

    "keys.add": "Thêm khóa",
    "keys.addPlaceholder": "sk-…",
    "keys.addBtn": "Thêm",
    "keys.remove": "Xóa khóa",
    "keys.added": "Đã thêm khóa.",
    "keys.removed": "Đã xóa khóa.",
    "keys.removeConfirmTitle": "Xóa khóa này?",
    "keys.removeConfirm": "Khóa “{label}” sẽ bị xóa khỏi “{id}”. Không thể hoàn tác.",
    "keys.lastKey": "Khóa cuối cùng — instance cần ít nhất một khóa",
    "keys.alreadyRemoved": "Khóa này đã bị xóa",
    "keys.removeBtn": "Xóa",
    "keys.replaceTitle": "Thay toàn bộ khóa",
    "keys.replaceSub": "Thay thế toàn bộ tập khóa — các khóa hiện có không được dán lại sẽ bị mất. Mỗi dòng một khóa.",
    "keys.replaceBtn": "Thay khóa",
    "keys.replaceConfirmTitle": "Thay toàn bộ khóa?",
    "keys.replaceConfirm": "Toàn bộ khóa hiện có của “{id}” sẽ bị thay bằng các khóa bạn đã nhập.",
    "keys.replaced": "Đã thay khóa.",
    "keys.empty": "Chưa cấu hình khóa nào.",
    "keys.required": "Nhập ít nhất một khóa.",

    "quota.title": "Hạn mức upstream",
    "quota.snapshot": "Snapshot gần nhất",
    "quota.unsupported": "Nhà cung cấp này không hỗ trợ thông tin hạn mức.",
    "quota.error": "Không đọc được hạn mức",
    "quota.noKeys": "Không có dữ liệu hạn mức.",
    "quota.sessionRemaining": "Còn lại (session)",
    "quota.weeklyRemaining": "Còn lại (tuần)",
    "quota.balanceUsd": "Số dư (USD)",

    "set.baseUrl": "Base URL",
    "set.refreshInterval": "Chu kỳ làm mới",
    "set.include": "Models cho phép (include)",
    "set.exclude": "Models loại trừ (exclude)",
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
  power: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><path d="M8 1.8v5.4"/><path d="M4.5 3.6a5.7 5.7 0 1 0 7 0"/></svg>',
  link: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M6.7 9.3a3 3 0 0 0 4.3.3l2-2a3 3 0 1 0-4.3-4.3l-1.1 1.1"/><path d="M9.3 6.7a3 3 0 0 0-4.3-.3l-2 2a3 3 0 1 0 4.3 4.3l1.1-1.1"/></svg>',
  gauge: '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><path d="M2.4 12.6a6.4 6.4 0 1 1 11.2 0"/><path d="M8 8l2.6-2.6"/><circle cx="8" cy="8" r="1" fill="currentColor"/></svg>'
};
function adapterIcon(id) {
  if (id === "ollamacloud") return "cloud";
  if (id === "openai-compat") return "server";
  return "box";
}

// Issue items from /status are objects {field, message} while mint_issues
// are plain strings — never let "[object Object]" reach the DOM.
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

/* ---------- app state ---------- */

var app = {
  status: null,
  adapters: [],
  loading: false,
  filter: "all",   // all | active | disabled
  search: "",
  authed: false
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
  refreshBusy: false
};
var statusPollTimer = null;
var menuEl = null, menuAnchor = null;
var layerStack = [];   // {el, kind}
var lastFocus = null;

/* ---------- layer stack (drawer > modal > menu) ---------- */

function pushLayer(el_, kind) {
  layerStack.push({ el: el_, kind: kind });
  el_.classList.add("open");
  el_.setAttribute("aria-hidden", "false");
}
function removeLayer(el_) {
  for (var i = layerStack.length - 1; i >= 0; i--) {
    if (layerStack[i].el === el_) { layerStack.splice(i, 1); break; }
  }
  el_.classList.remove("open");
  el_.setAttribute("aria-hidden", "true");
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

function toast(msg, kind) {
  kind = kind || "info";
  var box = $("toasts");
  var t_ = el("div", "toast " + kind);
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
    else if (top.el === $("drawer")) requestCloseDetail();
  }
}

/* ---------- api ---------- */

function api(path, opts) {
  opts = opts || {};
  opts.headers = Object.assign(
    { "Authorization": "Bearer " + mgmtKey(), "Content-Type": "application/json" },
    opts.headers || {});
  return fetch(API + path, opts).then(function(r) {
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
}

/* ---------- helpers ---------- */

function relTime(iso) {
  if (!iso) return t("common.never");
  var ts = Date.parse(iso);
  if (isNaN(ts)) return String(iso);
  var diff = Date.now() - ts;
  if (diff < 0) diff = 0;
  var s = Math.floor(diff / 1000);
  if (s < 45) return t("time.justNow");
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
  $("drawerIcon").innerHTML = ICONS.box;
  $("addIcon").innerHTML = ICONS.plus;
  $("drawerClose").innerHTML = ICONS.x;
  $("addClose").innerHTML = ICONS.x;
  $("advChev").innerHTML = ICONS.chevRight;
  $("btnTheme").innerHTML = themeIsDark() ? ICONS.sun : ICONS.moon;
  $("btnRefresh").innerHTML = ICONS.refresh;
  $("btnLang").textContent = LANG === "vi" ? "VI" : "EN";
  $("btnLang").setAttribute("title", t("header.langSwitch"));
  $("btnTheme").setAttribute("title", t("header.themeSwitch"));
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
  if (app.authed) { renderSummary(); renderBanner(); renderChips(); renderGrid(); }
  if (detail.open && detail.inst) renderDetail();
  renderAddStrings();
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
  // while the user is typing in it or the settings form is dirty.
  var p = $(panelId(detail.tab));
  var busy = (detail.tab === "settings" && detail.settingsDirty) ||
    (p && p.contains(document.activeElement) &&
     document.activeElement !== document.body);
  if (!busy) renderDetailTab();
}

/* ---------- summary ---------- */

function renderSummary() {
  var box = $("summary"); clear(box);
  var defs = [
    { label: t("sum.providers"), ic: "layers", val: "—" },
    { label: t("sum.active"), ic: "power", val: "—" },
    { label: t("sum.models"), ic: "box", val: "—" },
    { label: t("sum.keys"), ic: "key", val: "—" }
  ];
  if (app.status) {
    var list = app.status.instances || [];
    var active = 0, models = 0, keys = 0;
    list.forEach(function(i) {
      if (!i.disabled) active++;
      models += (i.models || []).length;
      keys += (i.keys || []).length;
    });
    defs[0].val = list.length;
    defs[1].val = active;
    defs[2].val = models;
    defs[3].val = keys;
  }
  defs.forEach(function(d) {
    var card = el("div", "stat" + (app.loading ? " loading" : ""));
    var ic = el("span", "stat-ic"); ic.innerHTML = ICONS[d.ic];
    var mid = el("div");
    mid.appendChild(el("div", "stat-label", d.label));
    var v = el("div", "stat-value");
    if (app.loading) { v.innerHTML = '<span class="skel" style="width:44px;height:24px">&nbsp;</span>'; }
    else v.textContent = d.val;
    mid.appendChild(v);
    card.appendChild(ic); card.appendChild(mid);
    box.appendChild(card);
  });
}

/* ---------- banner ---------- */

function renderBanner() {
  var slot = $("bannerSlot"); clear(slot);
  var st = app.status; if (!st) return;
  var items = [];
  if (st.config_error) items.push(String(st.config_error));
  (st.issues || []).forEach(function(i) { items.push(issueText(i)); });
  (st.mint_issues || []).forEach(function(i) { items.push(issueText(i)); });
  if (!items.length) return;
  var b = el("div", "banner"); b.setAttribute("role", "status");
  var ic = el("span"); ic.innerHTML = ICONS.warn;
  var body = el("div");
  body.appendChild(el("strong", null, t("banner.title") + " — "));
  body.appendChild(document.createTextNode(items.join("; ")));
  b.appendChild(ic); b.appendChild(body);
  slot.appendChild(b);
}

/* ---------- chips / search ---------- */

function renderChips() {
  var box = $("statusChips"); clear(box);
  [["all", "filter.all"], ["active", "filter.active"], ["disabled", "filter.disabled"]]
    .forEach(function(pair) {
      var b = document.createElement("button");
      b.className = "chip"; b.type = "button";
      b.textContent = t(pair[1]);
      b.setAttribute("aria-pressed", app.filter === pair[0] ? "true" : "false");
      b.addEventListener("click", function() {
        app.filter = pair[0]; renderChips(); renderGrid();
      });
      box.appendChild(b);
    });
}

var searchDebounce = null;
function filteredInstances() {
  var list = (app.status && app.status.instances) || [];
  var q = app.search.trim().toLowerCase();
  return list.filter(function(i) {
    if (app.filter === "active" && i.disabled) return false;
    if (app.filter === "disabled" && !i.disabled) return false;
    if (!q) return true;
    var hay = [i.id, i.adapter, i.base_url].join(" ").toLowerCase();
    return hay.indexOf(q) !== -1;
  });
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

function renderGrid() {
  var grid = $("grid"); clear(grid);
  if (app.loading && !app.status) {
    grid.appendChild(skeletonCards(6));
    return;
  }
  var list = filteredInstances();
  var total = (app.status && app.status.instances || []).length;
  if (!total) {
    grid.appendChild(emptyState("layers", t("empty.none.title"), t("empty.none.sub"),
      t("empty.none.cta"), function() { openAdd(); }));
    return;
  }
  if (!list.length) {
    grid.appendChild(emptyState("search", t("empty.search.title"),
      t("empty.search.sub", { q: app.search.trim() }),
      t("empty.search.clear"), function() {
        $("searchInput").value = ""; app.search = ""; renderGrid();
      }));
    return;
  }
  list.forEach(function(inst) { grid.appendChild(providerCard(inst)); });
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
  var st = statusOf(inst);
  var badge = el("span", "status-badge");
  var dot = el("span", "dot " + st.cls);
  badge.appendChild(dot);
  badge.appendChild(document.createTextNode(st.label));
  right.appendChild(badge);
  var menuBtn = document.createElement("button");
  menuBtn.className = "btn icon"; menuBtn.type = "button";
  menuBtn.innerHTML = ICONS.dots;
  menuBtn.setAttribute("aria-label", t("card.menu"));
  menuBtn.setAttribute("aria-haspopup", "menu");
  menuBtn.setAttribute("aria-expanded", "false");
  menuBtn.addEventListener("click", function(e) {
    e.stopPropagation();
    openMenu(menuBtn, inst);
  });
  right.appendChild(menuBtn);
  top.appendChild(logo); top.appendChild(names); top.appendChild(right);

  var url = el("div", "pcard-url");
  var uic = el("span"); uic.innerHTML = ICONS.link;
  url.appendChild(uic);
  var host = el("span", null, hostOf(inst.base_url) || "—");
  host.title = inst.base_url || "";
  url.appendChild(host);

  var meta = el("div", "pcard-meta",
    plural("common.modelsOne", "common.modelsMany", (inst.models || []).length) +
    " · " + plural("common.keysOne", "common.keysMany", (inst.keys || []).length));

  var cat = inst.catalog || {};
  var sync = el("div", "pcard-sync", t("card.lastSync", { t: relTime(cat.fetched_at) }));

  card.appendChild(top);
  card.appendChild(url);
  card.appendChild(meta);
  card.appendChild(sync);
  if (cat.error) {
    var err = el("div", "pcard-error");
    var eic = el("span"); eic.innerHTML = ICONS.warn;
    err.appendChild(eic);
    err.appendChild(el("span", null, String(cat.error)));
    card.appendChild(err);
  }

  var foot = el("div", "pcard-foot");
  var manage = document.createElement("button");
  manage.className = "card-btn primary-act"; manage.type = "button";
  manage.textContent = t("card.manage");
  manage.addEventListener("click", function() { openDetail(inst.id, "overview"); });
  var view = document.createElement("button");
  view.className = "card-btn"; view.type = "button";
  view.textContent = t("card.viewModels");
  view.addEventListener("click", function() { openDetail(inst.id, "models"); });
  foot.appendChild(manage); foot.appendChild(view);
  card.appendChild(foot);
  return card;
}

/* ---------- dropdown menu ---------- */

function openMenu(anchor, inst) {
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
    var b = document.createElement("button");
    b.className = "menu-item" + (it.danger ? " danger" : "");
    b.type = "button"; b.setAttribute("role", "menuitem");
    var ic = el("span"); ic.innerHTML = ICONS[it.icon];
    b.appendChild(ic); b.appendChild(document.createTextNode(it.label));
    b.addEventListener("click", function() {
      closeMenu(); runAction(inst, it.act);
    });
    m.appendChild(b);
  });
  document.body.appendChild(m);
  var r = anchor.getBoundingClientRect();
  var mw = 190, mh = m.offsetHeight || 150;
  var x = Math.min(r.right - mw, window.innerWidth - mw - 8);
  if (x < 8) x = 8;
  var y = r.bottom + 6;
  if (y + mh > window.innerHeight - 8) y = Math.max(8, r.top - mh - 6);
  m.style.left = x + "px"; m.style.top = y + "px";
  menuEl = m; menuAnchor = anchor;
  anchor.setAttribute("aria-expanded", "true");
  var first = m.querySelector(".menu-item"); if (first) first.focus();
}
function closeMenu() {
  if (menuEl && menuEl.parentNode) menuEl.parentNode.removeChild(menuEl);
  if (menuAnchor) {
    menuAnchor.setAttribute("aria-expanded", "false");
    try { menuAnchor.focus(); } catch (e) {}
  }
  menuEl = null; menuAnchor = null;
}
document.addEventListener("pointerdown", function(e) {
  if (menuEl && !menuEl.contains(e.target)) closeMenu();
});
// fixed-position menu would detach from its anchor — close instead of drift
window.addEventListener("scroll", function() { if (menuEl) closeMenu(); }, true);
window.addEventListener("resize", function() { if (menuEl) closeMenu(); });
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
  $("fHintAuto").classList.toggle("hidden", !ollama);
  if (ollama) $("fHintAuto").textContent = t("add.ollamaAuto");
  $("fBaseWrap").classList.toggle("hidden", ollama);
  $("fCustomBaseWrap").classList.toggle("hidden", !ollama);
  if (!addState.idEdited) $("fId").value = ollama ? "ollama-cloud" : (a || "").replace(/[^a-zA-Z0-9_-]+/g, "-");
}

function addKeyRow(val) {
  var row = el("div", "krow");
  var inp = document.createElement("input");
  inp.className = "input mono-input"; inp.type = "password";
  inp.autocomplete = "off"; inp.spellcheck = false;
  inp.placeholder = t("keys.addPlaceholder");
  inp.name = "key";
  inp.setAttribute("aria-label", t("add.apiKeys"));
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
  var base;
  if (ollama) {
    base = $("fCustomBase").value.trim() || "https://ollama.com";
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
    return load().then(function() { scrollToCard(spec.id); }).catch(function(){});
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
    if (!window.confirm(t("add.discard"))) return;
  }
  btn.disabled = false; btn.textContent = t("add.submit");
  removeLayer($("addDrawer")); restoreFocus();
}

/* ======================================================================
   Detail drawer
   ====================================================================== */

var TABS = ["overview", "models", "keys", "quota", "settings"];

function openDetail(id, tab) {
  var inst = instById(id);
  if (!inst) { toast(t("act.gone"), "info"); return; }
  var alreadyOpen = $("drawer").classList.contains("open");
  detail.open = true;
  detail.id = id;
  detail.inst = inst;
  detail.tab = TABS.indexOf(tab) >= 0 ? tab : "overview";
  detail.modelsData = null; detail.modelsLoaded = false; detail.modelsLoading = false;
  detail.settingsDirty = false; detail.refreshBusy = false;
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
    if (!window.confirm(t("set.discard"))) return;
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
  TABS.forEach(function(name, idx) {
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
        if (e.key === "Home") { e.preventDefault(); selectTab(TABS[0], true); }
        else if (e.key === "End") { e.preventDefault(); selectTab(TABS[TABS.length - 1], true); }
        return;
      }
      e.preventDefault();
      var next = (idx + dir + TABS.length) % TABS.length;
      selectTab(TABS[next], true);
    });
    list.appendChild(b);
  });
}
function panelId(name) {
  return "panel" + name.charAt(0).toUpperCase() + name.slice(1);
}
function selectTab(name, focusTab) {
  detail.tab = name;
  var tabs = $("tablist").children;
  for (var i = 0; i < tabs.length; i++) {
    var sel = tabs[i].id === "tab-" + name;
    tabs[i].setAttribute("aria-selected", sel ? "true" : "false");
    tabs[i].tabIndex = sel ? 0 : -1;
    if (sel && focusTab) tabs[i].focus();
  }
  TABS.forEach(function(n) {
    var p = $(panelId(n));
    p.classList.toggle("hidden", n !== name);
    p.setAttribute("aria-labelledby", "tab-" + n);
  });
  renderDetailTab();
  if (name === "models") ensureModels();
}

function renderDetailTab() {
  var inst = detail.inst; if (!inst) return;
  var p = $(panelId(detail.tab));
  if (detail.tab === "overview") renderOverview(inst, p);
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

function renderOverview(inst, p) {
  clear(p);
  var cat = inst.catalog || {};
  var defs = el("div", "defs");
  var rows = [
    { label: t("ov.adapter"), value: adapterLabel(inst.adapter) },
    { label: t("ov.baseUrl"), value: inst.base_url || "—", mono: true },
    { label: t("ov.status"), kind: "status" },
    { label: t("ov.publishedModels"), value: String((inst.models || []).length) },
    { label: t("ov.apiKeys"), value: String((inst.keys || []).length) },
    { label: t("ov.refreshInterval"), value: cat.refresh_interval || "—" },
    { label: t("ov.discovered"), value: cat.discovered_count != null ? String(cat.discovered_count) : "—" },
    { label: t("ov.lastRefresh"), value: relTime(cat.fetched_at) },
    { label: t("ov.managed"), value: inst.managed ? t("common.yes") : t("common.none") },
    { label: t("ov.persisted"), value: inst.persisted === false ? t("common.none") : t("common.yes") }
  ];
  rows.forEach(function(r) {
    var row = el("div", "def-row");
    row.appendChild(el("span", "dt", r.label));
    var dd = el("span", "dd" + (r.mono ? " mono" : ""));
    if (r.kind === "status") {
      var st = statusOf(inst);
      var sb = el("span", "status-badge");
      sb.appendChild(el("span", "dot " + st.cls));
      sb.appendChild(document.createTextNode(st.label));
      dd.appendChild(sb);
    } else dd.textContent = r.value;
    row.appendChild(dd);
    defs.appendChild(row);
  });
  if (cat.error) {
    var row = el("div", "def-row");
    row.appendChild(el("span", "dt", t("ov.catalogError")));
    var dd = el("span", "dd"); dd.style.color = "var(--danger-text)";
    dd.textContent = String(cat.error);
    row.appendChild(dd); defs.appendChild(row);
  }
  p.appendChild(defs);

  if (inst.issues && inst.issues.length) {
    inst.issues.forEach(function(i) {
      var row = el("p", "warn");
      var ic = el("span"); ic.innerHTML = ICONS.warn;
      row.appendChild(ic); row.appendChild(document.createTextNode(issueText(i)));
      p.appendChild(row);
    });
  }

  var actions = el("div", "line-actions");
  var rb = document.createElement("button");
  rb.className = "btn ghost"; rb.type = "button";
  rb.innerHTML = (detail.refreshBusy ? '<span class="spinner"></span> ' : '') + esc(t("ov.refreshBtn"));
  rb.disabled = detail.refreshBusy || !!inst.disabled;
  if (inst.disabled) rb.title = t("ov.refreshDisabled");
  rb.addEventListener("click", function() { doRefreshModels(inst); });
  var lr = el("span", "hint", t("ov.lastRefreshed", { t: relTime(cat.fetched_at) }));
  lr.style.alignSelf = "center";
  actions.appendChild(rb); actions.appendChild(lr);
  p.appendChild(actions);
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
  var inp = document.createElement("input");
  inp.className = "input"; inp.type = "search";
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
  searchWrap.appendChild(inp);
  p.appendChild(searchWrap);
  var rowsBox = el("div", "model-rows");
  p.appendChild(rowsBox);
  renderModelRows(inst, p);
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
  models.forEach(function(m) {
    var upstream = String(m);
    if (upstream.indexOf(inst.id + "/") === 0) upstream = upstream.slice(inst.id.length + 1);
    var pub = String(m);
    if (q && (upstream.toLowerCase().indexOf(q) === -1 && pub.toLowerCase().indexOf(q) === -1)) return;
    shown++;
    var row = el("div", "model-row");
    var ic = el("span", "model-ic"); ic.innerHTML = ICONS.box;
    var names = el("div", "model-names");
    names.appendChild(el("div", "model-name", upstream));
    names.appendChild(el("div", "model-pub", pub));
    row.appendChild(ic); row.appendChild(names);
    var ctxVal = ctx[upstream] || ctx[pub];
    if (typeof ctxVal === "number" && ctxVal > 0) {
      row.appendChild(el("span", "model-ctx", fmtNum(ctxVal) + " ctx"));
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
        setTimeout(function() {
          copy.innerHTML = ICONS.copy; copy.classList.remove("copied");
        }, 1500);
      });
    });
    row.appendChild(copy);
    rowsBox.appendChild(row);
  });
  if (!shown) {
    rowsBox.appendChild(el("p", "muted",
      models.length ? t("models.noMatch", { q: modelQuery.trim() }) : t("models.empty")));
  }
}
function fmtNum(n) {
  if (n >= 1000000) return (n / 1000000).toFixed(1).replace(/\.0$/, "") + "M";
  if (n >= 1000) return Math.round(n / 1000) + "k";
  return String(n);
}
function copyText(str, done) {
  function fallback() {
    var ta = document.createElement("textarea");
    ta.value = str;
    ta.style.position = "fixed"; ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand("copy"); } catch (e) {}
    document.body.removeChild(ta);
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
  if (!keys.length) p.appendChild(el("p", "muted", t("keys.empty")));
  keys.forEach(function(k) {
    var row = el("div", "key-row");
    var ic = el("span", "key-ic"); ic.innerHTML = ICONS.key;
    var main = el("div", "key-main");
    main.appendChild(el("div", "key-label", k.label || ("key " + k.index)));
    if (k.auth_file) main.appendChild(el("div", "key-file", k.auth_file));
    row.appendChild(ic); row.appendChild(main);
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
    p.appendChild(row);
  });

  var addRow = el("div", "key-add");
  var inp = document.createElement("input");
  inp.className = "input mono-input"; inp.type = "password";
  inp.autocomplete = "off"; inp.spellcheck = false;
  inp.placeholder = t("keys.addPlaceholder");
  inp.name = "key";
  inp.setAttribute("aria-label", t("keys.add"));
  var eye = document.createElement("button");
  eye.className = "btn icon"; eye.type = "button"; eye.innerHTML = ICONS.eye;
  eye.setAttribute("aria-label", t("add.showKey"));
  var vis = false;
  eye.addEventListener("click", function() {
    vis = !vis; inp.type = vis ? "text" : "password";
    eye.innerHTML = vis ? ICONS.eyeOff : ICONS.eye;
  });
  var addBtn = document.createElement("button");
  addBtn.className = "btn primary sm"; addBtn.type = "button";
  addBtn.textContent = t("keys.addBtn");
  function doAdd() {
    var v = inp.value.trim();
    if (!v) { inp.focus(); return; }
    addBtn.disabled = true;
    api("/instances/keys?id=" + encodeURIComponent(inst.id),
      { method: "POST", body: JSON.stringify({ keys: [v] }) })
      .then(function() {
        inp.value = ""; toast(t("keys.added"), "ok");
        return load().catch(function(){});
      })
      .catch(function(e) { if (!isAuthErr(e)) toast(e.message, "err"); })
      .then(function() { addBtn.disabled = false; });
  }
  addBtn.addEventListener("click", doAdd);
  inp.addEventListener("keydown", function(e) { if (e.key === "Enter") doAdd(); });
  addRow.appendChild(inp); addRow.appendChild(eye); addRow.appendChild(addBtn);
  p.appendChild(addRow);

  var adv = el("div", "adv-block");
  adv.appendChild(el("div", "adv-title", t("keys.replaceTitle")));
  adv.appendChild(el("div", "adv-sub", t("keys.replaceSub")));
  var ta = document.createElement("textarea");
  ta.className = "input mono-input"; ta.rows = 4;
  ta.setAttribute("aria-label", t("keys.replaceTitle"));
  ta.placeholder = t("keys.addPlaceholder");
  ta.style.resize = "vertical";
  adv.appendChild(ta);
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
  adv.appendChild(rb);
  p.appendChild(adv);
}

/* ---- quota ---- */

function renderQuota(inst, p) {
  clear(p);
  var q = inst.quota;
  if (!q || typeof q !== "object" || !Object.keys(q).length) {
    var box = emptyState("gauge", t("quota.title"), t("quota.unsupported"), null, null);
    p.appendChild(box);
    return;
  }
  var note = el("p", "qnote", t("quota.snapshot"));
  note.style.marginBottom = "10px";
  p.appendChild(note);
  var any = false;
  Object.keys(q).forEach(function(masked) {
    var entry = q[masked] || {};
    var card = el("div", "qcard");
    var head = el("div", "qhead");
    var ic = el("span", "key-ic"); ic.innerHTML = ICONS.key;
    head.appendChild(ic);
    head.appendChild(el("span", "qkey", masked));
    card.appendChild(head);
    if (entry.error) {
      var e = el("div", "qerror");
      e.appendChild(el("span", null, t("quota.error") + ": "));
      e.appendChild(el("span", null, String(entry.error)));
      card.appendChild(e);
    } else {
      var bal = (entry.balance && typeof entry.balance === "object") ? entry.balance : entry;
      renderBalance(card, bal);
      any = true;
    }
    p.appendChild(card);
  });
  if (!any) p.appendChild(el("p", "muted", t("quota.noKeys")));
}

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
    var fill = el("div", "qbar-fill" + (pct < 15 ? " low" : pct < 40 ? " mid" : ""));
    fill.style.width = pct + "%";
    bar.appendChild(fill);
    row.appendChild(bar);
    row.appendChild(el("span", "qbar-val", pct + "%"));
    card.appendChild(row);
    drawn = true;
  });
  var shown = {};
  ["session_remaining_pct", "weekly_remaining_pct"].forEach(function(k) { shown[k] = 1; });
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
    var row = el("div", "qkv");
    row.appendChild(el("span", "k", pair[0]));
    row.appendChild(el("span", "v", pair[1]));
    card.appendChild(row);
    drawn = true;
  });
  if (!drawn) card.appendChild(el("p", "muted", t("quota.noKeys")));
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

/* ---------- status poll (only while detail open) ---------- */

function startStatusPoll() {
  stopStatusPoll();
  statusPollTimer = setInterval(function() {
    if (!detail.open) { stopStatusPoll(); return; }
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
    load().catch(function(){}).then(function() { b.classList.remove("spin-ic"); });
  });
  $("btnDisconnect").addEventListener("click", function() {
    setKey(""); stopAll(); stopStatusPoll();
    closeAllLayers(); detail.open = false;
    app.status = null; app.adapters = [];
    showKey("");
  });
  $("btnAdd").addEventListener("click", openAdd);
  $("addGhost").addEventListener("click", openAdd);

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
    clearTimeout(searchDebounce);
    searchDebounce = setTimeout(function() {
      app.search = si.value; renderGrid();
    }, 200);
  });

  $("drawerClose").addEventListener("click", requestCloseDetail);
  $("addClose").addEventListener("click", requestCloseAdd);
  $("addCancel").addEventListener("click", requestCloseAdd);
  $("addSubmit").addEventListener("click", submitAdd);
  $("addKeyRow").addEventListener("click", function() { addKeyRow(""); addState.dirty = true; });
  $("fId").addEventListener("input", function() { addState.idEdited = true; addState.dirty = true; });
  ["fBase", "fRefresh", "fInclude", "fExclude", "fCustomBase"].forEach(function(id) {
    $(id).addEventListener("input", function() { addState.dirty = true; });
  });
  $("fPrivate").addEventListener("change", function() { addState.dirty = true; });

  // backdrop clicks close the drawer on top (with dirty-check for add)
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
            if (!ov) { LANG = resolveLang(); applyI18n(); initHeader(); if (app.authed) renderAll(); }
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
