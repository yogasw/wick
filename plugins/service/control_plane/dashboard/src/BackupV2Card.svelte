<script lang="ts">
  import { onMount } from 'svelte';
  import StatusDetail from './StatusDetail.svelte';
  import { readOwnerBackupV2Status } from './owner-client.ts';
  import { formatBytes, latestUsage, restoreTestLabel, tableTotals, type BackupV2StatusView } from './backup-v2-view.ts';
  // Backup v2: logical per-table backup pushed by the node straight to R2
  // and verified by Gate. Read-only card.
  let view = $state<BackupV2StatusView|null>(null);
  let error = $state<string|null>(null);
  let loading = $state(true);
  async function refresh() {
    loading = true; error = null;
    try { view = await readOwnerBackupV2Status(); }
    catch (e) { view = null; error = e instanceof Error ? e.message : 'unavailable'; }
    finally { loading = false; }
  }
  onMount(refresh);
  const when = (ms:number|null) => ms ? new Date(ms).toLocaleString() : 'not reported';
</script>

<section class="section card worker-guide" aria-labelledby="backup-v2-heading">
  <div class="infrastructure-heading">
    <h2 id="backup-v2-heading">Backup v2</h2>
    <button type="button" onclick={refresh} disabled={loading}>{loading ? 'Checking…' : 'Refresh'}</button>
  </div>
  {#if error}
    <p class="callout warning" role="status">Backup v2 status unavailable (<code>{error}</code>).</p>
  {:else if view && !view.configured}
    <p class="callout warning" role="status">Not configured: <code>backup_v2_not_configured</code>{#if view.missing.length} · missing {view.missing.join(', ')}{/if}{#if view.reason} · {view.reason}{/if}.</p>
  {/if}
  {#if view && view.devices.length === 0}
    <p class="hint">No verified backup yet.</p>
  {/if}
  {#each view?.devices ?? [] as d (d.device)}
    {@const totals = tableTotals(d.tables)}
    <dl class="infrastructure-details">
      <div><dt>Device</dt><dd><code>{d.device}</code></dd></div>
      <div><dt>Last backup</dt><dd>{when(d.verifiedAt)}</dd></div>
      <div><dt>Size</dt><dd>{formatBytes(d.size)}{#if d.plainSize !== null} (uncompressed {formatBytes(d.plainSize)}){/if}</dd></div>
      <div><dt>Verified</dt><dd>{d.verified ? '✓ size + sha256 checked by Gate' : 'no'}</dd></div>
      <div><dt>Next run</dt><dd>{when(d.nextRunAt)} <small>(only if data changed; daily at the latest)</small></dd></div>
      <div><dt>Restore test</dt><dd>{restoreTestLabel(d.restoreTest)}</dd></div>
      <div><dt>Tables</dt><dd>{totals.included} included ({formatBytes(totals.includedBytes)}) · {totals.excluded} excluded ({formatBytes(totals.excludedBytes)})</dd></div>
    </dl>
    <details>
      <summary>Included / excluded tables</summary>
      <table>
        <thead><tr><th>Table</th><th>Rows</th><th>Size</th><th>Backup</th></tr></thead>
        <tbody>
          {#each d.tables as t (t.name)}
            <tr><td><code>{t.name}</code></td><td>{t.rows < 0 ? '—' : t.rows}</td><td>{formatBytes(t.bytes)}</td><td>{t.included ? 'included' : (t.reason ?? 'excluded')}</td></tr>
          {/each}
        </tbody>
      </table>
    </details>
    <StatusDetail stage={d.verified ? 'verified' : 'unverified'} reason={null} updatedAt={d.verifiedAt} raw={d.raw}/>
  {/each}
  {#if view && view.twoWay.length}
    <h3>Two-way sync</h3>
    <table>
      <thead><tr><th>Device</th><th>Head</th><th>Commits</th><th>Last commit</th><th>Data (last day)</th></tr></thead>
      <tbody>
        {#each view.twoWay as t (t.device)}
          {@const u = latestUsage(t)}
          <tr><td><code>{t.device}</code></td><td><code>{t.head ? t.head.slice(0, 12) : '—'}</code></td><td>{t.commits}</td><td>{when(t.lastCommitAt)}</td>
            <td>{u ? `${u.day}: ↑ ${formatBytes(u.up)} · ↓ ${formatBytes(u.down)}` : 'not reported'}</td></tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>
