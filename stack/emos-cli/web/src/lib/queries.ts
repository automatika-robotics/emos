// TanStack Query glue. Centralised hook keys here makes invalidation
// (e.g. after a recipe pull finishes) one-liner-clean from any component.

import { createQuery, createMutation, useQueryClient, type CreateQueryResult } from '@tanstack/svelte-query';
import { api, ApiException, type MapSession, type RecordedRunDetail } from './api';
import { isPluginJob, startedPluginJobs } from './pluginJobs';

export const keys = {
  health: ['health'] as const,
  info: ['info'] as const,
  capabilities: ['capabilities'] as const,
  connectivity: ['connectivity'] as const,
  authMe: ['authMe'] as const,
  robot: ['robot'] as const,
  license: ['license'] as const,
  recipesLocal: ['recipes', 'local'] as const,
  recipesRemote: ['recipes', 'remote'] as const,
  recipeDetail: (name: string) => ['recipes', 'detail', name] as const,
  pluginsRemote: ['plugins', 'remote'] as const,
  pluginsInstalled: ['plugins', 'installed'] as const,
  maps: ['maps'] as const,
  map: (name: string) => ['maps', name] as const,
  mapSessions: ['mapping', 'sessions'] as const,
  mapSession: (id: string) => ['mapping', 'sessions', id] as const,
  recordings: ['recordings'] as const,
  recordedRun: (run: string) => ['recordings', run] as const,
  recordedEpisode: (run: string, episode: number) => ['recordings', run, episode] as const,
  runs: ['runs'] as const,
  run: (id: string) => ['runs', id] as const,
  jobs: ['jobs'] as const,
  job: (id: string) => ['jobs', id] as const,
};

// info refreshes every 5s — the dashboard cards are driven from this.
export const useInfo = () =>
  createQuery({ queryKey: keys.info, queryFn: api.info, refetchInterval: 5000, staleTime: 2000 });

export const useCapabilities = () =>
  createQuery({ queryKey: keys.capabilities, queryFn: api.capabilities, staleTime: 30_000 });

export const useConnectivity = () =>
  createQuery({
    queryKey: keys.connectivity,
    queryFn: () => api.connectivity(false),
    refetchInterval: 10_000,
    staleTime: 5000,
  });

export const useRobot = () =>
  createQuery({
    queryKey: keys.robot,
    // 404 is not an error in our model — the dashboard renders a generic device
    // card if /robot returns nothing. Treat 404 as null.
    queryFn: async () => {
      try {
        return await api.robot();
      } catch (err) {
        if (err instanceof ApiException && err.status === 404) return null;
        throw err;
      }
    },
    staleTime: 60_000,
  });

// Refetched now and then, so a license activated from the CLI shows up.
export const useLicense = () =>
  createQuery({ queryKey: keys.license, queryFn: api.license, refetchInterval: 60_000, staleTime: 30_000 });

export const useRecipesLocal = () =>
  createQuery({ queryKey: keys.recipesLocal, queryFn: api.recipesLocal, staleTime: 5000 });

export const useRecipesRemote = () =>
  createQuery({
    queryKey: keys.recipesRemote,
    queryFn: api.recipesRemote,
    retry: (count, err) => {
      // Don't retry the offline state — it's a definitive answer.
      if (err instanceof ApiException && err.code === 'offline') return false;
      return count < 1;
    },
    staleTime: 30_000,
  });

export const useRecipeDetail = (name: string) =>
  createQuery({
    queryKey: keys.recipeDetail(name),
    queryFn: () => api.recipeDetail(name),
    enabled: !!name,
  });

export const usePluginsRemote = () =>
  createQuery({
    queryKey: keys.pluginsRemote,
    queryFn: api.pluginsRemote,
    retry: (count, err) => {
      if (err instanceof ApiException && err.code === 'offline') return false;
      return count < 1;
    },
    staleTime: 30_000,
  });

export const usePluginsInstalled = () =>
  createQuery({
    queryKey: keys.pluginsInstalled,
    queryFn: api.pluginsInstalled,
    staleTime: 10_000,
  });

// A robot without a map store answers 404 with the reason, which is final.
const retryUnlessRefused = (count: number, err: Error) =>
  !(err instanceof ApiException && err.status < 500) && count < 1;

// Refetched now and then, so a map built from a terminal shows up.
export const useMaps = () =>
  createQuery({
    queryKey: keys.maps,
    queryFn: api.maps,
    retry: retryUnlessRefused,
    refetchInterval: 15_000,
    staleTime: 5000,
  });

export const useMap = (name: string) =>
  createQuery({
    queryKey: keys.map(name),
    queryFn: () => api.mapGet(name),
    retry: retryUnlessRefused,
    enabled: !!name,
  });

// Polled, so a session started from another browser shows up.
export const useMapSessions = () =>
  createQuery({ queryKey: keys.mapSessions, queryFn: api.mapSessions, refetchInterval: 5000 });

// A session that has ended no longer changes, so an answer that was under way
// when it ended never undoes its end.
export const settled = (old: MapSession | undefined, fresh: MapSession): MapSession =>
  old?.ended_at ? old : fresh;

// The session page keeps this current from the session's event stream.
export function useMapSession(id: string) {
  const qc = useQueryClient();
  return createQuery({
    queryKey: keys.mapSession(id),
    queryFn: async () =>
      settled(qc.getQueryData<MapSession>(keys.mapSession(id)), await api.mapSessionGet(id)),
    retry: retryUnlessRefused,
    enabled: !!id,
  });
}

// Refetched now and then, so what a recipe records shows up.
export const useRecordings = () =>
  createQuery({
    queryKey: keys.recordings,
    queryFn: api.recordings,
    refetchInterval: 10_000,
    staleTime: 5000,
  });

export const useRecordedRun = (run: string) =>
  createQuery({
    queryKey: keys.recordedRun(run),
    queryFn: () => api.recordedRun(run),
    retry: retryUnlessRefused,
    refetchInterval: 10_000,
    enabled: !!run,
  });

export const useRecordedEpisode = (run: string, episode: number) =>
  createQuery({
    queryKey: keys.recordedEpisode(run, episode),
    queryFn: () => api.recordedEpisode(run, episode),
    retry: retryUnlessRefused,
    // Poll until the episode has its end.
    refetchInterval: (q) => (q.state.data && !q.state.data.end ? 5000 : false),
    enabled: !!run,
  });

export const useRuns = () =>
  createQuery({ queryKey: keys.runs, queryFn: api.runs, refetchInterval: 3000 });

export const useRun = (id: string) =>
  createQuery({
    queryKey: keys.run(id),
    queryFn: () => api.runGet(id),
    enabled: !!id,
    // Poll until the run has its finish time. A stopped run is 'canceled' at
    // once, but gets that time only when its recipe has exited.
    refetchInterval: (q) => (q.state.data && !q.state.data.finished_at ? 1500 : false),
  });

export const useJobs = () =>
  // 2s cadence — faster than runs because pull jobs are short-lived (often
  // <10s) and we want the card to reflect failure/success without lag.
  createQuery({ queryKey: keys.jobs, queryFn: api.jobs, refetchInterval: 2000 });

// The jobs list for PluginJobWatcher, polled only while a plugin job runs.
// Starting one from this dashboard refetches the list, which starts the
// polling.
export const usePluginJobsWatch = () =>
  createQuery({
    queryKey: keys.jobs,
    queryFn: api.jobs,
    refetchInterval: (q) =>
      (q.state.data ?? []).some((j) => isPluginJob(j) && j.status === 'running') ? 2000 : false,
  });

// Mutations -----------------------------------------------------------------

export function useStartRun() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: (vars: { recipe: string; rmw?: string }) =>
      api.runStart(vars.recipe, { rmw: vars.rmw }),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.runs }),
  });
}

export function useCancelRun() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: (id: string) => api.runCancel(id),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.runs }),
  });
}

export function usePullRecipe() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: (name: string) => api.recipePull(name),
    onSuccess: () => {
      // The mutation only confirms the job was REGISTERED (HTTP 202).
      // The download finishes later, async, on the backend. The actual
      // "now appears in Installed" trigger lives in Recipes.svelte,
      // which watches the polled jobs list and invalidates recipesLocal
      // when it sees a recipe_pull transition to "finished".
      qc.invalidateQueries({ queryKey: keys.jobs });
    },
  });
}

export function useDeleteRecipe() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: (name: string) => api.recipeDelete(name),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.recipesLocal }),
  });
}

export function useInstallPlugin() {
  const qc = useQueryClient();
  return createMutation({
    // 202: the install job was registered. PluginJobWatcher follows it and
    // refreshes the installed set when it ends.
    mutationFn: (slug: string) => api.pluginInstall(slug),
    onSuccess: ({ job_id }) => {
      startedPluginJobs.add(job_id);
      qc.invalidateQueries({ queryKey: keys.jobs });
    },
  });
}

export function useRemovePlugin() {
  const qc = useQueryClient();
  return createMutation({
    // 202: removal runs as a job (the overlay is rebuilt). PluginJobWatcher
    // follows it and refreshes the installed set when it ends.
    mutationFn: (slug: string) => api.pluginRemove(slug),
    onSuccess: ({ job_id }) => {
      startedPluginJobs.add(job_id);
      qc.invalidateQueries({ queryKey: keys.jobs });
    },
  });
}

// Every map change refreshes the list and the details under it.
export function useUseMap() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: (name: string) => api.mapUse(name),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.maps }),
  });
}

export function useDeleteMap() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: (name: string) => api.mapDelete(name),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.maps }),
  });
}

export function useImportMap() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: (archive: File) => api.mapImport(archive),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.maps }),
  });
}

// Deletes a run, or one of its episodes, and answers whether the whole run is
// gone.
export function useDeleteRecording() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: async ({ run, episode }: { run: string; episode?: number }) => {
      const last = qc.getQueryData<RecordedRunDetail>(keys.recordedRun(run))?.episode_count === 1;
      await api.recordingDelete(run, episode);
      return episode === undefined || last;
    },
    onSuccess: (whole, { run, episode }) => {
      qc.removeQueries({
        queryKey: whole ? keys.recordedRun(run) : keys.recordedEpisode(run, episode!),
      });
      return qc.invalidateQueries({ queryKey: keys.recordings, refetchType: 'all' });
    },
  });
}

export function useRepairRecordings() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: api.recordingsRepair,
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.recordings }),
  });
}

export function useStartMapSession() {
  const qc = useQueryClient();
  return createMutation({
    mutationFn: (vars: { name: string; environment: string }) => api.mapSessionStart(vars),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.mapSessions }),
  });
}

// Save and discard answer 202 with the session as it is: the session's event
// stream says when it has ended.
export function useSaveMapSession() {
  return createMutation({ mutationFn: (id: string) => api.mapSessionSave(id) });
}

export function useDiscardMapSession() {
  return createMutation({ mutationFn: (id: string) => api.mapSessionDiscard(id) });
}

export type Query<T> = CreateQueryResult<T, Error>;
