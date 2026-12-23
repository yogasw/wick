<script>
 import {onDestroy} from 'svelte';
 import {approveOwnerPolicy} from './owner-policy-stepup.js';
 import {prepareInitialBaselineProposal} from './baseline-setup.js';
 let {nodes=[],workspaceId,deviceOrigin,available=false}=$props();
 let active=$derived(nodes.filter(n=>n.revokedAt===null||n.revokedAt===undefined));
 let selected=$state(''), proposals=$state([]), loading=$state(false), busy=$state(false), notice=$state(''), reviewed=$state(false);
 let current=$derived(proposals.find(p=>p.proposal?.policy?.node_id===selected));
 let prepared=$derived.by(()=>{try{return current?prepareInitialBaselineProposal(JSON.stringify(current.proposal),{workspaceId,nodeId:selected,deviceOrigin}):null}catch{return null}});
 let status=$derived(current?.status);
 let controller, timer, loadSeq=0;
 $effect(()=>{if(!selected&&active.length===1)selected=active[0].id;});
 $effect(()=>{if(available&&workspaceId&&deviceOrigin){void refresh(true);timer=setInterval(()=>{if(!busy)void refresh(false)},3000);return()=>clearInterval(timer);}});
 onDestroy(()=>{controller?.abort();clearInterval(timer);loadSeq++});
 async function refresh(show){
  const run=++loadSeq;
  if(show)loading=true;
  try{
   const response=await fetch('/v1/owner/policy/setup',{credentials:'same-origin',redirect:'error',cache:'no-store'});
   if(!response.ok)throw Error('setup_unavailable');
   const result=await response.json();
   if(!Array.isArray(result.proposals)||result.proposals.length>16)throw Error('invalid_setup');
   if(run!==loadSeq)return;
   proposals=result.proposals;
  }catch{if(show&&run===loadSeq)notice='Backup setup could not be loaded. Try Refresh status.';}
  finally{if(run===loadSeq)loading=false;}
 }
 async function approve(){
  if(!available||busy||!prepared||!reviewed||status?.signed||!active.some(n=>n.id===selected))return;
  busy=true;notice='Waiting for your passkey…';
  const ac=new AbortController();controller=ac;
  try{
   const result=await approveOwnerPolicy('setup',prepared.baseline,{signal:ac.signal});
   if(controller!==ac||ac.signal.aborted)return;
   proposals=proposals.map(x=>x.proposal.policy.node_id===selected?{...x,status:result}:x);
   notice=result.signed?'Backup approved. Wick is preparing the encrypted upload.':'Approved steps are saved. Waiting for Wick to finish setup.';
  }catch(e){if(controller===ac)notice=ac.signal.aborted?'Request cancelled. Any completed step is saved.':e?.message==='owner_reauth'?'Your owner session needs refreshing. Sign in again, then return here.':'Approval not confirmed. Refresh status before retrying.';}
  finally{if(controller===ac){controller=undefined;busy=false;void refresh(false);}}
 }
 async function resume(){
  if(!available||busy||!prepared||!status?.envelopeApproved||status?.signed)return;
  busy=true;notice='Resuming the approved setup…';
  try{
   const r=await fetch('/v1/owner/policy/resume',{method:'POST',credentials:'same-origin',redirect:'error',cache:'no-store',headers:{'content-type':'application/json'},body:JSON.stringify({kind:'setup',proposal:prepared.baseline})});
   if(!r.ok)throw Error('resume');
   const result=await r.json();proposals=proposals.map(x=>x.proposal.policy.node_id===selected?{...x,status:result}:x);
   notice=result.signed?'Backup approved. Wick is preparing the encrypted upload.':'Waiting for Wick; your completed approval is saved.';
  }catch{notice='Setup could not resume yet. Refresh status; if your session expired, sign in again.';}
  finally{busy=false;void refresh(false);}
 }
</script>
<section class="section card worker-guide" aria-labelledby="backup-owner-setup">
 <div class="infrastructure-heading"><h2 id="backup-owner-setup">Enable backup</h2><span class="badge" class:positive={available}>{status?.signed?'Approved':available?'Ready to approve':'Setup required'}</span></div>
 {#if !available}
  <p class="callout warning">The private backup service is not ready. No live data is being uploaded.</p>
 {:else}
  <p>Choose a paired device, then approve its encrypted R2 backup with your passkey. Wick handles the setup.</p>
  <label>Device <select bind:value={selected} disabled={busy} onchange={()=>{reviewed=false;notice='';}}><option value="">Choose paired device</option>{#each active as n}<option value={n.id}>{n.label} · {n.platform}</option>{/each}</select></label>
  {#if loading}<p role="status">Loading backup setup…</p>
  {:else if selected&&!prepared}<p class="hint">Waiting for the device to prepare its backup settings.</p>
  {:else if prepared}
   <dl class="infrastructure-details"><div><dt>Dataset</dt><dd>Entire database</dd></div><div><dt>Recovery</dt><dd>{prepared.baseline.trust.custody_mode==='same-node-local'?'Same device only':'Independent recovery'}</dd></div></dl>
   {#if prepared.baseline.trust.custody_mode==='same-node-local'}<p class="callout warning">If this device and its private keys are lost, the encrypted R2 backup cannot be recovered.</p>{/if}
   <details><summary>Technical details</summary><pre class="install-code">{JSON.stringify(prepared.baseline,null,2)}</pre></details>
   {#if status?.signed}<p class="callout" role="status">Approved. Wick will verify the recovery keys and start the encrypted backup. R2 usage will appear after upload.</p>
   {:else if status?.blocked}<p class="callout warning">Setup needs verification. Completed approvals are saved; do not repeat the passkey.</p>
   {:else if status?.envelopeApproved}
    <p class="callout" role="status">{status.scopeApproved?'Backup scope approved. Waiting for the encrypted recovery envelope.':'Recovery approved. Finishing backup scope.'} Completed approvals are saved.</p>
    <button type="button" class="primary" disabled={busy} onclick={resume}>{busy?'Resuming…':'Continue setup'}</button>
   {:else}
    <label><input type="checkbox" bind:checked={reviewed} disabled={busy}/> I approve this backup scope and understand the recovery option.</label>
    <button type="button" class="primary" disabled={!reviewed||busy} onclick={approve}>{busy?'Waiting for passkey…':'Enable backup'}</button>{#if busy}<button type="button" onclick={()=>controller?.abort()}>Cancel</button>{/if}
   {/if}
  {/if}
  <button type="button" disabled={busy||loading} onclick={()=>refresh(true)}>Refresh status</button>
 {/if}
 {#if notice}<p class="callout" role="status">{notice}</p>{/if}
</section>
