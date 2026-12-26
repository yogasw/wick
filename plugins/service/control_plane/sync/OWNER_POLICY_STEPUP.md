# Owner passkey step-up for private sync policy management (unmounted)

The current Gate owner Access wrapper verifies a signed Cloudflare Access
JWT; this alone does not establish an independent passkey assertion. Wick's
native Go command-intent verifier and local Wick passkey registration do not
supply a Gate-origin WebAuthn credential. Never copy a Wick-local credential
from a different RP, accept an AMR/header, infer ownership from a browser
session, accept a user-posted public key, or auto-enroll a replacement.

## Credential provenance and rollout dependencies

**Prefer the original GatePasskeys credential store if one exists.**
Use the legacy-reuse mode below and do not copy credential or counter into
this adapter. The standalone pinned mode is for a separate independently
enrolled credential only, and requires explicit `OWNER_POLICY_PASSKEY_MODE=pinned-independent`.

Before deployment, independently verify that the owner has already enrolled
an ES256 (P-256) WebAuthn credential for the exact Gate HTTPS hostname.
Retrieve its **public** credential ID, user handle, public JWK and last
recorded authenticator sign counter from the trusted enrollment authority.
Bind that record to the existing Access owner subject, exact Gate origin and
workspace. If there is no authoritative enrollment, the owner must complete
a separately reviewed WebAuthn registration ceremony with owner verification
and recovery protection. This adapter never attempts enrollment, rotation,
credential removal, attestation, recovery or transfer of private keys.
If records cannot be securely exported or the credential uses another RP,
leave the entire adapter off. Rotation/recovery needs new owner-approved
enrollment and protection from resetting existing credential counters.

The private step-up service has:
- `OWNER_POLICY_STEPUP_ENABLED=true` (default off)
- `OWNER_PASSKEY_PIN`: operator-provisioned JSON containing only
  `credentialId` (canonical base64url raw ID), `userHandle` (canonical
  base64url), `publicJwk:{kty:"EC",crv:"P-256",x,y}` (32-byte canonical
  base64url coordinates), and `signCount` (registered uint32; zero is
  valid for authenticators that don't implement counters).
- Existing independently configured Access issuer/audience/owner subject,
  exact `DASHBOARD_ORIGIN`, `WORKSPACE_ID`.
- `OWNER_POLICY_STEPUP_STATE` → new private SQLite DO
  `OwnerPolicyStepUpState` (one existing workspace-name instance; preserve
  challenge/counter state across restart). Deploy only to private named RPC,
  no workers.dev or previews/routes/domains.
- `CHUNK_OWNER_POLICY` → existing independent `ChunkOwnerPolicyManager`.
- `KEY_ENVELOPE_OWNER_POLICY` → existing independent
  `KeyEnvelopeOwnerPolicy`. These managers still validate fresh Access,
  exact proposal, revision/epoch CAS and live enrolled participants.

Gate alone receives `OWNER_POLICY_STEPUP` → named RPC `OwnerPolicyStepUp`.
Gate must **not** directly receive either policy mutation manager binding.
Gate's optional helper `ownerPolicyStepUpHTTP` must be integrated into the
existing owner ingress allowlist only after review, and enabled with
`GATE_OWNER_POLICY_STEPUP_ENABLED=true`. This candidate does not mount it.
Machine ingress must never forward these paths. Owner ingress checks exact
same HTTPS origin, fresh independently signature-verified Access JWT,
explicit Origin, exact fixed POST routes, no query, bounded JSON. The
private adapter repeats Access verification at begin, finish and immediately
prior to consuming the proof (60 s token age). If Access JWT is stale,
owner should reauthenticate through Cloudflare, not bypass it.

## Browser contract

1. Display the exact proposed policy and its current expected epoch/revision
   to the owner; get explicit intent before prompting. POST
   `/v1/owner/policy/challenge` JSON
   `{kind:"chunk"|"envelope",proposal:...}`. The exact canonical proposal
   is digested with action, workspace, owner subject and origin. A fresh
   random 32-byte challenge is associated with that digest and pinned
   credential, one outstanding challenge per workspace, 45 s expiry.
2. On the same top-level HTTPS Gate hostname call
   `navigator.credentials.get({publicKey:{challenge,rpId,allowCredentials,
   userVerification:"required",timeout},signal})`, decoding base64url
   challenge and allowCredentials[0].id to byte buffers. Use only ID/type
   of the independently pinned allowed credential. Passkey private material
   remains in the user's authenticator. User verifies presence and PIN/
   biometrics via browser/hardware; no automated passkey interaction.
3. POST `/v1/owner/policy/commit` JSON with exactly the same kind/proposal
   plus `assertion:{credentialId,clientDataJSON,authenticatorData,signature,
   userHandle}`, all byte fields canonical base64url, and null userHandle
   allowed for non-discoverable assertions using allowCredentials. If present
   userHandle must match the pinned handle. Never accept a browser-submitted
   public key. Cancel/timeout does not commit. Ignore any browser "passkey ok"
   flag.
4. The server independently verifies exact credential, UTF-8 clientDataJSON
   with no repeated top-level member names, `webauthn.get`, exact random
   challenge, Gate origin, `crossOrigin:false`, absence of topOrigin, RP
   hostname hash, UP and UV flags, valid backup state, absence of AT/ED
   and reserved flags, and actual canonical ASN.1 ES256 DER signature over
   authenticatorData || SHA256(clientDataJSON). It rejects non-monotonic
   nonzero counters (zero/zero allowed for authenticators without counters).
   It compares current stored challenge/pin/intent, consumes challenge and
   updates counter atomically before the private mutation. Even ambiguous
   manager failure consumes proof; check state and request fresh explicit
   approval, never auto-retry.
5. Only exact successful manager acknowledgement `{epoch:n}` or
   `{revision:n}` for expected+1 is returned. No reusable authorization token
   or grant is published. Unmounted browser helper
   `dashboard/src/owner-policy-stepup.ts` implements this protocol but does
   not yet provide the UI policy review/selection/status screen or Access
   reauthentication flow.

The verification supports a deliberately narrow modern WebAuthn profile
(ES256, no assertion extensions or nested client-data properties), and
requires crossOrigin explicitly false. Test the owner's actual browser and
authenticator on this RP after enrollment provenance is established; do not
relax the verification just to accommodate an error.

## Existing legacy GatePasskeys reuse (preferred when present)

The original GatePasskeys DO source contract uses one DO instance per
lowercase allowlisted email, `credential` with existing authenticator counter,
and `pending` (kind, session, challenge, expiry). Its auth-options uses
SimpleWebAuthn with existing credential ID, exact RP and UV required;
auth-verify consumes the pending ceremony and checks session, RP, origin,
challenge, UV, signature and increments its own stored counter.

Integrate the new `LegacyGatePasskeyPolicyVerifier` named export into the
**original** privately deployed legacy Worker, preserving exact existing
`PASSKEY_STORE` namespace and DO class, existing migration tag, credential,
counter and data. This export has only begin/finish methods and makes fixed
internal POSTs to `/auth-options` and `/auth-verify` on the existing pinned
email DO. It never invokes register/status/reset or reads/exports credential,
counter, raw public key or any private storage. Do not bind the raw legacy DO
to Gate, its browser, or even the policy step-up adapter.

On the legacy Worker configure `LEGACY_GATE_PASSKEY_POLICY_ENABLED=true`,
`LEGACY_GATE_OWNER_EMAIL` (the independently verified exact existing
lowercase email allowlist/DO name), existing owner Access issuer/audience
and subject, Gate HTTPS origin and same workspace. It independently verifies
fresh Access JWT signature, issuer/audience/subject and signed email before
accessing that DO, then derives a 64-hex SHA256 domain-separated session from
workspace, owner subject, email, origin, exact canonical operation digest,
one-time adapter nonce, and SHA256 of the exact Access JWT. Original
SimpleWebAuthn verifies the provided assertion against the existing
credential and pending challenge and owns all sign-counter updates. The
adapter never creates a second sign-counter store for this mode.

On the private owner step-up Worker set `OWNER_POLICY_PASSKEY_MODE=legacy-gate`,
`OWNER_POLICY_STEPUP_ENABLED=true`, same `LEGACY_GATE_OWNER_EMAIL` and Gate
owner Access configuration, `LEGACY_GATE_PASSKEY_POLICY` service binding
to original Worker / `LegacyGatePasskeyPolicyVerifier`. **Do not set
OWNER_PASSKEY_PIN**; legacy mode refuses when present. Existing private
step-up SQLite DO still holds only operation digest, nonce, exact token
digest, expiry and credential ID returned by the original options. Original
DO consumes its ceremony first; adapter atomically consumes its matching
pending operation before invoking manager. Same exact Access JWT must be
used for both begin and finish; reauthenticate first, then request a new
challenge if token changes. There is no transferable approval token.

The existing UI protocol remains unchanged; SimpleWebAuthn options return
the original credential ID and required user verification; the presented
timeout is bounded by adapter's 45s even though original DO pending expiry
is 90s. The adapter translates browser assertion to SimpleWebAuthn
AuthenticationResponseJSON, omitting userHandle for a null handle. The old
DO alone decides credential/signature validity. The original per-email
allowlist and exact Gate origin/RP configuration must be independently
reviewed before deploying the named export. Test the exact source integration
with synthetic fixtures and then with an actual owner presence/verification
ceremony before enabling production policy mutation. The code does not
deploy, register, read or migrate any actual credential/state.
