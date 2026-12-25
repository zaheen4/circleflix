import { Component, lazy, Suspense, type ReactNode } from "react";
import { createBrowserRouter } from "react-router-dom";

import { App } from "./App";
import {
  categoriesQueryKey,
  downloadsQueryKey,
  fetchCategories,
  fetchDownloads,
  fetchHome,
  fetchTitle,
  fetchTitles,
  homeQueryKey,
  titleQueryKey,
  titlesQueryKey,
  type TitlesParams,
} from "./api/hooks";
import { queryClient } from "./api/queryClient";
import { AddPage } from "./pages/AddPage";
import { NotFoundPage } from "./pages/NotFoundPage";
import { WelcomePage } from "./pages/WelcomePage";
import { TitlePage } from "./pages/TitlePage";

// Secondary pages load as separate chunks (route loaders still
// prefetch their data in parallel). Home/Add/Title stay eager:
// they are the entry and primary navigation destinations.
const DownloadsPage = lazy(() =>
  import("./pages/DownloadsPage").then((m) => ({ default: m.DownloadsPage })),
);
const BrowsePage = lazy(() =>
  import("./pages/BrowsePage").then((m) => ({ default: m.BrowsePage })),
);
const ImportPage = lazy(() =>
  import("./pages/ImportPage").then((m) => ({ default: m.ImportPage })),
);
const SettingsPage = lazy(() =>
  import("./pages/SettingsPage").then((m) => ({ default: m.SettingsPage })),
);
const PlayerPage = lazy(() =>
  import("./pages/PlayerPage").then((m) => ({ default: m.PlayerPage })),
);

/** A failed chunk load (offline, stale tab after an upgrade)
 * must surface as a recoverable page error, not the router's
 * generic error screen. */
class LazyRouteBoundary extends Component<
  { children: ReactNode },
  { failed: boolean }
> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  render() {
    if (this.state.failed) {
      return (
        <div
          role="alert"
          className="mx-auto flex min-h-[50vh] max-w-md flex-col items-center justify-center gap-3 px-4 text-center"
        >
          <p className="text-sm text-text">
            This page couldn’t be loaded. It may be stale after an
            update.
          </p>
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="min-h-11 rounded-md border border-border bg-surface px-4 text-sm font-medium text-text"
          >
            Reload
          </button>
        </div>
      );
    }
    return this.props.children;
  }
}

function lazyElement(node: ReactNode) {
  return (
    <LazyRouteBoundary>
      <Suspense
        fallback={
          <div
            role="status"
            aria-busy="true"
            className="flex min-h-[50vh] items-start justify-center pt-16 text-sm text-muted"
          >
            Loading…
          </div>
        }
      >
        {node}
      </Suspense>
    </LazyRouteBoundary>
  );
}

/**
 * Route loaders prefetch the page's primary query into the shared
 * cache before render so the document already has its full height
 * when ScrollRestoration applies a saved POP position (restoring
 * against a short/loading document clamps silently to the top).
 * `staleTime: Infinity` makes revisits instant from cache while
 * the mounted page's own mount-refetch still refreshes in the
 * background. Loader failures are swallowed: the component query
 * owns the error state exactly as before loaders existed.
 */
async function prefetch(
  run: () => Promise<unknown>,
): Promise<null> {
  try {
    await run();
  } catch {
    // Component query surfaces the error; loader stays out of it.
  }
  return null;
}

export const router = createBrowserRouter([
  {
    element: <App />,
    children: [
      {
        // HomePage renders persistently in App (Activity
        // keep-alive), not via Outlet; this route exists for its
        // loader prefetch and URL matching.
        index: true,
        loader: ({ request }) => {
          // Mirror HomePage's param parsing so the grid query keys
          // match what the component subscribes to.
          const url = new URL(request.url);
          const kindRaw = url.searchParams.get("kind");
          const filterRaw = url.searchParams.get("filter");
          const sortRaw = url.searchParams.get("sort");
          const gridParams: TitlesParams = {
            kind:
              kindRaw === "tv" || kindRaw === "movie" ? kindRaw : undefined,
            q: url.searchParams.get("q")?.trim() || undefined,
            filter:
              filterRaw === "unwatched" || filterRaw === "downloaded"
                ? filterRaw
                : "all",
            sort:
              sortRaw === "az" ||
              sortRaw === "year_desc" ||
              sortRaw === "year_asc" ||
              sortRaw === "rating_desc"
                ? sortRaw
                : "recent",
          };
          return prefetch(() =>
            Promise.all([
              queryClient.ensureQueryData({
                queryKey: homeQueryKey,
                queryFn: fetchHome,
                staleTime: Infinity,
              }),
              queryClient.ensureQueryData({
                queryKey: titlesQueryKey(gridParams),
                queryFn: () => fetchTitles(gridParams),
                staleTime: Infinity,
              }),
              queryClient.ensureQueryData({
                queryKey: titlesQueryKey(undefined),
                queryFn: () => fetchTitles(undefined),
                staleTime: Infinity,
              }),
            ]),
          );
        },
      },
      {
        path: "title/:id",
        element: <TitlePage />,
        loader: ({ params }) => {
          // Title URLs are slugged (/title/<id>-<slug>), so parse
          // the leading integer the way TitlePage does.
          const id = Number.parseInt(params.id ?? "", 10);
          if (!Number.isFinite(id) || id <= 0) return null;
          return prefetch(() =>
            queryClient.ensureQueryData({
              queryKey: titleQueryKey(id),
              queryFn: () => fetchTitle(id),
              staleTime: Infinity,
            }),
          );
        },
      },
      { path: "play/:episodeId", element: lazyElement(<PlayerPage />) },
      {
        path: "downloads",
        element: lazyElement(<DownloadsPage />),
        loader: () =>
          prefetch(() =>
            queryClient.ensureQueryData({
              queryKey: downloadsQueryKey,
              queryFn: fetchDownloads,
              staleTime: Infinity,
            }),
          ),
      },
      {
        path: "browse",
        element: lazyElement(<BrowsePage />),
        loader: () =>
          prefetch(() =>
            queryClient.ensureQueryData({
              queryKey: categoriesQueryKey,
              queryFn: fetchCategories,
              staleTime: Infinity,
            }),
          ),
      },
      { path: "import", element: lazyElement(<ImportPage />) },
      { path: "add", element: <AddPage /> },
      { path: "settings", element: lazyElement(<SettingsPage />) },
      { path: "welcome", element: <WelcomePage /> },
      { path: "*", element: <NotFoundPage /> },
    ],
  },
]);
