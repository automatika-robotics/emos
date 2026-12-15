// What the mapping pages share: how a session reads, and the advice
// 'emos map new' gives the operator.

import type { MapSession, MapSessionPhase } from './api';

/** Where a map can be made, as 'emos map new' asks for it. */
export const ENVIRONMENTS = [
  { value: 'indoor', label: 'Indoors', detail: 'Rooms, corridors, warehouses' },
  { value: 'outdoor', label: 'Outdoors', detail: 'Yards, streets, open sites' },
];

const CLOSE_LOOPS =
  'Plan a route that closes loops: revisit places you have already scanned, or the map will not line up with itself.';

export const BEFORE_DRIVING = [
  'Stand the robot on flat ground with a clear view around it.',
  'Keep it still until mapping is ready: the first seconds set which way is down.',
];

export const WHILE_DRIVING = [
  'Move slowly and turn gently. Fast turns and jolts blur the scans.',
  CLOSE_LOOPS,
  'Finish in an area you have already covered.',
  'Keep people from crowding the robot: anyone moving around it ends up in the map.',
];

/** The advice for a robot that maps with its own software. */
export const vendorAdvice = (areaLimit?: number): string[] => [
  ...(areaLimit ? [`This robot maps areas up to ${areaLimit} × ${areaLimit} m.`] : []),
  CLOSE_LOOPS,
];

export const PHASE_LABEL: Record<MapSessionPhase, string> = {
  starting: 'starting',
  settling: 'keep still',
  mapping: 'mapping',
  saving: 'saving',
  saved: 'saved',
  failed: 'failed',
  discarded: 'discarded',
};

/** The session that is running, among what the server lists. */
export const runningSession = (sessions: MapSession[] | undefined): MapSession | undefined =>
  (sessions ?? []).find((s) => !s.ended_at);

/** The server's reason for something, as a sentence. */
export function sentence(text: string): string {
  const t = text.trim();
  if (!t) return '';
  return t[0].toUpperCase() + t.slice(1) + (/[.!?]$/.test(t) ? '' : '.');
}
