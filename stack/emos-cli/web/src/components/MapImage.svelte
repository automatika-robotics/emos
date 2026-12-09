<script lang="ts">
  import { ImageOff } from 'lucide-svelte';
  import { api } from '$lib/api';

  // A map's picture. An <img> cannot carry the token, so the picture is
  // fetched and shown from a blob. `version` is anything that changes when the
  // map does, so a changed map is fetched again. A picture that cannot be
  // fetched again stays as it was.
  let { name, version = '', alt = '' }: { name: string; version?: string; alt?: string } = $props();

  let url = $state('');
  let missing = $state(false);

  $effect(() => {
    void version;
    let stale = false;
    let made = '';
    missing = false;
    api
      .mapImage(name)
      .then((blob) => {
        if (stale) return;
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

<div class="frame">
  {#if missing}
    <div class="nothing"><ImageOff size={20} /><span>no picture</span></div>
  {:else if url}
    <img src={url} alt={alt || `Map ${name}`} />
  {:else}
    <div class="h-full w-full shimmer"></div>
  {/if}
</div>

<style>
  /* Fills its parent, which sets the size and is positioned. The frame is the
     grey of a map's unexplored cells, so a picture that does not fill it runs
     into its own surroundings. */
  .frame {
    position: absolute;
    inset: 0;
    background: rgb(160 160 160);
    overflow: hidden;
  }
  img {
    width: 100%;
    height: 100%;
    object-fit: contain;
    image-rendering: pixelated;
    display: block;
  }
  .nothing {
    height: 100%;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 0.35rem;
    font-size: 0.75rem;
    color: rgb(60 60 60);
  }
</style>
