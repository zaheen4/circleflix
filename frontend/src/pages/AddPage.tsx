import { AlertCircle, FolderOpen, Plus, Search } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";

import { ApiError, type ResolveOut } from "../api/client";
import { useAddTitle, useResolveSource } from "../api/hooks";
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

export function AddPage() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const toast = useToast();
  const resolveSource = useResolveSource();
  const addTitle = useAddTitle();

  const initialUrl = searchParams.get("url") ?? "";
  const [url, setUrl] = useState(initialUrl);
  const [preview, setPreview] = useState<ResolveOut | null>(null);
  const [resolveError, setResolveError] = useState<string | null>(null);
  const [addError, setAddError] = useState<string | null>(null);
  // Index into preview.qualities, or -1 for "any quality".
  const [qualityIndex, setQualityIndex] = useState<number>(-1);
  const autoResolvedRef = useRef(false);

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

  const handleResolve = (event: React.FormEvent) => {
    event.preventDefault();
    resolveUrl(url);
  };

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
          Paste a CircleFTP folder URL, preview what will be imported, then
          add it to your library. Metadata matching happens on the title page
          afterwards (skipping it is fine).
        </p>
      </div>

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
          <Search aria-hidden="true" className="size-4" />
          {resolveSource.isPending ? "Resolving..." : "Resolve"}
        </button>
      </form>

      {resolveSource.isPending ? (
        <div aria-busy="true" aria-label="Resolving source" className="space-y-3">
          <Skeleton className="h-24 w-full" />
          <Skeleton className="h-16 w-full" />
          <Skeleton className="h-16 w-full" />
        </div>
      ) : null}

      {resolveError ? (
        <ErrorState message={resolveError} />
      ) : null}

      {preview && !resolveSource.isPending ? (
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
              <Plus aria-hidden="true" className="size-4" />
              {addTitle.isPending ? "Adding..." : "Add to library"}
            </button>
            <button
              type="button"
              onClick={() => {
                setPreview(null);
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
    </section>
  );
}
