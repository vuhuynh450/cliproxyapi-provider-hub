package cliproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
)

// PluginVersion is reported in plugin.register metadata; overridden by
// cmd/provider-hub before first use (ldflags -X).
var PluginVersion = "0.1.0-dev"

// Service is the subset of *core.Service the dispatcher needs (kept as an
// interface so dispatch is unit-testable with fakes... in practice it is
// the concrete service; kept a var for the plugin singleton).
var svc *core.Service

// SetService installs the service singleton the dispatcher delegates to.
func SetService(s *core.Service) { svc = s }

// HandleMethod runs one host->plugin RPC and returns the raw response
// envelope plus whether the call failed (the cgo layer maps that to rc=1).
func HandleMethod(method string, request []byte) ([]byte, bool) {
	result, err := dispatch(method, request)
	if err != nil {
		var se *executor.StatusError
		if errors.As(err, &se) {
			return ErrorEnvelope(se.Code, se.Message, se.HTTPStatus, se.Retryable), true
		}
		return ErrorEnvelope("plugin_error", err.Error(), http.StatusInternalServerError, false), true
	}
	raw, err := OKEnvelope(result)
	if err != nil {
		return ErrorEnvelope("encoding_error", err.Error(), http.StatusInternalServerError, false), true
	}
	return raw, false
}

func dispatch(method string, request []byte) (any, error) {
	ctx := context.Background()
	switch method {

	case MethodPluginRegister, MethodPluginReconfigure:
		var req LifecycleRequest
		if len(request) > 0 {
			if err := json.Unmarshal(request, &req); err != nil {
				return nil, err
			}
		}
		// Register tolerates invalid config (plugin stays alive so a later
		// reconfigure can recover); reconfigure rejects invalid config so
		// the current config is retained, per poc/CONTRACT.md §4.
		if err := svc.Configure(req.ConfigYAML, method == MethodPluginReconfigure); err != nil {
			return nil, err
		}
		return pluginRegistration(), nil

	case MethodPluginQuiesce, MethodPluginShutdown:
		svc.Stop(2 * time.Second)
		return struct{}{}, nil

	case MethodAuthIdentifier:
		return identifierResponse{Identifier: core.ProviderID}, nil

	case MethodAuthParse:
		var req AuthParseRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		auth, handled, err := svc.ParseAuth(req.Provider, req.FileName, req.RawJSON)
		if err != nil {
			return nil, err
		}
		resp := authParseResponse{Handled: handled}
		if handled && auth != nil {
			resp.Auth = authData{
				Provider:    auth.Provider,
				FileName:    auth.FileName,
				Label:       auth.Label,
				Disabled:    auth.Disabled,
				StorageJSON: auth.StorageJSON,
				Metadata:    auth.Metadata,
				Attributes:  auth.Attributes,
			}
		}
		return resp, nil

	case MethodModelStatic:
		// executor_model_scope=oauth: host skips this call; keep it valid
		// anyway so a manual probe does not explode.
		return map[string]any{"Provider": core.ProviderID, "Models": svc.StaticModels()}, nil

	case MethodModelForAuth:
		var req authModelRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		// P02.1 F3: req.AuthID is the host credential identity (auth file
		// rel-path) — required for canonical routing-record ownership.
		return svc.ModelsForAuth(req.Metadata, req.Attributes, req.AuthID, req.StorageJSON), nil

	case MethodExecutorIdentifier:
		return identifierResponse{Identifier: core.ProviderID}, nil

	case MethodExecutorExecute:
		var req executorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		resp, err := svc.Execute(ctx, toExecRequest(req))
		if err != nil {
			return nil, err
		}
		return executorResponse{Payload: resp.Payload, Headers: resp.Headers}, nil

	case MethodExecutorExecuteStream:
		var req executorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		headers, err := svc.ExecuteStream(ctx, toExecRequest(req), req.StreamID)
		if err != nil {
			return nil, err
		}
		return streamStartResponse{Headers: headers}, nil

	case MethodExecutorCountTokens:
		var req executorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		payload := req.Payload
		if len(payload) == 0 {
			payload = req.OriginalRequest
		}
		return executorResponse{Payload: svc.CountTokens(payload)}, nil

	case MethodExecutorHTTPRequest:
		return nil, &executor.StatusError{Code: "not_supported", Message: "provider-hub does not implement raw HTTP passthrough", HTTPStatus: http.StatusNotImplemented}

	case MethodResponseInterceptAfter:
		var req responseInterceptRequest
		if len(request) > 0 {
			if err := json.Unmarshal(request, &req); err != nil {
				return nil, err
			}
		}
		// The core rewrite is nil-safe: malformed bodies and panics resolve
		// to an empty Body, which the host treats as "keep the response".
		return responseInterceptResponse{Body: svc.InterceptResponse(req.Kind, req.SourceFormat, req.Body)}, nil

	case MethodManagementRegister:
		reg := svc.ManagementRegistration()
		out := managementRegistration{
			Routes:    make([]wireManagementRoute, 0, len(reg.Routes)),
			Resources: make([]wireResourceRoute, 0, len(reg.Resources)),
		}
		for _, r := range reg.Routes {
			out.Routes = append(out.Routes, wireManagementRoute{Method: r.Method, Path: r.Path, Menu: r.Menu, Description: r.Description})
		}
		for _, r := range reg.Resources {
			out.Resources = append(out.Resources, wireResourceRoute{Path: r.Path, Menu: r.Menu, Description: r.Description})
		}
		return out, nil

	case MethodManagementHandle:
		var req managementRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		resp := svc.HandleManagement(ctx, req.Method, req.Path, req.Query, req.Body)
		return managementResponse{StatusCode: resp.StatusCode, Headers: resp.Headers, Body: resp.Body}, nil

	case MethodQuotaIdentifier:
		return identifierResponse{Identifier: core.ProviderID}, nil

	case MethodQuotaDescribe:
		return quotaDescribeResponse{
			SupportedProviders: []string{core.ProviderID},
			DisplayName:        "provider-hub quota",
			SupportsReset:      false,
		}, nil

	case MethodQuotaFetch:
		var req quotaFetchRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		summary, err := svc.FetchQuota(ctx, core.QuotaRequest{
			AuthID:      req.AuthID,
			StorageJSON: req.StorageJSON,
			Metadata:    req.Metadata,
			Attributes:  req.Attributes,
		})
		if err != nil {
			return nil, err
		}
		return quotaFetchResponse{Summary: summary}, nil

	case MethodQuotaReset:
		return nil, &executor.StatusError{Code: "not_supported", Message: "provider-hub does not support quota reset", HTTPStatus: http.StatusNotImplemented}

	default:
		return nil, &executor.StatusError{Code: "unknown_method", Message: "unknown plugin method: " + method, HTTPStatus: http.StatusNotImplemented}
	}
}

func toExecRequest(req executorRequest) executor.ExecRequest {
	return executor.ExecRequest{
		AuthID:          req.AuthID,
		AuthProvider:    req.AuthProvider,
		Model:           req.Model,
		Stream:          req.Stream,
		OriginalRequest: req.OriginalRequest,
		Payload:         req.Payload,
		Metadata:        req.Metadata,
		StorageJSON:     req.StorageJSON,
		AuthMetadata:    req.AuthMetadata,
		AuthAttributes:  req.AuthAttributes,
		HostCallbackID:  req.HostCallbackID,
		Format:          req.Format,
		SourceFormat:    req.SourceFormat,
	}
}

func pluginRegistration() Registration {
	return Registration{
		SchemaVersion: SchemaVersion,
		Metadata: WireMetadata{
			Name:             "provider-hub",
			Version:          PluginVersion,
			Author:           "cliproxyapi-provider-hub",
			GitHubRepository: "https://github.com/vuhuynh450/cliproxyapi-provider-hub",
			// ConfigFields is what CPAMC renders as the plugin config form
			// (pluginapi.Metadata.ConfigFields). Types follow the wire schema:
			// string/number/integer/boolean/enum/array/object.
			ConfigFields: []WireConfigField{
				{Name: "enabled", Type: "boolean", Default: true, Description: "Master switch: when false the plugin registers no providers."},
				{Name: "priority", Type: "integer", Default: 10, Description: "Executor priority relative to other providers."},
				{Name: "instances", Type: "object", Description: `Map of instance-id -> {adapter, "base-url", keys[], models[], "refresh-interval", "allow-private-upstream"}. Each key mints one auth record (provider-hub-<instance>-*.json) managed by the native conductor.`},
				{Name: "analytics", Type: "object", Description: `Usage analytics settings: {enabled (default true), "retention-days" (1-3650, default 90), "queue-size" (1024-65536, default 8192), "db-path" (optional; default <auth-dir>/provider-hub.usage.db)}. Records token counts per smart-routing attempt; local SQLite only.`},
			},
		},
		Capabilities: WireCapabilities{
			ModelProvider:         true,
			AuthProvider:          true,
			Executor:              true,
			ExecutorModelScope:    "oauth",
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
			ManagementAPI:         true,
			// response_interceptor: host calls response.intercept_after on
			// successful non-streaming responses (execution, count_tokens,
			// model-directory). The kind="model_list" branch enriches the
			// canonical smart/<alias> entries with the advertised context
			// metadata so clients sized by /v1/models see the real window.
			ResponseInterceptor: true,
			// quota_provider: host management /quota/fetch calls quota.fetch
			// per credential; adapters implementing Balancer answer it.
			QuotaProvider: true,
		},
	}
}
