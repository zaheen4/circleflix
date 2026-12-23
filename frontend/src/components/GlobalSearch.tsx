import {
  AlertCircle,
  Download,
  Film,
  FolderOpen,
  Home,
  Image as ImageIcon,
  Import,
  Loader2,
  Plus,
  Search,
  Settings,
  X,
} from "lucide-react";
import { Command } from "cmdk";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import type {
  EpisodeSearchOut,
  GlobalSearchOut,
  PostSummaryOut,
  TitleOut,
} from "../api/client";
import { useGlobalSearch, useHome, useTitles } from "../api/hooks";
import {
  commandKLabel,
  episodeCleanName,
  episodeCode,
  errorDetail,
  playPath,
  posterUrl,
  titlePath,
} from "../lib/format";
import { Kbd } from "./Kbd";

function kindLabel(kind: TitleOut["kind"]): string {
  return kind === "tv" ? "TV" : "Movie";
}

function typeLabel(type: string): string {
  const normalized = type.trim().toLowerCase();
  if (normalized === "series") return "Series";
  if (normalized === "singlevideo" || normalized === "movie") return "Movie";
  return type ? "Other" : "";
}

function libraryMeta(title: TitleOut): string {
  return [title.year != null ? String(title.year) : null, kindLabel(title.kind)]
    .filter(Boolean)
    .join(" · ");
}

function remoteMeta(post: PostSummaryOut): string {
  return [post.year, post.quality, typeLabel(post.type)]
    .filter(Boolean)
    .join(" · ");
}

export function moveActiveIndex(
  current: number,
  delta: number,
  count: number,
): number {
  if (count <= 0) return -1;
  if (current < 0) {
    if (delta > 0) return 0;
    if (delta < 0) return count - 1;
    return current;
  }
  return ((current + delta) % count + count) % count;
}

export type SearchNavTarget = {
  to: string;
  state?: { post: PostSummaryOut };
};

/** Palette group order for a typed query: episode-code queries
 * ("S01E02") lead with episodes; everything else leads with the
 * library. Remote (CircleFTP) is always last. */
export function episodeCodeQuery(query: string): boolean {
  return /^\s*s?\d{1,2}[xe]\d{1,3}\s*$/i.test(query);
}

export function navTargetAt(
  index: number,
  library: TitleOut[],
  episodes: EpisodeSearchOut[],
  remote: PostSummaryOut[],
  episodeFirst = false,
): SearchNavTarget | null {
  if (index < 0) return null;
  const episodeTarget = (ep: EpisodeSearchOut): SearchNavTarget => ({
    to: playPath(ep, {
      id: ep.title_id,
      name: ep.title_name,
      year: ep.title_year,
    }),
  });
  const groups: SearchNavTarget[][] = episodeFirst
    ? [
        episodes.map(episodeTarget),
        library.map((t) => ({ to: titlePath(t) })),
        remote.map((post) => ({
          to: `/add?post=${post.post_id}`,
          state: { post },
        })),
      ]
    : [
        library.map((t) => ({ to: titlePath(t) })),
        episodes.map(episodeTarget),
        remote.map((post) => ({
          to: `/add?post=${post.post_id}`,
          state: { post },
        })),
      ];
  let rest = index;
  for (const group of groups) {
    if (rest < group.length) return group[rest];
    rest -= group.length;
  }
  return null;
}

const RECENTS_STORAGE_KEY = "circleflix-palette-recents";

/** Most-recent palette opens (title ids, newest first). */
export function readRecentTitleIds(): number[] {
  try {
    const raw = window.localStorage.getItem(RECENTS_STORAGE_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter(
      (v): v is number => typeof v === "number" && Number.isFinite(v),
    );
  } catch {
    return [];
  }
}

export function recordRecentTitle(titleId: number): void {
  try {
    const next = [
      titleId,
      ...readRecentTitleIds().filter((id) => id !== titleId),
    ].slice(0, 6);
    window.localStorage.setItem(RECENTS_STORAGE_KEY, JSON.stringify(next));
  } catch {
    // Storage unavailable: recents are best-effort.
  }
}

/** Bold every case-insensitive occurrence of the query in text. */
export function highlightMatch(text: string, query: string): ReactNode {
  const q = query.trim().toLowerCase();
  if (!q) return text;
  const lower = text.toLowerCase();
  const parts: ReactNode[] = [];
  let i = 0;
  let key = 0;
  for (;;) {
    const idx = lower.indexOf(q, i);
    if (idx < 0) break;
    if (idx > i) parts.push(text.slice(i, idx));
    parts.push(
      <mark
        key={key++}
        className="bg-transparent font-semibold text-accent-text"
      >
        {text.slice(idx, idx + q.length)}
      </mark>,
    );
    i = idx + q.length;
  }
  if (parts.length === 0) return text;
  if (i < text.length) parts.push(text.slice(i));
  return parts;
}

function LibraryThumb({ title }: { title: TitleOut }) {
  const [thumbError, setThumbError] = useState(false);
  const src = posterUrl(title);
  if (src && !thumbError) {
    return (
      <img
        src={src}
        alt=""
        loading="lazy"
        onError={() => setThumbError(true)}
        className="size-10 shrink-0 rounded-md object-cover"
      />
    );
  }
  return (
    <span className="flex size-10 shrink-0 items-center justify-center rounded-md bg-surface2 text-muted">
      <Film aria-hidden="true" className="size-4" />
    </span>
  );
}

function RemoteThumb({ post }: { post: PostSummaryOut }) {
  const [thumbError, setThumbError] = useState(false);
  if (post.image_filename && !thumbError) {
    return (
      <img
        src={`/api/sources/thumb?file=${encodeURIComponent(post.image_filename)}`}
        alt=""
        width={48}
        height={48}
        loading="lazy"
        onError={() => setThumbError(true)}
        className="size-10 shrink-0 rounded-md object-cover"
      />
    );
  }
  return (
    <span className="flex size-10 shrink-0 items-center justify-center rounded-md bg-surface2 text-muted">
      <ImageIcon aria-hidden="true" className="size-5" />
    </span>
  );
}

// Ordered by task frequency: landing spot, active downloads,
// the add flow, occasional import, the raw archive (a massive
// folder collection most users rarely open), then Settings as
// the utility entry pinned last.
const PAGE_ACTIONS = [
  { label: "Home", to: "/", icon: Home },
  { label: "Downloads", to: "/downloads", icon: Download },
  { label: "Add title", to: "/add", icon: Plus },
  { label: "Import", to: "/import", icon: Import },
  { label: "Browse archive", to: "/browse", icon: FolderOpen },
  { label: "Settings", to: "/settings", icon: Settings },
] as const;

const itemClass =
  "flex cursor-pointer items-center gap-3 rounded-md px-2 py-2 text-sm text-text outline-none data-[selected=true]:bg-accent-soft data-[selected=true]:shadow-[inset_0_0_0_1px_var(--color-accent)]";

/**
 * Global search as a Cmd+K command palette (cmdk list/filter inside a
 * Radix Dialog shell): Continue Watching + page actions on empty
 * query, library + CircleFTP groups from the existing unified search
 * backend. The visible trigger stays for casual users; Cmd/Ctrl+K
 * (and `/` outside inputs) opens it from anywhere except /add, which
 * has its own search.
 */
export function GlobalSearch({ className = "" }: { className?: string }) {
  const location = useLocation();
  const navigate = useNavigate();
  const suppressPalette = location.pathname.startsWith("/add");
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const home = useHome();

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedQuery(query.trim()), 300);
    return () => window.clearTimeout(timer);
  }, [query]);

  const search = useGlobalSearch(debouncedQuery);
  const titlesQuery = useTitles();
  const shortQuery = debouncedQuery.trim().length < 2;
  // Keep the previous result set on screen while a refetch is in
  // flight (dimmed + spinner) instead of flashing a spinner-only
  // list on every keystroke pause.
  const [lastSearchData, setLastSearchData] = useState<
    GlobalSearchOut | undefined
  >(undefined);
  useEffect(() => {
    if (search.data) setLastSearchData(search.data);
  }, [search.data]);
  const shown = search.data ?? lastSearchData;
  const library = shown?.library ?? [];
  const episodes = shown?.episodes ?? [];
  const remote = shown?.remote ?? [];
  const remoteError = shown?.remote_error ?? null;
  const episodeFirst = episodeCodeQuery(debouncedQuery);
  const continueItems = (home.data?.continue_watching ?? []).slice(0, 2);
  const continueMeta = (item: (typeof continueItems)[number]): string => {
    const code = episodeCode(item.episode);
    const clean = episodeCleanName(item.episode);
    return code ? `Resume · ${code}${clean ? ` ${clean}` : ""}` : "Resume";
  };
  // Recents: last palette opens, most-recent first, skipping
  // titles already shown under Continue watching.
  const continueIds = new Set(continueItems.map((c) => c.title.id));
  const titlesById = new Map(
    (titlesQuery.data ?? []).map((t) => [t.id, t]),
  );
  const recentTitles = readRecentTitleIds()
    .map((id) => titlesById.get(id))
    .filter((t): t is TitleOut => t != null && !continueIds.has(t.id))
    .slice(0, 2);

  // Preselection (critic PL-M2): cmdk seeds nothing after typing, so
  // the muscle-memory type -> Enter flow silently did nothing until
  // the first ArrowDown. Seed the controlled value to the first
  // visible item whenever the result set changes.
  // Empty query preselects nothing: Cmd+K then Enter must never start
  // playback on its own (audit G3). A typed query still seeds its first
  // hit so type -> Enter keeps working.
  // A no-match sentinel (not ""/undefined): cmdk highlights the first
  // item when the controlled value is empty or uncontrolled, which
  // made Cmd+K+Enter start playback. The sentinel matches no item, so
  // nothing is selected until the user types or arrows.
  const libValue = (t: TitleOut) => `library ${t.name} ${t.year ?? ""}`;
  const epValue = (ep: EpisodeSearchOut) =>
    `episode ${ep.title_name} ${episodeCode(ep)} ${ep.name ?? ""}`;
  const remoteValue = (p: PostSummaryOut) =>
    `circleftp ${p.name ?? p.post_id} ${p.year ?? ""}`;
  const firstItemValue = shortQuery
    ? "__no-selection__"
    : episodeFirst
      ? episodes[0]
        ? epValue(episodes[0])
        : library[0]
          ? libValue(library[0])
          : remote[0]
            ? remoteValue(remote[0])
            : "__no-selection__"
      : library[0]
        ? libValue(library[0])
        : episodes[0]
          ? epValue(episodes[0])
          : remote[0]
            ? remoteValue(remote[0])
            : "__no-selection__";
  const [selectedValue, setSelectedValue] = useState<string>("__no-selection__");
  useEffect(() => {
    if (open) setSelectedValue(firstItemValue);
  }, [open, firstItemValue]);

  const closePalette = (restoreFocus = true) => {
    setOpen(false);
    setQuery("");
    if (restoreFocus) {
      requestAnimationFrame(() => triggerRef.current?.focus());
    }
  };

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      const mod = event.metaKey || event.ctrlKey;
      if (mod && event.key.toLowerCase() === "k") {
        event.preventDefault();
        if (!suppressPalette) setOpen((value) => !value);
        return;
      }
      if (event.key !== "/" || suppressPalette) return;
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName;
      if (
        tag === "INPUT" ||
        tag === "TEXTAREA" ||
        tag === "SELECT" ||
        target?.isContentEditable
      ) {
        return;
      }
      event.preventDefault();
      setOpen(true);
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [suppressPalette]);

  useEffect(() => {
    if (suppressPalette) setOpen(false);
  }, [suppressPalette]);

  // Anything (404 recovery, shortcuts, menus) can open the palette
  // without simulating the keyboard shortcut.
  useEffect(() => {
    const onOpen = () => {
      if (!suppressPalette) setOpen(true);
    };
    window.addEventListener("circleflix:palette", onOpen);
    return () => window.removeEventListener("circleflix:palette", onOpen);
  }, [suppressPalette]);

  const go = (to: string, state?: { post: PostSummaryOut }) => {
    closePalette();
    navigate(to, state ? { state } : undefined);
  };

  // /add owns its inputs (the palette is suppressed there): render no
  // trigger at all rather than a dead-looking search box.
  if (suppressPalette) return null;

  const libraryGroup =
    library.length > 0 ? (
      <Command.Group heading="In your library">
        {library.map((title) => (
          <Command.Item
            key={title.id}
            value={libValue(title)}
            className={itemClass}
            onSelect={() => {
              recordRecentTitle(title.id);
              go(titlePath(title));
            }}
          >
            <LibraryThumb title={title} />
            <span className="min-w-0 flex-1">
              <span className="block truncate text-sm font-medium text-text">
                {highlightMatch(title.name, debouncedQuery)}
              </span>
              <span className="block truncate text-meta text-muted">
                {libraryMeta(title)}
              </span>
            </span>
          </Command.Item>
        ))}
      </Command.Group>
    ) : null;
  const episodesGroup =
    episodes.length > 0 ? (
      <Command.Group heading="Episodes">
        {episodes.map((ep) => (
          <Command.Item
            key={ep.id}
            value={epValue(ep)}
            className={itemClass}
            onSelect={() => {
              recordRecentTitle(ep.title_id);
              go(
                playPath(ep, {
                  id: ep.title_id,
                  name: ep.title_name,
                  year: ep.title_year,
                }),
              );
            }}
          >
            <LibraryThumb
              title={{ poster_relpath: ep.poster_relpath } as TitleOut}
            />
            <span className="min-w-0 flex-1">
              <span className="block truncate text-sm font-medium text-text">
                {highlightMatch(ep.name ?? episodeCode(ep), debouncedQuery)}
              </span>
              <span className="block truncate text-meta text-muted">
                {highlightMatch(ep.title_name, debouncedQuery)} ·{" "}
                {episodeCode(ep)}
              </span>
            </span>
          </Command.Item>
        ))}
      </Command.Group>
    ) : null;
  const remoteGroup =
    remote.length > 0 || remoteError ? (
      <Command.Group heading="On CircleFTP">
        {remoteError ? (
          <p
            role="alert"
            className="flex items-start gap-2 px-2 py-1.5 text-xs text-danger"
          >
            <AlertCircle
              aria-hidden="true"
              className="mt-0.5 size-3.5 shrink-0"
            />
            {remoteError}
          </p>
        ) : null}
        {remote.map((post) => (
          <Command.Item
            key={post.post_id}
            value={remoteValue(post)}
            className={itemClass}
            onSelect={() => go(`/add?post=${post.post_id}`, { post })}
          >
            <RemoteThumb post={post} />
            <span className="min-w-0 flex-1">
              <span className="block truncate text-sm font-medium text-text">
                {highlightMatch(
                  post.name || `Post ${post.post_id}`,
                  debouncedQuery,
                )}
              </span>
              <span className="block truncate text-meta text-muted">
                {remoteMeta(post)}
              </span>
            </span>
          </Command.Item>
        ))}
      </Command.Group>
    ) : null;

  return (
    <div className={`relative ${className}`}>
      <div className="relative hidden md:block">
        <Search
          aria-hidden="true"
          className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted"
        />
        <button
          ref={triggerRef}
          type="button"
          disabled={suppressPalette}
          aria-label="Search your library and CircleFTP"
          aria-haspopup="dialog"
          onClick={() => setOpen(true)}
          className="min-h-11 w-full rounded-md border border-border bg-surface py-2 pr-[4.25rem] pl-9 text-left text-sm text-muted transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:border-border-strong hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text disabled:cursor-not-allowed disabled:opacity-65"
        >
          Search…
          <Kbd className="absolute top-1/2 right-3 -translate-y-1/2 text-text">
            {commandKLabel()}
          </Kbd>
        </button>
      </div>

      {/* Mobile header search is a flexible pill (not an icon
          button) so it stays the dominant header control next to
          the theme flip; the label truncates when space is tight. */}
      <button
        type="button"
        aria-label="Search your library and CircleFTP"
        aria-haspopup="dialog"
        disabled={suppressPalette}
        onClick={() => setOpen(true)}
        className="ml-auto flex min-h-11 w-full max-w-40 min-w-0 items-center gap-2 rounded-md border border-border bg-surface px-3 text-sm text-muted transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:border-border-strong hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text disabled:cursor-not-allowed disabled:opacity-50 md:hidden"
      >
        <Search aria-hidden="true" className="size-4 shrink-0" />
        <span className="truncate">Search…</span>
      </button>

      <Command.Dialog
        open={open}
        onOpenChange={(next) => {
          if (!next) closePalette();
        }}
        label="Search titles"
        overlayClassName="cf-dialog-overlay z-[var(--z-palette)]"
        contentClassName="cf-dialog-content fixed top-[12vh] left-1/2 z-[var(--z-palette)] w-[calc(100vw-2rem)] max-w-xl -translate-x-1/2 overflow-hidden rounded-lg border border-border bg-surface shadow-dialog"
        shouldFilter={false}
        loop
        value={selectedValue}
        onValueChange={setSelectedValue}
      >
        <div className="flex items-center border-b border-border px-3">
          <Search aria-hidden="true" className="size-4 shrink-0 text-muted" />
          <Command.Input
            value={query}
            onValueChange={setQuery}
            placeholder="Search titles, pages, CircleFTP…"
            aria-label="Search your library and CircleFTP"
            className="w-full bg-transparent px-3 py-3.5 text-sm text-text outline-none placeholder:text-muted"
          />
          {search.isPending && shown ? (
            <Loader2
              aria-hidden="true"
              className="size-4 shrink-0 animate-spin text-muted"
            />
          ) : (
            <Kbd className="max-sm:hidden shrink-0 text-muted">ESC</Kbd>
          )}
          {/* Touch devices have no Esc key: give the palette a visible
              close affordance where the chip is hidden (audit G4). */}
          <button
            type="button"
            onClick={() => closePalette()}
            aria-label="Close search"
            className="flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-md text-muted outline-none hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text sm:hidden"
          >
            <X aria-hidden="true" className="size-5" />
          </button>
        </div>
        <Command.List
          className={`max-h-[50vh] overflow-y-auto p-2 transition-opacity duration-[var(--dur-hover)] [&_[cmdk-group-heading]]:sticky [&_[cmdk-group-heading]]:top-0 [&_[cmdk-group-heading]]:z-10 [&_[cmdk-group-heading]]:bg-surface [&_[cmdk-group-heading]]:px-2 [&_[cmdk-group-heading]]:py-1.5 [&_[cmdk-group-heading]]:text-xs [&_[cmdk-group-heading]]:font-semibold [&_[cmdk-group-heading]]:tracking-wide [&_[cmdk-group-heading]]:text-muted [&_[cmdk-group-heading]]:uppercase [&_[cmdk-separator]]:my-2 [&_[cmdk-separator]]:h-px [&_[cmdk-separator]]:bg-border ${search.isPending && shown ? "opacity-60" : ""}`}
        >
          {shortQuery ? (
            <>
              {continueItems.length > 0 ? (
                <Command.Group heading="Continue watching">
                  {continueItems.map((item) => (
                    <Command.Item
                      key={item.episode.id}
                      value={`resume ${item.title.name} ${episodeCode(item.episode)}`}
                      className={itemClass}
                      onSelect={() => {
                        recordRecentTitle(item.title.id);
                        go(playPath(item.episode, item.title));
                      }}
                    >
                      <LibraryThumb title={item.title} />
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm font-medium text-text">
                          {item.title.name}
                        </span>
                        <span className="block truncate text-meta text-muted">
                          {continueMeta(item)}
                        </span>
                      </span>
                    </Command.Item>
                  ))}
                </Command.Group>
              ) : null}
              {recentTitles.length > 0 ? (
                <Command.Group heading="Recent">
                  {recentTitles.map((title) => (
                    <Command.Item
                      key={title.id}
                      value={libValue(title)}
                      className={itemClass}
                      onSelect={() => {
                        recordRecentTitle(title.id);
                        go(titlePath(title));
                      }}
                    >
                      <LibraryThumb title={title} />
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm font-medium text-text">
                          {title.name}
                        </span>
                        <span className="block truncate text-meta text-muted">
                          {libraryMeta(title)}
                        </span>
                      </span>
                    </Command.Item>
                  ))}
                </Command.Group>
              ) : null}
              <Command.Group heading="Pages">
                {PAGE_ACTIONS.map((action) => (
                  <Command.Item
                    key={action.to}
                    value={`page ${action.label.toLowerCase()}`}
                    className={itemClass}
                    onSelect={() => go(action.to)}
                  >
                    <action.icon
                      aria-hidden="true"
                      className="size-4 shrink-0 text-muted"
                    />
                    <span className="flex-1">{action.label}</span>
                  </Command.Item>
                ))}
              </Command.Group>
              <p className="px-2 py-2 text-xs text-muted">
                Type at least 2 characters to search titles and CircleFTP.
              </p>
            </>
          ) : search.isPending && !shown ? (
            <Command.Loading>
              <p
                role="status"
                className="flex items-center gap-2 px-2 py-2 text-sm text-muted"
              >
                <Loader2 aria-hidden="true" className="size-4 animate-spin" />
                Searching…
              </p>
            </Command.Loading>
          ) : search.isError && !shown ? (
            <p role="alert" className="px-2 py-2 text-sm text-danger">
              {errorDetail(search.error, "Search unavailable.")}
            </p>
          ) : (
            <>
              <Command.Empty className="px-2 py-2 text-sm text-muted">
                No results for &ldquo;{debouncedQuery.trim()}&rdquo;.
              </Command.Empty>
              {shown?.did_you_mean ? (
                <p className="px-2 py-1 text-sm text-muted">
                  Did you mean:{" "}
                  <button
                    type="button"
                    className="font-medium text-accent-text underline underline-offset-2 outline-none focus-visible:outline-2 focus-visible:outline-accent-text"
                    onClick={() => setQuery(shown.did_you_mean ?? "")}
                  >
                    {shown.did_you_mean}
                  </button>
                  ?
                </p>
              ) : null}
              {episodeFirst
                ? [episodesGroup, libraryGroup, remoteGroup]
                : [libraryGroup, episodesGroup, remoteGroup]}
            </>
          )}
        </Command.List>
        <div className="flex items-center gap-3 border-t border-border px-3 py-2 text-meta text-muted max-sm:hidden">
          <span>↑↓ navigate</span>
          <span aria-hidden="true">·</span>
          <span>↵ open</span>
          <span aria-hidden="true">·</span>
          <span>esc close</span>
        </div>
      </Command.Dialog>
    </div>
  );
}
