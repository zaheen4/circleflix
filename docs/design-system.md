# Design System

How the CircleFlix interface is built: tokens, shared controls, and the
rules that keep screens consistent. User-facing behavior is described in
the [User Guide](user-guide.md); this page is for anyone changing the UI.
Contributing process lives in [CONTRIBUTING.md](../CONTRIBUTING.md).

## Typefaces

IBM Plex Sans (interface), Newsreader (display), and IBM Plex Mono (code) are self-hosted — no webfont requests leave the machine.

All interactive controls go through the shared primitives in
`frontend/src/components/` — don't hand-roll button classes:

- **`Button`** — variants `primary` (amber), `secondary`, `ghost`,
  `danger`; sizes `md` (44px) and `sm` (44px on mobile, 36px desktop
  dense rows); built-in `loading` spinner + `aria-busy`; `to` renders
  a router link with identical styling. Press/focus/reduced-motion
  behaviour is defined once, here.
- **`SegmentedControl`** — the single segmented style (surface track,
  amber active pill) used by kind filters, library filter chips,
  season tabs and the Add-page tabs.

Button category semantics: Pause/Resume are always `secondary`;
Retry is always `danger` (danger-outlined); Cancel (download) is
`ghost` by design (tertiary — the partial file is retained and
resumable); `primary` is reserved for Open, View title (hero),
Download season, Add and Save. The hero-vs-row View title split
(`primary` on the Continue Watching billboard, `secondary` on banner
rows) is the one documented surface exception.

Rules that fall out of the primitives: every touch target is ≥44px on
mobile (icon-only buttons included; episode-row actions are the one
dense exception at row level), focus rings are the accent outline
everywhere, and class overrides passed to `Button` win via
`tailwind-merge`. Download progress is watched in context, not just
on the Downloads page: episode rows show bar/%/speed with Pause,
queued and error/Retry states inline; poster cards carry a thin
bottom progress strip while downloading; the Continue Watching
billboard switches to download progress while its episode downloads.
All of it reads one app-wide live-updates stream; the
Downloads page remains the management surface for limits and history.

## Verification

UI changes are verified with screenshots at desktop (1440px) and phone
(390px) widths before merge, plus 360px/414px comparisons where layout
is width-sensitive.
