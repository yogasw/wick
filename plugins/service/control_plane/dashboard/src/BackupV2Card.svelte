<script lang="ts">
  import { onMount } from 'svelte';
  import StatusDetail from './StatusDetail.svelte';
  import { readOwnerBackupV2Status } from './owner-client.ts';
  import { relativeTime } from './owner-view.ts';
  import { formatBytes, latestUsage, restoreTestLabel, tablesLine, type BackupV2StatusView } from './backup-v2-view.ts';
  // Backup: logical per-table snapshot pushed by the node straight to R2
  // and verified by Gate, plus two-way commits. Read-only card.
  let { deviceLabel = (id: string) => id }: { deviceLabel?: (id: string) => string } = $props();
  let now = $state(Date.now());
  let view = $state<BackupV2StatusView|null>(null);
  let error = $state<string|null>(null);
  let loading = $state(true);
  async function refresh() {
    loading = true; error = null;
    try { view = await readOwnerBackupV2Status(); now = Date.now(); }
    catch (e) { view = null; error = e instanceof Error ? e.message : 'unavailable'; }
    finally { loading = false; }
  }
  onMount(refresh);
  const absolute = (ms:number) => new Date(ms).toLocaleString();
</script>

{#snippet when(ms: number|null)}{#if ms}<time datetime={new Date(ms).toISOString()} title={absolute(ms)}>{ms > now ? absolute(ms) : relativeTime(ms, now)}</time>{:else}not reported{/if}{/snippet}

<section class="section card worker-guide" aria-labelledby="backup-v2-heading">
  <div class="infrastructure-heading">
    <h2 id="backup-v2-heading">Backup</h2>
    <button type="button" onclick={refresh} disabled={loading}>{loading ? 'Checking…' : 'Refresh'}</button>
  </div>
  {#if error}
    <p class="callout warning" role="status">Backup status unavailable (<code>{error}</code>).</p>
  {:else if view && !view.configured}
    <p class="callout warning" role="status">Backup is not configured{#if view.missing.length} · missing <code>{view.missing.join(', ')}</code>{/if}{#if view.reason} · <code>{view.reason}</code>{/if}.</p>
  {/if}
  {#if view && view.devices.length === 0}
    <p class="hint">No verified backup yet.</p>
  {/if}
  {#each view?.devices ?? [] as d (d.device)}
    <h3 class="backup-device" title={d.device}>{deviceLabel(d.device)}</h3>
    <dl class="infrastructure-details">
      <div><dt>Last backup</dt><dd>{@render when(d.verifiedAt)}</dd></div>
      <div><dt>Size</dt><dd>{formatBytes(d.size)}{#if d.plainSize !== null} (uncompressed {formatBytes(d.plainSize)}){/if}</dd></div>
      <div><dt>Verified</dt><dd>{d.verified ? '✓ size + sha256 checked by Gate' : 'no'}</dd></div>
      <div><dt>Next run</dt><dd>{#if d.nextRunAt}<time datetime={new Date(d.nextRunAt).toISOString()}>{absolute(d.nextRunAt)}</time>{:else}not reported{/if} <small>(only if data changed; daily at the latest)</small></dd></div>
      <div><dt>Restore test</dt><dd>{restoreTestLabel(d.restoreTest)}</dd></div>
      <div><dt>Tables</dt><dd>{tablesLine(d.tables)}</dd></div>
    </dl>
    <details>
      <summary>Included / excluded tables</summary>
      <table>
        <thead><tr><th>Table</th><th>Rows</th><th>Size</th><th>Backup</th></tr></thead>
        <tbody>
          {#each d.tables as t (t.name)}
            <tr><td><code>{t.name}</code></td><td>{t.rows < 0 ? '—' : t.rows.toLocaleString('en')}</td><td>{t.bytes < 0 ? '—' : formatBytes(t.bytes)}</td><td>{t.included ? 'included' : (t.reason ?? 'excluded')}</td></tr>
          {/each}
        </tbody>
      </table>
    </details>
    <StatusDetail stage={d.verified ? 'verified' : 'unverified'} reason={null} updatedAt={d.verifiedAt} raw={d.raw}/>
  {/each}
  {#if view && view.twoWay.length}
    <h3>Two-way commits</h3>
    <table>
      <thead><tr><th>Device</th><th>Head</th><th>Commits</th><th>Last commit</th><th>Data (last day)</th></tr></thead>
      <tbody>
        {#each view.twoWay as t (t.device)}
          {@const u = latestUsage(t)}
          <tr><td title={t.device}>{deviceLabel(t.device)}</td><td><code>{t.head ? t.head.slice(0, 12) : '—'}</code></td><td>{t.commits}</td><td>{@render when(t.lastCommitAt)}</td>
            <td>{u ? `${u.day}: ↑ ${formatBytes(u.up)} · ↓ ${formatBytes(u.down)}` : 'not reported'}</td></tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>
