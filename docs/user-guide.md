# User Guide

Task guides for using CircleFlix day to day. For installation see
[INSTALL.md](../INSTALL.md); for every setting see
[Configuration](configuration.md); for how it works underneath see
[Architecture](architecture.md).

## Browse the archive

The **Browse** page lists the grouped CircleFTP index roots. Opening a root or subfolder lists its contents (folders first, files after), and the address is kept in the page URL, so Back and refresh work as expected. Folder rows show how many items are inside when the server provides that count, and deeper folders indent by depth.

When the live index is unreachable, Browse falls back to an embedded grouped copy so the archive stays browsable offline.

From any folder, **Add this folder** jumps to the Add page with that folder's address filled in.

## Add titles

The Add page has two tabs (**Search CircleFTP** | **Paste folder URL**; Paste is
the default when you arrive with `?url=` from Browse). Search queries the site's own post search and lists
results with poster thumbnails, year, quality, type
(Series/Movie/Other) and categories. Picking a result feeds
`new.circleftp.net/content/<id>` into the normal resolve → preview →
quality → Add flow — no browser copy-paste needed.

Posts-API limits to know:

- The posts payload carries **no file sizes**. For posts-resolved
  folders CircleFlix best-effort fetches each distinct parent folder
  listing once (at most 12 folders, a few at a time) and fills sizes by
  exact filename match; a folder that fails leaves sizes unknown —
  never fabricated.
- A post **may miss the newest season** (a post may list Seasons 1–3
  while the direct folder also has Season 4). Posts are the
  discovery index; a direct folder URL remains the complete source.
  Single-file posts resolve the same way, enriched from that file's parent folder.

Poster fallback & duplicate awareness:

- If a `content/<id>` post is added/matched and no poster came from
  TMDB/TVmaze, the post's `/uploads` image is downloaded into
  `posters/circleftp-<id>.jpg` in the state directory (best-effort —
failures never fail
  the add/match).
- The resolve preview warns *"May already be in your library as … —
  adding will create a separate entry unless it's the same source"* when
  its suggested name+year matches an existing title (the hard duplicate
  guard itself is by external id / normalized source address only, and
  also treats trailing-slash / scheme-or-host-case variants of an
  existing source address as duplicates).

## Library layout

Downloads land in your library folder — `CircleLibrary` inside your
user profile's Videos folder unless you chose another during setup
(you can change it in Settings; see [Configuration](configuration.md)) —
in a Jellyfin-compatible naming scheme:

```text
TV/<Show> (<year>)/Season NN/<episode filename>
Movies/<Movie> (<year>)/<movie filename>
```

Point Jellyfin at the same library folder and it will
pick the files up as-is. Illegal filename characters are sanitized to
`_`; episode filenames from the source listing are otherwise kept.

### Storage warning

1080p TV is big: one season is roughly **40–54 GiB**; a full
44-episode series can reach about **172 GiB** (listing sizes are
estimates from the FTP pages). Check free space before queueing a
season. CircleFlix refuses to queue more known bytes than the
library drive has free, showing both numbers humanized (for example
"needs 167 GiB, free 82 GiB"), and re-checks before every download
starts. Episodes with unknown sizes skip their own bytes in the
guardrail; their downloads still record the real total once aria2
reports it.

### Check storage use

Home shows a slim stats line with a usage bar above the library grid (library size and free space). The Downloads page **Library Storage** card breaks downloaded files into watched and unwatched totals, with per-scope **Delete** actions — see [Download and manage downloads](#download-and-manage-downloads).

## Download and manage downloads

Enqueue episodes from a title page. Progress streams live to the Downloads page, and updates are sent only when a job changes (bytes, speed, status, error) — never on a timer. If the page falls behind, it reconnects automatically with a fresh snapshot. On startup,
queued jobs from before a restart are re-enqueued automatically
(active jobs are demoted to queued and restarted). Pause/resume/
cancel/retry are per-job:

- **Cancel** marks the job cancelled ("cancelled by user") and makes the episode available and
  retryable again. The partial file and aria2 control file stay on
  disk, so a **retry resumes** where it left off; delete the partials
  manually to reclaim space.
- **Retry** resets the same job row and resumes via aria2's control
  file rather than starting over.

On the **Downloads page**, the *Download limits* panel controls, live
(applied to a running aria2 immediately, persisted to
`download-limits.json` in the state directory, and used as the
starting point next boot — env `CIRCLEFLIX_MAX_DOWNLOAD_KBPS` etc.
only seed the defaults):

- **Overall speed limit (MB/s):** `0` = unlimited, otherwise capped (stored server-side in KB/s).
- **Concurrent downloads:** 1–4 (default 1).
- **Connections per file:** 1–16 (default 8).

### Downloads page

The Downloads page has tabs — **All**, **In progress**,
**Paused**, and **Finished** (complete and error, newest first). Each card shows artwork, the server-resolved
`Title — S01E02 name` heading, a status pill, a progress bar, and
speed/ETA/size/destination meta. Actions by state: Pause/Resume,
Cancel (ghost — partials stay resumable), Retry (danger) on errors,
and **Play** on completed jobs (launches your default player the same way as episode rows). **Clear finished** (top right, only
when finished jobs exist) deletes finished job *rows* only —
downloaded files are never touched; use it to tidy test-download
history. On wide screens the page is two columns — the queue on the
left and a sticky rail on the right holding the **Library Storage**
card and the limits panel; at narrower widths they collapse behind a
**Storage & limits** disclosure above the queue. The storage card shows library/free space with a
segmented usage bar (watched files in accent, unwatched downloaded
files in success green) and per-scope rows with **Delete** actions
that remove the loose files while keeping library entries and watch
history (episodes become re-downloadable). The limits panel's speed
presets (Unlimited / 2 / 5 / 10 MB/s) feed the same field as the manual
MB/s input. Download state is also visible in context: episode rows
show live progress with Pause/Resume/Retry inline, poster cards get a
thin bottom progress strip while downloading, and the Continue
Watching billboard switches to download progress while its episode
downloads — all from one shared live-updates stream, no polling.

Downloaded episodes launch with **Play** (filled triangle) on
episode rows, the Continue Watching billboard/banners, and Up Next —
the old folder-style "Open" affordance is gone.

![CircleFlix downloads page](../packaging/assets/readme/downloads.png)

Downloads page: queue and library storage in a two-column layout, with download limits in the rail.

## Queue control

The queue runs itself within your limits; you steer it:

- **Pause all / Resume all** (Downloads header) stop and restart the
  whole queue. The paused state persists across restarts; per-job
  pause still works too (the next queued job advances into the freed
  slot, as usual). Aggregate speed shows in the header while anything
  is downloading.
- **Queue order & priorities:** queued rows show their `#N in queue`
  position; drag a row by its grip handle to reorder it (focus the
  grip and use the ↑/↓ arrow keys without a mouse), and the scheduler
  always starts the highest-position queued job first.
- **Auto-retry:** transient failures (network errors, HTTP 5xx/429,
  timeouts) retry automatically up to 3 times with 30s / 2m / 10m
  backoff — the card shows the attempt count and next-try time.
  Permanent errors (404 etc.) stay manual via Retry.
- **Keep next episode ready:** the per-title *Auto-download next
  episode* switch (title page) keeps one unwatched episode buffered:
  marking an episode watched, finishing a download, or flipping the
  switch on automatically queues the next unwatched episode (also
  after tracked playback marks an episode watched) —
  respecting the space guardrail, battery pause, and your limits.
  Off by default.

## Watching (tracked playback)

**Play** on a downloaded episode launches your default player
(VLC via its HTTP interface, mpv via its control socket — auto-detected, override in Settings → Playback; see [Configuration](configuration.md)) from your saved position. While a tracked session is active, CircleFlix reads the player position every few seconds and saves your place and the file's real runtime, so Continue Watching shows true progress. When nothing is playing, nothing is polled. At ≥92% the episode marks itself
watched; stopping early keeps the resume point. **Play season** /
**Play from here** hand the player the remaining downloaded episodes
as a playlist with the same per-episode tracking as it advances.
Any other player falls back to a plain launch, plus the manual
resume-position marker in the episode row's overflow menu. Home shows
a *Recently watched* row only when your data supports it; otherwise
the section is omitted.

## Importing files you already have

The **Import** page (`/import`) scans a local folder for video
files and moves them into the library:

![Import page with scanned files grouped by show](../packaging/assets/readme/import.png)

- Scanning (default `~/Downloads/Videos`, or the path you type or pick) walks the levels you choose (default 3, up to 8), skipping hidden folders. Any folder works — including media drives and NAS mounts — except your library folder itself and system locations. Each file reports its parsed season/episode tag (S01E02 style — including bare `E05` files inside a `Season 2` folder, absolute `Ep 1187` numbering, and specials) and up to three suggested library episodes (same season/episode number plus title-token overlap with the filename/parent path, with a year bonus when the year matches).
- Results are grouped by show. A group header can assign every file in the group at once (an existing title, a new series, or a new movie); each file's own dropdown still allows per-file overrides. Nothing is applied automatically — you confirm every file.
- Committing takes exactly one target per file — an existing episode, a new series (name and year; season/episode from the parsed tag), or a new movie (name and year) — and moves the file into the Jellyfin layout (`TV/…/Season NN/…`, or `Movies/<Name> (<year>)/…` for new movies), recording a completed download and marking the episode downloaded. Destination-exists and other per-file problems return as per-item errors; the rest of the batch continues.

## Removing a title

Open **Remove from library** in a title page's hero **More** menu and
confirm: removal deletes its library entry, episode/download records, and artwork links, but keeps
downloaded files by default. Tick *Also delete downloaded files* to
also unlink completed-download files — only files inside the library
folder are removed; anything resolving outside it is left alone.
Active downloads for the title are cancelled first, best-effort.

## Find titles

![CircleFlix home screen](../packaging/assets/readme/home.png)

Home — Continue Watching, recently watched, and the library grid.

- **Billboard Continue Watching:** the first Continue Watching item is
  a full-width hero (key art and episode, with one primary action —
  Pause/Resume while its episode is downloading, Play when it is
  downloaded, otherwise View title; the whole banner is clickable). The progress bar is **per-episode**:
  your saved position divided by the episode runtime
  (for a movie, that episode is the film itself). Runtime comes from
  TVmaze metadata — often the show average, not the exact file
  runtime — so the fraction is approximate. Titles added before
  runtime capture show the fallback "Resume at m:ss" until re-matched
  on their title page.
- **Global search:** the nav search box (or press `/`) searches your
  library and CircleFTP in one grouped panel. Library hits navigate to
  the title; CircleFTP hits open the Add-page preview modal for that
  post. Esc or clicking outside closes it.
  Remote failures show an error line in the panel and results fall back to library-only.
- **Filters & sort:** library chips All/Unwatched/On disk and a sort
  select (Recently added, Top rated, A–Z, Year) sit beside the kind
  filter; filtering and sorting happen on the server.

## Title pages and artwork

- **Episodes:** rows show a still image and runtime (`48m`) when
  metadata has them (re-match a title to backfill). **Up Next** (TV
  only) picks the first unwatched episode (downloaded preferred) with
  Play/Download/View actions.
- **Honest heroes:** title/billboard heroes use a real (wide)
  backdrop only when one exists (from TMDB) and it fits; otherwise a
  blurred, darkened poster wash sits behind the poster — never a
  stretched poster. Adding a TMDB token (see
  [Requirements](../INSTALL.md#requirements)) unlocks real backdrops;
  nothing else changes.
- **Typography:** IBM Plex Sans (interface and display headings)
  and IBM Plex Mono (code) are self-hosted — no webfont requests leave
  the machine; the billboard title uses a display size, section
  headings one consistent step. Details:
  [Design System](design-system.md).
- **Mobile nav:** under 768px a bottom tab bar (Home · Browse ·
  raised centre Add · Downloads with a live active-download badge ·
  Settings) replaces the top links; the top bar keeps the wordmark and
  search. At 768px and up a sidebar replaces the top links (full labels
  at 1100px and up, icon rail below that). Content gets bottom padding
  so nothing hides behind the bar.



![CircleFlix title page](../packaging/assets/readme/title.png)

Title page: hero artwork and actions over episode rows with download and watched state.


## Artwork and metadata fill in automatically

- **Fetch poster from CircleFTP:** on a title page with no poster, the
  button finds an
  exact name+year+type posts-API match and downloads its `/uploads`
  image locally (`posters/circleftp-<postid>.jpg` in the state
directory). Movies also
  auto-try once at add time. No match or failure just leaves the poster empty; the page never errors.
- **Lazy auto-enrichment:** opening a matched TV title whose metadata
  is incomplete (no genres/runtime/stills) triggers one background
  enrichment, once, in the background, deduped and
  skipped while downloads are active or the battery is low and discharging.
  Stills download four at a time. Results appear shortly after — no polling.
  Unmatched titles are never auto-matched; re-matching manually also
  backfills everything.

## Settings tour

![Settings page showing playback detection and language preferences](../packaging/assets/readme/settings.png)

The **Settings** page is grouped by task, with technical options
collapsed under **Advanced & support** at the bottom:

- **Playback** — which app plays your videos and whether CircleFlix remembers your place; player choices show what's found on this computer, and **Check player** verifies the selection.
- **Where downloads are saved** — your library folder, chosen with the folder picker; changing it reviews whether to move existing files too, and takes effect at the next restart.
- **Languages** — audio and subtitle preferences, in priority order (also used by the browser player).
- **Download speed** — the same speed presets as the Downloads page panel; numeric limits sit under Advanced.
- **Appearance** — Light, Dark, or System (follows your computer's appearance). Applies immediately; the sidebar footer has a one-click Dark/Light flip on desktop. The choice is stored per browser profile and syncs through CircleFlix's own preference store.
- **Updates** — the weekly automatic update check toggle (on by default) and **Check now**. When a newer release is found, a banner offers **Download update** on installs that support it (Linux script installs swap the verified binary and restart; Windows Setup installs download the verified installer and open it) plus **View release** for the notes; dismissing the banner snoozes it for a week.
- **Advanced & support** — optional TMDB token (write-only: the page only shows whether one is saved, never the value), cleanup for files CircleFlix doesn't recognize, and an **About** subsection with version, platform, keyboard shortcuts, app data locations (config/state/database/log paths), and help links.

Saved player, library, and TMDB changes take effect at the next restart; the update toggle and download limits apply immediately. Every key and environment variable is listed in [Configuration](configuration.md).

## Battery and idle use

- **Idle is near-zero.** With nothing downloading or playing, CircleFlix does no periodic polling: updates are pushed only when something changes, and the download engine runs only while a download is active. Measured numbers and method: see [Architecture](architecture.md#live-updates-and-idle-cost).
- **Low-battery pause** (on by default, Linux only): while on battery below 30%, new downloads are not started; queued jobs wait and resume after charging. It never force-pauses a download already running — pause manually if needed. Battery state is read on Linux only, so the setting has no effect on Windows.

## Troubleshooting

- **A host/mirror died mid-download.** The job errors and the episode becomes retryable. Re-resolve another mirror or paste a direct folder URL from a living host in Add — direct folder URLs are the most robust input.
- **Post links may miss the newest season.** Some posts list only earlier seasons; prefer a direct folder URL — see [Add titles](#add-titles).
- **Downloads return 503, or no player is detected, or the port is taken.** See the install and startup troubleshooting in [INSTALL.md](../INSTALL.md#troubleshooting).
