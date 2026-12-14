# Security Policy

## Supported versions

Only the latest release is supported. Fixes land in the next release;
older versions do not receive backports.

## Scope

In scope:

- The CircleFlix server (backend, frontend, and settings handling).
- The packaged installs (Windows installer/portable, Linux scripts).
- The weekly update check against GitHub Releases.

Out of scope:

- The CircleFTP upstream service and the sites it links to.
- Bundled third-party binaries (aria2, mpv) and their own vulnerabilities.
- Your operating system, browser, or media player software.
- Attacks that already require a compromised local machine or account.

## Reporting a vulnerability

Report vulnerabilities privately: use GitHub private vulnerability
reporting on this repository ("Report a vulnerability" under the
Security tab). Do not open a public issue for a vulnerability, and do
not attach secrets (`.env`, API tokens, database files) to any report.

Support is best-effort with no response-time SLA.

## Secret handling

- Never commit `.env`, API tokens (for example a TMDB Read Access
  Token), or credentials. `.env` is gitignored; `.env.example`
  documents variable names only.
- Never log secrets. Settings responses must not echo a configured
  key, only whether one is set.
- CircleFlix has no account system and no authentication in v1, and
  binds to localhost by default. LAN mode (`--lan` / `0.0.0.0`) makes
  the app usable by anyone on the network; do not port-forward it.
