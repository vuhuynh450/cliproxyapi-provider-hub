package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// DB file name inside the resolved auth-dir (non-".json" so the host
// watcher ignores it).
const dbFileName = "provider-hub.usage.db"

const schemaVersion = 1

// Meta keys persisted in usage_meta.
const (
	metaCollectingSince = "collecting_since"
	metaLastRetentionAt = "last_retention_at"
	metaLastWriteAt     = "last_write_at"
)

// ErrNotReady reports that the collector's database cannot serve an
// operation that needs it (e.g. a CSV export during an open outage).
// Idle reads return zero values instead of this error.
var ErrNotReady = errors.New("usage store is not ready")

// ErrExportTooLarge rejects a CSV export above the row cap. The message
// keeps the wire token "export_too_large" so the management layer can
// map it even without errors.Is.
var ErrExportTooLarge = errors.New("export_too_large: export exceeds 50000 rows")

// Store is one SQLite database handle. Writes are serialized by the
// collector worker (single connection); reads may run concurrently.
type Store struct {
	db   *sql.DB
	path string
}

// OpenStore creates the parent directory (0700), opens the database and
// applies the schema. Pragmas are applied to the single pooled
// connection: WAL, busy_timeout=3000, synchronous=NORMAL.
func OpenStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("usage: empty database path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("usage: create database directory: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("usage: open database: %w", err)
	}
	// One connection keeps every PRAGMA and transaction deterministic
	// and serializes writes with reads; the workload is small.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	ctx := context.Background()
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=3000",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA foreign_keys=OFF",
	} {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("usage: %s: %w", pragma, err)
		}
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("usage: ping database: %w", err)
	}
	s := &Store{db: db, path: path}
	if err := s.Migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, fmt.Errorf("usage: secure database file: %w", err)
	}
	s.chmodSidecars()
	return s, nil
}

// Migrate applies pending schema migrations idempotently, tracked by
// PRAGMA user_version.
func (s *Store) Migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("usage: read schema version: %w", err)
	}
	if version >= schemaVersion {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("usage: begin migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if version < 1 {
		for _, stmt := range schemaV1 {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("usage: migrate schema: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("usage: commit migration: %w", err)
	}
	// PRAGMA user_version stays outside the migration transaction so a
	// failed version bump still retries idempotent DDL on next open.
	if _, err := s.db.ExecContext(ctx, "PRAGMA user_version = "+itoa(schemaVersion)); err != nil {
		return fmt.Errorf("usage: set schema version: %w", err)
	}
	return nil
}

var schemaV1 = []string{
	`CREATE TABLE IF NOT EXISTS usage_requests (
		request_id TEXT PRIMARY KEY,
		virtual_model_id TEXT NOT NULL,
		virtual_model_name TEXT NOT NULL,
		started_at INTEGER NOT NULL,
		completed_at INTEGER,
		duration_ms INTEGER,
		status TEXT NOT NULL,
		stream INTEGER NOT NULL DEFAULT 0,
		attempt_count INTEGER NOT NULL DEFAULT 0,
		skipped_targets INTEGER NOT NULL DEFAULT 0,
		selected_target TEXT,
		fallback_reason TEXT
	)`,
	`CREATE INDEX IF NOT EXISTS idx_requests_started ON usage_requests(started_at DESC, request_id DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_requests_virtual ON usage_requests(virtual_model_id, started_at)`,

	`CREATE TABLE IF NOT EXISTS usage_attempts (
		attempt_id TEXT PRIMARY KEY,
		request_id TEXT NOT NULL,
		attempt_index INTEGER NOT NULL,
		virtual_model_id TEXT NOT NULL,
		virtual_model_name TEXT NOT NULL,
		target_model_id TEXT NOT NULL,
		target_provider TEXT NOT NULL,
		reasoning TEXT NOT NULL DEFAULT '',
		started_at INTEGER NOT NULL,
		completed_at INTEGER NOT NULL,
		duration_ms INTEGER NOT NULL,
		input_tokens INTEGER,
		output_tokens INTEGER,
		cached_input_tokens INTEGER,
		cache_write_tokens INTEGER,
		reasoning_tokens INTEGER,
		reported_total_tokens INTEGER,
		total_tokens INTEGER,
		status TEXT NOT NULL,
		error_category TEXT NOT NULL DEFAULT '',
		error_status INTEGER NOT NULL DEFAULT 0,
		may_have_consumed INTEGER NOT NULL DEFAULT 0,
		usage_source TEXT NOT NULL,
		usage_completeness TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_attempts_started ON usage_attempts(started_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_attempts_request ON usage_attempts(request_id)`,
	`CREATE INDEX IF NOT EXISTS idx_attempts_virtual ON usage_attempts(virtual_model_id, started_at)`,
	`CREATE INDEX IF NOT EXISTS idx_attempts_target ON usage_attempts(target_model_id, started_at)`,

	`CREATE TABLE IF NOT EXISTS usage_meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	)`,
}

// Close flushes WAL (best effort), secures sidecar files and closes the
// database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.chmodSidecars()
	return s.db.Close()
}

// chmodSidecars tightens -wal/-shm permissions when they exist.
func (s *Store) chmodSidecars() {
	if s == nil || s.path == "" {
		return
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Chmod(s.path+suffix, 0o600)
	}
}

// Path returns the database file path.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Ping verifies the connection is usable.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return ErrNotReady
	}
	return s.db.PingContext(ctx)
}

// MarkInterrupted turns crash-left rows into a terminal state. Called
// once after opening the store.
func (s *Store) MarkInterrupted(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE usage_requests SET status = ? WHERE status = ?`,
		RequestInterrupted, RequestInProgress)
	if err != nil {
		return 0, fmt.Errorf("usage: mark interrupted requests: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// InsertRequestStart records a request snapshot idempotently; an existing
// row (duplicate start) is left untouched.
func (s *Store) InsertRequestStart(ctx context.Context, r Request) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := applyRequestStart(ctx, tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertRequestFinish completes a request, inserting the row if the
// start event was lost. A non-empty finish status wins; empty fields keep
// the started snapshot.
func (s *Store) UpsertRequestFinish(ctx context.Context, r Request) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := applyRequestFinish(ctx, tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

// InsertAttempt stores one attempt, ignoring duplicates by attempt_id so
// duplicate terminal events are harmless.
func (s *Store) InsertAttempt(ctx context.Context, a Attempt) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := applyAttempt(ctx, tx, a); err != nil {
		return err
	}
	return tx.Commit()
}

// applyBatch writes a whole worker batch in one transaction.
func (s *Store) applyBatch(ctx context.Context, items []queueItem) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, it := range items {
		switch it.kind {
		case queueRequestStart:
			if err := applyRequestStart(ctx, tx, it.request); err != nil {
				return err
			}
		case queueRequestFinish:
			if err := applyRequestFinish(ctx, tx, it.request); err != nil {
				return err
			}
		case queueAttempt:
			if err := applyAttempt(ctx, tx, it.attempt); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, upsertMetaSQL, metaLastWriteAt, isoMillis(time.Now())); err != nil {
		return fmt.Errorf("usage: record last write: %w", err)
	}
	return tx.Commit()
}

func applyRequestStart(ctx context.Context, tx *sql.Tx, r Request) error {
	started := r.StartedAt
	if started.IsZero() {
		started = time.Now()
	}
	status := r.Status
	if status == "" {
		status = RequestInProgress
	}
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO usage_requests
		(request_id, virtual_model_id, virtual_model_name, started_at, status, stream,
		 attempt_count, skipped_targets, selected_target, fallback_reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.RequestID, r.VirtualModelID, r.VirtualModelName, started.UnixMilli(), status,
		boolInt(r.Stream), r.AttemptCount, r.SkippedTargets,
		nullableString(r.SelectedTarget), nullableString(r.FallbackReason))
	if err != nil {
		return fmt.Errorf("usage: insert request start: %w", err)
	}
	return nil
}

func applyRequestFinish(ctx context.Context, tx *sql.Tx, r Request) error {
	started := r.StartedAt
	if started.IsZero() {
		started = time.Now()
	}
	status := r.Status
	if status == "" {
		status = RequestInterrupted
	}
	var completed any
	var duration any
	if !r.CompletedAt.IsZero() {
		completed = r.CompletedAt.UnixMilli()
		duration = r.DurationMS()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO usage_requests
		(request_id, virtual_model_id, virtual_model_name, started_at, completed_at, duration_ms,
		 status, stream, attempt_count, skipped_targets, selected_target, fallback_reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(request_id) DO UPDATE SET
			completed_at = excluded.completed_at,
			duration_ms = excluded.duration_ms,
			status = COALESCE(NULLIF(excluded.status, ''), usage_requests.status),
			stream = excluded.stream,
			attempt_count = excluded.attempt_count,
			skipped_targets = excluded.skipped_targets,
			selected_target = COALESCE(NULLIF(excluded.selected_target, ''), usage_requests.selected_target),
			fallback_reason = COALESCE(NULLIF(excluded.fallback_reason, ''), usage_requests.fallback_reason),
			virtual_model_name = COALESCE(NULLIF(excluded.virtual_model_name, ''), usage_requests.virtual_model_name)`,
		r.RequestID, r.VirtualModelID, r.VirtualModelName, started.UnixMilli(), completed, duration,
		status, boolInt(r.Stream), r.AttemptCount, r.SkippedTargets,
		nullableString(r.SelectedTarget), nullableString(r.FallbackReason))
	if err != nil {
		return fmt.Errorf("usage: upsert request finish: %w", err)
	}
	return nil
}

func applyAttempt(ctx context.Context, tx *sql.Tx, a Attempt) error {
	started := a.StartedAt
	if started.IsZero() {
		started = time.Now()
	}
	completed := a.CompletedAt
	if completed.IsZero() {
		completed = started
	}
	status := a.Status
	if status == "" {
		status = StatusFailed
	}
	source := a.Counters.Source
	if source == "" {
		source = SourceNone
	}
	completeness := a.Counters.Completeness
	if completeness == "" {
		completeness = CompletenessMissing
	}
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO usage_attempts
		(attempt_id, request_id, attempt_index, virtual_model_id, virtual_model_name,
		 target_model_id, target_provider, reasoning, started_at, completed_at, duration_ms,
		 input_tokens, output_tokens, cached_input_tokens, cache_write_tokens,
		 reasoning_tokens, reported_total_tokens, total_tokens, status,
		 error_category, error_status, may_have_consumed, usage_source, usage_completeness)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.AttemptID, a.RequestID, a.Index, a.VirtualModelID, a.VirtualModelName,
		a.TargetModelID, a.TargetProvider, a.Reasoning,
		started.UnixMilli(), completed.UnixMilli(), a.DurationMS(),
		a.Counters.Input, a.Counters.Output, a.Counters.Cached, a.Counters.CacheWrite,
		a.Counters.Reasoning, a.Counters.ReportedTot, a.Counters.Total,
		status, a.ErrorCategory, a.ErrorStatus, boolInt(a.MayHaveConsumed),
		source, string(completeness))
	if err != nil {
		return fmt.Errorf("usage: insert attempt: %w", err)
	}
	return nil
}

// DeleteOlderThan deletes attempts and requests older than cutoff. It
// does not touch meta; Prune wraps it for the retention job.
func (s *Store) DeleteOlderThan(ctx context.Context, cutoff time.Time) (attempts, requests int64, err error) {
	ms := cutoff.UnixMilli()
	res, err := s.db.ExecContext(ctx, `DELETE FROM usage_attempts WHERE started_at < ?`, ms)
	if err != nil {
		return 0, 0, fmt.Errorf("usage: delete old attempts: %w", err)
	}
	attempts, _ = res.RowsAffected()
	res, err = s.db.ExecContext(ctx, `DELETE FROM usage_requests WHERE started_at < ?`, ms)
	if err != nil {
		return attempts, 0, fmt.Errorf("usage: delete old requests: %w", err)
	}
	requests, _ = res.RowsAffected()
	return attempts, requests, nil
}

// Prune applies the retention window (clamped 1..3650 days) and records
// the run time in usage_meta.
func (s *Store) Prune(ctx context.Context, retentionDays int) (attempts, requests int64, err error) {
	days := clampRetention(retentionDays)
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	attempts, requests, err = s.DeleteOlderThan(ctx, cutoff)
	if err != nil {
		return 0, 0, err
	}
	if err := s.SetMeta(ctx, metaLastRetentionAt, isoMillis(time.Now())); err != nil {
		return attempts, requests, err
	}
	return attempts, requests, nil
}

// SizeBytes sums the main database file and its WAL/SHM sidecars.
func (s *Store) SizeBytes() (int64, error) {
	if s == nil || s.path == "" {
		return 0, nil
	}
	var total int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(s.path + suffix)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return total, err
		}
		total += info.Size()
	}
	return total, nil
}

// sizeBytesFor reports the on-disk size of a database path without
// opening it — missing or unreadable files contribute zero.
func sizeBytesFor(path string) int64 {
	var total int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if info, err := os.Stat(path + suffix); err == nil {
			total += info.Size()
		}
	}
	return total
}

// Meta reads a usage_meta value; a missing key yields "".
func (s *Store) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM usage_meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("usage: read meta %q: %w", key, err)
	}
	return v, nil
}

// SetMeta upserts a usage_meta value.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	if _, err := s.db.ExecContext(ctx, upsertMetaSQL, key, value); err != nil {
		return fmt.Errorf("usage: write meta %q: %w", key, err)
	}
	return nil
}

const upsertMetaSQL = `INSERT INTO usage_meta(key, value) VALUES (?, ?)
	ON CONFLICT(key) DO UPDATE SET value = excluded.value`

// OldestRetainedAt reports the earliest stored attempt (falling back to
// requests when no attempt exists).
func (s *Store) OldestRetainedAt(ctx context.Context) (time.Time, bool, error) {
	var ms sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MIN(started_at) FROM (
		SELECT MIN(started_at) AS started_at FROM usage_attempts
		UNION ALL
		SELECT MIN(started_at) AS started_at FROM usage_requests
	)`).Scan(&ms)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("usage: read oldest retained row: %w", err)
	}
	if !ms.Valid {
		return time.Time{}, false, nil
	}
	return time.UnixMilli(ms.Int64).UTC(), true, nil
}

func clampRetention(days int) int {
	if days <= 0 {
		return DefaultRetentionDays
	}
	if days < 1 {
		return 1
	}
	if days > 3650 {
		return 3650
	}
	return days
}

func clampQueueSize(n int) int {
	if n <= 0 {
		return DefaultQueueSize
	}
	if n < 1024 {
		return 1024
	}
	if n > 65536 {
		return 65536
	}
	return n
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// isoMillis formats a unix-millisecond instant as UTC RFC3339 with
// fixed millisecond precision (stable for tests and the API).
func isoMillis(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func formatMillis(ms int64) string {
	return isoMillis(time.UnixMilli(ms))
}
