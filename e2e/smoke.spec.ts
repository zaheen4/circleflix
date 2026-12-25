import { expect, test, type Page } from "@playwright/test";

// Browser smoke tier: boots the real binary (seeded from the v1
// upgrade fixture) and drives the built UI. Logic-heavy coverage
// stays in the Go and Vitest suites; this tier pins that the shipped
// artifact actually renders, navigates, and degrades gracefully.

function consoleErrors(page: Page): string[] {
  const errors: string[] = [];
  page.on("console", (msg) => {
    if (msg.type() === "error") errors.push(msg.text());
  });
  page.on("pageerror", (err) => errors.push(String(err)));
  return errors;
}

test("home renders the seeded library without console errors", async ({ page }) => {
  const errors = consoleErrors(page);
  await page.goto("/");
  await expect(page).toHaveTitle(/CircleFlix/);
  await expect(page.getByText("Fixture Show").first()).toBeVisible();
  await expect(page.getByText("Fixture Movie").first()).toBeVisible();
  await expect(page.getByRole("heading", { name: "Library" })).toBeVisible();
  expect(errors).toEqual([]);
});

test("sidebar navigation reaches Downloads", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("link", { name: "Downloads" }).first().click();
  await expect(page).toHaveURL(/\/downloads$/);
  await expect(page.getByRole("heading", { name: "Downloads" }).first()).toBeVisible();
  await expect(page.getByText("Library storage")).toBeVisible();
});

test("back restores home scroll position and focus", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByText("Fixture Show").first()).toBeVisible();
  const link = page.getByRole("link", { name: /Fixture Show/ }).first();
  await link.scrollIntoViewIfNeeded();
  await link.focus();
  await page.waitForTimeout(300);
  const before = await page.evaluate(() => window.scrollY);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/title\/1-/);
  await page.goBack();
  await expect(page).toHaveURL(/\/$/);
  // Restoration applies after the restored view commits (loader
  // data + render) and focus may retry briefly against late
  // mounts: poll for it rather than sleeping a fixed interval.
  await expect
    .poll(() =>
      page.evaluate(
        () => document.activeElement?.getAttribute("href") ?? "",
      ),
    )
    .toContain("/title/");
  const after = await page.evaluate(() => window.scrollY);
  expect(Math.abs(after - before)).toBeLessThan(80);
});

test("title page renders episode rows", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("link", { name: /Fixture Show/ }).first().click();
  await expect(page).toHaveURL(/\/title\/1-/);
  await expect(page.getByText("Fixture Episode Two").first()).toBeVisible();
  await expect(page.getByRole("button", { name: /[Dd]ownload/ }).first()).toBeVisible();
});

test("keyboard: Tab lands on a control and Enter navigates", async ({ page }) => {
  await page.goto("/");
  await page.waitForTimeout(500);
  // Match the sidebar link itself, not any focused element whose
  // text happens to contain the word (body textContent includes the
  // whole page, navigation labels and all).
  let onDownloads = false;
  for (let i = 0; i < 25 && !onDownloads; i++) {
    await page.keyboard.press("Tab");
    onDownloads = await page.evaluate(() => {
      const el = document.activeElement;
      return (
        el?.getAttribute("aria-label") === "Downloads" ||
        el?.getAttribute("href") === "/downloads"
      );
    });
  }
  expect(onDownloads).toBe(true);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/downloads$/);
});

test("mobile viewport: no horizontal overflow at 390px", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  await expect(page.getByText("Fixture Show").first()).toBeVisible();
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth <= window.innerWidth + 1,
  );
  expect(overflow).toBe(true);
});

test("unknown client route renders the not-found page", async ({ page }) => {
  await page.goto("/no-such-page");
  await expect(page.getByText(/Page not found/i)).toBeVisible();
});

test("API error surfaces are plain and safe", async ({ request }) => {
  const missing = await request.get("/api/titles/999999");
  expect(missing.status()).toBe(404);
  expect(await missing.json()).toMatchObject({ detail: "Title not found" });

  // Episode 2 in the fixture is available with a filename; with
  // aria2 pointed at a nonexistent path the create must 503 plainly.
  const noAria2 = await request.post("/api/downloads", {
    data: { episode_ids: [2] },
    headers: { "Content-Type": "application/json" },
  });
  expect(noAria2.status()).toBe(503);
  const body = (await noAria2.json()) as { detail?: string };
  expect(body.detail ?? "").toMatch(/aria2/i);
});
