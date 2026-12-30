import {
  Download,
  EyeOff,
  FolderOpen,
  HardDriveDownload,
  Home,
  PanelLeft,
  Plus,
  RefreshCw,
  Settings,
  Upload,
  X,
  type LucideIcon,
} from "lucide-react";
import { AnimatePresence, motion, usePresence } from "motion/react";
import {
  Activity,
  useCallback,
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";

import { LogoMark, Wordmark } from "./components/Wordmark";
import {
  Link,
  NavLink,
  Outlet,
  ScrollRestoration,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";

import { findFocusTarget, focusSignature } from "./lib/focusRestore";
import { historyEntryVisited, shouldRedirectToWelcome } from "./lib/welcomeGuard";
import { HomePage } from "./pages/HomePage";

import {
  useInstallUpdate,
  useLibraryMigration,
  useRestartServer,
  useSettings,
  useSystemStatus,
  useUpdateCheck,
  useUpdateInstallStatus,
} from "./api/hooks";
import { scheduleUserPrefsSync } from "./api/prefsSync";
import { safeHttpsUrl } from "./lib/format";
import { LiveJobsProvider, useLiveJobs } from "./api/liveJobs";
import { PlaybackLiveProvider } from "./api/livePlayback";
import { Button } from "./components/Button";
import { GlobalSearch } from "./components/GlobalSearch";
import { Tooltip as TooltipPrimitive } from "radix-ui";

import { ShortcutsDialog } from "./components/ShortcutsDialog";
import { ToastProvider } from "./components/Toast";
import { DUR, EASE } from "./lib/motion";
import { ThemeToggle } from "./components/ThemeToggle";
import { ThemeProvider } from "./lib/useTheme";

interface NavItem {
  to: string;
  label: string;
  icon: LucideIcon;
  end?: boolean;
}

const BOTTOM_ITEMS: NavItem[] = [
  { to: "/", label: "Home", icon: Home, end: true },
  { to: "/browse", label: "Browse", icon: FolderOpen },
  { to: "/add", label: "Add", icon: Plus },
  { to: "/downloads", label: "Downloads", icon: Download },
  { to: "/settings", label: "Settings", icon: Settings },
];

function MobileBottomNav() {
  const location = useLocation();
  // Title pages belong to the library section: Home carries the accent
  // there (mirrors the desktop sidebar rule; audit G13).
  const inLibrary =
    location.pathname === "/" || location.pathname.startsWith("/title/");
  const { activeCount } = useLiveJobs();
  const badgeLabel = activeCount > 9 ? "9+" : String(activeCount);

  return (
    <nav
      aria-label="Mobile"
      className="fixed inset-x-0 bottom-0 z-40 border-t border-border bg-surface md:hidden"
      style={{ paddingBottom: "env(safe-area-inset-bottom)" }}
    >
      <ul className="mx-auto grid h-16 max-w-xl grid-cols-5 items-stretch px-1">
        {BOTTOM_ITEMS.map((item) => {
          const Icon = item.icon;
          const isAdd = item.to === "/add";
          const isDownloads = item.to === "/downloads";
          const isBrowse = item.to === "/browse";
          return (
            <li key={item.to} className="min-w-0">
              <NavLink
                to={item.to}
                end={item.end}
                aria-label={
                  isDownloads && activeCount > 0
                    ? `Downloads, ${activeCount} active`
                    : isBrowse
                      ? "Browse archive"
                      : item.label
                }
                title={item.label}
                className={({ isActive }) => {
                  const active =
                    item.to === "/" ? inLibrary : isActive;
                  return `relative flex h-full min-w-0 flex-col items-center justify-center gap-0.5 px-1 transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text ${
                    active ? "text-accent-text" : "text-muted hover:text-text"
                  }`;
                }}
              >
                {({ isActive }) => {
                  const active =
                    item.to === "/" ? inLibrary : isActive;
                  if (isAdd) {
                    return (
                      <>
                        <span
                          aria-hidden="true"
                          className="absolute top-0 left-1/2 flex size-12 -translate-x-1/2 -translate-y-3 items-center justify-center rounded-full bg-accent text-on-accent shadow-lg"
                        >
                          <Icon aria-hidden="true" className="size-6" />
                        </span>
                        <span className="absolute bottom-1 left-1/2 -translate-x-1/2 text-[10px] leading-tight whitespace-nowrap">
                          {item.label}
                        </span>
                      </>
                    );
                  }
                  return (
                    <>
                      <span className="relative inline-flex">
                        <Icon
                          aria-hidden="true"
                          className="size-5"
                          fill={active ? "currentColor" : "none"}
                        />
                        {isDownloads && activeCount > 0 ? (
                          <span
                            aria-hidden="true"
                            className="absolute -top-1.5 -right-2.5 flex h-4 min-w-4 items-center justify-center rounded-full bg-accent px-1 text-[9px] leading-none font-semibold text-on-accent"
                          >
                            {badgeLabel}
                          </span>
                        ) : null}
                      </span>
                      <span className="max-w-full truncate text-[10px] leading-tight">
                        {item.label}
                      </span>
                    </>
                  );
                }}
              </NavLink>
            </li>
          );
        })}
      </ul>
    </nav>
  );
}


/**
 * Restart-required strip: settings saves that only apply after a
 * process restart (player, library path, TMDB key) surface here with
 * a working Restart button — the web UI must offer the restart itself
 * instead of telling the user to find a terminal/tray.
 */
function RestartBanner() {
  const statusQuery = useSystemStatus();
  const restart = useRestartServer();
  const [restarting, setRestarting] = useState(false);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    if (!restarting) return;
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout>;
    const started = Date.now();
    const tick = async () => {
      try {
        const res = await fetch("/api/health");
        if (res.ok && !cancelled) {
          window.location.reload();
          return;
        }
      } catch {
        // Still down; keep polling within the bound.
      }
      if (cancelled) return;
      if (Date.now() - started > 30000) {
        setFailed(true);
        setRestarting(false);
        return;
      }
      timer = setTimeout(tick, 1000);
    };
    timer = setTimeout(tick, 800);
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [restarting]);

  if (!statusQuery.data?.restart_required) return null;
  const available = statusQuery.data.restart_available;
  return (
    <div className="border-b border-accent-text/40 bg-surface2">
      <div className="mx-auto flex max-w-6xl flex-wrap items-center gap-3 px-4 py-2">
        <p className="min-w-0 flex-1 text-sm break-words text-text">
          Settings saved — restart CircleFlix to apply them.
          {failed ? (
            <span className="text-danger">
              {" "}
              The server did not come back — reload the page in a moment.
            </span>
          ) : null}
        </p>
        <Button
          variant="primary"
          size="sm"
          loading={restarting || restart.isPending}
          disabled={restarting || restart.isPending || !available}
          onClick={() =>
            restart.mutate(undefined, {
              onSuccess: () => setRestarting(true),
              onError: () => setFailed(true),
            })
          }
          icon={<RefreshCw aria-hidden="true" className="size-4 shrink-0" />}
        >
          {restarting ? "Restarting…" : "Restart now"}
        </Button>
        {!available ? (
          <p className="text-xs text-muted">
            Restart is not available from the web UI in this run mode.
          </p>
        ) : null}
      </div>
    </div>
  );
}

/**
 * Library-move strip: while a planned move is pending or running, show
 * it on every page (the Downloads card carries detail and cancel).
 */
/**
 * Downgrade read-only strip: the database was upgraded by a newer
 * CircleFlix than this binary, so the server opened it read-only.
 * Browsing works; every write is refused server-side.
 */
function DatabaseReadOnlyBanner() {
  const statusQuery = useSystemStatus();
  if (!statusQuery.data?.db_read_only) return null;
  return (
    <div className="border-b border-accent-text/40 bg-surface2">
      <div className="mx-auto flex max-w-6xl flex-wrap items-center gap-3 px-4 py-2">
        <p className="min-w-0 flex-1 text-sm break-words text-text">
          This library was upgraded by a newer CircleFlix — you&apos;re
          browsing read-only. Update CircleFlix to make changes.
        </p>
      </div>
    </div>
  );
}

function MigrationBanner() {
  const migration = useLibraryMigration();
  const status = migration.data;
  if (!status || (status.state !== "pending" && status.state !== "running")) {
    return null;
  }
  const pct =
    status.total > 0 ? Math.round((status.done / status.total) * 100) : 0;
  return (
    <div className="border-b border-border bg-surface2">
      <div className="mx-auto flex max-w-6xl flex-wrap items-center gap-3 px-4 py-2">
        <p className="min-w-0 flex-1 text-sm break-words text-text">
          {status.state === "pending" ? (
            <>
              Library files will move to the new location after restart.{" "}
              <span className="text-muted">
                Progress will appear on the Downloads page.
              </span>
            </>
          ) : (
            <>
              Moving your library… {status.done}/{status.total} files
              {pct > 0 ? ` (${pct}%)` : ""}
              {status.current ? (
                <>
                  <br />
                  <span className="font-mono text-xs text-muted">{status.current}</span>
                </>
              ) : null}
            </>
          )}
        </p>
        <Link
          to="/downloads"
          className="shrink-0 text-sm font-medium text-accent-text outline-none hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
        >
          View progress
        </Link>
      </div>
    </div>
  );
}

const UPDATE_SNOOZE_MS = 7 * 24 * 60 * 60 * 1000;

function UpdateBanner() {
  const updateQuery = useUpdateCheck();
  const settingsQuery = useSettings();
  const installUpdate = useInstallUpdate();
  const [snoozed, setSnoozed] = useState(false);
  const [installStarted, setInstallStarted] = useState(false);
  const installStatus = useUpdateInstallStatus(installStarted);
  const data = updateQuery.data;
  const latest = data?.latest_version ?? null;
  const isLinux = (settingsQuery.data?.platform ?? "").toLowerCase().includes("linux");
  // Server-computed eligibility (Linux script install or Windows
  // Setup install); the platform check only papers over payloads
  // cached from a pre-can_install server during a rolling restart.
  const canInstall = data?.can_install ?? isLinux;
  const status = installStatus.data;
  const statusState = status?.state ?? null;

  useEffect(() => {
    setSnoozed(false);
    setInstallStarted(false);
  }, [latest]);

  useEffect(() => {
    if (installStarted) {
      void installStatus.refetch();
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [installStarted]);

  useEffect(() => {
    if (statusState === "failed") {
      setInstallStarted(false);
    }
  }, [statusState]);

  if (!data?.update_available || !latest) return null;
  let hidden = false;
  try {
    // Legacy permanent dismiss (pre-snooze builds) still hides.
    if (window.localStorage.getItem(`circleflix-dismissed-update=${latest}`) === "1") {
      hidden = true;
    }
    const snoozedAt = Number(
      window.localStorage.getItem(`circleflix-snoozed-update=${latest}`),
    );
    if (
      Number.isFinite(snoozedAt) &&
      snoozedAt > 0 &&
      Date.now() - snoozedAt < UPDATE_SNOOZE_MS
    ) {
      hidden = true;
    }
  } catch {
    hidden = false;
  }
  if (snoozed || hidden) return null;

  const handleSnooze = () => {
    try {
      window.localStorage.setItem(
        `circleflix-snoozed-update=${latest}`,
        String(Date.now()),
      );
      scheduleUserPrefsSync();
    } catch {
      // Storage unavailable: in-memory snooze still applies this session.
    }
    setSnoozed(true);
  };

  const busy = installUpdate.isPending || installStarted;
  const terminal = statusState === "restarting" || statusState === "launched";
  const failed =
    statusState === "failed" || (installUpdate.isError && !installStarted);

  const installLabel = (): string => {
    if (statusState === "downloading") {
      if (status && status.percent >= 0) {
        return `Downloading update… ${status.percent}%`;
      }
      if (status) {
        return `Downloading update… ${Math.round(status.downloaded_bytes / 1048576)} MiB`;
      }
      return "Downloading update…";
    }
    if (statusState === "installing") return "Installing…";
    if (busy) return "Downloading update…";
    return "Download update";
  };

  return (
    <div className="border-b border-border bg-surface2">
      <div className="mx-auto flex max-w-6xl flex-wrap items-center gap-3 px-4 py-2">
        <p className="min-w-0 flex-1 truncate text-sm text-text">
          CircleFlix {latest} available{" "}
          <span className="text-muted">(you have {data.current_version})</span>
        </p>
        {canInstall && terminal ? (
          <span className="shrink-0 text-sm text-muted">
            {statusState === "launched"
              ? `Updating to ${latest} — the installer will finish the update…`
              : `Updating to ${latest} — the app will restart…`}
          </span>
        ) : canInstall ? (
          <Button
            variant="primary"
            size="sm"
            loading={installUpdate.isPending}
            disabled={busy}
            onClick={() => {
              installUpdate.mutate(undefined, {
                onSuccess: () => setInstallStarted(true),
                onError: () => setInstallStarted(false),
              });
            }}
            className="shrink-0"
          >
            {installLabel()}
          </Button>
        ) : null}
        {!terminal && safeHttpsUrl(data.release_url) ? (
          <Button
            variant="ghost"
            size="sm"
            href={safeHttpsUrl(data.release_url)!}
            target="_blank"
            rel="noopener noreferrer"
            className="shrink-0 text-accent-text hover:bg-accent/10 hover:text-accent-text"
          >
            View release
          </Button>
        ) : null}
        {failed && !busy ? (
          <span className="shrink-0 text-sm text-danger">
            Update failed — the current version is unchanged.
          </span>
        ) : null}
        <Button
          variant="ghost"
          size="sm"
          onClick={handleSnooze}
          aria-label="Remind me later"
          title="Remind me later"
          className="min-w-11 shrink-0 px-2"
          icon={<X aria-hidden="true" className="size-5" />}
        />
      </div>
    </div>
  );
}

interface SidebarLinkProps {
  to: string;
  label: string;
  icon: LucideIcon;
  active: boolean;
  badgeCount?: number;
  sub?: boolean;
}

function SidebarLink({
  to,
  label,
  icon: Icon,
  active,
  badgeCount = 0,
  sub = false,
}: SidebarLinkProps) {
  return (
    <Link
      to={to}
      aria-label={badgeCount > 0 ? `${label}, ${badgeCount} active` : label}
      aria-current={active ? "page" : undefined}
      title={label}
      className={`flex min-h-11 items-center gap-3 rounded-md px-3 font-medium transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text ${
        sub ? "pl-4 text-[13px]" : "text-sm"
      } ${active ? "bg-surface2 text-accent-text" : "text-muted hover:bg-surface2 hover:text-text"}`}
    >
      <Icon aria-hidden="true" className="size-5 shrink-0" />
      <span className="min-w-0 truncate">{label}</span>
      {badgeCount > 0 ? (
        <span
          key={badgeCount}
          aria-hidden="true"
          className="cf-badge-in ml-auto flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full bg-accent px-1 text-[9px] leading-none font-semibold text-on-accent"
        >
          {badgeCount > 9 ? "9+" : badgeCount}
        </span>
      ) : null}
    </Link>
  );
}

function useLibraryViewActive() {
  const location = useLocation();
  const filter = new URLSearchParams(location.search).get("filter");
  const onHome = location.pathname === "/";
  return {
    // The lit item names the page actually shown (audit H-3): Home
    // owns the bare home route, the Library smart-views own their
    // ?filter= states, and title pages light nothing.
    home: onHome && (filter === null || filter === "" || filter === "home"),
    all: onHome && filter === "all",
    downloaded: onHome && filter === "downloaded",
    unwatched: onHome && filter === "unwatched",
  };
}

function SidebarWideContent({
  onCollapse,
  collapsed,
}: {
  onCollapse: () => void;
  collapsed: boolean;
}) {
  const location = useLocation();
  const { activeCount } = useLiveJobs();
  const view = useLibraryViewActive();

  return (
    <>
      <div className="px-4 pt-4 pb-2">
        <Link
          to="/"
          className="flex items-center gap-2.5 text-base font-semibold tracking-tight text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
        >
          <Wordmark />
        </Link>
      </div>
      <nav aria-label="Primary" className="flex-1 overflow-y-auto px-3 pb-3">
        <ul className="space-y-1">
          <li>
            <p className="px-3 pt-1 pb-1 text-xs font-medium text-muted">
              Watch
            </p>
          </li>
          <li>
            <SidebarLink to="/" label="Home" icon={Home} active={view.home} />
          </li>
          <li>
            <p className="px-3 pt-4 pb-1 text-xs font-medium text-muted">
              Library
            </p>
          </li>
          <li>
            <SidebarLink
              to="/?filter=downloaded"
              label="On disk"
              icon={HardDriveDownload}
              active={view.downloaded}
              sub
            />
          </li>
          <li>
            <SidebarLink
              to="/?filter=unwatched"
              label="Unwatched"
              icon={EyeOff}
              active={view.unwatched}
              sub
            />
          </li>
          <li>
            <p className="px-3 pt-4 pb-1 text-xs font-medium text-muted">
              Manage
            </p>
          </li>
          <li>
            <SidebarLink
              to="/downloads"
              label="Downloads"
              icon={Download}
              active={location.pathname.startsWith("/downloads")}
              badgeCount={activeCount}
            />
          </li>
          <li>
            <SidebarLink
              to="/browse"
              label="Browse archive"
              icon={FolderOpen}
              active={location.pathname.startsWith("/browse")}
            />
          </li>
          <li>
            <SidebarLink
              to="/import"
              label="Import"
              icon={Upload}
              active={location.pathname.startsWith("/import")}
            />
          </li>
        </ul>
        <div className="pt-4">
          <Button
            variant="secondary"
            to="/add"
            icon={<Plus aria-hidden="true" className="size-4" />}
            className="w-full"
          >
            Add title
          </Button>
        </div>
      </nav>
      <div className="border-t border-border px-3 py-3">
        <ThemeToggle variant="wide" />
        <Button
          variant="ghost"
          size="sm"
          onClick={onCollapse}
          aria-expanded={true}
          icon={
            <span
              aria-hidden="true"
              className={`inline-flex transition-transform duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] ${
                collapsed ? "rotate-180" : ""
              }`}
            >
              <PanelLeft aria-hidden="true" className="size-5 shrink-0" />
            </span>
          }
          className="mt-1 min-h-11 w-full justify-start px-3 text-muted hover:text-text sm:min-h-11"
        >
          Collapse sidebar
        </Button>
        <div className="mt-1">
          <SidebarLink
            to="/settings"
            label="Settings"
            icon={Settings}
            active={location.pathname.startsWith("/settings")}
          />
        </div>
      </div>
    </>
  );
}

function RailLink({ to, label, icon: Icon, active, badgeCount = 0 }: SidebarLinkProps) {
  return (
    <TooltipPrimitive.Root>
      <TooltipPrimitive.Trigger asChild>
        <Link
          to={to}
          aria-label={badgeCount > 0 ? `${label}, ${badgeCount} active` : label}
          aria-current={active ? "page" : undefined}
          className={`relative flex min-h-11 min-w-11 items-center justify-center rounded-md transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text ${
            active ? "bg-surface2 text-accent-text" : "text-muted hover:bg-surface2 hover:text-text"
          }`}
        >
          <Icon aria-hidden="true" className="size-5" />
          {badgeCount > 0 ? (
            <span
              key={badgeCount}
              aria-hidden="true"
              className="cf-badge-in absolute top-0.5 right-0.5 flex h-4 min-w-4 items-center justify-center rounded-full bg-accent px-1 text-[11px] leading-none font-semibold text-on-accent"
            >
              {badgeCount > 9 ? "9+" : badgeCount}
            </span>
          ) : null}
        </Link>
      </TooltipPrimitive.Trigger>
      <TooltipPrimitive.Portal>
        <TooltipPrimitive.Content
          side="right"
          sideOffset={6}
          className="cf-menu-content z-[var(--z-toast)] rounded-md border border-border bg-surface2 px-2 py-1 text-meta text-text shadow-menu"
        >
          {label}
        </TooltipPrimitive.Content>
      </TooltipPrimitive.Portal>
    </TooltipPrimitive.Root>
  );
}

function SidebarRailContent({ onExpand }: { onExpand?: () => void }) {
  const location = useLocation();
  const { activeCount } = useLiveJobs();
  const view = useLibraryViewActive();

  return (
    <>
      <Link
        to="/"
        aria-label="Home"
        title="Home"
        className="mb-3 flex size-10 items-center justify-center rounded-md focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
      >
        <LogoMark className="size-9" />
      </Link>
      <nav aria-label="Primary" className="flex w-full flex-col items-center gap-1">
        <RailLink to="/" label="Home" icon={Home} active={view.home} />
        <RailLink
          to="/?filter=downloaded"
          label="On disk"
          icon={HardDriveDownload}
          active={view.downloaded}
        />
        <RailLink to="/?filter=unwatched" label="Unwatched" icon={EyeOff} active={view.unwatched} />
        <RailLink
          to="/downloads"
          label="Downloads"
          icon={Download}
          active={location.pathname.startsWith("/downloads")}
          badgeCount={activeCount}
        />
        <RailLink
          to="/browse"
          label="Browse archive"
          icon={FolderOpen}
          active={location.pathname.startsWith("/browse")}
        />
        <RailLink
          to="/import"
          label="Import"
          icon={Upload}
          active={location.pathname.startsWith("/import")}
        />
        <Button
          variant="secondary"
          size="sm"
          to="/add"
          aria-label="Add title"
          title="Add title"
          icon={<Plus aria-hidden="true" className="size-4" />}
          className="mt-2 min-h-11 w-11 px-0 sm:min-h-11"
        />
      </nav>
      <div className="mt-auto flex w-full flex-col items-center gap-1">
        <ThemeToggle variant="rail" />
        {onExpand ? (
          <Button
            variant="ghost"
            size="sm"
            onClick={onExpand}
            aria-label="Expand sidebar"
            aria-expanded={false}
            title="Expand sidebar"
            icon={
              <span
                aria-hidden="true"
                className="inline-flex rotate-180 transition-transform duration-[var(--dur-enter)] ease-[var(--ease-expo-out)]"
              >
                <PanelLeft aria-hidden="true" className="size-5 shrink-0" />
              </span>
            }
            className="min-h-11 w-11 px-0 sm:min-h-11"
          />
        ) : null}
        <RailLink
          to="/settings"
          label="Settings"
          icon={Settings}
          active={location.pathname.startsWith("/settings")}
        />
      </div>
    </>
  );
}

// One persistent aside across wide/rail/collapsed modes so the width
// transition actually glides (content swaps inside the moving container).
function Sidebar({
  rail,
  onCollapse,
  onExpand,
}: {
  rail: boolean;
  onCollapse?: () => void;
  onExpand?: () => void;
}) {
  return (
    <aside
      data-collapsed={String(rail)}
      className={`fixed inset-y-0 left-0 z-40 flex flex-col overflow-hidden border-r border-border bg-surface transition-[width] duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] ${
        rail ? "w-[4.5rem]" : "w-60"
      }`}
    >
      <div
        className="sb-layer sb-wide absolute inset-0 flex flex-col"
        aria-hidden={rail ? true : undefined}
        inert={rail}
      >
        <SidebarWideContent onCollapse={onCollapse ?? (() => {})} collapsed={rail} />
      </div>
      <div
        className="sb-layer sb-rail absolute inset-0 flex flex-col items-center gap-1 px-3 py-3"
        aria-hidden={!rail ? true : undefined}
        inert={!rail}
      >
        <SidebarRailContent onExpand={onExpand} />
      </div>
    </aside>
  );
}

// Slim desktop strip: contextual page label left, the single GlobalSearch
// right. Label is plain text (the page H1 stays the heading).
const SETTINGS_SECTION_LABELS: Record<string, string> = {
  playback: "Playback",
  library: "Library",
  languages: "Languages",
  downloads: "Downloads",
  appearance: "Appearance",
  updates: "Updates",
  advanced: "Advanced",
  about: "About",
};

/**
 * Context label for the strip/mobile header — never a verbatim copy of
 * the page H1 (B3G-14). Returns null when the route has no context
 * beyond its heading (the strip then shows search only).
 */
function pageLabel(
  pathname: string,
  search: string,
  hash: string,
): string | null {
  if (/^\/title\/\d+/.test(pathname)) return null;
  if (pathname === "/") {
    const filter = new URLSearchParams(search).get("filter");
    return filter === "downloaded"
      ? "Library · On disk"
      : filter === "unwatched"
        ? "Library · Unwatched"
        : null;
  }
  if (pathname.startsWith("/downloads")) return null;
  if (pathname.startsWith("/browse")) {
    const url = new URLSearchParams(search).get("url") ?? "";
    const last = url.split("/").filter(Boolean).pop();
    if (!last) return null;
    let decoded = last;
    try {
      decoded = decodeURIComponent(last);
    } catch {
      // Keep the raw segment when it is not valid percent-encoding.
    }
    return `Browse · ${decoded}`;
  }
  if (pathname.startsWith("/import")) return "Import";
  if (pathname.startsWith("/add")) {
    return new URLSearchParams(search).get("tab") === "url"
      ? "Paste a folder URL"
      : null;
  }
  if (pathname.startsWith("/settings")) {
    const section = SETTINGS_SECTION_LABELS[hash.replace(/^#/, "")];
    return section ? `Settings · ${section}` : null;
  }
  if (pathname.startsWith("/play/")) return "Now playing";
  if (pathname === "/welcome") return null;
  return "Not found";
}

/** Mobile header page label: same map as the desktop strip. */
function MobilePageLabel() {
  const location = useLocation();
  const label = pageLabel(location.pathname, location.search, location.hash);
  if (!label) return null;
  return (
    <span
      className="min-w-0 truncate text-xs text-muted"
      title={label}
    >
      · {label}
    </span>
  );
}

function DesktopHeaderStrip() {
  const location = useLocation();
  const label = pageLabel(location.pathname, location.search, location.hash);

  return (
    <div className="sticky top-0 z-30 flex h-14 items-center gap-4 border-b border-border bg-surface px-4">
      {label ? (
        <span
          className="min-w-0 flex-1 truncate text-sm font-medium text-text"
          title={label}
        >
          {label}
        </span>
      ) : null}
      <div className="ml-auto w-full max-w-md shrink-0">
        <GlobalSearch />
      </div>
    </div>
  );
}

/**
 * Route page shell (design spec §4): the entering page defines
 * height while the exiting page is taken out of flow (absolute).
 * Grid <-> Title keeps the sync crossfade so both endpoints exist
 * for the shared-element poster morph; all other routes swap
 * instantly (enter fade only) so text pages never double-expose.
 * Reduced motion collapses transforms via the root MotionConfig.
 */
function PageShell({
  children,
  navType,
  navFlagRef,
}: {
  children: ReactNode;
  navType: string;
  navFlagRef: { current: boolean };
}) {
  const [isPresent, safeToRemove] = usePresence();
  const { pathname } = useLocation();
  // Route change moves keyboard/SR focus to the main landmark and
  // resets scroll, so the next Tab starts at the new page instead of
  // the (possibly unmounted) trigger. Back/Forward (POP) is the
  // exception: ScrollRestoration owns the scroll position, and we
  // return focus to the element the user left from (signature saved
  // into this entry's history.state on focusin) instead of main.
  const shellRef = useRef<HTMLDivElement | null>(null);
  const navTypeAtMount = useRef(navType);
  // A cfFocus signature in this entry's state means the user was
  // here before and left focus somewhere: a traversal return, not
  // a fresh push (new entries carry no cfFocus). Combined with
  // the popstate flag this is race-free, unlike reading the
  // router's navigation type at mount.
  const entryVisited = useRef(
    typeof (history.state as { cfFocus?: unknown } | null)?.cfFocus ===
      "string",
  );
  const popAtMount = useRef(
    navTypeAtMount.current === "POP" ||
      entryVisited.current ||
      navFlagRef.current,
  );
  useEffect(() => {
    const shell = shellRef.current;
    const focusMain = () => {
      const main = shell?.closest("main");
      if (main instanceof HTMLElement) {
        main.focus({ preventScroll: true });
      }
    };
    if (popAtMount.current) {
      navFlagRef.current = false;
      const saved = (history.state as { cfFocus?: unknown } | null)?.cfFocus;
      const tryRestore = (): boolean => {
        if (typeof saved !== "string") return false;
        const target = findFocusTarget(document, saved);
        if (target && shell?.contains(target)) {
          target.focus({ preventScroll: true });
          return document.activeElement === target;
        }
        return false;
      };
      if (!tryRestore()) {
        focusMain();
        // Async page data may mount the target a beat later (any
        // query not covered by a route loader): retry against DOM
        // mutations, bounded so a never-rendering target cannot
        // leave an observer behind — and never steal focus back
        // once the user has moved it elsewhere.
        const mainEl = shell?.closest("main");
        const observer = new MutationObserver(() => {
          const active = document.activeElement;
          const inExiting =
            active instanceof HTMLElement &&
            active.closest('[style*="pointer-events: none"]');
          if (active && active !== document.body && active !== mainEl && !inExiting) {
            observer.disconnect();
            return;
          }
          if (tryRestore()) observer.disconnect();
        });
        observer.observe(document.body, { childList: true, subtree: true });
        const timer = window.setTimeout(() => observer.disconnect(), 3000);
        return () => {
          observer.disconnect();
          window.clearTimeout(timer);
        };
      }
      return undefined;
    }
    window.scrollTo(0, 0);
    const active = document.activeElement;
    // Keep focus the page itself claimed (e.g. autoFocus inputs);
    // only reclaim it when it sits outside the entering page.
    if (!(active instanceof HTMLElement && shell?.contains(active))) {
      focusMain();
    }
    return undefined;
  }, []);
  const crossfadeRef = useRef(false);
  // onAnimationComplete does not fire reliably for zero-duration
  // exits, which leaked the exiting shell forever: AnimatePresence
  // then reused it on return (no remount, no restore effect) and
  // its Outlet rendered the new route a second time (duplicate
  // headings). Guarantee removal shortly after the exit window.
  const safeToRemoveRef = useRef(safeToRemove);
  safeToRemoveRef.current = safeToRemove;
  useEffect(() => {
    if (isPresent) return;
    const t = window.setTimeout(
      () => safeToRemoveRef.current?.(),
      (crossfadeRef.current ? DUR.pageExit : 0) * 1000 + 60,
    );
    return () => window.clearTimeout(t);
  }, [isPresent]);
  // Captured at mount: the exiting shell still knows its own route
  // after the router location already points at the destination.
  const ownPathRef = useRef(pathname);
  // Crossfade (both pages mounted) only for the poster grid <-> Title
  // shared-element morph. Everywhere else the outgoing page leaves
  // instantly: simultaneous text pages double-exposed as ghost text
  // and stacked up under rapid clicking (screen-recording audit),
  // while instant swap + enter fade reads as a normal page change.
  const crossfade =
    /^\/title\//.test(ownPathRef.current) || /^\/title\//.test(pathname);
  crossfadeRef.current = crossfade;
  // Back/Forward skips the enter fade and poster morph (the
  // choreography is for fresh forward navigation; playing it over
  // a restored scroll position reads as lag). The exit fade stays:
  // it masks the destination loader gap instead of flashing the
  // empty outlet.
  const isPopNavigation = popAtMount.current;
  return (
    <motion.div
      initial={isPopNavigation ? false : { opacity: 0 }}
      animate={{ opacity: 1 }}
      exit={{
        opacity: 0,
        transition: {
          duration: crossfade ? DUR.pageExit : 0,
          ease: EASE.exit,
        },
      }}
      ref={shellRef}
      transition={{
        duration: isPopNavigation ? 0 : DUR.pageEnter,
        ease: EASE.expoOut,
      }}
      onAnimationComplete={() => {
        // Consuming usePresence makes this component responsible for
        // signaling exit completion; without safeToRemove the shell
        // (and its whole page subtree) leaks forever per navigation.
        if (!isPresent) safeToRemove();
      }}
      style={
        isPresent
          ? undefined
          : { position: "absolute", inset: 0, pointerEvents: "none" }
      }
      className="relative"
    >
      {children}
    </motion.div>
  );
}

export function App() {
  const location = useLocation();
  const navigate = useNavigate();
  const settingsQuery = useSettings();
  // Threaded into PageShell: the root re-renders only after the
  // navigation commits, so this is the completed navigation's
  // type — reading it inside the entering shell races the
  // crossfade mount and reports the previous navigation.
  const navType = useNavigationType();
  // popstate fires (for Back/Forward only) before React commits
  // the traversal, so this flag reliably marks POP arrivals even
  // when the entering shell mounts before the root re-renders.
  const popPendingRef = useRef(false);
  useEffect(() => {
    const onPop = () => {
      popPendingRef.current = true;
    };
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);
  // First-run guard: redirect the bare home route to the wizard for
  // not-yet-onboarded installs. The initial document load reports as
  // POP in React Router, so the visited-entry marker (cfFocus saved
  // by the focusin handler below) is what distinguishes a fresh load
  // from a Back/Forward return that must not be hijacked.
  useEffect(() => {
    if (
      shouldRedirectToWelcome({
        onboarded: settingsQuery.data?.onboarded,
        pathname: location.pathname,
        entryVisited:
          popPendingRef.current || historyEntryVisited(history.state),
      })
    ) {
      void navigate("/welcome", { replace: true });
    }
  }, [settingsQuery.data, location.pathname, location.key, navigate]);
  // Live-save the focus signature into the CURRENT history entry
  // (writing at unmount would land on the destination entry,
  // which the router has already moved to). App-scoped to <main>
  // so Activity-retained Home is covered too; deduped against
  // the entry's own stored signature.
  const saveFocusSignature = useCallback((t: EventTarget | null) => {
    if (!(t instanceof HTMLElement)) return;
    const main = document.querySelector("main");
    if (!main?.contains(t)) return;
    // Never record the landmark itself: programmatic focus
    // landing on <main> (every fresh page mount) would
    // overwrite the signature of the control the user
    // actually left from, which is the one POP must restore.
    if (t === main) return;
    const sig = focusSignature(t);
    if (!sig) return;
    const cur = (history.state as { cfFocus?: unknown } | null)?.cfFocus;
    if (cur === sig) return;
    try {
      history.replaceState({ ...history.state, cfFocus: sig }, "");
    } catch {
      // History state unavailable: restoration is best-effort.
    }
  }, []);
  useEffect(() => {
    const onFocusIn = (e: FocusEvent) => saveFocusSignature(e.target);
    document.addEventListener("focusin", onFocusIn);
    return () => document.removeEventListener("focusin", onFocusIn);
  }, [saveFocusSignature]);
  // Router replace writes (search/filter params) mint fresh
  // history state without cfFocus; re-save the live signature
  // after any committed location change while focus is still
  // inside <main>, so the return target survives param churn.
  useEffect(() => {
    saveFocusSignature(document.activeElement);
  }, [location.key, location.search, saveFocusSignature]);
  // Safety net for focus restoration: PageShell's mount effect
  // only runs on remount, but AnimatePresence can reactivate an
  // exiting shell on Back instead of remounting it. This effect
  // runs on every committed traversal (root re-renders after the
  // navigation commits, so navType is reliable here) and retries
  // against late mounts without ever stealing focus back.
  useEffect(() => {
    // Keyed on the entry, not navType: a saved signature exists
    // only on entries the user previously focused within, which
    // is exactly the traversal-return case (fresh pushes carry
    // none). Depending on navType here let later renders restart
    // or tear down the retry observer mid-restore.
    const saved = (history.state as { cfFocus?: unknown } | null)?.cfFocus;
    if (typeof saved !== "string") return;
    const attempt = (): boolean => {
      const target = findFocusTarget(document, saved);
      if (target) {
        target.focus({ preventScroll: true });
        return document.activeElement === target;
      }
      return false;
    };
    if (attempt()) return;
    const observer = new MutationObserver(() => {
      const active = document.activeElement;
      const main = document.querySelector("main");
      // Focus resting in the exiting shell (pointer-events:none
      // during its fade-out) is not the user moving focus.
      const inExiting =
        active instanceof HTMLElement &&
        active.closest('[style*="pointer-events: none"]');
      if (active && active !== document.body && active !== main && !inExiting) {
        observer.disconnect();
        return;
      }
      if (attempt()) observer.disconnect();
    });
    observer.observe(document.body, { childList: true, subtree: true });
    const timer = window.setTimeout(() => observer.disconnect(), 3000);
    return () => {
      observer.disconnect();
      window.clearTimeout(timer);
    };
  }, [location.key]);
  // Home now lives outside PageShell (Activity keep-alive), so
  // fresh arrivals there need PageShell's old focus behaviour:
  // move focus to <main> unless focus is already inside it.
  // POP arrivals are owned by the safety net above; in-home
  // replace writes (filters) keep prev === "/" and skip this.
  const isHome = location.pathname === "/";
  const prevPathnameRef = useRef(location.pathname);
  useEffect(() => {
    const prev = prevPathnameRef.current;
    prevPathnameRef.current = location.pathname;
    if (!isHome || prev === "/" || navType === "POP") return;
    const active = document.activeElement;
    const main = document.querySelector("main");
    if (
      main instanceof HTMLElement &&
      !(active instanceof HTMLElement && main.contains(active))
    ) {
      main.focus({ preventScroll: true });
    }
  }, [location.key, isHome, navType]);
  // Mount the bottom bar only below the md breakpoint. The single shared
  // downloads SSE subscription lives in LiveJobsProvider above.
  const [isMobileNav, setIsMobileNav] = useState<boolean>(() =>
    typeof window !== "undefined"
      ? window.matchMedia("(max-width: 767px)").matches
      : false,
  );
  useEffect(() => {
    const query = window.matchMedia("(max-width: 767px)");
    const onChange = (event: MediaQueryListEvent) =>
      setIsMobileNav(event.matches);
    setIsMobileNav(query.matches);
    query.addEventListener("change", onChange);
    return () => query.removeEventListener("change", onChange);
  }, []);
  // Shell modes: <768 mobile header, 768-1099 icon rail, >=1100 sidebar.
  // Exactly one GlobalSearch branch renders per mode (conditional mount).
  const [isWide, setIsWide] = useState<boolean>(() =>
    typeof window !== "undefined"
      ? window.matchMedia("(min-width: 1100px)").matches
      : false,
  );
  useEffect(() => {
    const query = window.matchMedia("(min-width: 1100px)");
    const onChange = (event: MediaQueryListEvent) => setIsWide(event.matches);
    setIsWide(query.matches);
    query.addEventListener("change", onChange);
    return () => query.removeEventListener("change", onChange);
  }, []);
  const isRail = !isMobileNav && !isWide;
  // Desktop collapse preference (only meaningful >=1100px; 768-1099 is
  // always the rail). Persisted best-effort; storage failures are ignored.
  const [sidebarCollapsed, setSidebarCollapsed] = useState<boolean>(() => {
    try {
      return window.localStorage.getItem("circleflix-sidebar-collapsed") === "1";
    } catch {
      return false;
    }
  });
  const toggleSidebarCollapsed = () => {
    const next = !sidebarCollapsed;
    setSidebarCollapsed(next);
    try {
      window.localStorage.setItem(
        "circleflix-sidebar-collapsed",
        next ? "1" : "0",
      );
      scheduleUserPrefsSync();
    } catch {
      // Best-effort persistence only.
    }
  };
  const collapsedRail = isWide && sidebarCollapsed;
  const sidebarRailMode = isRail || collapsedRail;

  return (
    <ToastProvider>
      {/* Back/Forward (POP) restores the scroll position saved for that
          history entry; in-page pushes that must not jump (season tab,
          dialog guards, Add preview) opt out with preventScrollReset. */}
      <ScrollRestoration />
      <ShortcutsDialog />
      <TooltipPrimitive.Provider delayDuration={0} skipDelayDuration={100}>
      <LiveJobsProvider>
      <PlaybackLiveProvider>
      <ThemeProvider>
      <div className="min-h-screen bg-bg text-text">
        {!isMobileNav ? (
          <Sidebar
            rail={sidebarRailMode}
            onCollapse={toggleSidebarCollapsed}
            onExpand={collapsedRail ? toggleSidebarCollapsed : undefined}
          />
        ) : null}
        <div
          className={`transition-[padding] duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] ${
            ""
          } ${
            isWide
              ? sidebarCollapsed
                ? "pl-[72px]"
                : "pl-60"
              : isRail
                ? "pl-[72px]"
                : ""
          }`}
        >
        {isMobileNav ? (
          <header className="border-b border-border bg-surface">
            <div className="mx-auto flex max-w-6xl items-center justify-between px-4 py-3">
              <Link
                to="/"
                className="flex items-center gap-2 text-base font-semibold tracking-tight text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
              >
                <Wordmark className="shrink-0" markClassName="size-[1.6em]" />
                <MobilePageLabel />
              </Link>
              <GlobalSearch className="mx-3 min-w-0 flex-1 md:ml-6 md:max-w-md md:flex-1" />
              {/* Theme flip takes the former header-gear slot:
                  Settings stays one tap away in the bottom nav. */}
              <ThemeToggle variant="mobile" />
            </div>
          </header>
        ) : (
          <DesktopHeaderStrip />
        )}
        <RestartBanner />
        <DatabaseReadOnlyBanner />
        <MigrationBanner />
        <UpdateBanner />
        <main
          tabIndex={-1}
          className="relative mx-auto max-w-6xl px-4 pt-6 pb-[calc(4.5rem_+_env(safe-area-inset-bottom))] outline-none focus:outline-none md:pb-6"
        >
          {/* Home stays mounted (Activity-hidden) across routes:
              revisits reveal the preserved DOM instead of
              remounting the whole poster grid. Trade-off: the
              grid<->title poster morph no longer plays (a
              display:none source has no box to morph from);
              title entry keeps its fade. */}
          <Activity mode={isHome ? "visible" : "hidden"}>
            <HomePage />
          </Activity>
          {!isHome ? (
            <AnimatePresence>
              <PageShell
                key={location.pathname}
                navType={navType}
                navFlagRef={popPendingRef}
              >
                <Outlet />
              </PageShell>
            </AnimatePresence>
          ) : null}
        </main>
        </div>
        {isMobileNav ? <MobileBottomNav /> : null}
      </div>
      </ThemeProvider>
      </PlaybackLiveProvider>
      </LiveJobsProvider>
      </TooltipPrimitive.Provider>
    </ToastProvider>
  );
}
