import {JOIN_STEP_TTL_MS} from "./join-policy.ts";
// Isolated join-authorization protocol pilot. Not registered on any public
// route and not a grant issuer. A verified claim is only permission to ask
// authorized custody to prepare a new recipient-bound snapshot.
import type {Store} from "../worker/src/types.ts";

export interface JoinSource {
  workspace: string;
  dataset: string;
  sender: string;
  manifestDigest: string;
  receiptDigest: string;
  generation: number;
  keyEpoch: number;
}
export interface JoinAuthorization extends JoinSource {
  purpose: "wick-device-join-v1";
  ticketDigest: string;
  expiresAt: number;
}
export interface EnrolledRecipient {
  workspace: string;
  nodeId: string;
  fingerprint: string;
  recoveryFingerprint: string;
}
type Claim = {authorization: JoinAuthorization, recipient: EnrolledRecipient};
type SignedAuthorization = {claims: JoinAuthorization, signature: Uint8Array};
const id = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/;
const digest = /^[a-f0-9]{64}$/;
const fingerprint = /^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/;
const deny = () => new Error("database_join_not_authorized");
const encoder = new TextEncoder();
const claimKey = (hash: string) => "device-join-claim:" + hash;
const MAX_TTL_MS = JOIN_STEP_TTL_MS;

function canonical(input: JoinAuthorization): JoinAuthorization {
  const {purpose,workspace,dataset,sender,manifestDigest,receiptDigest,generation,keyEpoch,ticketDigest,expiresAt} = input;
  const claims = {purpose,workspace,dataset,sender,manifestDigest,receiptDigest,generation,keyEpoch,ticketDigest,expiresAt};
  if (Object.keys(input).length !== Object.keys(claims).length ||
      purpose !== "wick-device-join-v1" ||
      ![workspace,dataset,sender].every(v => typeof v === "string" && id.test(v)) ||
      ![manifestDigest,receiptDigest,ticketDigest].every(v => typeof v === "string" && digest.test(v)) ||
      !Number.isSafeInteger(generation) || generation < 1 ||
      !Number.isSafeInteger(keyEpoch) || keyEpoch < 1 ||
      !Number.isSafeInteger(expiresAt)) throw deny();
  return claims;
}

function validTime(claims: JoinAuthorization, current: number) {
  if (claims.expiresAt <= current || claims.expiresAt > current + MAX_TTL_MS) throw deny();
}
const inputBytes = (claims: JoinAuthorization) => encoder.encode(JSON.stringify(canonical(claims)));
const signingAlgorithm = {name:"ECDSA",hash:"SHA-256"};

export interface JoinDependencies {
  store: Store;
  now: () => number;
  // At issuance and claim, trusted custody must independently attest the exact
  // committed receipt and that policy permits deriving a recipient-bound copy.
  sourceShareable: (source: Readonly<JoinSource>) => Promise<boolean>;
  // Trusted registry must attest the ticket was consumed by this exact newly
  // enrolled identity AND its proof binds the recipient's recovery public key.
  recipientProof: (claims: Readonly<JoinAuthorization>, recipient: Readonly<EnrolledRecipient>) => Promise<boolean>;
}

// Private signer only, called after the single owner ceremony. Never accept
// a browser-supplied receipt or grant unconditionally; the test doubles model
// these future independent private authorities.
export async function issueJoinAuthorization(deps: JoinDependencies, claims: JoinAuthorization, signer: CryptoKey): Promise<SignedAuthorization> {
  const checked = Object.freeze(canonical(claims));
  validTime(checked,deps.now());
  if (await deps.sourceShareable(checked) !== true) throw deny();
  validTime(checked,deps.now());
  const signature = new Uint8Array(await crypto.subtle.sign(signingAlgorithm,signer,inputBytes(checked)));
  return {claims:checked,signature};
}

// No second owner operation. The authority verifies the original scoped
// signature, exact newly enrolled device, source policy and one-use state.
export async function claimJoinAuthorization(deps: JoinDependencies, signed: SignedAuthorization, recipient: EnrolledRecipient, verifier: CryptoKey): Promise<Claim> {
  const claims = Object.freeze(canonical(signed.claims));
  validTime(claims,deps.now());
  const enrolled = Object.freeze({...recipient});
  if (enrolled.workspace !== claims.workspace || enrolled.nodeId === claims.sender ||
      typeof enrolled.nodeId !== "string" || !id.test(enrolled.nodeId) ||
      typeof enrolled.fingerprint !== "string" || !fingerprint.test(enrolled.fingerprint) ||
      typeof enrolled.recoveryFingerprint !== "string" || !digest.test(enrolled.recoveryFingerprint) ||
      Object.keys(enrolled).length !== 4) throw deny();
  if (!(signed.signature instanceof Uint8Array) || signed.signature.length !== 64 ||
      !await crypto.subtle.verify(signingAlgorithm,verifier,signed.signature,inputBytes(claims))) throw deny();
  if (await deps.sourceShareable(claims) !== true ||
      await deps.recipientProof(claims,enrolled) !== true) throw deny();
  const claim = {authorization:claims,recipient:enrolled};
  return deps.store.atomic(tx => {
    validTime(claims,deps.now());
    if (tx.get(claimKey(claims.ticketDigest))) throw deny();
    tx.put(claimKey(claims.ticketDigest),claim);
    return claim;
  });
}
