<script lang="ts">
  import { Map as MapIcon, Upload, RefreshCw, Loader2 } from 'lucide-svelte';
  import { useMaps, useUseMap, useDeleteMap, useImportMap } from '$lib/queries';
  import { ApiException, type MapInfo } from '$lib/api';
  import { confirmDelete, downloadMap, reportMapError } from '$lib/maps';
  import Empty from '$components/Empty.svelte';
  import MapCard from '$components/MapCard.svelte';

  const maps = useMaps();
  const use = useUseMap();
  const remove = useDeleteMap();
  const importMap = useImportMap();

  let picker: HTMLInputElement | undefined = $state();

  let list = $derived($maps.data?.maps ?? []);
  let manage = $derived($maps.data?.manage ?? false);
  let busy = $derived($use.isPending || $remove.isPending || $importMap.isPending);
  // A robot with no map store says why in the answer itself.
  let noStore = $derived($maps.error instanceof ApiException && $maps.error.status === 404);

  async function setActive(m: MapInfo) {
    try {
      await $use.mutateAsync(m.name);
    } catch (err) {
      await reportMapError(`Could not make ${m.name} active`, err);
    }
  }

  async function del(m: MapInfo) {
    if (!(await confirmDelete(m))) return;
    try {
      await $remove.mutateAsync(m.name);
    } catch (err) {
      await reportMapError(`Could not delete ${m.name}`, err);
    }
  }

  async function download(m: MapInfo) {
    try {
      await downloadMap(m.name);
    } catch (err) {
      await reportMapError(`Could not download ${m.name}`, err);
    }
  }

  async function importPicked() {
    const archive = picker?.files?.[0];
    if (picker) picker.value = ''; // so the same file can be picked again
    if (!archive) return;
    try {
      await $importMap.mutateAsync(archive);
    } catch (err) {
      await reportMapError('Could not import the map', err);
    }
  }
</script>

<section class="space-y-5">
  <div class="flex items-end justify-between gap-3 flex-wrap">
    <div>
      <div class="text-xs uppercase tracking-wider text-emos-text-3">Robot</div>
      <h2 class="text-2xl font-semibold tracking-tight">Maps</h2>
    </div>
    <div class="flex items-center gap-2">
      {#if manage}
        <input
          bind:this={picker}
          type="file"
          accept=".zip,application/zip"
          class="hidden"
          onchange={importPicked}
        />
        <button class="btn btn-ghost" onclick={() => picker?.click()} disabled={busy}>
          {#if $importMap.isPending}
            <Loader2 size={14} class="animate-spin" /> Importing
          {:else}
            <Upload size={14} /> Import
          {/if}
        </button>
      {/if}
      <button
        class="btn btn-ghost"
        onclick={() => $maps.refetch()}
        disabled={$maps.isFetching}
        aria-label="refresh maps"
      >
        {#if $maps.isFetching}<Loader2 size={14} class="animate-spin" />{:else}<RefreshCw size={14} />{/if}
      </button>
    </div>
  </div>

  <p class="text-sm text-emos-text-3 max-w-2xl">
    A <strong>map</strong> is what the robot navigates on. Recipes load the
    <strong>active</strong> map when they start.
  </p>

  {#if $maps.isLoading}
    <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
      {#each Array(3) as _, i (i)}
        <div class="surface h-72 shimmer"></div>
      {/each}
    </div>
  {:else if noStore}
    <Empty icon={MapIcon} title="No maps on this robot" description={$maps.error?.message ?? ''} />
  {:else if $maps.isError}
    <Empty title="Couldn't load the maps" description={$maps.error?.message ?? ''}>
      {#snippet actions()}
        <button class="btn btn-ghost" onclick={() => $maps.refetch()}>Try again</button>
      {/snippet}
    </Empty>
  {:else}
    {#if !manage}
      <p class="text-sm text-emos-text-3 max-w-2xl">
        This robot's maps are managed by its own software. To change them, use
        <code class="font-mono">emos map</code> in a terminal on the robot.
      </p>
    {/if}
    {#if list.length}
      <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
        {#each list as m (m.name)}
          <MapCard map={m} {manage} {busy} onUse={setActive} onDownload={download} onDelete={del} />
        {/each}
      </div>
    {:else}
      <Empty
        icon={MapIcon}
        title="No maps yet"
        description="Build one by running 'emos map new' in a terminal on the robot."
      />
    {/if}
  {/if}
</section>
