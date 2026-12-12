import {
  Download,
  FolderOpen,
  Home,
  Plus,
  Upload,
  X,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useState } from "react";
import {
  Link,
  NavLink,
  Outlet,
  ScrollRestoration,
  useLocation,
} from "react-router-dom";

import { useUpdateCheck } from "./api/hooks";
import { LiveJobsProvider, useLiveJobs } from "./api/liveJobs";
import { Button } from "./components/Button";
import { GlobalSearch } from "./components/GlobalSearch";
import { ToastProvider } from "./components/Toast";

interface NavItem {
  to: string;
  label: string;
  icon: LucideIcon;
  end?: boolean;
}

const NAV_ITEMS: NavItem[] = [
  { to: "/", label: "Home", icon: Home, end: true },
  { to: "/browse", label: "Browse", icon: FolderOpen },
  { to: "/import", label: "Import", icon: Upload },
  { to: "/downloads", label: "Downloads", icon: Download },
  { to: "/add", label: "Add", icon: Plus },
];

const BOTTOM_ITEMS: NavItem[] = [
  { to: "/", label: "Home", icon: Home, end: true },
  { to: "/browse", label: "Browse", icon: FolderOpen },
  { to: "/add", label: "Add", icon: Plus },
  { to: "/downloads", label: "Downloads", icon: Download },
  { to: "/import", label: "Import", icon: Upload },
];

function MobileBottomNav() {
  const location = useLocation();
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
          return (
            <li key={item.to} className="min-w-0">
              <NavLink
                to={item.to}
                end={item.end}
                aria-label={
                  isDownloads && activeCount > 0
                    ? `Downloads, ${activeCount} active`
                    : item.label
                }
                title={item.label}
                className={({ isActive }) => {
                  const active =
                    item.to === "/"
                      ? isActive || location.pathname.startsWith("/title/")
                      : isActive;
                  return `relative flex h-full min-w-0 flex-col items-center justify-center gap-0.5 px-1 transition duration-200 ease-out focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
                    active ? "text-accent" : "text-muted hover:text-text"
                  }`;
                }}
              >
                {({ isActive }) => {
                  const active =
                    item.to === "/"
                      ? isActive || location.pathname.startsWith("/title/")
                      : isActive;
                  if (isAdd) {
                    return (
                      <>
                        <span
                          aria-hidden="true"
                          className="absolute top-0 left-1/2 flex size-12 -translate-x-1/2 -translate-y-3 items-center justify-center rounded-full bg-accent text-bg shadow-lg"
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
                            className="absolute -top-1.5 -right-2.5 flex h-4 min-w-4 items-center justify-center rounded-full bg-accent px-1 text-[9px] leading-none font-semibold text-bg"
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

function UpdateBanner() {
  const updateQuery = useUpdateCheck();
  const [dismissed, setDismissed] = useState(false);
  const data = updateQuery.data;
  const latest = data?.latest_version ?? null;

  useEffect(() => {
    setDismissed(false);
  }, [latest]);

  if (!data?.update_available || !latest) return null;
  let storedDismissed = false;
  try {
    storedDismissed =
      window.localStorage.getItem(`circleflix-dismissed-update=${latest}`) === "1";
  } catch {
    storedDismissed = false;
  }
  if (dismissed || storedDismissed) return null;

  const handleDismiss = () => {
    try {
      window.localStorage.setItem(`circleflix-dismissed-update=${latest}`, "1");
    } catch {
      // Storage unavailable: in-memory dismissal still applies this session.
    }
    setDismissed(true);
  };

  return (
    <div className="border-b border-border bg-surface2">
      <div className="mx-auto flex max-w-6xl flex-wrap items-center gap-3 px-4 py-2">
        <p className="min-w-0 flex-1 text-sm break-words text-text sm:truncate">
          CircleFlix {latest} is available{" "}
          <span className="text-muted">(you have {data.current_version})</span>
        </p>
        {data.release_url ? (
          <Button
            variant="ghost"
            size="sm"
            href={data.release_url}
            target="_blank"
            rel="noopener noreferrer"
            className="shrink-0 text-accent hover:text-accent"
          >
            View release
          </Button>
        ) : null}
        <Button
          variant="ghost"
          size="sm"
          onClick={handleDismiss}
          aria-label="Dismiss update notification"
          className="min-w-11 shrink-0 px-2"
          icon={<X aria-hidden="true" className="size-4" />}
        />
      </div>
    </div>
  );
}

export function App() {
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

  return (
    <ToastProvider>
      {/* Back/Forward (POP) restores the scroll position saved for that
          history entry; in-page pushes that must not jump (season tab,
          dialog guards, Add preview) opt out with preventScrollReset. */}
      <ScrollRestoration />
      <LiveJobsProvider>
      <div className="min-h-screen bg-bg text-text">
        <header className="border-b border-border bg-surface">
          <div className="mx-auto flex max-w-6xl items-center justify-between px-4 py-3">
            <Link
              to="/"
              className="text-base font-semibold tracking-tight text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
            >
              Circle<span className="text-accent">Flix</span>
            </Link>
            <GlobalSearch className="ml-auto min-w-0 md:ml-6 md:max-w-md md:flex-1" />
            <nav aria-label="Primary" className="hidden md:block">
              <ul className="flex items-center gap-1">
                {NAV_ITEMS.map((item) => {
                  const Icon = item.icon;
                  return (
                    <li key={item.to}>
                      <NavLink
                        to={item.to}
                        end={item.end}
                        aria-label={item.label}
                        title={item.label}
                        className={({ isActive }) =>
                          `group inline-flex items-center gap-0 rounded-md px-2.5 py-2 text-sm font-medium transition duration-200 ease-out focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent sm:gap-2 sm:px-3 ${
                            isActive
                              ? "text-accent"
                              : "text-muted hover:text-text"
                          }`
                        }
                      >
                        {({ isActive }) => (
                          <>
                            <Icon aria-hidden="true" className="size-4" />
                            <span
                              className={`relative hidden after:absolute after:-bottom-1 after:left-0 after:h-px after:w-full after:origin-left after:bg-accent after:transition-transform after:duration-200 after:ease-out motion-reduce:after:transition-none sm:inline ${
                                isActive
                                  ? "after:scale-x-100"
                                  : "after:scale-x-0 group-hover:after:scale-x-100"
                              }`}
                            >
                              {item.label}
                            </span>
                          </>
                        )}
                      </NavLink>
                    </li>
                  );
                })}
              </ul>
            </nav>
          </div>
        </header>
        <UpdateBanner />
        <main className="mx-auto max-w-6xl px-4 pt-6 pb-[calc(4.5rem_+_env(safe-area-inset-bottom))] md:pb-6">
          <Outlet />
        </main>
        {isMobileNav ? <MobileBottomNav /> : null}
      </div>
      </LiveJobsProvider>
    </ToastProvider>
  );
}
