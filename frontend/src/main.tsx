import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MotionConfig } from "motion/react";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { RouterProvider } from "react-router-dom";

import { hydrateUserPrefs } from "./api/prefsSync";
import { router } from "./router";
import "@fontsource-variable/ibm-plex-sans";
import "@fontsource-variable/newsreader";
import "@fontsource-variable/newsreader/standard-italic.css";
import "@fontsource/ibm-plex-mono/400.css";
import "@fontsource/ibm-plex-mono/500.css";
import "./theme.css";

// Defaults pinned explicitly: freshness relies on mount/focus refetch
// (staleTime 0) plus mutation invalidation and the downloads SSE —
// do not let a future library default change silently remove the
// cross-tab safety net.
const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      refetchOnWindowFocus: true,
    },
  },
});

const rootElement = document.getElementById("root");
if (!rootElement) {
  throw new Error("Root element #root not found");
}

// Render immediately from the localStorage cache (read
// synchronously by the player/panel readers); server-synced prefs
// hydrate in the background and land in localStorage for the next
// load. Blocking first paint on the network would blank the app
// for seconds whenever /api/user-prefs is slow.
createRoot(rootElement).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <MotionConfig reducedMotion="user">
        <RouterProvider router={router} />
      </MotionConfig>
    </QueryClientProvider>
  </StrictMode>,
);
void hydrateUserPrefs();
