<script lang="ts">
  import { link } from '$lib/router';
  import { Check, CheckCircle2, AlertTriangle, Download, Loader2, Trash2 } from 'lucide-svelte';
  import type { MapInfo } from '$lib/api';
  import { gridExtent, vendorDownload } from '$lib/maps';
  import { relTime } from '$lib/time';
  import MapImage from './MapImage.svelte';

  // One map on the Maps page. The actions show only where the dashboard can
  // change this robot's maps.
  let {
    map,
    manage = false,
    busy = false,
    onUse,
    onDownload,
    onDelete,
  }: {
    map: MapInfo;
    manage?: boolean;
    busy?: boolean; // an action on some map is under way
    onUse: (map: MapInfo) => void;
    onDownload: (map: MapInfo) => void;
    onDelete: (map: MapInfo) => void;
  } = $props();

  let href = $derived('/maps/' + encodeURIComponent(map.name));
</script>

<article class="surface overflow-hidden flex flex-col animate-rise">
  <a use:link {href} class="block relative aspect-[4/3]" aria-label={`Open ${map.name}`}>
    <MapImage name={map.name} version={map.modified} />
  </a>

  <div class="p-4 flex flex-col gap-3 flex-1">
    <div class="flex items-start justify-between gap-2">
      <div class="min-w-0">
        <h3 class="font-mono text-sm truncate" title={map.name}>{map.name}</h3>
        <div class="text-xs text-emos-text-3 mt-0.5">
          {map.grid ? `${gridExtent(map.grid)} · ` : ''}{relTime(map.modified)}
        </div>
      </div>
      {#if map.active}
        <span class="pill pill-good shrink-0"><CheckCircle2 size={12} /> active</span>
      {:else if !map.has_grid}
        <span class="pill pill-warn shrink-0" title="A recipe cannot load a map without an occupancy grid">
          <AlertTriangle size={12} /> no grid
        </span>
      {/if}
    </div>

    <div class="flex flex-wrap items-center gap-2 mt-auto">
      {#if manage && !map.active && map.has_grid}
        <button class="btn btn-primary whitespace-nowrap" onclick={() => onUse(map)} disabled={busy}>
          <Check size={14} /> Set active
        </button>
      {/if}
      <a class="btn btn-ghost" use:link {href}>Details</a>
      {#if manage}
        <button
          class="btn btn-ghost ml-auto"
          onclick={() => onDownload(map)}
          disabled={busy || !map.has_grid || !!$vendorDownload}
          aria-label="download"
          title={map.has_grid ? 'Download' : 'A map without an occupancy grid has nothing to download'}
        >
          {#if $vendorDownload?.map === map.name}
            <Loader2 size={14} class="animate-spin" /> {$vendorDownload.doing}
          {:else}
            <Download size={14} />
          {/if}
        </button>
        <button
          class="btn btn-ghost"
          onclick={() => onDelete(map)}
          disabled={busy || map.active}
          aria-label="delete"
          title={map.active ? 'The active map cannot be deleted' : 'Delete'}
        >
          <Trash2 size={14} />
        </button>
      {/if}
    </div>
  </div>
</article>
