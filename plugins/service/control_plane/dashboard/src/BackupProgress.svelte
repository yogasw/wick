<script lang="ts">
  import {onMount} from 'svelte';
  import {ACTIVE_STATUS_POLL_MS, ACTIVE_STATUS_WINDOW_MS, startActiveStatusPolling} from './status-polling.ts';
  import type { OwnerNode } from './owner-client.ts';
  import type { BackupProgress } from '../../sync/backup-progress.ts';
  import {readOwnerBackupProgress} from './owner-client.ts';
  import {formatVerifiedRate,formatRemaining} from './backup-rate.ts';
  import StatusDetail from './StatusDetail.svelte';
  let {nodes=[]}: {nodes?:OwnerNode[]}=$props();
  let status=$state('loading');
  let rows=$state<BackupProgress[]>([]);
  let checkedAt=$state<number|null>(null);
  let estimates=$state({});
  let samples=new Map();
  let controller = $state<AbortController>();
  let disposed=false;
  const mib=(n:number)=>new Intl.NumberFormat('en',{maximumFractionDigits:1}).format(n/1048576)+' MiB';
  const clock=(n:number|null)=>n===null?'Not reported':new Date(n).toLocaleString();
  const id=(r:BackupProgress)=>r.nodeId+':'+r.generation;
  function label(r:BackupProgress,t:number){
    if(r.receiptCommitted)return 'Backup acknowledged';
    if(r.verifiedChunks===r.totalChunks)return 'Finalizing signed receipt';
    if(t-r.updatedAt>180000&&r.updatedAt!==null)return 'No recent progress';
    if(r.stagedChunks>r.promotedChunks)return 'Promoting to destination';
    if(r.promotedChunks>r.verifiedChunks)return 'Verifying encrypted chunks';
    return 'Uploading encrypted chunks';
  }
  function stageCode(r:BackupProgress){
    if(r.receiptCommitted)return 'receipt-committed';
    if(r.verifiedChunks===r.totalChunks)return 'finalizing-receipt';
    if(r.stagedChunks>r.promotedChunks)return 'promoting';
    if(r.promotedChunks>r.verifiedChunks)return 'verifying';
    return 'uploading';
  }
  async function refresh(){
    if(disposed||controller)return;
    const active=new AbortController();controller=active;
    try{
      const result=await readOwnerBackupProgress({signal:active.signal});
      if(disposed)return;
      status=result.status;
      if(status==='configured'){
        checkedAt=result.checkedAt;rows=result.rows;
        const next={};
        for(const r of rows){
          const key=id(r),prior=samples.get(key);
          if(!prior||r.verifiedBytes<prior.bytes||r.cipherBytes!==prior.total||checkedAt-prior.at>600000){
            samples.set(key,{at:checkedAt,bytes:r.verifiedBytes,total:r.cipherBytes});
          }else if(r.verifiedBytes>prior.bytes && checkedAt>prior.at){
            const rate=(r.verifiedBytes-prior.bytes)/(checkedAt-prior.at)*1000;
            next[key]={rate,eta:(r.cipherBytes-r.verifiedBytes)/rate,at:checkedAt};
            samples.set(key,{at:checkedAt,bytes:r.verifiedBytes,total:r.cipherBytes});
          }else if(estimates[key]&&checkedAt-estimates[key].at<120000){
            next[key]=estimates[key];
          }
        }
        estimates=next;
      }
      return status!=='unavailable';
    }catch{if(!disposed)status='unavailable';return false;}
    finally{controller=undefined;}
  }
  onMount(() => {
    const stop = startActiveStatusPolling(refresh, () => {
      const recentTransfer = rows.some(row =>
        !row.receiptCommitted && row.updatedAt !== null && Date.now() - row.updatedAt < 180_000
      );
      return recentTransfer;
    });
    return () => {
      disposed = true;
      controller?.abort();
      stop();
    };
  });
</script>

<section class="section card worker-guide" aria-labelledby="backup-progress-heading">
  <div class="infrastructure-heading">
    <h2 id="backup-progress-heading">Encrypted backup progress</h2>
    <button type="button" disabled={!!controller} onclick={refresh}>
      {controller ? 'Refreshing…' : 'Refresh progress'}
    </button>
  </div>
  {#if status==='loading'}<p>Reading the private backup authority…</p>
  {:else if status!=='configured'}
    <p class="callout warning" role="status">Live backup progress is unavailable. Bucket totals are not backup progress. {#if checkedAt!==null}Last successful check: {clock(checkedAt)}.{/if}</p>
  {:else if rows.length===0}
    <p>No current authorized backup transfer has been recorded by the private authority. A device may still be preparing its SQLite snapshot.</p>
  {/if}
  {#each rows as r (id(r))}
    {@const estimate=status==='configured'&&!r.receiptCommitted&&r.verifiedChunks<r.totalChunks?estimates[id(r)]:undefined}
    {@const percent=100*r.verifiedBytes/r.cipherBytes}
    <article class="backup-transfer">
      <div class="infrastructure-heading"><h3>{nodes.find(n=>n.id===r.nodeId)?.label??r.nodeId} · Backup {r.generation}</h3><span class="badge" class:positive={r.receiptCommitted}>{label(r,checkedAt)}</span></div>
      <div class="transfer-hero">
        <div class="transfer-amount"><strong>{percent.toFixed(1)}%</strong><span>{mib(r.verifiedBytes)} of {mib(r.cipherBytes)}</span></div>
        <progress value={r.verifiedBytes} max={r.cipherBytes} aria-label="Verified encrypted bytes"></progress>
        <div class="transfer-caption"><span>{r.verifiedChunks} of {r.totalChunks} chunks verified</span><span>{r.receiptCommitted?'Receipt committed':'Receipt pending'}</span></div>
      </div>
      <div class="transfer-stats">
        <div><span class="metric-label">Verified speed</span><strong>{r.receiptCommitted?'Complete':r.verifiedChunks===r.totalChunks?'Finalizing':estimate?formatVerifiedRate(estimate.rate):'Measuring…'}</strong><small>{estimate?'Observed · '+clock(estimate.at):'Encrypted data'}</small></div>
        <div><span class="metric-label">Time remaining</span><strong>{r.receiptCommitted?'Done':r.verifiedChunks===r.totalChunks?'Finalizing':estimate?formatRemaining(estimate.eta):'Measuring…'}</strong><small>{r.receiptCommitted?'Signed receipt verified':'Based on verified speed'}</small></div>
        <div><span class="metric-label">Last activity</span><strong class="metric-time">{clock(r.updatedAt)}</strong><small>{r.startedAt===null?'Start time not reported': 'Started '+clock(r.startedAt)}</small></div>
      </div>
      <StatusDetail stage={stageCode(r)} reason={!r.receiptCommitted&&r.updatedAt!==null&&checkedAt-r.updatedAt>180000?'no-recent-progress':null}
        updatedAt={r.updatedAt} raw={r}/>
      <details class="transfer-details">
        <summary>Transfer stages</summary>
        <dl class="infrastructure-details">
          <div><dt>Temporary storage</dt><dd>{r.stagedChunks}/{r.totalChunks} chunks</dd></div>
          <div><dt>Destination storage</dt><dd>{r.promotedChunks}/{r.totalChunks} chunks</dd></div>
          <div><dt>Verified chunks</dt><dd>{r.verifiedChunks}/{r.totalChunks} chunks</dd></div>
          <div><dt>Signed receipt</dt><dd>{r.receiptCommitted?'Committed':'Pending'}</dd></div>
        </dl>
      </details>
    </article>
  {/each}
  {#if checkedAt !== null}
    <p class="hint">
      Checked {clock(checkedAt)}. Auto-refresh checks every {ACTIVE_STATUS_POLL_MS / 1000} seconds
      during recent transfers for up to {ACTIVE_STATUS_WINDOW_MS / 60_000} minutes. Use Refresh progress when idle
      or after the automatic window ends. Checks pause in hidden or offline tabs and slow down after errors.
      Estimated time uses observed verified bytes, not network speed. A committed receipt is not a restore test or incremental sync.
    </p>
  {/if}
</section>
<style>
.backup-transfer { margin-top:1rem; border-top:1px solid var(--line); padding-top:1rem; }
.backup-transfer h3 {font-size:1rem;margin:0;}
.transfer-hero {margin:1.25rem 0 1rem;}
.transfer-amount,.transfer-caption {display:flex; flex-wrap:wrap; align-items:baseline; justify-content:space-between; gap:.5rem;}
.transfer-amount strong {font-size:2rem; font-weight:650; letter-spacing:-.04em; font-variant-numeric:tabular-nums;}
.transfer-amount span,.transfer-caption {color:var(--sub); font-size:.82rem;}
progress {display:block;width:100%;height:.75rem; margin:.5rem 0; accent-color:var(--accent);border:0;border-radius:1rem;overflow:hidden;}
progress::-webkit-progress-bar {background:var(--neutral);border-radius:1rem;}
progress::-webkit-progress-value {background:var(--accent);border-radius:1rem;}
progress::-moz-progress-bar {background:var(--accent);border-radius:1rem;}
.transfer-stats {display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:1rem;border-top:1px solid var(--line);border-bottom:1px solid var(--line);padding:1rem 0;}
.transfer-stats>div {display:flex;flex-direction:column;gap:.25rem;min-width:0;}
.metric-label,.transfer-stats small {font-size:.75rem;color:var(--sub);}
.transfer-stats strong {font-size:1.2rem;font-variant-numeric:tabular-nums;overflow-wrap:anywhere;}
.transfer-stats strong.metric-time {font-size:.9rem;}
.transfer-details {margin-top:1rem;}
.transfer-details summary {cursor:pointer;color:var(--sub);font-size:.82rem;font-weight:600;}
@media(max-width:560px){.transfer-stats{grid-template-columns:repeat(2,minmax(0,1fr));}.transfer-stats>div:last-child{grid-column:1/-1;}}
</style>
