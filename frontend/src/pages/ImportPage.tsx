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
  type ImportGroupOut,
  type ImportGroupSuggestionOut,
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
  suggestions: ImportGroupSuggestionOut[];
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
  suggestions,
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
  const chosen = suggestions.find((s) => `title:${s.title_id}` === choice);
  const showNumbers = isNewTV || chosen?.kind === "tv";
  const needsNumber = showNumbers && draft.episode.trim() === "";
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
            {needsNumber ? (
              <span className="rounded-full border border-danger px-2 py-0.5 text-xs font-medium text-danger">
                Needs episode #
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
              ) : choice === "" && suggestions.length === 0 ? (
                <span className="rounded-full border border-danger px-2 py-0.5 text-[11px] font-medium text-danger">
                  No suggestions — pick below or create new
                </span>
              ) : choice === "" ? (
                <span className="rounded-full border border-border px-2 py-0.5 text-[11px] font-medium text-muted">
                  Pick a match
                </span>
              ) : null}
            </span>
            <RadixSelect
              value={choice}
              onValueChange={onChoiceChange}
              ariaLabel="Match in library"
              placeholder={
                suggestions.length > 0
                  ? "Choose a match…"
                  : "Choose a match, new movie, or new series…"
              }
              className={inputClass}
              options={[
                ...suggestions.map((suggestion) => ({
                  value: `title:${suggestion.title_id}`,
                  label: `${suggestion.title_name} (${suggestion.kind === "tv" ? "series" : "movie"}) · ${suggestion.score}%`,
                })),
                { value: NEW_MOVIE_VALUE, label: "New movie…" },
                { value: NEW_TV_VALUE, label: "New series…" },
              ]}
            />
          </label>

          {isNewTitle || showNumbers ? (
            <div className="grid gap-3 sm:grid-cols-[1fr_8rem_6rem_6rem]">
              {isNewTitle ? (
                <>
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
                </>
              ) : null}
              {showNumbers ? (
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
                      placeholder="№"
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
  const [scanGroups, setScanGroups] = useState<ImportGroupOut[] | null>(null);
  const [seqStarts, setSeqStarts] = useState<Record<string, string>>({});
  const items = useMemo(
    () => (scanGroups ? scanGroups.flatMap((g) => g.items) : null),
    [scanGroups],
  );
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
    setScanGroups(null);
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
          setScanGroups(data.groups);
          setResolvedPath(data.path);
          const initChoices: Record<string, string> = {};
          const initDrafts: Record<string, NewTitleDraft> = {};
          const initGroupChoices: Record<string, string> = {};
          const initGroupTitles: Record<string, { name: string; year: string }> = {};
          for (const group of data.groups) {
            // Only an exact folder-name match comes preselected
            // (backend-computed); everything else starts unassigned.
            const preselected = group.suggestions.find((s) => s.preselect);
            const groupChoice = preselected ? `title:${preselected.title_id}` : "";
            initGroupChoices[group.id] = groupChoice;
            const guessedGroup = guessMovie(group.folder_name);
            initGroupTitles[group.id] = {
              name: guessedGroup.name,
              year: guessedGroup.year,
            };
            for (const item of group.items) {
              initChoices[item.path] = groupChoice;
              const guessed = guessMovie(item.path);
              initDrafts[item.path] = {
                name: guessed.name,
                year: guessed.year,
                season: String(
                  item.season_hint ??
                    item.parsed_episode?.season ??
                    seasonFromParentName(item.parent_name),
                ),
                episode:
                  item.number_hint != null
                    ? String(item.number_hint)
                    : item.parsed_episode?.episode != null
                      ? String(item.parsed_episode.episode)
                      : "",
              };
            }
          }
          setChoices(initChoices);
          setDrafts(initDrafts);
          setGroupChoices(initGroupChoices);
          setGroupTitles(initGroupTitles);
          setSeqStarts({});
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
    const groupByPath = new Map<string, ImportGroupOut>();
    for (const g of scanGroups ?? []) {
      for (const it of g.items) groupByPath.set(it.path, g);
    }
    for (const item of items ?? []) {
      if (results[item.path]?.ok) continue;
      const choice = choices[item.path] ?? "";
      if (choice === "") continue;
      const draft = drafts[item.path];
      const seasonNum = Number.parseInt(draft?.season ?? "", 10);
      const episodeNum = Number.parseInt(draft?.episode ?? "", 10);
      const hasEpisode = !Number.isNaN(episodeNum) && episodeNum > 0;
      if (choice === NEW_MOVIE_VALUE || choice === NEW_TV_VALUE) {
        const yearNum = draft?.year.trim() ? Number(draft.year) : null;
        if (!draft?.name.trim()) continue;
        if (choice === NEW_TV_VALUE) {
          if (!hasEpisode) continue; // needs an episode number first
          payload.push({
            src_path: item.path,
            new_tv: { name: draft.name.trim(), year: yearNum },
            season_number: Number.isNaN(seasonNum) ? 1 : seasonNum,
            episode_number: episodeNum,
          });
        } else {
          payload.push({
            src_path: item.path,
            new_movie: { name: draft.name.trim(), year: yearNum },
          });
        }
      } else if (choice.startsWith("title:")) {
        const titleId = Number(choice.slice("title:".length));
        const suggestion = (groupByPath.get(item.path)?.suggestions ?? []).find(
          (s2) => s2.title_id === titleId,
        );
        if (suggestion?.kind === "tv") {
          if (!hasEpisode) continue; // needs an episode number first
          payload.push({
            src_path: item.path,
            title_id: titleId,
            season_number: Number.isNaN(seasonNum) ? undefined : seasonNum,
            episode_number: episodeNum,
          });
        } else {
          payload.push({ src_path: item.path, title_id: titleId });
        }
      } else {
        continue;
      }
      byPath.set(item.path, item);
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
    if (!scanGroups) return [];
    const list = scanGroups.map((g) => ({
      key: g.id,
      label: g.folder_name,
      backend: g,
      items: g.items,
    }));
    // Groups with any suggestion first; the rest need attention.
    list.sort((a, b) => {
      const aMatched = a.backend.suggestions.length > 0 ? 0 : 1;
      const bMatched = b.backend.suggestions.length > 0 ? 0 : 1;
      return aMatched - bMatched || a.label.localeCompare(b.label);
    });
    return list;
  }, [scanGroups]);

  const groupIdByPath = useMemo(() => {
    const m = new Map<string, string>();
    for (const g of scanGroups ?? []) {
      for (const it of g.items) m.set(it.path, g.id);
    }
    return m;
  }, [scanGroups]);

  const duplicatePaths = useMemo(() => {
    const counts = new Map<string, number>();
    for (const item of items ?? []) {
      if (!item.parsed_episode) continue;
      const k = `${groupIdByPath.get(item.path) ?? ""}|${item.parsed_episode.season}x${item.parsed_episode.episode}`;
      counts.set(k, (counts.get(k) ?? 0) + 1);
    }
    const dup = new Set<string>();
    for (const item of items ?? []) {
      if (!item.parsed_episode) continue;
      const k = `${groupIdByPath.get(item.path) ?? ""}|${item.parsed_episode.season}x${item.parsed_episode.episode}`;
      if ((counts.get(k) ?? 0) > 1) dup.add(item.path);
    }
    return dup;
  }, [items, groupIdByPath]);

  const matchedCount = (scanGroups ?? []).reduce(
    (n, g) => n + (g.suggestions.length > 0 ? g.items.length : 0),
    0,
  );

  // Two files pointed at the same library episode: almost always a
  // mistake the user should see before reviewing moves.
  const effectiveEpisodeKey = (item: ImportScanItemOut): string | null => {
    const choice = choices[item.path] ?? "";
    const draft = drafts[item.path];
    const ep = draft?.episode.trim() ?? "";
    if (choice.startsWith("title:")) {
      const suggestion = scanGroups
        ?.find((g) => g.items.some((i) => i.path === item.path))
        ?.suggestions.find((s2) => `title:${s2.title_id}` === choice);
      if (suggestion?.kind !== "tv") return null;
      return `${choice}|${draft?.season ?? ""}x${ep}`;
    }
    if (choice === NEW_TV_VALUE) {
      return `newtv:${(draft?.name ?? "").toLowerCase()}|${draft?.season ?? ""}x${ep}`;
    }
    return null;
  };

  const duplicateChoicePaths = useMemo(() => {
    const counts = new Map<string, number>();
    const keys = new Map<string, string>();
    for (const item of items ?? []) {
      const k = effectiveEpisodeKey(item);
      if (!k) continue;
      keys.set(item.path, k);
      counts.set(k, (counts.get(k) ?? 0) + 1);
    }
    const dup = new Set<string>();
    for (const [path, k] of keys) {
      if ((counts.get(k) ?? 0) > 1) dup.add(path);
    }
    return dup;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [items, choices, drafts, scanGroups]);

  const applyGroup = (
    group: { key: string; items: ImportScanItemOut[] },
    value: string,
  ) => {
    setChoices((prev) => {
      const next = { ...prev };
      for (const item of group.items) {
        next[item.path] = value;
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

  // Assign sequential episode numbers to unnumbered files in a group,
  // in filename order, starting at the user's offset and skipping
  // numbers already hinted elsewhere in the group.
  const applySequentialNumbers = (group: ImportGroupOut) => {
    const start = Number.parseInt(seqStarts[group.id] ?? "", 10) || 1;
    const used = new Set<number>();
    for (const item of group.items) {
      const hinted = item.number_hint ?? item.parsed_episode?.episode;
      if (hinted != null) used.add(hinted);
    }
    const unnumbered = group.items
      .filter((i) => i.number_hint == null && i.parsed_episode?.episode == null)
      .sort((a, b) => basename(a.path).localeCompare(basename(b.path)));
    let next = start;
    setDrafts((prev) => {
      const updated = { ...prev };
      for (const item of unnumbered) {
        while (used.has(next)) next += 1;
        updated[item.path] = {
          ...(updated[item.path] ?? { name: "", year: "", season: "1", episode: "" }),
          episode: String(next),
        };
        used.add(next);
        next += 1;
      }
      return updated;
    });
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

  const visibleGroups = groups.filter((group) => {
    if (filter === "matched") return group.backend.suggestions.length > 0;
    if (filter === "needs") return group.backend.suggestions.length === 0;
    return true;
  });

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
        const needsCount = group.items.filter(
          (i) => (choices[i.path] ?? "") === "",
        ).length;
        const hasUnnumbered = group.items.some(
          (i) => i.number_hint == null && i.parsed_episode?.episode == null,
        );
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
                  ...group.backend.suggestions.map((suggestion) => ({
                    value: `title:${suggestion.title_id}`,
                    label: `${suggestion.title_name} (${suggestion.kind === "tv" ? "series" : "movie"})`,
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
            {group.backend.kind === "series" && hasUnnumbered ? (
              <div className="flex flex-wrap items-center gap-2 pb-3">
                <span className="text-xs text-muted">
                  Some files have no episode number.
                </span>
                <label className="flex items-center gap-1.5 text-xs font-medium text-muted">
                  Start at
                  <input
                    type="number"
                    min={1}
                    value={seqStarts[group.key] ?? ""}
                    onChange={(event) =>
                      setSeqStarts((prev) => ({
                        ...prev,
                        [group.key]: event.target.value,
                      }))
                    }
                    placeholder="1"
                    aria-label={`First episode number for unnumbered files in ${group.label}`}
                    className="min-h-11 w-20 rounded-md border border-border bg-surface2 px-2.5 py-2 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text"
                  />
                </label>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => applySequentialNumbers(group.backend)}
                >
                  Number episodes in order
                </Button>
              </div>
            ) : null}
            <ul className="divide-y divide-border">
              {group.items.map((item) => (
                <ImportRow
                  key={item.path}
                  item={item}
                  suggestions={group.backend.suggestions}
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
