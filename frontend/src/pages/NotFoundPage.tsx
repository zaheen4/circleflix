import { Button } from "../components/Button";
import { EmptyState } from "../components/EmptyState";

/**
 * Catch-all route (path "*"): unknown URLs render inside the normal
 * app chrome (App layout) instead of React Router's developer-facing
 * error page. Path-shaped errors that still match a route (e.g.
 * /title/abc) keep their in-page handling on the Title route.
 */
export function NotFoundPage() {
  return (
    <section className="space-y-4">
      <EmptyState
        title="Page not found"
        message="That page doesn't exist in CircleFlix. The link may be mistyped or outdated."
        action={
          <Button variant="primary" to="/">
            Back to your library
          </Button>
        }
      />
    </section>
  );
}
