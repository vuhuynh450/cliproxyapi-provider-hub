package usage

import (
	"io"
	"time"
)

// Filter selects the time range and dimensions applied uniformly to every
// query. From/To are UTC instants; Timezone is an IANA name used for
// bucketing and display grouping only.
type Filter struct {
	From         time.Time
	To           time.Time
	Timezone     string
	VirtualModel string
	TargetModel  string
	Provider     string
	Status       string
	// VirtualAliases lists the configured virtual-model aliases (bare
	// names such as "coding-auto", including disabled ones). The caller
	// layer — which owns the config — injects it so reads can fold the
	// legacy "<inst>/smart/<alias>" id onto canonical "smart/<alias>"
	// grouping and match both recorded shapes from one filter value.
	// Empty means nothing merges: ids pass through verbatim.
	VirtualAliases []string
}

// Granularity selects the time-series bucket size.
type Granularity string

const (
	GranularityAuto Granularity = "auto"
	GranularityHour Granularity = "hour"
	GranularityDay  Granularity = "day"
)

// Totals is the aggregate view over the filtered attempts. Token fields
// sum only reported counters (NULL excluded), so they are lower bounds —
// Coverage tells how complete the underlying data is.
type Totals struct {
	InputTokens       int64 `json:"input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	CachedTokens      int64 `json:"cached_tokens"`
	CacheWriteTokens  int64 `json:"cache_write_tokens"`
	ReasoningTokens   int64 `json:"reasoning_tokens"`
	TotalTokens       int64 `json:"total_tokens"`
	ReportedTotal     int64 `json:"reported_total_tokens"`
	Requests          int64 `json:"requests"`
	Attempts          int64 `json:"attempts"`
	Success           int64 `json:"success"`
	Failed            int64 `json:"failed"`
	FallbackRequests  int64 `json:"fallback_requests"`
	PrimarySelections int64 `json:"primary_selections"`
	SkippedTargets    int64 `json:"skipped_targets"`
	MissingUsage      int64 `json:"missing_usage_attempts"`
	AvgDurationMS     int64 `json:"avg_duration_ms"`
}

// Coverage reports how many attempts carried a reported counter.
type Coverage struct {
	AttemptsWithUsage int64   `json:"attempts_with_usage"`
	AttemptsTotal     int64   `json:"attempts_total"`
	Ratio             float64 `json:"ratio"`
}

// Summary is the GET /usage/summary payload.
type Summary struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Timezone string   `json:"timezone"`
	Totals   Totals   `json:"totals"`
	Coverage Coverage `json:"coverage"`
}

// Bucket is one time-series cell per (bucket, target model).
type Bucket struct {
	Bucket        string `json:"bucket"`
	TargetModelID string `json:"target_model_id"`
	InputTokens   int64  `json:"input_tokens"`
	OutputTokens  int64  `json:"output_tokens"`
	TotalTokens   int64  `json:"total_tokens"`
}

// Timeseries is the GET /usage/timeseries payload. Granularity is the
// resolved bucket size (auto may pick hour or day).
type Timeseries struct {
	From        string      `json:"from"`
	To          string      `json:"to"`
	Timezone    string      `json:"timezone"`
	Granularity Granularity `json:"granularity"`
	Buckets     []Bucket    `json:"buckets"`
}

// TargetRow aggregates attempts per actual model inside a virtual model.
type TargetRow struct {
	TargetModelID   string  `json:"target_model_id"`
	TargetProvider  string  `json:"target_provider"`
	Reasoning       string  `json:"reasoning"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	CachedTokens    int64   `json:"cached_tokens"`
	ReasoningTokens int64   `json:"reasoning_tokens"`
	TotalTokens     int64   `json:"total_tokens"`
	Attempts        int64   `json:"attempts"`
	Share           float64 `json:"share"`
	MissingUsage    int64   `json:"missing_usage"`
}

// VirtualRow is one virtual model with its target breakdown.
type VirtualRow struct {
	VirtualModelID   string      `json:"virtual_model_id"`
	VirtualModelName string      `json:"virtual_model_name"`
	InputTokens      int64       `json:"input_tokens"`
	OutputTokens     int64       `json:"output_tokens"`
	CachedTokens     int64       `json:"cached_tokens"`
	ReasoningTokens  int64       `json:"reasoning_tokens"`
	TotalTokens      int64       `json:"total_tokens"`
	Requests         int64       `json:"requests"`
	Attempts         int64       `json:"attempts"`
	MissingUsage     int64       `json:"missing_usage"`
	Targets          []TargetRow `json:"targets"`
}

// ModelVirtual is the per-virtual usage share of one actual model.
type ModelVirtual struct {
	VirtualModelID   string `json:"virtual_model_id"`
	VirtualModelName string `json:"virtual_model_name"`
	TotalTokens      int64  `json:"total_tokens"`
	Attempts         int64  `json:"attempts"`
}

// ModelRow aggregates attempts per actual target model (+ provider).
type ModelRow struct {
	TargetModelID   string         `json:"target_model_id"`
	TargetProvider  string         `json:"target_provider"`
	InputTokens     int64          `json:"input_tokens"`
	OutputTokens    int64          `json:"output_tokens"`
	CachedTokens    int64          `json:"cached_tokens"`
	ReasoningTokens int64          `json:"reasoning_tokens"`
	TotalTokens     int64          `json:"total_tokens"`
	Attempts        int64          `json:"attempts"`
	MissingUsage    int64          `json:"missing_usage"`
	Virtuals        []ModelVirtual `json:"virtuals,omitempty"`
}

// AttemptRow is the stored attempt serialized for the API.
type AttemptRow struct {
	AttemptID        string `json:"attempt_id"`
	Index            int    `json:"index"`
	TargetModelID    string `json:"target_model_id"`
	TargetProvider   string `json:"target_provider"`
	Reasoning        string `json:"reasoning"`
	StartedAt        string `json:"started_at"`
	DurationMS       int64  `json:"duration_ms"`
	Status           string `json:"status"`
	ErrorCategory    string `json:"error_category,omitempty"`
	ErrorStatus      int    `json:"error_status,omitempty"`
	MayHaveConsumed  bool   `json:"may_have_consumed"`
	InputTokens      *int64 `json:"input_tokens"`
	OutputTokens     *int64 `json:"output_tokens"`
	CachedTokens     *int64 `json:"cached_tokens"`
	CacheWriteTokens *int64 `json:"cache_write_tokens"`
	ReasoningTokens  *int64 `json:"reasoning_tokens"`
	TotalTokens      *int64 `json:"total_tokens"`
	ReportedTotal    *int64 `json:"reported_total_tokens"`
	UsageSource      string `json:"usage_source"`
	Completeness     string `json:"usage_completeness"`
}

// RequestRow is a logical request plus its attempts.
type RequestRow struct {
	RequestID        string       `json:"request_id"`
	VirtualModelID   string       `json:"virtual_model_id"`
	VirtualModelName string       `json:"virtual_model_name"`
	StartedAt        string       `json:"started_at"`
	DurationMS       int64        `json:"duration_ms"`
	Status           string       `json:"status"`
	Stream           bool         `json:"stream"`
	AttemptCount     int          `json:"attempt_count"`
	SkippedTargets   int          `json:"skipped_targets"`
	SelectedTarget   string       `json:"selected_target,omitempty"`
	FallbackReason   string       `json:"fallback_reason,omitempty"`
	Attempts         []AttemptRow `json:"attempts"`
}

// Page is a cursor-paginated slice of request history.
type Page struct {
	Rows       []RequestRow `json:"rows"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

// Status reports collector health for GET /usage/status.
type Status struct {
	Enabled          bool   `json:"enabled"`
	Healthy          bool   `json:"healthy"`
	CollectingSince  string `json:"collecting_since,omitempty"`
	OldestRetainedAt string `json:"oldest_retained_at,omitempty"`
	RetentionDays    int    `json:"retention_days"`
	DroppedRecords   int64  `json:"dropped_records"`
	WriteErrors      int64  `json:"write_errors"`
	QueueDepth       int    `json:"queue_depth"`
	DBSizeBytes      int64  `json:"db_size_bytes"`
	LastWriteAt      string `json:"last_write_at,omitempty"`
	Error            string `json:"error,omitempty"`
}

// Export kinds for CSV output.
const (
	ExportRequests = "requests"
	ExportVirtual  = "virtual-models"
	ExportModels   = "models"
)

// ExportCSV writes the selected rows as UTF-8 CSV to w and returns the
// row count. Implementations must guard against formula injection and
// must never include credentials, payloads or secrets.
type Exporter interface {
	ExportCSV(kind string, f Filter, w io.Writer) (int64, error)
}

// Querier is the read API consumed by the management layer.
type Querier interface {
	Status() Status
	Summary(f Filter) (Summary, error)
	Timeseries(f Filter, g Granularity) (Timeseries, error)
	VirtualModels(f Filter) ([]VirtualRow, error)
	Models(f Filter, includeVirtuals bool) ([]ModelRow, error)
	Requests(f Filter, limit int, cursor string) (Page, error)
}

// Collector is both the ingest sink (Observer) and the read API
// (Querier/Exporter); see collector.go for the async writer and
// lifecycle contract.
