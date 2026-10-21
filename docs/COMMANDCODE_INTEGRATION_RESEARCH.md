# Command Code Integration — Research cho Go adapter port

> **Nguồn tham khảo:** `/tmp/opencode/ref/opencode-cmd-provider` — OpenCode TypeScript plugin
> tích hợp Command Code (unofficial, community-maintained).
> Mọi citation dạng `src/...:NN` đều tương đối với thư mục nguồn đó.
> Snapshot phân tích: catalog generated từ `command-code@1.84.0`, ngày đọc code 2026-10-21.
>
> **Mục tiêu:** cung cấp đủ facts để port sang Go native adapter theo kiến trúc
> Provider Hub (`providers.Adapter`/`RequestPreparer`/`Balancer`,
> `upstream.Stream`, `auth.Credential` + `TrustAdHoc`, `model.for_auth`).

## TL;DR

- Vendor **Command Code** (`commandcode.ai`), base `https://api.commandcode.ai`. Auth = **API key** (`user_...`), không có OAuth/refresh token.
- Hai transport: **Provider API** mới (`/provider/v1/messages` Anthropic-dialect cho `claude-*`, `/provider/v1/chat/completions` OpenAI-dialect cho phần còn lại) và **legacy gateway** `POST /alpha/generate` (CLI parity, bắt buộc cho Go plan).
- Plan-gate: 403 `upgrade_required` trên Provider API → flip sticky sang legacy; pin `plan=go` chọn legacy ngay không network.
- Streaming: SSE `data:` lines, 3 codec (legacy CC / OpenAI / Anthropic), `pause_turn` continuation tối đa 5 lần.
- Catalog: 92 model hardcode generated từ `models.md` của npm package — authority duy nhất, không fetch runtime.
- Billing/usage: `whoami → subscriptions + credits + usage/summary` qua `/alpha/*`.

---

## A. Upstream service identification

| Mục | Giá trị | Citation |
|---|---|---|
| Vendor | Command Code — `commandcode.ai` | `README.md:15-18` (unofficial, community plugin) |
| API base | `https://api.commandcode.ai`, override `COMMANDCODE_API_BASE` | `src/env.ts:2,5` |
| Studio UI | `https://commandcode.ai` (auth redirect + key management) | `src/plugin/auth.ts:14` |
| Docs vendor | `commandcode.ai/docs/provider`, `.../docs/resources/pricing-limits` | `README.md`, `docs/TECHNICAL.md` |
| Catalog authority | `https://unpkg.com/command-code@1.84.0/dist/bundled/command-code-knowledge/reference/models.md` + `dist/cli.mjs` | `src/catalog/facts.ts:9-11` |
| Hai mặt API | Provider API (`/provider/v1/*`) + legacy gateway (`/alpha/*` — CLI parity + billing) | `src/provider/command-code-model.ts:454-455,730`; `src/rates-usage/usage.ts:68-71` |

Lưu ý: `/alpha/*` là gateway mà CLI chính thức (`command-code` npm package) dùng — plugin spoof version CLI (`x-command-code-version: 1.84.0`) để được phục vụ (`command-code-model.ts:99-113`).

## B. Authentication

### B.1 Loại credential

- **API key thuần**, shape `user_...`. **Không có OAuth thật, không refresh token** — browser flow chỉ là cơ chế lấy key về máy.
- Mọi request (cả billing) dùng `Authorization: Bearer <key>` (`command-code-model.ts:634,697`; `usage.ts`).

### B.2 Browser connect flow (không bắt buộc — chỉ là UX lấy key)

1. Local HTTP server `127.0.0.1`, port `5959` + range 10 (`auth-server.ts:11-12,63`).
2. Mở `https://commandcode.ai/studio/auth/cli?callback=<url>&state=<rand>` (`auth.ts:41-43`).
3. Studio POST `{apiKey, state, userId, userName, keyName}` tới `/callback`; server one-shot, check `state` chống CSRF (`auth.ts:57-58`).
4. Timeout 5 phút (`auth.ts:16-20`, issue #145).

### B.3 Credential ladder — thứ tự resolve (`auth-key.ts:6-8,21-23,110-136`)

1. `options.apiKey` (host-injected).
2. Env `COMMANDCODE_API_KEY`.
3. File: `~/.commandcode/auth.json`, `~/.omp/agent/auth.json`, `~/.pi/agent/auth.json` — 3 record shapes, malformed skipped.

### B.4 Credential mirror (`auth-mirror.ts`)

- Sau browser flow, key được ghi vào `~/.local/share/opencode/auth.json` (key `"command-code"`) + legacy `~/.commandcode/auth.json`.
- Mục đích: cho ecosystem consumer khác đọc lại CLI session — **không phải** OAuth token store.

### B.5 ZDR opt-in

- `CMD_ZDR=1` → header `x-cmd-zdr: 1` **chỉ trên Provider API** (`env.ts:9-17`; `command-code-model.ts:702-713` — strip mọi casing của `x-cmd-zdr` khi không opt-in, chống leak qua `options.headers`).

## C. Transport & protocol

### C.1 Chọn transport (per model instance, per call)

```
shouldUseProviderTransport()  (command-code-model.ts:441-449)
  ├─ pinnedToLegacy (đã flip bởi 403)        → legacy
  ├─ plan pin == "go"                        → legacy
  │    (providerOptions.plan → options.plan → env COMMANDCODE_PLAN; command-code-model.ts:140-149)
  └─ else                                    → Provider API
```

| Transport | Endpoint | Body dialect | Headers |
|---|---|---|---|
| Provider API | `POST /provider/v1/messages` nếu `isClaudeModel` (`claude-*`) | Anthropic Messages — `buildAnthropicBody` (`converters.ts:731+`); `system` = `[{type:"text",text,cache_control:{type:"ephemeral"}}]` (`converters.ts:756`) | `Authorization`, `Content-Type`, `x-cmd-zdr?` (`command-code-model.ts:697-713`) |
| | `POST /provider/v1/chat/completions` mọi model khác | OpenAI Chat — `buildOpenAIBody` (`converters.ts:687`) | như trên |
| Legacy | `POST {base}/alpha/generate` (`command-code-model.ts:730`) | `{config:{workingDir,date,environment,structure:[],isGitRepo:false,...}, memory:null, taste:null, skills:null, params:{model, messages(messagesToCC — converters.ts:243), tools:[{type:"function",name,description,input_schema}], system(string), max_tokens(cap 64000 — :113,572-573), temperature(default 0.3 — issue #173), stream:true, reasoning_effort?}, threadId: uuid}` (`command-code-model.ts:575-617`) | Bearer + `x-command-code-version: 1.84.0`, `x-cli-environment: production`, `x-project-slug: <slug cwd>`, `x-taste-learning: "true"` (`command-code-model.ts:620-642`) |

- `x-co-flag` đã bị bỏ (không tồn tại trong `command-code@1.54.0`, inert); `User-Agent`, `x-session-id`, `traceparent` cố ý không gửi — unobservable (`command-code-model.ts:620-628`).

### C.2 Plan-gate 403 → flip (`command-code-model.ts:181-194,360-362,422-427,1065-1087`)

- Provider API trả 403 `upgrade_required` envelope **hoặc** phrasing "doesn't include API access" (Go plan) → `readGate()` (`redact.ts:39,140`) → flip sang legacy, **pin sticky** cho lifetime model instance.
- 403 trên **legacy** = version-gate (stale client, body có `minVersion`) — deterministic rejection, **không** flip ngược.
- `upgrade_required` là transport flip, **không phải retry** (`command-code-model.ts:1178`).

### C.3 Streaming — SSE `data:` lines (`parseStreamEventLine`, `stream.ts:151`)

| Codec | Events | Citation |
|---|---|---|
| Legacy CC | `text-*`, `reasoning-*`, `tool-call`, `finish`(+`totalUsage`), `error`, terminal `{"type":"abort"}` | `stream.ts:289` (`ccEventToStreamPart`), `:365,380` (`ccEventIsTerminal`) |
| OpenAI | `choices[].delta` + trailing usage-only chunk `choices:[]` — usage **không** terminal (GLM-5.3 gửi usage mỗi chunk) | `stream.ts:591,667,868` |
| Anthropic | `content_block_*`, `message_delta{stop_reason,usage}`, `message_stop` | `stream.ts:600,756,1067` |

Hành vi khác: `heldFinish` / `MissingUsage` / `TruncatedStream`; `unmodelledBlocks`; thinking `signature`/`redactedData` metadata giữ trong stream parts; `mapFinishReason` (`stream.ts:212`).

### C.4 `pause_turn` continuation

- Raw finish reason `pause_turn` (`stream.ts:73,81`) → upstream tự continue:
  - **Legacy:** re-POST **cùng body byte-for-byte**.
  - **Provider API:** append paused assistant turn (`withResumedAssistantTurn`, `resume.ts:77`; anthropic `thinking`+signature/`redacted_thinking`, openai `reasoning_content` — `resume.ts:24,61`; legacy không dùng path này — `resume.ts:8`).
- Giới hạn `MAX_PAUSE_CONTINUATIONS = 5` (`command-code-model.ts:134,1243-1244`) → `PauseTurnLimitError` (`:277-290`).

### C.5 Retry (`retry.ts`)

- Backoff `min(10s, max(1s, 500ms·2^attempt))` rồi `min` với `maxDelayMs` (`retry.ts:56-65`); `Retry-After` parse + cap (`:30,44`); `maxRetries=2` default.
- Phân loại (`classifyHttpFailure:259`, `classifyStreamError:298`, `HttpTransportFailureError:378`):
  - **Retryable:** network, 408/429/5xx, truncation.
  - **Fatal:** 4xx khác; window-limit 429 (`rateLimit.window` ∈ `fiveHour|weekly|daily` hoặc "usage limit for your plan"); version-gate; pause-limit; resume-unsupported.

### C.6 Request conversion (`converters.ts`, `json-schema.ts`)

- `messagesToCC` (`converters.ts:243`): AI SDK prompt → legacy message shape.
- Image input → `data:<mime>;base64,<raw>` URL (`converters.ts:134,374`); gated bởi `modelSupportsImageInput`.
- Tools → `{type:"function",name,description,input_schema}` (legacy) / OpenAI function shape / Anthropic `input_schema`.
- `toJsonSchema` (`json-schema.ts:378-382`): normalize arbitrary/legacy schema (`kind`/`variants`/`wrapped`/`optional`/`nullable`…) → JSON Schema sạch; strip legacy fields; `nullable` → `type:[T,"null"]`/`anyOf`. 382 dòng — port nguyên semantics nếu adapter nhận tool schema tự do.

## D. Model catalog

- **`src/catalog/snapshot.ts`** — GENERATED (`scripts/refresh-snapshot.mjs`), `MODEL_SNAPSHOT` **92 rows** (`snapshot.ts:32+`), mỗi row:
  `{id, name, contextLength, contextSource, efforts, cost:{input,output,cacheRead,cacheWrite}, costSource}`.
  - `models.md` là **membership authority duy nhất** (issue #130); blank cell resolve qua enrichment ladders (context: RSC → CLI → carried-forward; cost: models page → detail → RSC) với `contextSource`/`costSource` provenance (`snapshot.ts:1-13`).
  - **Không fetch runtime.** `GET /provider/v1/models` chỉ xuất hiện trong refresh script.
- **`src/catalog/facts.ts`** — `MODEL_EFFORTS` (`:14`), `MODEL_INPUT_MODALITIES` (`:178`), `FACTS_PACKAGE_VERSION="1.84.0"` (`:11`).
- **`src/catalog/classification.ts`** — capability rules (any-true-wins), vd `modelSupportsImageInput`.
- **`src/catalog/plans.ts`** — plan aliases từ `billing/subscriptions` `planId` (`plans.ts:22`), `normalizePlan`; **`rates-usage/catalog.ts:146-164`** — `PLAN_CATALOG` fallback caps.
- Id families: `claude-*` (Anthropic dialect), `gpt-*`, `gemini*` + namespaced `deepseek/`, `moonshotai/`(Kimi), `z-ai`/`zai-org/`(GLM), `MiniMaxAI/`, `xiaomi/`(MiMo), `Qwen/`, `meituan/`(LongCat), `stepfun/`, `tencent/`, `nvidia/`(Nemotron), `thinkingmachines/`, `poolside/`, `xai/grok-*`…
- **Không có** per-plan model availability trong repo (ngoài Go plan-gate 403 ở C.2).

## E. Port map → Provider Hub (Go)

| TS source | Vai trò | Port → thành phần Go |
|---|---|---|
| `provider/auth-key.ts` | credential ladder | `auth.Credential` resolution: instance key → env `COMMANDCODE_API_KEY` → file paths; ad-hoc key → `TrustAdHoc`, file/config → `TrustConfigured` |
| `plugin/auth.ts` + `auth-server.ts` | browser connect | Hub authflow (nếu cần CLI-style connect); giữ state-check + 5min timeout; **không** bắt buộc — env/file key đủ dùng |
| `plugin/auth-mirror.ts` | ghi key cho ecosystem | optional: file mirror `~/.commandcode/auth.json` nếu Hub muốn share session với CLI consumers |
| `provider/command-code-model.ts` | dual transport, flip, pause loop | adapter internals: `RequestPreparer.PrepareChatRequest` cho body dialect; **sticky flip state + continuation loop đặt trong executor/adapter**, không phải upstream |
| `provider/converters.ts` | body builders | `RequestPreparer`: OpenAI gần-passthrough; Anthropic dialect khi model `claude-*`; legacy CC body cho `/alpha/generate` |
| `provider/stream.ts` | SSE parsers ×3 | `upstream.Stream.Read` codec layer + finish-reason vocab + usage extraction |
| `provider/retry.ts` | failure classification | executor retry policy |
| `provider/resume.ts` | paused-turn append | executor continuation (Provider API path) |
| `provider/redact.ts` | `readGate` + redaction | error classification (plan-gate vs version-gate) + log redaction |
| `provider/json-schema.ts` | schema normalize | tool `input_schema` normalization trong preparer |
| `catalog/{snapshot,facts,classification}.ts` | generated catalog | `Adapter.DiscoverModels`: embed JSON (regen bằng script), map → `[]providers.Model`; model metadata (efforts/modalities/cost) cho `model.for_auth` listing |
| `catalog/plans.ts` + `rates-usage/{usage,plan-summary,catalog}.ts` | billing/usage chain | `Balancer.Balance` → `NormalizedBalance` (`fiveHour→Session`, `weekly→Weekly`, `credits→Credits/Purchased`); `BalanceInvalidator` cho force-refresh |
| `rates-usage/usage-rpc.ts` | OpenCode host RPC seam | **bỏ** — Hub resolve credential nội bộ, không cần relay |
| `plugin/{index,models,v2,version}.ts`, TUI files | OpenCode plugin shell | **bỏ** |
| `scripts/refresh-snapshot.mjs` | regen catalog | giữ như dev-tooling ngoài runtime |

**Điểm cần thiết kế riêng ở Hub:**

1. **Dual-transport descriptor** — `providers.Adapter` hiện giả định 1 upstream; Command Code cần 2 endpoint families + flip. Đề xuất: adapter giữ `transportMode` per instance (atomic), `PrepareChatRequest` build body theo mode, executor nhận `upgrade_required` → set mode + requeue (không tính retry).
2. **`pause_turn` loop** — Hub executor cần continuation hook: nhận finish reason `pause_turn` → gọi lại cùng request (legacy) hoặc request đã append (Provider API), tối đa 5.
3. **Legacy headers spoof** — `x-command-code-version` phải đi kèm catalog version embed; đặt constant cạnh generated catalog.

## F. ToS / permission assessment

- Repo **không chứa ToS vendor**. `README.md:15-18` chỉ ghi "unofficial, community-maintained… Command Code's terms apply". `LICENSE` là MIT **của plugin**, không phải điều khoản dịch vụ.
- Hành vi đáng chú ý khi đánh giá:
  - Spoof `x-command-code-version` + `x-cli-environment` là **cố ý** để bắt chước CLI chính thức (`command-code-model.ts:99-113,620-642`).
  - `auth-mirror` ghi credential ra file cho consumer khác đọc — credential sharing by design.
  - Không thấy điều khoản nào trong repo cấm proxy/resale/multi-client — nhưng cũng không có xác nhận cho phép.
- **Kết luận: chưa xác minh — cần user xác nhận** ToS `commandcode.ai` trước khi ship (đặc biệt: dùng API ngoài CLI chính thức, chia sẻ key giữa nhiều client, dùng cho proxy/resale).

## G. Chưa verify

- ToS vendor (phần F).
- `upgrade_required` envelope chính xác trên live — chỉ thấy qua `readGate` docs + issue refs.
- Response schema đầy đủ của `/alpha/generate` ngoài các SSE event đã liệt kê.
- Shape của `GET /provider/v1/models` (chỉ trong refresh script).
- Per-plan model availability ngoài Go plan-gate.
- `minVersion` hiện tại của version-gate (0.18.10 là last probed tại snapshot).
- Hiệu lực server-side của `x-cmd-zdr`.
- Semantics các field `config.*` (workingDir/environment/gitStatus) — plugin gửi giá trị stub.

## Appendix — File inventory (đã đọc)

| File | Vai trò |
|---|---|
| `src/env.ts` | env flags (`COMMANDCODE_API_BASE`, `CMD_ZDR`) |
| `src/provider/command-code-model.ts` | transport lõi, dual descriptor, flip, pause loop |
| `src/provider/stream.ts` | 3 SSE codec, finish vocab, usage extraction |
| `src/provider/converters.ts` | request builders ×3, image→data-URL, system/cache_control |
| `src/provider/json-schema.ts` | tool schema normalization đầy đủ |
| `src/provider/retry.ts` / `resume.ts` / `redact.ts` | retry classify / paused-turn append / gate reading + redaction |
| `src/provider/auth-key.ts`, `project-slug.ts`, `pricing.ts`, `modalities.ts`, `reasoning.ts`, `aisdk-types.ts`, `index.ts` | credential ladder, slug, cost/capability helpers, types |
| `src/plugin/{auth,auth-server,auth-mirror,index,models,version,v2}.ts` | browser flow + OpenCode shell |
| `src/catalog/{snapshot,facts,plans,classification}.ts` | generated catalog + capability facts + plan aliases |
| `src/rates-usage/{usage,plan-summary,catalog,usage-rpc,tui-*}.ts` | billing chain + host RPC seam |
| `docs/TECHNICAL.md`, `docs/adr/{0010,0011,0012,0016}.md` | architecture + ADRs (v2 credential seam, plan-gate, pause_turn…) |
