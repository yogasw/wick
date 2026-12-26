<script lang="ts">
  import { rebaselineObservedLabel, rebaselineWindowEnded } from './rebaseline-status.ts';
  import type { RebaselineStatus } from './rebaseline-status.ts';
  let {
    status,
    sourceLabel,
    validatorLabel,
    fresh,
    peerVerified,
    now,
    canApprove = false,
    pending = false,
    notice = '',
    onApprove,
    onRefresh
  }: {
    status: RebaselineStatus;
    sourceLabel: string;
    validatorLabel: string;
    fresh: boolean;
    peerVerified: boolean;
    now: number;
    canApprove?: boolean;
    pending?: boolean;
    notice?: string;
    onApprove?: () => void;
    onRefresh?: () => void;
  } = $props();
  const short = (s: string) => (s.length > 28 ? s.slice(0, 14) + '…' + s.slice(-8) : s);
  const localTime = (sec: number) => new Date(sec * 1000).toLocaleString();
  const size = (n: number) =>
    n === 0
      ? '0 B'
      : n < 1024
        ? Math.round(n) + ' B'
        : n < 1024 * 1024
          ? (n / 1024).toFixed(1) + ' KiB'
          : (n / (1024 * 1024)).toFixed(1) + ' MiB';
  let current = $derived(fresh && peerVerified);
  let windowEnded = $derived(rebaselineWindowEnded(status, now));
  let progress = $derived(status.progress);
  let percent = $derived(
    progress
      ? Math.min(100, Math.round((progress.verifiedBytes / progress.totalBytes) * 1000) / 10)
      : 0
  );
</script>

<section
  class="callout"
  id={'rebaseline:' + (status.role === 'source' ? status.sourceNode : status.validatorNode)}
  tabindex="-1"
  aria-label="Rebaseline status"
>
  <strong>{status.role === 'source' ? 'Rebaseline' : 'Detached validation'}</strong>
  <p>
    {sourceLabel} → {validatorLabel} · {status.role === 'source'
      ? 'Source'
      : 'Independent validator · read only'}
  </p>
  <p>
    <span
      class="pill"
      class:warning={!current ||
        windowEnded ||
        status.status === 'blocked' ||
        status.status === 'expired' ||
        status.status === 'awaiting-owner'}
    >
      {current ? rebaselineObservedLabel(status, now) : 'Status unavailable · refresh'}
    </span>
  </p>
  {#if status.status !== 'active'}
    <small
      >{current ? 'Approval window' : 'Last observed approval window'}
      {status.expiresAt * 1000 <= now || status.status === 'expired' ? 'expired' : 'ends'}
      {localTime(status.expiresAt)}.</small
    >
    {#if status.expiresAt * 1000 <= now || status.status === 'expired'}
      <small
        >No new transfer or approval is authorized after this deadline. The existing verified backup
        is retained.</small
      >
    {/if}
  {/if}
  {#if !current}
    <small>Fresh matching status from both devices is required before approval.</small>
  {:else}
    <dl class="facts">
      <div>
        <dt>Current chain</dt>
        <dd>
          Generation {status.prior.headGeneration} · key epoch {status.prior.baselineKeyEpoch}
        </dd>
      </div>
      <div>
        <dt>{status.committed ? 'Verified snapshot' : 'Planned snapshot'}</dt>
        <dd>
          <code title={status.target.snapshotId}>{short(status.target.snapshotId)}</code><small
            >Generation 1 · key epoch {status.target.keyEpoch} · policy epoch {status.target
              .policyEpoch}</small
          >
        </dd>
      </div>
      {#if status.schemaTransition}
        <div>
          <dt>Schema transition</dt>
          <dd>
            <code title={status.schemaTransition.prior}>{short(status.schemaTransition.prior)}</code>
            → <code title={status.schemaTransition.target}>{short(status.schemaTransition.target)}</code>
            <small>Independent validation must match the approved target schema.</small>
          </dd>
        </div>
      {/if}
      {#if status.committed}
        <div>
          <dt>R2 manifest</dt>
          <dd>
            <code title={status.committed.manifestSHA256}
              >{short(status.committed.manifestSHA256)}</code
            >
          </dd>
        </div>
        <div>
          <dt>Signed receipt</dt>
          <dd>
            <code title={status.committed.receiptSHA256}
              >{short(status.committed.receiptSHA256)}</code
            >
          </dd>
        </div>
      {/if}
      {#if status.committed?.validatedAt}
        <div>
          <dt>Detached validation</dt>
          <dd>
            Verified · no live install<small>{localTime(status.committed.validatedAt)}</small>
          </dd>
        </div>
      {/if}
      {#if status.committed?.activatedAt}
        <div>
          <dt>Activation receipt</dt>
          <dd>
            {localTime(status.committed.activatedAt)}<small
              >{status.status === 'active'
                ? 'Activation verified'
                : 'Current activation status is not verified'}</small
            >
          </dd>
        </div>
      {/if}
    </dl>
    {#if progress}
      <label
        >Verified ciphertext <progress value={progress.verifiedBytes} max={progress.totalBytes}
        ></progress></label
      >
      <small
        >{percent}% · {progress.verifiedChunks}/{progress.totalChunks} chunks · {size(
          progress.verifiedBytes
        )} / {size(progress.totalBytes)}<br />Checked {localTime(progress.checkedAt)}</small
      >
    {/if}
    {#if status.status === 'awaiting-owner' && status.role === 'source' && !windowEnded}
      <p>
        One passkey approves the new encrypted snapshot, independent detached validation and
        activation. Existing approved Join reads are separate.
      </p>
    {:else if status.role === 'validator'}
      <small
        >This device verifies staged encrypted data only. Its live database is not replaced and no
        owner approval is requested here.</small
      >
    {/if}
  {/if}
  {#if notice}<p role="status">{notice}</p>{/if}
  {#if canApprove && current && !windowEnded && status.role === 'source' && status.status === 'awaiting-owner'}
    <button type="button" class="device-approval-action" disabled={pending} onclick={onApprove}>
      <i class="approval-dot" aria-hidden="true"></i>{pending
        ? 'Waiting for passkey…'
        : 'Approve rebaseline'}
    </button>
  {:else if !current || notice || status.status !== 'active'}
    <button type="button" disabled={pending} onclick={onRefresh}>Refresh status</button>
  {/if}
</section>

<style>
  progress {
    display: block;
    width: 100%;
    height: 0.6rem;
    margin: 0.35rem 0;
  }
  .facts code {
    overflow-wrap: anywhere;
  }
  .callout > button {
    margin-top: 0.5rem;
  }
</style>
