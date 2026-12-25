import { describe, expect, it } from "vitest";

import { historyEntryVisited, shouldRedirectToWelcome } from "./welcomeGuard";

describe("shouldRedirectToWelcome", () => {
  const cases: Array<{
    name: string;
    input: Parameters<typeof shouldRedirectToWelcome>[0];
    want: boolean;
  }> = [
    {
      name: "fresh install at home redirects",
      input: { onboarded: false, pathname: "/", entryVisited: false },
      want: true,
    },
    {
      name: "onboarded install stays",
      input: { onboarded: true, pathname: "/", entryVisited: false },
      want: false,
    },
    {
      name: "settings not loaded yet waits",
      input: { onboarded: undefined, pathname: "/", entryVisited: false },
      want: false,
    },
    {
      name: "deep links are unaffected",
      input: { onboarded: false, pathname: "/title/3", entryVisited: false },
      want: false,
    },
    {
      name: "wizard route itself is unaffected",
      input: { onboarded: false, pathname: "/welcome", entryVisited: false },
      want: false,
    },
    {
      name: "POP return to a visited home entry is not hijacked",
      input: { onboarded: false, pathname: "/", entryVisited: true },
      want: false,
    },
  ];
  for (const tc of cases) {
    it(tc.name, () => {
      expect(shouldRedirectToWelcome(tc.input)).toBe(tc.want);
    });
  }
});

describe("historyEntryVisited", () => {
  it("detects the saved focus signature", () => {
    expect(historyEntryVisited({ cfFocus: "button:Save" })).toBe(true);
    expect(historyEntryVisited({})).toBe(false);
    expect(historyEntryVisited(null)).toBe(false);
    expect(historyEntryVisited(undefined)).toBe(false);
    expect(historyEntryVisited("x")).toBe(false);
  });
});
