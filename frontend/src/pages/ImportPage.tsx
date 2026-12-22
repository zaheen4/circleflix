import { AlertCircle, Check, FolderSearch, Search, Upload } from "lucide-react";
import { useEffect, useState } from "react";

import { ApiError, type ImportScanItemOut } from "../api/client";
import { useImportCommit, usePickLibraryFolder, useScanImport } from "../api/hooks";
import { Button } from "../components/Button";
import { RadixSelect } from "../components/select";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { Skeleton } from "../components/Skeleton";
import { useToast } from "../components/Toast";
import { formatBytes } from "../lib/format";

const NEW_MOVIE_VALUE = "__new_movie__";
const NEW_TV_VALUE = "__new_tv__";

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
  // Movie suggestions carry no season/episode numbers.
  if (suggestion.season_number == null && suggestion.number == null) {
    return suggestion.title_name;
  }
  const code =
    suggestion.season_number != null && suggestion.number != null
      ? `S${String(suggestion.season_number).padStart(2, "0")}E${String(
          suggestion.number,
        ).padStart(2, "0")}`
      : "Episode";
  return `${suggestion.title_name} — ${code}`;
}

const DISPLAY_YEAR_RE = /\b((?:19|20)\d{2})\b/;
const DISPLAY_QUALITY_RE = /\b(480p|540p|576p|720p|1080p|1440p|2160p)\b/i;

/**
 * Clean display name for a scanned file: extension stripped, and token
 * walk stops at the year / quality token / episode tag / "season", so
 * release noise ("1080p x264 [BluRay]") never leads the row. The full
 * filename still shows as the muted secondary line below.
 */
function parseDisplayName(path: string): {
  display: string;
  year: string | null;
  quality: string | null;
} {
  const file = basename(path);
  const stem = file.replace(/\.[^.]+$/, "");
  const year = DISPLAY_YEAR_RE.exec(stem)?.[1] ?? null;
  const qualityMatch = DISPLAY_QUALITY_RE.exec(stem);
  const quality = qualityMatch ? qualityMatch[1].toLowerCase() : null;
  let head = stem;
  const tagMatch = head.search(/(?<![a-z0-9])s\d{1,3}[.\-_ ]*e\d{1,3}/i);
  if (tagMatch >= 0) head = head.slice(0, tagMatch);
  const words: string[] = [];
  for (const token of head.split(/[._\-\s]+/)) {
    const clean = token.trim().replace(/^[\[(]+|[\])]+$/g, "");
    if (!clean) continue;
    const low = clean.toLowerCase();
    if (/^(?:19|20)\d{2}$/.test(low)) break;
    if (QUALITY_TOKENS.has(low) || low === "season") break;
    words.push(clean);
  }
  const display =
    words.join(" ").trim() || stem.replace(/[._\-\s]+/g, " ").trim() || file;
  return { display, year, quality };
}

/**
 * Grouping key for scan results: the cleaned display name with any
 * trailing episode-number remnants stripped, falling back to the
 * parent folder for bare episode filenames ("E05.mkv" inside a
 * season folder). Files of one series share a key.
 */
function groupKeyFor(item: ImportScanItemOut): { key: string; label: string } {
  let label = parseDisplayName(item.path).display;
  label = label
    .replace(/[\s._-]+(?:ep|episode)\s*\d+$/i, "")
    .replace(/[\s._-]+e\d{1,3}$/i, "")
    .trim();
  if (/^(?:ep|episode)?\s*\d+$/i.test(label) || /^e\d{1,3}$/i.test(label)) {
    label = item.parent_name;
  }
  return { key: label.toLowerCase(), label: label || item.parent_name };
}

interface ImportRowProps {
  item: ImportScanItemOut;
  choice: string;
  onChoiceChange: (value: string) => void;
}

function ImportRow({ item, choice, onChoiceChange }: ImportRowProps) {
  const toast = useToast();
  const commit = useImportCommit();
  const guessed = guessMovie(item.path);
  const selection = choice;
  const setSelection = onChoiceChange;
  const [movieName, setMovieName] = useState(guessed.name);
  const [movieYear, setMovieYear] = useState(guessed.year);
  const [imported, setImported] = useState(false);
  const [rowError, setRowError] = useState<string | null>(null);

  const isNewMovie = selection === NEW_MOVIE_VALUE;
  const isNewTV = selection === NEW_TV_VALUE;
  const isNewTitle = isNewMovie || isNewTV;
  const canImport =
    !imported &&
    !commit.isPending &&
    (isNewTitle ? movieName.trim() !== "" : selection !== "") &&
    (isNewTitle
      ? movieYear.trim() === "" || Number.isInteger(Number(movieYear))
      : true);

  const handleImport = () => {
    if (!canImport) return;
    setRowError(null);
    const newTitleYear =
      movieYear.trim() === "" ? null : Number(movieYear);
    const payloadItem = isNewTV
      ? {
          src_path: item.path,
          new_tv: { name: movieName.trim(), year: newTitleYear },
          season_number: item.parsed_episode?.season ?? null,
          episode_number: item.parsed_episode?.episode ?? null,
        }
      : isNewMovie
        ? {
            src_path: item.path,
            new_movie: { name: movieName.trim(), year: newTitleYear },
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
  const parsedDisplay = parseDisplayName(item.path);

  const inputClass =
    "mt-1 min-h-11 w-full rounded-md border border-border bg-surface2 px-2.5 py-2 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50";

  return (
    <li className="space-y-3 py-4 first:pt-0 last:pb-0">
      <div className="flex flex-wrap items-start gap-3">
        <div className="min-w-0 flex-1 space-y-1">
          <p className="text-sm font-medium break-words text-text">
            {parsedDisplay.display}
          </p>
          <p
            className="cf-numeric truncate text-xs text-muted"
            title={item.path}
          >
            {basename(item.path)}
          </p>
          {parsedBadge || parsedDisplay.year || parsedDisplay.quality ? (
            <p className="flex flex-wrap items-center gap-1.5">
              {parsedBadge ? (
                <span className="rounded-full border border-accent px-2 py-0.5 text-xs font-medium text-accent">
                  {parsedBadge}
                </span>
              ) : null}
              {parsedDisplay.year ? (
                <span className="rounded-full border border-border bg-surface2 px-2 py-0.5 text-xs text-muted">
                  {parsedDisplay.year}
                </span>
              ) : null}
              {parsedDisplay.quality ? (
                <span className="rounded-full border border-border bg-surface2 px-2 py-0.5 text-xs text-muted">
                  {parsedDisplay.quality}
                </span>
              ) : null}
            </p>
          ) : null}
          <p className="cf-numeric text-xs text-muted" title={item.path}>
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
            <RadixSelect
              value={selection}
              onValueChange={setSelection}
              disabled={commit.isPending}
              ariaLabel="Match in library"
              placeholder={
                item.suggestions.length > 0
                  ? "Choose a match…"
                  : "Choose a match, new movie, or new series…"
              }
              className={inputClass}
              options={[
                ...item.suggestions.map((suggestion) => ({
                  value: String(suggestion.episode_id),
                  label: episodeLabel(suggestion),
                })),
                { value: NEW_MOVIE_VALUE, label: "New movie…" },
                { value: NEW_TV_VALUE, label: "New series…" },
              ]}
            />
          </label>

          {isNewTitle ? (
            <div className="grid gap-3 sm:grid-cols-[1fr_8rem]">
              <label className="block text-xs font-medium text-muted">
                {isNewTV ? "Series name" : "Movie name"}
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

          <Button
            variant="primary"
            size="sm"
            className={
              canImport || commit.isPending
                ? undefined
                : "border border-border bg-surface2 text-muted hover:shadow-none hover:brightness-100"
            }
            loading={commit.isPending}
            onClick={handleImport}
            disabled={!canImport}
            icon={<Upload aria-hidden="true" className="size-4" />}
          >
            {commit.isPending ? "Moving…" : "Move & import"}
          </Button>
          {!isNewMovie && selection === "" ? (
            <p className="text-meta text-muted">Choose a match or New movie.</p>
          ) : (
            <p className="text-meta text-muted">
              Moves the file into your library folder.
            </p>
          )}
        </div>
      ) : null}
    </li>
  );
}

export function ImportPage() {
  const scan = useScanImport();
  const [pathInput, setPathInput] = useState("");
  const [choices, setChoices] = useState<Record<string, string>>({});
  const [groupChoices, setGroupChoices] = useState<Record<string, string>>({});
  const [depthInput, setDepthInput] = useState("3");
  const [items, setItems] = useState<ImportScanItemOut[] | null>(null);
  const [resolvedPath, setResolvedPath] = useState<string | null>(null);
  const pickFolder = usePickLibraryFolder();
  const [showPickerHint, setShowPickerHint] = useState(false);
  useEffect(() => {
    if (!pickFolder.isPending) {
      setShowPickerHint(false);
      return;
    }
    const timer = window.setTimeout(() => setShowPickerHint(true), 1500);
    return () => window.clearTimeout(timer);
  }, [pickFolder.isPending]);
  const toast = useToast();
  const [scanError, setScanError] = useState<string | null>(null);

  const runScan = (rawPath: string) => {
    setScanError(null);
    setItems(null);
    setResolvedPath(null);
    const trimmed = rawPath.trim();
    scan.mutate(
      {
        path: trimmed === "" ? null : trimmed,
        max_depth: Number.parseInt(depthInput, 10) || 3,
      },
      {
        onSuccess: (data) => {
          setItems(data.items);
          setResolvedPath(data.path);
          const init: Record<string, string> = {};
          for (const item of data.items) {
            init[item.path] = item.suggestions[0]
              ? String(item.suggestions[0].episode_id)
              : "";
          }
          setChoices(init);
          setGroupChoices({});
        },
        onError: (error) =>
          setScanError(detailOf(error, "Could not scan that folder.")),
      },
    );
  };

  const handleScan = (event: React.FormEvent) => {
    event.preventDefault();
    runScan(pathInput);
  };

  return (
    <section className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-title font-semibold text-text">Import existing files</h1>
        <p className="text-sm text-muted">
          Scan a folder on this machine for video files you already have, match
          them to library episodes (or create a new movie), and move them into
          the library.
        </p>
      </div>

      <div className="space-y-5">
      <form onSubmit={handleScan} className="space-y-2">
        <div className="flex flex-wrap gap-3">
          <label className="min-w-0 flex-1 basis-72">
            <span className="sr-only">Folder to scan</span>
            <input
              type="text"
              value={pathInput}
              onChange={(event) => setPathInput(event.target.value)}
              placeholder="~/Downloads/Videos"
              className="min-h-11 w-full rounded-md border border-border bg-surface px-3 py-2.5 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
            />
          </label>
          <label className="block">
            <span className="sr-only">Folder levels to scan</span>
            <RadixSelect
              value={depthInput}
              onValueChange={setDepthInput}
              ariaLabel="Folder levels to scan"
              options={[
                { value: "2", label: "2 levels" },
                { value: "3", label: "3 levels" },
                { value: "5", label: "5 levels" },
                { value: "8", label: "8 levels" },
              ]}
              className="min-h-11"
            />
          </label>
          <Button
            type="button"
            variant="secondary"
            loading={pickFolder.isPending}
            disabled={pickFolder.isPending || scan.isPending}
            onClick={() =>
              pickFolder.mutate(undefined, {
                onSuccess: (result) => {
                  if (!result.cancelled && result.path) setPathInput(result.path);
                },
                onError: (error) =>
                  toast.error(detailOf(error, "Could not open the folder picker.")),
              })
            }
          >
            {pickFolder.isPending ? "Choosing…" : "Browse…"}
          </Button>
          <Button
            type="submit"
            variant="primary"
            loading={scan.isPending}
            disabled={scan.isPending}
            icon={<Search aria-hidden="true" className="size-4" />}
          >
            {scan.isPending ? "Scanning…" : "Scan"}
          </Button>
        </div>
        {pickFolder.isPending && showPickerHint ? (
          <p role="status" className="text-meta text-muted">
            Waiting for the folder picker on this machine…
          </p>
        ) : null}
        <p className="text-meta text-muted">
          {resolvedPath ? (
            <span className="font-mono">
              Scanned {resolvedPath.replace(/^\/home\/[^/]+/, "~")}
            </span>
          ) : (
            <>
              Leave empty to scan <span className="font-mono">~/Downloads/Videos</span>
              {" "}— <span className="font-mono">~</span> is your home folder;
              any other folder works too, except your library folder itself.
            </>
          )}
        </p>
      </form>

      {!scan.isPending && items == null && !scanError ? (
        <EmptyState
          icon={FolderSearch}
          title="No folder scanned yet"
          message="Scan ~/Downloads/Videos to match files you already have to your library."
        />
      ) : null}

      {scan.isPending ? (
        <div aria-busy="true" aria-label="Scanning folder" className="space-y-3">
          <p role="status" className="text-meta text-muted">
            Scanning your folder…
          </p>
          <Skeleton className="h-28 w-full" />
          <Skeleton className="h-28 w-full" />
          <Skeleton className="h-28 w-full" />
        </div>
      ) : null}

      {scanError ? (
        <ErrorState
          message={scanError}
          onRetry={() => runScan(pathInput)}
        />
      ) : null}

      {!scan.isPending && items != null && items.length === 0 ? (
        <EmptyState
          title="No video files found"
          message="No video files were found in that folder (try more levels if your files are nested deeper)."
        />
      ) : null}

      {items && items.length > 0
        ? (() => {
            const groups: {
              key: string;
              label: string;
              items: ImportScanItemOut[];
            }[] = [];
            const byKey = new Map<string, (typeof groups)[number]>();
            for (const item of items) {
              const { key, label } = groupKeyFor(item);
              let group = byKey.get(key);
              if (!group) {
                group = { key, label, items: [] };
                byKey.set(key, group);
                groups.push(group);
              }
              group.items.push(item);
            }
            const applyGroup = (group: (typeof groups)[number], value: string) => {
              setChoices((prev) => {
                const next = { ...prev };
                if (value.startsWith("title:")) {
                  const titleId = value.slice("title:".length);
                  for (const item of group.items) {
                    const suggestion = item.suggestions.find(
                      (s2) => String(s2.title_id) === titleId,
                    );
                    if (suggestion) {
                      next[item.path] = String(suggestion.episode_id);
                    }
                  }
                } else {
                  for (const item of group.items) {
                    next[item.path] = value;
                  }
                }
                return next;
              });
            };
            return groups.map((group) => {
              const titles = new Map<string, string>();
              for (const item of group.items) {
                for (const suggestion of item.suggestions) {
                  titles.set(String(suggestion.title_id), suggestion.title_name);
                }
              }
              return (
                <section key={group.key} aria-label={`Files for ${group.label}`}>
                  <div className="flex flex-wrap items-center gap-3 pt-2 pb-1">
                    <h2 className="text-sm font-semibold text-text">
                      {group.label}
                    </h2>
                    <span className="text-xs text-muted">
                      {group.items.length}{" "}
                      {group.items.length === 1 ? "file" : "files"}
                    </span>
                    <RadixSelect
                      value={groupChoices[group.key] ?? ""}
                      onValueChange={(value) => {
                        setGroupChoices((prev) => ({ ...prev, [group.key]: value }));
                        applyGroup(group, value);
                      }}
                      ariaLabel={`Assign all files in ${group.label}`}
                      placeholder="Assign all…"
                      options={[
                        ...[...titles.entries()].map(([id, name]) => ({
                          value: `title:${id}`,
                          label: name,
                        })),
                        { value: NEW_TV_VALUE, label: "New series…" },
                        { value: NEW_MOVIE_VALUE, label: "New movie…" },
                      ]}
                    />
                  </div>
                  <ul className="divide-y divide-border">
                    {group.items.map((item) => (
                      <ImportRow
                        key={item.path}
                        item={item}
                        choice={choices[item.path] ?? ""}
                        onChoiceChange={(value) =>
                          setChoices((prev) => ({ ...prev, [item.path]: value }))
                        }
                      />
                    ))}
                  </ul>
                </section>
              );
            });
          })()
        : null}
      </div>
    </section>
  );
}
