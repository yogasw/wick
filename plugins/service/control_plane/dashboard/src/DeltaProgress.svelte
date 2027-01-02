<script lang="ts">
  import type {OwnerNode} from './owner-types.ts';
  import {deltaProgress} from './status-detail.ts';
  import {formatVerifiedRate, formatRemaining} from './backup-rate.ts';
  import StatusDetail from './StatusDetail.svelte';
  // DB delta / rebaseline progress. Speed and ETA come only from two
  // successive Gate upload observations, never from a network probe.
  let {node, current, now}: {node: OwnerNode; current: boolean; now: number} = $props();
  let view = $derived(deltaProgress(node, current, now));
  let sample: {key: string; at: number; bytes: number} | null = null;
  let estimate = $state<{rate: number; eta: number} | null>(null);
  $effect(() => {
    const r = node.rebaseline, p = r?.progress;
    if (!r || !p || !view?.uploading) { estimate = null; return; }
    const key = r.operationId + ':' + p.totalBytes, at = p.checkedAt * 1000;
    const prior = sample;
    if (prior && prior.key === key && at > prior.at && p.verifiedBytes > prior.bytes) {
      const rate = (p.verifiedBytes - prior.bytes) / (at - prior.at) * 1000;
      estimate = {rate, eta: (p.totalBytes - p.verifiedBytes) / rate};
    } else if (!prior || prior.key !== key || p.verifiedBytes < prior.bytes) estimate = null;
    if (!prior || prior.key !== key || at > prior.at) sample = {key, at, bytes: p.verifiedBytes};
  });
  const clock = (n: number | null) => n === null ? 'Not reported' : new Date(n).toLocaleString();
  const stateText = {done: 'Done', running: 'Running', pending: 'Pending', blocked: 'Blocked'};
</script>

{#if view}
  <section class="callout delta-progress" aria-label="DB delta progress">
    <div class="infrastructure-heading"><strong>DB delta · new baseline progress</strong><span class="badge" class:positive={view.stage === 'complete'} class:caution={!!view.stuckReason}>{view.percent}%</span></div>
    <progress value={view.percent} max="100" aria-label="DB delta progress"></progress>
    <ol class="delta-stages">
      {#each view.stages as s (s.id)}
        <li data-state={s.state}><span>{s.label}{s.total !== null ? ' ' + (s.done ?? 0) + '/' + s.total : ''}</span><strong>{stateText[s.state]}</strong><small>{s.note}</small></li>
      {/each}
    </ol>
    <dl class="facts">
      <div><dt>Speed</dt><dd>{view.uploading ? (estimate ? formatVerifiedRate(estimate.rate) : 'Measuring…') : 'Not uploading'}</dd></div>
      <div><dt>ETA</dt><dd>{view.uploading ? (estimate ? formatRemaining(estimate.eta) : 'Measuring…') : view.stage === 'complete' ? 'Done' : 'Not estimated'}</dd></div>
      <div><dt>Last activity</dt><dd>{clock(view.lastActivity)}</dd></div>
      {#if view.stuckReason}<div><dt>Stuck reason</dt><dd><code>{view.stuckReason}</code></dd></div>{/if}
    </dl>
    <StatusDetail stage={view.stage} reason={view.stuckReason} updatedAt={view.lastActivity}
      raw={{rebaseline: node.rebaseline, rebaselineAuto: node.rebaselineAuto ?? null, physicalDelta: node.nativeRuntime ?? null}}/>
  </section>
{/if}

<style>
  .delta-progress progress {display:block;width:100%;height:.6rem;margin:.35rem 0;}
  .delta-stages {list-style:none;margin:.5rem 0;padding:0;display:grid;gap:.35rem;}
  .delta-stages li {display:grid;grid-template-columns:1fr auto;gap:0 .5rem;}
  .delta-stages li small {grid-column:1/-1;color:var(--sub);font-size:.75rem;}
  .delta-stages li[data-state='blocked'] strong {color:var(--danger, #b42318);}
  .delta-stages li[data-state='done'] strong {color:var(--positive, inherit);}
</style>
