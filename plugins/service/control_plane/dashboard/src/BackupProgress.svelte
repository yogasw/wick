<script>
  import {onMount} from 'svelte';
  import {readOwnerBackupProgress} from './owner-client.js';
  let {nodes=[]}=$props();
  let status=$state('loading');
  let rows=$state([]);
  let checkedAt=$state(null);
  let estimates=$state({});
  let samples=new Map();
  let controller;
  let disposed=false;
  let timer;
  const mib=n=>new Intl.NumberFormat('en',{maximumFractionDigits:1}).format(n/1048576)+' MiB';
  const clock=n=>n===null?'Not reported':new Date(n).toLocaleString();
  const id=r=>r.nodeId+':'+r.generation;
  function label(r,t){
    if(r.receiptCommitted)return 'Backup acknowledged';
    if(r.verifiedChunks===r.totalChunks)return 'Finalizing signed receipt';
    if(t-r.updatedAt>180000&&r.updatedAt!==null)return 'No recent progress';
    if(r.stagedChunks>r.promotedChunks)return 'Promoting to destination';
    if(r.promotedChunks>r.verifiedChunks)return 'Verifying encrypted chunks';
    return 'Uploading encrypted chunks';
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
    }catch{if(!disposed)status='unavailable';}
    finally{controller=undefined;if(!disposed){clearTimeout(timer);timer=setTimeout(refresh,15000);}}
  }
  onMount(()=>{void refresh();return()=>{disposed=true;controller?.abort();clearTimeout(timer);};});
</script>

<section class="section card worker-guide" aria-labelledby="backup-progress-heading">
  <div class="infrastructure-heading"><h2 id="backup-progress-heading">Encrypted backup progress</h2><button type="button" onclick={refresh}>Refresh progress</button></div>
  {#if status==='loading'}<p>Reading the private backup authority…</p>
  {:else if status!=='configured'}
    <p class="callout warning" role="status">Live backup progress is unavailable. Bucket totals are not backup progress. {#if checkedAt!==null}Last successful check: {clock(checkedAt)}.{/if}</p>
  {:else if rows.length===0}
    <p>No current authorized backup transfer has been recorded by the private authority. A device may still be preparing its SQLite snapshot.</p>
  {/if}
  {#each rows as r (id(r))}
    {@const estimate=estimates[id(r)]}
    <article class="backup-transfer">
      <div class="infrastructure-heading"><h3>{nodes.find(n=>n.id===r.nodeId)?.label??r.nodeId} · Backup {r.generation}</h3><span class="badge" class:positive={r.receiptCommitted}>{label(r,checkedAt)}</span></div>
      <progress value={r.verifiedChunks} max={r.totalChunks} aria-label="Verified encrypted chunks"></progress>
      <p><strong>{(100*r.verifiedChunks/r.totalChunks).toFixed(1)}%</strong> · {r.verifiedChunks}/{r.totalChunks} chunks verified · {mib(r.verifiedBytes)} / {mib(r.cipherBytes)}</p>
      <dl class="infrastructure-details">
        <div><dt>Uploaded to temporary storage</dt><dd>{r.stagedChunks}/{r.totalChunks} chunks</dd></div>
        <div><dt>Promoted to destination</dt><dd>{r.promotedChunks}/{r.totalChunks} chunks</dd></div>
        <div><dt>Signed receipt</dt><dd>{r.receiptCommitted?'Committed':'Pending'}</dd></div>
        <div><dt>Started</dt><dd>{clock(r.startedAt)}</dd></div>
        <div><dt>Last recorded progress</dt><dd>{clock(r.updatedAt)}</dd></div>
        {#if !r.receiptCommitted&&r.verifiedChunks<r.totalChunks}
          <div><dt>Estimated time remaining</dt><dd>{estimate?`~${Math.max(1,Math.ceil(estimate.eta/60))} min · ${(estimate.rate/1024).toFixed(1)} KiB/s verified`:'Measuring observed transfer rate…'}</dd></div>
        {/if}
      </dl>
    </article>
  {/each}
  {#if checkedAt!==null}<p class="hint">Checked {clock(checkedAt)} · updates every 15 seconds. Estimated time uses observed verified bytes, not network speed. A committed receipt is not a restore test or incremental sync.</p>{/if}
</section>
<style>
.backup-transfer { margin-top:1rem; border-top:1px solid currentColor; padding-top:1rem; }
.backup-transfer h3 {font-size:1rem;margin:0;}
progress {width:100%;height:1rem;accent-color:#70b8aa;}
</style>
