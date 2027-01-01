// Typed fetch wrapper around the EMOS REST API.

import { getToken, clearToken } from './auth';

export const API_BASE = '/api/v1';

// ---- Wire types ----

export interface APIError {
  code: string;
  message: string;
  details?: Record<string, unknown>;
}

export class ApiException extends Error {
  status: number;
  code: string;
  details?: Record<string, unknown>;
  constructor(status: number, body: APIError | string) {
    const e = typeof body === 'string' ? { code: 'unknown', message: body } : body;
    super(e.message);
    this.status = status;
    this.code = e.code;
    this.details = (typeof body !== 'string' && body.details) || undefined;
  }
}

export interface Info {
  version: string;
  channel?: 'stable' | 'dev'; // dev = nightly builds, sticky until the stable installer is run again
  name: string;            // human-friendly device identity (e.g. "epic-otter")
  started_at: string;
  uptime: string;
  hostname: string;
  platform: string;
  installed: boolean;
  mode?: string;
  ros_distro?: string;
  image_tag?: string;
  workspace_path?: string;
  pixi_project_dir?: string;
  license_present?: boolean;
  recipes_dir: string;
  logs_dir: string;
  home_dir: string;
  // Populated by the daemon's background release-check loop. Absent until
  // the first successful refresh; absent on offline boots.
  latest_version?: string;
  update_available?: boolean;
}

// The license stored on the robot. The key is never sent.
export interface License {
  licensed: boolean;
  holder?: string;
  robot?: string;
  plugin_slug?: string;
  tier?: string;
  serial_number?: string;
  activated_at?: string;
  verified_at?: string;
  support_url?: string;   // licensed installs
  sales_email?: string;   // unlicensed installs
}

export interface Capabilities {
  can_run_recipes: boolean;
  can_pull_recipes: boolean;
  has_robot_identity: boolean;
  docker_available: boolean;
  pixi_available: boolean;
}

export interface Connectivity {
  online: boolean;
  last_checked_at: string;
  target: string;
}

export interface RobotInfo {
  name?: string;
  model?: string;
  serial?: string;
  vendor?: string;
  kinematics?: string;
  sensors?: string[];
  plugin?: string;       // active plugin entry point (module:Class)
  description?: string;  // from the plugin's metadata
  image_url?: string;    // portal-served robot picture, if any
  actions?: string[];    // plugin-provided action names
  events?: string[];     // plugin-provided event names
  source: string;
}

// PluginRole: a robot runs one robot plugin plus any number of sensor plugins.
export type PluginRole = 'robot' | 'sensor';

// CatalogPlugin is a plugin registry entry (GET /plugins/remote).
export interface CatalogPlugin {
  slug: string;
  name: string;
  vendor: string;
  role: PluginRole;
  description: string;
  tags: string[];
  entry_point: string;
}

// PluginDescribe is the part of a plugin's cached describe() tree the
// dashboard reads.
export interface PluginDescribe {
  role?: string;
  metadata?: { name?: string; vendor?: string; version?: string; description?: string };
  feedbacks?: { key: string; msg_type?: string }[];
  actions?: { name: string }[];
  events?: { name: string }[];
}

// InstalledPlugin is one installed plugin plus its cached describe() tree.
export interface InstalledPlugin {
  slug: string;
  entry_point: string;
  role: PluginRole;
  repo: string;
  ref?: string;
  image_url?: string;
  sources?: string[];     // driver packages built from source alongside it
  describe?: PluginDescribe;
  installed_at: string;
}

// pluginName is how the dashboard names a plugin: its declared name, else its slug.
export const pluginName = (p: InstalledPlugin): string => p.describe?.metadata?.name ?? p.slug;

// InstalledPlugins is GET /plugins/installed: the robot (or null) and the
// sensor plugins mounted alongside it.
export interface InstalledPlugins {
  robot: InstalledPlugin | null;
  sensors: InstalledPlugin[];
}

export interface LocalRecipe {
  name: string;
  display_name?: string;
  description?: string;
  version?: string;      // the installed version: generic, Lite3, Lite3 + HIKMICRO
  path: string;
  has_recipe_py: boolean;
  manifest?: Record<string, unknown>;
}

export interface RemoteRecipe {
  name: string;          // slug — used for /pull and /run
  display_name?: string; // human-readable label
  description?: string;
  tags?: string[];
  version: string;       // the version this robot gets: generic, Lite3, Lite3 + HIKMICRO
  unlicensed?: string;   // the robot a version is made for, offered with a license
}

export interface ExtractedTopic {
  name: string;
  msg_type: string;
  is_sensor: boolean;
  use_plugin?: boolean; // carried by a plugin: the robot plugin, or plugin_id
  plugin_id?: string;
}

export interface RecipeDetail extends LocalRecipe {
  topics?: ExtractedTopic[];
  sensor_topics?: ExtractedTopic[];
}

// MapGrid is a map's occupancy grid: its cell size in metres, its size in cells.
export interface MapGrid {
  resolution: number;
  width: number;
  height: number;
}

// MapInfo is one map in the robot's store.
export interface MapInfo {
  name: string;
  active: boolean;
  modified: string;
  has_grid: boolean; // false for a map a recipe cannot load
  grid?: MapGrid;
}

// MapsView is the robot's maps, newest first. `manage` says they can be
// changed from the dashboard.
export interface MapsView {
  kind: 'native' | 'vendor'; // vendor: the robot maps with its own software
  manage: boolean;
  hint?: string;             // what to do on the robot first, when manage is false
  environments?: string[];   // where a new map can be made, when that can be chosen
  area_limit_m?: number;
  maps: MapInfo[];
}

// MapDetail adds what the mapping session recorded, for a map EMOS built.
export interface MapDetail extends MapInfo {
  path: string;
  created_at?: string;
  duration_s?: number;
  points?: number;
  environment?: string;
  robot?: string;
  archive_bytes?: number; // size of the files a download packs
}

// A mapping session is starting, then settling (the robot has to stand still),
// then mapping, then saving. It ends as saved, failed or discarded.
export type MapSessionPhase =
  | 'starting'
  | 'settling'
  | 'mapping'
  | 'saving'
  | 'saved'
  | 'failed'
  | 'discarded';

// MapSession is a mapping session EMOS runs itself, started from the dashboard.
export interface MapSession {
  id: string;
  name: string;
  environment: string;
  phase: MapSessionPhase;
  tracking: boolean;    // the mapping backend tracks the robot
  warnings: string[];   // for the operator, oldest first
  started_at: string;
  ended_at?: string;
  map?: string;         // the map in the store, once the session has made it
  progress?: { points: number; updated_at: string }; // updated_at: the picture was redrawn
  error?: string;
  hint?: string;        // what to check about the error
  log_path: string;
}

// RecordedRun is what one launch of a recipe recorded, as episodes.
export interface RecordedRun {
  name: string;
  episode_count: number;
  start: string;
  length_s: number;    // its finished episodes together
  bytes: number;
  recording: boolean;  // a recipe is recording an episode of it
  unfinished: boolean; // a killed recipe left an episode of it open
}

// RecordingsView is the recording runs, newest first, and the disk they are on.
export interface RecordingsView {
  path: string;
  bytes: number;
  free_bytes: number;
  unfinished: boolean; // some run needs a repair
  runs: RecordedRun[];
}

export type EpisodeStatus = 'recording' | 'saved' | 'cut_short' | 'incomplete';

// RecordedEpisode is one episode of a run. One of task, reason and action says
// what it is of.
export interface RecordedEpisode {
  number: number;
  task?: string;
  reason?: string;  // why an event kept it
  action?: string;  // the action server whose goal it is of
  start: string;
  end?: string;     // absent while it is being recorded
  status: EpisodeStatus;
  result?: string;  // how the goal of an action ended
  bytes: number;    // episodes of a run can share files
}

export interface RecordedRunDetail extends RecordedRun {
  path: string;
  episodes: RecordedEpisode[];
}

// RecordedTopic is what an episode holds of one topic.
export interface RecordedTopic {
  name: string;
  type: string;
  camera?: boolean;       // its messages are pictures
  messages: number;
  sent_once?: boolean;    // its last message from before the episode is kept, as for a map
  rate?: number;          // usual messages a second; absent when too few came to tell
  steady?: number;        // what a steady stream at that rate gives from first to last
  longest_gap_s?: number;
  first?: string;
  last?: string;
}

export interface EpisodeDetail extends RecordedEpisode {
  run: string;
  goal?: unknown;      // the goal of an action
  files: string[];
  sent_once?: string;
  missing?: string[];  // files of the episode that are not on disk
  lost?: string[];     // files the recorder could not keep
  topics: RecordedTopic[];
}

export type RunStatus = 'preparing' | 'running' | 'finished' | 'failed' | 'canceled';

export interface Run {
  id: string;
  recipe: string;
  status: RunStatus;
  started_at: string;
  finished_at?: string;
  exit_code: number;
  log_path: string;
  rmw: string;
  error?: string;
}

export type JobStatus = 'running' | 'finished' | 'failed';

export interface Job {
  id: string;
  kind: string;
  target: string;
  status: JobStatus;
  started_at: string;
  finished_at?: string;
  progress: number;
  message: string;
  error?: string;
}

// ---- Core fetch ----

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers || {});
  if (!headers.has('Content-Type') && init.body) {
    headers.set('Content-Type', 'application/json');
  }
  const tok = getToken();
  if (tok) headers.set('Authorization', `Bearer ${tok}`);

  const res = await fetch(API_BASE + path, { ...init, headers });

  if (res.status === 204) return undefined as unknown as T;
  let parsed: unknown = null;
  const text = await res.text();
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = text;
    }
  }

  if (!res.ok) {
    if (res.status === 401) clearToken();
    throw new ApiException(res.status, (parsed as APIError) ?? text);
  }
  return parsed as T;
}

// requestFile asks for a binary body, such as a picture, with the token. It
// returns once the server answers, before the body has arrived.
async function requestFile(path: string): Promise<Response> {
  const headers = new Headers();
  const tok = getToken();
  if (tok) headers.set('Authorization', `Bearer ${tok}`);
  const res = await fetch(API_BASE + path, { headers });
  if (!res.ok) {
    if (res.status === 401) clearToken();
    const text = await res.text();
    let parsed: APIError | string = text;
    try {
      parsed = JSON.parse(text) as APIError;
    } catch {
      /* not JSON: keep the text */
    }
    throw new ApiException(res.status, parsed);
  }
  return res;
}

// The server takes a ticket for an archive, never the token.
async function mapArchivePath(name: string): Promise<string> {
  const { ticket } = await api.authSSETicket();
  return `/maps/${encodeURIComponent(name)}/archive?ticket=${encodeURIComponent(ticket)}`;
}

// A run's place in the API, or that of one of its episodes.
const recordingPath = (run: string, episode?: number): string =>
  `/recordings/${encodeURIComponent(run)}` + (episode === undefined ? '' : `/episodes/${episode}`);

// ---- Endpoints ----

export const api = {
  // public
  health: () => request<{ status: string; version: string; uptime: string }>('/health'),
  info: () => request<Info>('/info'),
  capabilities: () => request<Capabilities>('/capabilities'),
  license: () => request<License>('/license'),
  connectivity: (refresh = false) =>
    request<Connectivity>(refresh ? '/connectivity?refresh=1' : '/connectivity'),

  authPair: (code: string, label?: string) =>
    request<{ token: string; expires_at: string }>('/auth/pair', {
      method: 'POST',
      body: JSON.stringify({ code, label }),
    }),
  authMe: () => request<{ authenticated: boolean }>('/auth/me'),

  // Mints a single-use ticket for SSE endpoints; the ticket is presented on
  // the `?ticket=` query string.
  authSSETicket: () =>
    request<{ ticket: string; expires_at: string }>('/auth/sse-ticket', { method: 'POST' }),

  // protected
  robot: () => request<RobotInfo>('/robot'),

  recipesLocal: () => request<LocalRecipe[]>('/recipes/local'),
  recipesRemote: () => request<RemoteRecipe[]>('/recipes/remote'),
  recipeDetail: (name: string) => request<RecipeDetail>(`/recipes/${encodeURIComponent(name)}`),
  recipeDelete: (name: string) =>
    request<void>(`/recipes/${encodeURIComponent(name)}`, { method: 'DELETE' }),
  recipePull: (name: string) =>
    request<{ job_id: string }>(`/recipes/${encodeURIComponent(name)}/pull`, { method: 'POST' }),

  pluginsRemote: () => request<CatalogPlugin[]>('/plugins/remote'),
  pluginsInstalled: () => request<InstalledPlugins>('/plugins/installed'),
  pluginInstall: (slug: string) =>
    request<{ job_id: string }>(`/plugins/${encodeURIComponent(slug)}/install`, { method: 'POST' }),
  pluginRemove: (slug: string) =>
    request<{ job_id: string }>(`/plugins/${encodeURIComponent(slug)}`, { method: 'DELETE' }),

  maps: () => request<MapsView>('/maps'),
  mapGet: (name: string) => request<MapDetail>(`/maps/${encodeURIComponent(name)}`),
  mapImage: async (name: string) =>
    (await requestFile(`/maps/${encodeURIComponent(name)}/image`)).blob(),
  mapUse: (name: string) =>
    request<void>(`/maps/${encodeURIComponent(name)}/use`, { method: 'POST' }),
  mapDelete: (name: string) =>
    request<void>(`/maps/${encodeURIComponent(name)}`, { method: 'DELETE' }),
  // The archive is the request's body; the map's name is the one inside it.
  mapImport: (archive: File) =>
    request<MapInfo>('/maps/import', {
      method: 'POST',
      body: archive,
      headers: { 'Content-Type': 'application/zip' },
    }),
  // A download the browser saves itself cannot carry the token, so its URL
  // carries a single-use ticket.
  mapArchiveURL: async (name: string) => API_BASE + (await mapArchivePath(name)),
  mapArchive: async (name: string) => requestFile(await mapArchivePath(name)),

  // The running session, if there is one, then the last one that ended.
  mapSessions: () => request<MapSession[]>('/mapping/sessions'),
  mapSessionStart: (body: { name: string; environment: string }) =>
    request<MapSession>('/mapping/sessions', { method: 'POST', body: JSON.stringify(body) }),
  mapSessionGet: (id: string) => request<MapSession>(`/mapping/sessions/${encodeURIComponent(id)}`),
  mapSessionSave: (id: string) =>
    request<MapSession>(`/mapping/sessions/${encodeURIComponent(id)}/save`, { method: 'POST' }),
  mapSessionDiscard: (id: string) =>
    request<MapSession>(`/mapping/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  recordings: () => request<RecordingsView>('/recordings'),
  recordedRun: (run: string) => request<RecordedRunDetail>(recordingPath(run)),
  recordedEpisode: (run: string, episode: number) =>
    request<EpisodeDetail>(recordingPath(run, episode)),
  // The picture of a run, or of an episode from the camera named. Null when
  // the recording has none.
  recordingPicture: async (run: string, episode?: number, topic?: string) => {
    const from = topic ? `?topic=${encodeURIComponent(topic)}` : '';
    const answer = await requestFile(recordingPath(run, episode) + '/picture' + from);
    return answer.status === 204 ? null : answer.blob();
  },
  recordingDelete: (run: string, episode?: number) =>
    request<void>(recordingPath(run, episode), { method: 'DELETE' }),
  // Answers with what the repair closed.
  recordingsRepair: () => request<{ output: string }>('/recordings/repair', { method: 'POST' }),
  recordingArchiveURL: async (run: string, episode?: number) => {
    const { ticket } = await api.authSSETicket();
    return `${API_BASE}${recordingPath(run, episode)}/archive?ticket=${encodeURIComponent(ticket)}`;
  },

  runs: () => request<Run[]>('/runs'),
  runStart: (recipe: string, opts: { rmw?: string } = {}) =>
    request<Run>('/runs', { method: 'POST', body: JSON.stringify({ recipe, ...opts }) }),
  runGet: (id: string) => request<Run>(`/runs/${encodeURIComponent(id)}`),
  runCancel: (id: string) =>
    request<void>(`/runs/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  jobs: () => request<Job[]>('/jobs'),
  jobGet: (id: string) => request<Job>(`/jobs/${encodeURIComponent(id)}`),
};
