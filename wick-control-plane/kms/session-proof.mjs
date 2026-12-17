// Pre-HPKE boundary. The caller supplies the node's independently verified
// signing key, not a key carried by the request. No key material is released.
const id = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;
const fingerprint = /^[a-f0-9]{64}$/u;
const scopes = new Set(["core", "secure_exchange", "sync"]);
const enc = new TextEncoder();

function expect(value, predicate) {
  if (typeof value !== "string" || !predicate.test(value)) throw new Error("invalid_session_proof");
}

export function sessionTranscript(actor, binding) {
  if (actor?.role !== "node" || !scopes.has(binding?.scope) ||
      actor.recipient !== binding.recipient) throw new Error("invalid_session_proof");
  for (const field of [actor.workspace, actor.subject, binding.id]) expect(field, id);
  for (const field of [binding.recipient, binding.bundle, binding.session]) expect(field, fingerprint);
  return enc.encode(JSON.stringify(["wick/kms/consume-proof/v1", actor.workspace, actor.subject,
    binding.id, binding.scope, binding.recipient, binding.bundle, binding.session]));
}

export async function consumeWithSessionProof(state, actor, input, signingKey) {
  // Snapshot all mutable inputs before async work so the consumed binding is
  // exactly the one verified. The HPKE recipient returned is the same snapshot.
  const identity = { ...actor };
  const { id, scope, bundle, recipient, session, sessionPublicKey, signature } = input;
  const binding = { id, scope, bundle, recipient, session };
  if (!(sessionPublicKey instanceof Uint8Array) || sessionPublicKey.byteLength !== 1216 ||
      !(signature instanceof Uint8Array) || signature.byteLength !== 64 ||
      signingKey?.type !== "public" || signingKey.algorithm?.name !== "Ed25519") {
    throw new Error("invalid_session_proof");
  }
  const hpkeRecipient = Uint8Array.from(sessionPublicKey);
  const proof = Uint8Array.from(signature);
  const transcript = sessionTranscript(identity, binding);
  const hash = new Uint8Array(await crypto.subtle.digest("SHA-256", hpkeRecipient));
  if (Array.from(hash, (v) => v.toString(16).padStart(2, "0")).join("") !== session ||
      !await crypto.subtle.verify("Ed25519", signingKey, proof, transcript)) {
    throw new Error("invalid_session_proof");
  }
  const approval = await state.consume(identity, binding);
  return { approval, hpkeRecipient };
}
