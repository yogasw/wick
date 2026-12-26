<script lang="ts">
 import {onMount} from 'svelte';
 import {startStatusPolling} from './status-polling.ts';
 import type { OwnerNode } from './owner-client.ts';
 import {mappingRecordSummary} from './owner-view.ts';
 import {approveOwnerPolicy} from './owner-policy-stepup.ts';
 let {nodes=[],workspaceId}: {nodes?:OwnerNode[];workspaceId:string}=$props();
 let candidates=$state([]),loading=$state(false),busy=$state(false),notice=$state(''),review=$state(null),checked=$state(false);
 let controller:AbortController|null=null;
 const label=(id:string)=>nodes.find(n=>n.id===id)?.label??id;
 async function refresh(quiet=false){
  if(loading||busy)return;loading=true;
  try{const r=await fetch('/v1/owner/policy/mappings',{credentials:'same-origin',redirect:'error',cache:'no-store'});if(!r.ok)throw Error('unavailable');const x=await r.json();
   if(!Array.isArray(x.candidates)||x.candidates.length>64||x.candidates.some(c=>c.proposal?.approval?.workspace!==workspaceId||!Array.isArray(c.proposal.approval.recordKeys)))throw Error('invalid_mapping_candidates');
   candidates=x.candidates;if(!quiet)notice='';return true;
  }catch{if(!quiet)notice='Unable to check pending setup. Try refreshing.';return false;}finally{loading=false;}
 }
 async function approve(){
  if(!review||!checked||busy)return;busy=true;notice='';controller=new AbortController();
  try{await approveOwnerPolicy('logical-mapping',review.proposal,{signal:controller.signal});notice='Mapping approved. Wick will retrieve its signed setup automatically. This does not mean sync has completed.';review=null;checked=false;}
  catch(e){notice=e?.message==='owner_reauth'?'Your Gate owner session could not be verified. Reopen Gate and retry.':controller.signal.aborted?'Approval cancelled. You can retry.':'Approval unavailable or cancelled. Refresh status before retrying.';}
  finally{busy=false;controller=null;await refresh(true);}
 }
 onMount(()=>{const stop=startStatusPolling(()=>refresh(true),()=>60_000,()=>!review&&!busy);return()=>{stop();controller?.abort();};});
</script>
<section class="card" aria-label="Join sync approval" aria-busy={loading||busy}>
 <h2>Join / combine setup</h2>
 <p>Wick prepares its private mapping locally. Gate receives only public key pins and approved record IDs. Approve each exact device mapping once with your existing passkey.</p>
 {#if loading&&!candidates.length}<p role="status">Checking connected devices…</p>{:else if !candidates.length}<p role="status">No pending device mapping. Waiting for Wick to prepare its setup.</p>{/if}
 {#each candidates as item (item.proposal.approval.node)}
  <div class="data-row">
   <strong>{label(item.proposal.approval.node)}</strong>
   <p>{item.proposal.approval.recordKeys.length} records · Waiting for approval</p>
   <dl class="facts" aria-label="Proposed dataset scope">
    {#each mappingRecordSummary(item.proposal.approval.recordKeys) as scope (scope.dataset)}
     <div><dt>{scope.dataset}</dt><dd>{scope.records} proposed</dd></div>
    {/each}
   </dl>
   <p class="muted">Data match: Not verified. These are proposed records, not transferred records.</p>
   <button type="button" disabled={busy} onclick={()=>{review=item;checked=false}}>Review scope</button>
  </div>
 {/each}
 {#if review}
  {@const scopes = mappingRecordSummary(review.proposal.approval.recordKeys)}
  <div class="callout">
   <h3>Approve {label(review.proposal.approval.node)}</h3>
   <p>Workspace: {review.proposal.approval.workspace}. This grants the listed records only.</p>
   {#if scopes.some(scope => scope.dataset === 'connector-definition')}
    <p>Reviewed custom HTTP connector definitions are imported disabled.</p>
   {/if}
   {#if scopes.some(scope => scope.dataset === 'connector-setting')}
    <p>Approved connector settings may include reviewed portable credentials, such as API tokens. They are encrypted for the approved devices and never displayed here.</p>
   {/if}
   <p>OAuth accounts require a fresh sign-in on each device. Refresh tokens, sessions, device-local secrets and access controls stay local. Full database restore is not included.</p>
   <ul>{#each review.proposal.approval.recordKeys as key}<li>{key.dataset}: <code>{key.id}</code></li>{/each}</ul>
   <label><input type="checkbox" bind:checked disabled={busy}> I approve this exact device and record scope.</label>
   <div class="actions"><button type="button" class="primary" disabled={!checked||busy} onclick={approve}>{busy?'Waiting for passkey…':'Approve setup'}</button><button type="button" onclick={()=>{if(busy)controller?.abort();else review=null;}}>Cancel</button></div>
  </div>
 {/if}
 <button type="button" disabled={loading||busy} onclick={()=>void refresh()}>Refresh status</button>
 {#if notice}<p role="status">{notice}</p>{/if}
</section>
