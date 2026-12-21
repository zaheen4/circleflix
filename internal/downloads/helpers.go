package downloads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// InsufficientSpaceError mirrors worker.InsufficientSpaceError. Reserve
// is the always-kept-free margin inside Free (0 when unknown).
type InsufficientSpaceError struct {
	Needed  int64
	Free    int64
	Reserve int64
}

func (e *InsufficientSpaceError) Error() string {
	if e.Reserve > 0 {
		return fmt.Sprintf("insufficient space: needs %d bytes, free %d bytes (%d bytes kept free)", e.Needed, e.Free, e.Reserve)
	}
	return fmt.Sprintf("insufficient space: needs %d bytes, free %d bytes", e.Needed, e.Free)
}

// JobNotFound mirrors worker.JobNotFound.
type JobNotFound struct{ msg string }

func (e *JobNotFound) Error() string { return e.msg }

// InvalidJobState mirrors worker.InvalidJobState.
type InvalidJobState struct{ msg string }

func (e *InvalidJobState) Error() string { return e.msg }

// Limits mirrors worker.DownloadLimits, persisted to download-limits.json.
type Limits struct {
	MaxOverallDownloadLimitKBPS int64 `json:"max_overall_download_limit_kbps"`
	MaxConcurrentDownloads      int64 `json:"max_concurrent_downloads"`
	ConnectionsPerFile          int64 `json:"connections_per_file"`
	QueuePaused                 bool  `json:"queue_paused"`
}

// Validate mirrors DownloadLimits.validate (exact messages).
func (l Limits) Validate() error {
	if l.MaxOverallDownloadLimitKBPS < 0 {
		return fmt.Errorf("max_overall_download_limit_kbps must be >= 0")
	}
	if l.MaxConcurrentDownloads < 1 || l.MaxConcurrentDownloads > 4 {
		return fmt.Errorf("max_concurrent_downloads must be between 1 and 4")
	}
	if l.ConnectionsPerFile < 1 || l.ConnectionsPerFile > 16 {
		return fmt.Errorf("connections_per_file must be between 1 and 16")
	}
	return nil
}

func limitsFromMap(data map[string]any, defaults Limits) Limits {
	getInt := func(key string, fallback int64) int64 {
		v, ok := data[key]
		if !ok {
			return fallback
		}
		switch t := v.(type) {
		case float64:
			return int64(t)
		case json.Number:
			n, err := t.Int64()
			if err != nil {
				return fallback
			}
			return n
		default:
			return fallback
		}
	}
	candidate := defaults
	candidate.MaxOverallDownloadLimitKBPS = getInt("max_overall_download_limit_kbps", defaults.MaxOverallDownloadLimitKBPS)
	candidate.MaxConcurrentDownloads = getInt("max_concurrent_downloads", defaults.MaxConcurrentDownloads)
	candidate.ConnectionsPerFile = getInt("connections_per_file", defaults.ConnectionsPerFile)
	if raw, ok := data["queue_paused"].(bool); ok {
		candidate.QueuePaused = raw
	}
	if err := candidate.Validate(); err != nil {
		return defaults
	}
	return candidate
}

// EstimateSize mirrors worker.estimate_size.
func EstimateSize(sizes []*int64) *int64 {
	if len(sizes) == 0 {
		return nil
	}
	var total int64
	for _, s := range sizes {
		if s == nil {
			return nil
		}
		total += *s
	}
	return &total
}

// KnownSizeTotal mirrors worker.known_size_total.
func KnownSizeTotal(sizes []*int64) int64 {
	var total int64
	for _, s := range sizes {
		if s != nil {
			total += *s
		}
	}
	return total
}

var illegalChars = `/\:*?"<>|`

// SanitizeComponent mirrors worker.sanitize_component.
func SanitizeComponent(name string) string {
	var b strings.Builder
	for _, ch := range name {
		if strings.ContainsRune(illegalChars, ch) || ch < 32 {
			b.WriteRune('_')
		} else {
			b.WriteRune(ch)
		}
	}
	cleaned := strings.TrimRight(strings.TrimSpace(b.String()), ". ")
	if cleaned == "" {
		return "Untitled"
	}
	return cleaned
}

func episodeFilename(episodeID int64, filename, name, fileURL *string) string {
	if filename != nil && *filename != "" {
		return *filename
	}
	if name != nil && *name != "" {
		return *name
	}
	if fileURL != nil && *fileURL != "" {
		if u, err := url.Parse(*fileURL); err == nil {
			base := strings.TrimRight(u.Path, "/")
			if idx := strings.LastIndex(base, "/"); idx >= 0 {
				base = base[idx+1:]
			}
			if unq, err := url.PathUnescape(base); err == nil {
				base = unq
			}
			if base != "" {
				return base
			}
		}
	}
	return fmt.Sprintf("download-%d", episodeID)
}

// DestPathFor mirrors worker.dest_path_for.
func DestPathFor(libraryPath, titleName string, titleYear *int64, kind string, episodeID int64, filename, name, fileURL *string, seasonNumber *int64) string {
	titleDir := SanitizeComponent(titleName)
	if titleYear != nil {
		titleDir = fmt.Sprintf("%s (%d)", titleDir, *titleYear)
	}
	leaf := SanitizeComponent(episodeFilename(episodeID, filename, name, fileURL))
	if kind == "tv" {
		season := int64(1)
		if seasonNumber != nil && *seasonNumber != 0 {
			season = *seasonNumber
		}
		return filepath.Join(libraryPath, "TV", titleDir, fmt.Sprintf("Season %02d", season), leaf)
	}
	return filepath.Join(libraryPath, "Movies", titleDir, leaf)
}

var (
	nonRetryableCodes = regexp.MustCompile(`\b(401|403|404|410)\b`)
	retryableCodes    = regexp.MustCompile(`\b(429|500|502|503|504)\b`)
)

var nonRetryablePhrases = []string{
	"file not found", "resource not found", "no such file", "permission denied",
	"forbidden", "unauthorized", "no space", "insufficient space",
	"not enough space", "disk full", "enospc", "not installed",
	"unsupported protocol", "invalid url", "malformed", "cancelled", "canceled",
}

var retryablePhrases = []string{
	"timeout", "timed out", "connection reset", "connection refused",
	"connection closed", "connection aborted", "connection error",
	"connection lost", "network", "temporar", "bad gateway",
	"service unavailable", "server error", "too many requests",
	"rate limit", "broken pipe", "name resolution", "could not resolve",
	"failed to resolve", "reset by peer", "econnreset", "econnrefused",
	"etimedout", "try again",
}

// ClassifyRetryable mirrors worker._classify_retryable (text + aria2 code).
func ClassifyRetryable(text string, errorCode *int64) bool {
	lowered := strings.ToLower(text)
	if nonRetryableCodes.FindString(lowered) != "" {
		return false
	}
	for _, p := range nonRetryablePhrases {
		if strings.Contains(lowered, p) {
			return false
		}
	}
	for _, p := range retryablePhrases {
		if strings.Contains(lowered, p) {
			return true
		}
	}
	if retryableCodes.FindString(lowered) != "" {
		return true
	}
	return errorCode != nil && *errorCode == 2
}

// IsRetryableError mirrors worker.is_retryable_error for a persisted
// job error string (+ optional aria2 code).
func IsRetryableError(jobError string, errorCode *int64) bool {
	return ClassifyRetryable(jobError, errorCode)
}

// statusCoder is implemented by errors carrying an HTTP status code.
type statusCoder interface{ StatusCode() int }

// classifyFailure mirrors worker._classify_failure: non-retryable text
// first; then the exception layer — unavailable binary is permanent,
// an HTTP status code decides (429/5xx retryable, other 4xx not),
// timeout/connection/DNS transport errors are retryable, Aria2Error
// (dead engine) is retryable; the cause chain is walked to depth 5.
func classifyFailure(message string, errorCode *int64, err error) bool {
	lowered := strings.ToLower(message)
	if nonRetryableCodes.FindString(lowered) != "" {
		return false
	}
	for _, p := range nonRetryablePhrases {
		if strings.Contains(lowered, p) {
			return false
		}
	}
	if err != nil {
		if verdict, decided := classifyException(err); decided {
			return verdict
		}
	}
	return ClassifyRetryable(message, errorCode)
}

func classifyException(err error) (bool, bool) {
	for depth := 0; err != nil && depth < 5; depth++ {
		var unavail *Aria2Unavailable
		if errors.As(err, &unavail) {
			return false, true
		}
		if sc, ok := err.(statusCoder); ok {
			code := sc.StatusCode()
			if code == 429 || code >= 500 {
				return true, true
			}
			if code >= 400 && code < 500 {
				return false, true
			}
		}
		if errors.Is(err, context.Canceled) {
			return false, true
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return true, true
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return true, true
		}
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) {
			return true, true
		}
		var opErr *net.OpError
		if errors.As(err, &opErr) {
			return true, true
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return true, true
		}
		var ariaErr *Aria2Error
		if errors.As(err, &ariaErr) {
			return true, true
		}
		if strings.Contains(strings.ToLower(fmt.Sprintf("%T", err)), "timeout") {
			return true, true
		}
		err = errors.Unwrap(err)
	}
	return false, false
}

func startFailureMessage(err error, prefix string) string {
	detail := strings.TrimSpace(err.Error())
	if detail == "" {
		detail = fmt.Sprintf("%T", err)
	}
	if prefix == "" {
		prefix = "failed to start download"
	}
	return fmt.Sprintf("%s: %s", prefix, detail)
}

// BatteryLowPercent mirrors worker.BATTERY_LOW_PERCENT.
const BatteryLowPercent = 30

// BatteryIsLow mirrors worker.battery_is_low.
func BatteryIsLow(capacity *int, discharging bool) bool {
	return capacity != nil && discharging && *capacity < BatteryLowPercent
}

func parseIntLoose(s string) (int, error) {
	return strconv.Atoi(strings.TrimSpace(s))
}

func fileExistsForBattery(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
