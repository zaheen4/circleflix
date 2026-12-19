import {
  createContext,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";

import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";

import { subscribeDownloads, type DownloadJobOut } from "./client";
import { useToast } from "../components/Toast";
import { homeQueryKey, libraryStatsQueryKey, useDownloads } from "./hooks";

export interface LiveJobsValue {
  jobs: DownloadJobOut[];
  /** Latest job per episode_id (by created_at, then id). */
  byEpisodeId: Map<number, DownloadJobOut>;
  /** All jobs grouped by title_id, in snapshot order. */
  jobsByTitle: Map<number, DownloadJobOut[]>;
  /** Queued + active job count (mobile nav badge). */
  activeCount: number;
  /** Seed query still pending and no SSE snapshot yet (DownloadsPage skeleton). */
  isPending: boolean;
  /** Seed query failed and no SSE snapshot yet (DownloadsPage error state). */
  loadError: Error | null;
}

const LiveJobsContext = createContext<LiveJobsValue | null>(null);

function isNewer(candidate: DownloadJobOut, current: DownloadJobOut): boolean {
  if (candidate.created_at !== current.created_at) {
    return candidate.created_at > current.created_at;
  }
  return candidate.id > current.id;
}

/**
 * Single shared SSE subscription for download jobs, mounted once in App
 * (inside QueryClientProvider). State is seeded from the useDownloads query
 * and replaced wholesale by each SSE snapshot (array replace). No polling:
 * the EventSource is closed on unmount.
 *
 * Newest source wins: the seed query is used whenever its data is newer
 * than the latest SSE snapshot. Mutation-triggered refetches (dataUpdatedAt
 * advances) therefore surface immediately even after the first snapshot —
 * a missed/raced broadcast must never freeze the UI on stale SSE state —
 * and the next snapshot (which stamps the ref at arrival) takes over again.
 * Purely derived during render; the ref only moves in subscribe callbacks.
 */
export function LiveJobsProvider({ children }: { children: ReactNode }) {
  const seedQuery = useDownloads();
  const queryClient = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const [liveJobs, setLiveJobs] = useState<DownloadJobOut[] | null>(null);
  // Date.now() at each SSE snapshot — same epoch clock as react-query's
  // dataUpdatedAt, so the two timestamps are directly comparable.
  const lastSnapshotAtRef = useRef(0);
  const prevJobsRef = useRef<DownloadJobOut[] | null>(null);

  useEffect(() => {
    const unsubscribe = subscribeDownloads((jobs) => {
      lastSnapshotAtRef.current = Date.now();
      // A job landing in a terminal state changes title/home/stats
      // surfaces that no mutation invalidates (worker-side
      // completion, adoption); refresh them off the SSE transition.
      const prev = prevJobsRef.current;
      prevJobsRef.current = jobs;
      setLiveJobs(jobs);
      if (prev) {
        const prevById = new Map(prev.map((job) => [job.id, job.status]));
        const transitioned = jobs.some((job) => {
          const before = prevById.get(job.id);
          return (
            (before === undefined &&
              (job.status === "complete" || job.status === "error")) ||
            (before !== undefined &&
              before !== job.status &&
              (job.status === "complete" || job.status === "error"))
          );
        });
        if (transitioned) {
          void queryClient.invalidateQueries({ queryKey: ["title"] });
          void queryClient.invalidateQueries({ queryKey: homeQueryKey });
          void queryClient.invalidateQueries({ queryKey: ["titles"] });
          void queryClient.invalidateQueries({ queryKey: libraryStatsQueryKey });
        }
        // Completion toast (design spec §2.4/§3): a job that was already
        // tracked in the previous snapshot and just reached "complete"
        // announces itself with a View action. Pre-existing completes in
        // the first snapshot never fire (before === undefined), and the
        // transition rides SSE only — no polling added.
        for (const job of jobs) {
          const before = prevById.get(job.id);
          if (before !== undefined && before !== "complete" && job.status === "complete") {
            const name = job.title_name ?? "Title";
            toast.success(`Downloaded ${name}`, {
              label: "View",
              onClick: () => navigate(`/title/${job.title_id}`),
            });
          }
        }
      }
    });
    return unsubscribe;
  }, [queryClient, toast, navigate]);

  const jobs: DownloadJobOut[] =
    seedQuery.data != null &&
    seedQuery.dataUpdatedAt > lastSnapshotAtRef.current
      ? seedQuery.data
      : (liveJobs ?? seedQuery.data ?? []);

  const value = useMemo<LiveJobsValue>(() => {
    const byEpisodeId = new Map<number, DownloadJobOut>();
    const jobsByTitle = new Map<number, DownloadJobOut[]>();
    for (const job of jobs) {
      const byTitle = jobsByTitle.get(job.title_id);
      if (byTitle) {
        byTitle.push(job);
      } else {
        jobsByTitle.set(job.title_id, [job]);
      }
      if (job.episode_id != null) {
        const existing = byEpisodeId.get(job.episode_id);
        if (!existing || isNewer(job, existing)) {
          byEpisodeId.set(job.episode_id, job);
        }
      }
    }
    return {
      jobs,
      byEpisodeId,
      jobsByTitle,
      activeCount: jobs.filter(
        (job) => job.status === "queued" || job.status === "active",
      ).length,
      isPending: liveJobs == null && seedQuery.isPending,
      loadError:
        liveJobs == null && seedQuery.isError ? seedQuery.error : null,
    };
  }, [jobs, liveJobs, seedQuery.isPending, seedQuery.isError, seedQuery.error]);

  return (
    <LiveJobsContext.Provider value={value}>{children}</LiveJobsContext.Provider>
  );
}

export function useLiveJobs(): LiveJobsValue {
  const context = useContext(LiveJobsContext);
  if (!context) {
    throw new Error("useLiveJobs must be used within LiveJobsProvider");
  }
  return context;
}
