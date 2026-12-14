# Security Policy

## Supported versions

Only the latest release is supported: fixes land in the next
release, with no backports to older versions.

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

Report privately via GitHub private vulnerability reporting on this
repository ("Report a vulnerability" under the Security tab). Never
open a public issue for a vulnerability, and never attach secrets
(`.env`, API tokens, database files) to any report.

Support is best-effort with no response-time SLA.

## Secret handling

- Never commit `.env`, API tokens (for example a TMDB Read Access
  Token), or credentials. `.env` is gitignored; `.env.example`
  documents variable names only.
- Never log secrets. Settings responses must not echo a configured
  key, only whether one is set.
- CircleFlix has no account system and no authentication in v1, and
  binds to localhost by default. In LAN mode (`--lan`/`0.0.0.0`),
  anyone on the network can use the app — do not port-forward it.
