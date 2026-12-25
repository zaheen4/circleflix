import { QueryClient } from "@tanstack/react-query";

/**
 * The one QueryClient for the app, shared by component hooks and
 * route loaders (router.tsx) so loader-prefetched data lands in
 * the same cache the mounted page reads synchronously.
 *
 * Defaults pinned explicitly: freshness relies on refetch
 * behavior set per query (stable lists use a short staleTime
 * with window-focus refetch always) plus mutation
 * invalidation and the downloads SSE — do not let a future
 * library default change silently remove the cross-tab
 * safety net.
 */
export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      refetchOnWindowFocus: true,
    },
  },
});
