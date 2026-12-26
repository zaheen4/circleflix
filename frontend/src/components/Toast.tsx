import {
  AlertCircle,
  AlertTriangle,
  Info,
  X,
} from "lucide-react";
import {
  AnimatePresence,
  motion,
  useAnimationControls,
} from "motion/react";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";

import { Button } from "./Button";
import { DrawCheck } from "./DrawCheck";
import { SPRING } from "../lib/motion";

export type ToastType = "success" | "error" | "info" | "warning";

export interface ToastAction {
  label: string;
  onClick: () => void;
}

interface ToastItem {
  id: number;
  message: string;
  type: ToastType;
  action?: ToastAction;
}

interface ToastContextValue {
  push: (message: string, type?: ToastType, action?: ToastAction) => void;
  success: (message: string, action?: ToastAction) => void;
  error: (message: string) => void;
  info: (message: string, action?: ToastAction) => void;
  warning: (message: string, action?: ToastAction) => void;
}

const ToastContext = createContext<ToastContextValue | null>(null);

const AUTO_DISMISS_MS: Record<Exclude<ToastType, "error">, number> = {
  success: 4500,
  info: 4500,
  warning: 6000,
};

const TYPE_ICON = {
  success: <DrawCheck className="mt-0.5 size-4 shrink-0 text-success" />,
  error: <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-danger" />,
  info: <Info aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted" />,
  warning: <AlertTriangle aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-accent-text" />,
} as const;

const TYPE_HAIRLINE = {
  success: "bg-success",
  error: "bg-danger",
  info: "bg-muted",
  warning: "bg-accent",
} as const;

function ToastCard({
  toast,
  onDismiss,
  dimmed = false,
}: {
  toast: ToastItem;
  onDismiss: (id: number) => void;
  /** Stacked behind the newest toast: slightly shrunk/dimmed until
   * the stack is hovered or focused, when it fans out to full size. */
  dimmed?: boolean;
}) {
  const sticky = toast.type === "error";
  const controls = useAnimationControls();
  const toastType = toast.type;
  const remainingRef = useRef(
    toastType === "error" ? 0 : AUTO_DISMISS_MS[toastType],
  );
  const startedAtRef = useRef(0);
  const timerRef = useRef<number | null>(null);
  const runningRef = useRef(false);

  const clearTimer = () => {
    if (timerRef.current != null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  };

  const startTimer = useCallback(() => {
    if (sticky || runningRef.current) return;
    runningRef.current = true;
    startedAtRef.current = performance.now();
    void controls.start(
      { scaleX: 0 },
      { duration: remainingRef.current / 1000, ease: "linear" },
    );
    timerRef.current = window.setTimeout(() => onDismiss(toast.id), remainingRef.current);
  }, [controls, onDismiss, sticky, toast.id]);

  const pauseTimer = useCallback(() => {
    if (sticky || !runningRef.current) return;
    runningRef.current = false;
    clearTimer();
    void controls.stop();
    remainingRef.current = Math.max(
      0,
      remainingRef.current - (performance.now() - startedAtRef.current),
    );
    if (remainingRef.current <= 0) onDismiss(toast.id);
  }, [controls, onDismiss, sticky, toast.id]);

  useEffect(() => {
    startTimer();
    return () => {
      runningRef.current = false;
      clearTimer();
    };
  }, [startTimer]);

  return (
    <motion.div
      layout
      drag="x"
      dragConstraints={{ left: 0, right: 0 }}
      dragElastic={0.6}
      onDragStart={pauseTimer}
      onDragEnd={(_event, info) => {
        if (info.offset.x > 80 || info.velocity.x > 400) {
          onDismiss(toast.id);
        } else {
          startTimer();
        }
      }}
      onHoverStart={pauseTimer}
      onHoverEnd={startTimer}
      onFocus={pauseTimer}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
          startTimer();
        }
      }}
      initial={{ opacity: 0, x: 24, scale: 0.97 }}
      animate={{
        opacity: dimmed ? 0.8 : 1,
        x: 0,
        scale: dimmed ? 0.97 : 1,
      }}
      exit={{ opacity: 0, x: 24, scale: 0.97, transition: { duration: 0.14, ease: [0.55, 0, 1, 0.45] } }}
      transition={{ ...SPRING.toast, layout: SPRING.layout }}
      className="pointer-events-auto relative flex items-start gap-2 overflow-hidden rounded-md border border-border bg-surface px-3 py-2.5 text-sm shadow-toast"
    >
      {TYPE_ICON[toast.type]}
      <span className="min-w-0 flex-1 text-text">{toast.message}</span>
      {toast.action ? (
        <Button
          variant="ghost"
          size="sm"
          className="min-h-11 px-2"
          onClick={() => {
            toast.action?.onClick();
            onDismiss(toast.id);
          }}
        >
          {toast.action.label}
        </Button>
      ) : null}
      <Button
        variant="ghost"
        size="sm"
        onClick={() => onDismiss(toast.id)}
        aria-label="Dismiss notification"
        className="-mr-2 min-h-11 min-w-11 px-0"
        icon={<X aria-hidden="true" className="size-4" />}
      />
      {sticky ? null : (
        <motion.div
          aria-hidden="true"
          className={`absolute bottom-0 left-0 h-[3px] w-full origin-left ${TYPE_HAIRLINE[toast.type]}`}
          initial={{ scaleX: 1 }}
          animate={controls}
        />
      )}
    </motion.div>
  );
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const [stackExpanded, setStackExpanded] = useState(false);
  const nextId = useRef(1);

  const dismiss = useCallback((id: number) => {
    setToasts((current) => current.filter((toast) => toast.id !== id));
  }, []);

  const push = useCallback(
    (message: string, type: ToastType = "success", action?: ToastAction) => {
      const id = nextId.current;
      nextId.current += 1;
      setToasts((current) => {
        // Errors are sticky and must never be evicted by newer toasts;
        // cap only the auto-dismissing ones.
        const keepErrors = current.filter((t) => t.type === "error");
        const keepOthers = current.filter((t) => t.type !== "error").slice(-3);
        return [...keepErrors, ...keepOthers, { id, message, type, action }].sort(
          (a, b) => a.id - b.id,
        );
      });
    },
    [],
  );

  // Memoized: a fresh object per render would retrigger every
  // consumer effect keyed on the toast API (notably the downloads
  // SSE subscription) on each toast push/dismiss.
  const value = useMemo<ToastContextValue>(
    () => ({
      push,
      success: (message, action) => push(message, "success", action),
      error: (message) => push(message, "error"),
      info: (message, action) => push(message, "info", action),
      warning: (message, action) => push(message, "warning", action),
    }),
    [push],
  );

  return (
    <ToastContext.Provider value={value}>
      {children}
      {/* One named region owns the stack (Chrome guidance); the list is
          polite, and errors get a second assertive announcer so they are
          never nested inside the polite region. Desktop sits top-right
          (industry standard, clear of row actions); mobile stays above
          the bottom nav. */}
      <div
        role="region"
        aria-label="Notifications"
        onMouseEnter={() => setStackExpanded(true)}
        onMouseLeave={() => setStackExpanded(false)}
        onFocusCapture={() => setStackExpanded(true)}
        onBlurCapture={(event) => {
          if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
            setStackExpanded(false);
          }
        }}
        className="pointer-events-none fixed right-4 bottom-20 z-[var(--z-toast)] flex w-80 max-w-[calc(100vw-2rem)] flex-col gap-2 md:top-4 md:bottom-auto md:flex-col-reverse"
      >
        <div role="status" aria-live="polite" className="flex flex-col gap-2">
          <AnimatePresence mode="popLayout">
            {toasts
              .filter((toast) => toast.type !== "error")
              .map((toast, i, arr) => (
                <ToastCard
                  key={toast.id}
                  toast={toast}
                  onDismiss={dismiss}
                  dimmed={!stackExpanded && i < arr.length - 1}
                />
              ))}
          </AnimatePresence>
        </div>
        <div role="alert" aria-live="assertive" className="flex flex-col gap-2">
          <AnimatePresence mode="popLayout">
            {toasts
              .filter((toast) => toast.type === "error")
              .map((toast, i, arr) => (
                <ToastCard
                  key={toast.id}
                  toast={toast}
                  onDismiss={dismiss}
                  dimmed={!stackExpanded && i < arr.length - 1}
                />
              ))}
          </AnimatePresence>
        </div>
      </div>
    </ToastContext.Provider>
  );
}

export function useToast(): ToastContextValue {
  const context = useContext(ToastContext);
  if (!context) {
    throw new Error("Use ToastProvider");
  }
  return context;
}
