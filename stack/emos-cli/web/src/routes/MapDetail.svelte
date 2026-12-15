<script lang="ts">
  import { link, navigate } from '$lib/router';
  import { ArrowLeft, Check, CheckCircle2, AlertTriangle, Download, Trash2, Loader2 } from 'lucide-svelte';
  import { useMap, useMaps, useUseMap, useDeleteMap } from '$lib/queries';
  import { cellSize, confirmDelete, confirmUse, downloadMap, formatBytes, gridExtent, reportMapError, vendorDownload } from '$lib/maps';
  import Empty from '$components/Empty.svelte';
  import MapImage from '$components/MapImage.svelte';

  let { params }: { params?: { name?: string } } = $props();
  // App.svelte remounts this component when the route changes, so the name is
  // read once.
  // svelte-ignore state_referenced_locally
  const name = params?.name ?? '';
  const detail = useMap(name);
  const maps = useMaps();
  const use = useUseMap();
  const remove = useDeleteMap();

  let manage = $derived($maps.data?.manage ?? false);
  let busy = $derived($use.isPending || $remove.isPending);

  function duration(seconds: number): string {
    const s = Math.round(seconds);
    return s < 60 ? `${s} s` : `${Math.floor(s / 60)} min ${s % 60} s`;
  }

  async function setActive() {
    if ($maps.data?.kind === 'vendor' && !(await confirmUse(name))) return;
    try {
      await $use.mutateAsync(name);
    } catch (err) {
      await reportMapError(`Could not make ${name} active`, err);
    }
  }

  async function del() {
    const m = $detail.data;
    if (!m || !(await confirmDelete(m))) return;
    try {
      await $remove.mutateAsync(name);
      navigate('/maps');
    } catch (err) {
      await reportMapError(`Could not delete ${name}`, err);
    }
  }

  async function download() {
    try {
      await downloadMap(name, $maps.data?.kind === 'vendor');
    } catch (err) {
      await reportMapError(`Could not download ${name}`, err);
    }
  }
</script>

<section class="space-y-6">
  <a use:link href="/maps" class="inline-flex items-center gap-1 text-sm text-emos-text-3 hover:text-emos-text">
    <ArrowLeft size={14} /> Maps
  </a>

  {#if $detail.isLoading}
    <div class="surface h-40 shimmer"></div>
  {:else if $detail.isError}
    <Empty title="Couldn't load the map" description={$detail.error?.message ?? ''} />
  {:else if $detail.data}
    {@const m = $detail.data}
    <div class="surface p-6">
      <div class="flex items-start gap-4 flex-wrap">
        <div class="min-w-0 flex-1">
          <h2 class="text-2xl font-semibold tracking-tight break-all font-mono">{m.name}</h2>
          <div class="flex flex-wrap items-center gap-1.5 mt-2">
            {#if m.active}
              <span class="pill pill-good"><CheckCircle2 size={12} /> active</span>
            {/if}
            {#if !m.has_grid}
              <span class="pill pill-warn"><AlertTriangle size={12} /> no grid</span>
            {/if}
          </div>
        </div>
        {#if manage}
          <div class="flex items-center gap-2">
            {#if !m.active && m.has_grid}
              <button class="btn btn-primary" onclick={setActive} disabled={busy}>
                {#if $use.isPending}<Loader2 size={14} class="animate-spin" />{:else}<Check size={14} />{/if}
                Set active
              </button>
            {/if}
            <button class="btn btn-ghost" onclick={download} disabled={busy || !m.has_grid || !!$vendorDownload}>
              {#if $vendorDownload?.map === m.name}
                <Loader2 size={14} class="animate-spin" /> {$vendorDownload.doing}
              {:else}
                <Download size={14} /> Download{#if m.archive_bytes}
                  <span class="text-emos-text-3">{formatBytes(m.archive_bytes)}</span>{/if}
              {/if}
            </button>
            <button
              class="btn btn-ghost"
              onclick={del}
              disabled={busy || m.active}
              aria-label="delete"
              title={m.active ? 'The active map cannot be deleted' : 'Delete'}
            >
              <Trash2 size={14} />
            </button>
          </div>
        {/if}
      </div>

      {#if !m.has_grid}
        <div class="mt-3 text-xs text-emos-warn">
          This map has no occupancy grid, so a recipe cannot load it. A mapping session that did
          not finish leaves such a map behind.
        </div>
      {/if}
    </div>

    <div class="grid grid-cols-1 lg:grid-cols-3 gap-6 items-start">
      <div class="surface overflow-hidden lg:col-span-2">
        <div class="picture" style:aspect-ratio={m.grid ? `${m.grid.width} / ${m.grid.height}` : '4 / 3'}>
          <MapImage name={m.name} version={m.modified} />
        </div>
      </div>

      <div class="surface p-6">
        <div class="grid grid-cols-[auto_1fr] gap-x-6 gap-y-1.5 text-sm">
          {#if m.grid}
            <div class="text-emos-text-3">size</div>
            <div>{gridExtent(m.grid)}</div>
            <div class="text-emos-text-3">cell size</div>
            <div>{cellSize(m.grid)}</div>
            <div class="text-emos-text-3">grid</div>
            <div>{m.grid.width} × {m.grid.height} cells</div>
          {/if}
          {#if m.created_at}
            <div class="text-emos-text-3">built</div>
            <div>{new Date(m.created_at).toLocaleString()}</div>
          {:else}
            <div class="text-emos-text-3">changed</div>
            <div>{new Date(m.modified).toLocaleString()}</div>
          {/if}
          {#if m.duration_s}
            <div class="text-emos-text-3">mapping took</div>
            <div>{duration(m.duration_s)}</div>
          {/if}
          {#if m.environment}
            <div class="text-emos-text-3">environment</div>
            <div>{m.environment}</div>
          {/if}
          {#if m.robot}
            <div class="text-emos-text-3">robot</div>
            <div>{m.robot}</div>
          {/if}
          {#if m.points}
            <div class="text-emos-text-3">points</div>
            <div>{m.points.toLocaleString()}</div>
          {/if}
          <div class="text-emos-text-3">folder</div>
          <div class="font-mono break-all">{m.path}</div>
        </div>
      </div>
    </div>
  {/if}
</section>

<style>
  /* The map's own shape, never taller than the window. */
  .picture {
    position: relative;
    max-height: min(70vh, 40rem);
  }
</style>
