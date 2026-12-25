<script lang="ts">
  import {onMount} from 'svelte';
  import type {OwnerNode} from './owner-types.ts';
  import {approveOwnerPolicy} from './owner-policy-stepup.ts';
  import {requestJSON,withRequestTimeout} from './owner-client.ts';
  import {canonicalPhysicalOwnerProposal,physicalProposalDigest} from '../../sync/physical-owner-contract.ts';
  type Proposal=ReturnType<typeof canonicalPhysicalOwnerProposal>;
  type Status='unavailable'|'not-configured'|'awaiting-owner'|'pending'|'prepared'|'approved'|'scope-conflict';
  let {node,workspace}:{node:OwnerNode;workspace:string}=$props();
  let status=$state<Status|null>(null),proposal=$state<Proposal|null>(null),busy=$state(false),refreshing=$state(false),problem=$state('');
  let controller:AbortController|undefined;
  let timer:ReturnType<typeof setTimeout>|undefined;
  async function refresh(){
    if(busy||refreshing||!controller)return;
    refreshing=true;
    const active=controller;
    let notFound=false;
    try{
      // An unavailable feature must not turn into a stale actionable scope.
      // Keep the existing owner transport's bounds, Access and redirect checks.
      const request:typeof fetch=async(input,init)=>{
        const response=await fetch(input,init);
        if(response.status===404 && response.headers.get('content-type')?.split(';')[0].trim().toLowerCase()==='application/json')notFound=true;
        return response;
      };
      const view=await withRequestTimeout(active.signal,signal=>requestJSON('/v1/owner/policy/physical?node='+encodeURIComponent(node.id),signal,request));
      if(!view||Object.keys(view).length!==2||!Object.hasOwn(view,'proposal')||!['not-configured','awaiting-owner','pending','prepared','approved','scope-conflict'].includes(view.status))throw Error('status');
      const exact=view.proposal===null?null:canonicalPhysicalOwnerProposal(view.proposal,workspace);
      if((view.status==='not-configured')!==(exact===null)||exact&&exact.policy.source.node_id!==node.id)throw Error('status');
      if(active.signal.aborted)return;
      proposal=exact;status=view.status;problem='';
      if(status==='prepared'&&exact){
        const receipt=await withRequestTimeout(active.signal,signal=>requestJSON('/v1/owner/policy/resume',signal,fetch,true,{kind:'physical',proposal:exact}));
        if(!active.signal.aborted&&Object.keys(receipt).length===2&&receipt.status==='approved'&&receipt.proposalSHA256===await physicalProposalDigest(exact))status='approved';
      }
    }catch{
      if(!active.signal.aborted){
        proposal=null;status=notFound?'unavailable':null;
        problem=notFound?'':'Unable to check the approval. Retrying safely.';
      }
    }finally{refreshing=false;}
  }
  async function approve(){
    if(!proposal||status!=='awaiting-owner'||!controller||busy||refreshing)return;
    busy=true;problem='';
    try{await approveOwnerPolicy('physical',proposal,{signal:controller.signal});}
    catch{problem='Approval not completed. Check the current state before retrying.';}
    finally{busy=false;await refresh();}
  }
  onMount(()=>{
    controller=new AbortController();
    const poll=async()=>{await refresh();if(!controller?.signal.aborted)timer=setTimeout(poll,15000);};
    void poll();return()=>{controller?.abort();clearTimeout(timer);};
  });
</script>
<section class="physical">
  <div class="heading"><strong>Incremental database backup</strong><span>{status==='unavailable'?'Unavailable':status==='approved'?'Policy approved':status==='prepared'?'Installing approved policy':status==='pending'?'Approval in progress':status==='awaiting-owner'?'Approval required':status==='scope-conflict'?'Scope changed':status==='not-configured'?'Waiting for device':'Checking…'}</span></div>
  {#if status==='awaiting-owner' && proposal}
    <p>Approve the exact encrypted SQLite backup chain for {node.label}. This does not merge another device's database.</p>
    <details><summary>Review authorized scope</summary>
      <dl><dt>Baseline manifest</dt><dd>{proposal.policy.remote.baselineManifestSHA256}</dd><dt>Delta envelope</dt><dd>{proposal.policy.remote.deltaEnvelopeSHA256}</dd><dt>Key epoch</dt><dd>{proposal.policy.remote.chain.keyEpoch}</dd><dt>Expires</dt><dd>{new Date(proposal.policy.remote.expiresAt*1000).toLocaleString()}</dd><dt>Maximum encrypted batch</dt><dd>{Math.floor(proposal.policy.remote.maxCipherBytes/1024)} KiB</dd></dl>
    </details>
    <button type="button" onclick={approve} disabled={busy||refreshing}>{busy?'Waiting for passkey…':'Approve with passkey'}</button>
  {:else if status==='approved'}
    <p>The exact policy is approved. The device must import and validate it before incremental backup becomes ready.</p>
  {:else if status==='prepared'}
    <p>The signed policy is retained. Installation retries automatically without another passkey.</p>
  {:else if status==='scope-conflict'}
    <p>The proposed chain differs from the approved scope. It cannot replace the policy automatically.</p>
  {:else if status==='not-configured'}
    <p>Waiting for an eligible device with a verified baseline and a prepared delta key.</p>
  {/if}
  {#if problem}<p role="status">{problem}</p>{/if}
</section>
<style>
.physical{border:1px solid var(--line, #8885);border-radius:10px;padding:12px;display:grid;gap:8px;margin-block:10px}
.heading{display:flex;justify-content:space-between;gap:10px;flex-wrap:wrap}
.heading span,p{font-size:.85rem}p{margin:0}button{justify-self:start}dd{overflow-wrap:anywhere;margin:0 0 6px}dt{font-size:.8rem}summary{cursor:pointer}
</style>
