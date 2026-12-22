# Security Policy

## Supported versions

Only the latest release is supported: fixes land in the next
release, with no backports to older versions.

## Scope

In scope:

- The CircleFlix server (backend, frontend, and settings handling).
- The packaged installs (Windows installer/portable, Linux scripts
  and portable zip).
- The weekly update check against GitHub Releases.
- How CircleFlix invokes its bundled third-party binaries (aria2,
  mpv, and ffmpeg/ffprobe where bundled). Vulnerabilities in those
  tools themselves belong to their projects.

Out of scope:

- The CircleFTP upstream service and the sites it links to.
- Your operating system, browser, or media player software.
- Attacks that already require a compromised local machine or account.

## Reporting a vulnerability

Report privately via GitHub private vulnerability reporting on this
repository ("Report a vulnerability" under the Security tab). Never
open a public issue for a vulnerability, and never attach secrets
to any report: no `config.json`, API tokens, or database files.

Support is best-effort with no response-time SLA.

## Secrets

- Settings responses never echo a configured key, only whether one
  is set, and secrets are never logged.
- Files from older versions (`.env`, `settings.json`) are ignored
  since 0.5.0; the app warns at startup when it finds them. Every
  current setting and environment variable is listed in
  [Configuration](docs/configuration.md).

## Network exposure

- CircleFlix has no account system and no authentication. It binds
  to localhost by default, so anyone who can reach the running app
  on this machine can use it.
- LAN mode (`--lan` / `0.0.0.0`) makes the full API available to
  your network with no authentication, and disables local file-open
  playback. Do not port-forward it; use the literal IP address.
  The guard details are in
  [Architecture](docs/architecture.md#security-model).
