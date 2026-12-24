import { FolderSearch, Trash2 } from "lucide-react";
import { motion } from "motion/react";
import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import {
  AppearancePanel,
  AudioLanguagePanel,
  LibraryPanel,
  PlayerPanel,
  SubtitleLanguagePanel,
  TmdbPanel,
  UpdatePanel,
} from "../components/SettingsPanels";
import { Button } from "../components/Button";
import { SPRING } from "../lib/motion";
import { LimitsPanel } from "./DownloadsPage";
import { DialogShell } from "../components/dialog";
import { ErrorState } from "../components/ErrorState";
import { Skeleton } from "../components/Skeleton";
import { api, apiErrorDetail } from "../api/client";
import { useSettings, useUpdateCheck } from "../api/hooks";
import { basenameOfPath, formatBytes, safeHttpsUrl } from "../lib/format";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";

const REPO_URL = "https://github.com/zaheen4/circleflix";

const SETTINGS_SECTIONS = [
  { id: "playback", label: "Playback" },
  { id: "library", label: "Library" },
  { id: "languages", label: "Languages" },
  { id: "downloads", label: "Downloads" },
  { id: "appearance", label: "Appearance" },
  { id: "updates", label: "Updates" },
  { id: "advanced", label: "Advanced" },
] as const;
const SECURITY_ADVISORY_URL = `${REPO_URL}/security/advisories/new`;

/** Smooth-scroll unless the user prefers reduced motion (TitlePage pattern). */
function settingsScrollBehavior(): ScrollBehavior {
  return window.matchMedia("(prefers-reduced-motion: reduce)").matches
    ? "auto"
    : "smooth";
}

/** Map the backend `sys.platform` string to a bug-report dropdown label. */
function platformOption(platform: string | undefined): string | null {
  if (!platform) return null;
  const normalized = platform.toLowerCase();
  if (normalized.includes("win")) return "Windows";
  if (normalized.includes("linux")) return "Linux";
  if (normalized.includes("darwin") || normalized.includes("mac")) {
    return "Other";
  }
  return null;
}

function AboutRow({
  label,
  value,
  mono = false,
  href,
}: {
  label: string;
  value: string;
  mono?: boolean;
  href?: string;
}) {
  return (
    <div>
      <dt className="text-xs font-medium text-muted">{label}</dt>
      <dd
        className={
          mono
            ? "mt-0.5 font-mono text-xs break-words text-muted"
            : "mt-0.5 text-sm text-text"
        }
      >
        {href ? (
          <a
            href={href}
            target="_blank"
            rel="noopener noreferrer"
            aria-label={`${label} — ${value}`}
            className="text-accent-text hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
          >
            {value}
          </a>
        ) : (
          value
        )}
      </dd>
    </div>
  );
}

interface OrphanFileOut {
  path: string;
  size_bytes: number;
  modified_at: string;
}

interface OrphansOut {
  root: string;
  total_bytes: number;
  files: OrphanFileOut[];
}

/**
 * Files on disk under the library root that no download job tracks
 * (for example, kept when a title was removed without deleting its
 * files). Scan/delete are explicit user actions; nothing runs in
 * the background.
 */
function OrphanFilesPanel() {
  const [scan, setScan] = useState<OrphansOut | null>(null);
  const [busy, setBusy] = useState<"scan" | "delete" | null>(null);
  const [error, setError] = useState<string | null>(null);
  // Destructive deletes always confirm first (count + bytes named),
  // matching every other destructive flow in the app.
  const [pendingDelete, setPendingDelete] = useState<{
    paths: string[];
    bytes: number;
  } | null>(null);
  const deleteBusy = busy === "delete";
  useDialogHistoryGuard(pendingDelete != null, () => setPendingDelete(null), {
    disabled: deleteBusy,
  });

  const runScan = async () => {
    setBusy("scan");
    setError(null);
    try {
      const data = await api<OrphansOut>("/api/library/orphans");
      setScan(data);
    } catch (err) {
      setError(apiErrorDetail(err) || "Could not scan the library folder.");
    } finally {
      setBusy(null);
    }
  };

  const removeFiles = async (paths: string[]) => {
    setBusy("delete");
    setError(null);
    try {
      await api<{ deleted_files: number; deleted_bytes: number }>(
        "/api/library/orphans/delete",
        { method: "POST", body: JSON.stringify({ paths }) },
      );
      const removed = new Set(paths);
      setScan((prev) => {
        if (!prev) return prev;
        const files = prev.files.filter((f) => !removed.has(f.path));
        return {
          ...prev,
          files,
          total_bytes: files.reduce((sum, f) => sum + f.size_bytes, 0),
        };
      });
    } catch (err) {
      setError(apiErrorDetail(err) || "Could not delete the selected files.");
    } finally {
      setBusy(null);
    }
  };

  return (
    <div className="space-y-4">
      <p className="text-sm text-muted">
        Untracked files are files in your library folder that
        CircleFlix doesn&apos;t know about — for example, files kept
        when a title was removed without deleting them. Scanning
        only reads; deleting is permanent.
      </p>
      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="secondary"
          loading={busy === "scan"}
          onClick={() => void runScan()}
          icon={<FolderSearch aria-hidden="true" className="size-4 shrink-0" />}
        >
          Scan for untracked files
        </Button>
      </div>
      {error ? (
        <p role="alert" className="text-sm text-danger">
          {error}
        </p>
      ) : null}
      {scan ? (
        <p
          className="truncate font-mono text-xs text-muted"
          title={scan.root}
        >
          Scanned: {scan.root}
        </p>
      ) : null}
      {scan && scan.files.length === 0 ? (
        <p role="status" className="text-sm text-muted">
          No untracked files found.
        </p>
      ) : null}
      {scan && scan.files.length > 0 ? (
        <>
          <p role="status" className="text-sm text-text">
            {scan.files.length}{" "}
            {scan.files.length === 1 ? "file" : "files"} ·{" "}
            {formatBytes(scan.total_bytes)} untracked
          </p>
          <ul className="space-y-2">
            {scan.files.map((file) => {
              const relative =
                scan.root && file.path.startsWith(scan.root)
                  ? file.path.slice(scan.root.length).replace(/^[\\/]+/, "")
                  : file.path;
              const baseName = basenameOfPath(relative);
              const sepAt = Math.max(
                relative.lastIndexOf("/"),
                relative.lastIndexOf("\\"),
              );
              const dirName =
                sepAt >= 0 ? relative.slice(0, sepAt) : "Library root";
              return (
                <li
                  key={file.path}
                  className="flex items-center gap-3 rounded-md border border-border bg-surface2 px-3 py-2"
                >
                  <div className="min-w-0 flex-1">
                    <p
                      className="truncate text-sm text-text"
                      title={baseName}
                    >
                      {baseName}
                    </p>
                    <p
                      className="truncate font-mono text-[11px] text-muted"
                      title={file.path}
                    >
                      {dirName}
                    </p>
                  </div>
                  <span className="shrink-0 text-xs text-muted tabular-nums">
                    {formatBytes(file.size_bytes)}
                  </span>
                  <Button
                    variant="ghost"
                    size="sm"
                    icon={<Trash2 aria-hidden="true" className="size-4 shrink-0" />}
                    aria-label={`Delete untracked file ${file.path}`}
                    disabled={busy === "delete"}
                    onClick={() =>
                      setPendingDelete({ paths: [file.path], bytes: file.size_bytes })
                    }
                    className="shrink-0"
                  >
                    Delete
                  </Button>
                </li>
              );
            })}
          </ul>
          <div className="space-y-2 border-t border-danger/30 pt-3">
            <p className="text-sm font-medium text-danger">
              Delete all {scan.files.length}{" "}
              {scan.files.length === 1 ? "file" : "files"} (
              {formatBytes(scan.total_bytes)})
            </p>
            <p className="text-meta text-muted">
              Permanently deletes every file listed above from your
              library folder. This is separate from Scan above.
            </p>
            <Button
              variant="danger"
              loading={busy === "delete"}
              onClick={() =>
                setPendingDelete({
                  paths: scan.files.map((f) => f.path),
                  bytes: scan.total_bytes,
                })
              }
              icon={<Trash2 aria-hidden="true" className="size-4 shrink-0" />}
            >
              Delete all {scan.files.length} files (
              {formatBytes(scan.total_bytes)})
            </Button>
          </div>
        </>
      ) : null}
      <DialogShell
        open={pendingDelete != null}
        onClose={() => setPendingDelete(null)}
        pending={deleteBusy}
        title="Delete untracked files?"
        description={
          pendingDelete
            ? `${pendingDelete.paths.length} untracked file${pendingDelete.paths.length === 1 ? "" : "s"} · ${formatBytes(pendingDelete.bytes)} will be permanently deleted from your library. This cannot be undone.`
            : undefined
        }
      >
        <div className="space-y-4">
          {pendingDelete && pendingDelete.paths.length > 0 ? (
            <ul className="max-h-44 space-y-1 overflow-y-auto rounded-md border border-border bg-surface2 p-2">
              {pendingDelete.paths.map((path) => {
                const found = scan?.files.find((f) => f.path === path);
                return (
                  <li
                    key={path}
                    className="flex items-center justify-between gap-2 text-xs text-text"
                  >
                    <span className="min-w-0 truncate" title={path}>
                      {basenameOfPath(path)}
                    </span>
                    {found ? (
                      <span className="shrink-0 text-muted tabular-nums">
                        {formatBytes(found.size_bytes)}
                      </span>
                    ) : null}
                  </li>
                );
              })}
            </ul>
          ) : null}
          <div className="flex flex-wrap justify-end gap-2">
            <Button
              variant="secondary"
              disabled={deleteBusy}
              onClick={() => setPendingDelete(null)}
            >
              Cancel
            </Button>
            <Button
              variant="danger"
              loading={deleteBusy}
              disabled={pendingDelete == null}
              onClick={() => {
                const paths = pendingDelete?.paths ?? [];
                setPendingDelete(null);
                void removeFiles(paths);
              }}
              icon={<Trash2 aria-hidden="true" className="size-4 shrink-0" />}
            >
              Delete
            </Button>
          </div>
        </div>
      </DialogShell>
    </div>
  );
}

export function SettingsPage() {
  const navigate = useNavigate();
  const settingsQuery = useSettings();
  const chipsNavRef = useRef<HTMLElement | null>(null);
  const [chipsOverflow, setChipsOverflow] = useState(false);
  const [chipsCanScrollRight, setChipsCanScrollRight] = useState(false);
  useEffect(() => {
    const el = chipsNavRef.current;
    if (!el) return;
    const measure = () => {
      setChipsOverflow(el.scrollWidth > el.clientWidth + 1);
      setChipsCanScrollRight(
        el.scrollLeft < el.scrollWidth - el.clientWidth - 4,
      );
    };
    measure();
    // Late webfont loads change chip widths; re-measure once ready.
    void document.fonts?.ready.then(measure).catch(() => {});
    window.addEventListener("resize", measure);
    return () => window.removeEventListener("resize", measure);
  }, [settingsQuery.isPending]);
  const [limitsError, setLimitsError] = useState<string | null>(null);
  const updateQuery = useUpdateCheck();
  const settings = settingsQuery.data;

  const version =
    settings?.app_version ?? updateQuery.data?.current_version ?? "—";
  const platformText = [
    platformOption(settings?.platform) ?? settings?.platform,
    settings?.arch,
  ]
    .filter(Boolean)
    .join(" · ");
  // Docs links pin to the installed release tag when the build
  // version is a release; dev builds follow main.
  const docsBase = (() => {
    const v = settings?.app_version ?? "";
    return /^v?\d+\.\d+\.\d+/.test(v)
      ? `${REPO_URL}/blob/${v.startsWith("v") ? v : `v${v}`}`
      : `${REPO_URL}/blob/main`;
  })();
  const userGuideUrl = `${docsBase}/docs/user-guide.md`;
  const troubleshootingUrl = `${docsBase}/INSTALL.md#troubleshooting`;
  const logFolder = settings?.log_file
    ? settings.log_file.slice(
        0,
        Math.max(
          settings.log_file.lastIndexOf("/"),
          settings.log_file.lastIndexOf("\\"),
        ),
      ) || "—"
    : "—";
  const releasesUrl = safeHttpsUrl(updateQuery.data?.release_url)?.replace(
    /\/releases\/tag\/.*$/,
    "/releases",
  );
  const platform = platformOption(settings?.platform);
  const reportParams = [
    ...(version && version !== "—"
      ? [`version=${encodeURIComponent(version)}`]
      : []),
    ...(platform ? [`platform=${encodeURIComponent(platform)}`] : []),
  ];
  const reportIssueUrl = `${REPO_URL}/issues/new?template=bug_report.yml${
    reportParams.length ? `&${reportParams.join("&")}` : ""
  }`;

  // Scrollspy for the section rail: the last section whose top has
  // crossed a line 30% down the viewport carries the active state;
  // reaching the page bottom activates the final section. Driven by
  // scroll position (rAF-throttled) instead of an IntersectionObserver
  // band, which fast flings could jump over entirely and which never
  // fired for a short final section at max scroll.
  const [activeSection, setActiveSection] = useState<string>("playback");
  const [barStuck, setBarStuck] = useState(false);
  const activeSectionRef = useRef("playback");
  useEffect(() => {
    if (settingsQuery.isPending) return;
    let raf = 0;
    const update = () => {
      raf = 0;
      setBarStuck(window.scrollY > 4);
      const atBottom =
        window.scrollY + window.innerHeight >=
        document.documentElement.scrollHeight - 2;
      let current = SETTINGS_SECTIONS[SETTINGS_SECTIONS.length - 1].id;
      if (!atBottom) {
        const line = window.scrollY + window.innerHeight * 0.3;
        current = SETTINGS_SECTIONS[0].id;
        for (const { id } of SETTINGS_SECTIONS) {
          const el = document.getElementById(id);
          if (!el) continue;
          const top = el.getBoundingClientRect().top + window.scrollY;
          if (top <= line) current = id;
          else break;
        }
      }
      if (current === activeSectionRef.current) return;
      activeSectionRef.current = current;
      setActiveSection(current);
      // Keep the active mobile chip in view. Instant (not smooth) so
      // the strip tracks manual scrolling without lagging behind it.
      const nav = chipsNavRef.current;
      const stripUl = nav?.querySelector("ul");
      const isStripLayout = stripUl
        ? getComputedStyle(stripUl).flexDirection !== "column"
        : false;
      if (isStripLayout) {
        const chip = nav?.querySelector<HTMLAnchorElement>(
          `a[href="#${current}"]`,
        );
        if (nav && chip) {
          nav.scrollTo({
            left: Math.max(
              0,
              chip.offsetLeft - (nav.clientWidth - chip.clientWidth) / 2,
            ),
          });
        }
      }
    };
    const onScroll = () => {
      if (!raf) raf = window.requestAnimationFrame(update);
    };
    update();
    window.addEventListener("scroll", onScroll, { passive: true });
    window.addEventListener("resize", onScroll);
    return () => {
      window.removeEventListener("scroll", onScroll);
      window.removeEventListener("resize", onScroll);
      if (raf) window.cancelAnimationFrame(raf);
    };
  }, [settingsQuery.isPending]);

  return (
    <div className="@container space-y-6">
      <h1 className="text-lg font-semibold text-text">Settings</h1>

      {settingsQuery.isPending ? (
        <Skeleton className="h-64 w-full" />
      ) : settingsQuery.isError ? (
        <ErrorState
          message={settingsQuery.error.message || "Could not load settings."}
          detail={apiErrorDetail(settingsQuery.error)}
          onRetry={() => void settingsQuery.refetch()}
        />
      ) : (
        <>
        <div className="@min-[52rem]:flex @min-[52rem]:items-start @min-[52rem]:gap-8">
          {/* Stick offset per shell: phone header is static (top-0);
              the sticky desktop strip is 57px incl. border (md+). */}
          <div
            className={`sticky top-0 z-20 -mx-4 mb-6 bg-bg md:top-[57px] @min-[52rem]:top-24 @min-[52rem]:mx-0 @min-[52rem]:mb-0 @min-[52rem]:w-48 @min-[52rem]:shrink-0 @min-[52rem]:bg-transparent ${
              barStuck
                ? "@max-[52rem]:shadow-sticky"
                : ""
            }`}
          >
          <nav
            ref={chipsNavRef}
            aria-label="Settings sections"
            className="overflow-x-auto bg-bg py-2 @min-[52rem]:overflow-visible @min-[52rem]:bg-transparent @min-[52rem]:px-0 @min-[52rem]:py-0"
            onScroll={(event) => {
              const el = event.currentTarget;
              setChipsCanScrollRight(
                el.scrollLeft < el.scrollWidth - el.clientWidth - 4,
              );
            }}
          >
            <ul className="flex w-max gap-1 px-4 @min-[52rem]:w-full @min-[52rem]:flex-col @min-[52rem]:px-0">
              {SETTINGS_SECTIONS.map((section) => {
                const active = activeSection === section.id;
                return (
                  <li key={section.id} className="shrink-0">
                    <a
                      href={`#${section.id}`}
                      aria-current={active ? "true" : undefined}
                      onClick={(event) => {
                        // Glide to the section instead of the anchor's
                        // instant jump; hash still updates for deep links.
                        event.preventDefault();
                        setActiveSection(section.id);
                        activeSectionRef.current = section.id;
                        const nav = chipsNavRef.current;
                        if (nav) {
                          nav.scrollTo({
                            behavior: settingsScrollBehavior(),
                            left: Math.max(
                              0,
                              event.currentTarget.offsetLeft -
                                (nav.clientWidth -
                                  event.currentTarget.clientWidth) /
                                  2,
                            ),
                          });
                        }
                        document
                          .getElementById(section.id)
                          ?.scrollIntoView({
                            behavior: settingsScrollBehavior(),
                            block: "start",
                          });
                        navigate(`#${section.id}`, { replace: true });
                      }}
                      className={`relative flex min-h-11 items-center justify-center @min-[52rem]:justify-start rounded-full px-2.5 text-sm whitespace-nowrap transition-[color,transform] duration-[var(--dur-hover)] ease-[var(--ease-standard)] active:scale-[0.96] motion-reduce:active:scale-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text sm:px-3 @min-[52rem]:rounded-none @min-[52rem]:border-l-2 @min-[52rem]:pl-3 ${
                        active
                          ? "font-medium text-accent-text @min-[52rem]:border-accent-text @min-[52rem]:bg-transparent"
                          : "text-muted hover:text-text @min-[52rem]:border-transparent"
                      }`}
                    >
                      {active ? (
                        <motion.span
                          aria-hidden="true"
                          layoutId="settings-chip-thumb"
                          transition={SPRING.thumb}
                          initial={false}
                          className="absolute inset-0 hidden rounded-full bg-surface2 @max-[52rem]:block"
                        />
                      ) : null}
                      <span className="relative z-10">{section.label}</span>
                    </a>
                  </li>
                );
              })}
            </ul>
          </nav>
          {chipsOverflow && chipsCanScrollRight ? (
            <div
              aria-hidden="true"
              className="pointer-events-none absolute inset-y-0 right-0 w-7 bg-gradient-to-l from-bg to-transparent @max-[52rem]:block hidden"
            />
          ) : null}
          </div>
          <div className="min-w-0 max-w-[45rem] flex-1 space-y-10">
          <section id="playback" aria-label="Playback settings" className="scroll-mt-32 space-y-3 @max-[52rem]:rounded-lg @max-[52rem]:border @max-[52rem]:border-border @max-[52rem]:bg-surface @max-[52rem]:p-4 @min-[52rem]:border-t @min-[52rem]:border-border @min-[52rem]:pt-8 @min-[52rem]:first:border-t-0 @min-[52rem]:first:pt-0 @min-[52rem]:scroll-mt-24">
            <h2 className="text-section font-semibold text-text">Videos and playback</h2>
            <PlayerPanel />
          </section>

          <section id="library" aria-label="Library settings" className="scroll-mt-32 space-y-3 @max-[52rem]:rounded-lg @max-[52rem]:border @max-[52rem]:border-border @max-[52rem]:bg-surface @max-[52rem]:p-4 @min-[52rem]:border-t @min-[52rem]:border-border @min-[52rem]:pt-8 @min-[52rem]:first:border-t-0 @min-[52rem]:first:pt-0 @min-[52rem]:scroll-mt-24">
            <h2 className="text-section font-semibold text-text">Where downloads are saved</h2>
            <LibraryPanel />
          </section>

          <section id="languages" aria-label="Language preferences" className="scroll-mt-32 space-y-6 @max-[52rem]:rounded-lg @max-[52rem]:border @max-[52rem]:border-border @max-[52rem]:bg-surface @max-[52rem]:p-4 @min-[52rem]:border-t @min-[52rem]:border-border @min-[52rem]:pt-8 @min-[52rem]:first:border-t-0 @min-[52rem]:first:pt-0 @min-[52rem]:scroll-mt-24">
            <h2 className="text-section font-semibold text-text">Languages</h2>
            <div className="space-y-3">
              <h3 className="text-sm font-semibold text-text">Audio language</h3>
              <AudioLanguagePanel />
            </div>
            <div className="space-y-3">
              <h3 className="text-sm font-semibold text-text">Subtitle language</h3>
              <SubtitleLanguagePanel />
            </div>
          </section>

          <section id="downloads" aria-label="Download limits" className="scroll-mt-32 space-y-3 @max-[52rem]:rounded-lg @max-[52rem]:border @max-[52rem]:border-border @max-[52rem]:bg-surface @max-[52rem]:p-4 @min-[52rem]:border-t @min-[52rem]:border-border @min-[52rem]:pt-8 @min-[52rem]:first:border-t-0 @min-[52rem]:first:pt-0 @min-[52rem]:scroll-mt-24">
            <h2 className="text-section font-semibold text-text">Download speed</h2>
            {limitsError ? (
              <p role="alert" className="text-sm text-danger">
                {limitsError}
              </p>
            ) : null}
            <LimitsPanel onError={setLimitsError} compact />
          </section>

          <section id="appearance" aria-label="Appearance settings" className="scroll-mt-32 space-y-3 @max-[52rem]:rounded-lg @max-[52rem]:border @max-[52rem]:border-border @max-[52rem]:bg-surface @max-[52rem]:p-4 @min-[52rem]:border-t @min-[52rem]:border-border @min-[52rem]:pt-8 @min-[52rem]:first:border-t-0 @min-[52rem]:first:pt-0 @min-[52rem]:scroll-mt-24">
            <h2 className="text-section font-semibold text-text">Appearance</h2>
            <AppearancePanel />
          </section>

          <section id="updates" aria-label="Update settings" className="scroll-mt-32 space-y-3 @max-[52rem]:rounded-lg @max-[52rem]:border @max-[52rem]:border-border @max-[52rem]:bg-surface @max-[52rem]:p-4 @min-[52rem]:border-t @min-[52rem]:border-border @min-[52rem]:pt-8 @min-[52rem]:first:border-t-0 @min-[52rem]:first:pt-0 @min-[52rem]:scroll-mt-24">
            <h2 className="text-section font-semibold text-text">Updates</h2>
            <UpdatePanel />
          </section>

          <section id="advanced" aria-label="Advanced and support" className="scroll-mt-32 space-y-8 @max-[52rem]:rounded-lg @max-[52rem]:border @max-[52rem]:border-border @max-[52rem]:bg-surface @max-[52rem]:p-4 @min-[52rem]:border-t @min-[52rem]:border-border @min-[52rem]:pt-8 @min-[52rem]:first:border-t-0 @min-[52rem]:first:pt-0 @min-[52rem]:scroll-mt-24">
            <h2 className="text-section font-semibold text-text">Advanced &amp; support</h2>

            <div className="space-y-3">
              <h3 className="text-sm font-semibold text-text">
                Movie and TV details (optional)
              </h3>
              <p className="text-sm text-muted">
                Richer descriptions and artwork from TMDB. CircleFlix works
                fine without a key.
              </p>
              <TmdbPanel />
            </div>

            <div className="space-y-3">
              <h3 className="text-sm font-semibold text-text">
                Files CircleFlix doesn&apos;t recognize
              </h3>
              <OrphanFilesPanel />
            </div>

            <div className="space-y-4">
              <h3 className="text-sm font-semibold text-text">About</h3>
              <dl className="space-y-3">
                <AboutRow label="Version" value={version} />
                <AboutRow label="Platform" value={platformText || "—"} />
              </dl>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  variant="ghost"
                  size="sm"
                  href={userGuideUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-accent-text hover:text-accent-text"
                >
                  User guide
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  href={troubleshootingUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-accent-text hover:text-accent-text"
                >
                  Troubleshooting
                </Button>
                {releasesUrl ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    href={releasesUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="text-accent-text hover:text-accent-text"
                  >
                    View releases
                  </Button>
                ) : null}
                <Button
                  variant="ghost"
                  size="sm"
                  href={reportIssueUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-accent-text hover:text-accent-text"
                >
                  Report an issue
                </Button>
              </div>
              <p className="text-meta text-muted">
                Opens GitHub in your browser. Nothing is sent
                automatically, and no paths or settings are attached.
              </p>
              <div className="flex items-center justify-between gap-3 border-t border-border pt-3">
                <p className="text-sm text-text">Keyboard shortcuts</p>
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={() =>
                    window.dispatchEvent(new Event("circleflix:shortcuts"))
                  }
                >
                  View shortcuts
                </Button>
              </div>
              <details>
                <summary className="inline-flex min-h-11 cursor-pointer items-center text-sm font-medium text-accent-text hover:underline focus-visible:outline-2 focus-visible:outline-accent-text">
                  App data locations
                </summary>
                <dl className="mt-3 space-y-3 border-t border-border pt-3">
                  <AboutRow label="Config directory" value={settings?.config_dir ?? "—"} mono />
                  <AboutRow label="State directory" value={settings?.state_dir ?? "—"} mono />
                  <AboutRow label="Database" value={settings?.db_path ?? "—"} mono />
                  <AboutRow label="Logs" value={logFolder} mono />
                </dl>
              </details>
              <div className="border-t border-border pt-3">
                <a
                  href={SECURITY_ADVISORY_URL}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex min-h-11 items-center text-xs font-medium text-accent-text hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
                >
                  Report a vulnerability privately
                </a>
                <p className="text-xs text-muted">
                  Opens a private GitHub advisory form.
                </p>
              </div>
            </div>
          </section>
          </div>
        </div>
        </>
      )}
    </div>
  );
}
