// What the Maps pages share: how a map's size and a download's size read, and
// the map actions that need a confirmation or a browser download.

import { get, writable } from 'svelte/store';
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

/** The download of a map that the robot's own software packs, while it runs. */
export const vendorDownload = writable<{ map: string; doing: 'Packing' | 'Downloading' } | null>(null);

function saveAs(href: string, filename: string): void {
  const a = document.createElement('a');
  a.href = href;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
}

/** The file name in a Content-Disposition header, or ''. */
function sentName(header: string | null): string {
  const encoded = header?.match(/filename\*=utf-8''([^;]+)/i);
  if (encoded) return decodeURIComponent(encoded[1]);
  return header?.match(/filename="?([^";]+)/i)?.[1] ?? '';
}

/**
 * Has the browser save the map's archive. The server names the file.
 *
 * A vendor's software packs the map first. The page waits for that file
 * itself, so it can show that it is being packed, and why packing failed.
 */
export async function downloadMap(name: string, vendor: boolean): Promise<void> {
  if (!vendor) return saveAs(await api.mapArchiveURL(name), '');
  if (get(vendorDownload)) return;
  vendorDownload.set({ map: name, doing: 'Packing' });
  try {
    const answer = await api.mapArchive(name);
    vendorDownload.set({ map: name, doing: 'Downloading' });
    const url = URL.createObjectURL(await answer.blob());
    saveAs(url, sentName(answer.headers.get('Content-Disposition')) || name);
    setTimeout(() => URL.revokeObjectURL(url), 60_000); // the browser is still saving it
  } finally {
    vendorDownload.set(null);
  }
}

/** Asks before the robot's own software switches maps, which it does at once. */
export function confirmUse(name: string): Promise<boolean> {
  return confirmDialog({
    title: `Make ${name} the active map?`,
    message:
      'The robot switches to this map at once and has to be relocalized. A running recipe will lose its position.',
    confirmLabel: 'Set active',
  });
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
