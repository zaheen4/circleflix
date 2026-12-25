/**
 * Mirror of the backend fuzzy name scoring (internal/api
 * search_fuzzy.go): users cannot be trusted to spell titles
 * accurately from memory, so matching is forgiving while
 * ranking stays strict — exact and prefix matches always
 * outrank token and typo matches.
 */
export interface NameMatchScore {
  tier: number;
  yearMismatch: number;
  editDist: number;
  lenDiff: number;
}

export function normalizeSearchText(text: string): string {
  return text
    .normalize("NFD")
    .replace(/\p{M}/gu, "")
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, " ")
    .trim()
    .replace(/\s+/g, " ");
}

function searchTokens(norm: string): string[] {
  return norm === "" ? [] : norm.split(" ");
}

const SEARCH_STOPWORDS = new Set(["the", "a", "an"]);

/** Drop article stopwords from query tokens (when others remain). */
function dropStopwords(toks: string[]): string[] {
  const out = toks.filter((t) => !SEARCH_STOPWORDS.has(t));
  return out.length > 0 ? out : toks;
}

function splitQueryYear(toks: string[]): {
  year: number;
  rest: string[];
  found: boolean;
} {
  for (let i = 0; i < toks.length; i++) {
    if (/^(19|20)\d\d$/.test(toks[i])) {
      return {
        year: Number(toks[i]),
        rest: [...toks.slice(0, i), ...toks.slice(i + 1)],
        found: true,
      };
    }
  }
  return { year: 0, rest: toks, found: false };
}

function maxEditsForToken(tok: string): number {
  if (tok.length <= 3) return 0;
  if (tok.length <= 5) return 1;
  return 2;
}

/** Restricted Damerau–Levenshtein (adjacent transposition = 1). */
export function damerauLevenshtein(a: string, b: string): number {
  const ar = [...a];
  const br = [...b];
  const la = ar.length;
  const lb = br.length;
  if (la === 0) return lb;
  if (lb === 0) return la;
  let prev2: number[] = [];
  let prev: number[] = Array.from({ length: lb + 1 }, (_, j) => j);
  let cur: number[] = new Array(lb + 1).fill(0);
  for (let i = 1; i <= la; i++) {
    cur[0] = i;
    for (let j = 1; j <= lb; j++) {
      const cost = ar[i - 1] === br[j - 1] ? 0 : 1;
      let best = Math.min(prev[j] + 1, cur[j - 1] + 1, prev[j - 1] + cost);
      if (i > 1 && j > 1 && ar[i - 1] === br[j - 2] && ar[i - 2] === br[j - 1]) {
        best = Math.min(best, prev2[j - 2] + 1);
      }
      cur[j] = best;
    }
    [prev2, prev, cur] = [prev, cur, prev2];
  }
  return prev[lb];
}

function tokenEditDist(qTok: string, cTok: string): number {
  if (
    cTok === qTok ||
    cTok.startsWith(qTok) ||
    cTok.includes(qTok)
  ) {
    return 0;
  }
  return damerauLevenshtein(qTok, cTok);
}

function tokenFuzzyMatch(qTok: string, cTok: string): boolean {
  return (
    cTok.startsWith(qTok) ||
    cTok.includes(qTok) ||
    damerauLevenshtein(qTok, cTok) <= maxEditsForToken(qTok)
  );
}

export function scoreNameMatch(
  queryNorm: string,
  candName: string,
  candYear: number | null | undefined,
  queryYear: number,
  hasQueryYear: boolean,
  qToks: string[],
): NameMatchScore | null {
  const candNorm = normalizeSearchText(candName);
  const cToks = searchTokens(candNorm);
  const yearMismatch =
    hasQueryYear && candYear != null && candYear !== queryYear ? 1 : 0;
  const lenDiff = Math.abs(candNorm.length - queryNorm.length);
  if (qToks.length === 0) {
    if (hasQueryYear && candYear === queryYear) {
      return { tier: 3, yearMismatch: 0, editDist: 0, lenDiff };
    }
    return null;
  }
  let totalEdit = 0;
  for (const qt of qToks) {
    let best = Number.POSITIVE_INFINITY;
    for (const ct of cToks) best = Math.min(best, tokenEditDist(qt, ct));
    totalEdit += best === Number.POSITIVE_INFINITY ? qt.length : best;
  }
  if (candNorm === queryNorm) {
    return { tier: 0, yearMismatch, editDist: 0, lenDiff };
  }
  if (candNorm.startsWith(queryNorm)) {
    return { tier: 1, yearMismatch, editDist: totalEdit, lenDiff };
  }
  let allPrefix = true;
  let allSubstring = true;
  for (const qt of qToks) {
    let prefixHit = false;
    let substrHit = false;
    for (const ct of cToks) {
      if (ct.startsWith(qt)) prefixHit = true;
      if (ct.includes(qt)) substrHit = true;
    }
    if (!prefixHit) allPrefix = false;
    if (!substrHit) allSubstring = false;
  }
  if (allPrefix) return { tier: 2, yearMismatch, editDist: totalEdit, lenDiff };
  if (allSubstring) {
    return { tier: 3, yearMismatch, editDist: totalEdit, lenDiff };
  }
  const allFuzzy = qToks.every((qt) => cToks.some((ct) => tokenFuzzyMatch(qt, ct)));
  if (allFuzzy) {
    return { tier: 4, yearMismatch, editDist: totalEdit, lenDiff };
  }
  return null;
}

function compareScores(a: NameMatchScore, b: NameMatchScore): number {
  return (
    a.tier - b.tier ||
    a.yearMismatch - b.yearMismatch ||
    a.editDist - b.editDist ||
    a.lenDiff - b.lenDiff
  );
}

/** Fuzzy-filter + rank items by name against a raw user query. */
export function rankNamesForQuery<T extends { name: string; year?: number | null }>(
  query: string,
  items: readonly T[],
): T[] {
  const queryNorm = normalizeSearchText(query);
  if (!queryNorm) return [];
  const { year, rest, found } = splitQueryYear(searchTokens(queryNorm));
  const qToks = dropStopwords(rest);
  const scored: { item: T; score: NameMatchScore }[] = [];
  for (const item of items) {
    const score = scoreNameMatch(
      queryNorm,
      item.name,
      item.year ?? null,
      year,
      found,
      qToks,
    );
    if (score) scored.push({ item, score });
  }
  scored.sort((a, b) => {
    const byScore = compareScores(a.score, b.score);
    if (byScore !== 0) return byScore;
    const byName = a.item.name
      .toLowerCase()
      .localeCompare(b.item.name.toLowerCase());
    return byName !== 0 ? byName : 0;
  });
  return scored.map((s) => s.item);
}

/** Closest title name for a "Did you mean …?" suggestion. */
export function bestDidYouMeanForQuery(
  query: string,
  names: readonly string[],
): string | null {
  const queryNorm = normalizeSearchText(query);
  const qToks = dropStopwords(searchTokens(queryNorm));
  if (qToks.length === 0) return null;
  let bestTotal = Number.POSITIVE_INFINITY;
  let best: string | null = null;
  for (const name of names) {
    const cToks = searchTokens(normalizeSearchText(name));
    let total = 0;
    let anyClose = false;
    for (const qt of qToks) {
      let minDist = Number.POSITIVE_INFINITY;
      for (const ct of cToks) {
        minDist = Math.min(minDist, tokenEditDist(qt, ct));
      }
      if (minDist === Number.POSITIVE_INFINITY) minDist = qt.length;
      if (minDist <= maxEditsForToken(qt)) anyClose = true;
      total += minDist;
    }
    if (anyClose && total < bestTotal) {
      bestTotal = total;
      best = name;
    }
  }
  return best;
}

/** Maximum recent searches kept (Add page chips and suggestions). */
export const MAX_RECENT_SEARCHES = 5;

/**
 * Clean a newest-first recents list: drop blanks and duplicates
 * (by normalized text), and collapse typing fragments — when one
 * entry is a prefix of another, keep only the longer (more
 * complete) query. Order follows first appearance, capped at
 * MAX_RECENT_SEARCHES.
 */
export function cleanRecentSearches(list: readonly string[]): string[] {
  const kept: { text: string; norm: string }[] = [];
  for (const raw of list) {
    const text = raw.trim();
    const norm = normalizeSearchText(text);
    if (!text || !norm) continue;
    const clash = kept.findIndex(
      (k) => k.norm === norm || k.norm.startsWith(norm) || norm.startsWith(k.norm),
    );
    if (clash >= 0) {
      if (norm.length > kept[clash].norm.length) {
        kept[clash] = { text, norm };
      }
      continue;
    }
    kept.push({ text, norm });
  }
  return kept.slice(0, MAX_RECENT_SEARCHES).map((k) => k.text);
}

/** Prepend a completed search to a recents list, cleaned and capped. */
export function addRecentSearch(
  prev: readonly string[],
  query: string,
): string[] {
  return cleanRecentSearches([query, ...prev]);
}
