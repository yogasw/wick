// Verify the existing native custody-format proof against an independently
// provisioned public pin. No source-supplied key can establish trust.
import { digest } from '../worker/src/auth.ts';
import { physicalDER } from './physical-owner-contract.ts';
import { physicalHex } from './physical-delta-policy.ts';
import type { StagedSourcePackage } from './rebaseline-source-provisioning.ts';
/** Pins existing independent local custody signer and core recovery public identity. */
export type RebaselineCustodyPin = {
  publicJWK: string;
  custodySignerFingerprint: string;
  localCustodyRef: string;
  corePQPublicFingerprint: string;
  corePQBundleSHA256: string;
};
const enc = new TextEncoder(),
  hash = /^[0-9a-f]{64}$/u;
const eq = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
function exact(raw: unknown, keys: string[]) {
  return (
    !!raw &&
    typeof raw === 'object' &&
    !Array.isArray(raw) &&
    Object.keys(raw).length === keys.length &&
    keys.every((k) => Object.hasOwn(raw, k))
  );
}
/** Authenticates custody under a distinct pinned signer before permitting source capture. */
export async function verifyRebaselineSourceCustody(
  raw: unknown,
  pkg: StagedSourcePackage,
  pin: RebaselineCustodyPin,
  now: number
): Promise<boolean> {
  try {
    if (
      typeof raw !== 'string' ||
      raw.length > 262144 ||
      !Number.isSafeInteger(now) ||
      ![pin.localCustodyRef, pin.corePQPublicFingerprint, pin.corePQBundleSHA256].every((h) =>
        hash.test(h)
      )
    )
      return false;
    const b = JSON.parse(raw),
      trust = JSON.parse(pkg.trust),
      policy = JSON.parse(pkg.policy);
    if (
      !exact(b, [
        'format',
        'owner_public_der',
        'custody_public_der',
        'trust',
        'policy',
        'custody'
      ]) ||
      JSON.stringify(b) !== raw ||
      b.format !== 'wick-control-plane-baseline-provisioning-v1' ||
      b.owner_public_der !== pkg.owner_public_der ||
      !eq(b.trust, trust) ||
      !eq(b.policy, policy) ||
      !exact(b.custody, ['custody', 'signature'])
    )
      return false;
    const j = JSON.parse(pin.publicJWK);
    if (
      !exact(j, ['crv', 'kty', 'x', 'y']) ||
      j.crv !== 'P-256' ||
      j.kty !== 'EC' ||
      ![j.x, j.y].every((x) => typeof x === 'string' && /^[A-Za-z0-9_-]{43}$/u.test(x))
    )
      return false;
    if (
      (await digest(JSON.stringify({ crv: j.crv, kty: j.kty, x: j.x, y: j.y }))) !==
        pin.custodySignerFingerprint ||
      [trust.trust.owner_fingerprint, trust.trust.receipt_fingerprint].includes(
        pin.custodySignerFingerprint
      )
    )
      return false;
    const key = await crypto.subtle.importKey(
      'jwk',
      j,
      { name: 'ECDSA', namedCurve: 'P-256' },
      true,
      ['verify']
    );
    const der = await crypto.subtle.exportKey('spki', key);
    if (
      !(der instanceof ArrayBuffer) ||
      b.custody_public_der !== btoa(String.fromCharCode(...new Uint8Array(der)))
    )
      return false;
    const old = b.custody.custody,
      t = trust.trust,
      p = policy.policy;
    const canonical = {
      format: 'wick-control-plane-baseline-recovery-custody-v1',
      workspace: p.workspace,
      node_id: p.node_id,
      graph_id: p.graph_id,
      recovery_fingerprint: p.recovery_fingerprint,
      recovery_private_path: t.recovery_private_path,
      mode: 'same-node-local',
      offline_custody_ref: '',
      synthetic_recovery_proof_sha256: old.synthetic_recovery_proof_sha256,
      core_custody_ref: 'same-node-local-core',
      core_recovery_proof_sha256: old.core_recovery_proof_sha256,
      trust_sha256: await physicalHex(JSON.stringify(t)),
      policy_sha256: await physicalHex(JSON.stringify(p)),
      issued_at: old.issued_at,
      expires_at: p.expires_at,
      local_loss_accepted: true,
      local_custody_ref: pin.localCustodyRef,
      core_pq_public_fingerprint: pin.corePQPublicFingerprint,
      core_pq_bundle_sha256: pin.corePQBundleSHA256
    };
    if (
      !eq(old, canonical) ||
      p.custody_mode !== 'same-node-local' ||
      p.local_loss_accepted !== true ||
      t.custody_mode !== p.custody_mode ||
      t.local_loss_accepted !== true ||
      ![canonical.synthetic_recovery_proof_sha256, canonical.core_recovery_proof_sha256].every(
        (v) => typeof v === 'string' && hash.test(v)
      ) ||
      !Number.isSafeInteger(old.issued_at) ||
      old.issued_at < p.issued_at ||
      old.issued_at > now ||
      p.expires_at <= now
    )
      return false;
    return crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' },
      key,
      physicalDER(b.custody.signature),
      enc.encode('wick/control-plane/baseline-recovery-custody/v1\0' + JSON.stringify(canonical))
    );
  } catch {
    return false;
  }
}
