<script lang="ts">
  import { AlertTriangle, ArrowLeft, Download, Loader2, Trash2 } from 'lucide-svelte';
  import { link, navigate } from '$lib/router';
  import { useRecordedRun, useDeleteRecording } from '$lib/queries';
  import type { RecordedEpisode } from '$lib/api';
  import { formatBytes, reportError } from '$lib/maps';
  import { confirmDelete, downloadRecording, episodeWhat, formatLength } from '$lib/recordings';
  import { formatDuration } from '$lib/time';
  import Empty from '$components/Empty.svelte';
  import RecordingPicture from '$components/RecordingPicture.svelte';

  let { params }: { params?: { run?: string } } = $props();
  // App.svelte remounts this component when the route changes, so the name is
  // read once.
  // svelte-ignore state_referenced_locally
  const name = params?.run ?? '';
  const detail = useRecordedRun(name);
  const remove = useDeleteRecording();

  async function del(episode?: RecordedEpisode) {
    const of = episode ? `episode ${episode.number}` : name;
    if (!(await confirmDelete(name, episode?.number))) return;
    try {
      const whole = await $remove.mutateAsync({ run: name, episode: episode?.number });
      if (whole) navigate('/recordings');
    } catch (err) {
      await reportError(`Could not delete ${of}`, err);
    }
  }

  async function download(episode?: RecordedEpisode) {
    try {
      await downloadRecording(name, episode?.number);
    } catch (err) {
      await reportError(`Could not download ${episode ? `episode ${episode.number}` : name}`, err);
    }
  }
</script>

<section class="space-y-6">
  <a use:link href="/recordings" class="inline-flex items-center gap-1 text-sm text-emos-text-3 hover:text-emos-text">
    <ArrowLeft size={14} /> Data
  </a>

  {#if $detail.isLoading}
    <div class="surface h-40 shimmer"></div>
  {:else if $detail.isError}
    <Empty title="Couldn't load the run" description={$detail.error?.message ?? ''} />
  {:else if $detail.data}
    {@const run = $detail.data}
    <div class="surface p-6">
      <div class="flex items-start gap-4 flex-wrap">
        <div class="min-w-56 flex-1">
          <h2 class="text-2xl font-semibold tracking-tight break-all font-mono">{run.name}</h2>
          {#if run.recording}
            <span class="pill pill-good mt-2">recording</span>
          {:else if run.unfinished}
            <span class="pill pill-warn mt-2"><AlertTriangle size={12} /> unfinished</span>
          {/if}
        </div>
        <div class="flex items-center gap-2">
          <button
            class="btn btn-ghost"
            onclick={() => download()}
            disabled={run.recording || run.unfinished}
            title={run.recording
              ? 'It can be downloaded once its episode is saved'
              : run.unfinished
                ? 'Repair the recordings first'
                : 'Download'}
          >
            <Download size={14} /> Download
            <span class="text-emos-text-3">{formatBytes(run.bytes)}</span>
          </button>
          <button
            class="btn btn-ghost"
            onclick={() => del()}
            disabled={$remove.isPending || run.recording}
            aria-label="delete"
            title={run.recording ? 'Stop the recipe first' : 'Delete'}
          >
            {#if $remove.isPending && $remove.variables?.episode === undefined}
              <Loader2 size={14} class="animate-spin" />
            {:else}
              <Trash2 size={14} />
            {/if}
          </button>
        </div>
      </div>

      {#if run.unfinished && !run.recording}
        <div class="mt-3 text-xs text-emos-warn">
          A killed recipe left an episode of this run unfinished. Repair the recordings on the
          Data page to close it.
        </div>
      {/if}

      <div class="grid grid-cols-[auto_1fr] gap-x-6 gap-y-1.5 text-sm mt-5">
        <div class="text-emos-text-3">started</div>
        <div>{new Date(run.start).toLocaleString()}</div>
        <div class="text-emos-text-3">episodes</div>
        <div>
          {run.episode_count}{#if run.length_s}, {formatLength(run.length_s)} together{/if}
        </div>
        <div class="text-emos-text-3">folder</div>
        <div class="font-mono break-all">{run.path}</div>
      </div>
    </div>

    <div class="surface divide-y divide-emos-line/60 overflow-hidden">
      {#each run.episodes as e (e.number)}
        {@const href = `/recordings/${encodeURIComponent(run.name)}/${e.number}`}
        <!-- Left open by a killed recipe -->
        {@const left = !e.end && !run.recording}
        <div class="flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3 hover:bg-emos-surface-2/40 transition">
          <a
            use:link
            {href}
            class="relative block w-28 aspect-[4/3] shrink-0 rounded-md overflow-hidden"
            aria-label={`Open episode ${e.number}`}
          >
            <RecordingPicture run={run.name} episode={e.number} version={e.end ?? e.bytes} />
          </a>
          <a use:link {href} class="min-w-40 flex-1">
            <div class="text-sm font-medium">Episode {e.number}</div>
            <div class="text-xs text-emos-text-2 truncate" title={episodeWhat(e)}>
              {episodeWhat(e)}{#if e.result}<span class="text-emos-text-3">{' · ' + e.result}</span>{/if}
            </div>
            <div class="text-xs text-emos-text-3 mt-0.5">
              {[
                new Date(e.start).toLocaleString(),
                e.end && formatDuration(e.start, e.end),
                formatBytes(e.bytes),
              ]
                .filter(Boolean)
                .join(' · ')}
            </div>
          </a>
          <span
            class="pill text-[0.7rem] shrink-0 ml-auto"
            class:pill-good={e.status === 'saved'}
            class:pill-warn={e.status === 'cut_short' || left}
            class:pill-bad={e.status === 'incomplete'}
          >
            {left ? 'unfinished' : e.status.replace('_', ' ')}
          </span>
          <button
            class="btn btn-ghost"
            onclick={() => download(e)}
            disabled={!e.end}
            aria-label={`download episode ${e.number}`}
            title={e.end
              ? 'Download'
              : run.recording
                ? 'It can be downloaded once it is saved'
                : 'Repair the recordings first'}
          >
            <Download size={14} />
          </button>
          <button
            class="btn btn-ghost"
            onclick={() => del(e)}
            disabled={$remove.isPending || run.recording}
            aria-label={`delete episode ${e.number}`}
            title={run.recording ? 'Stop the recipe first' : 'Delete'}
          >
            {#if $remove.isPending && $remove.variables?.episode === e.number}
              <Loader2 size={14} class="animate-spin" />
            {:else}
              <Trash2 size={14} />
            {/if}
          </button>
        </div>
      {/each}
    </div>
  {/if}
</section>
