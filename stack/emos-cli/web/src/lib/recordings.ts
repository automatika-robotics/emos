// Shared funcs for recordings page.

import { api, type RecordedEpisode } from './api';
import { confirm as confirmDialog } from './dialog';
import { saveAs } from './maps';
import { formatDuration } from './time';

/** What an episode is of, in the words its file has for it. */
export const episodeWhat = (e: RecordedEpisode): string => e.task || e.reason || e.action || '';

/** A length in seconds, as "8s" or "10m 0s". */
export const formatLength = (seconds: number): string =>
  formatDuration(new Date(0), new Date(seconds * 1000));

/** Makes the browser save a run, or one of its episodes, as a zip. The server names the file. */
export async function downloadRecording(run: string, episode?: number): Promise<void> {
  saveAs(await api.recordingArchiveURL(run, episode), '');
}

/** Asks before a run, or one of its episodes, is deleted, which cannot be undone. */
export function confirmDelete(run: string, episode?: number): Promise<boolean> {
  return confirmDialog({
    title: episode === undefined ? `Delete ${run}?` : `Delete episode ${episode}?`,
    message:
      episode === undefined
        ? 'The run and all its episodes are removed from this robot. This cannot be undone.'
        : 'The episode is removed from this robot. This cannot be undone.',
    confirmLabel: 'Delete',
    intent: 'destructive',
  });
}
