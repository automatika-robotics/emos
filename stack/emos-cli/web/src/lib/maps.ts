// What the Maps pages share: how a map's size and a download's size read, and
// the map actions that need a confirmation or a browser download.

import { api, ApiException, type MapGrid, type MapInfo } from './api';
import { confirm as confirmDialog } from './dialog';

/** A grid's extent on the ground, as "12.4 × 8.6 m". */
export function gridExtent(grid: MapGrid): string {
  const side = (cells: number) => (cells * grid.resolution).toFixed(1);
  return `${side(grid.width)} × ${side(grid.height)} m`;
}

/** A grid's cell size, as "5 cm". */
export function cellSize(grid: MapGrid): string {
  return `${Math.round(grid.resolution * 100)} cm`;
}

export function formatBytes(bytes: number): string {
  if (bytes >= 1 << 30) return `${(bytes / (1 << 30)).toFixed(1)} GB`;
  if (bytes >= 1 << 20) return `${(bytes / (1 << 20)).toFixed(1)} MB`;
  return `${Math.max(1, Math.round(bytes / 1024))} kB`;
}

/** Has the browser save the map's archive. The server names the file. */
export async function downloadMap(name: string): Promise<void> {
  const a = document.createElement('a');
  a.href = await api.mapArchiveURL(name);
  a.download = '';
  document.body.appendChild(a);
  a.click();
  a.remove();
}

/** Asks before a map is deleted, which cannot be undone. */
export function confirmDelete(m: MapInfo): Promise<boolean> {
  return confirmDialog({
    title: `Delete ${m.name}?`,
    message: 'The map is removed from this robot. This cannot be undone.',
    confirmLabel: 'Delete',
    intent: 'destructive',
  });
}

/** Tells the operator a map action did not work, in the server's words. */
export async function reportMapError(title: string, err: unknown): Promise<void> {
  const message = err instanceof ApiException ? err.message : String(err);
  await confirmDialog({ title, message, confirmLabel: 'OK', cancelLabel: 'Dismiss' });
}
