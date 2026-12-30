package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/updateinstall"
)

func dirWritableProbe(path string) (exists, isDir, writable bool) {
	st, err := os.Stat(path)
	if err != nil {
		return false, false, false
	}
	if !st.IsDir() {
		return true, false, false
	}
	tmp, err := os.CreateTemp(path, ".circleflix-doctor-probe-*")
	if err != nil {
		return true, true, false
	}
	name := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(name)
	return true, true, true
}

func ancestorOf(path string) string {
	dir := path
	for {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

func toolFound(name, configured string) map[string]any {
	if configured != "" {
		if st, err := os.Stat(configured); err == nil && !st.IsDir() {
			return map[string]any{"found": true, "path": configured, "source": "configured"}
		}
		return map[string]any{"found": false, "source": "configured", "hint": "configured path does not exist"}
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), name+exeSuffix())
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return map[string]any{"found": true, "path": candidate, "source": "bundled"}
		}
	}
	if hit, err := exec.LookPath(name); err == nil {
		return map[string]any{"found": true, "path": hit, "source": "path"}
	}
	return map[string]any{"found": false, "source": "missing", "hint": "install it or set its path in config.json"}
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts cliOptions
	fs := newVerbFlagSet("doctor", stderr, &opts)
	format, ferr := parseVerbFlags(fs, &opts, args, stderr, stdout)
	if ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	cfg, cfgErr := config.Load(config.Options{})
	report := map[string]any{"version": appVersion()}
	port := resolveCLIPort(opts.port)
	report["port"] = port
	if cfgErr != nil {
		report["config_error"] = cfgErr.Error()
	} else {
		libExists, libIsDir, libWritable := dirWritableProbe(cfg.LibraryPath)
		if !libExists {
			_, _, libWritable = dirWritableProbe(ancestorOf(cfg.LibraryPath))
		}
		report["config_dir"] = cfg.ConfigDir
		report["state_dir"] = cfg.StateDir
		report["db_path"] = cfg.DBPath
		report["log_file"] = filepath.Join(cfg.StateDir, "logs", "circleflix.log")
		report["library_path"] = cfg.LibraryPath
		report["library"] = map[string]any{"exists": libExists, "is_dir": libIsDir, "writable": libWritable}
		report["tools"] = map[string]any{
			"aria2c":  toolFound("aria2c", cfg.Aria2cPath),
			"ffmpeg":  toolFound("ffmpeg", cfg.FFmpegPath),
			"ffprobe": toolFound("ffprobe", cfg.FFprobePath),
		}
		if last, latest := readUpdateState(cfg); last != "" || latest != "" {
			report["last_update_check"] = last
			report["last_update_latest"] = latest
		}
	}
	if exe, err := os.Executable(); err == nil {
		if backups := updateinstall.BackupVersions(exe); len(backups) > 0 {
			report["update_backups"] = backups
		}
	}
	// Port listener probe (bounded).
	conn, dialErr := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), time.Duration(min(opts.timeout, 3))*time.Second)
	if dialErr == nil {
		report["port_listening"] = true
		_ = conn.Close()
	} else {
		report["port_listening"] = false
	}

	client := newCLIClient(opts)
	var health map[string]any
	svcErr := client.getJSON(ctx, "/api/health", &health)
	if svcErr != nil {
		report["service"] = "down"
		report["service_error"] = svcErr.message
	} else {
		report["service"] = "up"
		if v, ok := health["status"]; ok {
			report["health"] = v
		}
		var settings struct {
			AppVersion  string `json:"app_version"`
			Platform    string `json:"platform"`
			ConfigDir   string `json:"config_dir"`
			StateDir    string `json:"state_dir"`
			DBPath      string `json:"db_path"`
			LogFile     string `json:"log_file"`
			LibraryPath string `json:"library_path"`
		}
		if err := client.getJSON(ctx, "/api/settings", &settings); err == nil {
			report["server_version"] = settings.AppVersion
			report["platform"] = settings.Platform
			// The service's own paths win over this process's local
			// config resolution (matters when --port targets another
			// instance than the one our config points at).
			for key, val := range map[string]string{
				"config_dir": settings.ConfigDir, "state_dir": settings.StateDir,
				"db_path": settings.DBPath, "log_file": settings.LogFile,
				"library_path": settings.LibraryPath,
			} {
				if val != "" {
					report[key] = val
				}
			}
		}
	}

	if format == "json" {
		printJSON(stdout, report)
	} else {
		keys := []string{"version", "server_version", "platform", "service", "port", "port_listening", "config_dir", "state_dir", "db_path", "log_file", "library_path", "last_update_check", "config_error", "service_error"}
		for _, k := range keys {
			if v, ok := report[k]; ok {
				printTo(stdout, "%s: %s\n", k, cellString(v))
			}
		}
		if lib, ok := report["library"].(map[string]any); ok {
			printTo(stdout, "library_exists: %s\n", cellString(lib["exists"]))
			printTo(stdout, "library_writable: %s\n", cellString(lib["writable"]))
		}
		if tools, ok := report["tools"].(map[string]any); ok {
			for _, name := range []string{"aria2c", "ffmpeg", "ffprobe"} {
				if t, tok := tools[name].(map[string]any); tok {
					printTo(stdout, "%s_found: %s\n", name, cellString(t["found"]))
					if p, pok := t["path"]; pok {
						printTo(stdout, "%s_path: %s\n", name, cellString(p))
					}
				}
			}
		}
		if backups, ok := report["update_backups"]; ok {
			printTo(stdout, "update_backups: %s\n", cellString(backups))
		}
	}
	if svcErr != nil {
		return exitServiceDown
	}
	return exitOK
}

func readUpdateState(cfg *config.Config) (string, string) {
	data, err := os.ReadFile(cfg.UpdateCheckPath())
	if err != nil {
		return "", ""
	}
	var state struct {
		LastCheckedAt *string `json:"last_checked_at"`
		LatestVersion *string `json:"latest_version"`
	}
	if json.Unmarshal(data, &state) != nil {
		return "", ""
	}
	last, latest := "", ""
	if state.LastCheckedAt != nil {
		last = *state.LastCheckedAt
	}
	if state.LatestVersion != nil {
		latest = *state.LatestVersion
	}
	return last, latest
}

func runStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts cliOptions
	fs := newVerbFlagSet("status", stderr, &opts)
	format, ferr := parseVerbFlags(fs, &opts, args, stderr, stdout)
	if ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	client := newCLIClient(opts)
	report := map[string]any{}
	var health map[string]any
	if herr := client.getJSON(ctx, "/api/health", &health); herr != nil {
		report["service"] = "down"
		report["service_error"] = herr.message
		if format == "json" {
			printJSON(stdout, report)
		} else {
			printTo(stdout, "service: down\n")
		}
		return exitServiceDown
	}
	report["service"] = "up"
	if v, ok := health["status"]; ok {
		report["health"] = v
	}
	var sys map[string]any
	if err := client.getJSON(ctx, "/api/system/status", &sys); err == nil {
		report["system"] = sys
	}
	var jobs []map[string]any
	if err := client.getJSON(ctx, "/api/downloads", &jobs); err == nil {
		counts := map[string]int{}
		active := 0
		for _, job := range jobs {
			status, _ := job["status"].(string)
			counts[status]++
			if status == "queued" || status == "active" || status == "downloading" {
				active++
			}
		}
		report["jobs_total"] = len(jobs)
		report["jobs_by_status"] = counts
		report["jobs_active"] = active
	}
	var settings struct {
		QueuePaused bool   `json:"queue_paused"`
		AppVersion  string `json:"app_version"`
	}
	if err := client.getJSON(ctx, "/api/settings", &settings); err == nil {
		report["queue_paused"] = settings.QueuePaused
		report["app_version"] = settings.AppVersion
	}
	if format == "json" {
		printJSON(stdout, report)
		return exitOK
	}
	printTo(stdout, "service: up\n")
	printTo(stdout, "app_version: %s\n", cellString(report["app_version"]))
	printTo(stdout, "jobs_total: %s\n", cellString(float64Value(report["jobs_total"])))
	printTo(stdout, "jobs_active: %s\n", cellString(float64Value(report["jobs_active"])))
	printTo(stdout, "queue_paused: %s\n", cellString(report["queue_paused"]))
	if counts, ok := report["jobs_by_status"].(map[string]int); ok {
		names := make([]string, 0, len(counts))
		for name := range counts {
			names = append(names, name)
		}
		sortStrings(names)
		for _, name := range names {
			printTo(stdout, "jobs_%s: %d\n", name, counts[name])
		}
	}
	return exitOK
}

func float64Value(v any) any {
	if n, ok := v.(int); ok {
		return float64(n)
	}
	return v
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func runList(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts cliOptions
	fs := newVerbFlagSet("list", stderr, &opts)
	kind := fs.String("kind", "", "filter by kind: tv or movie")
	filter := fs.String("filter", "all", "filter: all, unwatched, downloaded")
	q := fs.String("q", "", "case-insensitive name substring")
	sortMode := fs.String("sort", "recent", "sort: recent, az, year_desc, year_asc, rating_desc")
	fieldsRaw, limitPtr, offsetPtr := parseListFlags(fs, &opts)
	format, ferr := parseVerbFlags(fs, &opts, args, stderr, stdout)
	fields, listErr := listFlagValues(*fieldsRaw, *limitPtr, *offsetPtr)
	limit, offset := *limitPtr, *offsetPtr
	if ferr == nil {
		ferr = listErr
	}
	if ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	if *kind != "" && *kind != "tv" && *kind != "movie" {
		e := usageError(fmt.Sprintf("invalid --kind %q", *kind), "Valid values: tv, movie.")
		printCLIError(stderr, format, e)
		return e.code
	}
	switch *filter {
	case "all", "unwatched", "downloaded":
	default:
		e := usageError(fmt.Sprintf("invalid --filter %q", *filter), "Valid values: all, unwatched, downloaded.")
		printCLIError(stderr, format, e)
		return e.code
	}
	switch *sortMode {
	case "recent", "az", "year_desc", "year_asc", "rating_desc":
	default:
		e := usageError(fmt.Sprintf("invalid --sort %q", *sortMode), "Valid values: recent, az, year_desc, year_asc, rating_desc.")
		printCLIError(stderr, format, e)
		return e.code
	}
	params := url.Values{}
	params.Set("filter", *filter)
	params.Set("sort", *sortMode)
	if *kind != "" {
		params.Set("kind", *kind)
	}
	if *q != "" {
		params.Set("q", *q)
	}
	client := newCLIClient(opts)
	var raw []map[string]any
	if cerr := client.getJSON(ctx, "/api/titles?"+params.Encode(), &raw); cerr != nil {
		printCLIError(stderr, format, cerr)
		return cerr.code
	}
	if ferr := validateFields(raw, fields); ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	if len(fields) == 0 {
		fields = []string{"id", "name", "kind", "year"}
	}
	coll := paginateCollection(raw, fields, limit, offset)
	if format == "json" {
		printJSON(stdout, coll)
	} else {
		printTable(stdout, coll.Items, fields)
	}
	return exitOK
}

func runSearch(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts cliOptions
	fs := newVerbFlagSet("search", stderr, &opts)
	fieldsRaw, limitPtr, offsetPtr := parseListFlags(fs, &opts)
	format, ferr := parseVerbFlags(fs, &opts, args, stderr, stdout)
	fields, listErr := listFlagValues(*fieldsRaw, *limitPtr, *offsetPtr)
	limit, offset := *limitPtr, *offsetPtr
	if ferr == nil {
		ferr = listErr
	}
	if ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		e := usageError("search requires a query", "Example: circleflix search \"dark crystal\"")
		printCLIError(stderr, format, e)
		return e.code
	}
	if len([]rune(query)) < 2 {
		e := usageError("search query needs at least 2 characters", "")
		printCLIError(stderr, format, e)
		return e.code
	}
	params := url.Values{}
	params.Set("q", query)
	client := newCLIClient(opts)
	var out struct {
		Results []map[string]any `json:"results"`
	}
	if cerr := client.getJSON(ctx, "/api/sources/search?"+params.Encode(), &out); cerr != nil {
		printCLIError(stderr, format, cerr)
		return cerr.code
	}
	if ferr := validateFields(out.Results, fields); ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	if len(fields) == 0 {
		fields = []string{"post_id", "name", "year", "quality", "type"}
	}
	coll := paginateCollection(out.Results, fields, limit, offset)
	if format == "json" {
		printJSON(stdout, coll)
	} else {
		printTable(stdout, coll.Items, fields)
	}
	return exitOK
}

func runOpen(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts cliOptions
	fs := newVerbFlagSet("open", stderr, &opts)
	format, ferr := parseVerbFlags(fs, &opts, args, stderr, stdout)
	if ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	port := resolveCLIPort(opts.port)
	target := fmt.Sprintf("http://127.0.0.1:%d/", port)
	var argv []string
	switch runtime.GOOS {
	case "windows":
		argv = []string{"rundll32", "url.dll,FileProtocolHandler", target}
	case "darwin":
		argv = []string{"open", target}
	default:
		argv = []string{"xdg-open", target}
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if err := cmd.Start(); err != nil {
		e := generalError("could not open a browser: "+err.Error(), "Open this URL manually: "+target)
		printCLIError(stderr, format, e)
		return e.code
	}
	go func() { _ = cmd.Wait() }()
	if format == "json" {
		printJSON(stdout, map[string]any{"opened": true, "url": target})
	} else {
		printTo(stdout, "Opening %s\n", target)
	}
	return exitOK
}

func runUpdateCLI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts cliOptions
	fs := newVerbFlagSet("update", stderr, &opts)
	install := fs.Bool("install", false, "install the newest release (Linux binary swap; Windows Setup installer)")
	format, ferr := parseVerbFlags(fs, &opts, args, stderr, stdout)
	if ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	slug := os.Getenv("CIRCLEFLIX_UPDATE_REPO")
	if slug == "" {
		slug = "zaheen4/circleflix"
	}
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "github.com/"} {
		slug = strings.TrimPrefix(slug, prefix)
	}
	slug = strings.TrimSuffix(strings.Trim(slug, "/"), ".git")
	base := os.Getenv("CIRCLEFLIX_GITHUB_BASE_URL")
	uopts := updateinstall.Options{
		RepoSlug:       slug,
		CurrentVersion: appVersion(),
		BaseURL:        base,
	}
	if !*install {
		// Check only: ask the running service when reachable so the
		// answer matches the in-app banner; otherwise probe directly.
		client := newCLIClient(opts)
		var payload map[string]any
		if cerr := client.getJSON(ctx, "/api/settings/update-check", &payload); cerr == nil {
			if format == "json" {
				printJSON(stdout, payload)
			} else {
				printTo(stdout, "current_version: %s\n", cellString(payload["current_version"]))
				printTo(stdout, "latest_version: %s\n", cellString(payload["latest_version"]))
				printTo(stdout, "update_available: %s\n", cellString(payload["update_available"]))
			}
			return exitOK
		}
		latest, err := updateinstall.ResolveLatest(ctx, uopts)
		if err != nil {
			e := serviceDownError("could not check for updates: " + err.Error())
			printCLIError(stderr, format, e)
			return e.code
		}
		report := map[string]any{"current_version": appVersion(), "latest_version": latest, "update_available": isNewerCLI(latest, appVersion())}
		if format == "json" {
			printJSON(stdout, report)
		} else {
			printTo(stdout, "current_version: %s\n", appVersion())
			printTo(stdout, "latest_version: %s\n", latest)
			printTo(stdout, "update_available: %s\n", cellString(report["update_available"]))
		}
		return exitOK
	}

	// Install path: consent first (exit 6 when piped without --yes).
	isTTY := !isNotTTY(stdout)
	if !opts.yes && !isTTY {
		e := &cliError{kind: "confirmation_required", code: exitConfirmation,
			message: "refusing to install an update without confirmation",
			hint:    "Pass --yes to install, or --dry-run to preview the planned change."}
		printCLIError(stderr, format, e)
		return e.code
	}
	latest, err := updateinstall.ResolveLatest(ctx, uopts)
	if err != nil {
		e := serviceDownError("could not resolve the latest release: " + err.Error())
		printCLIError(stderr, format, e)
		return e.code
	}
	exe, _ := os.Executable()
	backupPath := ""
	if exe != "" && runtime.GOOS == "linux" {
		backupPath = filepath.Join(filepath.Dir(exe), "circleflix.bak-"+latest)
	}
	asset := updateinstall.AssetNameFor(runtime.GOOS, latest)
	plan := map[string]any{
		"action": "install_update", "from": appVersion(), "to": latest,
		"asset": asset, "backup_path": backupPath,
		"update_available": isNewerCLI(latest, appVersion()),
	}
	if opts.dryRun {
		if format == "json" {
			printJSON(stdout, map[string]any{"dry_run": true, "plan": plan})
		} else {
			printTo(stdout, "dry-run: would install %s -> %s (asset %s, backup %s)\n", appVersion(), latest, asset, backupPath)
		}
		return exitOK
	}
	if !plan["update_available"].(bool) {
		if format == "json" {
			printJSON(stdout, map[string]any{"changed": false, "plan": plan})
		} else {
			printTo(stdout, "Already on the latest version (%s).\n", appVersion())
		}
		return exitOK
	}
	// Existing config means an upgrade: never show the wizard after.
	if cfg, cerr := config.Load(config.Options{}); cerr == nil {
		if _, serr := os.Stat(filepath.Join(cfg.ConfigDir, "config.json")); serr == nil && !cfg.Onboarded {
			cfg.Onboarded = true
			_ = cfg.Save()
		}
	}
	lastPct := -2
	uopts.OnProgress = func(downloaded, total int64) {
		pct := -1
		if total > 0 {
			pct = int(downloaded * 100 / total)
		}
		if pct == lastPct {
			return
		}
		lastPct = pct
		if pct >= 0 {
			printTo(stderr, "\rDownloading update… %d%%", pct)
		} else {
			printTo(stderr, "\rDownloading update… %d MiB", downloaded>>20)
		}
	}
	res, err := updateinstall.Install(ctx, uopts, latest)
	if format != "json" && lastPct != -2 {
		printTo(stderr, "\n")
	}
	if err != nil {
		e := generalError(err.Error(), "The current binary is unchanged if verification failed; see doctor for rollback backups.")
		printCLIError(stderr, format, e)
		return e.code
	}
	out := map[string]any{"changed": true, "from": res.From, "to": res.To, "asset": res.Asset, "backup_path": res.BackupPath}
	if format == "json" {
		printJSON(stdout, out)
	} else if runtime.GOOS == "windows" {
		printTo(stdout, "Installer launched: %s -> %s. Finish the installer to complete the update.\n", res.From, res.To)
	} else {
		printTo(stdout, "Updated %s -> %s (backup: %s). Service restarting…\n", res.From, res.To, res.BackupPath)
	}
	return exitOK
}

func isNewerCLI(latest, current string) bool {
	if current == "dev" || latest == "" {
		return false
	}
	parse := func(v string) []int {
		v = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "v")
		parts := []int{}
		for _, seg := range strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' || r == '+' }) {
			n := 0
			for _, ch := range seg {
				if ch < '0' || ch > '9' {
					break
				}
				n = n*10 + int(ch-'0')
			}
			parts = append(parts, n)
		}
		return parts
	}
	lp, cp := parse(latest), parse(current)
	for i := 0; i < len(lp) && i < len(cp); i++ {
		if lp[i] != cp[i] {
			return lp[i] > cp[i]
		}
	}
	return len(lp) > len(cp)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
