package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/providers"
)

// QuotaMetric mirrors pluginapi.QuotaMetric on the wire (JSON tags are the
// wire schema — do not rename).
type QuotaMetric struct {
	Key      string  `json:"key"`
	Label    string  `json:"label"`
	Value    float64 `json:"value"`
	Unit     string  `json:"unit,omitempty"`
	Format   string  `json:"format,omitempty"`
	Currency string  `json:"currency,omitempty"`
}

// QuotaRequest is the decoded quota.fetch request (wire fields the plugin
// needs; AuthIndex/Host are unused — the credential doc carries the
// binding).
type QuotaRequest struct {
	AuthID      string
	StorageJSON []byte
	Metadata    map[string]any
	Attributes  map[string]string
}

// FetchQuota resolves the credential's instance and key (the same binding
// rules as executor requests), then asks the instance adapter for a
// balance document and normalizes it into summary metrics. Adapters
// without a Balancer return 501; upstream failures return 502 so the
// management UI can show a retryable fetch error.
func (s *Service) FetchQuota(ctx context.Context, req QuotaRequest) ([]QuotaMetric, error) {
	instanceID := executor.ResolveInstanceID(req.Attributes, req.Metadata, req.StorageJSON)
	if instanceID == "" {
		return nil, statusErr(http.StatusBadRequest, "invalid_credential", "provider-hub: quota fetch: credential has no instance binding")
	}
	// Quota is read even for disabled instances (the credential still has
	// a balance worth showing); resolve against the full effective config.
	inst := s.current().Config.Instances[instanceID]
	if inst == nil {
		return nil, statusErr(http.StatusNotFound, "unknown_instance", "provider-hub: quota fetch: unknown instance %q", instanceID)
	}
	key := executor.ResolveUpstreamKey(req.Attributes, req.Metadata, req.StorageJSON)
	if key == "" {
		return nil, statusErr(http.StatusBadRequest, "invalid_credential", "provider-hub: quota fetch: credential carries no upstream_key")
	}
	adapterID, _ := config.NormalizeAdapter(inst.Adapter)
	balancer, ok := providers.Lookup(adapterID).(providers.Balancer)
	if !ok || balancer == nil {
		return nil, statusErr(http.StatusNotImplemented, "quota_not_supported",
			"provider-hub: quota fetch: adapter %q reports no balance endpoint", adapterID)
	}
	up := s.exec.Upstream
	if up == nil {
		return nil, statusErr(http.StatusServiceUnavailable, "upstream_unavailable", "provider-hub: quota fetch: no upstream transport")
	}
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(callCtx, 10*time.Second)
	defer cancel()
	raw, err := balancer.Balance(callCtx, up, inst, key)
	if err != nil {
		return nil, statusErr(http.StatusBadGateway, "upstream_error", "provider-hub: quota fetch: %v", err)
	}
	return quotaMetrics(raw), nil
}

// quotaMetrics flattens a balance document into normalized summary
// metrics: every numeric leaf becomes one metric keyed by its underscore
// path. "*_usd" values are marked as USD currency.
func quotaMetrics(raw json.RawMessage) []QuotaMetric {
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	var out []QuotaMetric
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch t := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				name := k
				if prefix != "" {
					name = prefix + "_" + k
				}
				walk(name, t[k])
			}
		case float64:
			m := QuotaMetric{Key: prefix, Label: metricLabel(prefix), Value: t}
			if strings.HasSuffix(prefix, "_usd") {
				m.Format = "currency"
				m.Currency = "USD"
			}
			out = append(out, m)
		}
	}
	walk("", doc)
	return out
}

func metricLabel(key string) string {
	return strings.ReplaceAll(key, "_", " ")
}

func statusErr(status int, code, format string, args ...any) *executor.StatusError {
	return &executor.StatusError{Code: code, Message: fmt.Sprintf(format, args...), HTTPStatus: status}
}
