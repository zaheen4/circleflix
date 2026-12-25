import {
  AlertCircle,
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronUp,
  Copy,
  Folder,
  FolderOpen,
  History,
  Image as ImageIcon,
  Loader2,
  Plus,
  Search,
  X,
} from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useLocation, useNavigate, useSearchParams } from "react-router-dom";

import {
  ApiError,
  type PostSummaryOut,
  type PreviewFolderOut,
  type ResolveOut,
} from "../api/client";
import {
  useAddTitle,
  useHomeFeed,
  useLibraryStats,
  usePostSearch,
  useResolveSource,
  useTitles,
} from "../api/hooks";
import { highlightMatch } from "../components/GlobalSearch";
import { Button } from "../components/Button";
import { ErrorState } from "../components/ErrorState";
import { SegmentedControl } from "../components/SegmentedControl";
import { useToast } from "../components/Toast";
import { Skeleton } from "../components/Skeleton";
import { formatBytes, posterUrl, titlePath } from "../lib/format";
import {
  addRecentSearch,
  bestDidYouMeanForQuery,
  cleanRecentSearches,
  normalizeSearchText,
  rankNamesForQuery,
} from "../lib/searchMatch";
import { useSpatialGrid } from "../lib/useSpatialGrid";

/** Backend transport errors read as Go dumps; say it plainly. */
function humanResolveError(message: string): string {
  if (/deadline|timed ?out|timeout/i.test(message)) {
    return "CircleFTP took too long to respond. Check your connection and try again.";
  }
  return message;
}

function detailOf(error: unknown, fallback: string): string {
  return error instanceof ApiError
    ? error.detail
    : error instanceof Error && error.message
      ? error.message
      : fallback;
}

function typeLabel(type: string): string {
  const normalized = type.trim().toLowerCase();
  if (normalized === "series") return "Series";
  if (normalized === "singlevideo" || normalized === "movie") return "Movie";
  return "Other";
}

/** Year · quality · kind parts, minus a kind label the quality
 * text already spells out ("1080p TV Series Dub" + "Series"). */
function metaParts(post: PostSummaryOut): (string | null | undefined)[] {
  const label = typeLabel(post.type);
  const quality = post.quality ?? "";
  const redundant =
    label !== "Other" && quality.toLowerCase().includes(label.toLowerCase());
  return [post.year, post.quality, redundant ? null : label];
}

function postMeta(post: PostSummaryOut): string {
  return metaParts(post).filter(Boolean).join(" · ");
}

function thumbSrc(post: PostSummaryOut): string | null {
  return post.image_filename
    ? `/api/sources/thumb?file=${encodeURIComponent(post.image_filename)}`
    : null;
}

function ThumbImage({ post }: { post: PostSummaryOut }) {
  // Key the error to the src that failed: the preview modal reuses
  // this component across posts, so a stale error must not suppress
  // the next post's thumbnail.
  const [errorSrc, setErrorSrc] = useState<string | null>(null);
  const src = thumbSrc(post);
  const showImage = Boolean(src) && errorSrc !== src;
  // Placeholder box stays mounted behind the image: thumb proxy loads
  // can take seconds, and a bare empty gutter reads as a broken row.
  // The icon + surface box makes the wait look intentional; the image
  // covers it when it arrives.
  return (
    <span className="relative flex aspect-[2/3] h-18 w-12 shrink-0 items-center justify-center overflow-hidden rounded-md bg-surface2 text-muted">
      <ImageIcon aria-hidden="true" className="size-5" />
      {showImage ? (
        <img
          src={src ?? undefined}
          alt=""
          width={48}
          height={72}
          loading="lazy"
          onError={() => setErrorSrc(src)}
          className="absolute inset-0 h-full w-full object-cover"
        />
      ) : null}
    </span>
  );
}

function RailThumb({ post }: { post: PostSummaryOut }) {
  const [thumbError, setThumbError] = useState(false);
  const src = thumbSrc(post);
  return (
    <span className="block aspect-[2/3] overflow-hidden rounded-md bg-surface2">
      {src && !thumbError ? (
        <img
          src={src}
          alt=""
          loading="lazy"
          onError={() => setThumbError(true)}
          className="h-full w-full object-cover transition-transform duration-[var(--dur-press)] group-hover:scale-[1.03] motion-reduce:transform-none motion-reduce:transition-none"
        />
      ) : (
        <span className="flex h-full w-full items-center justify-center text-muted">
          <ImageIcon aria-hidden="true" className="size-6" />
        </span>
      )}
    </span>
  );
}

function QualityRadio({
  name,
  checked,
  onChange,
}: {
  name: string;
  checked: boolean;
  onChange: () => void;
}) {
  return (
    <span className="relative inline-flex size-4 shrink-0 items-center justify-center">
      <input
        type="radio"
        name={name}
        checked={checked}
        onChange={onChange}
        className="peer size-4 cursor-pointer appearance-none rounded-full border border-muted bg-transparent checked:border-accent-text checked:bg-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
      />
      <span
        aria-hidden="true"
        className="pointer-events-none absolute size-1.5 rounded-full bg-bg opacity-0 peer-checked:opacity-100"
      />
    </span>
  );
}


/** One-line note: library name/year are guessed from the folder. */
function DerivedNameNote() {
  return (
    <p className="text-xs text-muted">
      Name and year come from the folder name — fix them on the title page.
    </p>
  );
}

/** Existing-title warning: bold consequence first, details after. */
function DuplicateWarning({
  duplicate,
}: {
  duplicate: NonNullable<ResolveOut["possible_duplicate"]>;
}) {
  return (
    <div role="alert" className="flex items-start gap-2 text-sm text-text">
      <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted" />
      <span>
        <span className="font-medium">
          Already in your library as &ldquo;{duplicate.name}&rdquo; — this
          copy becomes primary.
        </span>{" "}
        <span className="text-muted">
          Watched history moves to it; old copies stay on disk and can be
          switched back per episode. Source:{" "}
          {duplicate.hosts.length > 0
            ? duplicate.hosts.join(", ")
            : "existing"}{" "}
          {duplicate.year ? `· ${duplicate.year} ` : ""}·{" "}
          {duplicate.episode_count} episodes.
        </span>
      </span>
    </div>
  );
}

/** Files without an episode tag: what happens to them, then the list. */
function UnmatchedFilesNote({ filenames }: { filenames: string[] }) {
  return (
    <div className="space-y-2">
      <h3 className="text-sm font-medium text-text">
        Unmatched files ({filenames.length})
      </h3>
      <p className="text-xs text-muted">
        No episode tag — imported as unmatched, remappable on the title page.
      </p>
      <ul className="list-inside list-disc text-sm text-muted">
        {filenames.map((name) => (
          <li key={name} className="truncate" title={name}>
            {name}
          </li>
        ))}
      </ul>
    </div>
  );
}

/** Quality chooser shared by the URL tab and the Add modal. */
function QualityChooser({
  preview,
  qualityIndex,
  onChange,
  radioName,
  defaultTotalBytes,
}: {
  preview: ResolveOut;
  qualityIndex: number;
  onChange: (index: number) => void;
  radioName: string;
  defaultTotalBytes: number | null;
}) {
  return (
    <fieldset className="space-y-2">
      <legend className="text-sm font-medium text-text">Quality</legend>
      <div className="space-y-2">
        <label
          className={`flex min-h-11 cursor-pointer items-center gap-3 rounded-md border px-3 py-2 text-sm text-text ${
            qualityIndex === -1
              ? "border-border-strong bg-surface2 shadow-[inset_2px_0_0_var(--color-accent)]"
              : "border-border bg-transparent"
          }`}
        >
          <QualityRadio
            name={radioName}
            checked={qualityIndex === -1}
            onChange={() => onChange(-1)}
          />
          <span className={`flex-1 ${qualityIndex === -1 ? "font-medium" : ""}`}>
            All files (mix is picked per episode)
          </span>
          <span className="text-xs text-muted">
            {preview.episode_count}{" "}
            {preview.episode_count === 1 ? "file" : "files"}
            {defaultTotalBytes != null ? ` · ${formatBytes(defaultTotalBytes)}` : ""}
          </span>
        </label>
        {preview.qualities.map((quality, index) => (
          <label
            key={`${quality.quality ?? "unknown"}-${index}`}
            className={`flex min-h-11 cursor-pointer items-center gap-3 rounded-md border px-3 py-2 text-sm text-text ${
              qualityIndex === index
                ? "border-border-strong bg-surface2 shadow-[inset_2px_0_0_var(--color-accent)]"
                : "border-border bg-transparent"
            }`}
          >
            <QualityRadio
              name={radioName}
              checked={qualityIndex === index}
              onChange={() => onChange(index)}
            />
            <span className={`flex-1 ${qualityIndex === index ? "font-medium" : ""}`}>
              {quality.quality ?? "Unknown quality"}
            </span>
            <span className="text-xs text-muted">
              {quality.episode_count}{" "}
              {quality.episode_count === 1 ? "file" : "files"}
              {" · "}
              {quality.total_bytes != null
                ? formatBytes(quality.total_bytes)
                : "size unknown"}
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  );
}


function ResolveSteps({ onCancel }: { onCancel?: () => void }) {
  const [elapsed, setElapsed] = useState(0);
  useEffect(() => {
    const started = Date.now();
    const timer = window.setInterval(() => {
      setElapsed(Math.floor((Date.now() - started) / 1000));
    }, 1000);
    return () => window.clearInterval(timer);
  }, []);
  return (
    <div className="flex items-center gap-3" role="status">
      <Loader2 aria-hidden="true" className="size-5 shrink-0 animate-spin text-accent-text" />
      <p className="min-w-0 flex-1 text-sm text-text">
        Contacting CircleFTP…
        <span className="cf-numeric text-muted"> {elapsed}s</span>
      </p>
      {onCancel ? (
        <Button type="button" variant="ghost" size="sm" onClick={onCancel}>
          Cancel
        </Button>
      ) : null}
    </div>
  );
}

/** Normalized identity key for matching posts against library titles. */
function normTitleKey(name: string): string {
  return normalizeSearchText(name).replace(/\s+/g, "");
}

/** Collapse duplicate uploads of the same title+year: the index
 * returns repacks and reposts side by side, and picking among
 * near-identical rows is noise. First (server-ordered) wins. */
export function dedupePosts(
  posts: PostSummaryOut[],
): Array<{ post: PostSummaryOut; count: number }> {
  const byKey = new Map<string, { post: PostSummaryOut; count: number }>();
  for (const p of posts) {
    const titleKey = normTitleKey(p.name || "");
    // Never group on an empty key: distinct unnamed posts stay distinct.
    const key = titleKey ? `${titleKey}|${p.year ?? ""}` : `post:${p.post_id}`;
    const existing = byKey.get(key);
    if (existing) existing.count += 1;
    else byKey.set(key, { post: p, count: 1 });
  }
  return [...byKey.values()];
}

function postKindOf(post: PostSummaryOut): "movie" | "series" | "other" {
  const t = (post.type ?? "").trim().toLowerCase();
  if (t === "series") return "series";
  if (t === "movie" || t === "singlevideo") return "movie";
  return "other";
}

const ADD_RECENTS_KEY = "circleflix-add-recents";
const EMPTY_RESULTS: PostSummaryOut[] = [];

function readAddRecents(): string[] {
  try {
    const raw = window.localStorage.getItem(ADD_RECENTS_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    // Collapse typing fragments stored by older builds on load.
    return cleanRecentSearches(
      parsed.filter((v): v is string => typeof v === "string"),
    );
  } catch {
    return [];
  }
}

function HomeFeedRails({
  onPick,
}: {
  onPick: (post: PostSummaryOut) => void;
}) {
  const feed = useHomeFeed();
  if (!feed.data) return null;
  return (
    <div className="space-y-5">
      <FeedRail title="Most viewed on CircleFTP" posts={feed.data.most_visited} onPick={onPick} />
      <FeedRail title="Latest uploads" posts={feed.data.latest} onPick={onPick} />
    </div>
  );
}

function FeedRail({
  title,
  posts,
  onPick,
}: {
  title: string;
  posts: PostSummaryOut[];
  onPick: (post: PostSummaryOut) => void;
}) {
  if (posts.length === 0) return null;
  return (
    <section aria-label={title} className="space-y-2">
      <h3 className="text-sm font-medium text-text">{title}</h3>
      <div className="flex snap-x gap-3 overflow-x-auto pb-2">
        {posts.map((post) => (
          <button
            key={post.post_id}
            type="button"
            onClick={() => onPick(post)}
            className="group w-32 shrink-0 snap-start text-left focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
          >
            <RailThumb post={post} />
            <span className="mt-1.5 block truncate text-xs font-medium text-text">
              {post.name || `Post ${post.post_id}`}
            </span>
            <span className="block truncate text-[11px] text-muted">
              {[post.year, post.quality].filter(Boolean).join(" · ")}
            </span>
          </button>
        ))}
      </div>
    </section>
  );
}

function SearchResultRow({
  post,
  selected = false,
  inLibrary = false,
  highlightQuery = "",
  onPick,
  duplicateCount = 1,
}: {
  post: PostSummaryOut;
  selected?: boolean;
  inLibrary?: boolean;
  highlightQuery?: string;
  onPick: (post: PostSummaryOut) => void;
  duplicateCount?: number;
}) {
  return (
    <li>
      <Button
        type="button"
        variant="ghost"
        size="sm"
        onClick={() => onPick(post)}
        aria-current={selected ? "true" : undefined}
        className={`w-full justify-start gap-3 py-2 text-left hover:bg-surface2 ${
          selected
            ? "bg-surface2 shadow-[inset_0_0_0_1px_var(--color-border-strong)]"
            : ""
        }`}
      >
        <ThumbImage post={post} />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-medium text-text">
            {highlightMatch(post.name || `Post ${post.post_id}`, highlightQuery)}
          </span>
          <span
            className="cf-numeric block truncate text-xs text-muted"
            title={[
              ...metaParts(post),
              duplicateCount > 1 ? `${duplicateCount} uploads` : null,
              post.categories.length > 0
                ? `Categories: ${post.categories.join(", ")}`
                : null,
            ]
              .filter(Boolean)
              .join(" · ")}
          >
            {[
              ...metaParts(post),
              duplicateCount > 1 ? `×${duplicateCount} uploads` : null,
            ]
              .filter(Boolean)
              .join(" · ") || "Unknown"}
          </span>
        </span>
        {inLibrary ? (
          <span className="shrink-0 rounded-full border border-success/50 px-2 py-0.5 text-[11px] font-medium text-success">
            In library
          </span>
        ) : null}
      </Button>
    </li>
  );
}

function scrollBehavior(): ScrollBehavior {
  return window.matchMedia("(prefers-reduced-motion: reduce)").matches
    ? "auto"
    : "smooth";
}

function SpacePreflightWarning({
  neededBytes,
  freeBytes,
}: {
  neededBytes: number | null;
  freeBytes: number | null;
}) {
  if (neededBytes == null || freeBytes == null || neededBytes <= freeBytes) {
    return null;
  }
  return (
    <div
      role="alert"
      className="flex items-start gap-2 rounded-md border border-accent-text bg-surface2 px-3 py-2 text-sm text-text"
    >
      <AlertTriangle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-accent-text" />
      <span>
        Needs {formatBytes(neededBytes)} · {formatBytes(freeBytes)} free on
        this machine. The server will refuse downloads that don&apos;t fit.
      </span>
    </div>
  );
}

export function AddPage() {
  const navigate = useNavigate();
  const location = useLocation();
  const [searchParams, setSearchParams] = useSearchParams();
  const toast = useToast();
  const resolveSource = useResolveSource();
  const addTitle = useAddTitle();
  // Arrow-key roving across search result rows (focus only; Enter picks).
  const resultsGrid = useSpatialGrid<HTMLUListElement>();

  const initialUrl = searchParams.get("url") ?? "";
  // Global search deep link: /add?post=<id>. The clicked post summary may
  // arrive via router state; a fresh/direct load falls back to a minimal
  // summary and the resolve below fills in (or errors in the modal).
  const requestedPostParam = searchParams.get("post");
  const requestedPostId =
    requestedPostParam != null && /^\d+$/.test(requestedPostParam.trim())
      ? Number(requestedPostParam.trim())
      : null;
  const navPost = (location.state as { post?: PostSummaryOut } | null)?.post;
  const statePost =
    requestedPostId != null && navPost && navPost.post_id === requestedPostId
      ? navPost
      : null;
  const handledPostIdRef = useRef<number | null>(null);
  // Last picked post, kept so Forward (Back-close then Forward) reopens
  // the modal with its real name/thumb instead of the minimal deep-link
  // placeholder summary.
  const lastPickedPostRef = useRef<PostSummaryOut | null>(null);
  // Tab is URL-backed (?tab=url; search is the default and omitted) so a
  // copied /add link lands on the same tab. ?post= still wins: its mount
  // effect below switches to Search regardless of the tab param.
  const [tab, setTab] = useState<"search" | "url">(() => {
    const tabParam = searchParams.get("tab");
    if (tabParam === "url" || tabParam === "search") return tabParam;
    return initialUrl ? "url" : "search";
  });

  const handleTabChange = (value: "search" | "url") => {
    setTab(value);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (value === "search") next.delete("tab");
        else next.set("tab", value);
        return next;
      },
      { replace: true, preventScrollReset: true },
    );
  };
  const [searchQuery, setSearchQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const postSearch = usePostSearch(debouncedQuery);
  const statsQuery = useLibraryStats();
  const [url, setUrl] = useState(initialUrl);
  const [preview, setPreview] = useState<ResolveOut | null>(null);
  const [resolveError, setResolveError] = useState<string | null>(null);
  const [addError, setAddError] = useState<string | null>(null);
  // Index into preview.qualities, or -1 for "any quality".
  const [qualityIndex, setQualityIndex] = useState<number>(-1);
  const autoResolvedRef = useRef(false);
  // Monotonic resolve token: only the latest resolve/cancel may
  // write preview state; a slow earlier response landing last is
  // dropped instead of overwriting the current selection.
  const resolveSeqRef = useRef(0);
  const [selectedPost, setSelectedPost] = useState<PostSummaryOut | null>(null);
  const [showAllResults, setShowAllResults] = useState(false);
  const [typeFilter, setTypeFilter] = useState<"all" | "movie" | "series">(
    "all",
  );
  const [suggestOpen, setSuggestOpen] = useState(false);
  const titlesQuery = useTitles();
  // Shared cache with HomeFeedRails: lets the empty state offer a
  // retry when the feed itself failed (rails just render nothing).
  const homeFeedQuery = useHomeFeed();
  const [recentSearches, setRecentSearches] = useState<string[]>(() =>
    readAddRecents(),
  );
  const recordRecentSearch = useCallback((query: string) => {
    setRecentSearches((prev) => {
      const next = addRecentSearch(prev, query);
      try {
        window.localStorage.setItem(ADD_RECENTS_KEY, JSON.stringify(next));
      } catch {
        // Storage unavailable: recents are best-effort.
      }
      return next;
    });
  }, []);
  const clearRecentSearches = useCallback(() => {
    setRecentSearches([]);
    try {
      window.localStorage.removeItem(ADD_RECENTS_KEY);
    } catch {
      // Storage unavailable: in-memory state is already cleared.
    }
  }, []);
  // A completed remote search becomes a recent-search chip.
  const recordedQueryRef = useRef("");
  useEffect(() => {
    const q = debouncedQuery.trim();
    if (postSearch.isSuccess && q.length >= 2 && recordedQueryRef.current !== q) {
      recordedQueryRef.current = q;
      recordRecentSearch(q);
    }
  }, [postSearch.isSuccess, debouncedQuery, recordRecentSearch]);
  const previewRef = useRef<HTMLDivElement | null>(null);
  const dialogRef = useRef<HTMLDialogElement | null>(null);
  const suggestContainerRef = useRef<HTMLDivElement | null>(null);
  const suggestBlurTimerRef = useRef<number | null>(null);

  const cancelSuggestBlur = useCallback(() => {
    if (suggestBlurTimerRef.current != null) {
      window.clearTimeout(suggestBlurTimerRef.current);
      suggestBlurTimerRef.current = null;
    }
  }, []);

  useEffect(() => () => cancelSuggestBlur(), [cancelSuggestBlur]);

  const handleSuggestBlur = (event: React.FocusEvent) => {
    const next = event.relatedTarget as Node | null;
    if (next && suggestContainerRef.current?.contains(next)) return;
    cancelSuggestBlur();
    suggestBlurTimerRef.current = window.setTimeout(() => {
      suggestBlurTimerRef.current = null;
      setSuggestOpen(false);
    }, 150);
  };

  const resolveUrl = useCallback(
    (value: string) => {
      const trimmed = value.trim();
      if (!trimmed) return;
      const mySeq = ++resolveSeqRef.current;
      setResolveError(null);
      setAddError(null);
      setPreview(null);
      resolveSource.mutate(
        { url: trimmed },
        {
          onSuccess: (data) => {
            if (resolveSeqRef.current !== mySeq) return;
            setPreview(data);
            setQualityIndex(data.qualities.length === 1 ? 0 : -1);
          },
          onError: (error) => {
            if (resolveSeqRef.current !== mySeq) return;
            setResolveError(detailOf(error, "Could not resolve that URL."));
          },
        },
      );
    },
    // resolveSource is a stable mutation object per render cycle; the
    // callback identity only needs to be stable enough for the mount effect.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  );

  // Arriving from Browse (?url=): prefill and auto-resolve once on mount.
  useEffect(() => {
    if (initialUrl && !autoResolvedRef.current) {
      autoResolvedRef.current = true;
      resolveUrl(initialUrl);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [initialUrl]);

  // Debounce search typing (400ms); the query itself is user-driven.
  useEffect(() => {
    const timer = setTimeout(() => setDebouncedQuery(searchQuery), 400);
    return () => clearTimeout(timer);
  }, [searchQuery]);

  const prevDebouncedQueryRef = useRef(debouncedQuery);

  // A new search query returns to the (capped) results list. Skip the
  // mount run (incl. the StrictMode dev double-effect): it would clear a
  // pick made by a later mount effect (the ?post= deep link) in the same
  // flush. Only an actual query change clears the current pick.
  useEffect(() => {
    if (debouncedQuery === prevDebouncedQueryRef.current) return;
    prevDebouncedQueryRef.current = debouncedQuery;
    setShowAllResults(false);
    setTypeFilter("all");
    setSelectedPost(null);
    setPreview(null);
    setResolveError(null);
    setAddError(null);
  }, [debouncedQuery]);

  // Paste-URL tab only: keep its inline preview in view when ready.
  // The search tab preview lives in a modal and must not scroll the page.
  useEffect(() => {
    if (preview && tab === "url") {
      previewRef.current?.scrollIntoView({
        behavior: scrollBehavior(),
        block: "start",
      });
    }
  }, [preview, tab]);

  // Search pick modal: open instantly when a result is picked (even
  // before resolve finishes); close whenever the pick is cleared.
  useLayoutEffect(() => {
    const dialog = dialogRef.current;
    if (!dialog) return;
    if (selectedPost && tab === "search") {
      if (!dialog.open) dialog.showModal();
    } else if (dialog.open) {
      dialog.close();
    }
  }, [selectedPost, tab]);

  const handleResolve = (event: React.FormEvent) => {
    event.preventDefault();
    resolveUrl(url);
  };

  // Picker opens the preview modal AND pushes ?post=<id> as a real
  // history entry (preventScrollReset: results stay put behind the
  // modal). Back then lands on the previous entry without the param —
  // the param-absent effect below clears the pick and the layout effect
  // closes the dialog; Forward returns to the ?post= entry and the
  // deep-link effect reopens it. Deep-linked posts pass
  // pushParam: false because their entry already carries the param.
  const handlePickResult = (
    post: PostSummaryOut,
    options: { pushParam?: boolean } = {},
  ) => {
    const contentUrl = `http://new.circleftp.net/content/${post.post_id}`;
    handledPostIdRef.current = post.post_id;
    lastPickedPostRef.current = post;
    setSelectedPost(post);
    setUrl(contentUrl);
    resolveUrl(contentUrl);
    if (options.pushParam !== false) {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.set("post", String(post.post_id));
          return next;
        },
        { preventScrollReset: true },
      );
    }
  };

  // Arriving from global search (?post=): switch to Search and open the
  // pick modal for that post once, reusing the normal pick flow (resolve
  // by content URL; failures surface inline in the modal).
  useEffect(() => {
    if (requestedPostId == null) return;
    if (handledPostIdRef.current === requestedPostId) return;
    handledPostIdRef.current = requestedPostId;
    setTab("search");
    // ?post= wins over ?tab=: drop a stale tab param (replace) so the URL
    // truthfully describes the Search view the modal sits on.
    setSearchParams(
      (prev) => {
        if (!prev.has("tab")) return prev;
        const next = new URLSearchParams(prev);
        next.delete("tab");
        return next;
      },
      { replace: true, preventScrollReset: true },
    );
    const lastPicked = lastPickedPostRef.current;
    const post: PostSummaryOut = statePost ??
      (lastPicked && lastPicked.post_id === requestedPostId ? lastPicked : null) ?? {
        post_id: requestedPostId,
        name: `Post ${requestedPostId}`,
        year: null,
        quality: null,
        type: "",
        image_url: null,
        image_filename: null,
        categories: [],
        tags: [],
      };
    handlePickResult(post, { pushParam: false });
    // handlePickResult is the existing pick flow (set post + resolve URL).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [requestedPostId]);

  // Local cancel of the waiting state; bumping the sequence token
  // makes any in-flight resolve callback a no-op when it lands.
  const handleCancelResolve = useCallback(() => {
    resolveSeqRef.current++;
    resolveSource.reset();
    setResolveError(null);
    setPreview(null);
    setSelectedPost(null);
  }, [resolveSource]);

  const handleRetryResolve = () => {
    if (!selectedPost) return;
    const contentUrl = `http://new.circleftp.net/content/${selectedPost.post_id}`;
    setUrl(contentUrl);
    resolveUrl(contentUrl);
  };

  // Clears the search pick and its preview state (results stay cached).
  const clearSearchSelection = useCallback(() => {
    setSelectedPost(null);
    setPreview(null);
    setResolveError(null);
    setAddError(null);
    setQualityIndex(-1);
  }, []);

  // Back from a ?post= entry: the param disappears while this page (and
  // its search query/results state) stays mounted — clear the pick so
  // the dialog layout effect closes the modal in place instead of the
  // browser leaving the page. Resetting handledPostIdRef lets Forward
  // (param returns) reopen via the deep-link effect above.
  const prevRequestedPostIdRef = useRef<number | null>(requestedPostId);
  useEffect(() => {
    const prev = prevRequestedPostIdRef.current;
    prevRequestedPostIdRef.current = requestedPostId;
    if (prev != null && requestedPostId == null) {
      handledPostIdRef.current = null;
      clearSearchSelection();
    }
  }, [requestedPostId, clearSearchSelection]);

  // Single funnel for every modal dismissal that reaches the DOM dialog
  // "close" event (Esc, backdrop via handleCloseModal, Cancel). Unlike
  // the old onClose it also deletes ?post= from the CURRENT entry
  // (replace), so Esc-dismissing never leaves a stale param behind for
  // Forward to resurrect — the explicit-close semantics differ from
  // Back-close, which leaves the ?post= entry intact in the forward
  // stack. Idempotent when handleCloseModal already deleted it, and a
  // no-op when the close was programmatic after Back (param already
  // absent on the entry we landed on).
  const handleDialogClose = useCallback(() => {
    handledPostIdRef.current = null;
    // Only touch the URL when this entry actually carries ?post= (Esc on
    // a live modal). Programmatic closes after Back land on an entry
    // without it, and handleCloseModal already deleted it on the
    // explicit-close path — skip the setter entirely in both cases so
    // no stray replace navigation is issued.
    if (searchParams.has("post")) {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete("post");
          return next;
        },
        { replace: true, preventScrollReset: true },
      );
    }
    clearSearchSelection();
  }, [clearSearchSelection, setSearchParams, searchParams]);

  const handleCloseModal = () => {
    // Drop ?post= so the same deep link can be followed again later.
    handledPostIdRef.current = null;
    setSearchParams(
      (prev) => {
        if (!prev.has("post")) return prev;
        const next = new URLSearchParams(prev);
        next.delete("post");
        return next;
      },
      { replace: true, preventScrollReset: true },
    );
    if (dialogRef.current?.open) {
      // The dialog "close" handler clears the pick state.
      dialogRef.current.close();
    } else {
      clearSearchSelection();
    }
  };

  const allResults = postSearch.data?.results ?? EMPTY_RESULTS;
  const typeCounts = {
    all: allResults.length,
    movie: allResults.filter((p) => postKindOf(p) === "movie").length,
    series: allResults.filter((p) => postKindOf(p) === "series").length,
  };
  const filteredResults = useMemo(
    () =>
      typeFilter === "all"
        ? allResults
        : allResults.filter((p) => postKindOf(p) === typeFilter),
    [allResults, typeFilter],
  );
  const dedupedResults = useMemo(
    () => dedupePosts(filteredResults),
    [filteredResults],
  );
  const visibleResults = showAllResults
    ? dedupedResults
    : dedupedResults.slice(0, 12);
  // "In library" badge: normalized name match, with year agreement
  // required only when both sides carry a year.
  const postInLibrary = (post: PostSummaryOut): boolean => {
    const key = normTitleKey(post.name || "");
    if (!key) return false;
    const postYear = post.year?.trim();
    return (titlesQuery.data ?? []).some(
      (t) =>
        normTitleKey(t.name) === key &&
        (!postYear || t.year == null || String(t.year) === postYear),
    );
  };
  // Instant suggestions while the remote search is in flight:
  // library titles matching the typed text (prefix first), then
  // recent searches containing it.
  const suggestionQuery = searchQuery.trim().toLowerCase();
  const suggestionsVisible =
    suggestOpen &&
    suggestionQuery.length >= 1 &&
    !(
      debouncedQuery.trim().toLowerCase() === suggestionQuery &&
      postSearch.isSuccess
    );
  const librarySuggestions = rankNamesForQuery(
    searchQuery,
    titlesQuery.data ?? [],
  ).slice(0, 4);
  const didYouMean =
    postSearch.isSuccess && allResults.length === 0
      ? bestDidYouMeanForQuery(
          debouncedQuery,
          (titlesQuery.data ?? []).map((t) => t.name),
        )
      : null;
  const recentSuggestions = recentSearches
    .filter(
      (q) =>
        q.toLowerCase().includes(suggestionQuery) &&
        q.toLowerCase() !== suggestionQuery,
    )
    .slice(0, 3);
  // True from the instant a search result is picked until its preview
  // or an error arrives (also covers the pre-mutation frame).
  const modalResolving =
    selectedPost != null && preview == null && resolveError == null;

  const selectedQuality: string | null =
    preview && qualityIndex >= 0 && qualityIndex < preview.qualities.length
      ? (preview.qualities[qualityIndex]?.quality ?? null)
      : null;
  const selectedQualityTotalBytes: number | null = preview
    ? qualityIndex >= 0
      ? (preview.qualities[qualityIndex]?.total_bytes ??
        preview.total_bytes)
      : preview.total_bytes
    : null;

  // Preview header + folder counts must follow the quality pick: with a
  // quality selected they show that quality's aggregate (and per-folder
  // filtered counts), not the all-qualities totals — otherwise the
  // space warning says one number while the header/folders say another.
  const selectedQualityEntry =
    preview && qualityIndex >= 0 && qualityIndex < preview.qualities.length
      ? preview.qualities[qualityIndex]
      : null;
  const displayEpisodeCount = selectedQualityEntry
    ? selectedQualityEntry.episode_count
    : (preview?.episode_count ?? 0);
  const displayTotalBytes = selectedQualityEntry
    ? selectedQualityEntry.total_bytes
    : (preview?.total_bytes ?? null);
  const folderDisplayCounts = (
    folder: PreviewFolderOut,
  ): { count: number; totalBytes: number | null } => {
    if (!selectedQualityEntry) {
      return { count: folder.episodes.length, totalBytes: folder.total_bytes };
    }
    const episodes = folder.episodes.filter(
      (episode) =>
        (episode.quality ?? null) === (selectedQualityEntry.quality ?? null),
    );
    return {
      count: episodes.length,
      totalBytes: episodes.every((episode) => episode.size_bytes != null)
        ? episodes.reduce((sum, episode) => sum + (episode.size_bytes ?? 0), 0)
        : null,
    };
  };

  const handleAdd = (asSeparateTitle = false) => {
    if (!preview || preview.episode_count === 0) return;
    setAddError(null);
    const dupTitleID = preview.possible_duplicate?.title_id;
    addTitle.mutate(
      {
        source_url: preview.url,
        quality: selectedQuality,
        ...(asSeparateTitle ? { as_separate_title: true } : {}),
      },
      {
        onSuccess: (title) => {
          // Only claim a merge when the server returned the existing
          // title; a zero-matched fallback creates a separate title.
          const mergedIntoExisting =
            !asSeparateTitle && dupTitleID != null && title.id === dupTitleID;
          toast.success(
            mergedIntoExisting
              ? `Added ${title.name} — new source is now primary; history moved`
              : `Added ${title.name} to your library`,
          );
          handleCloseModal();
          clearSearchSelection();
          navigate(titlePath(title));
        },
        onError: (error) =>
          setAddError(detailOf(error, "Could not add this title.")),
      },
    );
  };


  const collectionOnly =
    preview != null &&
    preview.episode_count === 0 &&
    preview.folders.some((folder) => folder.subfolders.length > 0);

  return (
    <section className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-xl font-semibold text-text">Add a title</h1>
        <p className="text-sm text-muted">
          Search CircleFTP or paste a folder URL, then add it to your
          library.
        </p>
      </div>

      <SegmentedControl
        ariaLabel="Add source"
        value={tab}
        onChange={handleTabChange}
        className="max-sm:flex max-sm:w-full max-sm:[&>button]:flex-1"
        options={[
          { value: "search", label: "Search CircleFTP" },
          { value: "url", label: "Paste folder URL" },
        ]}
      />

      {tab === "search" ? (
        <div className="space-y-3">
          <div ref={suggestContainerRef} className="relative">
          <label className="block min-w-0">
            <span className="sr-only">Search CircleFTP</span>
            <span className="relative block">
              <Search
                aria-hidden="true"
                className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted"
              />
              <input
                autoFocus
                type="search"
                value={searchQuery}
                onChange={(event) => {
                  setSearchQuery(event.target.value);
                  setSuggestOpen(true);
                }}
                onFocus={() => {
                  cancelSuggestBlur();
                  setSuggestOpen(true);
                }}
                onBlur={handleSuggestBlur}
                placeholder="Search CircleFTP"
                className={`w-full rounded-md border border-border bg-surface py-2.5 pr-3 pl-9 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text ${searchQuery !== "" ? "pr-11" : ""}`}
              />
              {searchQuery !== "" ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => setSearchQuery("")}
                  aria-label="Clear search"
                  className="absolute top-1/2 right-1 min-w-11 -translate-y-1/2 px-2"
                  icon={<X aria-hidden="true" className="size-4" />}
                />
              ) : null}
            </span>
          </label>
          {suggestionsVisible &&
          librarySuggestions.length + recentSuggestions.length > 0 ? (
            <div
              onFocus={cancelSuggestBlur}
              onBlur={handleSuggestBlur}
              className="absolute inset-x-0 top-full z-20 mt-1 overflow-hidden rounded-lg border border-border bg-surface shadow-dialog"
            >
              {librarySuggestions.length > 0 ? (
                <>
                  <p className="px-3 pt-2 pb-1 text-[11px] font-semibold tracking-wide text-muted uppercase">
                    In your library
                  </p>
                  {librarySuggestions.map((t) => (
                    <button
                      key={t.id}
                      type="button"
                      onMouseDown={(e) => e.preventDefault()}
                      onClick={() => {
                        setSuggestOpen(false);
                        navigate(titlePath(t));
                      }}
                      className="flex min-h-11 w-full items-center gap-3 px-3 py-2 text-left transition-colors duration-[var(--dur-hover)] hover:bg-surface2 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent-text"
                    >
                      {posterUrl(t) ? (
                        <img
                          src={posterUrl(t) ?? undefined}
                          alt=""
                          className="h-10 w-7 shrink-0 rounded object-cover"
                        />
                      ) : (
                        <span className="flex h-10 w-7 shrink-0 items-center justify-center rounded bg-surface2 text-muted">
                          <ImageIcon aria-hidden="true" className="size-4" />
                        </span>
                      )}
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm text-text">
                          {highlightMatch(t.name, searchQuery)}
                        </span>
                        <span className="block text-xs text-muted">
                          {[t.year, t.kind === "tv" ? "TV" : "Movie"]
                            .filter(Boolean)
                            .join(" · ")}
                        </span>
                      </span>
                    </button>
                  ))}
                </>
              ) : null}
              {recentSuggestions.length > 0 ? (
                <>
                  <div className="flex items-center justify-between px-3 pt-2 pb-1">
                    <p className="text-[11px] font-semibold tracking-wide text-muted uppercase">
                      Recent searches
                    </p>
                    <button
                      type="button"
                      onMouseDown={(e) => e.preventDefault()}
                      onClick={clearRecentSearches}
                      aria-label="Clear recent searches"
                      className="min-h-11 rounded-sm px-2 text-xs font-medium text-muted transition-colors duration-[var(--dur-hover)] hover:text-text focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent-text"
                    >
                      Clear
                    </button>
                  </div>
                  {recentSuggestions.map((q) => (
                    <button
                      key={q}
                      type="button"
                      onMouseDown={(e) => e.preventDefault()}
                      onClick={() => {
                        setSearchQuery(q);
                        setDebouncedQuery(q);
                        setSuggestOpen(false);
                      }}
                      className="flex min-h-11 w-full items-center gap-3 px-3 py-2 text-left transition-colors duration-[var(--dur-hover)] hover:bg-surface2 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent-text"
                    >
                      <History aria-hidden="true" className="size-4 shrink-0 text-muted" />
                      <span className="truncate text-sm text-text">
                        {highlightMatch(q, searchQuery)}
                      </span>
                    </button>
                  ))}
                </>
              ) : null}
            </div>
          ) : null}
          </div>
          {searchQuery.trim().length > 0 && searchQuery.trim().length < 2 ? (
            <p className="text-xs text-muted">Type at least 2 characters</p>
          ) : null}
          {/* A disabled query reports isPending:true, so gate on the
              query length alone (not isPending) for the idle state. */}
          {debouncedQuery.trim().length < 2 && !postSearch.data ? (
            <div className="mx-auto max-w-xl rounded-lg border border-border bg-surface px-4 py-5 text-center">
              <p className="text-sm font-medium text-text">Nothing searched yet</p>
              <p className="mt-1 text-sm text-muted">
                Try a few words from the name.
              </p>
              {recentSearches.length > 0 ? (
                <div className="mt-4 flex flex-wrap items-center justify-center gap-2">
                  <span className="text-xs font-medium text-muted">
                    Recent searches
                  </span>
                  {recentSearches.map((q) => (
                    <Button
                      key={q}
                      type="button"
                      variant="secondary"
                      size="sm"
                      className="rounded-full"
                      onClick={() => {
                        setSearchQuery(q);
                        setDebouncedQuery(q);
                      }}
                    >
                      {q}
                    </Button>
                  ))}
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    aria-label="Clear recent searches"
                    onClick={clearRecentSearches}
                  >
                    Clear
                  </Button>
                </div>
              ) : null}
              <div className="mt-4 flex flex-wrap justify-center gap-2">
                <Button variant="secondary" size="sm" to="/browse">
                  Browse archive
                </Button>
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={() => handleTabChange("url")}
                >
                  Paste a folder URL
                </Button>
                {homeFeedQuery.failureCount > 0 ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    aria-label="Retry loading latest uploads"
                    disabled={homeFeedQuery.isFetching}
                    onClick={() => void homeFeedQuery.refetch()}
                  >
                    Retry latest uploads
                  </Button>
                ) : null}
              </div>
            </div>
          ) : null}
          {searchQuery.trim().length === 0 && tab === "search" ? (
            <HomeFeedRails
              onPick={(post) => handlePickResult(post, { pushParam: false })}
            />
          ) : null}
          {postSearch.isPending && debouncedQuery.trim().length >= 2 ? (
            <div
              aria-busy="true"
              aria-label="Searching CircleFTP"
              className="space-y-1"
            >
              <p className="text-meta text-muted">Searching CircleFTP…</p>
              {[0, 1, 2].map((i) => (
                <div key={i} className="flex items-center gap-3 py-2">
                  <Skeleton className="h-18 w-12 shrink-0 rounded-md" />
                  <div className="min-w-0 flex-1 space-y-1.5">
                    <Skeleton className="h-3.5 w-2/3" />
                    <Skeleton className="h-3 w-1/3" />
                  </div>
                </div>
              ))}
            </div>
          ) : null}
          {postSearch.isError ? (
            <ErrorState
              message={detailOf(postSearch.error, "Could not search CircleFTP.")}
            />
          ) : null}
          {postSearch.isSuccess &&
          debouncedQuery.trim().length >= 2 &&
          (postSearch.data?.results.length ?? 0) === 0 ? (
            <div className="rounded-lg border border-border bg-surface px-4 py-6 text-center">
              <p className="text-sm font-medium text-text">
                No results for &ldquo;{debouncedQuery.trim()}&rdquo;
              </p>
              <p className="mt-1 text-sm text-muted">
                Check the spelling, or try fewer words.
              </p>
              {didYouMean ? (
                <p className="mt-2 text-sm text-muted">
                  Did you mean:{" "}
                  <button
                    type="button"
                    className="font-medium text-accent-text underline underline-offset-2 outline-none focus-visible:outline-2 focus-visible:outline-accent-text"
                    onClick={() => {
                      setSearchQuery(didYouMean);
                      setDebouncedQuery(didYouMean);
                    }}
                  >
                    {didYouMean}
                  </button>
                  ?
                </p>
              ) : null}
              <div className="mt-3 flex flex-wrap justify-center gap-2">
                <Button variant="secondary" size="sm" to="/browse">
                  Browse archive
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => setSearchQuery("")}
                >
                  Clear search
                </Button>
              </div>
            </div>
          ) : null}
          {postSearch.data && allResults.length > 0 ? (
            <>
              <SegmentedControl
                ariaLabel="Filter results by type"
                value={typeFilter}
                onChange={setTypeFilter}
                compact
                options={[
                  { value: "all", label: `All · ${typeCounts.all}` },
                  { value: "movie", label: `Movies · ${typeCounts.movie}` },
                  { value: "series", label: `Series · ${typeCounts.series}` },
                ]}
              />
              <ul
                ref={resultsGrid.ref}
                onKeyDown={resultsGrid.onKeyDown}
                onFocus={resultsGrid.onFocus}
                className={`divide-y divide-border transition-opacity duration-[var(--dur-hover)] ${postSearch.isFetching ? "opacity-60" : ""}`}
              >
                {visibleResults.map(({ post, count }) => (
                  <SearchResultRow
                    key={post.post_id}
                    post={post}
                    selected={selectedPost?.post_id === post.post_id}
                    inLibrary={postInLibrary(post)}
                    highlightQuery={debouncedQuery}
                    onPick={handlePickResult}
                    duplicateCount={count}
                  />
                ))}
              </ul>
              <p className="text-meta text-muted">
                ↑↓ to move · Enter to open
              </p>
              {dedupedResults.length > 12 ? (
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => setShowAllResults((value) => !value)}
                  aria-expanded={showAllResults}
                  icon={
                    showAllResults ? (
                      <ChevronUp aria-hidden="true" className="size-4" />
                    ) : (
                      <ChevronDown aria-hidden="true" className="size-4" />
                    )
                  }
                >
                  {showAllResults
                    ? "Show fewer results"
                    : `Show all ${dedupedResults.length} results`}
                </Button>
              ) : null}
            </>
          ) : null}
        </div>
      ) : null}

      {tab === "url" ? (
      <form onSubmit={handleResolve} className="flex flex-col gap-3 sm:flex-row sm:items-center">
        <label className="min-w-0 flex-1">
          <span className="sr-only">CircleFTP source URL</span>
          <input
            autoFocus
            type="url"
            value={url}
            onChange={(event) => setUrl(event.target.value)}
            placeholder="http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"
            required
            className="w-full rounded-md border border-border bg-surface px-3 py-2.5 font-mono text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text"
          />
        </label>
        <Button
          type="submit"
          variant="primary"
          loading={resolveSource.isPending}
          disabled={url.trim() === ""}
          className="max-sm:w-full max-sm:justify-center"
          icon={<Search aria-hidden="true" className="size-4" />}
        >
          {resolveSource.isPending ? "Checking…" : "Preview"}
        </Button>
      </form>
      ) : null}

      <div ref={previewRef} className="scroll-mt-4 space-y-5">
        {tab === "url" && resolveSource.isPending ? (
          <div aria-busy="true" aria-label="Resolving source" className="space-y-3">
            <ResolveSteps onCancel={handleCancelResolve} />
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-16 w-full" />
          </div>
        ) : null}

        {tab === "url" && resolveError ? (
          <ErrorState message={humanResolveError(resolveError)} />
        ) : null}

      {tab === "url" && preview && !resolveSource.isPending ? (
        <div className="cf-page-enter space-y-5 rounded-lg border border-border bg-surface p-4 sm:p-5">
          <div className="space-y-2">
            <h2 className="text-base font-semibold text-text">Preview</h2>
            <p className="text-sm text-muted">
              {preview.kind_guess === "tv"
                ? "TV series"
                : preview.kind_guess === "movie"
                  ? "Movie"
                  : "Unknown kind"}{" "}
              {preview.kind_guess !== "movie" ? (
                <>
                  · {displayEpisodeCount}{" "}
                  {displayEpisodeCount === 1 ? "episode" : "episodes"}
                </>
              ) : null}
              {" · "}
              {displayTotalBytes != null
                ? formatBytes(displayTotalBytes)
                : "size unknown for some files"}
            </p>
            <DerivedNameNote />
          </div>

          <SpacePreflightWarning
            neededBytes={selectedQualityTotalBytes}
            freeBytes={statsQuery.data?.free_bytes ?? null}
          />

          {preview.possible_duplicate ? (
            <DuplicateWarning duplicate={preview.possible_duplicate} />
          ) : null}

          {collectionOnly ? (
            <div
              role="alert"
              className="flex items-start gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-muted"
            >
              <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
              <span>
                This looks like a collection folder containing subfolders, not
                a title folder. Paste a direct season or movie folder URL
                instead.
              </span>
            </div>
          ) : null}

          <div className="space-y-3">
            <h3 className="text-sm font-medium text-text">Folders</h3>
            <ul className="space-y-2">
              {preview.folders.map((folder, idx) => (
                <li
                  key={folder.base_url}
                  className="rounded-md border border-border bg-surface2 px-3 py-2"
                >
                  <p className="flex items-center gap-2 text-sm text-text">
                    <FolderOpen
                      aria-hidden="true"
                      className="size-4 shrink-0 text-muted"
                    />
                    <span className="truncate" title={folder.base_url}>
                      {[
                        folder.host,
                        folder.season_number != null
                          ? `Season ${folder.season_number}`
                          : null,
                        folder.season_number != null
                          ? null
                          : folder.kind_guess,
                      ]
                        .filter(Boolean)
                        .join(" · ")}
                    </span>
                  </p>
                  <p className="mt-1 text-xs text-muted">
                    {folderDisplayCounts(folder).count}{" "}
                    {folderDisplayCounts(folder).count === 1 ? "file" : "files"}
                    {" · "}
                    {folderDisplayCounts(folder).totalBytes != null
                      ? formatBytes(folderDisplayCounts(folder).totalBytes)
                      : "size unknown"}
                  </p>
                  {folder.subfolders.length > 0 ? (
                    <p className="mt-1 text-xs text-muted">
                      Subfolders: {folder.subfolders.join(", ")}
                    </p>
                  ) : null}
                </li>
              ))}
            </ul>
          </div>

          {preview.unmatched_filenames.length > 0 ? (
            <UnmatchedFilesNote filenames={preview.unmatched_filenames} />
          ) : null}

          <div className="sticky bottom-0 z-10 -mx-1 space-y-3 bg-bg/95 px-1 py-2 backdrop-blur-sm">
            <QualityChooser
                preview={preview}
                qualityIndex={qualityIndex}
                onChange={setQualityIndex}
                radioName="quality"
                defaultTotalBytes={displayTotalBytes}
              />

            {addError ? (
              <div
                role="alert"
                className="flex items-start gap-2 rounded-md border border-danger bg-surface2 px-3 py-2 text-sm text-danger"
              >
                <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                <span>{addError}</span>
              </div>
            ) : null}

            <div className="flex flex-wrap items-center gap-3">
              <Button
                type="button"
                variant="primary"
                loading={addTitle.isPending}
                disabled={preview.episode_count === 0 || qualityIndex < -1}
                onClick={() => handleAdd(false)}
                icon={<Plus aria-hidden="true" className="size-4" />}
              >
                {addTitle.isPending ? "Adding…" : "Add to library"}
              </Button>
              {preview.possible_duplicate ? (
                <Button
                  type="button"
                  variant="secondary"
                  loading={addTitle.isPending}
                  disabled={preview.episode_count === 0 || qualityIndex < -1}
                  onClick={() => handleAdd(true)}
                >
                  Add as separate title
                </Button>
              ) : null}
              <Button
                type="button"
                variant="secondary"
                onClick={() => {
                  setPreview(null);
                  setSelectedPost(null);
                  setAddError(null);
                  setQualityIndex(-1);
                }}
              >
                ← Edit URL
              </Button>
          </div>
          </div>
        </div>
        ) : null}
      </div>

      <dialog
        ref={dialogRef}
        aria-labelledby="search-preview-title"
        aria-describedby="search-preview-summary"
        onClose={handleDialogClose}
        onClick={(event) => {
          if (event.target === event.currentTarget) handleCloseModal();
        }}
        className="m-auto max-h-[85vh] w-[calc(100vw-2rem)] max-w-2xl overflow-hidden rounded-xl border border-border bg-surface p-0 text-text shadow-2xl backdrop:bg-black/70"
      >
        {selectedPost ? (
          <div className="flex max-h-[85vh] flex-col">
            <div className="flex shrink-0 items-start gap-3 border-b border-border px-5 py-4">
              <ThumbImage post={selectedPost} />
              <div className="min-w-0 flex-1">
                <h2
                  id="search-preview-title"
                  className="truncate text-base font-semibold text-text"
                >
                  {resolveError
                    ? "Preview unavailable"
                    : selectedPost.name || `Post ${selectedPost.post_id}`}
                </h2>
                <p className="text-sm text-muted">{postMeta(selectedPost)}</p>
                {selectedPost.categories.length > 0 ? (
                  <p
                    className="truncate text-xs text-muted"
                    title={selectedPost.categories.join(", ")}
                  >
                    {selectedPost.categories.join(", ")}
                  </p>
                ) : null}
              </div>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={handleCloseModal}
                aria-label="Close preview"
                className="min-w-11 shrink-0"
                icon={<X aria-hidden="true" className="size-5" />}
              />
            </div>

            <div className="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4">
              {modalResolving ? (
                <div
                  aria-busy="true"
                  aria-label="Resolving source"
                  className="space-y-3"
                >
                  <div id="search-preview-summary">
                    <ResolveSteps onCancel={handleCancelResolve} />
                  </div>
                  <Skeleton className="h-16 w-full" />
                  <Skeleton className="h-24 w-full" />
                  <Skeleton className="h-16 w-full" />
                  <Skeleton className="h-16 w-full" />
                </div>
              ) : resolveError ? (
                <div className="space-y-3">
                  <p id="search-preview-summary" className="text-sm text-muted">
                    Preview unavailable
                  </p>
                  <div
                    role="alert"
                    className="flex items-start gap-2 rounded-md border border-danger bg-surface2 px-3 py-2 text-sm text-danger"
                  >
                    <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                    <span>{humanResolveError(resolveError)}</span>
                  </div>
                  <Button
                    type="button"
                    variant="secondary"
                    onClick={handleRetryResolve}
                    disabled={resolveSource.isPending}
                  >
                    Retry
                  </Button>
                </div>
              ) : preview ? (
                <div className="space-y-4">
                  {preview.possible_duplicate ? (
            <DuplicateWarning duplicate={preview.possible_duplicate} />
          ) : null}

                  <div className="space-y-2">
                    <p id="search-preview-summary" className="text-sm text-muted">
                      {preview.kind_guess === "tv"
                        ? "TV series"
                        : preview.kind_guess === "movie"
                          ? "Movie"
                          : "Unknown kind"}{" "}
                      {preview.kind_guess !== "movie" ? (
                        <>
                          · {displayEpisodeCount}{" "}
                          {displayEpisodeCount === 1 ? "episode" : "episodes"}
                        </>
                      ) : null}
                      {" · "}
                      {displayTotalBytes != null
                        ? formatBytes(displayTotalBytes)
                        : "size unknown for some files"}
                    </p>
                    <DerivedNameNote />
                  </div>

                  <SpacePreflightWarning
                    neededBytes={selectedQualityTotalBytes}
                    freeBytes={statsQuery.data?.free_bytes ?? null}
                  />

                  {collectionOnly ? (
                    <div
                      role="alert"
                      className="flex items-start gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-muted"
                    >
                      <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                      <span>
                        This looks like a collection folder containing subfolders, not
                        a title folder. Paste a direct season or movie folder URL
                        instead.
                      </span>
                    </div>
                  ) : null}

                  <QualityChooser
              preview={preview}
              qualityIndex={qualityIndex}
              onChange={setQualityIndex}
              radioName="quality"
              defaultTotalBytes={displayTotalBytes}
            />

                  <div className="space-y-3">
                    <h3 className="text-sm font-medium text-text">Folders</h3>
                    <ul className="space-y-2">
                      {preview.folders.map((folder, idx) => (
                        <li
                          key={folder.base_url}
                          className="rounded-md border border-border bg-surface2 px-3 py-2"
                        >
                          <p className="flex items-center gap-2 text-sm text-text">
                            <Folder
                              aria-hidden="true"
                              className="size-4 shrink-0 text-muted"
                            />
                            <span className="truncate" title={folder.base_url}>
                              {[
                                folder.host,
                                folder.season_number != null
                                  ? `Season ${folder.season_number}`
                                  : null,
                                folder.season_number != null
                                  ? null
                                  : folder.kind_guess,
                              ]
                                .filter(Boolean)
                                .join(" · ")}
                            </span>
                          </p>
                          <p className="mt-1 text-xs text-muted">
                            {folderDisplayCounts(folder).count}{" "}
                            {folderDisplayCounts(folder).count === 1 ? "file" : "files"}
                            {" · "}
                            {folderDisplayCounts(folder).totalBytes != null
                              ? formatBytes(folderDisplayCounts(folder).totalBytes)
                              : "size unknown"}
                          </p>
                          {folder.subfolders.length > 0 ? (
                            <p className="mt-1 text-xs text-muted">
                              Subfolders: {folder.subfolders.join(", ")}
                            </p>
                          ) : null}
                        </li>
                      ))}
                    </ul>
                  </div>

                  {preview.unmatched_filenames.length > 0 ? (
            <UnmatchedFilesNote filenames={preview.unmatched_filenames} />
          ) : null}

                  

                  {addError ? (
                    <div
                      role="alert"
                      className="flex items-start gap-2 rounded-md border border-danger bg-surface2 px-3 py-2 text-sm text-danger"
                    >
                      <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                      <span>{addError}</span>
                    </div>
                  ) : null}
                </div>
              ) : (
                <div id="search-preview-summary">
                  <ResolveSteps onCancel={handleCancelResolve} />
                </div>
              )}
            </div>

            <div className="flex shrink-0 items-center justify-end gap-3 border-t border-border bg-surface px-5 py-3">
              {!resolveError && preview?.possible_duplicate ? (
                <Button
                  type="button"
                  variant="secondary"
                  loading={addTitle.isPending}
                  disabled={modalResolving || preview.episode_count === 0}
                  onClick={() => handleAdd(true)}
                >
                  Add as separate title
                </Button>
              ) : null}
              <Button
                type="button"
                variant="secondary"
                onClick={handleCloseModal}
              >
                Cancel
              </Button>
              {!resolveError ? (
                <Button
                  type="button"
                  variant="primary"
                  loading={addTitle.isPending}
                  onClick={() => handleAdd(false)}
                  disabled={
                    !preview || modalResolving || preview.episode_count === 0
                  }
                  icon={<Check aria-hidden="true" className="size-4" />}
                >
                  {modalResolving
                    ? "Resolving…"
                    : addTitle.isPending
                      ? "Adding…"
                      : "Add to library"}
                </Button>
              ) : null}
            </div>
          </div>
        ) : null}
      </dialog>
    </section>
  );
}
