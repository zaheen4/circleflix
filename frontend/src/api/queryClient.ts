import { QueryClient } from "@tanstack/react-query";

/**
 * The one QueryClient for the app, shared by component hooks and
 * route loaders (router.tsx) so loader-prefetched data lands in
 * the same cache the mounted page reads synchronously.
 *
 * Defaults pinned explicitly: freshness relies on mount/focus
 * refetch (staleTime 0) plus mutation invalidation and the
 * downloads SSE — do not let a future library default change
 * silently remove the cross-tab safety net.
 */
export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      refetchOnWindowFocus: true,
    },
  },
});
