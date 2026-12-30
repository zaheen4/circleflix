package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
)

// CLI exit codes (documented in --help and AGENTS.md): one code per
// failure kind, shared by every verb.
const (
	exitOK           = 0
	exitGeneral      = 1
	exitUsage        = 2
	exitNotFound     = 4
	exitConflict     = 5
	exitConfirmation = 6
	exitServiceDown  = 7
)

const cliHelp = `CircleFlix command line — agent/script verbs over the local API.

Usage: circleflix <verb> [flags]

Verbs:
  doctor    Print a diagnostic report (service, paths, tools, port)
  status    Service + download queue summary
  list      List library titles (--kind, --filter, --q, --fields, --limit, --offset)
  search    Search CircleFTP posts by title words
  open      Open the CircleFlix UI in the default browser
  update    Check for a newer release; --install --yes installs it in-app
  version   Print the CircleFlix version
  configure Persist/print config values for installers (legacy format)

Discovery: circleflix --help --json prints a machine-readable schema
of verbs, flags, exit codes, and env vars; <verb> --help shows only
that verb's usage.

Common flags:
  --format auto|text|json   Output format (auto: JSON when piped, text on a terminal)
  --json                    Shortcut for --format json
  --port <n>                Service port (default: $CIRCLEFLIX_PORT, then config, then 18765)
  --timeout <seconds>       Per-request timeout (default 10)

Exit codes: 0 success · 1 general · 2 usage/validation · 4 not-found ·
5 conflict · 6 confirmation-required · 7 service-down/upstream.
Data goes to stdout, diagnostics to stderr; JSON errors end stderr as
{"error":{...}}. Empty results are success with total 0, not an error.

Examples:
  circleflix doctor
  circleflix list --kind tv --fields id,name,year --limit 20
  circleflix search "dark crystal" --json
  circleflix update --install --yes
`

type cliError struct {
	kind      string
	code      int
	message   string
	hint      string
	retryable bool
}

func (e *cliError) Error() string { return e.message }

func usageError(message, hint string) *cliError {
	return &cliError{kind: "usage", code: exitUsage, message: message, hint: hint}
}
func serviceDownError(message string) *cliError {
	return &cliError{kind: "service_down", code: exitServiceDown, message: message, hint: "Start CircleFlix (see INSTALL.md), then retry.", retryable: true}
}
func generalError(message, hint string) *cliError {
	return &cliError{kind: "general", code: exitGeneral, message: message, hint: hint}
}

// cliOptions is the shared flag set every verb accepts.
type cliOptions struct {
	format  string
	json    bool
	port    int
	timeout int
	yes     bool
	dryRun  bool
}

func (o *cliOptions) addFlags(fs *flag.FlagSet) {
	fs.StringVar(&o.format, "format", "auto", "output format: auto, text, or json")
	fs.BoolVar(&o.json, "json", false, "output JSON (alias for --format json)")
	fs.IntVar(&o.port, "port", 0, "service port (0 = env/config/default)")
	fs.IntVar(&o.timeout, "timeout", 10, "per-request timeout in seconds")
	fs.BoolVar(&o.yes, "yes", false, "confirm a mutating action without a prompt")
	fs.BoolVar(&o.dryRun, "dry-run", false, "print the planned change without making it")
}

// resolveFormat applies --json, then auto = JSON when stdout is piped.
func (o cliOptions) resolveFormat(stdout io.Writer) (string, *cliError) {
	format := strings.ToLower(strings.TrimSpace(o.format))
	if o.json {
		format = "json"
	}
	switch format {
	case "json", "text":
		return format, nil
	case "auto", "":
		if isNotTTY(stdout) {
			return "json", nil
		}
		return "text", nil
	default:
		return "", usageError(fmt.Sprintf("invalid --format %q", o.format), "Valid values: auto, text, json.")
	}
}

func isNotTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return true
	}
	st, err := f.Stat()
	if err != nil {
		return true
	}
	return st.Mode()&os.ModeCharDevice == 0
}

// scanWantsJSON guesses intent before flag parsing so usage errors
// can still be reported in JSON when the caller asked for it.
func scanWantsJSON(args []string) bool {
	for i, a := range args {
		if a == "--json" || a == "--format=json" || a == "-format=json" {
			return true
		}
		if (a == "--format" || a == "-format") && i+1 < len(args) && args[i+1] == "json" {
			return true
		}
	}
	return false
}

func printCLIError(stderr io.Writer, format string, err *cliError) {
	if format == "json" {
		payload := map[string]any{"error": map[string]any{
			"kind":      err.kind,
			"message":   err.message,
			"hint":      err.hint,
			"retryable": err.retryable,
		}}
		data, _ := json.Marshal(payload)
		printTo(stderr, "%s\n", data)
		return
	}
	printTo(stderr, "error: %s\n", err.message)
	if err.hint != "" {
		printTo(stderr, "hint: %s\n", err.hint)
	}
}

func resolveCLIPort(flagPort int) int {
	if flagPort > 0 {
		return flagPort
	}
	if raw := os.Getenv("CIRCLEFLIX_PORT"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	if cfg, err := config.Load(config.Options{}); err == nil && cfg.Port > 0 {
		return cfg.Port
	}
	return defaultPort
}

type cliClient struct {
	base    string
	timeout time.Duration
	hc      *http.Client
}

func newCLIClient(opts cliOptions) *cliClient {
	port := resolveCLIPort(opts.port)
	timeout := time.Duration(opts.timeout) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &cliClient{
		base:    fmt.Sprintf("http://127.0.0.1:%d", port),
		timeout: timeout,
		hc:      &http.Client{Timeout: timeout},
	}
}

// getJSON fetches path and decodes into out. Transport failures are
// service-down (exit 7); HTTP error bodies map by status.
func (c *cliClient) getJSON(ctx context.Context, path string, out any) *cliError {
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return generalError(err.Error(), "")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return serviceDownError(fmt.Sprintf("CircleFlix service is not reachable at %s", c.base))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return serviceDownError("could not read service response")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return httpStatusError(resp.StatusCode, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return generalError("service returned invalid JSON: "+err.Error(), "")
		}
	}
	return nil
}

func httpStatusError(status int, body []byte) *cliError {
	var payload struct {
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(body, &payload)
	msg := payload.Detail
	if msg == "" {
		msg = fmt.Sprintf("service returned HTTP %d", status)
	}
	switch {
	case status == http.StatusNotFound:
		return &cliError{kind: "not_found", code: exitNotFound, message: msg}
	case status == http.StatusConflict:
		return &cliError{kind: "conflict", code: exitConflict, message: msg}
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return &cliError{kind: "usage", code: exitUsage, message: msg, hint: "Check the flag values; run with --help for valid values."}
	case status >= 500:
		return &cliError{kind: "service_down", code: exitServiceDown, message: msg, retryable: true}
	default:
		return &cliError{kind: "general", code: exitGeneral, message: msg}
	}
}

// ---- output helpers -------------------------------------------------------

type collection struct {
	Items []map[string]any `json:"items"`
	Total int              `json:"total"`
	// Truncated marks that --limit capped the output below total.
	Truncated bool `json:"truncated,omitempty"`
}

// paginateCollection applies --fields/--limit/--offset to decoded rows.
func paginateCollection(rows []map[string]any, fields []string, limit, offset int) collection {
	total := len(rows)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := total
	truncated := false
	if limit > 0 && offset+limit < total {
		end = offset + limit
		truncated = true
	}
	items := make([]map[string]any, 0, end-offset)
	for _, row := range rows[offset:end] {
		if len(fields) == 0 {
			items = append(items, row)
			continue
		}
		filtered := make(map[string]any, len(fields))
		for _, f := range fields {
			if v, ok := row[f]; ok {
				filtered[f] = v
			}
		}
		items = append(items, filtered)
	}
	return collection{Items: items, Total: total, Truncated: truncated}
}

func cellString(v any) string {
	switch t := v.(type) {
	case nil:
		return "-"
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		data, _ := json.Marshal(t)
		return string(data)
	}
}

func printTable(stdout io.Writer, items []map[string]any, fields []string) {
	if len(fields) == 0 {
		// Deterministic header from the first row, sorted for stability.
		if len(items) == 0 {
			return
		}
		for k := range items[0] {
			fields = append(fields, k)
		}
		sort.Strings(fields)
	}
	printTo(stdout, "%s\n", strings.Join(fields, "\t"))
	for _, row := range items {
		cells := make([]string, len(fields))
		for i, f := range fields {
			cells[i] = cellString(row[f])
		}
		printTo(stdout, "%s\n", strings.Join(cells, "\t"))
	}
}

func printJSON(stdout io.Writer, v any) {
	data, _ := json.Marshal(v)
	printTo(stdout, "%s\n", data)
}

// listFlagValues reads the fields/limit/offset flags after Parse.
func listFlagValues(fieldsRaw string, limit, offset int) (fields []string, cliErr *cliError) {
	if limit < 0 || offset < 0 {
		return nil, usageError("--limit/--offset must be >= 0", "Use --limit 0 for all items.")
	}
	if strings.TrimSpace(fieldsRaw) != "" {
		for _, f := range strings.Split(fieldsRaw, ",") {
			if f = strings.TrimSpace(f); f != "" {
				fields = append(fields, f)
			}
		}
	}
	return fields, nil
}

func parseListFlags(fs *flag.FlagSet, opts *cliOptions) (fieldsRaw *string, limitPtr, offsetPtr *int) {
	fieldsRaw = fs.String("fields", "", "comma-separated field names to include")
	limitPtr = fs.Int("limit", 50, "maximum items to print (0 = all)")
	offsetPtr = fs.Int("offset", 0, "items to skip")
	_ = opts
	return fieldsRaw, limitPtr, offsetPtr
}

// ---- machine-readable help + per-verb help --------------------------------
// The schema is data, pinned by tests against the registered verbs and
// common flags; human help stays prose in cliHelp/verbHelp.

type helpFlag struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Values      []string `json:"values,omitempty"`
	Default     string   `json:"default,omitempty"`
}

var commonHelpFlags = []helpFlag{
	{Name: "--format", Type: "enum", Values: []string{"auto", "text", "json"}, Default: "auto", Description: "Output format; auto is JSON when piped"},
	{Name: "--json", Type: "boolean", Description: "Alias for --format json"},
	{Name: "--port", Type: "int", Description: "Service port (default: $CIRCLEFLIX_PORT, then config, then 18765)"},
	{Name: "--timeout", Type: "int", Default: "10", Description: "Per-request timeout in seconds"},
	{Name: "--yes", Type: "boolean", Description: "Confirm a mutating action without a prompt"},
	{Name: "--dry-run", Type: "boolean", Description: "Print the planned change without making it"},
}

var verbDescriptions = map[string]string{
	"doctor":    "Print a diagnostic report (service, paths, tools, port)",
	"status":    "Service + download queue summary",
	"list":      "List library titles",
	"search":    "Search CircleFTP posts by title words",
	"open":      "Open the CircleFlix UI in the default browser",
	"update":    "Check for a newer release; --install --yes installs it in-app",
	"version":   "Print the CircleFlix version",
	"configure": "Persist/print config values for installers (legacy format)",
}

var verbOwnFlags = map[string][]helpFlag{
	"list": {
		{Name: "--kind", Type: "enum", Values: []string{"tv", "movie"}, Description: "Filter by kind"},
		{Name: "--filter", Type: "enum", Values: []string{"all", "unwatched", "downloaded"}, Default: "all", Description: "Library filter"},
		{Name: "--q", Type: "string", Description: "Case-insensitive name substring"},
		{Name: "--sort", Type: "enum", Values: []string{"recent", "az", "year_desc", "year_asc", "rating_desc"}, Default: "recent", Description: "Sort order"},
		{Name: "--fields", Type: "string", Description: "Comma-separated API field names to include"},
		{Name: "--limit", Type: "int", Default: "50", Description: "Maximum items to print (0 = all)"},
		{Name: "--offset", Type: "int", Default: "0", Description: "Items to skip"},
	},
	"search": {
		{Name: "--fields", Type: "string", Description: "Comma-separated API field names to include"},
		{Name: "--limit", Type: "int", Default: "50", Description: "Maximum items to print (0 = all)"},
		{Name: "--offset", Type: "int", Default: "0", Description: "Items to skip"},
	},
	"update": {
		{Name: "--install", Type: "boolean", Description: "Install the newest release in-app (Linux binary swap; Windows Setup installer)"},
	},
	"configure": {
		{Name: "--library", Type: "string", Description: "Persist the library path to config.json"},
		{Name: "--onboarded", Type: "boolean", Description: "Mark first-run setup complete (seeding control)"},
		{Name: "--print-library", Type: "boolean", Description: "Print the effective library path"},
		{Name: "--print-onboarded", Type: "boolean", Description: "Print whether first-run setup is complete"},
	},
}

var verbHelpText = map[string]string{
	"doctor":    "Usage: circleflix doctor [flags]\n\nPrint a diagnostic report: version, service state, config/library paths + writability, aria2/ffmpeg/player probes, port listener, last update check, log location. Exits 7 when the service is down (report still printed).\n\nExample: circleflix doctor --format json\n",
	"status":    "Usage: circleflix status [flags]\n\nService + download queue summary (counts by state, active jobs). Exits 7 when the service is down.\n\nExample: circleflix status\n",
	"list":      "Usage: circleflix list [flags]\n\nList library titles. Flags: --kind tv|movie, --filter all|unwatched|downloaded, --q <text>, --sort recent|az|year_desc|year_asc|rating_desc, --fields id,name,..., --limit <n>, --offset <n>.\n\nExample: circleflix list --kind tv --fields id,name,year --limit 20\n",
	"search":    "Usage: circleflix search <query> [flags]\n\nSearch CircleFTP posts. Flags: --fields post_id,name,year,quality,type,..., --limit <n>, --offset <n>. Empty results are success with total 0.\n\nExample: circleflix search \"dark crystal\" --json\n",
	"open":      "Usage: circleflix open [flags]\n\nOpen the CircleFlix UI in the default browser.\n\nExample: circleflix open\n",
	"update":    "Usage: circleflix update [flags]\n\nCheck for a newer release. Add --install --yes to download, verify, and install in-app (Linux: swap and restart; Windows: launch the Setup installer); --dry-run previews the install. Without --yes on a non-TTY it exits 6.\n\nExample: circleflix update --install --yes\n",
	"version":   "Usage: circleflix version [--format auto|text|json]\n\nPrint the CircleFlix version. `circleflix --version` prints one text line.\n\nExample: circleflix version --json\n",
	"configure": "Usage: circleflix configure [--library <path>] [--onboarded[=true|false]] | --print-library | --print-onboarded\n\nInstaller-facing persistence with legacy key=value stdout (do not change its format). See `circleflix configure` usage text.\n",
}

func helpSchemaFor(command string) map[string]any {
	exitCodes := map[string]any{
		"0": "success", "1": "general", "2": "usage/validation",
		"4": "not-found", "5": "conflict", "6": "confirmation-required",
		"7": "service-down/upstream",
	}
	if command == "" {
		verbs := make([]any, 0, len(verbDescriptions))
		names := make([]string, 0, len(verbDescriptions))
		for name := range verbDescriptions {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			flags := append([]helpFlag{}, commonHelpFlags...)
			flags = append(flags, verbOwnFlags[name]...)
			verbs = append(verbs, map[string]any{
				"name": name, "description": verbDescriptions[name], "flags": flags,
			})
		}
		return map[string]any{
			"command": "circleflix", "usage": "circleflix <verb> [flags]",
			"verbs": verbs, "common_flags": commonHelpFlags, "exit_codes": exitCodes,
			"env": []string{"CIRCLEFLIX_PORT", "CIRCLEFLIX_CONFIG_DIR", "CIRCLEFLIX_STATE_DIR", "CIRCLEFLIX_LIBRARY", "CIRCLEFLIX_GITHUB_BASE_URL", "NO_COLOR"},
		}
	}
	flags := append([]helpFlag{}, commonHelpFlags...)
	flags = append(flags, verbOwnFlags[command]...)
	return map[string]any{
		"command":     "circleflix " + command,
		"usage":       "circleflix " + command + " [flags]",
		"description": verbDescriptions[command],
		"flags":       flags,
		"exit_codes":  exitCodes,
	}
}

func printVerbHelp(stdout io.Writer, verb string) {
	if text, ok := verbHelpText[verb]; ok {
		printTo(stdout, "%s", text)
		return
	}
	printTo(stdout, "%s", cliHelp)
}

// validateFields rejects --fields names the payload does not carry,
// listing the valid ones instead of silently printing empty columns.
func validateFields(rows []map[string]any, fields []string) *cliError {
	if len(fields) == 0 || len(rows) == 0 {
		return nil
	}
	valid := map[string]bool{}
	for _, row := range rows {
		for k := range row {
			valid[k] = true
		}
	}
	var unknown []string
	for _, f := range fields {
		if !valid[f] {
			unknown = append(unknown, f)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	names := make([]string, 0, len(valid))
	for k := range valid {
		names = append(names, k)
	}
	sort.Strings(names)
	return usageError(
		fmt.Sprintf("unknown field(s): %s", strings.Join(unknown, ", ")),
		"Valid fields: "+strings.Join(names, ", ")+".")
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	var opts cliOptions
	fs := newVerbFlagSet("version", stderr, &opts)
	format, ferr := parseVerbFlags(fs, &opts, args, stderr, stdout)
	if ferr != nil {
		printCLIError(stderr, format, ferr)
		return ferr.code
	}
	if format == "json" {
		printJSON(stdout, map[string]any{"name": "circleflix", "version": appVersion()})
	} else {
		printTo(stdout, "circleflix %s\n", appVersion())
	}
	return exitOK
}

// ---- verb dispatch --------------------------------------------------------

func runCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printTo(stderr, "%s", cliHelp)
		return exitUsage
	}
	verb := args[0]
	rest := args[1:]
	wantJSONHelp := scanWantsJSON(args)
	// help <verb> and <verb> --help print help and exit 0. With
	// --json they print the machine-readable schema instead.
	if verb == "help" || verb == "--help" || verb == "-h" {
		target := ""
		for _, a := range rest {
			if !strings.HasPrefix(a, "-") {
				target = a
				break
			}
		}
		if wantJSONHelp {
			printJSON(stdout, helpSchemaFor(target))
			return exitOK
		}
		printVerbHelp(stdout, target)
		return exitOK
	}
	for _, a := range rest {
		if a == "--help" || a == "-h" {
			if wantJSONHelp {
				printJSON(stdout, helpSchemaFor(verb))
			} else {
				printVerbHelp(stdout, verb)
			}
			return exitOK
		}
	}
	ctx := context.Background()
	switch verb {
	case "doctor":
		return runDoctor(ctx, rest, stdout, stderr)
	case "status":
		return runStatus(ctx, rest, stdout, stderr)
	case "list":
		return runList(ctx, rest, stdout, stderr)
	case "search":
		return runSearch(ctx, rest, stdout, stderr)
	case "open":
		return runOpen(ctx, rest, stdout, stderr)
	case "update":
		return runUpdateCLI(ctx, rest, stdout, stderr)
	case "version":
		return runVersion(rest, stdout, stderr)
	default:
		format := "text"
		if scanWantsJSON(rest) {
			format = "json"
		}
		printCLIError(stderr, format, usageError(fmt.Sprintf("unknown verb %q", verb), "Valid verbs: doctor, status, list, search, open, update, version, configure."))
		return exitUsage
	}
}

func newVerbFlagSet(name string, stderr io.Writer, opts *cliOptions) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	opts.addFlags(fs)
	return fs
}

func parseVerbFlags(fs *flag.FlagSet, opts *cliOptions, args []string, stderr io.Writer, stdout io.Writer) (string, *cliError) {
	if err := fs.Parse(args); err != nil {
		format, _ := opts.resolveFormat(stdout)
		if scanWantsJSON(args) {
			format = "json"
		}
		if format == "" {
			format = "text"
		}
		return format, usageError("invalid flags: "+err.Error(), "Run with --help for valid flags.")
	}
	format, ferr := opts.resolveFormat(stdout)
	if ferr != nil {
		return "text", ferr
	}
	if fs.NArg() > 0 && fs.Name() != "search" && fs.Name() != "update" {
		return format, usageError(fmt.Sprintf("unexpected argument %q", fs.Arg(0)), "This verb takes flags only; see --help.")
	}
	return format, nil
}
