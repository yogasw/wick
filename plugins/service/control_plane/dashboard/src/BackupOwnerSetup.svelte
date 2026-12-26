<script lang="ts">
 import {onDestroy} from 'svelte';
 import {canAutoPoll,startActiveStatusPolling} from './status-polling.ts';
 import type { OwnerNode } from './owner-client.ts';
 import {approveOwnerPolicy} from './owner-policy-stepup.ts';
 import {prepareInitialBaselineProposal} from './baseline-setup.ts';
 let {nodes=[],workspaceId,deviceOrigin,available=false}: {nodes?:OwnerNode[];workspaceId:string;deviceOrigin:string;available?:boolean}=$props();
 let active=$derived(nodes.filter(n=>n.revokedAt===null||n.revokedAt===undefined));
 let selected=$state(''), proposals=$state([]), loading=$state(false), busy=$state(false), notice=$state(''), reviewed=$state(false);
 let current=$derived(proposals.find(p=>p.proposal?.policy?.node_id===selected));
 let prepared=$derived.by(()=>{try{return current?prepareInitialBaselineProposal(JSON.stringify(current.proposal),{workspaceId,nodeId:selected,deviceOrigin}):null}catch{return null}});
 let status=$derived(current?.status);
 let controller: AbortController|undefined, loadSeq=0, lastResume=0, autoResumePaused=false;
 let proposalKey=$derived(JSON.stringify(prepared?.baseline??null));
 $effect(()=>{proposalKey;reviewed=false;});

 $effect(()=>{if(!selected&&active.length===1)selected=active[0].id;});
 $effect(()=>{if(available&&workspaceId&&deviceOrigin)return startActiveStatusPolling(()=>refresh(false),()=>!busy&&!loading&&!autoResumePaused&&status?.approval==='active'&&!status.signed&&!status.blocked);});
 onDestroy(()=>{controller?.abort();loadSeq++});
 async function refresh(show:boolean){
  if(loading||busy)return;
  const run=++loadSeq;
  loading=true;
  try{
   const response=await fetch('/v1/owner/policy/setup',{credentials:'same-origin',redirect:'error',cache:'no-store'});
   if(!response.ok)throw Error('setup_unavailable');
   const result=await response.json();
   if(!Array.isArray(result.proposals)||result.proposals.length>16)throw Error('invalid_setup');
   if(run!==loadSeq)return;
   proposals=result.proposals;
   // Only advance an already recorded, exact passkey approval. Never
   // open a passkey prompt or renew an expired authorization on a timer.
   if(canAutoPoll()&&!autoResumePaused&&!busy&&status?.approval==='active'&&!status.signed&&!status.blocked&&Date.now()-lastResume>=60000){
    void resume();
   }
   return true;
  }catch{if(run===loadSeq)notice='Backup setup could not be loaded. Try Refresh status.';return false;}
  finally{if(run===loadSeq)loading=false;}
 }
 async function approve(){
  if(!available||busy||loading||!prepared||!reviewed||status?.signed||status?.blocked||!['none','expired'].includes(status?.approval)||!active.some(n=>n.id===selected))return;
  busy=true;loadSeq++;autoResumePaused=false;notice='Waiting for your passkey…';
  const ac=new AbortController();controller=ac;
  try{
   const result=await approveOwnerPolicy('setup',prepared.baseline,{signal:ac.signal});
   if(controller!==ac||ac.signal.aborted)return;
   proposals=proposals.map(x=>x.proposal.policy.node_id===selected?{...x,status:result}:x);
   notice=result.signed?'Policy signed. Waiting for the device to complete backup.':'Passkey approval saved. Continuing setup.';
  }catch(e){if(controller===ac)notice=ac.signal.aborted?'Request cancelled. Any completed step is saved.':e?.message==='owner_reauth'?'Your owner session needs refreshing. Sign in again, then return here.':'Approval not confirmed. Refresh status before retrying.';}
  finally{if(controller===ac){controller=undefined;busy=false;void refresh(false);}}
 }
 async function resume(){
  if(!available||busy||!prepared||status?.approval!=='active'||status?.signed||status?.blocked)return;
  busy=true;loadSeq++;loading=false;lastResume=Date.now();notice='Resuming the approved setup…';
  try{
   const r=await fetch('/v1/owner/policy/resume',{method:'POST',credentials:'same-origin',redirect:'error',cache:'no-store',headers:{'content-type':'application/json'},body:JSON.stringify({kind:'setup',proposal:prepared.baseline})});
   if(!r.ok){let code='';try{code=(await r.json()).error}catch{};throw Error(code==='owner_reauth'?'owner_reauth':'resume');}
   const result=await r.json();proposals=proposals.map(x=>x.proposal.policy.node_id===selected?{...x,status:result}:x);
   notice=result.signed?'Policy signed. Waiting for the device to complete backup.':'Waiting for the next setup step; your completed approval is saved.';
  }catch(e){autoResumePaused=true;notice=e?.message==='owner_reauth'?'Sign in again, then continue the saved approval.':'Setup could not resume yet. Check the device and try Continue setup.';}
  finally{busy=false;void refresh(false);}
 }
</script>
<section class="section card worker-guide" aria-labelledby="backup-owner-setup">
 <div class="infrastructure-heading"><h2 id="backup-owner-setup">Enable backup</h2><span class="badge" class:positive={available}>{status?.signed?'Policy signed':status?.blocked?'Blocked':status?.approval==='active'?'Setup in progress':status?.approval==='expired'?'Approval expired':prepared&&status?.approval==='none'?'Ready to approve':'Setup required'}</span></div>
 {#if !available}
  <p class="callout warning">The private backup service is not ready. No live data is being uploaded.</p>
 {:else}
  <p>Choose a paired device, then approve its encrypted R2 backup with your passkey. The device must finish the encrypted backup before it is verified.</p>
  <label>Device <select bind:value={selected} disabled={busy} onchange={()=>{reviewed=false;notice='';autoResumePaused=false;}}><option value="">Choose paired device</option>{#each active as n}<option value={n.id}>{n.label} · {n.platform}</option>{/each}</select></label>
  {#if loading}<p role="status">Loading backup setup…</p>
  {:else if selected&&!prepared}<p class="hint">Waiting for the device to prepare its backup settings.</p>
  {:else if prepared}
   <dl class="infrastructure-details"><div><dt>Dataset</dt><dd>Entire database</dd></div><div><dt>Recovery</dt><dd>{prepared.baseline.trust.custody_mode==='same-node-local'?'Same device only':'Independent recovery'}</dd></div></dl>
   {#if prepared.baseline.trust.custody_mode==='same-node-local'}<p class="callout warning">If this device and its private keys are lost, the encrypted R2 backup cannot be recovered.</p>{/if}
   <details><summary>Technical details</summary><pre class="install-code">{JSON.stringify(prepared.baseline,null,2)}</pre></details>
   {#if status?.signed}<p class="callout" role="status">Policy signed. The device must verify local custody, import the policy and complete the encrypted upload. A verified baseline receipt is required before backup is complete.</p>
   {:else if status?.blocked}<p class="callout warning">Setup needs verification. Completed approvals are saved; do not repeat the passkey.</p>
   {:else if status?.approval==='active'}
    <p class="callout" role="status">{status.scopeApproved?'Backup scope approved. Waiting for the device to publish the encrypted recovery envelope and the signer to finish.':status.envelopeApproved?'Recovery envelope approved. Finishing backup scope.':'Passkey approval recorded. Waiting for policy services.'} Completed approvals are saved.</p>
    <button type="button" class="primary" disabled={busy} onclick={()=>{autoResumePaused=false;void resume();}}>{busy?'Resuming…':'Continue setup'}</button>
   {:else}
    {#if status?.approval==='expired'}<p class="callout warning">The setup authorization expired. Approve this exact scope again to resume saved steps; existing keys and approvals are retained.</p>{/if}
    <label><input type="checkbox" bind:checked={reviewed} disabled={busy}/> I approve this backup scope and understand the recovery option.</label>
    <button type="button" class="primary" disabled={!reviewed||busy||!['none','expired'].includes(status?.approval)} onclick={approve}>{busy?'Waiting for passkey…':status?.approval==='expired'?'Renew approval':'Enable backup'}</button>{#if busy}<button type="button" onclick={()=>controller?.abort()}>Cancel</button>{/if}
   {/if}
  {/if}
  <button type="button" disabled={busy||loading} onclick={()=>{autoResumePaused=false;void refresh(true);}}>Refresh status</button>
 {/if}
 {#if notice}<p class="callout" role="status">{notice}</p>{/if}
</section>
