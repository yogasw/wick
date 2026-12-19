// Pre-HPKE boundary. The caller supplies the node's independently verified
// signing key, not a key carried by the request. No key material is released.
const id = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;
const fingerprint = /^[a-f0-9]{64}$/u;
const scopes = new Set(["core", "secure_exchange", "sync"]);
const enc = new TextEncoder();

function expect(value, predicate) {
  if (typeof value !== "string" || !predicate.test(value)) throw new Error("invalid_session_proof");
}

const toHex = (bytes) => Array.from(bytes, (v) => v.toString(16).padStart(2, "0")).join("");

export function managementFingerprintToKMS(value) {
  // A 32-byte SHA-256 digest has 43 unpadded base64url characters.
  // Requiring canonical final padding bits rejects alternate encodings.
  expect(value, /^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/u);
  return toHex(Uint8Array.from(atob(value.replace(/-/gu, "+").replace(/_/gu, "/") + "="),
    (v) => v.charCodeAt(0)));
}

export function sessionTranscript(actor, binding) {
  if (actor?.role !== "node" || !scopes.has(binding?.scope) ||
      actor.recipient !== binding.recipient) throw new Error("invalid_session_proof");
  for (const field of [actor.workspace, actor.subject, binding.id]) expect(field, id);
  for (const field of [binding.recipient, binding.bundle, binding.session]) expect(field, fingerprint);
  return enc.encode(JSON.stringify(["wick/kms/consume-proof/p256/v2", actor.workspace, actor.subject,
    binding.id, binding.scope, binding.recipient, binding.bundle, binding.session]));
}

export async function consumeWithSessionProof(state, actor, input, enrolledJWK) {
  // Snapshot all mutable inputs before async work so the consumed binding is
  // exactly the one verified. The HPKE recipient returned is the same snapshot.
  const identity = { ...actor };
  const { id, scope, bundle, recipient, session, sessionPublicKey, signature } = input;
  const binding = { id, scope, bundle, recipient, session };
  if (!(sessionPublicKey instanceof Uint8Array) || sessionPublicKey.byteLength !== 1216 ||
      !(signature instanceof Uint8Array) || signature.byteLength !== 64 ||
      enrolledJWK?.kty !== "EC" || enrolledJWK.crv !== "P-256" || Object.hasOwn(enrolledJWK, "d")) {
    throw new Error("invalid_session_proof");
  }
  const hpkeRecipient = Uint8Array.from(sessionPublicKey);
  const proof = Uint8Array.from(signature);
  const transcript = sessionTranscript(identity, binding);
  const { x, y } = enrolledJWK;
  const coordinate = /^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/u;
  expect(x, coordinate);
  expect(y, coordinate);
  const digest = async (data) => toHex(new Uint8Array(await crypto.subtle.digest("SHA-256", data)));
  // Match management enrollment's exact canonical public JWK fingerprint.
  if (await digest(enc.encode(JSON.stringify({ crv: "P-256", kty: "EC", x, y }))) !== recipient ||
      await digest(hpkeRecipient) !== session) throw new Error("invalid_session_proof");
  let verified = false;
  try {
    const key = await crypto.subtle.importKey("jwk", { kty: "EC", crv: "P-256", x, y },
      { name: "ECDSA", namedCurve: "P-256" }, false, ["verify"]);
    verified = await crypto.subtle.verify({ name: "ECDSA", hash: "SHA-256" }, key, proof, transcript);
  } catch {
    // Invalid points and unavailable verification fail closed.
  }
  if (!verified) throw new Error("invalid_session_proof");
  const approval = await state.consume(identity, binding);
  return { approval, hpkeRecipient };
}

