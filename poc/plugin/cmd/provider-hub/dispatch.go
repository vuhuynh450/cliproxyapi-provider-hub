package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"poc/provider-hub/internal/hub"
)

func handleMethod(method string, request []byte) ([]byte, bool) {
	result, err := dispatch(method, request)
	if err != nil {
		var se *hub.StatusError
		if errors.As(err, &se) {
			return errorEnvelope(se.Code, se.Message, se.HTTPStatus, se.Retryable), true
		}
		return errorEnvelope("plugin_error", err.Error(), http.StatusInternalServerError, false), true
	}
	raw, err := okEnvelope(result)
	if err != nil {
		return errorEnvelope("encoding_error", err.Error(), http.StatusInternalServerError, false), true
	}
	return raw, false
}

func dispatch(method string, request []byte) (any, error) {
	ctx := context.Background()
	switch method {

	case methodPluginRegister, methodPluginReconfigure:
		var req lifecycleRequest
		if len(request) > 0 {
			if err := json.Unmarshal(request, &req); err != nil {
				return nil, err
			}
		}
		// Register tolerates invalid config (plugin stays alive so a later
		// reconfigure can recover); reconfigure rejects invalid config so the
		// current config is retained, per poc/CONTRACT.md §4.
		if err := svc.Configure(req.ConfigYAML, method == methodPluginReconfigure); err != nil {
			return nil, err
		}
		return pluginRegistration(), nil

	case methodPluginQuiesce, methodPluginShutdown:
		svc.Stop(2 * time.Second)
		return struct{}{}, nil

	case methodAuthIdentifier:
		return identifierResponse{Identifier: hub.ProviderID}, nil

	case methodAuthParse:
		var req authParseRequest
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

	case methodModelStatic:
		// executor_model_scope=oauth: host skips this call; keep it valid
		// anyway so a manual probe does not explode.
		return map[string]any{"Provider": hub.ProviderID, "Models": svc.StaticModels()}, nil

	case methodModelForAuth:
		var req authModelRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		return svc.ModelsForAuth(req.Metadata, req.Attributes, req.StorageJSON)

	case methodExecutorIdentifier:
		return identifierResponse{Identifier: hub.ProviderID}, nil

	case methodExecutorExecute:
		var req executorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		resp, err := svc.Execute(ctx, toHubRequest(req))
		if err != nil {
			return nil, err
		}
		return executorResponse{Payload: resp.Payload, Headers: resp.Headers}, nil

	case methodExecutorExecuteStream:
		var req executorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		headers, err := svc.ExecuteStream(ctx, toHubRequest(req), req.StreamID)
		if err != nil {
			return nil, err
		}
		return streamStartResponse{Headers: headers}, nil

	case methodExecutorCountTokens:
		return nil, &hub.StatusError{Code: "not_supported", Message: "provider-hub does not implement count_tokens", HTTPStatus: http.StatusNotImplemented}

	case methodExecutorHTTPRequest:
		return nil, &hub.StatusError{Code: "not_supported", Message: "provider-hub does not implement raw HTTP passthrough", HTTPStatus: http.StatusNotImplemented}

	case methodManagementRegister:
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

	case methodManagementHandle:
		var req managementRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, err
		}
		resp := svc.HandleManagement(ctx, req.Method, req.Path, req.Query, req.Body)
		return managementResponse{StatusCode: resp.StatusCode, Headers: resp.Headers, Body: resp.Body}, nil

	default:
		return nil, &hub.StatusError{Code: "unknown_method", Message: "unknown plugin method: " + method, HTTPStatus: http.StatusNotImplemented}
	}
}

func toHubRequest(req executorRequest) hub.ExecRequest {
	return hub.ExecRequest{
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
	}
}
