<script lang="ts">
  import {onMount} from 'svelte';
  import type {OwnerNode} from './owner-types.ts';
  import {readOwnerKMSRegistration} from './owner-client.ts';
  import type {RegistrationView} from './owner-client.ts';
  import {approveOwnerPolicy} from './owner-policy-stepup.ts';

  let {nodes,workspace,canWrite}: {nodes:OwnerNode[];workspace:string;canWrite:boolean}=$props();
  type Registered = NonNullable<RegistrationView['registration']>;
  let activeNodes=$derived(nodes.filter(node=>node.revokedAt===null));
  let selected=$state('');
  let view=$state<RegistrationView|null>(null);
  let candidate=$derived(view?.candidate);
  let registered=$derived(view?.registration);
  let status=$state('Choose a paired device to check KMS registration.');
  let busy=$state(false);
  let refreshing=$state(false);
  let controller:AbortController|undefined;

  async function refresh(quiet=false){
    if(busy||refreshing||!selected)return;
    const current=new AbortController();
    controller=current;
    refreshing=true;
    if(!quiet)status='Checking workspace KMS…';
    const node=selected;
    try{
      const result=await readOwnerKMSRegistration(node,workspace,{signal:current.signal});
      if(current.signal.aborted||selected!==node)return;
      view=result;
      if(!quiet)status=result.candidate?'Review the exact encrypted bundle before approving.':result.registration?
        'Registered with the workspace KMS. Boot and data match are separate checks.':'No pending encrypted bundle or approved registration for this device.';
    }catch{
      view=null;
      if(!current.signal.aborted)status='Registration status unavailable. Recheck to try again.';
    }finally{
      if(controller===current)refreshing=false;
    }
  }

  async function confirm(kind:'kms-register'|'kms-unlock'|'kms-manual',proposal:unknown,message:string){
    if(!canWrite||busy||refreshing)return;
    const current=new AbortController();
    controller=current;
    busy=true;
    status='Waiting for owner passkey…';
    try{
      await approveOwnerPolicy(kind,proposal,{signal:current.signal});
      if(!current.signal.aborted)status=message;
    }catch{
      status=current.signal.aborted?'Approval cancelled. Recheck status before retrying.':'Approval not confirmed. Recheck status before retrying.';
    }finally{
      if(controller===current){busy=false;await refresh(true);}
    }
  }
  function setMode(scope:Registered['scopes'][number],mode:'manual'|'auto'){
    if(!registered)return;
    const proposal={workspace,node:selected,scope:scope.scope,recipient:registered.recipient,
      bundle:scope.bundle,generation:registered.generation,keyId:scope.keyId,keyEpoch:scope.keyEpoch,mode,
      expiresAt:mode==='auto'?Date.now()+24*60*60_000:null,expectedRevision:scope.revision};
    void confirm('kms-unlock',proposal,mode==='auto'?'Trusted-device auto-approval enabled for up to 24 hours.':'Manual passkey approval required for subsequent unlocks.');
  }
  function checkDevice(){
    view=null;
    void refresh();
  }
  const scopeLabel=(scope:string)=>scope==='core'?'Wick core':'Secure Exchange';

  onMount(()=>{
    if(activeNodes.length){selected=activeNodes[0].id;void refresh();}
    const timer=setInterval(()=>void refresh(true),5000);
    return ()=>{clearInterval(timer);controller?.abort();};
  });
</script>

<section class="kms-registration" aria-label="Workspace KMS registration" aria-busy={busy||refreshing}>
  <strong>Workspace KMS registration</strong>
  <p class="hint">Approve only encrypted bundles prepared by a paired Wick device. Registration does not migrate or unlock its live database.</p>
  <div class="actions">
    <label>
      Paired device
      <select bind:value={selected} onchange={checkDevice} disabled={busy||refreshing}>
        <option value="">Choose a device</option>
        {#each activeNodes as node (node.id)}
          <option value={node.id}>{node.label}</option>
        {/each}
      </select>
    </label>
    <button type="button" onclick={checkDevice} disabled={busy||refreshing||!selected}>Recheck</button>
  </div>
  <p role="status">{status}</p>
  {#if registered}
    <div class="status-box">
      <strong>Registered keys · generation {registered.generation}</strong>
      {#each registered.scopes as scope (scope.scope)}
        <dl>
          <dt>{scopeLabel(scope.scope)}</dt>
          <dd><code>sha256:{scope.keyId}</code> · epoch {scope.keyEpoch}</dd>
          <dt>Restart unlock policy</dt>
          <dd>{scope.mode==='auto'?'Auto-approve trusted device':'Manual passkey'}
            {#if scope.expiresAt}<small>Until {new Date(scope.expiresAt).toLocaleString()} · {scope.remainingUses} releases remaining</small>{/if}
          </dd>
        </dl>
        {#if canWrite}
          <div class="actions">
            <button type="button" disabled={busy||refreshing||scope.mode==='auto'} onclick={()=>setMode(scope,'auto')}>Auto-approve for 24h</button>
            <button type="button" disabled={busy||refreshing||scope.mode==='manual'} onclick={()=>setMode(scope,'manual')}>Require passkey</button>
          </div>
        {/if}
      {/each}
      {#each registered.pending as pending (pending.proposal.id)}
        <div class="status-box">
          <strong>{scopeLabel(pending.proposal.scope)} unlock requested</strong>
          <p>Expires {new Date(pending.expiresAt).toLocaleTimeString()}. Session <code>{pending.proposal.session.slice(0,12)}…</code></p>
          {#if canWrite}
            <div class="actions">
              <button class="primary" type="button" onclick={()=>confirm('kms-manual',pending.proposal,'Exact unlock request approved.')} disabled={busy||refreshing}>Approve unlock</button>
              <button type="button" onclick={()=>confirm('kms-manual',{...pending.proposal,decision:'denied'},'Unlock denied.')} disabled={busy||refreshing}>Deny</button>
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
  {#if candidate}
    <div class="status-box">
      <strong>Pending encrypted registration</strong>
      <dl>
        <dt>Workspace KMS SHA-256</dt><dd><code>{candidate.proposal.keyId}</code></dd>
        <dt>Key epoch</dt><dd>{candidate.proposal.keyEpoch}</dd>
        <dt>Device fingerprint</dt><dd><code>{candidate.proposal.recipient}</code></dd>
        {#each Object.entries(candidate.proposal.bundles) as [scope,digest]}
          <dt>{scopeLabel(scope)} encrypted bundle</dt><dd><code>{digest}</code></dd>
        {/each}
      </dl>
      {#if canWrite}
        <button class="primary" type="button" onclick={()=>confirm('kms-register',candidate?.proposal,'Registration approved. Remote boot and sync are not yet verified.')} disabled={busy||refreshing}>Approve with passkey</button>
      {/if}
    </div>
  {/if}
  {#if busy}<button type="button" onclick={()=>controller?.abort()}>Cancel passkey</button>{/if}
</section>

<style>
  .kms-registration,.status-box{display:grid;gap:12px;margin-top:16px}
  .status-box{padding:12px;border:1px solid var(--line);border-radius:8px}
  .actions{display:flex;align-items:end;gap:8px;flex-wrap:wrap}
  label{display:grid;gap:4px;flex:1;min-width:160px}
  select{font:inherit;padding:8px;border:1px solid var(--line);border-radius:8px;background:var(--panel);color:inherit}
  dl{display:grid;gap:4px;margin:0}
  dt{font-weight:600}
  dd{margin:0 0 8px;overflow-wrap:anywhere}
  code{overflow-wrap:anywhere;font-size:.8em}
  small{display:block}
  p{margin:0}
</style>
