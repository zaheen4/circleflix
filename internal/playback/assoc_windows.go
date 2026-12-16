//go:build windows

package playback

import (
	"context"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"
)

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

func registryStringValue(root registry.Key, path, name string) string {
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer func() { _ = key.Close() }()
	value, _, err := key.GetStringValue(name)
	if err != nil {
		return ""
	}
	return value
}

// defaultWindowsAssociation mirrors _default_windows_association:
// HKCU UserChoice ProgId for .mkv then .mp4, then the HKCR open command.
func defaultWindowsAssociation() (*string, *string) {
	progid := ""
	for _, ext := range []string{".mkv", ".mp4"} {
		v := registryStringValue(registry.CURRENT_USER,
			`Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\`+ext+`\UserChoice`, "ProgId")
		if v != "" {
			progid = v
			break
		}
	}
	if progid == "" {
		return nil, nil
	}
	command := registryStringValue(registry.CLASSES_ROOT, progid+`\shell\open\command`, "")
	var exe *string
	if command != "" {
		exe = parseOpenCommand(command, os.LookupEnv)
	}
	hint := progid + " "
	if exe != nil {
		hint += *exe
	}
	classification := classifyHint(strings.TrimSpace(hint))
	if classification == nil {
		s := "other"
		classification = &s
	}
	return classification, exe
}

func parseOpenCommand(command string, envLookup func(string) (string, bool)) *string {
	raw := strings.TrimSpace(command)
	if raw == "" {
		return nil
	}
	var exe string
	if strings.HasPrefix(raw, "\"") {
		end := strings.Index(raw[1:], "\"")
		if end > 0 {
			exe = raw[1 : 1+end]
		} else {
			exe = raw[1:]
		}
	} else if idx := strings.Index(strings.ToLower(raw), ".exe"); idx >= 0 {
		exe = raw[:idx+4]
	} else {
		fields := strings.Fields(raw)
		if len(fields) > 0 {
			exe = fields[0]
		}
	}
	exe = strings.Trim(strings.TrimSpace(exe), "\"")
	if envLookup == nil {
		envLookup = os.LookupEnv
	}
	var b strings.Builder
	for i := 0; i < len(exe); {
		if exe[i] == '%' {
			if end := strings.IndexByte(exe[i+1:], '%'); end >= 0 {
				name := exe[i+1 : i+1+end]
				if val, ok := envLookup(name); ok {
					b.WriteString(val)
				} else {
					b.WriteString(exe[i : i+1+end+1])
				}
				i = i + 1 + end + 1
				continue
			}
		}
		b.WriteByte(exe[i])
		i++
	}
	result := b.String()
	if result == "" {
		return nil
	}
	return &result
}
