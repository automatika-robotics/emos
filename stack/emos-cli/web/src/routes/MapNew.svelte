<script lang="ts">
  import { link, navigate } from '$lib/router';
  import { ArrowLeft, ArrowUpRight, Loader2, Map as MapIcon, Play } from 'lucide-svelte';
  import { ApiException } from '$lib/api';
  import { useMaps, useMapSessions, useStartMapSession } from '$lib/queries';
  import { BEFORE_DRIVING, ENVIRONMENTS, runningSession, sentence, vendorAdvice } from '$lib/mapping';
  import Empty from '$components/Empty.svelte';

  const maps = useMaps();
  const sessions = useMapSessions();
  const start = useStartMapSession();

  let name = $state('map');
  let picked = $state('');
  let problem = $state('');

  let vendor = $derived($maps.data?.kind === 'vendor');
  let choices = $derived(ENVIRONMENTS.filter((e) => $maps.data?.environments?.includes(e.value)));
  let environment = $derived(picked || (choices[0]?.value ?? ''));
  let running = $derived(runningSession($sessions.data));

  async function begin(e: SubmitEvent) {
    e.preventDefault();
    problem = '';
    try {
      const session = await $start.mutateAsync({ name: name.trim(), environment });
      navigate('/mapping/' + session.id);
    } catch (err) {
      problem = sentence(err instanceof ApiException ? err.message : String(err));
    }
  }
</script>

<section class="space-y-6 max-w-2xl">
  <a use:link href="/maps" class="inline-flex items-center gap-1 text-sm text-emos-text-3 hover:text-emos-text">
    <ArrowLeft size={14} /> Maps
  </a>

  <div>
    <div class="text-xs uppercase tracking-wider text-emos-text-3">Maps</div>
    <h2 class="text-2xl font-semibold tracking-tight">New map</h2>
  </div>

  {#if $maps.isLoading}
    <div class="surface h-40 shimmer"></div>
  {:else if $maps.isError}
    <Empty icon={MapIcon} title="This robot cannot be mapped from here" description={$maps.error?.message ?? ''} />
  {:else if !$maps.data?.manage}
    <Empty
      icon={MapIcon}
      title="This robot cannot be mapped from here yet"
      description={$maps.data?.hint ?? ''}
    />
  {:else if running}
    <a
      use:link
      href={'/mapping/' + running.id}
      class="surface p-5 flex items-center gap-4 group transition hover:-translate-y-0.5"
    >
      <div class="min-w-0 flex-1">
        <div class="text-base font-medium">A mapping session is already running</div>
        <div class="text-xs text-emos-text-3 mt-0.5">
          Save or discard <span class="font-mono">{running.name}</span> before starting another map.
        </div>
      </div>
      <ArrowUpRight class="text-emos-text-3 group-hover:text-emos-text transition" />
    </a>
  {:else}
    <p class="text-sm text-emos-text-3">
      {vendor ? "The robot's own software builds the map" : "EMOS builds the map from the robot's LiDAR"}
      while you drive the robot along your route with its own controller.
    </p>

    <form class="surface p-6 space-y-5" onsubmit={begin}>
      <div>
        <label for="map-name" class="text-sm font-medium">Name</label>
        <input
          id="map-name"
          class="input mt-2 font-mono"
          bind:value={name}
          autocomplete="off"
          autocapitalize="off"
          spellcheck="false"
          required
        />
      </div>

      {#if choices.length}
        <fieldset>
          <legend class="text-sm font-medium">Where is this map?</legend>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 mt-2">
            {#each choices as env (env.value)}
              <label class="choice" class:chosen={environment === env.value}>
                <input
                  type="radio"
                  name="environment"
                  value={env.value}
                  checked={environment === env.value}
                  onchange={() => (picked = env.value)}
                  class="sr-only"
                />
                <span class="text-sm font-medium">{env.label}</span>
                <span class="text-xs text-emos-text-3">{env.detail}</span>
              </label>
            {/each}
          </div>
        </fieldset>
      {/if}

      <div>
        <div class="text-sm font-medium">Before you start</div>
        <ul class="advice mt-2">
          {#each vendor ? vendorAdvice($maps.data?.area_limit_m) : BEFORE_DRIVING as line (line)}<li>{line}</li>{/each}
        </ul>
      </div>

      {#if problem}
        <div class="text-sm text-emos-bad" role="alert">{problem}</div>
      {/if}

      <button class="btn btn-primary" type="submit" disabled={$start.isPending || !name.trim()}>
        {#if $start.isPending}<Loader2 size={14} class="animate-spin" />{:else}<Play size={14} />{/if}
        Start mapping
      </button>
    </form>
  {/if}
</section>

<style>
  .choice {
    display: flex;
    flex-direction: column;
    gap: 0.15rem;
    padding: 0.75rem 0.9rem;
    border: 1px solid var(--color-emos-line);
    border-radius: var(--radius-button);
    background: var(--color-emos-bg-2);
    cursor: pointer;
    transition: border-color 120ms ease, background 120ms ease;
  }
  .choice.chosen {
    border-color: var(--color-emos-accent);
    background: color-mix(in oklab, var(--color-emos-accent) 8%, var(--color-emos-bg-2));
  }
  .choice:has(input:focus-visible) {
    outline: 2px solid color-mix(in oklab, var(--color-emos-accent) 70%, transparent);
    outline-offset: 1px;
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
