import {
  AlertCircle,
  Check,
  ChevronDown,
  ChevronUp,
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
  type ResolveOut,
} from "../api/client";
import { useAddTitle, usePostSearch, useResolveSource } from "../api/hooks";
import { ErrorState } from "../components/ErrorState";
import { useToast } from "../components/Toast";
import { Skeleton } from "../components/Skeleton";
import { formatBytes } from "../lib/format";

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

function SearchResultRow({
  post,
  onPick,
}: {
  post: PostSummaryOut;
  onPick: (post: PostSummaryOut) => void;
}) {
  return (
    <li>
      <button
        type="button"
        onClick={() => onPick(post)}
        className="flex w-full items-center gap-3 rounded-md border border-border bg-surface px-3 py-2 text-left transition-colors hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent"
      >
        <ThumbImage post={post} />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-medium text-text">
            {post.name || `Post ${post.post_id}`}
          </span>
          <span className="block text-xs text-muted">{postMeta(post)}</span>
          {post.categories.length > 0 ? (
            <span
              className="block truncate text-xs text-muted"
              title={post.categories.join(", ")}
            >
              {post.categories.join(", ")}
            </span>
          ) : null}
        </span>
      </button>
    </li>
  );
}

function scrollBehavior(): ScrollBehavior {
  return window.matchMedia("(prefers-reduced-motion: reduce)").matches
    ? "auto"
    : "smooth";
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
  const [tab, setTab] = useState<"search" | "url">(
    initialUrl ? "url" : "search",
  );
  const [searchQuery, setSearchQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const postSearch = usePostSearch(debouncedQuery);
  const [url, setUrl] = useState(initialUrl);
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

  const handlePickResult = (post: PostSummaryOut) => {
    const contentUrl = `http://new.circleftp.net/content/${post.post_id}`;
    setSelectedPost(post);
    setUrl(contentUrl);
    resolveUrl(contentUrl);
  };

  // Arriving from global search (?post=): switch to Search and open the
  // pick modal for that post once, reusing the normal pick flow (resolve
  // by content URL; failures surface inline in the modal).
  useEffect(() => {
    if (requestedPostId == null) return;
    if (handledPostIdRef.current === requestedPostId) return;
    handledPostIdRef.current = requestedPostId;
    setTab("search");
    const post: PostSummaryOut = statePost ?? {
      post_id: requestedPostId,
      name: `Post ${requestedPostId}`,
      year: null,
      quality: null,
      type: "",
      image_url: null,
      image_filename: null,
      categories: [],
    };
    handlePickResult(post);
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
      { replace: true },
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

  const handleAdd = () => {
    if (!preview || preview.episode_count === 0) return;
    setAddError(null);
    addTitle.mutate(
      {
        source_url: preview.url,
        quality: selectedQuality,
      },
      {
        onSuccess: (title) => {
          toast.success(`Added ${title.name} to your library`);
          handleCloseModal();
          clearSearchSelection();
          navigate(`/title/${title.id}`);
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
          Search CircleFTP or paste a folder URL, preview what will be
          imported, then add it to your library. Metadata matching happens
          on the title page afterwards (skipping it is fine).
        </p>
      </div>

      <div
        role="tablist"
        aria-label="Add source"
        className="inline-flex rounded-md border border-border bg-surface p-1"
      >
        {(
          [
            ["search", "Search CircleFTP"],
            ["url", "Paste URL"],
          ] as const
        ).map(([value, label]) => (
          <button
            key={value}
            type="button"
            role="tab"
            aria-selected={tab === value}
            onClick={() => setTab(value)}
            className={
              tab === value
                ? "rounded-md bg-surface2 px-3 py-1.5 text-sm font-medium text-text focus-visible:outline-2 focus-visible:outline-accent"
                : "rounded-md px-3 py-1.5 text-sm font-medium text-muted transition-colors hover:text-text focus-visible:outline-2 focus-visible:outline-accent"
            }
          >
            {label}
          </button>
        ))}
      </div>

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
              <ul className="space-y-2">
                {visibleResults.map((post) => (
                  <SearchResultRow
                    key={post.post_id}
                    post={post}
                    onPick={handlePickResult}
                  />
                ))}
              </ul>
              {allResults.length > 12 ? (
                <button
                  type="button"
                  onClick={() => setShowAllResults((value) => !value)}
                  aria-expanded={showAllResults}
                  className="inline-flex items-center gap-1.5 rounded-md border border-border bg-surface px-3 py-2 text-sm font-medium text-text transition-colors hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                >
                  {showAllResults ? (
                    <>
                      <ChevronUp aria-hidden="true" className="size-4" />
                      Show fewer results
                    </>
                  ) : (
                    <>
                      <ChevronDown aria-hidden="true" className="size-4" />
                      Show all {allResults.length} results
                    </>
                  )}
                </button>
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
            placeholder="https://ftp6.circleftp.net/FILE/..."
            required
            className="w-full rounded-md border border-border bg-surface px-3 py-2.5 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
          />
        </label>
        <button
          type="submit"
          disabled={resolveSource.isPending || url.trim() === ""}
          className="inline-flex items-center gap-2 rounded-md bg-accent px-4 py-2.5 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
        >
          {resolveSource.isPending ? (
            <Loader2 aria-hidden="true" className="size-4 animate-spin" />
          ) : (
            <Search aria-hidden="true" className="size-4" />
          )}
          {resolveSource.isPending ? "Resolving…" : "Resolve"}
        </button>
      </form>
      ) : null}

      <div ref={previewRef} className="scroll-mt-4 space-y-5">
        {tab === "url" && resolveSource.isPending ? (
          <div aria-busy="true" aria-label="Resolving source" className="space-y-3">
            <p role="status" className="flex items-center gap-2 text-sm text-muted">
              <Loader2 aria-hidden="true" className="size-4 animate-spin" />
              Resolving…
            </p>
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-16 w-full" />
          </div>
        ) : null}

        {tab === "url" && resolveError ? (
          <ErrorState message={resolveError} />
        ) : null}

      {tab === "url" && preview && !resolveSource.isPending ? (
        <div className="space-y-5 rounded-lg border border-border bg-surface p-4 sm:p-5">
          <div className="space-y-2">
            <h2 className="text-base font-semibold text-text">Preview</h2>
            <p className="text-sm text-muted">
              {preview.kind_guess === "tv"
                ? "TV series"
                : preview.kind_guess === "movie"
                  ? "Movie"
                  : "Unknown kind"}{" "}
              · {preview.episode_count}{" "}
              {preview.episode_count === 1 ? "episode" : "episodes"}
              {" · "}
              {preview.total_bytes != null
                ? formatBytes(preview.total_bytes)
                : "size unknown for some files"}
            </p>
            <p className="text-xs text-muted">
              The library name and year are derived from the folder when you
              add it; you can match proper metadata on the title page.
            </p>
          </div>

          {preview.possible_duplicate ? (
            <div
              role="alert"
              className="flex items-start gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text"
            >
              <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted" />
              <span>
                May already be in your library as &ldquo;
                {preview.possible_duplicate.name}&rdquo; — adding will create
                a separate entry unless it&apos;s the same source.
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
              {preview.folders.map((folder) => (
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
                      {folder.host}
                      {folder.season_number != null
                        ? ` · Season ${folder.season_number}`
                        : ""}
                      {` · ${folder.kind_guess}`}
                    </span>
                  </p>
                  <p className="mt-1 text-xs text-muted">
                    {folder.episodes.length}{" "}
                    {folder.episodes.length === 1 ? "file" : "files"}
                    {" · "}
                    {folder.total_bytes != null
                      ? formatBytes(folder.total_bytes)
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
              <label className="flex cursor-pointer items-center gap-3 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text">
                <input
                  type="radio"
                  name="quality"
                  checked={qualityIndex === -1}
                  onChange={() => setQualityIndex(-1)}
                  className="size-4 accent-accent"
                />
                <span className="flex-1">Any quality (best available per episode)</span>
                <span className="text-xs text-muted">
                  {preview.episode_count} files
                </span>
              </label>
              {preview.qualities.map((quality, index) => (
                <label
                  key={`${quality.quality ?? "unknown"}-${index}`}
                  className="flex cursor-pointer items-center gap-3 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text"
                >
                  <input
                    type="radio"
                    name="quality"
                    checked={qualityIndex === index}
                    onChange={() => setQualityIndex(index)}
                    className="size-4 accent-accent"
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
            <button
              type="button"
              onClick={handleAdd}
              disabled={
                addTitle.isPending ||
                preview.episode_count === 0 ||
                qualityIndex < -1
              }
              className="inline-flex items-center gap-2 rounded-md bg-accent px-4 py-2.5 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
            >
              {addTitle.isPending ? (
                <Loader2 aria-hidden="true" className="size-4 animate-spin" />
              ) : (
                <Plus aria-hidden="true" className="size-4" />
              )}
              {addTitle.isPending ? "Adding…" : "Add to library"}
            </button>
            <button
              type="button"
              onClick={() => {
                setPreview(null);
                setSelectedPost(null);
                setAddError(null);
                setQualityIndex(-1);
              }}
              className="rounded-md border border-border bg-surface2 px-4 py-2.5 text-sm font-medium text-muted transition-colors hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
            >
              Start over
            </button>
          </div>
        </div>
        ) : null}
      </div>

      <style>{`@keyframes cf-modal-in { from { opacity: 0; transform: translateY(6px); } to { opacity: 1; transform: translateY(0); } }`}</style>
      <dialog
        ref={dialogRef}
        aria-labelledby="search-preview-title"
        aria-describedby="search-preview-summary"
        onClose={() => clearSearchSelection()}
        onClick={(event) => {
          if (event.target === event.currentTarget) handleCloseModal();
        }}
        className="m-auto max-h-[85vh] w-[calc(100vw-2rem)] max-w-2xl overflow-hidden rounded-xl border border-border bg-surface p-0 text-text shadow-2xl backdrop:bg-black/70 motion-safe:[animation:cf-modal-in_160ms_ease-out]"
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
              <button
                type="button"
                onClick={handleCloseModal}
                aria-label="Close preview"
                className="flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-md text-muted transition-colors hover:bg-surface2 hover:text-text focus-visible:outline-2 focus-visible:outline-accent"
              >
                <X aria-hidden="true" className="size-5" />
              </button>
            </div>

            <div className="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4">
              {modalResolving ? (
                <div
                  aria-busy="true"
                  aria-label="Resolving source"
                  className="space-y-3"
                >
                  <p
                    id="search-preview-summary"
                    role="status"
                    className="flex items-center gap-2 text-sm text-muted"
                  >
                    <Loader2 aria-hidden="true" className="size-4 shrink-0 animate-spin" />
                    Resolving… fetching folders &amp; sizes from CircleFTP
                  </p>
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
                  <button
                    type="button"
                    onClick={handleRetryResolve}
                    disabled={resolveSource.isPending}
                    className="min-h-11 rounded-md border border-border bg-surface2 px-4 py-2 text-sm font-medium text-text transition-colors hover:bg-surface focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    Retry
                  </button>
                </div>
              ) : preview ? (
                <div className="space-y-4">
                  {preview.possible_duplicate ? (
                    <div
                      role="alert"
                      className="flex items-start gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text"
                    >
                      <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted" />
                      <span>
                        May already be in your library as &ldquo;
                        {preview.possible_duplicate.name}&rdquo; — adding will create
                        a separate entry unless it&apos;s the same source.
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
                      · {preview.episode_count}{" "}
                      {preview.episode_count === 1 ? "episode" : "episodes"}
                      {" · "}
                      {preview.total_bytes != null
                        ? formatBytes(preview.total_bytes)
                        : "size unknown for some files"}
                    </p>
                    <p className="text-xs text-muted">
                      The library name and year are derived from the folder when you
                      add it; you can match proper metadata on the title page.
                    </p>
                  </div>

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
                      {preview.folders.map((folder) => (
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
                              {folder.host}
                              {folder.season_number != null
                                ? ` · Season ${folder.season_number}`
                                : ""}
                              {` · ${folder.kind_guess}`}
                            </span>
                          </p>
                          <p className="mt-1 text-xs text-muted">
                            {folder.episodes.length}{" "}
                            {folder.episodes.length === 1 ? "file" : "files"}
                            {" · "}
                            {folder.total_bytes != null
                              ? formatBytes(folder.total_bytes)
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
                      <label className="flex min-h-11 cursor-pointer items-center gap-3 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text">
                        <input
                          type="radio"
                          name="search-quality"
                          checked={qualityIndex === -1}
                          onChange={() => setQualityIndex(-1)}
                          className="size-4 shrink-0 accent-accent"
                        />
                        <span className="flex-1">Any quality (best available per episode)</span>
                        <span className="text-xs text-muted">
                          {preview.episode_count} files
                        </span>
                      </label>
                      {preview.qualities.map((quality, index) => (
                        <label
                          key={`${quality.quality ?? "unknown"}-${index}`}
                          className="flex min-h-11 cursor-pointer items-center gap-3 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text"
                        >
                          <input
                            type="radio"
                            name="search-quality"
                            checked={qualityIndex === index}
                            onChange={() => setQualityIndex(index)}
                            className="size-4 shrink-0 accent-accent"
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
                </div>
              ) : (
                <p id="search-preview-summary" role="status" className="flex items-center gap-2 text-sm text-muted">
                  <Loader2 aria-hidden="true" className="size-4 shrink-0 animate-spin" />
                  Resolving… fetching folders &amp; sizes from CircleFTP
                </p>
              )}
            </div>

            <div className="flex shrink-0 items-center justify-end gap-3 border-t border-border bg-surface px-5 py-3">
              <button
                type="button"
                onClick={handleCloseModal}
                className="min-h-11 rounded-md border border-border bg-surface2 px-4 py-2 text-sm font-medium text-muted transition-colors hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
              >
                Cancel
              </button>
              <button
                type="button"
                onClick={handleAdd}
                disabled={
                  !preview ||
                  addTitle.isPending ||
                  modalResolving ||
                  preview.episode_count === 0
                }
                className="inline-flex min-h-11 items-center gap-2 rounded-md bg-accent px-4 py-2 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
              >
                {addTitle.isPending ? (
                  <Loader2 aria-hidden="true" className="size-4 animate-spin" />
                ) : (
                  <Check aria-hidden="true" className="size-4" />
                )}
                {addTitle.isPending ? "Adding…" : "Add to library"}
              </button>
            </div>
          </div>
        ) : null}
      </dialog>
    </section>
  );
}
