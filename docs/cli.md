# Command line reference

The `circleflix` binary is also a small scripting client for the
running app. Every verb is a thin client over the local HTTP API:
it never prompts, prints data to stdout and diagnostics to stderr,
and reports failures through documented exit codes an agent or
script can branch on.

## Verbs

| Verb | Purpose | Changes anything? |
| --- | --- | --- |
| `doctor` | Diagnostic report: version, service state, config/library paths and writability, tool probes (aria2, ffmpeg/ffprobe, player), port listener, last update check, log location | No |
| `status` | Service state + download queue summary (counts by state, active jobs) | No |
| `list` | List library titles | No |
| `search` | Search CircleFTP posts by title words | No |
| `open` | Open the CircleFlix UI in the default browser | No |
| `update` | Check for a newer release; `--install --yes` installs it (Linux script installs) | Only with `--install` |
| `version` | Print the CircleFlix version | No |
| `configure` | Persist/print config values for installers (legacy format, see below) | Writes `config.json` |

Discover the surface without reading this page:
`circleflix --help` exits 0 with a summary and examples,
`circleflix <verb> --help` shows one verb's usage, and
`circleflix --help --json` prints a machine-readable schema of
verbs, typed flags (including enum values), exit codes, and
environment variables. `circleflix --version` prints one text line.

## Common flags

| Flag | Meaning |
| --- | --- |
| `--format auto\|text\|json` | Output format. `auto` (default) is JSON when stdout is piped, text on a terminal; an explicit value always wins |
| `--json` | Alias for `--format json` |
| `--port <n>` | Service port (default: `$CIRCLEFLIX_PORT`, then the config file, then 18765) |
| `--timeout <seconds>` | Per-request timeout (default 10) |
| `--yes` | Confirm a mutating action without a prompt |
| `--dry-run` | Print the planned change without making it (supported by `update --install`) |

Output rules:

- **Collections** (e.g. `list`, `search`) print the envelope
  `{"items":[...],"total":N}` in JSON mode, plus `"truncated":true`
  when `--limit` capped the output below the total. Text mode
  prints a tab-separated table.
- **Single records** (`doctor`, `status`, `version`) print the
  object directly in JSON mode, or `key: value` lines in text mode.
- **Empty results are success**: `search` with no matches exits 0
  with `total: 0`. “No match” is an outcome, not an error.
- Data goes to stdout only; progress and warnings go to stderr.
  There is no colour output to suppress.
- `doctor` prefers the paths reported by the running service over
  its own local config resolution, so `doctor --port <n>` describes
  the instance on that port.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success (including declared non-error outcomes like “no matches”) |
| 1 | General/unknown failure |
| 2 | Usage/validation error (bad flag, bad `--fields`, …) |
| 4 | Not found |
| 5 | Conflict |
| 6 | Confirmation required (`--install` without `--yes` on a non-terminal) |
| 7 | Service down or upstream failure (report is still printed where one exists) |

In JSON mode the last line of stderr is the error envelope:

```json
{"error":{"kind":"usage","message":"unknown field(s): bogus","hint":"Valid fields: id, kind, name, year","retryable":false}}
```

Text mode prints `error: …` and `hint: …` lines instead. Enum
errors list the valid values in the hint.

## `list`

```sh
circleflix list [--kind tv|movie] [--filter all|unwatched|downloaded]
                [--q <text>] [--sort recent|az|year_desc|year_asc|rating_desc]
                [--fields id,name,year] [--limit <n>] [--offset <n>]
```

`--fields` names mirror the API's JSON fields exactly; unknown
names exit 2 listing the valid fields. Default fields:
`id,name,kind,year`. Default limit is 50; `--limit 0` prints all.

```sh
circleflix list --kind tv --fields id,name,year --limit 20
circleflix list --filter downloaded --format text
```

## `search`

```sh
circleflix search <query> [--fields post_id,name,year,quality,type]
                          [--limit <n>] [--offset <n>]
```

Queries need at least 2 characters. Each result carries `post_id`,
`name`, `year`, `quality`, `type`, and image fields.

```sh
circleflix search "dark crystal" --json
```

## `update`

```sh
circleflix update                 # check only
circleflix update --install --yes # download, verify checksum, install in-app
circleflix update --install --dry-run
```

Install is prompt-to-install only — nothing updates silently. On
a non-terminal, `--install` without `--yes` exits 6.
`--dry-run` prints the planned change (from/to versions, asset,
backup path) as JSON/text without downloading. A checksum mismatch
aborts before anything is replaced. On Linux the previous binary is
kept beside the install as `circleflix.bak-<version>` for manual
rollback (`doctor` lists backups) and the service restarts; on
Windows Setup installs the verified installer is launched and
closes/relaunches the app itself.

## `doctor` and `status`

`doctor` exits 7 when the service is down but still prints the
full report (local probes included), so it's the first thing to
run when something is off. `status` exits 7 with a minimal
`{"service":"down"}` report in that case.

## `configure` (installer-facing)

`configure` deliberately keeps its legacy `key=value` stdout
because installers parse the first line — do not script against
the CLI contract above for this verb.

```sh
circleflix configure --library <path>     # persist library path
circleflix configure --onboarded          # mark first-run setup complete
circleflix configure --print-library
circleflix configure --print-onboarded
```

## Environment variables

| Variable | Effect on the CLI |
| --- | --- |
| `CIRCLEFLIX_PORT` | Default service port when `--port` is absent |
| `CIRCLEFLIX_CONFIG_DIR` / `CIRCLEFLIX_STATE_DIR` / `CIRCLEFLIX_LIBRARY` | Where local config/state/library resolve (doctor's local probes; the running service's own values win when it is up) |
| `CIRCLEFLIX_GITHUB_BASE_URL` | Release-server base URL override (testing/staging) |
| `CIRCLEFLIX_UPDATE_REPO` | Repository slug for update checks |
| `NO_COLOR` | Accepted; the CLI never emits ANSI colour |

## Recipes

```sh
# Triage a broken install
circleflix doctor

# Nightly queue check from cron (JSON when piped):
circleflix status

# Export the TV library to a JSON file for another tool
circleflix list --kind tv --fields id,name,year --limit 0 > titles.json

# Preview, then apply, a Linux update
circleflix update --install --dry-run
circleflix update --install --yes
```
