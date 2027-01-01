<script lang="ts">
  import { AlertTriangle, Check, Database, Download, HardDrive, Loader2, RefreshCw, Trash2, Wrench } from 'lucide-svelte';
  import { link } from '$lib/router';
  import { useRecordings, useDeleteRecording, useRepairRecordings } from '$lib/queries';
  import type { RecordedRun } from '$lib/api';
  import { formatBytes, reportError } from '$lib/maps';
  import { confirmDelete, downloadRecording, formatLength } from '$lib/recordings';
  import { relTime } from '$lib/time';
  import Empty from '$components/Empty.svelte';
  import RecordingPicture from '$components/RecordingPicture.svelte';

  const recordings = useRecordings();
  const remove = useDeleteRecording();
  const repair = useRepairRecordings();

  let runs = $derived($recordings.data?.runs ?? []);
  let busy = $derived($remove.isPending || $repair.isPending);
  // What the last repair closed, in the tool's words.
  let repaired = $state('');

  async function repairAll() {
    try {
      repaired = (await $repair.mutateAsync()).output;
    } catch (err) {
      await reportError('Could not repair the recordings', err);
    }
  }

  async function del(run: RecordedRun) {
    if (!(await confirmDelete(run.name))) return;
    try {
      await $remove.mutateAsync({ run: run.name });
    } catch (err) {
      await reportError(`Could not delete ${run.name}`, err);
    }
  }

  async function download(run: RecordedRun) {
    try {
      await downloadRecording(run.name);
    } catch (err) {
      await reportError(`Could not download ${run.name}`, err);
    }
  }
</script>

<section class="space-y-5">
  <div class="flex items-end justify-between gap-3 flex-wrap">
    <div>
      <div class="text-xs uppercase tracking-wider text-emos-text-3">Robot</div>
      <h2 class="text-2xl font-semibold tracking-tight">Data</h2>
    </div>
    <button
      class="btn btn-ghost"
      onclick={() => $recordings.refetch()}
      disabled={$recordings.isFetching}
      aria-label="refresh recordings"
    >
      {#if $recordings.isFetching}<Loader2 size={14} class="animate-spin" />{:else}<RefreshCw size={14} />{/if}
    </button>
  </div>

  <p class="text-sm text-emos-text-3 max-w-2xl">
    <strong>Data</strong> is what a recipe records while it runs. Each launch of the recipe makes
    one <strong>recording run</strong>, and each run holds its <strong>episodes</strong>.
  </p>

  {#if $recordings.isLoading}
    <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
      {#each Array(3) as _, i (i)}
        <div class="surface h-72 shimmer"></div>
      {/each}
    </div>
  {:else if $recordings.isError}
    <Empty title="Couldn't load the recordings" description={$recordings.error?.message ?? ''}>
      {#snippet actions()}
        <button class="btn btn-ghost" onclick={() => $recordings.refetch()}>Try again</button>
      {/snippet}
    </Empty>
  {:else if $recordings.data}
    {@const all = $recordings.data}
    <div class="surface px-4 py-3 text-sm flex items-center gap-x-3 gap-y-1 flex-wrap text-emos-text-2">
      <HardDrive size={16} class="shrink-0 text-emos-text-3" />
      <span class="flex-1 min-w-48">
        {formatBytes(all.bytes)} of recordings · {formatBytes(all.free_bytes)} free on the disk
      </span>
      <span class="font-mono text-xs text-emos-text-3 break-all">{all.path}</span>
    </div>

    {#if all.unfinished}
      <div class="surface px-4 py-3 text-sm flex items-center gap-3 flex-wrap text-emos-warn">
        <AlertTriangle size={16} class="shrink-0" />
        <span class="flex-1 min-w-48">
          A killed recipe left a recording unfinished. A repair closes it, so that it can be
          downloaded.
        </span>
        <button class="btn btn-ghost" onclick={repairAll} disabled={busy}>
          {#if $repair.isPending}<Loader2 size={14} class="animate-spin" />{:else}<Wrench size={14} />{/if}
          Repair the recordings
        </button>
      </div>
    {:else if repaired}
      <div class="surface px-4 py-3 text-sm flex items-start gap-2 text-emos-text-2">
        <Check size={16} class="shrink-0 mt-0.5 text-emos-good" />
        <span class="whitespace-pre-line">{repaired}</span>
      </div>
    {/if}

    {#if runs.length}
      <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
        {#each runs as run (run.name)}
          {@const href = '/recordings/' + encodeURIComponent(run.name)}
          <article class="surface overflow-hidden flex flex-col animate-rise">
            <a use:link {href} class="block relative aspect-[4/3]" aria-label={`Open ${run.name}`}>
              <RecordingPicture run={run.name} version={run.bytes} />
            </a>

            <div class="p-4 flex flex-col gap-3 flex-1">
              <div>
                <h3 class="font-mono text-sm truncate" title={run.name}>{run.name}</h3>
                <div class="flex items-start justify-between gap-2 mt-0.5">
                  <div class="text-xs text-emos-text-3">
                    <div>
                      {[
                        `${run.episode_count} ${run.episode_count === 1 ? 'episode' : 'episodes'}`,
                        run.length_s && formatLength(run.length_s),
                        formatBytes(run.bytes),
                      ]
                        .filter(Boolean)
                        .join(' · ')}
                    </div>
                    <div>{relTime(run.start)}</div>
                  </div>
                  {#if run.recording}
                    <span class="pill pill-good shrink-0">recording</span>
                  {:else if run.unfinished}
                    <span class="pill pill-warn shrink-0"><AlertTriangle size={12} /> unfinished</span>
                  {/if}
                </div>
              </div>

              <div class="flex flex-wrap items-center gap-2 mt-auto">
                <a class="btn btn-ghost" use:link {href}>Episodes</a>
                <button
                  class="btn btn-ghost ml-auto"
                  onclick={() => download(run)}
                  disabled={run.recording || run.unfinished}
                  aria-label="download"
                  title={run.recording
                    ? 'It can be downloaded once its episode is saved'
                    : run.unfinished
                      ? 'Repair the recordings first'
                      : 'Download'}
                >
                  <Download size={14} />
                </button>
                <button
                  class="btn btn-ghost"
                  onclick={() => del(run)}
                  disabled={busy || run.recording}
                  aria-label="delete"
                  title={run.recording ? 'Stop the recipe first' : 'Delete'}
                >
                  {#if $remove.isPending && $remove.variables?.run === run.name}
                    <Loader2 size={14} class="animate-spin" />
                  {:else}
                    <Trash2 size={14} />
                  {/if}
                </button>
              </div>
            </div>
          </article>
        {/each}
      </div>
    {:else}
      <Empty
        icon={Database}
        title="No recordings yet"
        description="What a recipe records shows up here, one run for each launch."
      />
    {/if}
  {/if}
</section>
