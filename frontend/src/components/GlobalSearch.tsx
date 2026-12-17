import { Film, Image as ImageIcon, Loader2, Search, X } from "lucide-react";
import {
  useEffect,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
} from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";

import type { PostSummaryOut, TitleOut } from "../api/client";
import { useGlobalSearch } from "../api/hooks";
import { Button } from "./Button";
import { errorDetail, posterUrl, titlePath } from "../lib/format";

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

export function navTargetAt(
  index: number,
  library: TitleOut[],
  remote: PostSummaryOut[],
): SearchNavTarget | null {
  if (index < 0) return null;
  if (index < library.length) {
    return { to: titlePath(library[index]) };
  }
  const remoteIndex = index - library.length;
  if (remoteIndex < remote.length) {
    const post = remote[remoteIndex];
    return { to: `/add?post=${post.post_id}`, state: { post } };
  }
  return null;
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
        className="h-12 w-8 shrink-0 rounded-sm object-cover"
      />
    );
  }
  return (
    <span className="flex h-12 w-8 shrink-0 items-center justify-center rounded-sm bg-surface2 text-muted">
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
        className="h-12 w-12 shrink-0 rounded-md object-cover"
      />
    );
  }
  return (
    <span className="flex h-12 w-12 shrink-0 items-center justify-center rounded-md bg-surface2 text-muted">
      <ImageIcon aria-hidden="true" className="size-5" />
    </span>
  );
}

export function GlobalSearch({ className = "" }: { className?: string }) {
  const location = useLocation();
  const navigate = useNavigate();
  // On /add the page has its own search: keep the global dropdown closed
  // there so the two never open in the same frame (input stays usable).
  const suppressDropdown = location.pathname.startsWith("/add");
  const [query, setQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [desktopOpen, setDesktopOpen] = useState(false);
  const [mobileOpen, setMobileOpen] = useState(false);
  const [activeIndex, setActiveIndex] = useState(-1);
  const rootRef = useRef<HTMLDivElement | null>(null);
  const desktopInputRef = useRef<HTMLInputElement | null>(null);
  const mobileInputRef = useRef<HTMLInputElement | null>(null);

  const search = useGlobalSearch(debouncedQuery);
  const shortQuery = debouncedQuery.trim().length < 2;

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedQuery(query.trim()), 400);
    return () => window.clearTimeout(timer);
  }, [query]);

  const closeAll = () => {
    setDesktopOpen(false);
    setMobileOpen(false);
  };

  // "/" focuses search (desktop input, or opens the mobile panel) unless the
  // user is already typing somewhere; Esc closes either panel.
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        setDesktopOpen(false);
        setMobileOpen(false);
        return;
      }
      if (event.key !== "/") return;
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
      if (suppressDropdown) return;
      event.preventDefault();
      if (window.matchMedia("(max-width: 767px)").matches) {
        setMobileOpen(true);
      } else {
        setDesktopOpen(true);
        desktopInputRef.current?.focus();
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [suppressDropdown]);

  useEffect(() => {
    if (suppressDropdown) closeAll();
  }, [suppressDropdown]);

  useEffect(() => {
    if (mobileOpen) mobileInputRef.current?.focus();
  }, [mobileOpen]);

  const anyOpen = desktopOpen || mobileOpen;
  useEffect(() => {
    if (!anyOpen) return;
    const onPointerDown = (event: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(event.target as Node)) {
        setDesktopOpen(false);
        setMobileOpen(false);
      }
    };
    document.addEventListener("mousedown", onPointerDown);
    return () => document.removeEventListener("mousedown", onPointerDown);
  }, [anyOpen]);

  const library = search.data?.library ?? [];
  const remote = search.data?.remote ?? [];
  const remoteError = search.data?.remote_error ?? null;
  const totalResults = library.length + remote.length;

  useEffect(() => {
    setActiveIndex(-1);
  }, [debouncedQuery]);

  useEffect(() => {
    if (activeIndex >= totalResults) setActiveIndex(-1);
  }, [activeIndex, totalResults]);

  useEffect(() => {
    if (activeIndex >= 0) {
      document
        .getElementById(`global-search-option-${activeIndex}`)
        ?.scrollIntoView({ block: "nearest" });
    }
  }, [activeIndex]);

  const onInputKeyDown =
    (closePanel: () => void) =>
    (event: ReactKeyboardEvent<HTMLInputElement>) => {
      if (event.key === "Escape") {
        // Prevent the native type=search clear so Esc only closes.
        event.preventDefault();
        closePanel();
        return;
      }
      if (event.key === "ArrowDown") {
        event.preventDefault();
        setActiveIndex(moveActiveIndex(activeIndex, 1, totalResults));
        return;
      }
      if (event.key === "ArrowUp") {
        event.preventDefault();
        setActiveIndex(moveActiveIndex(activeIndex, -1, totalResults));
        return;
      }
      if (event.key === "Enter") {
        const target = navTargetAt(activeIndex, library, remote);
        if (target) {
          closeAll();
          navigate(
            target.to,
            target.state ? { state: target.state } : undefined,
          );
        }
      }
    };

  const results = (
    <>
      {shortQuery ? (
        <p className="px-1 py-1 text-xs text-muted">
          {debouncedQuery.trim().length === 1
            ? "Type at least 2 characters to search."
            : "Search your library and CircleFTP."}
        </p>
      ) : search.isPending ? (
        <p
          role="status"
          className="flex items-center gap-2 px-1 py-1 text-sm text-muted"
        >
          <Loader2 aria-hidden="true" className="size-4 animate-spin" />
          Searching…
        </p>
      ) : search.isError ? (
        <p role="alert" className="px-1 py-1 text-xs text-danger">
          {errorDetail(search.error, "Search unavailable.")}
        </p>
      ) : (
        <>
          <div className="space-y-1">
            <h3 className="px-1 text-xs font-medium tracking-wide text-muted uppercase">
              In your library
            </h3>
            {library.length === 0 ? (
              <p className="px-1 py-1 text-xs text-muted">No library titles match</p>
            ) : (
              <ul className="space-y-0.5">
                {library.map((title, index) => (
                  <li key={title.id}>
                    <Link
                      id={`global-search-option-${index}`}
                      to={titlePath(title)}
                      onClick={closeAll}
                      onMouseEnter={() => setActiveIndex(index)}
                      className={`flex items-center gap-3 rounded-md px-2 py-1.5 transition-colors hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent ${index === activeIndex ? "bg-surface2" : ""}`}
                    >
                      <LibraryThumb title={title} />
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm font-medium text-text">
                          {title.name}
                        </span>
                        <span className="block text-xs text-muted">
                          {libraryMeta(title)}
                        </span>
                      </span>
                    </Link>
                  </li>
                ))}
              </ul>
            )}
          </div>
          <div className="space-y-1">
            <h3 className="px-1 text-xs font-medium tracking-wide text-muted uppercase">
              On CircleFTP
            </h3>
            {remoteError ? (
              <p className="px-1 py-1 text-xs text-muted">{remoteError}</p>
            ) : null}
            {remote.length === 0 ? (
              remoteError ? null : (
                <p className="px-1 py-1 text-xs text-muted">No CircleFTP results</p>
              )
            ) : (
              <ul className="space-y-0.5">
                {remote.map((post, index) => {
                  const flatIndex = library.length + index;
                  return (
                    <li key={post.post_id}>
                      <Link
                        id={`global-search-option-${flatIndex}`}
                        to={`/add?post=${post.post_id}`}
                        state={{ post }}
                        onClick={closeAll}
                        onMouseEnter={() => setActiveIndex(flatIndex)}
                        className={`flex items-center gap-3 rounded-md px-2 py-1.5 transition-colors hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent ${flatIndex === activeIndex ? "bg-surface2" : ""}`}
                      >
                        <RemoteThumb post={post} />
                        <span className="min-w-0 flex-1">
                          <span className="block truncate text-sm font-medium text-text">
                            {post.name || `Post ${post.post_id}`}
                          </span>
                          <span className="block text-xs text-muted">
                            {remoteMeta(post)}
                          </span>
                        </span>
                      </Link>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        </>
      )}
    </>
  );

  const panelClass =
    "max-h-[70vh] space-y-4 overflow-y-auto rounded-lg border border-border bg-surface p-3 shadow-xl";

  return (
    <div ref={rootRef} className={`relative ${className}`}>
      <div className="relative hidden md:block">
        <Search
          aria-hidden="true"
          className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted"
        />
        <input
          ref={desktopInputRef}
          type="search"
          value={query}
          onChange={(event) => {
            setQuery(event.target.value);
            if (!suppressDropdown) setDesktopOpen(true);
          }}
          onFocus={() => {
            if (!suppressDropdown) setDesktopOpen(true);
          }}
          onKeyDown={onInputKeyDown(() => setDesktopOpen(false))}
          placeholder="Search titles…  ( / )"
          aria-label="Search your library and CircleFTP"
          aria-expanded={desktopOpen}
          aria-activedescendant={
            activeIndex >= 0
              ? `global-search-option-${activeIndex}`
              : undefined
          }
          className="min-h-11 w-full rounded-md border border-border bg-surface py-2 pr-3 pl-9 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
        />
        {desktopOpen ? (
          <div aria-label="Search results" className="absolute top-full left-0 z-50 mt-2 w-full">
            <div className={panelClass}>{results}</div>
          </div>
        ) : null}
      </div>

      <Button
        variant="ghost"
        size="sm"
        aria-label="Search your library and CircleFTP"
        aria-expanded={mobileOpen}
        onClick={() => {
          if (!suppressDropdown) setMobileOpen((value) => !value);
        }}
        className="min-w-11 px-2 md:hidden"
        icon={<Search aria-hidden="true" className="size-5" />}
      />

      {mobileOpen ? (
        <div className="fixed inset-x-4 top-16 z-50 md:hidden">
          <div className={panelClass}>
            <div className="relative">
              <Search
                aria-hidden="true"
                className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted"
              />
              <input
                ref={mobileInputRef}
                type="search"
                value={query}
                onChange={(event) => {
                  setQuery(event.target.value);
                  if (!suppressDropdown) setMobileOpen(true);
                }}
                onKeyDown={onInputKeyDown(() => setMobileOpen(false))}
                placeholder="Search titles and CircleFTP…"
                aria-label="Search your library and CircleFTP"
                aria-activedescendant={
                  activeIndex >= 0
                    ? `global-search-option-${activeIndex}`
                    : undefined
                }
                className="min-h-11 w-full rounded-md border border-border bg-surface2 py-2.5 pr-12 pl-9 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
              />
              <Button
                variant="ghost"
                size="sm"
                aria-label="Close search"
                onClick={() => setMobileOpen(false)}
                className="absolute top-1/2 right-1 min-w-11 -translate-y-1/2 px-2"
                icon={<X aria-hidden="true" className="size-4" />}
              />
            </div>
            {results}
          </div>
        </div>
      ) : null}
    </div>
  );
}
