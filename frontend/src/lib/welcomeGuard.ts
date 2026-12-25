/**
 * First-run guard decision: redirect the bare home route to the
 * welcome wizard only for a not-yet-onboarded install arriving on a
 * fresh history entry. Deep links are unaffected (pathname gate),
 * and revisiting an entry the user already focused within
 * (Back/Forward restoration, marked by the cfFocus signature App
 * saves into that entry) is never hijacked. React Router reports
 * the initial document load as POP, so navigation type cannot
 * distinguish a fresh load from a traversal return — the visited
 * entry marker can.
 */
export function shouldRedirectToWelcome(input: {
  onboarded: boolean | undefined;
  pathname: string;
  entryVisited: boolean;
}): boolean {
  return (
    input.onboarded === false &&
    input.pathname === "/" &&
    !input.entryVisited
  );
}

/** Whether this history entry was visited before (focus signature present). */
export function historyEntryVisited(state: unknown): boolean {
  return (
    typeof state === "object" &&
    state !== null &&
    typeof (state as { cfFocus?: unknown }).cfFocus === "string"
  );
}
