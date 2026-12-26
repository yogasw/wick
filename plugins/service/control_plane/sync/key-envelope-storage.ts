// Shared private immutable ciphertext replica implementation. No HTTP handler,
// no raw keys, no caller object path. Staged rebaseline requires the independent
// signed/current approval-scoped committed capability; never the legacy tuple.
import { readBoundedCiphertext } from './bounded-chunk.ts';
import {
  parseEnvelopeScope,
  envelopeReplicaRef,
  validEnvelopeBytes,
  KEY_ENVELOPE_MIN,
  KEY_ENVELOPE_LIMIT
} from './key-envelope-registry.ts';
import type { EnvelopeScope } from './key-envelope-registry.ts';

type ReplicaBucket = Pick<R2Bucket, 'put' | 'get'>;
type Committed = (scope: EnvelopeScope) => Promise<boolean>;
const denied = () => Error('key_envelope_replica_denied');

export function createPrivateEnvelopeReplica(
  immutable: ReplicaBucket,
  committed: Committed,
  writable: Committed
) {
  async function requireCommitted(scope: EnvelopeScope) {
    if ((await committed(scope)) !== true) throw denied();
  }
  async function verify(raw: unknown) {
    const scope = parseEnvelopeScope(raw);
    await requireCommitted(scope);
    const ref = await envelopeReplicaRef(scope),
      object = await immutable.get(ref);
    if (!object) return false;
    if (
      object.key !== ref ||
      !Number.isSafeInteger(object.size) ||
      object.size < KEY_ENVELOPE_MIN ||
      object.size > KEY_ENVELOPE_LIMIT ||
      object.customMetadata?.format !== 'wick-key-envelope-v1' ||
      object.customMetadata?.digest !== scope.envelopeSHA256
    ) {
      await object.body.cancel().catch(() => {});
      throw Error('key_envelope_replica_metadata');
    }
    await readBoundedCiphertext(object.body, object.size, scope.envelopeSHA256);
    // A revoked/rotated policy while provider I/O was pending must not
    // become positive replica evidence. A conditional write may leave inert
    // ciphertext; only this exact fresh readback is authoritative.
    await requireCommitted(scope);
    return true;
  }
  async function mirror(raw: unknown, body: Uint8Array) {
    const scope = parseEnvelopeScope(raw);
    if (
      !(body instanceof Uint8Array) ||
      body.byteLength < KEY_ENVELOPE_MIN ||
      body.byteLength > KEY_ENVELOPE_LIMIT
    )
      throw denied();
    const stable = Uint8Array.from(body);
    if (!(await validEnvelopeBytes(scope, stable))) throw denied();
    if (await verify(scope)) return { verified: true as const };
    // Absence is not authorization to recreate a retired ciphertext. This
    // distinct private check must reject a frozen old scope before PUT.
    if ((await writable(scope)) !== true) throw denied();
    const ref = await envelopeReplicaRef(scope);
    await immutable.put(ref, stable, {
      onlyIf: new Headers({ 'If-None-Match': '*' }),
      sha256: scope.envelopeSHA256,
      httpMetadata: { contentType: 'application/octet-stream' },
      customMetadata: { format: 'wick-key-envelope-v1', digest: scope.envelopeSHA256 }
    });
    if ((await writable(scope)) !== true) throw denied();
    if (!(await verify(scope))) throw Error('key_envelope_replica_missing');
    if ((await writable(scope)) !== true) throw denied();
    return { verified: true as const };
  }
  return { mirror, verify };
}

// Called only by a future private rebaseline orchestrator, not exported from
// the deployed Worker. Snapshot the exact signed approval for every provider
// operation; its independent committed verifier checks signer, candidate and
// stage on every pre/post read. No fallback to legacy tuple authorization.
export function createRebaselineEnvelopeReplica(
  immutable: ReplicaBucket,
  committed: (approval: unknown, scope: EnvelopeScope) => Promise<boolean>
) {
  function scoped(approval: unknown) {
    const pinned = structuredClone(approval);
    const authorized: Committed = (scope) => committed(pinned, scope);
    return createPrivateEnvelopeReplica(immutable, authorized, authorized);
  }
  return {
    mirror: (approval: unknown, raw: unknown, body: Uint8Array) =>
      scoped(approval).mirror(raw, body),
    verify: (approval: unknown, raw: unknown) => scoped(approval).verify(raw)
  };
}
