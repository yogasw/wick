<script lang="ts">
  import {rawStatusJSON} from './status-detail.ts';
  // Shared transparency footer: current stage, raw reason/error code, last
  // update and the sanitized JSON the card was derived from.
  let {stage, reason = null, updatedAt = null, raw}: {
    stage: string;
    reason?: string | null;
    updatedAt?: number | null;
    raw: unknown;
  } = $props();
</script>

<span class="status-detail">
  <small>Stage <code>{stage}</code>{#if reason} · reason <code>{reason}</code>{/if} · updated
    {#if updatedAt}<time datetime={new Date(updatedAt).toISOString()}>{new Date(updatedAt).toLocaleString()}</time>{:else}not reported{/if}</small>
  <details class="raw-status">
    <summary>Raw status</summary>
    <pre>{rawStatusJSON(raw)}</pre>
  </details>
</span>

<style>
  .status-detail {display:block;margin-top:.25rem;}
  .status-detail small {color:var(--sub);font-size:.75rem;}
  .raw-status summary {cursor:pointer;color:var(--sub);font-size:.75rem;}
  .raw-status pre {max-height:16rem;overflow:auto;font-size:.72rem;white-space:pre-wrap;overflow-wrap:anywhere;}
</style>
