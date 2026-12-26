<script lang="ts">
  import {onMount} from 'svelte';
  import {startActiveStatusPolling} from './status-polling.ts';
  import type {OwnerNode} from './owner-types.ts';
  import {readOwnerKMSRegistration} from './owner-client.ts';
  import type {RegistrationView} from './owner-client.ts';
  import {approveOwnerPolicy} from './owner-policy-stepup.ts';

  let {
    node, workspace, canWrite, remoteRelease, onStatus,
  }: {
    node: OwnerNode;
    workspace: string;
    canWrite: boolean;
    remoteRelease: boolean;
    onStatus?: (view: RegistrationView | null) => void;
  } = $props();
  type Registered = NonNullable<RegistrationView['registration']>;
  let view=$state<RegistrationView|null>(null);
  let candidate = $derived(view?.candidate);
  let registered = $derived(view?.registration);
  let keyId = $derived(candidate?.proposal.keyId ?? registered?.scopes[0]?.keyId);
  let registrationLabel = $derived(candidate ? 'Registration pending' : registered ? 'Registered' : view ? 'Not registered' : 'Not checked');
  let pendingCount = $derived(registered?.pending.length ?? 0);
  let unlockLabel = $derived(!view ? 'Unlock status unchecked' : !registered ? 'No registered key' : pendingCount ? pendingCount + ' unlock pending' : 'No unlock pending');
  let status=$state('Checking workspace KMS…');
  let busy=$state(false);
  let refreshing=$state(false);
  let controller: AbortController | undefined;
  let mounted = false;

  async function refresh(quiet=false){
    if (!mounted || busy || refreshing || node.revokedAt !== null) return;
    const current=new AbortController();
    controller=current;
    refreshing=true;
    if (!quiet) status = 'Checking workspace KMS…';
    const deviceId = node.id;
    try{
      const result=await readOwnerKMSRegistration(deviceId,workspace,{signal:current.signal});
      if (!mounted || current.signal.aborted || node.id !== deviceId) return;
      view = result;
      onStatus?.(result);
      if (!quiet) status = '';return true;
    }catch{
      if (mounted && !current.signal.aborted) {
        view = null;
        onStatus?.(null);
        status = 'Registration status unavailable. Recheck to try again.';
      }
      return false;
    }finally{
      if(controller===current)refreshing=false;
    }
  }

  async function confirm(kind:'kms-register'|'kms-unlock'|'kms-manual',proposal:unknown,message:string){
    if (!mounted || !canWrite || busy || refreshing || node.revokedAt !== null) return;
    const current=new AbortController();
    controller=current;
    busy=true;
    status='Waiting for owner passkey…';
    try{
      await approveOwnerPolicy(kind,proposal,{signal:current.signal});
      if(!current.signal.aborted)status=message;
    }catch{
      if (mounted) {
        status = current.signal.aborted
          ? 'Approval cancelled. Recheck status before retrying.'
          : 'Approval not confirmed. Recheck status before retrying.';
      }
    }finally{
      if (mounted && controller === current) {
        busy = false;
        await refresh(true);
      }
    }
  }
  function setMode(scope:Registered['scopes'][number],mode:'manual'|'auto'){
    if(!registered)return;
    const proposal={workspace,node:node.id,scope:scope.scope,recipient:registered.recipient,
      bundle:scope.bundle,generation:registered.generation,keyId:scope.keyId,keyEpoch:scope.keyEpoch,mode,
      expiresAt:mode==='auto'?Date.now()+24*60*60_000:null,expectedRevision:scope.revision};
    void confirm('kms-unlock',proposal,mode==='auto'?'Trusted-device auto-approval enabled for up to 24 hours.':'Manual passkey approval required for subsequent unlocks.');
  }
  function checkDevice(){
    view=null;
    void refresh();
  }
  const scopeLabel = (scope: string) => scope === 'core' ? 'Wick core' : 'Secure Exchange';
  const shortHash = (value: string) => value.slice(0, 12) + '…' + value.slice(-8);

  onMount(()=>{
    mounted = true;
    const stop = startActiveStatusPolling(()=>refresh(true),()=>false);
    return () => {
      mounted = false;
      stop();
      controller?.abort();
    };
  });
</script>

<section class="kms-registration" aria-label={'Workspace RKMS · ' + node.label} aria-busy={busy || refreshing}>
  <div class="actions registration-heading">
    <span class="badge" class:positive={registered && !candidate} class:caution={candidate || !registered}>{registrationLabel}</span>
    <span class="badge" class:caution={pendingCount > 0}>{unlockLabel}</span>
    <button type="button" onclick={checkDevice} disabled={busy || refreshing}>Recheck KMS</button>
  </div>
  {#if keyId}<small>Workspace KMS <code>{shortHash(keyId)}</code></small>{/if}
  <small>{remoteRelease ? 'Unlock route configured · boot not verified' : 'Remote unlock not enabled'}</small>
  <small>Data match: {node.logicalJoins?.length ? 'See Join details below' : 'Not verified'}</small>
  {#if status}<p role="status">{status}</p>{/if}
  {#if candidate}
    <div class="status-box">
      <div class="actions registration-heading">
        <strong>Registration pending</strong>
        <small>Until {new Date(candidate.expiresAt).toLocaleTimeString()}</small>
      </div>
      <small>Review the encrypted scope: {Object.keys(candidate.proposal.bundles).map(scopeLabel).join(', ')}</small>
      <details>
        <summary>Registration fingerprints &amp; epoch</summary>
        <dl>
          <dt>Workspace KMS SHA-256</dt><dd><code>{candidate.proposal.keyId}</code></dd>
          <dt>Key epoch</dt><dd>{candidate.proposal.keyEpoch}</dd>
          <dt>Device fingerprint</dt><dd><code>{candidate.proposal.recipient}</code></dd>
          {#each Object.entries(candidate.proposal.bundles) as [scope,digest]}
            <dt>{scopeLabel(scope)} encrypted bundle SHA-256</dt><dd><code>{digest}</code></dd>
          {/each}
        </dl>
      </details>
      {#if canWrite}
        <button class="primary" type="button" onclick={() => confirm('kms-register', candidate?.proposal, 'Registration approved. Boot not yet verified.')} disabled={busy || refreshing}>Approve registration with passkey</button>
      {/if}
    </div>
  {/if}
  {#if registered}
    <div class="status-box">
      <strong>Registered keys · generation {registered.generation}</strong>
      {#each registered.scopes as scope (scope.scope)}
        <div class="actions registration-heading">
          <strong>{scopeLabel(scope.scope)}</strong>
          <span class="badge">{scope.mode === 'auto' ? 'Auto-approve trusted device' : 'Manual passkey'}</span>
        </div>
        {#if scope.expiresAt}<small>Until {new Date(scope.expiresAt).toLocaleString()} · {scope.remainingUses} releases remaining</small>{/if}
        {#if canWrite}
          <div class="actions">
            <button type="button" disabled={busy || refreshing || scope.mode === 'auto'} onclick={() => setMode(scope, 'auto')}>Auto-approve for 24h</button>
            <button type="button" disabled={busy || refreshing || scope.mode === 'manual'} onclick={() => setMode(scope, 'manual')}>Require passkey</button>
          </div>
        {/if}
        <details>
          <summary>{scopeLabel(scope.scope)} key fingerprint &amp; epoch</summary>
          <dl>
            <dt>Workspace KMS SHA-256</dt><dd><code>{scope.keyId}</code></dd>
            <dt>Key epoch</dt><dd>{scope.keyEpoch}</dd>
            <dt>Encrypted bundle SHA-256</dt><dd><code>{scope.bundle}</code></dd>
          </dl>
        </details>
      {/each}
      {#if registered.pending.length === 0}
        <small>No pending unlock requests.</small>
      {/if}
      {#each registered.pending as pending (pending.proposal.id)}
        <div class="status-box">
          <div class="actions registration-heading">
            <strong>{scopeLabel(pending.proposal.scope)} unlock requested</strong>
            <small>Until {new Date(pending.expiresAt).toLocaleTimeString()}</small>
          </div>
          <small>Session <code>{shortHash(pending.proposal.session)}</code></small>
          {#if canWrite}
            <div class="actions">
              <button class="primary" type="button" onclick={() => confirm('kms-manual', pending.proposal, 'Exact unlock request approved.')} disabled={busy || refreshing}>Approve unlock with passkey</button>
              <button type="button" onclick={() => confirm('kms-manual', {...pending.proposal, decision:'denied'}, 'Unlock denied.')} disabled={busy || refreshing}>Deny</button>
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
  {#if busy}<button type="button" onclick={() => controller?.abort()}>Cancel passkey</button>{/if}
  <details>
    <summary>About RKMS and local keys</summary>
    <p class="hint">Registration and startup unlock are separate approvals. Registration does not replace local keys or verify data match. Remote unlock is required only when Wick is configured for workspace RKMS. Auto-approval is limited by time and release count.</p>
  </details>
</section>

<style>
  .kms-registration,.status-box{display:grid;gap:12px;margin-top:16px}
  .status-box{padding:12px;border:1px solid var(--line);border-radius:8px;min-width:0}
  .actions{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
  .registration-heading{justify-content:space-between}
  dl{display:grid;gap:4px;margin:8px 0 0}
  dt{font-weight:600}
  dd{margin:0 0 8px;overflow-wrap:anywhere}
  code{overflow-wrap:anywhere;font-size:.8em}
  small{display:block}
  p{margin:0}
</style>
