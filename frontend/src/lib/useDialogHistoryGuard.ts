import { useEffect, useRef } from "react";
import { useLocation, useNavigate } from "react-router-dom";

/**
 * Makes a locally-controlled <dialog> participate in browser history:
 *
 * - Opening pushes a same-URL guard entry (preventScrollReset, so the
 *   page behind the modal never jumps). The guard entry is invisible:
 *   pathname/search are identical, only the history key differs.
 * - Browser Back while open pops the guard entry: the popstate listener
 *   closes the dialog instead of leaving the page. Query/filter/scroll
 *   state of the underlying page entry is untouched (same route, never
 *   unmounted), and Forward simply returns to the guard entry with the
 *   dialog closed.
 * - Normal close (Cancel/Esc/backdrop/save) pops the guard entry via
 *   navigate(-1) so the stack stays balanced; `disabled` (e.g. a delete
 *   in flight) swallows the Back-close but still consumes the guard.
 *
 * The caller keeps owning `open` and the DOM dialog sync (showModal /
 * close effects); this hook only manages the history entry.
 */
export function useDialogHistoryGuard(
  open: boolean,
  onClose: () => void,
  options?: { disabled?: boolean },
): void {
  const navigate = useNavigate();
  const location = useLocation();

  const locationRef = useRef(location);
  locationRef.current = location;
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const disabledRef = useRef(options?.disabled ?? false);
  disabledRef.current = options?.disabled ?? false;
  const openRef = useRef(open);
  const guardActiveRef = useRef(false);
  const prevOpenRef = useRef(false);

  useEffect(() => {
    const handlePopState = () => {
      if (!guardActiveRef.current) return;
      guardActiveRef.current = false;
      if (disabledRef.current) return;
      if (openRef.current) onCloseRef.current();
    };
    window.addEventListener("popstate", handlePopState);
    return () => window.removeEventListener("popstate", handlePopState);
  }, []);

  useEffect(() => {
    openRef.current = open;
    const wasOpen = prevOpenRef.current;
    prevOpenRef.current = open;
    if (open && !wasOpen) {
      guardActiveRef.current = true;
      const current = locationRef.current;
      navigate(`${current.pathname}${current.search}${current.hash}`, {
        preventScrollReset: true,
      });
    } else if (!open && wasOpen && guardActiveRef.current) {
      guardActiveRef.current = false;
      navigate(-1);
    }
  }, [open, navigate]);
}
