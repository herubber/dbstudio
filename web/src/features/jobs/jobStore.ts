import { create } from 'zustand';
import { apiClient } from '@/shared/api/client';
import type { JobRecord } from '@/shared/api/types';

interface JobCenterState {
  jobs: JobRecord[];
  loaded: boolean;
  refreshJobs: () => Promise<void>;
  upsertJob: (rec: JobRecord) => void;
  removeJobLocal: (jobId: string) => void;
}

/** 统一后台任务中心状态池（由 WebSocket job.update 实时推送，零定时轮询） */
export const useJobStore = create<JobCenterState>((set) => ({
  jobs: [],
  loaded: false,

  refreshJobs: async () => {
    const { data } = await apiClient.GET('/api/v1/jobs');
    if (data?.jobs) {
      set({ jobs: data.jobs, loaded: true });
    }
  },

  upsertJob: (rec) =>
    set((s) => {
      const idx = s.jobs.findIndex((j) => j.id === rec.id);
      if (idx >= 0) {
        const next = [...s.jobs];
        next[idx] = rec;
        return { jobs: next };
      }
      return { jobs: [rec, ...s.jobs].slice(0, 200) };
    }),

  removeJobLocal: (jobId) =>
    set((s) => ({
      jobs: s.jobs.filter((j) => j.id !== jobId),
    })),
}));
