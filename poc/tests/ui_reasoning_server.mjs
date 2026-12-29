// ui_reasoning_server.mjs — zero-dependency mock backend for browser
// verification of the Smart Routing management UI (CLOSEOUT §4.4).
//
// Serves the composed single-file UI (same inline composition as
// internal/management/ui.go) plus the management endpoints the routing
// tab actually calls, with in-memory state and a JS mirror of the
// reasoning-level intersection engine (modelmeta/levels.go):
//   GET    /ui                                          -> composed HTML
//   GET    /v0/management/plugins/provider-hub/status   -> minimal status
//   GET    /v0/management/plugins/provider-hub/routing  -> {enabled, virtual_models[]}
//   PUT    .../routing                                  -> {enabled} toggle
//   GET    .../routing/models                           -> {models:[{id,providers[]}]}
//   POST   .../routing/aliases                          -> create (201)
//   PUT    .../routing/aliases?alias=                   -> patch
//   DELETE .../routing/aliases?alias=                   -> delete
//   POST   .../routing/aliases/preview[?alias=]         -> dry-run, never persists
//   GET    /v8/management/routing/model-definitions/<ch>-> thinking fixtures
//
// Preview delay knobs (test hooks, query params on /ui or preview URL):
//   ?pdelay=1   -> every OTHER preview response is delayed ~450ms so rapid
//                  edits land out of order (stale-response test).
//   ?missing=1  -> target "model-d" reports missing metadata (LevelsSource
//                  unknown) instead of its fixture.
//   ?unsupported=1 -> target "model-e" reports an authoritative empty set.
//
// State is in-memory per process; nothing touches the real host.

import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ASSETS = path.resolve(HERE, "../../internal/management/assets");

const cssMarker = `    <link rel="stylesheet" href="app.css">`;
const jsMarker = `    <script src="app.js"></script>`;

function composeUI() {
  const html = fs.readFileSync(path.join(ASSETS, "index.html"), "utf8");
  const css = fs.readFileSync(path.join(ASSETS, "app.css"), "utf8");
  const js = fs.readFileSync(path.join(ASSETS, "app.js"), "utf8");
  // Replacement MUST be a function: app.js/app.css contain "$&"/"$'"-style
  // sequences that String.replace would otherwise interpret as backrefs.
  return html
    .replace(cssMarker, () => "    <style>\n" + css + "</style>")
    .replace(jsMarker, () => "    <script>\n" + js + "</script>");
}

// ---------------------------------------------------------------------------
// metadata fixtures (spec table SMART_ROUTING_REASONING_PROMPT.md §1)
// ---------------------------------------------------------------------------
// model id -> thinking levels fixture. "model-d" has NO metadata entry
// (missing_data); "model-e" has an authoritative empty level set
// (unsupported). Provider pin "prov-a".."prov-e" maps 1:1 for the
// /routing/models + model-definitions channels.
const LEVEL_ORDER = ["none", "off", "minimal", "low", "medium", "high", "xhigh", "max"];
const FIXTURES = {
  "model-a": { provider: "prov-a", levels: ["low", "high", "max"], zero: false },
  "model-b": { provider: "prov-b", levels: ["low", "medium", "high", "xhigh", "max"], zero: false },
  "model-c": { provider: "prov-c", levels: ["low", "medium", "high"], zero: false },
  "model-d": { provider: "prov-d", levels: null },          // missing_data
  "model-e": { provider: "prov-e", levels: [], emptySet: true }, // unsupported
};

// ---------------------------------------------------------------------------
// intersection engine mirror (internal/core/modelmeta/levels.go)
// ---------------------------------------------------------------------------
function normalizeLevel(l) { return String(l || "").trim().toLowerCase(); }

function normalizeLevels(levels) {
  const seen = new Set(), out = [];
  for (const l of levels || []) {
    const n = normalizeLevel(l);
    if (!n || seen.has(n)) continue;
    seen.add(n); out.push(n);
  }
  if (!out.length) return null;
  const rank = new Map(LEVEL_ORDER.map((l, i) => [l, i]));
  out.sort((a, b) => {
    const ra = rank.has(a) ? rank.get(a) : LEVEL_ORDER.length;
    const rb = rank.has(b) ? rank.get(b) : LEVEL_ORDER.length;
    if (ra !== rb) return ra - rb;
    if (rank.has(a) && rank.has(b)) return 0;
    return a < b ? -1 : a > b ? 1 : 0;
  });
  return out;
}

// Per-target state: ok | missing_data | unsupported (levels.go vocabulary).
function targetLevelInfo(modelId, flags) {
  const f = FIXTURES[modelId];
  if (!f) return { state: "missing_data", levels: null, source: "unknown" };
  if (flags.unsupported && modelId === "model-e")
    return { state: "unsupported", levels: [], source: "runtime" };
  if (flags.missing && modelId === "model-d")
    return { state: "missing_data", levels: null, source: "unknown" };
  if (f.levels === null) return { state: "missing_data", levels: null, source: "unknown" };
  if (f.levels.length === 0) return { state: "unsupported", levels: [], source: "runtime" };
  const lv = normalizeLevels(f.levels);
  if (!lv) return { state: "missing_data", levels: null, source: "unknown" };
  return { state: "ok", levels: lv, source: "runtime" };
}

function intersectLevels(inputs) {
  // inputs: [{label, state, levels}] — enabled targets only.
  const res = { state: "", levels: null, targets: [], reason: "" };
  if (!inputs.length) {
    res.state = "no_targets"; res.reason = "no enabled targets";
    return res;
  }
  const missing = [], unsupported = [];
  let intersection = null, first = true;
  for (const in_ of inputs) {
    res.targets.push({
      model: in_.label, state: in_.state,
      ...(in_.levels && in_.levels.length ? { levels: in_.levels } : {}),
      ...(in_.provider ? { provider: in_.provider } : {}),
    });
    if (in_.state === "missing_data") missing.push(in_.label);
    else if (in_.state === "unsupported") unsupported.push(in_.label);
    else {
      if (first) { intersection = in_.levels.slice(); first = false; }
      else {
        const b = new Set(in_.levels);
        intersection = intersection.filter((l) => b.has(l));
      }
    }
  }
  res.levels = intersection;
  if (unsupported.length) {
    res.state = "unsupported";
    res.reason = "confirmed no effort-level support: " + unsupported.join(", ");
  } else if (missing.length) {
    res.state = "missing_data";
    res.reason = "no verified reasoning metadata for: " + missing.join(", ");
  } else if (!intersection || !intersection.length) {
    res.state = "empty_intersection"; res.levels = null;
    res.reason = "no reasoning level is common to every enabled target";
  } else {
    res.state = "ok";
  }
  return res;
}

// EffectiveReasoningMode (config/routing.go): explicit auto/fixed win;
// unset + any target reasoning override -> legacy; else auto.
function effectiveMode(spec) {
  const m = String(spec.reasoning_mode || "").trim().toLowerCase();
  if (m === "auto" || m === "fixed") return m;
  for (const t of spec.targets || []) {
    if (String(t.reasoning || "").trim() !== "") return "legacy";
  }
  return "auto";
}

// aliasReasoningWarnings (manage.go) — same message templates.
function aliasWarnings(spec, report) {
  const warns = [];
  const mode = effectiveMode(spec);
  for (const t of spec.targets || []) {
    const r = String(t.reasoning || "").trim();
    if (!r) continue;
    if (mode === "legacy") {
      warns.push(`per-target reasoning override "${r}" on target "${t.model}" is active; client-selected levels are not controllable`);
    } else {
      warns.push(`per-target reasoning override "${r}" on target "${t.model}" is inert under reasoning_mode "${mode}"`);
    }
  }
  if (mode === "fixed" && report && report.state !== "ok") {
    warns.push(`fixed_effort "${spec.fixed_effort || ""}" cannot be verified: reasoning state ${report.state} (${report.reason || ""})`);
  }
  return warns;
}

// reasoningReport (manage.go): intersection over ENABLED targets only.
function reasoningReport(spec, flags) {
  const inputs = [];
  const enabledIdx = [];
  (spec.targets || []).forEach((t, i) => {
    if (t.enabled === false) return;
    enabledIdx.push(i);
    const info = targetLevelInfo(t.model, flags);
    inputs.push({
      label: t.model, state: info.state, levels: info.levels,
      provider: t.provider || FIXTURES[t.model]?.provider || undefined,
    });
  });
  const res = intersectLevels(inputs);
  const out = { state: res.state, targets: res.targets };
  if (res.levels && res.levels.length) out.levels = res.levels;
  if (res.reason) out.reason = res.reason;
  return out;
}

function aliasView(alias, spec, flags) {
  const mode = effectiveMode(spec);
  const report = reasoningReport(spec, flags);
  const targets = (spec.targets || []).map((t) => {
    const info = targetLevelInfo(t.model, flags);
    const row = {
      model: t.model,
      enabled: t.enabled !== false,
      reasoning_state: info.state,
      reasoning_levels_source: info.source,
      state: {},
    };
    if (info.levels && info.levels.length) row.reasoning_levels = info.levels;
    if (t.provider) row.provider = t.provider;
    if (t.reasoning) row.reasoning = t.reasoning;
    if (t.context_window > 0) {
      row.context_window = t.context_window;
      row.context_source = "override";
    }
    if (t.max_output > 0) {
      row.max_output = t.max_output;
      row.max_output_source = "override";
    }
    return row;
  });
  const v = {
    alias,
    display_name: spec.display_name || "",
    enabled: spec.enabled !== false,
    context_policy: spec.context_policy || "",
    targets,
    reasoning_mode: mode,
    reasoning_mode_configured: String(spec.reasoning_mode || ""),
    reasoning: report,
    canonical_id: spec.enabled !== false && flags.routingEnabled !== false
      ? "smart/" + alias : "",
    public_ids: spec.enabled !== false && flags.routingEnabled !== false
      ? ["smart/" + alias] : [],
    recent_events: [],
  };
  if (spec.context_policy === "custom") {
    if (spec.context_window > 0) {
      v.context_window = spec.context_window; v.context_source = "override";
    }
    if (spec.output_budget > 0) {
      v.max_output = spec.output_budget; v.max_output_source = "override";
    }
  }
  if (mode === "fixed") v.fixed_effort = String(spec.fixed_effort || "");
  const warns = aliasWarnings(spec, report);
  if (warns.length) v.reasoning_warnings = warns;
  return v;
}

function routingPayload(state, flags) {
  return {
    enabled: flags.routingEnabled !== false,
    virtual_models: Object.keys(state.aliases)
      .sort()
      .map((a) => aliasView(a, state.aliases[a], flags)),
    stream_reads: 0,
    recent: [],
  };
}

// ---------------------------------------------------------------------------
// seed state — covers every testcase in ui_reasoning.mjs
// ---------------------------------------------------------------------------
function seedAliases() {
  return {
    "auto-chain": {
      display_name: "Auto Chain",
      enabled: true,
      reasoning_mode: "auto",
      fixed_effort: "",
      context_policy: "",
      context_window: 0, output_budget: 0,
      targets: [
        { model: "model-a", provider: "prov-a", enabled: true },
        { model: "model-b", provider: "prov-b", enabled: true },
        { model: "model-c", provider: "prov-c", enabled: true },
      ],
    },
    "legacy-ovr": {
      display_name: "",
      enabled: true,
      reasoning_mode: "",
      fixed_effort: "",
      context_policy: "",
      context_window: 0, output_budget: 0,
      targets: [
        { model: "model-a", provider: "prov-a", enabled: true, reasoning: "high" },
        { model: "model-b", provider: "prov-b", enabled: true },
      ],
    },
    "missing-d": {
      display_name: "",
      enabled: true,
      reasoning_mode: "auto",
      fixed_effort: "",
      context_policy: "",
      context_window: 0, output_budget: 0,
      targets: [
        { model: "model-a", provider: "prov-a", enabled: true },
        { model: "model-d", provider: "prov-d", enabled: true },
      ],
    },
    "unsupported-e": {
      display_name: "",
      enabled: true,
      reasoning_mode: "auto",
      fixed_effort: "",
      context_policy: "",
      context_window: 0, output_budget: 0,
      targets: [
        { model: "model-a", provider: "prov-a", enabled: true },
        { model: "model-e", provider: "prov-e", enabled: true },
      ],
    },
  };
}

// ---------------------------------------------------------------------------
// request validation (mirrors management.go bounds + BuildRouting essentials)
// ---------------------------------------------------------------------------
const ALIAS_RE = /^[a-z0-9][a-z0-9-]*$/;

function normTarget(t) {
  return {
    model: String(t.model || "").trim(),
    provider: String(t.provider || "").trim(),
    reasoning: String(t.reasoning || "").trim(),
    context_window: Number(t.context_window) > 0 ? Math.floor(Number(t.context_window)) : 0,
    max_output: Number(t.max_output) > 0 ? Math.floor(Number(t.max_output)) : 0,
    enabled: t.enabled !== false,
  };
}

function validateTargets(targets, errs) {
  if (!Array.isArray(targets) || !targets.length) {
    errs.push({ field: "targets", message: "targets must not be empty" });
    return [];
  }
  if (targets.length > 64) {
    errs.push({ field: "targets", message: "targets: at most 64 entries" });
    return [];
  }
  const out = [];
  for (const t of targets) {
    const nt = normTarget(t || {});
    if (!nt.model) {
      errs.push({ field: "targets", message: "target model must not be empty" });
      continue;
    }
    if (nt.model.length > 256 || nt.provider.length > 128 || nt.reasoning.length > 32) {
      errs.push({ field: "targets", message: "target field too long" });
      continue;
    }
    if (nt.context_window < 0 || nt.max_output < 0) {
      errs.push({ field: "targets", message: "target context_window/max_output must not be negative" });
      continue;
    }
    out.push(nt);
  }
  return out;
}

function specFromCreate(req) {
  return {
    display_name: String(req.display_name || "").trim(),
    enabled: req.enabled !== false,
    reasoning_mode: String(req.reasoning_mode || "").trim().toLowerCase(),
    fixed_effort: String(req.fixed_effort || "").trim().toLowerCase(),
    context_policy: String(req.context_policy || "").trim(),
    context_window: Number(req.context_window) > 0 ? Math.floor(Number(req.context_window)) : 0,
    output_budget: Number(req.output_budget) > 0 ? Math.floor(Number(req.output_budget)) : 0,
    targets: (req.targets || []).map(normTarget),
  };
}

function validateSpec(spec, errs) {
  const mode = spec.reasoning_mode;
  if (mode && mode !== "auto" && mode !== "fixed") {
    errs.push({ field: "reasoning_mode",
      message: `reasoning_mode must be "auto" or "fixed", got "${mode}"` });
  }
  if (spec.fixed_effort && mode !== "fixed") {
    errs.push({ field: "fixed_effort",
      message: "fixed_effort requires reasoning_mode \"fixed\"" });
  }
  if (mode === "fixed" && !spec.fixed_effort) {
    errs.push({ field: "fixed_effort",
      message: "reasoning_mode \"fixed\" requires fixed_effort" });
  }
  if (spec.reasoning_mode.length > 32 || spec.fixed_effort.length > 32) {
    errs.push({ field: "reasoning", message: "reasoning_mode/fixed_effort too long" });
  }
  if (spec.context_policy === "custom" &&
      (!spec.context_window || !spec.output_budget || spec.context_window < spec.output_budget)) {
    errs.push({ field: "context", message: "custom context policy requires context_window >= output_budget > 0" });
  }
}

// ---------------------------------------------------------------------------
// server
// ---------------------------------------------------------------------------
export function startServer(opts = {}) {
  const port = opts.port || 18211;
  const state = {
    aliases: seedAliases(),
    routingEnabled: true,
    previewSeq: 0,
    previewLog: [],
    // Test-control flags (set via /__ctl or ?missing=1-style query on any
    // request): missing -> model-d reports missing_data; unsupported ->
    // model-e reports unsupported; pdelay -> alternate preview responses
    // are delayed to force out-of-order arrival.
    flags: { missing: false, unsupported: false, pdelay: false },
  };
  const uiHTML = composeUI();

  const flags = (req) => {
    const q = new URL(req.url, "http://x").searchParams;
    return {
      missing: state.flags.missing || q.get("missing") === "1",
      unsupported: state.flags.unsupported || q.get("unsupported") === "1",
      pdelay: state.flags.pdelay || q.get("pdelay") === "1",
      routingEnabled: state.routingEnabled,
    };
  };

  function send(res, status, body, type) {
    const data = typeof body === "string" || Buffer.isBuffer(body)
      ? body : JSON.stringify(body);
    res.writeHead(status, {
      "Content-Type": type || (Buffer.isBuffer(body) || typeof body === "string"
        ? "text/plain; charset=utf-8" : "application/json; charset=utf-8"),
      "Cache-Control": "no-store",
      "X-Content-Type-Options": "nosniff",
    });
    res.end(data);
  }
  const json = (res, status, obj) => send(res, status, obj);
  const err = (res, status, code, message) =>
    json(res, status, { error: { code, message } });

  function readBody(req) {
    return new Promise((resolve, reject) => {
      const chunks = [];
      req.on("data", (c) => { chunks.push(c); if (Buffer.concat(chunks).length > 65536) req.destroy(); });
      req.on("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
      req.on("error", reject);
    });
  }

  async function handle(req, res) {
    const u = new URL(req.url, "http://x");
    const p = u.pathname;
    const method = req.method || "GET";

    if (method === "OPTIONS") { res.writeHead(204); return res.end(); }
    if (p === "/favicon.ico") { res.writeHead(204); return res.end(); }
    // Test-control endpoint: /__ctl?missing=1&unsupported=1&pdelay=1
    if (p === "/__ctl") {
      setFlags({
        missing: u.searchParams.get("missing") === "1",
        unsupported: u.searchParams.get("unsupported") === "1",
        pdelay: u.searchParams.get("pdelay") === "1",
      });
      return json(res, 200, { ok: true, flags: state.flags });
    }
    if (p === "/ui" || p === "/") {
      return send(res, 200, uiHTML, "text/html; charset=utf-8");
    }

    const MGMT = "/v0/management/plugins/provider-hub";
    const API8 = "/v8/management";

    if (p === MGMT + "/status" && method === "GET") {
      const rt = state.routingEnabled || Object.keys(state.aliases).length;
      return json(res, 200, {
        plugin: "provider-hub",
        version: "mock-ui",
        enabled: true,
        priority: 0,
        configured_at: "2026-01-01T00:00:00Z",
        instances: [{
          id: "prov-a", adapter: "openai-compat",
          base_url: "https://mock.invalid", disabled: false,
          keys: [{ index: 0, label: "sk-…abcd", auth_file: "a.json" }],
          models: ["model-a"], refresh_interval: "5m",
          served_at: new Date().toISOString(),
          catalog: { fetched_at: new Date().toISOString() },
        }],
        issues: [],
        adapters: ["openai-compat", "ollamacloud"],
        ...(rt ? { routing: {
          enabled: state.routingEnabled,
          models: [], stream_reads: 0, recent: [],
        } } : {}),
      });
    }

    if (p === MGMT + "/routing/models" && method === "GET") {
      const models = Object.values(FIXTURES).map((f) => ({
        id: Object.keys(FIXTURES).find((k) => FIXTURES[k] === f),
        providers: [f.provider],
      }));
      return json(res, 200, { models });
    }

    if (p === MGMT + "/routing" && method === "GET") {
      return json(res, 200, routingPayload(state, flags(req)));
    }
    if (p === MGMT + "/routing" && method === "PUT") {
      const body = JSON.parse((await readBody(req)) || "{}");
      if (typeof body.enabled !== "boolean")
        return err(res, 400, "invalid_routing", `{"enabled": bool} required`);
      state.routingEnabled = body.enabled;
      return json(res, 200, routingPayload(state, flags(req)));
    }

    if (p === MGMT + "/routing/aliases/preview" && method === "POST") {
      const fl = flags(req);
      const bodyText = await readBody(req);
      let reqBody = {};
      try { reqBody = JSON.parse(bodyText || "{}"); } catch { /* validation below */ }
      const qAlias = (u.searchParams.get("alias") || "").trim();
      const alias = (qAlias || String(reqBody.alias || "").trim());
      const aliasSet = qAlias !== "";
      const seq = ++state.previewSeq;
      state.previewLog.push({ seq, alias, aliasSet, targets: (reqBody.targets || []).length });

      const respond = () => {
        const out = {
          alias, valid: true, errors: [], warnings: [],
        };
        const errs = out.errors;
        const exists = Object.prototype.hasOwnProperty.call(state.aliases, alias);
        if (aliasSet && !exists)
          errs.push({ field: "alias", message: `alias ${alias} not found` });
        if (!aliasSet && exists)
          errs.push({ field: "alias", message: `alias ${alias} already exists` });
        if (!ALIAS_RE.test(alias))
          errs.push({ field: "alias", message: "alias must match ^[a-z0-9][a-z0-9-]*$" });

        // Candidate spec: update-shaped folds empty fields onto stored.
        let spec;
        if (aliasSet && exists) {
          const stored = state.aliases[alias];
          spec = {
            ...stored,
            display_name: reqBody.display_name !== undefined && String(reqBody.display_name).trim() !== ""
              ? String(reqBody.display_name).trim() : stored.display_name,
            enabled: reqBody.enabled !== undefined ? !!reqBody.enabled : stored.enabled,
            context_policy: reqBody.context_policy !== undefined && String(reqBody.context_policy).trim() !== ""
              ? String(reqBody.context_policy).trim() : stored.context_policy,
            context_window: reqBody.context_window > 0 ? Math.floor(reqBody.context_window) : stored.context_window,
            output_budget: reqBody.output_budget > 0 ? Math.floor(reqBody.output_budget) : stored.output_budget,
            reasoning_mode: reqBody.reasoning_mode !== undefined && String(reqBody.reasoning_mode).trim() !== ""
              ? String(reqBody.reasoning_mode).trim().toLowerCase() : stored.reasoning_mode,
            fixed_effort: reqBody.fixed_effort !== undefined
              ? String(reqBody.fixed_effort).trim().toLowerCase() : stored.fixed_effort,
            targets: Array.isArray(reqBody.targets) && reqBody.targets.length
              ? reqBody.targets.map(normTarget)
              : stored.targets.map((t) => ({ ...t })),
          };
          // BuildRouting invariant: leaving fixed drops the stored effort.
          if (spec.reasoning_mode !== "fixed") spec.fixed_effort = "";
        } else {
          spec = specFromCreate(reqBody);
          const targets = validateTargets(reqBody.targets, errs);
          if (targets.length) spec.targets = targets;
          else if (!errs.some((e) => e.field === "targets"))
            errs.push({ field: "targets", message: "targets must not be empty" });
        }
        validateSpec(spec, errs);

        // Warnings mirror BuildRouting issues (non-fatal).
        const issues = [];
        const mode = spec.reasoning_mode;
        if (mode === "auto" || mode === "fixed") {
          for (const t of spec.targets || []) {
            if (String(t.reasoning || "").trim() !== "") {
              issues.push({ field: `targets.${t.model}.reasoning`,
                message: `per-target reasoning override "${t.reasoning}" is inert under reasoning_mode "${mode}"` });
            }
          }
        }
        out.warnings = issues;

        const report = reasoningReport(spec, fl);
        report.mode = effectiveMode(spec);
        report.mode_configured = String(spec.reasoning_mode || "");
        out.reasoning = report;

        if (effectiveMode(spec) === "fixed") {
          if (report.state === "ok") {
            const lv = report.levels || [];
            out.fixed_effort_valid = lv.includes(normalizeLevel(spec.fixed_effort));
            if (out.fixed_effort_valid === false) {
              out.fixed_effort_error = `fixed_effort "${spec.fixed_effort}" is not in the shared reasoning levels ${JSON.stringify(lv)}`;
            }
          } else {
            out.fixed_effort_valid = false;
            out.fixed_effort_error = `cannot verify fixed_effort: reasoning state ${report.state} (${report.reason || ""})`;
          }
          // Enabled fixed aliases are only valid when the effort can be
          // proven — mirrors manage.go PreviewVirtualModel; disabled
          // drafts stay valid so the form can stage them (closeout §1).
          if (spec.enabled !== false && out.fixed_effort_valid === false) {
            errs.push({ field: "fixed_effort", message: out.fixed_effort_error });
          }
        }
        out.valid = errs.length === 0;
        return out;
      };

      // ?pdelay=1 -> alternate responses reversed: even seq delayed, odd fast.
      const doSend = () => json(res, 200, respond());
      if (fl.pdelay && seq % 2 === 0) {
        state.previewLog[state.previewLog.length - 1].delayed = true;
        setTimeout(doSend, 450);
      } else {
        doSend();
      }
      return;
    }

    if (p === MGMT + "/routing/aliases" && method === "POST") {
      let reqBody = {};
      try { reqBody = JSON.parse((await readBody(req)) || "{}"); } catch {
        return err(res, 400, "invalid_body", "invalid JSON body");
      }
      const alias = String(reqBody.alias || "").trim();
      const errs = [];
      if (!alias) return err(res, 400, "missing_alias", "alias required");
      if (alias.length > 128) return err(res, 400, "invalid_routing", "alias: at most 128 chars");
      if (!ALIAS_RE.test(alias))
        return err(res, 400, "invalid_routing", "alias must match ^[a-z0-9][a-z0-9-]*$");
      if (Object.prototype.hasOwnProperty.call(state.aliases, alias))
        return err(res, 409, "alias_exists", "alias " + alias + " already exists");
      const targets = validateTargets(reqBody.targets, errs);
      const spec = specFromCreate(reqBody);
      if (targets.length) spec.targets = targets;
      validateSpec(spec, errs);
      if (errs.length) return json(res, 400, { error: { code: "invalid_target", message: errs[0].message } });
      state.aliases[alias] = spec;
      return json(res, 201, aliasView(alias, spec, flags(req)));
    }

    if (p === MGMT + "/routing/aliases" && method === "PUT") {
      const qAlias = (u.searchParams.get("alias") || "").trim();
      let reqBody = {};
      try { reqBody = JSON.parse((await readBody(req)) || "{}"); } catch {
        return err(res, 400, "invalid_body", "invalid JSON body");
      }
      const alias = qAlias || String(reqBody.alias || "").trim();
      if (!alias) return err(res, 400, "missing_alias", "alias required (?alias= or \"alias\" in body)");
      const stored = state.aliases[alias];
      if (!stored) return err(res, 404, "alias_not_found", "alias " + alias + " not found");

      const spec = { ...stored, targets: stored.targets.map((t) => ({ ...t })) };
      if (reqBody.display_name !== undefined) spec.display_name = String(reqBody.display_name).trim();
      if (reqBody.enabled !== undefined) spec.enabled = !!reqBody.enabled;
      if (reqBody.context_policy !== undefined) spec.context_policy = String(reqBody.context_policy).trim();
      if (reqBody.context_window !== undefined) spec.context_window = Math.max(0, Math.floor(Number(reqBody.context_window) || 0));
      if (reqBody.output_budget !== undefined) spec.output_budget = Math.max(0, Math.floor(Number(reqBody.output_budget) || 0));
      if (reqBody.reasoning_mode !== undefined)
        spec.reasoning_mode = String(reqBody.reasoning_mode).trim().toLowerCase();
      if (reqBody.fixed_effort !== undefined)
        spec.fixed_effort = String(reqBody.fixed_effort).trim().toLowerCase();
      if (Array.isArray(reqBody.targets)) {
        const errs = [];
        const targets = validateTargets(reqBody.targets, errs);
        if (errs.length) return json(res, 400, { error: { code: "invalid_target", message: errs[0].message } });
        spec.targets = targets;
      }
      // BuildRouting invariants on the merged spec.
      if (spec.reasoning_mode !== "auto" && spec.reasoning_mode !== "fixed")
        spec.reasoning_mode = "";
      if (spec.reasoning_mode !== "fixed") spec.fixed_effort = "";
      const vErrs = [];
      validateSpec(spec, vErrs);
      if (vErrs.length)
        return json(res, 400, { error: { code: "invalid_routing", message: vErrs[0].message } });

      // persistRoutingSpecChecked: an ENABLED fixed alias saves only when
      // state is ok AND fixed_effort ∈ intersection; every other state
      // (unsupported/missing_data/empty_intersection) rejects too.
      // Disabled drafts are exempt (lane-E closeout contract).
      if (spec.enabled !== false && effectiveMode(spec) === "fixed") {
        const rep = reasoningReport(spec, flags(req));
        const member = rep.state === "ok" && (rep.levels || []).includes(normalizeLevel(spec.fixed_effort));
        if (!member) {
          return err(res, 400, "invalid_fixed_effort",
            rep.state === "ok"
              ? `alias "${alias}": fixed_effort "${spec.fixed_effort}" is not in the shared reasoning levels ${JSON.stringify(rep.levels || [])}`
              : `alias "${alias}": cannot verify fixed_effort — reasoning state ${rep.state} (${rep.reason || ""})`);
        }
      }
      state.aliases[alias] = spec;
      return json(res, 200, aliasView(alias, spec, flags(req)));
    }

    if (p === MGMT + "/routing/aliases" && method === "DELETE") {
      // The UI sends {"alias":…} in the JSON body; ?alias= also accepted.
      let reqBody = {};
      try { reqBody = JSON.parse((await readBody(req)) || "{}"); } catch { /* ok */ }
      const alias = (u.searchParams.get("alias") || "").trim() ||
        String(reqBody.alias || "").trim();
      if (!alias) return err(res, 400, "missing_alias", "alias required (?alias= or body)");
      if (!Object.prototype.hasOwnProperty.call(state.aliases, alias))
        return err(res, 404, "alias_not_found", "alias " + alias + " not found");
      delete state.aliases[alias];
      return json(res, 200, { status: "deleted", alias });
    }

    // Host-level endpoint: /v8/management/routing/model-definitions/<channel>
    if (p.startsWith(API8 + "/routing/model-definitions/")) {
      if (method !== "GET") return err(res, 405, "method_not_allowed", "GET only");
      const ch = decodeURIComponent(p.slice((API8 + "/routing/model-definitions/").length));
      const models = [];
      for (const [id, f] of Object.entries(FIXTURES)) {
        if (f.provider !== ch) continue;
        // Every fixture channel reports a thinking block. model-d reports
        // levels:[] — the host endpoint only carries declared levels;
        // "missing metadata" is a server-side state (LevelsSource unknown),
        // the UI falls back to the generic effort list for it.
        models.push({
          id,
          thinking: {
            zero_allowed: f.zero === true,
            dynamic_allowed: true,
            levels: f.levels === null ? [] : f.levels.slice(),
          },
        });
      }
      return json(res, 200, { channel: ch, models });
    }

    return err(res, 404, "unknown_route", "unknown mock route: " + method + " " + p);
  }

  function reset() {
    state.aliases = seedAliases();
    state.routingEnabled = true;
    state.previewSeq = 0;
    state.previewLog = [];
    state.flags = { missing: false, unsupported: false, pdelay: false };
  }

  function setFlags(f) {
    state.flags = {
      missing: !!(f && f.missing),
      unsupported: !!(f && f.unsupported),
      pdelay: !!(f && f.pdelay),
    };
  }

  return new Promise((resolve, reject) => {
    const server = http.createServer((req, res) => {
      handle(req, res).catch((e) => {
        try { err(res, 500, "internal", String(e && e.message || e)); } catch {}
      });
    });
    server.once("error", reject);
    server.listen(port, "127.0.0.1", () => {
      resolve({
        server, port,
        url: `http://127.0.0.1:${port}`,
        state, reset, setFlags,
        close: () => new Promise((r) => server.close(r)),
      });
    });
  });
}
