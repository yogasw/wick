<script lang="ts">
  /* Mounted as its own Svelte root inside a Document Picture-in-Picture window.
   * Svelte delegates click/keydown/pointer events to the root it was mounted
   * in, so DOM moved into another window by hand would never get them; a root
   * mounted there registers its listeners on that window's body instead. The
   * snippet comes from the owner, so it keeps using the owner's state. */
  import type { Snippet } from "svelte";
  let { children }: { children: Snippet } = $props();
</script>

{@render children()}
