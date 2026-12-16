package streaming

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/zaheen4/circleflix/internal/downloads"
)

// Error is an HTTP-shaped streaming failure (status + detail text).
type Error struct {
	Status int
	Detail string
}

func (e *Error) Error() string { return e.Detail }

func httpError(status int, detail string) *Error { return &Error{Status: status, Detail: detail} }

// ToolOptions carries tool-discovery seams.
type ToolOptions struct {
	EnvLookup func(string) (string, bool)
	ExeDir    string
	LookPath  func(string) (string, error)
	Exists    func(string) bool
	Frozen    bool
}

func (o ToolOptions) withDefaults() ToolOptions {
	if o.EnvLookup == nil {
		o.EnvLookup = os.LookupEnv
	}
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	if o.Exists == nil {
		o.Exists = func(p string) bool {
			info, err := os.Stat(p)
			return err == nil && !info.IsDir()
		}
	}
	if o.ExeDir == "" && o.Frozen {
		if exe, err := os.Executable(); err == nil {
			o.ExeDir = filepath.Dir(exe)
		}
	}
	return o
}

var toolEnvVars = map[string]string{"ffmpeg": "CIRCLEFLIX_FFMPEG", "ffprobe": "CIRCLEFLIX_FFPROBE"}

// FindTool mirrors _find_tool: env override -> bundled beside exe -> PATH.
func FindTool(name string, opts ToolOptions) *string {
	o := opts.withDefaults()
	if envVar, ok := toolEnvVars[name]; ok {
		if override, present := o.EnvLookup(envVar); present {
			override = strings.TrimSpace(override)
			if override != "" {
				if hit, err := o.LookPath(override); err == nil && hit != "" {
					return &hit
				}
				if o.Exists(override) {
					return &override
				}
			}
		}
	}
	if o.Frozen && o.ExeDir != "" {
		exeName := name
		if runtime.GOOS == "windows" {
			exeName = name + ".exe"
		}
		for _, candidate := range []string{
			filepath.Join(o.ExeDir, "ffmpeg", exeName),
			filepath.Join(o.ExeDir, exeName),
		} {
			if o.Exists(candidate) {
				return &candidate
			}
		}
	}
	if hit, err := o.LookPath(name); err == nil && hit != "" {
		return &hit
	}
	return nil
}

// CapFromEnv mirrors _stream_cache_max_bytes_from_env (invalid/<=0 = none).
func CapFromEnv(envLookup func(string) (string, bool)) *int64 {
	if envLookup == nil {
		envLookup = os.LookupEnv
	}
	raw, ok := envLookup("CIRCLEFLIX_STREAM_CACHE_MAX_BYTES")
	if !ok {
		return nil
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || v <= 0 {
		return nil
	}
	return &v
}

// AgeFromEnv mirrors _stream_cache_max_age_seconds_from_env.
func AgeFromEnv(envLookup func(string) (string, bool)) int64 {
	if envLookup == nil {
		envLookup = os.LookupEnv
	}
	raw, ok := envLookup("CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS")
	if !ok {
		return DefaultMaxAgeSeconds
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || v <= 0 {
		return DefaultMaxAgeSeconds
	}
	return v
}

const (
	// DefaultCapCeiling mirrors DEFAULT_STREAM_CACHE_MAX_BYTES.
	DefaultCapCeiling = 10 * 1024 * 1024 * 1024
	// MinCapFloor mirrors MIN_STREAM_CACHE_MAX_BYTES.
	MinCapFloor = 2 * 1024 * 1024 * 1024
	// DefaultMaxAgeSeconds mirrors DEFAULT_STREAM_CACHE_MAX_AGE_SECONDS.
	DefaultMaxAgeSeconds = 7 * 24 * 60 * 60
)

// MachineDefaultCap mirrors _machine_default_stream_cache_max_bytes:
// 5% of free space clamped to [min(2GiB, free/2), 10GiB]; probe failure
// falls back to the ceiling.
func MachineDefaultCap(cacheDir string) int64 {
	free, err := downloads.FreeBytesForPath(downloads.ExistingAncestorPath(cacheDir))
	if err != nil {
		return DefaultCapCeiling
	}
	candidate := free / 20
	floor := free / 2
	if floor > MinCapFloor {
		floor = MinCapFloor
	}
	capped := candidate
	if capped > DefaultCapCeiling {
		capped = DefaultCapCeiling
	}
	if capped < floor {
		return floor
	}
	return capped
}
