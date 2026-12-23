import {
  AlertCircle,
  Check,
  FolderSearch,
  Search,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";

import {
  ApiError,
  type ImportCommitItem,
  type ImportCommitResultOut,
  type ImportScanItemOut,
} from "../api/client";
import {
  useImportCommit,
  useMoveJournals,
  usePickLibraryFolder,
  useScanImport,
  useUndoMoveJournal,
} from "../api/hooks";
import { Button } from "../components/Button";
import { RadixSelect } from "../components/select";
import { SegmentedControl } from "../components/SegmentedControl";
import { DialogShell } from "../components/dialog";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { Skeleton } from "../components/Skeleton";
import { useToast } from "../components/Toast";
import { formatBytes } from "../lib/format";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";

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

function dirname(path: string): string {
  const parts = path.split(/[\\/]/).filter(Boolean);
  return parts.slice(0, -1).join("/");
}

function formatDuration(totalSeconds: number): string {
  const s = Math.round(totalSeconds);
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  const mm = h > 0 ? String(m).padStart(2, "0") : String(m);
  return `${h > 0 ? `${h}:` : ""}${mm}:${String(sec).padStart(2, "0")}`;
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
function tokenSet(text: string): Set<string> {
  return new Set(text.toLowerCase().match(/[a-z0-9]+/g) ?? []);
}

function groupKeyFor(item: ImportScanItemOut): { key: string; label: string } {
  let label = parseDisplayName(item.path).display;
  label = label
    .replace(/[\s._-]+(?:ep|episode)\s*\d+$/i, "")
    .replace(/[\s._-]+e\d{1,3}$/i, "")
    .trim();
  const grandparent = basename(dirname(item.path));
  const isSeasonLike = (name: string) =>
    /^(?:season|series)\s*\d+$/i.test(name.trim()) || /^s\d{1,2}$/i.test(name.trim());
  if (/^(?:ep|episode)?\s*\d+$/i.test(label) || /^e\d{1,3}$/i.test(label)) {
    label = isSeasonLike(item.parent_name) && grandparent ? grandparent : item.parent_name;
  } else if (item.suggestions.length > 0) {
    // Garbage filename ("randomname.mp4") inside a well-named folder:
    // label the group by the folder the match came from.
    const titleTokens = tokenSet(item.suggestions[0].title_name);
    const labelTokens = tokenSet(label);
    const overlaps = (set: Set<string>) => [...set].some((t) => titleTokens.has(t));
    if (!overlaps(labelTokens)) {
      if (overlaps(tokenSet(item.parent_name))) {
        label = item.parent_name;
      } else if (grandparent && overlaps(tokenSet(grandparent))) {
        label = grandparent;
      }
    }
  }
  return { key: label.toLowerCase(), label: label || item.parent_name };
}

function seasonFromParentName(parentName: string): number {
  const m = parentName.match(/(?:season|series)\s*(\d{1,3})/i) ?? parentName.match(/^s(\d{1,2})$/i);
  return m ? Number(m[1]) : 1;
}

interface NewTitleDraft {
  name: string;
  year: string;
  season: string;
  episode: string;
}

type FilterMode = "all" | "matched" | "needs";

interface ImportRowProps {
  item: ImportScanItemOut;
  choice: string;
  onChoiceChange: (value: string) => void;
  draft: NewTitleDraft;
  onDraftChange: (draft: NewTitleDraft) => void;
  result: { ok: boolean; dest?: string; error?: string } | null;
  isDuplicate: boolean;
  isDuplicateChoice: boolean;
}

function confidenceChip(score: number): { text: string; className: string } {
  if (score >= 80) {
    return {
      text: `Strong match · ${score}%`,
      className: "border-success text-success",
    };
  }
  if (score >= 50) {
    return {
      text: `Possible match · ${score}%`,
      className: "border-accent-text text-accent-text",
    };
  }
  return {
    text: `Weak match · ${score}%`,
    className: "border-danger text-danger",
  };
}

function ImportRow({
  item,
  choice,
  onChoiceChange,
  draft,
  onDraftChange,
  result,
  isDuplicate,
  isDuplicateChoice,
}: ImportRowProps) {
  const isNewMovie = choice === NEW_MOVIE_VALUE;
  const isNewTV = choice === NEW_TV_VALUE;
  const isNewTitle = isNewMovie || isNewTV;
  const chosen = item.suggestions.find((s) => String(s.episode_id) === choice);
  const parsedBadge = item.parsed_episode
    ? `S${String(item.parsed_episode.season).padStart(2, "0")}E${String(
        item.parsed_episode.episode,
      ).padStart(2, "0")}`
    : null;
  const parsedDisplay = parseDisplayName(item.path);
  const isSample = /(^|[.\-_ ])sample([.\-_ ]|$)/i.test(basename(item.path)) ||
    /sample/i.test(item.parent_name);

  const inputClass =
    "mt-1 min-h-11 w-full rounded-md border border-border bg-surface2 px-2.5 py-2 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text disabled:opacity-65";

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
          <p className="flex flex-wrap items-center gap-1.5">
            {parsedBadge ? (
              <span className="rounded-full border border-accent-text px-2 py-0.5 text-xs font-medium text-accent-text">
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
            {item.duration_seconds != null ? (
              <span className="cf-numeric rounded-full border border-border bg-surface2 px-2 py-0.5 text-xs text-muted">
                {formatDuration(item.duration_seconds)}
              </span>
            ) : null}
            {isSample ? (
              <span className="rounded-full border border-border bg-surface2 px-2 py-0.5 text-xs text-muted">
                Likely sample
              </span>
            ) : null}
            {isDuplicate ? (
              <span className="rounded-full border border-danger px-2 py-0.5 text-xs font-medium text-danger">
                Duplicate file for {parsedBadge}
              </span>
            ) : null}
            {isDuplicateChoice ? (
              <span className="rounded-full border border-danger px-2 py-0.5 text-xs font-medium text-danger">
                Same episode chosen for another file
              </span>
            ) : null}
          </p>
          <p className="cf-numeric text-xs text-muted" title={item.path}>
            {item.parent_name} · {formatBytes(item.size_bytes)}
          </p>
        </div>
        {result?.ok ? (
          <span className="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-success px-2.5 py-1.5 text-xs font-medium text-success">
            <Check aria-hidden="true" className="size-3.5" />
            Imported
          </span>
        ) : null}
      </div>

      {result?.ok ? (
        result.dest ? (
          <p className="cf-numeric truncate text-xs text-muted" title={result.dest}>
            → {result.dest}
          </p>
        ) : null
      ) : (
        <div className="space-y-3">
          <label className="block text-xs font-medium text-muted">
            <span className="flex flex-wrap items-center gap-2">
              Match in library
              {chosen ? (
                <span
                  className={`rounded-full border px-2 py-0.5 text-[11px] font-medium ${confidenceChip(chosen.score).className}`}
                >
                  {confidenceChip(chosen.score).text}
                </span>
              ) : choice === "" && item.suggestions.length === 0 ? (
                <span className="rounded-full border border-danger px-2 py-0.5 text-[11px] font-medium text-danger">
                  No suggestions — pick below or create new
                </span>
              ) : null}
            </span>
            <RadixSelect
              value={choice}
              onValueChange={onChoiceChange}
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
                  label: `${episodeLabel(suggestion)} · ${suggestion.score}%`,
                })),
                { value: NEW_MOVIE_VALUE, label: "New movie…" },
                { value: NEW_TV_VALUE, label: "New series…" },
              ]}
            />
          </label>

          {isNewTitle ? (
            <div className="grid gap-3 sm:grid-cols-[1fr_8rem_6rem_6rem]">
              <label className="block text-xs font-medium text-muted">
                {isNewTV ? "Series name" : "Movie name"}
                <input
                  type="text"
                  value={draft.name}
                  onChange={(event) =>
                    onDraftChange({ ...draft, name: event.target.value })
                  }
                  className={inputClass}
                />
              </label>
              <label className="block text-xs font-medium text-muted">
                Year
                <input
                  type="number"
                  value={draft.year}
                  onChange={(event) =>
                    onDraftChange({ ...draft, year: event.target.value })
                  }
                  placeholder="2020"
                  className={inputClass}
                />
              </label>
              {isNewTV ? (
                <>
                  <label className="block text-xs font-medium text-muted">
                    Season
                    <input
                      type="number"
                      min={0}
                      value={draft.season}
                      onChange={(event) =>
                        onDraftChange({ ...draft, season: event.target.value })
                      }
                      className={inputClass}
                    />
                  </label>
                  <label className="block text-xs font-medium text-muted">
                    Episode
                    <input
                      type="number"
                      min={0}
                      value={draft.episode}
                      onChange={(event) =>
                        onDraftChange({ ...draft, episode: event.target.value })
                      }
                      className={inputClass}
                    />
                  </label>
                </>
              ) : null}
            </div>
          ) : null}

          {result && !result.ok ? (
            <p
              role="alert"
              className="flex items-start gap-2 rounded-md border border-danger bg-surface2 px-3 py-2 text-sm text-danger"
            >
              <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
              <span>{result.error}</span>
            </p>
          ) : null}
        </div>
      )}
    </li>
  );
}

interface PlanRow {
  item: ImportScanItemOut;
  dest: string | null;
  error: string | null;
}

export function ImportPage() {
  const scan = useScanImport();
  const commit = useImportCommit();
  const [pathInput, setPathInput] = useState("");
  const [choices, setChoices] = useState<Record<string, string>>({});
  const [drafts, setDrafts] = useState<Record<string, NewTitleDraft>>({});
  const [groupChoices, setGroupChoices] = useState<Record<string, string>>({});
  const [groupTitles, setGroupTitles] = useState<
    Record<string, { name: string; year: string }>
  >({});
  const [depthInput, setDepthInput] = useState("3");
  const [items, setItems] = useState<ImportScanItemOut[] | null>(null);
  const [resolvedPath, setResolvedPath] = useState<string | null>(null);
  const [filter, setFilter] = useState<FilterMode>("all");
  const [lastJournalId, setLastJournalId] = useState<number | null>(null);
  const moveJournals = useMoveJournals();
  // Offer undo for the latest import batch even after a reload.
  useEffect(() => {
    if (lastJournalId != null) return;
    const latest = (moveJournals.data ?? []).find(
      (j) => j.kind === "import" && !j.undone_at,
    );
    if (latest) setLastJournalId(latest.id);
  }, [moveJournals.data, lastJournalId]);
  const [undoConfirmOpen, setUndoConfirmOpen] = useState(false);
  const undoMove = useUndoMoveJournal();
  const [results, setResults] = useState<
    Record<string, { ok: boolean; dest?: string; error?: string }>
  >({});
  const [plan, setPlan] = useState<PlanRow[] | null>(null);
  const [planError, setPlanError] = useState<string | null>(null);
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
    setPlan(null);
    setPlanError(null);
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
          const initChoices: Record<string, string> = {};
          const initDrafts: Record<string, NewTitleDraft> = {};
          const seqByGroup = new Map<string, number>();
          for (const item of data.items) {
            initChoices[item.path] = item.suggestions[0]
              ? String(item.suggestions[0].episode_id)
              : "";
            const guessed = guessMovie(item.path);
            const { key } = groupKeyFor(item);
            const next = (seqByGroup.get(key) ?? 0) + 1;
            seqByGroup.set(key, next);
            initDrafts[item.path] = {
              name: guessed.name,
              year: guessed.year,
              season: String(
                item.parsed_episode?.season ?? seasonFromParentName(item.parent_name),
              ),
              episode: String(item.parsed_episode?.episode ?? next),
            };
          }
          setChoices(initChoices);
          setDrafts(initDrafts);
          setGroupChoices({});
          setGroupTitles({});
          setResults({});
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

  /** Build the commit payload for every row with a usable choice. */
  const buildPayload = (): { items: ImportCommitItem[]; byPath: Map<string, ImportScanItemOut> } => {
    const byPath = new Map<string, ImportScanItemOut>();
    const payload: ImportCommitItem[] = [];
    for (const item of items ?? []) {
      if (results[item.path]?.ok) continue;
      const choice = choices[item.path] ?? "";
      if (choice === "") continue;
      byPath.set(item.path, item);
      if (choice === NEW_MOVIE_VALUE || choice === NEW_TV_VALUE) {
        const draft = drafts[item.path];
        const yearNum = draft?.year.trim() ? Number(draft.year) : null;
        if (!draft?.name.trim()) continue;
        if (choice === NEW_TV_VALUE) {
          payload.push({
            src_path: item.path,
            new_tv: { name: draft.name.trim(), year: yearNum },
            season_number: Number.parseInt(draft.season, 10) || 1,
            episode_number: Number.parseInt(draft.episode, 10) || 1,
          });
        } else {
          payload.push({
            src_path: item.path,
            new_movie: { name: draft.name.trim(), year: yearNum },
          });
        }
      } else {
        payload.push({ src_path: item.path, episode_id: Number(choice) });
      }
    }
    // Keep order aligned with items for the review list.
    return { items: payload, byPath };
  };

  const readyCount = useMemo(() => {
    if (!items) return 0;
    return buildPayload().items.length;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [items, choices, drafts, results]);

  const groups = useMemo(() => {
    if (!items) return [];
    const byKey = new Map<
      string,
      { key: string; label: string; items: ImportScanItemOut[] }
    >();
    const list: { key: string; label: string; items: ImportScanItemOut[] }[] = [];
    for (const item of items) {
      const { key, label } = groupKeyFor(item);
      let group = byKey.get(key);
      if (!group) {
        group = { key, label, items: [] };
        byKey.set(key, group);
        list.push(group);
      }
      group.items.push(item);
    }
    // Groups with any suggestion first; the rest need attention.
    list.sort((a, b) => {
      const aMatched = a.items.some((i) => i.suggestions.length > 0) ? 0 : 1;
      const bMatched = b.items.some((i) => i.suggestions.length > 0) ? 0 : 1;
      return aMatched - bMatched || a.label.localeCompare(b.label);
    });
    return list;
  }, [items]);

  const duplicatePaths = useMemo(() => {
    const counts = new Map<string, number>();
    for (const item of items ?? []) {
      if (!item.parsed_episode) continue;
      const { key } = groupKeyFor(item);
      const k = `${key}|${item.parsed_episode.season}x${item.parsed_episode.episode}`;
      counts.set(k, (counts.get(k) ?? 0) + 1);
    }
    const dup = new Set<string>();
    for (const item of items ?? []) {
      if (!item.parsed_episode) continue;
      const { key } = groupKeyFor(item);
      const k = `${key}|${item.parsed_episode.season}x${item.parsed_episode.episode}`;
      if ((counts.get(k) ?? 0) > 1) dup.add(item.path);
    }
    return dup;
  }, [items]);

  const matchedCount = (items ?? []).filter((i) => i.suggestions.length > 0).length;

  // Two files pointed at the same library episode: almost always a
  // mistake the user should see before reviewing moves.
  const duplicateChoicePaths = useMemo(() => {
    const counts = new Map<string, number>();
    for (const item of items ?? []) {
      const choice = choices[item.path] ?? "";
      if (choice === "" || choice.startsWith("__")) continue;
      counts.set(choice, (counts.get(choice) ?? 0) + 1);
    }
    const dup = new Set<string>();
    for (const item of items ?? []) {
      const choice = choices[item.path] ?? "";
      if (choice !== "" && !choice.startsWith("__") && (counts.get(choice) ?? 0) > 1) {
        dup.add(item.path);
      }
    }
    return dup;
  }, [items, choices]);

  const applyGroup = (
    group: { key: string; items: ImportScanItemOut[] },
    value: string,
  ) => {
    setChoices((prev) => {
      const next = { ...prev };
      if (value.startsWith("title:")) {
        const titleId = value.slice("title:".length);
        for (const item of group.items) {
          const suggestion = item.suggestions.find(
            (s2) => String(s2.title_id) === titleId,
          );
          if (suggestion) next[item.path] = String(suggestion.episode_id);
        }
      } else {
        for (const item of group.items) {
          next[item.path] = value;
        }
      }
      return next;
    });
    if (value === NEW_MOVIE_VALUE || value === NEW_TV_VALUE) {
      const gt = groupTitles[group.key];
      if (gt) {
        setDrafts((prev) => {
          const next = { ...prev };
          for (const item of group.items) {
            next[item.path] = { ...next[item.path], name: gt.name, year: gt.year };
          }
          return next;
        });
      }
    }
  };

  const reviewMoves = () => {
    const { items: payload, byPath } = buildPayload();
    if (payload.length === 0) return;
    setPlanError(null);
    commit.mutate(
      { items: payload, dry_run: true },
      {
        onSuccess: (data) => {
          setPlan(
            data.results.map((r: ImportCommitResultOut) => ({
              item: byPath.get(r.src_path) ?? ({} as ImportScanItemOut),
              dest: r.dest_path ?? null,
              error: r.ok ? null : (r.error ?? "Cannot import this file."),
            })),
          );
        },
        onError: (error) => {
          setPlanError(detailOf(error, "Could not preview the moves."));
        },
      },
    );
  };

  const confirmImport = () => {
    const { items: payload } = buildPayload();
    if (payload.length === 0) return;
    commit.mutate(
      { items: payload },
      {
        onSuccess: (data) => {
          const next: typeof results = { ...results };
          let okCount = 0;
          for (const r of data.results) {
            if (r.ok) {
              okCount += 1;
              next[r.src_path] = { ok: true, dest: r.dest_path ?? undefined };
            } else {
              next[r.src_path] = { ok: false, error: r.error ?? "Import failed." };
            }
          }
          setResults(next);
          setPlan(null);
          setLastJournalId(data.journal_id ?? null);
          const failCount = data.results.length - okCount;
          if (failCount === 0) {
            toast.success(
              `Imported ${okCount} ${okCount === 1 ? "file" : "files"}.`,
            );
          } else {
            toast.error(
              `Imported ${okCount}, ${failCount} failed — see rows below.`,
            );
          }
        },
        onError: (error) => {
          setPlanError(detailOf(error, "Import failed."));
        },
      },
    );
  };

  useDialogHistoryGuard(plan !== null, () => setPlan(null), {
    disabled: commit.isPending,
  });

  const visibleGroups = groups
    .map((group) => ({
      ...group,
      items: group.items.filter((item) => {
        if (filter === "matched") return item.suggestions.length > 0;
        if (filter === "needs") return item.suggestions.length === 0;
        return true;
      }),
    }))
    .filter((group) => group.items.length > 0);

  return (
    <section className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-title font-semibold text-text">Import existing files</h1>
        <p className="text-sm text-muted">
          Match files you already have to your library, review exactly where
          each one will land, then move them in one go. Nothing changes until
          you confirm.
        </p>
      </div>

      <div className="space-y-5">
      <form onSubmit={handleScan} className="space-y-2">
        <div className="flex flex-wrap gap-3">
          <label className="min-w-0 flex-1 basis-72">
            <span className="sr-only">Folder to scan</span>
            <input
              autoFocus
              type="text"
              value={pathInput}
              onChange={(event) => setPathInput(event.target.value)}
              placeholder="~/Downloads/Videos"
              className="min-h-11 w-full rounded-md border border-border bg-surface px-3 py-2.5 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text"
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
              pickFolder.mutate({ start: pathInput || undefined }, {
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
            {scan.isPending ? "Scanning…" : "Scan folder"}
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

      {items && items.length > 0 ? (
        <div className="flex flex-wrap items-center gap-3 rounded-lg border border-border bg-surface px-4 py-3">
          <p className="cf-numeric text-sm text-text">
            {items.length} {items.length === 1 ? "file" : "files"} found ·{" "}
            {matchedCount} with a suggested match ·{" "}
            {items.length - matchedCount} need attention
          </p>
          <SegmentedControl
            ariaLabel="Filter scanned files"
            value={filter}
            onChange={setFilter}
            options={[
              { value: "all", label: "All" },
              { value: "matched", label: "Matched" },
              { value: "needs", label: "Needs attention" },
            ]}
          />
        </div>
      ) : null}

      {visibleGroups.map((group) => {
        const titles = new Map<string, string>();
        for (const item of group.items) {
          for (const suggestion of item.suggestions) {
            titles.set(String(suggestion.title_id), suggestion.title_name);
          }
        }
        const needsCount = group.items.filter((i) => i.suggestions.length === 0).length;
        const groupChoice = groupChoices[group.key] ?? "";
        const isGroupNew = groupChoice === NEW_MOVIE_VALUE || groupChoice === NEW_TV_VALUE;
        return (
          <section
            key={group.key}
            aria-label={`Files for ${group.label}`}
            className="rounded-lg border border-border bg-surface px-4 py-3"
          >
            <div className="flex flex-wrap items-center gap-3 pt-1 pb-2">
              <h2 className="text-sm font-semibold text-text">{group.label}</h2>
              <span className="cf-numeric text-xs text-muted">
                {group.items.length} {group.items.length === 1 ? "file" : "files"}
                {needsCount > 0 ? ` · ${needsCount} need a match` : ""}
              </span>
              <RadixSelect
                value={groupChoice}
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
            {isGroupNew ? (
              <div className="grid gap-3 pb-3 sm:grid-cols-[1fr_8rem]">
                <label className="block text-xs font-medium text-muted">
                  {groupChoice === NEW_TV_VALUE ? "Series name (all files)" : "Movie name"}
                  <input
                    type="text"
                    value={groupTitles[group.key]?.name ?? group.label}
                    onChange={(event) => {
                      const name = event.target.value;
                      const year = groupTitles[group.key]?.year ?? "";
                      setGroupTitles((prev) => ({ ...prev, [group.key]: { name, year } }));
                      setDrafts((prev) => {
                        const next = { ...prev };
                        for (const item of group.items) {
                          next[item.path] = { ...next[item.path], name };
                        }
                        return next;
                      });
                    }}
                    className="mt-1 min-h-11 w-full rounded-md border border-border bg-surface2 px-2.5 py-2 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text"
                  />
                </label>
                <label className="block text-xs font-medium text-muted">
                  Year
                  <input
                    type="number"
                    value={groupTitles[group.key]?.year ?? ""}
                    onChange={(event) => {
                      const year = event.target.value;
                      const name = groupTitles[group.key]?.name ?? group.label;
                      setGroupTitles((prev) => ({ ...prev, [group.key]: { name, year } }));
                      setDrafts((prev) => {
                        const next = { ...prev };
                        for (const item of group.items) {
                          next[item.path] = { ...next[item.path], year };
                        }
                        return next;
                      });
                    }}
                    placeholder="2020"
                    className="mt-1 min-h-11 w-full rounded-md border border-border bg-surface2 px-2.5 py-2 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text"
                  />
                </label>
              </div>
            ) : null}
            <ul className="divide-y divide-border">
              {group.items.map((item) => (
                <ImportRow
                  key={item.path}
                  item={item}
                  choice={choices[item.path] ?? ""}
                  onChoiceChange={(value) =>
                    setChoices((prev) => ({ ...prev, [item.path]: value }))
                  }
                  draft={
                    drafts[item.path] ?? {
                      name: "",
                      year: "",
                      season: "1",
                      episode: "1",
                    }
                  }
                  onDraftChange={(draft) =>
                    setDrafts((prev) => ({
                      ...prev,
                      [item.path]: draft,
                    }))
                  }
                  result={results[item.path] ?? null}
                  isDuplicate={duplicatePaths.has(item.path)}
                  isDuplicateChoice={duplicateChoicePaths.has(item.path)}
                />
              ))}
            </ul>
          </section>
        );
      })}

      {lastJournalId != null ? (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border bg-surface px-4 py-3">
          <p className="text-sm text-muted">
            Files from the last import are in your library.
          </p>
          <Button
            variant="secondary"
            size="sm"
            onClick={() => setUndoConfirmOpen(true)}
          >
            Undo import
          </Button>
        </div>
      ) : null}

      {items && items.length > 0 ? (
        <div className="sticky bottom-0 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border bg-surface/95 px-4 py-3 backdrop-blur">
          <p className="text-sm text-muted">
            <span className="cf-numeric font-medium text-text">{readyCount}</span>{" "}
            {readyCount === 1 ? "file" : "files"} ready to import
            {readyCount === 0 ? " — choose a match for at least one file" : ""}
          </p>
          <Button
            variant="primary"
            disabled={readyCount === 0 || commit.isPending}
            loading={commit.isPending && plan !== null}
            onClick={reviewMoves}
          >
            Review moves…
          </Button>
        </div>
      ) : null}

      <DialogShell
        open={plan !== null}
        onClose={() => setPlan(null)}
        title="Review moves"
        description="Nothing has moved yet. Confirm to move these files into your library."
        pending={commit.isPending}
        className="max-w-2xl"
      >
        {planError ? (
          <p
            role="alert"
            className="flex items-start gap-2 rounded-md border border-danger bg-surface2 px-3 py-2 text-sm text-danger"
          >
            <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            <span>{planError}</span>
          </p>
        ) : null}
        <ul className="max-h-[50dvh] space-y-3 overflow-y-auto">
          {(plan ?? []).map((row, i) => (
            <li key={`${row.item.path}-${i}`} className="space-y-0.5">
              <p className="cf-numeric truncate text-sm text-text" title={row.item.path}>
                {basename(row.item.path)}
              </p>
              {row.error ? (
                <p className="flex items-start gap-1.5 text-xs text-danger">
                  <AlertCircle aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
                  <span>{row.error}</span>
                </p>
              ) : (
                <p className="cf-numeric truncate text-xs text-muted" title={row.dest ?? ""}>
                  → {row.dest ? `${dirname(row.dest)}/` : ""}
                  <span className="text-text">{row.dest ? basename(row.dest) : ""}</span>
                </p>
              )}
            </li>
          ))}
        </ul>
        <div className="flex flex-wrap justify-end gap-2 pt-1">
          <Button
            variant="secondary"
            disabled={commit.isPending}
            onClick={() => setPlan(null)}
          >
            Back
          </Button>
          <Button
            variant="primary"
            loading={commit.isPending}
            disabled={
              commit.isPending ||
              (plan ?? []).length === 0 ||
              (plan ?? []).every((r) => r.error !== null)
            }
            onClick={confirmImport}
          >
            Move {(plan ?? []).filter((r) => !r.error).length} files
          </Button>
        </div>
      </DialogShell>

      <DialogShell
        open={undoConfirmOpen}
        onClose={() => setUndoConfirmOpen(false)}
        title="Undo import?"
        description="Files from the last import move back to their original folder. Titles created by that import are removed when nothing has been watched or downloaded since."
        pending={undoMove.isPending}
      >
        <div className="flex flex-wrap justify-end gap-2 pt-1">
          <Button
            variant="secondary"
            disabled={undoMove.isPending}
            onClick={() => setUndoConfirmOpen(false)}
          >
            Keep files
          </Button>
          <Button
            variant="primary"
            loading={undoMove.isPending}
            disabled={undoMove.isPending}
            onClick={() => {
              if (lastJournalId == null) return;
              undoMove.mutate(
                { id: lastJournalId },
                {
                  onSuccess: (data) => {
                    setUndoConfirmOpen(false);
                    if (data.errors.length > 0) {
                      toast.error(data.errors[0]);
                    } else {
                      toast.success(
                        `Undone — ${data.moved_back} ${data.moved_back === 1 ? "file" : "files"} moved back.`,
                      );
                      setLastJournalId(null);
                      setResults({});
                    }
                  },
                  onError: (error) =>
                    toast.error(detailOf(error, "Could not undo the import.")),
                },
              );
            }}
          >
            Undo import
          </Button>
        </div>
      </DialogShell>
      </div>
    </section>
  );
}
