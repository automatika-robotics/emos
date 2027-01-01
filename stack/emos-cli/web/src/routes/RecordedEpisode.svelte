<script lang="ts">
  import { AlertTriangle, ArrowLeft, Download, Loader2, Trash2 } from 'lucide-svelte';
  import { link, navigate } from '$lib/router';
  import { useRecordedEpisode, useRecordedRun, useDeleteRecording } from '$lib/queries';
  import type { EpisodeDetail, RecordedTopic } from '$lib/api';
  import { formatBytes, reportError } from '$lib/maps';
  import { confirmDelete, downloadRecording } from '$lib/recordings';
  import { formatDuration } from '$lib/time';
  import Empty from '$components/Empty.svelte';
  import RecordingPicture from '$components/RecordingPicture.svelte';

  let { params }: { params?: { run?: string; episode?: string } } = $props();
  // App.svelte remounts this component when the route changes, so the names
  // are read once.
  // svelte-ignore state_referenced_locally
  const run = params?.run ?? '';
  // svelte-ignore state_referenced_locally
  const number = Number(params?.episode);
  const back = '/recordings/' + encodeURIComponent(run);
  const detail = useRecordedEpisode(run, number);
  // The run says whether a recipe is recording.
  const parent = useRecordedRun(run);
  const remove = useDeleteRecording();

  let recording = $derived($parent.data?.recording ?? false);

  const silent = (t: RecordedTopic): boolean => !t.messages && !t.sent_once;

  // What is wrong with the episode, in the words 'emos data show' has for it.
  function problems(e: EpisodeDetail): string[] {
    const quiet = e.topics.filter(silent);
    return [
      ...(quiet.length > 1
        ? [`No message on ${quiet.length} of the ${e.topics.length} topics, marked below`]
        : quiet.map((t) => `No message on ${t.name}`)),
      ...(e.missing ?? []).map((file) => `Missing file: ${file}`),
      ...(e.lost ?? []).map((file) => `Lost while recording: ${file}`),
    ];
  }

  // When a message arrived, as the seconds after the start or before the end.
  function offset(from: string, to: string, sign: string): string {
    return `${sign}${((new Date(to).getTime() - new Date(from).getTime()) / 1000).toFixed(2)} s`;
  }

  function messages(t: RecordedTopic): string {
    return !t.messages && t.sent_once ? 'sent once' : t.messages.toLocaleString();
  }

  async function del() {
    if (!(await confirmDelete(run, number))) return;
    try {
      const whole = await $remove.mutateAsync({ run, episode: number });
      navigate(whole ? '/recordings' : back);
    } catch (err) {
      await reportError(`Could not delete episode ${number}`, err);
    }
  }

  async function download() {
    try {
      await downloadRecording(run, number);
    } catch (err) {
      await reportError(`Could not download episode ${number}`, err);
    }
  }
</script>

<section class="space-y-6">
  <a use:link href={back} class="inline-flex items-center gap-1 text-sm text-emos-text-3 hover:text-emos-text">
    <ArrowLeft size={14} /> <span class="font-mono">{run}</span>
  </a>

  {#if $detail.isLoading}
    <div class="surface h-40 shimmer"></div>
  {:else if $detail.isError}
    <Empty title="Couldn't load the episode" description={$detail.error?.message ?? ''} />
  {:else if $detail.data}
    {@const e = $detail.data}
    {@const cameras = e.topics.filter((t) => t.camera)}
    {@const wrong = problems(e)}
    <!-- Left open by a killed recipe -->
    {@const left = !e.end && $parent.data?.recording === false}
    <div class="surface p-6">
      <div class="flex items-start gap-4 flex-wrap">
        <div class="min-w-40 flex-1">
          <h2 class="text-2xl font-semibold tracking-tight">Episode {e.number}</h2>
          <div class="flex flex-wrap items-center gap-1.5 mt-2">
            <span
              class="pill"
              class:pill-good={e.status === 'saved'}
              class:pill-warn={e.status === 'cut_short' || left}
              class:pill-bad={e.status === 'incomplete'}
            >
              {left ? 'unfinished' : e.status.replace('_', ' ')}
            </span>
          </div>
        </div>
        <div class="flex items-center gap-2">
          <button
            class="btn btn-ghost"
            onclick={download}
            disabled={!e.end}
            title={e.end
              ? 'Download'
              : recording
                ? 'It can be downloaded once it is saved'
                : 'Repair the recordings first'}
          >
            <Download size={14} /> Download
            <span class="text-emos-text-3">{formatBytes(e.bytes)}</span>
          </button>
          <button
            class="btn btn-ghost"
            onclick={del}
            disabled={$remove.isPending || recording}
            aria-label="delete"
            title={recording ? 'Stop the recipe first' : 'Delete'}
          >
            {#if $remove.isPending}<Loader2 size={14} class="animate-spin" />{:else}<Trash2 size={14} />{/if}
          </button>
        </div>
      </div>

      <div class="grid grid-cols-[auto_1fr] gap-x-6 gap-y-1.5 text-sm mt-5">
        {#if e.task}
          <div class="text-emos-text-3">task</div>
          <div>{e.task}</div>
        {/if}
        {#if e.reason}
          <div class="text-emos-text-3">reason</div>
          <div>{e.reason}</div>
        {/if}
        {#if e.action}
          <div class="text-emos-text-3">action</div>
          <div class="font-mono break-all">{e.action}</div>
        {/if}
        {#if e.goal !== undefined}
          <div class="text-emos-text-3">goal</div>
          <div class="font-mono text-xs break-all whitespace-pre-wrap">{JSON.stringify(e.goal, null, 1)}</div>
        {/if}
        {#if e.result}
          <div class="text-emos-text-3">result</div>
          <div>{e.result}</div>
        {/if}
        <div class="text-emos-text-3">started</div>
        <div>{new Date(e.start).toLocaleString()}</div>
        {#if e.end}
          <div class="text-emos-text-3">length</div>
          <div>{formatDuration(e.start, e.end)}</div>
        {/if}
        <div class="text-emos-text-3">size</div>
        <div>{formatBytes(e.bytes)} in {e.files.length} {e.files.length === 1 ? 'file' : 'files'}</div>
      </div>
    </div>

    {#if wrong.length}
      <div class="surface px-4 py-3 text-sm text-emos-warn space-y-1">
        {#each wrong as line (line)}
          <div class="flex items-start gap-2">
            <AlertTriangle size={16} class="shrink-0 mt-0.5" />
            <span class="break-all">{line}</span>
          </div>
        {/each}
      </div>
    {/if}

    {#if cameras.length}
      <div class="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
        {#each cameras as camera (camera.name)}
          <figure class="surface overflow-hidden">
            <div class="relative aspect-[4/3]">
              <RecordingPicture {run} episode={number} topic={camera.name} version={e.end ?? e.bytes} whole />
            </div>
            <figcaption class="px-4 py-2.5 text-xs font-mono truncate" title={camera.name}>
              {camera.name}
            </figcaption>
          </figure>
        {/each}
      </div>
    {/if}

    {#if e.topics.length}
      <div class="surface overflow-x-auto">
        <table class="w-full text-sm whitespace-nowrap">
          <thead>
            <tr class="text-left text-xs uppercase tracking-wider text-emos-text-3">
              <th class="px-3 py-3 font-medium">Topic</th>
              <th class="px-3 py-3 font-medium">Type</th>
              <th class="px-3 py-3 font-medium text-right">Messages</th>
              <th class="px-3 py-3 font-medium text-right">Rate</th>
              <th class="px-3 py-3 font-medium text-right">If steady</th>
              <th class="px-3 py-3 font-medium text-right">Longest gap</th>
              <th class="px-3 py-3 font-medium text-right">First</th>
              <th class="px-3 py-3 font-medium text-right">Last</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-emos-line/60 tabular-nums">
            {#each e.topics as t (t.name)}
              <tr class:text-emos-warn={silent(t)}>
                <td class="px-3 py-2 font-mono text-xs">{t.name}</td>
                <!-- Named without its package, to keep the table narrow -->
                <td class="px-3 py-2 text-emos-text-3" title={t.type}>{t.type.split('/').pop()}</td>
                <td class="px-3 py-2 text-right">{messages(t)}</td>
                <td class="px-3 py-2 text-right">{t.rate ? `${t.rate.toFixed(1)}/s` : ''}</td>
                <td class="px-3 py-2 text-right">{t.rate ? (t.steady ?? 0).toLocaleString() : ''}</td>
                <td class="px-3 py-2 text-right">
                  {t.rate ? `${Math.round((t.longest_gap_s ?? 0) * 1000)} ms` : ''}
                </td>
                <td class="px-3 py-2 text-right">{t.first ? offset(e.start, t.first, '+') : ''}</td>
                <td class="px-3 py-2 text-right">{t.last && e.end ? offset(t.last, e.end, '-') : ''}</td>
              </tr>
            {/each}
          </tbody>
        </table>
        <div class="px-4 py-3 text-xs text-emos-text-3 border-t border-emos-line/60 space-y-0.5 whitespace-normal">
          <div>If steady: how many messages a steady stream at that rate gives between the first and the last.</div>
          <div>First and last: when they arrived, after the start and before the end of the episode.</div>
        </div>
      </div>
    {:else}
      <Empty title="No data of this episode is on disk" />
    {/if}
  {/if}
</section>
