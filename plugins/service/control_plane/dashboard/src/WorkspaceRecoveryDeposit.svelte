<script lang="ts">
  import {onMount} from 'svelte';
  import {startActiveStatusPolling} from './status-polling.ts';
  import {readOwnerWorkspaceRecoveryDeposit} from './owner-client.ts';
  import type {WorkspaceRecoveryDepositView} from './owner-client.ts';
  import {approveOwnerPolicy} from './owner-policy-stepup.ts';
  import type {OwnerNode} from './owner-types.ts';

  let {node, workspace, canWrite, onStatus}: {node: OwnerNode; workspace: string; canWrite: boolean; onStatus?:(status:WorkspaceRecoveryDepositView["status"]|null)=>void} = $props();
  let view = $state<WorkspaceRecoveryDepositView | null>(null);
  let busy = $state(false);
  let refreshing = $state(false);
  let notice = $state('');
  let controller: AbortController | undefined;
  let mounted = false;

  const labels = {
    ready: 'Approval pending',
    approved: 'Approved · waiting for device upload',
    'awaiting-replica': 'Replica not verified yet',
    verified: 'Encrypted R2 recovery verified',
    blocked: 'Blocked · source or storage not ready',
    'original-not-mirrored': 'Original recovery copy not verified in R2',
    'not-configured': 'No recovery proposal',
  };
  const shortHash = (hash: string) => hash.slice(0, 12) + '…' + hash.slice(-8);

  async function refresh(quiet = false) {
    if (!mounted || busy || refreshing || node.revokedAt !== null) return;
    const current = new AbortController();
    controller = current;
    refreshing = true;
    if (!quiet) notice = 'Checking R2 recovery…';
    try {
      const result = await readOwnerWorkspaceRecoveryDeposit(node.id, workspace, {signal: current.signal});
      if (!mounted || current.signal.aborted) return;
      view = result;
      onStatus?.(result.status);
      if (!quiet) notice = '';return true;
    } catch {
      if (mounted && !current.signal.aborted) {
        view = null;
        onStatus?.(null);
        notice = 'Recovery status unavailable. Recheck before approving.';
      }
      return false;
    } finally {
      if (controller === current) refreshing = false;
    }
  }

  async function approve() {
    if (!mounted || !canWrite || busy || refreshing || view?.status !== 'ready' ||
      !view.proposal || node.revokedAt !== null) return;
    const proposal = view.proposal;
    const current = new AbortController();
    controller = current;
    busy = true;
    notice = 'Waiting for your passkey…';
    try {
      await approveOwnerPolicy('envelope', proposal, {signal: current.signal});
      if (mounted && !current.signal.aborted) notice = 'Approval receipt confirmed. Waiting for verified R2 recovery.';
    } catch {
      if (mounted) notice = current.signal.aborted
        ? 'Approval cancelled. Recheck before trying again.'
        : 'Approval not confirmed. Recheck before trying again.';
    } finally {
      if (mounted && controller === current) {
        busy = false;
        await refresh(true);
      }
    }
  }

  onMount(() => {
    mounted = true;
    const stop = startActiveStatusPolling(()=>refresh(true),()=>!busy&&!refreshing&&!!view&&['approved','awaiting-replica'].includes(view.status));
    return () => {
      mounted = false;
      stop();
      controller?.abort();
    };
  });
</script>

<section class="status-box" id={'recovery:'+node.id} tabindex="-1" aria-label={'R2 workspace recovery · ' + node.label} aria-busy={busy || refreshing}>
  <div class="actions recovery-heading">
    <strong>R2 workspace recovery</strong>
    <span class="badge" class:positive={view?.status === 'verified'} class:caution={view?.status === 'blocked' || view?.status === 'ready' || view?.status === 'original-not-mirrored'}>
      {view ? labels[view.status] : 'Not checked'}
    </span>
  </div>
  {#if view?.proposal}
    {@const scope = view.proposal.scope}
    <small>{scope.dataset} · snapshot key <code>{scope.keyId}</code> · epoch {scope.keyEpoch}</small>
    <small>Workspace KMS <code>{shortHash(scope.recoveryFingerprint)}</code></small>
    <small>Encrypted envelope <code>{shortHash(scope.envelopeSHA256)}</code></small>
    <details>
      <summary>Recovery fingerprints</summary>
      <dl>
        <dt>Source device</dt><dd><code>{scope.sender}</code></dd>
        <dt>Workspace KMS SHA-256</dt><dd><code>{scope.recoveryFingerprint}</code></dd>
        <dt>Encrypted envelope SHA-256</dt><dd><code>{scope.envelopeSHA256}</code></dd>
      </dl>
      <p class="hint">Approve this exact encrypted recovery envelope only. Existing backup ciphertext and local keys remain unchanged. Device upload and R2 verification are separate.</p>
    </details>
    {#if canWrite && view.status === 'ready'}
      <button type="button" class="primary" disabled={busy || refreshing} onclick={approve}>Approve R2 recovery with passkey</button>
    {/if}
  {/if}
  <div class="actions">
    <button type="button" onclick={() => void refresh()} disabled={busy || refreshing}>Recheck recovery</button>
    {#if busy}<button type="button" onclick={() => controller?.abort()}>Cancel passkey</button>{/if}
  </div>
  {#if notice}<p role="status">{notice}</p>{/if}
</section>

<style>
  .status-box { display:grid; gap:8px; margin-bottom:12px; padding:12px; border:1px solid var(--line); border-radius:8px; min-width:0; }
  .actions { margin:0; display:flex; gap:8px; flex-wrap:wrap; align-items:center; }
  .recovery-heading { justify-content:space-between; }
  dl { display:grid; gap:4px; margin:8px 0; }
  dd { margin:0 0 8px; overflow-wrap:anywhere; }
  code { overflow-wrap:anywhere; font-size:.8em; }
</style>
