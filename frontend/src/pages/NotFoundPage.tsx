import { Compass } from "lucide-react";
import { useLocation } from "react-router-dom";

import { Button } from "../components/Button";
import { EmptyState } from "../components/EmptyState";
import { commandKLabel } from "../lib/format";

/**
 * Catch-all route (path "*"): unknown URLs render inside the normal
 * app chrome (App layout) instead of React Router's developer-facing
 * error page. Path-shaped errors that still match a route (e.g.
 * /title/abc) keep their in-page handling on the Title route.
 */
export function NotFoundPage() {
  const location = useLocation();
  const attempted = `${location.pathname}${location.search}`;
  return (
    <section className="space-y-4">
      <EmptyState
        icon={Compass}
        title="Page not found"
        message="The link may be mistyped or outdated."
        action={
          <div className="flex flex-col items-center gap-3">
            <p
              className="max-w-md font-mono text-sm break-all text-muted"
              title={attempted}
            >
              {attempted}
            </p>
            <div className="flex flex-wrap justify-center gap-2">
            <Button variant="primary" to="/">
              Back to Home
            </Button>
            <Button
              variant="secondary"
              onClick={() =>
                window.dispatchEvent(new Event("circleflix:palette"))
              }
            >
              Search titles ({commandKLabel()})
            </Button>
            </div>
          </div>
        }
      />
    </section>
  );
}
