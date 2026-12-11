import { AlertCircle, Check, Loader2, Search, Upload } from "lucide-react";
import { useState } from "react";

import { ApiError, type ImportScanItemOut } from "../api/client";
import { useImportCommit, useScanImport } from "../api/hooks";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { Skeleton } from "../components/Skeleton";
import { useToast } from "../components/Toast";
import { formatBytes } from "../lib/format";

const NEW_MOVIE_VALUE = "__new_movie__";

function detailOf(error: unknown, fallback: string): string {
  return error instanceof ApiError
    ? error.detail
    : error instanceof Error && error.message
      ? error.message
      : fallback;
}

function basename(path: string): string {
  const parts = path.split(/[\\/]/).filter(Boolean);
  return parts[parts.length - 1] ?? path;
}

const QUALITY_TOKENS = new Set([
  "480p", "540p", "576p", "720p", "1080p", "1440p", "2160p", "4k", "uhd",
  "bluray", "webdl", "webrip", "hdrip", "dvdrip", "x264", "x265", "h264",
  "h265", "hevc", "aac", "ac3", "hdr", "remux", "proper", "repack",
]);

function guessMovie(filename: string): { name: string; year: string } {
  const stem = basename(filename).replace(/\.[^.]+$/, "");
  const yearMatch = stem.match(/\b((?:19|20)\d{2})\b/);
  const year = yearMatch ? yearMatch[1] : "";
  let head = stem;
  const tagMatch = head.search(/(?<![a-z0-9])s\d{1,3}[.\-_ ]*e\d{1,3}/i);
  if (tagMatch >= 0) head = head.slice(0, tagMatch);
  const words: string[] = [];
  for (const token of head.split(/[._\-]+/)) {
    const clean = token.trim().replace(/^[\[(]+|[\])]+$/g, "");
    if (!clean) continue;
    const low = clean.toLowerCase();
    if (/^(?:19|20)\d{2}$/.test(low)) break;
    if (QUALITY_TOKENS.has(low) || low === "season") break;
    words.push(clean);
  }
  const name = words.join(" ").trim() || stem;
  const titled =
    name === name.toLowerCase()
      ? name.replace(/\b\w/g, (ch) => ch.toUpperCase())
      : name;
  return { name: titled, year };
}

function episodeLabel(suggestion: ImportScanItemOut["suggestions"][number]): string {
  const code =
    suggestion.season_number != null && suggestion.number != null
      ? `S${String(suggestion.season_number).padStart(2, "0")}E${String(
          suggestion.number,
        ).padStart(2, "0")}`
      : "Episode";
  return `${suggestion.title_name} — ${code}`;
}

interface ImportRowProps {
  item: ImportScanItemOut;
}

function ImportRow({ item }: ImportRowProps) {
  const toast = useToast();
  const commit = useImportCommit();
  const guessed = guessMovie(item.path);
  const [selection, setSelection] = useState<string>(() =>
    item.suggestions[0] ? String(item.suggestions[0].episode_id) : "",
  );
  const [movieName, setMovieName] = useState(guessed.name);
  const [movieYear, setMovieYear] = useState(guessed.year);
  const [imported, setImported] = useState(false);
  const [rowError, setRowError] = useState<string | null>(null);

  const isNewMovie = selection === NEW_MOVIE_VALUE;
  const canImport =
    !imported &&
    !commit.isPending &&
    (isNewMovie ? movieName.trim() !== "" : selection !== "") &&
    (isNewMovie
      ? movieYear.trim() === "" || Number.isInteger(Number(movieYear))
      : true);

  const handleImport = () => {
    if (!canImport) return;
    setRowError(null);
    const payloadItem = isNewMovie
      ? {
          src_path: item.path,
          new_movie: {
            name: movieName.trim(),
            year: movieYear.trim() === "" ? null : Number(movieYear),
          },
        }
      : { src_path: item.path, episode_id: Number(selection) };
    commit.mutate(
      { items: [payloadItem] },
      {
        onSuccess: (result) => {
          const first = result.results[0];
          if (first?.ok) {
            setImported(true);
            toast.success(`Imported ${basename(item.path)}`);
          } else {
            const message = first?.error ?? "Import failed for this file.";
            setRowError(message);
            toast.error(message);
          }
        },
        onError: (error) => {
          const message = detailOf(error, "Import failed for this file.");
          setRowError(message);
          toast.error(message);
        },
      },
    );
  };

  const parsedBadge = item.parsed_episode
    ? `S${String(item.parsed_episode.season).padStart(2, "0")}E${String(
        item.parsed_episode.episode,
      ).padStart(2, "0")}`
    : null;

  const inputClass =
    "mt-1 w-full rounded-md border border-border bg-surface2 px-2.5 py-2 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50";

  return (
    <li className="space-y-3 rounded-lg border border-border bg-surface p-4">
      <div className="flex flex-wrap items-start gap-3">
        <div className="min-w-0 flex-1 space-y-1">
          <p className="flex flex-wrap items-center gap-2 text-sm font-medium text-text">
            <span className="truncate" title={basename(item.path)}>
              {basename(item.path)}
            </span>
            {parsedBadge ? (
              <span className="shrink-0 rounded-full border border-accent px-2 py-0.5 text-xs font-medium text-accent">
                {parsedBadge}
              </span>
            ) : null}
          </p>
          <p className="truncate text-xs text-muted" title={item.path}>
            {item.parent_name} · {formatBytes(item.size_bytes)}
          </p>
        </div>
        {imported ? (
          <span className="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-success px-2.5 py-1.5 text-xs font-medium text-success">
            <Check aria-hidden="true" className="size-3.5" />
            Imported
          </span>
        ) : null}
      </div>

      {!imported ? (
        <div className="space-y-3">
          <label className="block text-xs font-medium text-muted">
            Match in library
            <select
              value={selection}
              onChange={(event) => setSelection(event.target.value)}
              disabled={commit.isPending}
              className={inputClass}
            >
              <option value="" disabled>
                {item.suggestions.length > 0
                  ? "Choose a match…"
                  : "No match found — choose…"}
              </option>
              {item.suggestions.map((suggestion) => (
                <option
                  key={suggestion.episode_id}
                  value={String(suggestion.episode_id)}
                >
                  {episodeLabel(suggestion)}
                </option>
              ))}
              <option value={NEW_MOVIE_VALUE}>New movie…</option>
            </select>
          </label>

          {isNewMovie ? (
            <div className="grid gap-3 sm:grid-cols-[1fr_8rem]">
              <label className="block text-xs font-medium text-muted">
                Movie name
                <input
                  type="text"
                  value={movieName}
                  onChange={(event) => setMovieName(event.target.value)}
                  disabled={commit.isPending}
                  className={inputClass}
                />
              </label>
              <label className="block text-xs font-medium text-muted">
                Year
                <input
                  type="number"
                  value={movieYear}
                  onChange={(event) => setMovieYear(event.target.value)}
                  disabled={commit.isPending}
                  placeholder="2020"
                  className={inputClass}
                />
              </label>
            </div>
          ) : null}

          {rowError ? (
            <p
              role="alert"
              className="flex items-start gap-2 rounded-md border border-danger bg-surface2 px-3 py-2 text-sm text-danger"
            >
              <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
              <span>{rowError}</span>
            </p>
          ) : null}

          <button
            type="button"
            onClick={handleImport}
            disabled={!canImport}
            className="inline-flex items-center gap-2 rounded-md bg-accent px-3 py-2 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
          >
            {commit.isPending ? (
              <Loader2 aria-hidden="true" className="size-4 animate-spin" />
            ) : (
              <Upload aria-hidden="true" className="size-4" />
            )}
            {commit.isPending ? "Importing…" : "Import"}
          </button>
        </div>
      ) : null}
    </li>
  );
}

export function ImportPage() {
  const scan = useScanImport();
  const [pathInput, setPathInput] = useState("");
  const [items, setItems] = useState<ImportScanItemOut[] | null>(null);
  const [resolvedPath, setResolvedPath] = useState<string | null>(null);
  const [scanError, setScanError] = useState<string | null>(null);

  const handleScan = (event: React.FormEvent) => {
    event.preventDefault();
    setScanError(null);
    setItems(null);
    setResolvedPath(null);
    const trimmed = pathInput.trim();
    scan.mutate(
      { path: trimmed === "" ? null : trimmed },
      {
        onSuccess: (data) => {
          setItems(data.items);
          setResolvedPath(data.path);
        },
        onError: (error) =>
          setScanError(detailOf(error, "Could not scan that folder.")),
      },
    );
  };

  return (
    <section className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-xl font-semibold text-text">Import existing files</h1>
        <p className="text-sm text-muted">
          Scan a folder on this machine for video files you already have, match
          them to library episodes (or create a new movie), and move them into
          the library.
        </p>
      </div>

      <form onSubmit={handleScan} className="space-y-2">
        <div className="flex flex-wrap gap-3">
          <label className="min-w-0 flex-1 basis-72">
            <span className="sr-only">Folder to scan</span>
            <input
              type="text"
              value={pathInput}
              onChange={(event) => setPathInput(event.target.value)}
              placeholder="~/Downloads/Videos"
              className="w-full rounded-md border border-border bg-surface px-3 py-2.5 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
            />
          </label>
          <button
            type="submit"
            disabled={scan.isPending}
            className="inline-flex items-center gap-2 rounded-md bg-accent px-4 py-2.5 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
          >
            {scan.isPending ? (
              <Loader2 aria-hidden="true" className="size-4 animate-spin" />
            ) : (
              <Search aria-hidden="true" className="size-4" />
            )}
            {scan.isPending ? "Scanning…" : "Scan"}
          </button>
        </div>
        <p className="text-xs text-muted">
          {resolvedPath
            ? `Scanned ${resolvedPath}`
            : "Default: ~/Downloads/Videos (paths must stay inside your home folder)"}
        </p>
      </form>

      {scan.isPending ? (
        <div aria-busy="true" aria-label="Scanning folder" className="space-y-3">
          <Skeleton className="h-28 w-full" />
          <Skeleton className="h-28 w-full" />
          <Skeleton className="h-28 w-full" />
        </div>
      ) : null}

      {scanError ? (
        <ErrorState
          message={scanError}
          onRetry={() => {
            setScanError(null);
            const trimmed = pathInput.trim();
            scan.mutate({ path: trimmed === "" ? null : trimmed });
          }}
        />
      ) : null}

      {!scan.isPending && items != null && items.length === 0 ? (
        <EmptyState
          title="No video files found"
          message="No video files were found in that folder (up to three levels deep)."
        />
      ) : null}

      {items && items.length > 0 ? (
        <ul className="space-y-3">
          {items.map((item) => (
            <ImportRow key={item.path} item={item} />
          ))}
        </ul>
      ) : null}
    </section>
  );
}
