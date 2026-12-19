import {
  AlertCircle,
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronUp,
  Copy,
  Folder,
  FolderOpen,
  Image as ImageIcon,
  Loader2,
  Plus,
  Search,
  X,
} from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useLocation, useNavigate, useSearchParams } from "react-router-dom";

import {
  ApiError,
  type PostSummaryOut,
  type PreviewFolderOut,
  type ResolveOut,
} from "../api/client";
import {
  useAddTitle,
  useLibraryStats,
  usePostSearch,
  useResolveSource,
} from "../api/hooks";
import { Button } from "../components/Button";
import { ErrorState } from "../components/ErrorState";
import { SegmentedControl } from "../components/SegmentedControl";
import { useToast } from "../components/Toast";
import { Skeleton } from "../components/Skeleton";
import { formatBytes, titlePath } from "../lib/format";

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

function postMeta(post: PostSummaryOut): string {
  return [post.year, post.quality, typeLabel(post.type)]
    .filter(Boolean)
    .join(" · ");
}

function ThumbImage({ post }: { post: PostSummaryOut }) {
  const [thumbError, setThumbError] = useState(false);
  const showImage = Boolean(post.image_filename) && !thumbError;
  // Placeholder box stays mounted behind the image: thumb proxy loads
  // can take seconds, and a bare empty gutter reads as a broken row.
  // The icon + surface box makes the wait look intentional; the image
  // covers it when it arrives.
  return (
    <span className="relative flex aspect-[2/3] h-18 w-12 shrink-0 items-center justify-center overflow-hidden rounded-md bg-surface2 text-muted">
      <ImageIcon aria-hidden="true" className="size-5" />
      {showImage ? (
        <img
          src={`/api/sources/thumb?file=${encodeURIComponent(post.image_filename ?? "")}`}
          alt=""
          width={48}
          height={72}
          loading="lazy"
          onError={() => setThumbError(true)}
          className="absolute inset-0 h-full w-full object-cover"
        />
      ) : null}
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
        className="peer size-4 cursor-pointer appearance-none rounded-full border border-muted bg-transparent checked:border-accent checked:bg-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      />
      <span
        aria-hidden="true"
        className="pointer-events-none absolute size-1.5 rounded-full bg-bg opacity-0 peer-checked:opacity-100"
      />
    </span>
  );
}

const RESOLVE_STEPS = ["Contacting CircleFTP", "Loading folder", "Reading posts"] as const;

/**
 * Staged resolve-wait storytelling (design spec §3 Add): the resolve
 * request is a single opaque fetch, so steps advance on elapsed time
 * while pending (mounted only for the request's lifetime — the
 * interval never runs at idle). Completed steps check off, the
 * current step spins, upcoming steps stay muted; a 30% hairline
 * pulses until the server reports real sizes in the preview.
 */
function ResolveSteps() {
  const [step, setStep] = useState(0);
  useEffect(() => {
    const started = Date.now();
    const timer = window.setInterval(() => {
      const elapsed = Date.now() - started;
      setStep(elapsed < 700 ? 0 : elapsed < 1800 ? 1 : 2);
    }, 200);
    return () => window.clearInterval(timer);
  }, []);
  return (
    <div className="space-y-2">
      <ol className="space-y-1" aria-label="Resolve progress">
        {RESOLVE_STEPS.map((label, index) => (
          <li
            key={label}
            className={`flex items-center gap-2 text-sm ${
              index <= step ? "text-text" : "text-muted"
            }`}
          >
            {index < step ? (
              <Check aria-hidden="true" className="size-4 shrink-0 text-success" />
            ) : index === step ? (
              <Loader2 aria-hidden="true" className="size-4 shrink-0 animate-spin" />
            ) : (
              <span aria-hidden="true" className="size-4 shrink-0 text-center">·</span>
            )}
            {label}
          </li>
        ))}
      </ol>
      <span role="status" className="sr-only">
        {RESOLVE_STEPS[step]}…
      </span>
      <div aria-hidden="true" className="h-0.5 w-full overflow-hidden rounded-full bg-surface2">
        <div className="cf-skeleton h-full w-[30%] rounded-full bg-accent motion-reduce:animate-none" />
      </div>
    </div>
  );
}

function SearchResultRow({
  post,
  selected = false,
  onPick,
}: {
  post: PostSummaryOut;
  selected?: boolean;
  onPick: (post: PostSummaryOut) => void;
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
            {post.name || `Post ${post.post_id}`}
          </span>
          <span
            className="cf-numeric block truncate text-xs text-muted"
            title={[
              post.year,
              post.quality,
              typeLabel(post.type),
              post.categories.length > 0
                ? `Categories: ${post.categories.join(", ")}`
                : null,
            ]
              .filter(Boolean)
              .join(" · ")}
          >
            {[post.year, post.quality, typeLabel(post.type)]
              .filter(Boolean)
              .join(" · ") || "Unknown"}
          </span>
        </span>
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
      className="flex items-start gap-2 rounded-md border border-accent bg-surface2 px-3 py-2 text-sm text-text"
    >
      <AlertTriangle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-accent" />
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
  const [urlCopied, setUrlCopied] = useState(false);
  const [preview, setPreview] = useState<ResolveOut | null>(null);
  const [resolveError, setResolveError] = useState<string | null>(null);
  const [addError, setAddError] = useState<string | null>(null);
  // Index into preview.qualities, or -1 for "any quality".
  const [qualityIndex, setQualityIndex] = useState<number>(-1);
  const autoResolvedRef = useRef(false);
  const [selectedPost, setSelectedPost] = useState<PostSummaryOut | null>(null);
  const [showAllResults, setShowAllResults] = useState(false);
  const previewRef = useRef<HTMLDivElement | null>(null);
  const dialogRef = useRef<HTMLDialogElement | null>(null);

  const resolveUrl = useCallback(
    (value: string) => {
      const trimmed = value.trim();
      if (!trimmed) return;
      setResolveError(null);
      setAddError(null);
      setPreview(null);
      resolveSource.mutate(
        { url: trimmed },
        {
          onSuccess: (data) => {
            setPreview(data);
            setQualityIndex(data.qualities.length === 1 ? 0 : -1);
          },
          onError: (error) =>
            setResolveError(detailOf(error, "Could not resolve that URL.")),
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
  // deep-link effect reopens it. Deep-link arrivals pass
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
      };
    handlePickResult(post, { pushParam: false });
    // handlePickResult is the existing pick flow (set post + resolve URL).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [requestedPostId]);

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

  const allResults = postSearch.data?.results ?? [];
  const visibleResults = showAllResults
    ? allResults
    : allResults.slice(0, 12);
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

  const urlDecomposition = (() => {
    try {
      const parsed = new URL(url.trim());
      return `${parsed.host}${decodeURIComponent(parsed.pathname)}`;
    } catch {
      return null;
    }
  })();

  const collectionOnly =
    preview != null &&
    preview.episode_count === 0 &&
    preview.folders.some((folder) => folder.subfolders.length > 0);

  return (
    <section className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-xl font-semibold text-text">Add a title</h1>
        <p className="text-sm text-muted">
          Search CircleFTP or paste a folder URL, preview what will be
          imported, then add it to your library. Metadata matching happens
          on the title page afterwards.
        </p>
      </div>

      <SegmentedControl
        ariaLabel="Add source"
        value={tab}
        onChange={handleTabChange}
        className="max-sm:flex max-sm:w-full max-sm:[&>button]:flex-1"
        options={[
          { value: "search", label: "Search CircleFTP" },
          { value: "url", label: "Paste URL" },
        ]}
      />

      {tab === "search" ? (
        <div className="space-y-3">
          <label className="block min-w-0">
            <span className="sr-only">Search CircleFTP</span>
            <span className="relative block">
              <Search
                aria-hidden="true"
                className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted"
              />
              <input
                type="search"
                value={searchQuery}
                onChange={(event) => setSearchQuery(event.target.value)}
                placeholder="Search CircleFTP (e.g. Breaking Bad)"
                className="w-full rounded-md border border-border bg-surface py-2.5 pr-3 pl-9 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
              />
            </span>
          </label>
          {searchQuery.trim().length > 0 && searchQuery.trim().length < 2 ? (
            <p className="text-xs text-muted">Type at least 2 characters</p>
          ) : null}
          {postSearch.isPending && debouncedQuery.trim().length >= 2 ? (
            <div
              aria-busy="true"
              aria-label="Searching CircleFTP"
              className="space-y-2"
            >
              <Skeleton className="h-16 w-full" />
              <Skeleton className="h-16 w-full" />
              <Skeleton className="h-16 w-full" />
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
            <p className="text-sm text-muted">
              No results for &ldquo;{debouncedQuery.trim()}&rdquo;
            </p>
          ) : null}
          {postSearch.data && allResults.length > 0 ? (
            <>
              <ul className="divide-y divide-border">
                {visibleResults.map((post) => (
                  <SearchResultRow
                    key={post.post_id}
                    post={post}
                    selected={selectedPost?.post_id === post.post_id}
                    onPick={handlePickResult}
                  />
                ))}
              </ul>
              {allResults.length > 12 ? (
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
                    : `Show all ${allResults.length} results`}
                </Button>
              ) : null}
            </>
          ) : null}
        </div>
      ) : null}

      {tab === "url" ? (
      <form onSubmit={handleResolve} className="flex flex-wrap gap-3">
        <label className="min-w-0 flex-1 basis-72">
          <span className="sr-only">CircleFTP source URL</span>
          <input
            type="url"
            value={url}
            onChange={(event) => setUrl(event.target.value)}
            placeholder="https://…/FILE/…"
            required
            className="w-full rounded-md border border-border bg-surface px-3 py-2.5 font-mono text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
          />
        </label>
        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={url.trim() === ""}
          aria-label="Copy source URL"
          title="Copy source URL"
          icon={
            urlCopied ? (
              <Check aria-hidden="true" className="size-4 shrink-0 text-success" />
            ) : (
              <Copy aria-hidden="true" className="size-4 shrink-0" />
            )
          }
          onClick={() => {
            void navigator.clipboard
              .writeText(url.trim())
              .then(() => {
                setUrlCopied(true);
                window.setTimeout(() => setUrlCopied(false), 2000);
              })
              .catch(() => toast.error("Could not copy the URL."));
          }}
          className="min-h-11 min-w-11 shrink-0 px-2"
        >
          <span className="sr-only">{urlCopied ? "Copied" : "Copy URL"}</span>
        </Button>
        {urlDecomposition ? (
          <p
            className="basis-full truncate font-mono text-xs text-muted"
            title={urlDecomposition}
          >
            {urlDecomposition}
          </p>
        ) : null}
        <Button
          type="submit"
          variant="primary"
          loading={resolveSource.isPending}
          disabled={url.trim() === ""}
          icon={<Search aria-hidden="true" className="size-4" />}
        >
          {resolveSource.isPending ? "Resolving…" : "Resolve"}
        </Button>
      </form>
      ) : null}

      <div ref={previewRef} className="scroll-mt-4 space-y-5">
        {tab === "url" && resolveSource.isPending ? (
          <div aria-busy="true" aria-label="Resolving source" className="space-y-3">
            <ResolveSteps />
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-16 w-full" />
          </div>
        ) : null}

        {tab === "url" && resolveError ? (
          <ErrorState message={resolveError} />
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
              · {displayEpisodeCount}{" "}
              {displayEpisodeCount === 1 ? "episode" : "episodes"}
              {" · "}
              {displayTotalBytes != null
                ? formatBytes(displayTotalBytes)
                : "size unknown for some files"}
            </p>
            <p className="text-xs text-muted">
              The library name and year are derived from the folder when you
              add it; you can match proper metadata on the title page.
            </p>
          </div>

          <SpacePreflightWarning
            neededBytes={selectedQualityTotalBytes}
            freeBytes={statsQuery.data?.free_bytes ?? null}
          />

          {preview.possible_duplicate ? (
            <div
              role="alert"
              className="flex items-start gap-2 text-sm text-text"
            >
              <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted" />
              <span>
                Already in your library as &ldquo;
                {preview.possible_duplicate.name}&rdquo; (
                {preview.possible_duplicate.hosts.length > 0
                  ? preview.possible_duplicate.hosts.join(", ")
                  : "existing source"}
                {preview.possible_duplicate.year
                  ? `, ${preview.possible_duplicate.year}`
                  : ""}
                , {preview.possible_duplicate.episode_count} episodes).
                Adding this source makes it primary and moves watched
                history and progress over; old copies stay on disk and
                can be switched back per episode.
              </span>
            </div>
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
                        folder.kind_guess,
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
            <div className="space-y-2">
              <h3 className="text-sm font-medium text-text">
                Unmatched files ({preview.unmatched_filenames.length})
              </h3>
              <p className="text-xs text-muted">
                These files have no episode tag. They will be imported as
                unmatched and can be remapped on the title page.
              </p>
              <ul className="list-inside list-disc text-sm text-muted">
                {preview.unmatched_filenames.map((name) => (
                  <li key={name} className="truncate" title={name}>
                    {name}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          <fieldset className="space-y-2">
            <legend className="text-sm font-medium text-text">Quality</legend>
            <div className="space-y-2">
              <label
                className={`flex cursor-pointer items-center gap-3 rounded-md border px-3 py-2 text-sm text-text ${
                  qualityIndex === -1
                    ? "border-border-strong bg-surface2 shadow-[inset_2px_0_0_var(--color-accent)]"
                    : "border-border bg-transparent"
                }`}
              >
                <QualityRadio
                  name="quality"
                  checked={qualityIndex === -1}
                  onChange={() => setQualityIndex(-1)}
                />
                <span className="flex-1">Any quality (best available per episode)</span>
                <span className="text-xs text-muted">
                  {preview.episode_count}{" "}
                  {preview.episode_count === 1 ? "file" : "files"}
                </span>
              </label>
              {preview.qualities.map((quality, index) => (
                <label
                  key={`${quality.quality ?? "unknown"}-${index}`}
                  className={`flex cursor-pointer items-center gap-3 rounded-md border px-3 py-2 text-sm text-text ${
                    qualityIndex === index
                      ? "border-border-strong bg-surface2 shadow-[inset_2px_0_0_var(--color-accent)]"
                      : "border-border bg-transparent"
                  }`}
                >
                  <QualityRadio
                    name="quality"
                    checked={qualityIndex === index}
                    onChange={() => setQualityIndex(index)}
                  />
                  <span className="flex-1">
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
              Start over
            </Button>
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
                  {selectedPost.name || `Post ${selectedPost.post_id}`}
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
                    <ResolveSteps />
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
                    <span>{resolveError}</span>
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
                    <div
                      role="alert"
                      className="flex items-start gap-2 text-sm text-text"
                    >
                      <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted" />
                      <span>
                        Already in your library as &ldquo;
                        {preview.possible_duplicate.name}&rdquo; (
                        {preview.possible_duplicate.hosts.length > 0
                          ? preview.possible_duplicate.hosts.join(", ")
                          : "existing source"}
                        {preview.possible_duplicate.year
                          ? `, ${preview.possible_duplicate.year}`
                          : ""}
                        , {preview.possible_duplicate.episode_count}{" "}
                        episodes). Adding this source makes it primary
                        and moves watched history and progress over; old
                        copies stay on disk and can be switched back per
                        episode.
                      </span>
                    </div>
                  ) : null}

                  <div className="space-y-2">
                    <p id="search-preview-summary" className="text-sm text-muted">
                      {preview.kind_guess === "tv"
                        ? "TV series"
                        : preview.kind_guess === "movie"
                          ? "Movie"
                          : "Unknown kind"}{" "}
                      · {displayEpisodeCount}{" "}
                      {displayEpisodeCount === 1 ? "episode" : "episodes"}
                      {" · "}
                      {displayTotalBytes != null
                        ? formatBytes(displayTotalBytes)
                        : "size unknown for some files"}
                    </p>
                    <p className="text-xs text-muted">
                      The library name and year are derived from the folder when you
                      add it; you can match proper metadata on the title page.
                    </p>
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
                          name="search-quality"
                          checked={qualityIndex === -1}
                          onChange={() => setQualityIndex(-1)}
                        />
                        <span className="flex-1">Any quality (best available per episode)</span>
                        <span className="text-xs text-muted">
                          {preview.episode_count}{" "}
                          {preview.episode_count === 1 ? "file" : "files"}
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
                            name="search-quality"
                            checked={qualityIndex === index}
                            onChange={() => setQualityIndex(index)}
                          />
                          <span className="flex-1">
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
                                folder.kind_guess,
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
                    <div className="space-y-2">
                      <h3 className="text-sm font-medium text-text">
                        Unmatched files ({preview.unmatched_filenames.length})
                      </h3>
                      <p className="text-xs text-muted">
                        These files have no episode tag. They will be imported as
                        unmatched and can be remapped on the title page.
                      </p>
                      <ul className="list-inside list-disc text-sm text-muted">
                        {preview.unmatched_filenames.map((name) => (
                          <li key={name} className="truncate" title={name}>
                            {name}
                          </li>
                        ))}
                      </ul>
                    </div>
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
                  <ResolveSteps />
                </div>
              )}
            </div>

            <div className="flex shrink-0 items-center justify-end gap-3 border-t border-border bg-surface px-5 py-3">
              {preview?.possible_duplicate ? (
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
            </div>
          </div>
        ) : null}
      </dialog>
    </section>
  );
}
