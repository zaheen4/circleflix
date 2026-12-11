import {
  createContext,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from "react";

import { subscribeDownloads, type DownloadJobOut } from "./client";
import { useDownloads } from "./hooks";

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
 */
export function LiveJobsProvider({ children }: { children: ReactNode }) {
  const seedQuery = useDownloads();
  const [liveJobs, setLiveJobs] = useState<DownloadJobOut[] | null>(null);

  useEffect(() => {
    const unsubscribe = subscribeDownloads((jobs) => {
      setLiveJobs(jobs);
    });
    return unsubscribe;
  }, []);

  const jobs = liveJobs ?? seedQuery.data ?? [];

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
