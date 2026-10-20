#!/usr/bin/env bash
# curl-examples.sh — các call thường dùng chống lại một host đang chạy.
# Chạy: bash examples/curl-examples.sh
# Env: HOST (default http://127.0.0.1:8317), CLIENT_KEY, MGMT_KEY.
set -uo pipefail

HOST="${HOST:-http://127.0.0.1:8317}"
CLIENT_KEY="${CLIENT_KEY:-change-me-client-key}"
MGMT_KEY="${MGMT_KEY:-change-me-management-key}"
MGMT="$HOST/v0/management/plugins/provider-hub"

echo "== /v1/models (client key) =="
curl -sS "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" | jq '.data[].id' 2>/dev/null || true

echo; echo "== plugin /status (management key) =="
curl -sS "$MGMT/status" -H "Authorization: Bearer $MGMT_KEY" | jq '.' 2>/dev/null || true

echo; echo "== list instances =="
curl -sS "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" | jq '.instances[] | {id, adapter, base_url, disabled, models}' 2>/dev/null || true

echo; echo "== add instance (openai-compat) — chỉnh base-url/keys trước =="
curl -sS -X POST "$MGMT/instances" \
  -H "Authorization: Bearer $MGMT_KEY" -H "Content-Type: application/json" \
  -d '{
    "id": "my-provider",
    "adapter": "openai-compat",
    "base-url": "https://api.provider.example",
    "keys": ["sk-example"],
    "refresh-interval": "10m"
  }' | jq '.' 2>/dev/null || true

echo; echo "== instance models =="
curl -sS "$MGMT/instances/models?id=my-provider" \
  -H "Authorization: Bearer $MGMT_KEY" | jq '.' 2>/dev/null || true

echo; echo "== force discovery refresh =="
curl -sS -X POST "$MGMT/instances/refresh?id=my-provider" \
  -H "Authorization: Bearer $MGMT_KEY" -H "Content-Type: application/json" -d '{}' | jq '.' 2>/dev/null || true

echo; echo "== non-streaming chat (model = <instance>/<upstream>) =="
curl -sS -X POST "$HOST/v1/chat/completions" \
  -H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
  -d '{"model":"my-provider/model-a","messages":[{"role":"user","content":"hi"}]}' | jq '.' 2>/dev/null || true

echo; echo "== streaming chat (SSE; include_usage tự inject) =="
curl -sS -N -X POST "$HOST/v1/chat/completions" \
  -H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
  -d '{"model":"my-provider/model-a","stream":true,"messages":[{"role":"user","content":"hi"}]}' | head -20

echo; echo "== disable instance (retract models + credentials) =="
curl -sS -X POST "$MGMT/instances/disable?id=my-provider" \
  -H "Authorization: Bearer $MGMT_KEY" -H "Content-Type: application/json" -d '{}' | jq '.' 2>/dev/null || true

echo; echo "== enable instance =="
curl -sS -X POST "$MGMT/instances/enable?id=my-provider" \
  -H "Authorization: Bearer $MGMT_KEY" -H "Content-Type: application/json" -d '{}' | jq '.' 2>/dev/null || true

echo; echo "== delete UI-managed instance (config-owned -> 409) =="
curl -sS -X DELETE "$MGMT/instances?id=my-provider" \
  -H "Authorization: Bearer $MGMT_KEY" | jq '.' 2>/dev/null || true

echo; echo "== Provider Manager UI (public HTML shell) =="
echo "    $HOST/v0/resource/plugins/provider-hub/ui"

echo; echo "== quota fetch (ollamacloud adapter) =="
echo "    POST $HOST/v0/management/quota/fetch {\"auth_index\":\"<idx>\"}"
echo "    (idx từ GET $HOST/v0/management/auth-files, provider=provider-hub)"
