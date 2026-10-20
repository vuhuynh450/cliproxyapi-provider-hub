package main

import (
	"encoding/json"
	"fmt"

	"poc/provider-hub/internal/hub"
)

// hostBridge implements hub.Host with CLIProxyAPI host callbacks.
// POC note: upstream HTTP goes through net/http directly (see executor.go);
// this bridge is used for host.stream.emit/close, host.log and host.auth.*.
type hostBridge struct{}

type hostStreamEmitRequest struct {
	StreamID string `json:"stream_id"`
	Payload  []byte `json:"payload,omitempty"`
	Error    string `json:"error,omitempty"`
}

type hostStreamCloseRequest struct {
	StreamID string `json:"stream_id"`
	Error    string `json:"error,omitempty"`
}

type hostLogRequest struct {
	Level   string `json:"level,omitempty"`
	Message string `json:"message,omitempty"`
}

// host.auth.list response entry subset (HostAuthFileEntry, auth_callbacks.go).
type hostAuthFileEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Provider  string `json:"provider"`
	Label     string `json:"label"`
	Disabled  bool   `json:"disabled"`
	AuthIndex string `json:"auth_index"`
}

type hostAuthListResponse struct {
	Files []hostAuthFileEntry `json:"files"`
}

// host.auth.save request/response (HostAuthSaveRequest, pluginapi/types.go).
type hostAuthSaveRequest struct {
	Name string          `json:"name"`
	JSON json.RawMessage `json:"json"`
}

type hostAuthSaveResponse struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func callHost(method string, payload any) (json.RawMessage, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	out, rc := rawHostCall(method, raw)
	if len(out) == 0 {
		if rc != 0 {
			return nil, fmt.Errorf("host callback %s failed (rc=%d)", method, rc)
		}
		return nil, nil
	}
	var env envelope
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, fmt.Errorf("decode host callback %s: %w", method, err)
	}
	if !env.OK {
		if env.Error != nil {
			return nil, fmt.Errorf("host callback %s: %s", method, env.Error.Message)
		}
		return nil, fmt.Errorf("host callback %s failed", method)
	}
	if rc != 0 {
		return nil, fmt.Errorf("host callback %s failed (rc=%d)", method, rc)
	}
	return env.Result, nil
}

func (hostBridge) EmitStream(streamID string, payload []byte) error {
	_, err := callHost(methodHostStreamEmit, hostStreamEmitRequest{StreamID: streamID, Payload: payload})
	return err
}

func (hostBridge) CloseOutput(streamID, message string) {
	_, _ = callHost(methodHostStreamClose, hostStreamCloseRequest{StreamID: streamID, Error: message})
}

func (hostBridge) Log(level, message string) {
	_, _ = callHost(methodHostLog, hostLogRequest{Level: level, Message: message})
}

func (hostBridge) AuthList() ([]hub.AuthFileEntry, error) {
	raw, err := callHost(methodHostAuthList, struct{}{})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var resp hostAuthListResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode host.auth.list: %w", err)
	}
	out := make([]hub.AuthFileEntry, 0, len(resp.Files))
	for _, f := range resp.Files {
		out = append(out, hub.AuthFileEntry{Name: f.Name, Path: f.Path})
	}
	return out, nil
}

func (hostBridge) AuthSave(name string, doc json.RawMessage) (string, error) {
	raw, err := callHost(methodHostAuthSave, hostAuthSaveRequest{Name: name, JSON: doc})
	if err != nil {
		return "", err
	}
	var resp hostAuthSaveResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("decode host.auth.save: %w", err)
	}
	return resp.Path, nil
}
