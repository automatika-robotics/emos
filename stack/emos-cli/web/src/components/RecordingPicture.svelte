<script lang="ts">
  import { onMount } from 'svelte';
  import { ChartSpline } from 'lucide-svelte';
  import { api } from '$lib/api';

  // The picture of a recording run, or of one of its episodes from the camera
  // named. An <img> cannot carry the token, so the picture is fetched and shown
  // from a blob, once it is near the part of the page in view: a long list
  // asks the robot only for the pictures looked at. `version` is anything that
  // changes when the recording does, so a recording that grows is fetched
  // again. `whole` shows the picture uncut, for where it is looked at and not
  // only recognised.
  let {
    run,
    episode = undefined,
    topic = '',
    version = '',
    whole = false,
  }: {
    run: string;
    episode?: number;
    topic?: string;
    version?: string | number;
    whole?: boolean;
  } = $props();

  let frame: HTMLDivElement | undefined = $state();
  let near = $state(false);
  let url = $state('');
  let missing = $state(false);

  onMount(() => {
    const watch = new IntersectionObserver(
      (seen) => {
        if (!seen.some((entry) => entry.isIntersecting)) return;
        near = true;
        watch.disconnect();
      },
      { rootMargin: '300px' },
    );
    if (frame) watch.observe(frame);
    return () => watch.disconnect();
  });

  $effect(() => {
    void version;
    if (!near) return;
    let stale = false;
    let made = '';
    api
      .recordingPicture(run, episode, topic)
      .then((blob) => {
        if (stale) return;
        missing = !blob;
        if (!blob) return;
        made = URL.createObjectURL(blob);
        url = made;
      })
      .catch(() => {
        if (!stale && !url) missing = true;
      });
    return () => {
      stale = true;
      if (made) URL.revokeObjectURL(made);
    };
  });
</script>

<div class="frame" bind:this={frame}>
  {#if missing}
    {#if topic}
      <div class="nothing">No preview</div>
    {:else}
      <div class="nothing" role="img" aria-label="No pictures in this recording" title="No pictures in this recording">
        <ChartSpline />
      </div>
    {/if}
  {:else if url}
    <img src={url} alt={topic || `Recording ${run}`} class:whole />
  {:else}
    <div class="h-full w-full shimmer"></div>
  {/if}
</div>

<style>
  /* Fills its parent, which sets the size and is positioned. */
  .frame {
    position: absolute;
    inset: 0;
    background: var(--color-emos-surface-2);
    overflow: hidden;
    container-type: size;
  }
  img {
    width: 100%;
    height: 100%;
    object-fit: cover;
    display: block;
  }
  img.whole {
    object-fit: contain;
  }
  /* A sheet of dots, as of a plot with nothing drawn, and a mark sized to the tile. */
  .nothing {
    height: 100%;
    display: grid;
    place-items: center;
    font-size: 0.7rem;
    color: var(--color-emos-text-3);
    background-image: radial-gradient(var(--color-emos-line) 1px, transparent 1px);
    background-size: 14px 14px;
    background-position: center;
  }
  .nothing :global(svg) {
    width: clamp(1.25rem, 26cqh, 2.5rem);
    height: auto;
  }
</style>
