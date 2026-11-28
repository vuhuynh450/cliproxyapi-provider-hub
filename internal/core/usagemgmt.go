package core

// Usage analytics management delegates. The collector lives behind
// usageBind so this layer compiles before the router/config lane wires the
// Service.usage field; a nil collector stays defensive (status disabled,
// queries 503) rather than panicking.

import (
	"io"
	"net/http"
	"sort"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// ErrUsageUnavailable is the structured error returned when no usage
// collector is bound to the service.
var ErrUsageUnavailable = management.Err(http.StatusServiceUnavailable, "usage_unavailable", "usage analytics is not available")

// usageReader is the collector surface consumed by management: the query
// API plus CSV export. *usage.Collector implements it.
type usageReader interface {
	usage.Querier
	usage.Exporter
}

// usageBind returns the live usage collector as the management read API.
// The runtime assertion keeps this compiling while the backend lane fills
// in *usage.Collector's Querier/Exporter methods; once they land the
// assertion succeeds automatically (a nil or method-less collector stays
// defensive: status disabled, queries 503).
func (s *Service) usageBind() usageReader {
	c := s.usage
	if c == nil {
		return nil
	}
	r, _ := any(c).(usageReader)
	return r
}

// usageAliases returns the configured virtual-model aliases (bare
// names) for the read layer's legacy-id normalization. Disabled aliases
// stay in the set: historical rows recorded while they were enabled
// must still fold onto their canonical group.
func (s *Service) usageAliases() []string {
	vms := s.current().Config.Routing.VirtualModels
	if len(vms) == 0 {
		return nil
	}
	out := make([]string, 0, len(vms))
	for alias := range vms {
		out = append(out, alias)
	}
	sort.Strings(out)
	return out
}

// usageFilter attaches the configured alias set so storage queries fold
// legacy "<inst>/smart/<alias>" ids onto "smart/<alias>".
func (s *Service) usageFilter(f usage.Filter) usage.Filter {
	f.VirtualAliases = s.usageAliases()
	return f
}

// UsageStatus implements the GET /usage/status payload. A nil collector
// reports a disabled, not-healthy status with zero counters.
func (s *Service) UsageStatus() usage.Status {
	q := s.usageBind()
	if q == nil {
		return usage.Status{Enabled: false, Healthy: false}
	}
	return q.Status()
}

// UsageSummary implements GET /usage/summary.
func (s *Service) UsageSummary(f usage.Filter) (usage.Summary, error) {
	q := s.usageBind()
	if q == nil {
		return usage.Summary{}, ErrUsageUnavailable
	}
	return q.Summary(s.usageFilter(f))
}

// UsageTimeseries implements GET /usage/timeseries.
func (s *Service) UsageTimeseries(f usage.Filter, g usage.Granularity) (usage.Timeseries, error) {
	q := s.usageBind()
	if q == nil {
		return usage.Timeseries{}, ErrUsageUnavailable
	}
	return q.Timeseries(s.usageFilter(f), g)
}

// UsageVirtualModels implements GET /usage/virtual-models.
func (s *Service) UsageVirtualModels(f usage.Filter) ([]usage.VirtualRow, error) {
	q := s.usageBind()
	if q == nil {
		return nil, ErrUsageUnavailable
	}
	return q.VirtualModels(s.usageFilter(f))
}

// UsageModels implements GET /usage/models.
func (s *Service) UsageModels(f usage.Filter, includeVirtuals bool) ([]usage.ModelRow, error) {
	q := s.usageBind()
	if q == nil {
		return nil, ErrUsageUnavailable
	}
	return q.Models(s.usageFilter(f), includeVirtuals)
}

// UsageRequests implements GET /usage/requests.
func (s *Service) UsageRequests(f usage.Filter, limit int, cursor string) (usage.Page, error) {
	q := s.usageBind()
	if q == nil {
		return usage.Page{}, ErrUsageUnavailable
	}
	return q.Requests(s.usageFilter(f), limit, cursor)
}

// UsageExport implements GET /usage/export by delegating to the collector's
// Exporter (ExportCSV). w is a bounded in-memory buffer owned by the
// management handler; on error the body is discarded.
func (s *Service) UsageExport(kind string, f usage.Filter, w io.Writer) (int64, error) {
	q := s.usageBind()
	if q == nil {
		return 0, ErrUsageUnavailable
	}
	return q.ExportCSV(kind, s.usageFilter(f), w)
}
