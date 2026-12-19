# Opt-in independent owner approval ingress

The handler is not mounted by Wick. It uses three exact same-origin POST
paths: `/v1/private/control-plane/approval/{challenge,consume,receipt}`.
Request JSON carries only a proposal ID, and later an issued challenge ID and
the five assertion byte fields. No caller identity, mailbox signature, target,
or public-key URL is accepted from this request. Responses are no-store.

Provision a separate approval RP and Access application, never forwarding the
management application's Access audience as owner proof. Resolve keys only
from the independently configured team JWKS cache, fail closed on unknown keys
or unhealthy refresh, and provide the pinned app audience and expected subject
through trusted deployment. The token verifier accepts only signed RS256 app
tokens for this exact audience and issuer with a recent issued time. A
correctly signed token that is too old or expired gets `401` (sign in to the
approval application again); every other refusal stays a bare `403`. The fixed
owner account is provisioned separately; do not infer it from a display claim.
Use a dedicated origin with trusted TLS/ingress and add rate limiting before
exposing the approval endpoint to an authenticated user.

Supply a private read-only mailbox lookup, a separately pinned signing key,
workspace and target node (see `nodeclient.NewOwnerProposalResolver`). The
local authoritative eligibility check must independently allow the owner and
exact proposal. Never hand the owner a device bearer or reuse an untrusted HTTP
body as the proposal source. Disallow lookup without configured owner policy.

The fixture uses an independent RS256 app session, a registered synthetic
WebAuthn key and a separately signed receipt to test challenge -> approval ->
lost-response read-back. Actual enrollment/attestation, JWKS provisioning,
private registry transport, deployment/activation, and remote unlock remain
outside this package. No command runs merely because the handler exists.
