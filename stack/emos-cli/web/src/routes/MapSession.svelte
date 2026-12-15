<script lang="ts">
  import { onDestroy } from 'svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { link } from '$lib/router';
  import {
    AlertTriangle,
    ArrowLeft,
    CheckCircle2,
    Hand,
    Loader2,
    Navigation,
    Plus,
    Save,
    Trash2,
    WifiOff,
    XCircle,
  } from 'lucide-svelte';
  import { ApiException, type MapSession } from '$lib/api';
  import { keys, settled, useDiscardMapSession, useMaps, useMapSession, useSaveMapSession } from '$lib/queries';
  import { openSSE } from '$lib/sse';
  import { confirm } from '$lib/dialog';
  import { reportMapError } from '$lib/maps';
  import { BEFORE_DRIVING, PHASE_LABEL, WHILE_DRIVING, sentence, vendorAdvice } from '$lib/mapping';
  import { formatDuration } from '$lib/time';
  import Empty from '$components/Empty.svelte';
  import MapImage from '$components/MapImage.svelte';

  let { params }: { params?: { id?: string } } = $props();
  // App.svelte remounts this component when the route changes, so the id is
  // read once.
  // svelte-ignore state_referenced_locally
  const id = params?.id ?? '';
  const qc = useQueryClient();
  const session = useMapSession(id);
  const maps = useMaps();
  const save = useSaveMapSession();
  const discard = useDiscardMapSession();

  function take(s: MapSession) {
    qc.setQueryData<MapSession>(keys.mapSession(id), (old) => settled(old, s));
  }

  // The server cuts a long request now and then, and the stream is opened
  // again at once. Only a break that lasts is told to the operator.
  let offline = $state(false);
  let lasting: ReturnType<typeof setTimeout> | undefined;
  function connected() {
    clearTimeout(lasting);
    lasting = undefined;
    offline = false;
  }

  // The stream carries every change. When it breaks the session is asked for
  // directly, which is how one the dashboard no longer knows is found out.
  const closeStream = openSSE(`/mapping/sessions/${encodeURIComponent(id)}/events`, {
    on: { session: (s) => take(s as MapSession) },
    onOpen: connected,
    onEnd: (s) => {
      connected();
      take(s as MapSession);
      qc.invalidateQueries({ queryKey: keys.maps });
      qc.invalidateQueries({ queryKey: keys.mapSessions });
    },
    onError: () => {
      lasting ??= setTimeout(() => (offline = true), 4000);
      void $session.refetch();
    },
  });
  onDestroy(() => {
    closeStream();
    clearTimeout(lasting);
  });

  let s = $derived($session.data);
  let ended = $derived(!!s?.ended_at);
  let gone = $derived(
    !ended && $session.error instanceof ApiException && $session.error.status === 404,
  );
  $effect(() => {
    if (gone) closeStream();
  });

  // What the operator asked for, until the session shows it.
  let asked = $state<'save' | 'discard' | null>(null);
  let canSave = $derived(!asked && s?.phase === 'mapping');
  let phase = $derived(asked === 'discard' && !ended ? 'discarding' : s?.phase);
  // The robot's own software shows no picture of the map before it is saved.
  let vendor = $derived($maps.data?.kind === 'vendor');
  let hasPicture = $derived(!!s?.map && (!!s.progress || s.phase === 'saved'));
  let showPicture = $derived(hasPicture || (!ended && !vendor));
  let inStore = $derived($maps.data?.maps.find((m) => m.name === s?.map));

  let advice = $derived.by(() => {
    if (vendor) return vendorAdvice($maps.data?.area_limit_m);
    return s?.phase === 'starting' || s?.phase === 'settling' ? BEFORE_DRIVING : WHILE_DRIVING;
  });

  let now = $state(Date.now());
  $effect(() => {
    if (ended) return;
    const tick = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(tick);
  });

  function secondsAgo(at: string): string {
    return `${Math.max(0, Math.round((now - Date.parse(at)) / 1000))} s ago`;
  }

  async function saveMap() {
    asked = 'save';
    try {
      await $save.mutateAsync(id);
    } catch (err) {
      asked = null;
      await reportMapError('Could not save the map', err);
    }
  }

  async function discardMap() {
    const sure = await confirm({
      title: 'Discard this map?',
      message: 'Mapping stops and what it has built is removed. This cannot be undone.',
      confirmLabel: 'Discard',
      cancelLabel: 'Keep mapping',
      intent: 'destructive',
    });
    if (!sure) return;
    const before = asked;
    asked = 'discard';
    try {
      await $discard.mutateAsync(id);
    } catch (err) {
      asked = before;
      await reportMapError('Could not discard the session', err);
    }
  }
</script>

<section class="space-y-6">
  <a use:link href="/maps" class="inline-flex items-center gap-1 text-sm text-emos-text-3 hover:text-emos-text">
    <ArrowLeft size={14} /> Maps
  </a>

  {#if gone}
    <Empty
      title="This mapping session is no longer on record"
      description="The dashboard was restarted, or has run other sessions since. A map this session saved is with the robot's maps."
    >
      {#snippet actions()}
        <a class="btn btn-ghost" use:link href="/maps">Maps</a>
      {/snippet}
    </Empty>
  {:else if !s && $session.isError}
    <Empty title="Couldn't load the mapping session" description={$session.error?.message ?? ''} />
  {:else if !s}
    <div class="surface h-40 shimmer"></div>
  {:else}
    {#if offline && !ended}
      <div class="surface px-4 py-3 text-sm flex items-start gap-2 text-emos-warn" role="alert">
        <WifiOff size={16} class="shrink-0 mt-0.5" />
        <span>The connection to the robot is lost, so what is shown may be out of date. Trying again.</span>
      </div>
    {/if}
    <div class="surface p-6">
      <div class="flex items-start gap-4 flex-wrap">
        <div class="min-w-0 flex-1">
          <div class="text-xs uppercase tracking-wider text-emos-text-3">Mapping session</div>
          <h2 class="text-2xl font-semibold tracking-tight break-all font-mono">{s.name}</h2>
          <div class="flex flex-wrap items-center gap-1.5 mt-2">
            <span
              class="pill"
              class:pill-good={phase === 'mapping' || phase === 'saved'}
              class:pill-warn={phase === 'settling' || phase === 'discarded'}
              class:pill-bad={phase === 'failed'}
            >
              {#if phase === 'starting' || phase === 'saving' || phase === 'discarding'}
                <Loader2 size={12} class="animate-spin" />
              {:else if phase === 'mapping'}
                <span class="w-1.5 h-1.5 rounded-full animate-pulse-dot" style:background="var(--color-emos-good)"></span>
              {/if}
              {phase === 'discarding' ? phase : PHASE_LABEL[s.phase]}
            </span>
            {#if s.environment}<span class="pill">{s.environment}</span>{/if}
            <span class="text-xs text-emos-text-3 ml-1 tabular-nums">
              {formatDuration(s.started_at, s.ended_at ?? new Date(now))}
            </span>
          </div>
        </div>
        {#if !ended}
          <div class="flex items-center gap-2">
            <button class="btn btn-primary" onclick={saveMap} disabled={!canSave}>
              {#if asked === 'save' || s.phase === 'saving'}
                <Loader2 size={14} class="animate-spin" />
              {:else}
                <Save size={14} />
              {/if}
              Save map
            </button>
            <button class="btn btn-danger" onclick={discardMap} disabled={asked === 'discard'}>
              {#if asked === 'discard'}<Loader2 size={14} class="animate-spin" />{:else}<Trash2 size={14} />{/if}
              Discard
            </button>
          </div>
        {/if}
      </div>

      <div class="status mt-5" data-phase={phase} role="status">
        {#if phase === 'discarding'}
          <Loader2 size={20} class="animate-spin shrink-0" />
          <div>
            <div class="headline">Discarding the map</div>
            <p>Mapping is stopping. What it has built is then removed.</p>
          </div>
        {:else if s.phase === 'starting'}
          <Loader2 size={20} class="animate-spin shrink-0" />
          <div>
            <div class="headline">Starting mapping</div>
            <p>Keep the robot still while the session starts.</p>
          </div>
        {:else if s.phase === 'settling'}
          <Hand size={20} class="shrink-0" />
          <div>
            <div class="headline">Keep the robot still</div>
            <p>Mapping is starting: the first seconds set which way is down.</p>
          </div>
        {:else if s.phase === 'mapping'}
          <Navigation size={20} class="shrink-0" />
          <div>
            <div class="headline">{s.tracking ? 'Mapping is ready' : 'Mapping started'}</div>
            <p>
              Drive the robot along your route with its own controller. Save the map when you have
              finished driving.
            </p>
          </div>
        {:else if s.phase === 'saving'}
          <Loader2 size={20} class="animate-spin shrink-0" />
          <div>
            <div class="headline">Saving the map</div>
            <p>Mapping is stopping and the map is being saved.</p>
          </div>
        {:else if s.phase === 'saved'}
          <CheckCircle2 size={20} class="shrink-0" />
          <div>
            <div class="headline">Map saved</div>
            <p>
              {#if inStore?.active}
                <span class="font-mono">{s.map}</span> is this robot's active map.
              {:else}
                <span class="font-mono">{s.map}</span> is with this robot's maps. Make it active for
                recipes to load it.
              {/if}
            </p>
            {#if s.map}
              <a class="btn btn-primary mt-3" use:link href={'/maps/' + encodeURIComponent(s.map)}>Open the map</a>
            {/if}
          </div>
        {:else if s.phase === 'failed'}
          <XCircle size={20} class="shrink-0" />
          <div class="min-w-0">
            <div class="headline">Mapping failed</div>
            <p>{sentence(s.error ?? 'The session ended without a map')}</p>
            {#if s.hint}<p>{s.hint}</p>{/if}
            <p>
              The session's output is on the robot at
              <span class="font-mono break-all">{s.log_path}</span>.
            </p>
            {#if s.map}
              <p>
                What it built is kept as <span class="font-mono">{s.map}</span>. It shows with the
                robot's maps, where it can be deleted.
              </p>
            {/if}
            <a class="btn btn-ghost mt-3" use:link href="/mapping/new"><Plus size={14} /> New map</a>
          </div>
        {:else}
          <Trash2 size={20} class="shrink-0" />
          <div>
            <div class="headline">Session discarded</div>
            <p>{s.error ? sentence(s.error) : 'Nothing was kept.'}</p>
            <a class="btn btn-ghost mt-3" use:link href="/mapping/new"><Plus size={14} /> New map</a>
          </div>
        {/if}
      </div>
    </div>

    {#if s.warnings.length}
      <ul class="space-y-2">
        {#each s.warnings as warning, i (i)}
          <li class="surface px-4 py-3 text-sm flex items-start gap-2 text-emos-warn">
            <AlertTriangle size={16} class="shrink-0 mt-0.5" />
            <span>{warning}</span>
          </li>
        {/each}
      </ul>
    {/if}

    <div class="grid grid-cols-1 lg:grid-cols-3 gap-6 items-start">
      {#if showPicture}
        <div class="surface overflow-hidden lg:col-span-2">
          <div class="picture">
            {#if hasPicture && s.map}
              <!-- A saved map's picture is its grid, which the session's end brings. -->
              <MapImage
                name={s.map}
                version={s.phase === 'saved' ? s.ended_at : s.progress?.updated_at}
                alt={`The map ${s.name} so far`}
              />
            {:else}
              <div class="waiting">
                {s.phase === 'mapping'
                  ? 'Waiting for the first picture of the map'
                  : "The map's picture shows here once mapping is under way"}
              </div>
            {/if}
          </div>
          {#if s.progress && !ended}
            <div class="px-4 py-2.5 text-xs text-emos-text-3 border-t border-emos-line/60 tabular-nums">
              {s.progress.points.toLocaleString()} points · picture redrawn {secondsAgo(s.progress.updated_at)}
            </div>
          {/if}
        </div>
      {/if}

      <div class="surface p-6 space-y-5" class:lg:col-span-3={!showPicture}>
        {#if !ended}
          <div>
            <div class="text-sm font-medium">
              {s.phase === 'starting' || s.phase === 'settling' ? 'Before driving' : 'While driving'}
            </div>
            <ul class="advice mt-2">
              {#each advice as line (line)}<li>{line}</li>{/each}
            </ul>
          </div>
        {/if}
        <div class="grid grid-cols-[auto_1fr] gap-x-6 gap-y-1.5 text-sm">
          {#if s.environment}
            <div class="text-emos-text-3">environment</div>
            <div>{s.environment}</div>
          {/if}
          <div class="text-emos-text-3">started</div>
          <div>{new Date(s.started_at).toLocaleString()}</div>
          {#if s.ended_at}
            <div class="text-emos-text-3">ended</div>
            <div>{new Date(s.ended_at).toLocaleString()}</div>
          {/if}
          {#if s.progress}
            <div class="text-emos-text-3">points</div>
            <div class="tabular-nums">{s.progress.points.toLocaleString()}</div>
          {/if}
          <div class="text-emos-text-3">output</div>
          <div class="font-mono break-all">{s.log_path}</div>
        </div>
      </div>
    </div>
  {/if}
</section>

<style>
  /* What the operator does now. It is read from beside the robot. */
  .status {
    display: flex;
    align-items: flex-start;
    gap: 0.85rem;
    padding: 1rem 1.1rem;
    border-radius: var(--radius-button);
    border: 1px solid var(--tone-line, var(--color-emos-line));
    background: color-mix(in oklab, var(--tone, var(--color-emos-surface-2)) 10%, transparent);
    color: var(--tone, var(--color-emos-text-2));
  }
  .status[data-phase='settling'],
  .status[data-phase='discarded'] {
    --tone: var(--color-emos-warn);
  }
  .status[data-phase='mapping'],
  .status[data-phase='saved'] {
    --tone: var(--color-emos-good);
  }
  .status[data-phase='failed'] {
    --tone: var(--color-emos-bad);
  }
  .status[data-phase='settling'],
  .status[data-phase='discarded'],
  .status[data-phase='mapping'],
  .status[data-phase='saved'],
  .status[data-phase='failed'] {
    --tone-line: color-mix(in oklab, var(--tone) 40%, transparent);
  }
  .headline {
    font-size: 1.05rem;
    font-weight: 600;
    line-height: 1.3;
  }
  .status p {
    margin-top: 0.25rem;
    font-size: 0.875rem;
    color: var(--color-emos-text-2);
  }

  .picture {
    position: relative;
    aspect-ratio: 4 / 3;
    max-height: min(70vh, 40rem);
    width: 100%;
  }
  .waiting {
    position: absolute;
    inset: 0;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 1.5rem;
    text-align: center;
    font-size: 0.875rem;
    color: var(--color-emos-text-3);
    background: var(--color-emos-bg-2);
  }
  .advice {
    list-style: disc;
    padding-left: 1.1rem;
    font-size: 0.875rem;
    color: var(--color-emos-text-2);
    display: grid;
    gap: 0.25rem;
  }
</style>
