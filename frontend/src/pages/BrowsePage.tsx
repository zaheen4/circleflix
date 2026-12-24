import {
  AppWindow,
  Check,
  ChevronRight,
  Copy,
  Film,
  Folder,
  FolderOpen,
  Gamepad2,
  Music,
  Plus,
  Search,
  Sparkles,
  Tv,
  X,
} from "lucide-react";
import type { LucideIcon } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";

import { apiErrorDetail, type IndexRootOut, type PostSummaryOut } from "../api/client";
import { useCategories, useCategoryPosts, useIndexRoots, useListFolder } from "../api/hooks";
import { Button } from "../components/Button";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { SegmentedControl } from "../components/SegmentedControl";
import { Skeleton } from "../components/Skeleton";
import { formatBytes } from "../lib/format";
import { useSpatialGrid } from "../lib/useSpatialGrid";

function hostOf(url: string): string {
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

function browseHref(url: string): string {
  return `/browse?url=${encodeURIComponent(url)}`;
}

// Mirrors backend VIDEO_EXTENSIONS (scraper/naming.py).
const VIDEO_EXTENSION_RE =
  /\.(mkv|mp4|avi|mov|wmv|flv|webm|m4v|mpg|mpeg|ts|m2ts|3gp)$/i;

function isSeasonLikeFolder(name: string): boolean {
  return (
    /(^|[^a-z0-9])s\d{1,2}([ ._-]|$)/i.test(name) ||
    /season\s*\d+/i.test(name)
  );
}

/** Truncate with a middle ellipsis, keeping the identifying tail. */
function middleEllipsis(text: string, max: number): string {
  if (text.length <= max) return text;
  const head = Math.ceil((max - 1) / 2);
  const tail = max - 1 - head;
  return `${text.slice(0, head)}…${text.slice(-tail)}`;
}

function groupIcon(group: string): LucideIcon {
  const keyword = group.toLowerCase();
  if (keyword.includes("anime")) return Sparkles;
  if (keyword.includes("movie")) return Film;
  if (keyword.includes("tv")) return Tv;
  if (keyword.includes("game")) return Gamepad2;
  if (keyword.includes("software")) return AppWindow;
  if (keyword.includes("music") || keyword.includes("audio")) return Music;
  return Folder;
}

interface Crumb {
  label: string;
  url: string;
}

function breadcrumbsFor(
  currentUrl: string,
  roots: Array<{ name: string; url: string }>,
): Crumb[] {
  let parsed: URL;
  try {
    parsed = new URL(currentUrl);
  } catch {
    return [{ label: currentUrl, url: currentUrl }];
  }
  // Longest matching root (by URL prefix) provides the root name.
  const normalizedCurrent = currentUrl.endsWith("/")
    ? currentUrl
    : `${currentUrl}/`;
  let rootName = parsed.host;
  let rootUrl = `${parsed.protocol}//${parsed.host}/`;
  let rootPathSegments: string[] = [];
  let bestLength = -1;
  for (const root of roots) {
    const rootNorm = root.url.endsWith("/") ? root.url : `${root.url}/`;
    if (
      normalizedCurrent.startsWith(rootNorm) &&
      rootNorm.length > bestLength
    ) {
      bestLength = rootNorm.length;
      rootName = root.name;
      rootUrl = root.url;
      try {
        rootPathSegments = new URL(root.url).pathname
          .split("/")
          .filter(Boolean);
      } catch {
        rootPathSegments = [];
      }
    }
  }
  const rawSegments = parsed.pathname.split("/").filter(Boolean);
  const crumbs: Crumb[] = [{ label: rootName, url: rootUrl }];
  const startIndex =
    normalizedCurrent.startsWith(rootUrl.endsWith("/") ? rootUrl : `${rootUrl}/`)
      ? rootPathSegments.length
      : 0;
  for (let i = startIndex; i < rawSegments.length; i += 1) {
    const segment = rawSegments[i];
    let label = segment;
    try {
      label = decodeURIComponent(segment);
    } catch {
      label = segment;
    }
    const cumulative = rawSegments.slice(0, i + 1).join("/");
    crumbs.push({
      label,
      url: `${parsed.protocol}//${parsed.host}/${cumulative}/`,
    });
  }
  return crumbs;
}

function FolderListSkeleton() {
  return (
    <div aria-busy="true" aria-label="Loading folder" className="space-y-2">
      <Skeleton className="h-5 w-64" />
      <Skeleton className="h-11 w-full" />
      <Skeleton className="h-11 w-full" />
      <Skeleton className="h-11 w-full" />
      <Skeleton className="h-11 w-full" />
    </div>
  );
}

function CategoryThumb({ post }: { post: PostSummaryOut }) {
  const [thumbError, setThumbError] = useState(false);
  const src = post.image_filename
    ? `/api/sources/thumb?file=${encodeURIComponent(post.image_filename)}`
    : null;
  return (
    <span className="block aspect-[2/3] overflow-hidden rounded-md bg-surface2">
      {src && !thumbError ? (
        <img
          src={src}
          alt=""
          loading="lazy"
          onError={() => setThumbError(true)}
          className="h-full w-full object-cover"
        />
      ) : (
        <span className="flex h-full w-full items-center justify-center">
          <Film aria-hidden="true" className="size-6 text-muted" />
        </span>
      )}
    </span>
  );
}

function CategoriesBrowser() {
  const categories = useCategories();
  const [selectedId, setSelectedId] = useState<number | null>(null);
  const [expanded, setExpanded] = useState<Record<number, boolean>>({});
  const posts = useCategoryPosts(selectedId);

  if (categories.isPending) {
    return (
      <div aria-busy="true" aria-label="Loading categories" className="space-y-2">
        {[0, 1, 2, 3].map((i) => (
          <Skeleton key={i} className="h-11 w-full" />
        ))}
      </div>
    );
  }
  if (categories.isError) {
    return (
      <ErrorState
        message="Could not load categories."
        detail={apiErrorDetail(categories.error)}
        onRetry={() => void categories.refetch()}
      />
    );
  }
  if (!categories.data || categories.data.length === 0) {
    return (
      <EmptyState
        title="No categories available"
        message="The index returned no categories to browse."
      />
    );
  }

  const selectCategory = (id: number) => setSelectedId(id);

  return (
    <div className="space-y-5">
      <ul className="divide-y divide-border overflow-hidden rounded-lg border border-border bg-surface">
        {categories.data.map((cat) => {
          const isExpanded = expanded[cat.id] ?? false;
          const isSelected = selectedId === cat.id;
          return (
            <li key={cat.id}>
              <div className="flex items-center">
                <button
                  type="button"
                  onClick={() => selectCategory(cat.id)}
                  aria-pressed={isSelected}
                  className={`flex min-h-11 flex-1 items-center gap-3 px-3 py-2.5 text-left text-sm focus-visible:outline-2 focus-visible:outline-accent-text ${
                    isSelected ? "font-medium text-accent-text" : "text-text hover:bg-surface2"
                  }`}
                >
                  <span className="min-w-0 flex-1 truncate">{cat.name}</span>
                  {cat.children.length > 0 ? (
                    <span className="shrink-0 text-xs text-muted">
                      {cat.children.length} subcategories
                    </span>
                  ) : null}
                </button>
                {cat.children.length > 0 ? (
                  <button
                    type="button"
                    aria-expanded={isExpanded}
                    aria-label={`Toggle subcategories of ${cat.name}`}
                    onClick={() =>
                      setExpanded((prev) => ({ ...prev, [cat.id]: !isExpanded }))
                    }
                    className="flex min-h-11 w-11 shrink-0 items-center justify-center text-muted hover:text-text focus-visible:outline-2 focus-visible:outline-accent-text"
                  >
                    <ChevronRight
                      aria-hidden="true"
                      className={`size-4 transition-transform duration-[var(--dur-hover)] motion-reduce:transition-none ${isExpanded ? "rotate-90" : ""}`}
                    />
                  </button>
                ) : null}
              </div>
              {isExpanded
                ? cat.children.map((sub) => (
                    <button
                      key={sub.id}
                      type="button"
                      onClick={() => selectCategory(sub.id)}
                      aria-pressed={selectedId === sub.id}
                      className={`flex min-h-11 w-full items-center gap-3 py-2.5 pr-3 pl-9 text-left text-sm focus-visible:outline-2 focus-visible:outline-accent-text ${
                        selectedId === sub.id
                          ? "font-medium text-accent-text"
                          : "text-muted hover:text-text"
                      }`}
                    >
                      <span className="min-w-0 flex-1 truncate">{sub.name}</span>
                    </button>
                  ))
                : null}
            </li>
          );
        })}
      </ul>

      {selectedId != null ? (
        posts.isPending ? (
          <div aria-busy="true" aria-label="Loading category posts" className="grid grid-cols-3 gap-3 sm:grid-cols-4 md:grid-cols-6">
            {[0, 1, 2, 3, 4, 5].map((i) => (
              <Skeleton key={i} className="aspect-[2/3] w-full" />
            ))}
          </div>
        ) : posts.isError ? (
          <ErrorState
            message="Could not load posts in this category."
            detail={apiErrorDetail(posts.error)}
            onRetry={() => void posts.refetch()}
          />
        ) : !posts.data || posts.data.length === 0 ? (
          <EmptyState
            title="No posts here yet"
            message="This category has no listings right now."
          />
        ) : (
          <ul className="grid grid-cols-3 gap-3 sm:grid-cols-4 md:grid-cols-6">
            {posts.data.map((post) => (
              <li key={post.post_id}>
                <Link
                  to={`/add?post=${post.post_id}`}
                  state={{ post }}
                  className="block focus-visible:outline-2 focus-visible:outline-accent-text"
                >
                  <CategoryThumb post={post} />
                  <span className="mt-1.5 block truncate text-xs font-medium text-text">
                    {post.name || `Post ${post.post_id}`}
                  </span>
                  <span className="block truncate text-[11px] text-muted">
                    {[post.year, post.quality].filter(Boolean).join(" · ")}
                  </span>
                </Link>
              </li>
            ))}
          </ul>
        )
      ) : null}
    </div>
  );
}

export function BrowsePage() {
  const [searchParams, setSearchParams] = useSearchParams();
  const browseMode: "categories" | "folders" =
    searchParams.get("mode") === "folders" ? "folders" : "categories";
  const currentUrl = searchParams.get("url") ?? "";
  const rootsQuery = useIndexRoots();
  const folderQuery = useListFolder(currentUrl || null);

  const groupedRoots = useMemo(() => {
    const groups = new Map<string, IndexRootOut[]>();
    for (const root of rootsQuery.data?.roots ?? []) {
      const existing = groups.get(root.group) ?? [];
      existing.push(root);
      groups.set(root.group, existing);
    }
    // TV first, then Movies, then the rest (stable within each rank):
    // the index lists a dozen movie roots before the TV ones, and
    // series hunting is the common Browse job.
    const rank = (group: string) => {
      const name = group.toLowerCase();
      if (name.includes("tv")) return 0;
      if (name.includes("movie")) return 1;
      return 2;
    };
    return [...groups.entries()].sort(
      (a, b) => rank(a[0]) - rank(b[0]),
    );
  }, [rootsQuery.data]);

  const crumbs = useMemo(
    () =>
      currentUrl
        ? breadcrumbsFor(currentUrl, rootsQuery.data?.roots ?? [])
        : [],
    [currentUrl, rootsQuery.data],
  );

  const sortedEntries = useMemo(() => {
    const entries = [...(folderQuery.data?.entries ?? [])];
    entries.sort((a, b) => {
      if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;
      return a.name.toLowerCase().localeCompare(b.name.toLowerCase());
    });
    return entries;
  }, [folderQuery.data]);

  const [filterQuery, setFilterQuery] = useState("");
  // Root groups are mirrors of the same folders: collapsed by default so
  // the page shows one door per group instead of 11 identical rows.
  const [expandedGroups, setExpandedGroups] = useState<Record<string, boolean>>({});
  const filterInputRef = useRef<HTMLInputElement | null>(null);
  // Arrow-key roving across folder entry rows (focus only; Enter opens).
  const entriesGrid = useSpatialGrid<HTMLUListElement>();
  const [copied, setCopied] = useState(false);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    setFilterQuery("");
    setCopied(false);
  }, [currentUrl]);

  useEffect(
    () => () => {
      if (copyTimerRef.current != null) {
        window.clearTimeout(copyTimerRef.current);
      }
    },
    [],
  );

  // Depth below the root (crumbs[0]) drives row indentation in the drill
  // list: deeper folders sit further right, capped at four levels.

  const trimmedFilter = filterQuery.trim().toLowerCase();
  const filteredEntries = useMemo(
    () =>
      trimmedFilter
        ? sortedEntries.filter((entry) =>
            entry.name.toLowerCase().includes(trimmedFilter),
          )
        : sortedEntries,
    [sortedEntries, trimmedFilter],
  );

  const handleCopyUrl = async () => {
    try {
      await navigator.clipboard.writeText(currentUrl);
    } catch {
      return;
    }
    setCopied(true);
    if (copyTimerRef.current != null) {
      window.clearTimeout(copyTimerRef.current);
    }
    copyTimerRef.current = window.setTimeout(() => setCopied(false), 2000);
  };

  // "Add this folder" only makes sense for a title folder: one holding
  // video files directly, or season-like subfolders. Category roots (e.g.
  // year folders) get a muted hint instead.
  const canAddFolder = sortedEntries.some(
    (entry) =>
      (!entry.is_dir && VIDEO_EXTENSION_RE.test(entry.name)) ||
      (entry.is_dir && isSeasonLikeFolder(entry.name)),
  );

  if (currentUrl) {
    return (
      <section className="space-y-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <h1 className="sr-only">Browse folder</h1>
            <div className="flex flex-wrap items-center gap-1">
            <nav aria-label="Breadcrumb" className="flex min-w-0 flex-wrap items-center gap-1 text-sm">
              {crumbs.map((crumb, index) => {
                const isLast = index === crumbs.length - 1;
                return (
                  <span key={`${crumb.url}-${index}`} className="inline-flex items-center gap-1">
                    {index > 0 ? (
                      <ChevronRight aria-hidden="true" className="size-3.5 text-muted" />
                    ) : null}
                    {isLast ? (
                      <span
                        aria-current="page"
                        className="min-w-0 truncate font-medium text-text sm:max-w-md"
                        title={crumb.label}
                      >
                        {middleEllipsis(crumb.label, 44)}
                      </span>
                    ) : (
                      <Link
                        to={browseHref(crumb.url)}
                        className="inline-flex min-h-11 max-w-48 items-center truncate text-muted hover:text-accent-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text sm:max-w-none"
                      >
                        {crumb.label}
                      </Link>
                    )}
                  </span>
                );
              })}
            </nav>
            </div>
          </div>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => void handleCopyUrl()}
            title={currentUrl}
            className="shrink-0"
            icon={
              copied ? (
                <Check aria-hidden="true" className="size-4 text-success" />
              ) : (
                <Copy aria-hidden="true" className="size-4" />
              )
            }
          >
            {copied ? "Copied" : "Copy URL"}
          </Button>
          {!folderQuery.isPending && !folderQuery.isError ? (
            <div className="flex shrink-0 flex-wrap items-center gap-2">
              <Button
                variant="primary"
                to={
                  canAddFolder
                    ? `/add?url=${encodeURIComponent(currentUrl)}`
                    : undefined
                }
                disabled={!canAddFolder}
                icon={<Plus aria-hidden="true" className="size-4" />}
              >
                Add this folder
              </Button>
              {!canAddFolder ? (
                <p className="min-w-0 basis-full text-sm text-muted sm:basis-auto">
                  Open a series or season folder to add it.
                </p>
              ) : null}
            </div>
          ) : null}
        </div>

        <Link
          to="/browse?mode=folders"
          className="inline-flex items-center gap-1.5 text-sm text-muted hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
        >
          <FolderOpen aria-hidden="true" className="size-4" />
          All roots
        </Link>

        {folderQuery.isPending ? (
          <FolderListSkeleton />
        ) : folderQuery.isError ? (
          <ErrorState
            message="Could not list this folder."
            detail={apiErrorDetail(folderQuery.error)}
            onRetry={() => void folderQuery.refetch()}
          />
        ) : sortedEntries.length === 0 ? (
          <EmptyState
            title="This folder is empty"
            message="No files or subfolders here."
            action={
              <Button variant="secondary" to="/browse?mode=folders">
                Back to all roots
              </Button>
            }
          />
        ) : (
          <>
            <div className="sticky top-0 z-10 space-y-1.5 bg-bg py-2">
                <div className="relative">
                  <Search
                    aria-hidden="true"
                    className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted"
                  />
                  <input
                    ref={filterInputRef}
                    type="text"
                    value={filterQuery}
                    onChange={(event) => setFilterQuery(event.target.value)}
                    placeholder="Filter…"
                    aria-label="Filter"
                    className="min-h-11 w-full rounded-md border border-border bg-surface py-2.5 pr-12 pl-9 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text"
                  />
                  {filterQuery !== "" ? (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => {
                        setFilterQuery("");
                        filterInputRef.current?.focus();
                      }}
                      aria-label="Clear filter"
                      className="absolute top-1/2 right-1 min-w-11 -translate-y-1/2 px-2"
                      icon={<X aria-hidden="true" className="size-4" />}
                    />
                  ) : null}
                </div>
                {filterQuery.trim() !== "" ? (
                  <p aria-live="polite" className="text-meta text-muted">
                    {filteredEntries.length}{" "}
                    {filteredEntries.length === 1 ? "match" : "matches"}
                  </p>
                ) : null}
              </div>
            {filteredEntries.length === 0 ? (
              <p className="text-sm text-muted">
                No entries match &ldquo;{filterQuery.trim()}&rdquo;.
              </p>
            ) : (
          <ul
            ref={entriesGrid.ref}
            onKeyDown={entriesGrid.onKeyDown}
            onFocus={entriesGrid.onFocus}
            className="divide-y divide-border overflow-hidden rounded-lg border border-border bg-surface"
          >
            {filteredEntries.map((entry) =>
              entry.is_dir ? (
                <li key={entry.url}>
                  <Link
                    to={browseHref(entry.url)}
                    className="flex min-h-11 items-center gap-3 px-3 py-2.5 transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent-text"
                  >
                    <Folder aria-hidden="true" className="size-4 shrink-0 text-accent-text" />
                    <span className="min-w-0 flex-1 truncate text-sm text-text" title={entry.name}>
                      {entry.name}
                    </span>
                    <span className="shrink-0 text-xs text-muted">
                      {entry.child_count != null ? (
                        <>
                          {entry.child_count}{" "}
                          {entry.child_count === 1 ? "item" : "items"}
                        </>
                      ) : (
                        "Folder"
                      )}
                    </span>
                  </Link>
                </li>
              ) : (
                <li key={entry.url} className="flex min-h-11 cursor-default items-center gap-3 px-3 py-2.5">
                  <Film aria-hidden="true" className="size-4 shrink-0 text-muted" />
                  <span className="min-w-0 flex-1 truncate text-sm text-text" title={entry.name}>
                    {entry.name}
                  </span>
                  <span className="shrink-0 text-xs text-muted">
                    {entry.size_bytes != null
                      ? `${formatBytes(entry.size_bytes)} · file`
                      : "file"}
                  </span>
                </li>
              ),
            )}
          </ul>
            )}
          </>
        )}
      </section>
    );
  }

  return (
    <section className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-title font-semibold text-text">Browse archive</h1>
        <p className="text-sm text-muted">
          {browseMode === "categories"
            ? "Pick a category, then add from its posts."
            : "Choose any mirror — all hold the same folders."}
        </p>
      </div>
      <SegmentedControl
        ariaLabel="Browse mode"
        value={browseMode}
        onChange={(value) => {
          const next = new URLSearchParams(searchParams);
          next.set("mode", value);
          setSearchParams(next, { replace: true, preventScrollReset: true });
        }}
        options={[
          { value: "categories", label: "Categories" },
          { value: "folders", label: "Folders" },
        ]}
      />

      {browseMode === "categories" ? (
        <CategoriesBrowser />
      ) : rootsQuery.isPending ? (
        <div aria-busy="true" aria-label="Loading roots" className="space-y-6">
          <div className="space-y-2">
            <Skeleton className="h-5 w-32" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
          </div>
          <div className="space-y-2">
            <Skeleton className="h-5 w-32" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
          </div>
        </div>
      ) : rootsQuery.isError ? (
        <ErrorState
          message="Could not load folder roots."
          detail={apiErrorDetail(rootsQuery.error)}
          onRetry={() => void rootsQuery.refetch()}
        />
      ) : groupedRoots.length === 0 ? (
        <EmptyState
          title="No roots available"
          message="The index returned no folders to browse."
        />
      ) : (
        groupedRoots.map(([group, roots]) => {
          const GroupIcon = groupIcon(group);
          const expanded = expandedGroups[group] ?? false;
          return (
            <div key={group} className="space-y-2">
              <ul id={`root-group-${group}`} className="divide-y divide-border overflow-hidden rounded-lg border border-border bg-surface">
                <li>
                  <button
                    type="button"
                    aria-expanded={expanded}
                    aria-controls={`root-group-${group}`}
                    onClick={() =>
                      setExpandedGroups((prev) => ({ ...prev, [group]: !expanded }))
                    }
                    className="flex min-h-11 w-full items-center gap-3 px-3 py-2.5 text-left transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent-text"
                  >
                    <span className="inline-flex size-9 shrink-0 items-center justify-center rounded-md bg-surface2 text-accent-text">
                      <GroupIcon aria-hidden="true" className="size-4" />
                    </span>
                    <span className="min-w-0 flex-1 text-sm font-medium text-text">
                      {group}
                    </span>
                    <span className="shrink-0 text-xs text-muted">
                      {roots.length} {roots.length === 1 ? "mirror" : "mirrors"}
                    </span>
                    <ChevronRight
                      aria-hidden="true"
                      className={`size-4 shrink-0 text-muted transition-transform duration-[var(--dur-hover)] motion-reduce:transition-none ${expanded ? "rotate-90" : ""}`}
                    />
                  </button>
                </li>
                {expanded
                  ? roots.map((root) => (
                      <li key={root.url}>
                        <Link
                          to={browseHref(root.url)}
                          className="flex min-h-11 items-center gap-3 px-3 py-2.5 pl-9 transition-colors sm:pl-[60px] transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent-text"
                        >
                          <span className="min-w-0 flex-1 truncate font-mono text-sm text-text" title={root.name}>
                            {hostOf(root.url)}
                          </span>
                          <ChevronRight aria-hidden="true" className="size-4 shrink-0 text-muted" />
                        </Link>
                      </li>
                    ))
                  : null}
              </ul>
            </div>
          );
        })
      )}
    </section>
  );
}
