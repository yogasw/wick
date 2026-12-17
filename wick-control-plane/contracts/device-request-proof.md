# Device proof on management requests (isolated staging)

R-06 adds proof of possession of the same P-256 key verified at enrollment.
Set `NODE_REQUEST_AUTH=proof-v1` only in an isolated registry and provision that
registry's Go client with `nodeclient.NewWithDeviceProof` and its enrolled
`crypto.Signer`. Plan re-enrollment for records created before key retention;
a missing or mismatched key has no bypass. When proof is required, neither a
bearer alone nor a failed signer falls back to legacy requests. The persisted
node flag keeps proof required for nodes enrolled or successfully authorized
in that mode even if the binding is removed. An unset binding still allows
legacy staging nodes that were never proof-bound; unknown values fail closed.

For heartbeat, poll, and ACK, the client sends a canonical base64url, 64-byte
P-256 IEEE P1363 signature in `X-Wick-Device-Proof`. The signed input is the
UTF-8 compact JSON array of strings:

    ["wick-control-plane:node-request:v1", workspace, node_id,
     "POST", canonical_path, decimal_sequence,
     base64url(sha256(bearer_ascii)), base64url(sha256(exact_HTTP_body_bytes))]

No query components are allowed. The bearer is still independently checked,
and the Worker imports only the enrolled public key, never one supplied by
the current request. It checks the key is unchanged and authenticates and
advances the monotonic request sequence in the same transaction as the
operation. A rejected proof does not consume a server sequence. The client
may leave gaps after failed sends/signing, never reusing a committed sequence.

The existing private staged sync identity does not carry the signed HTTP
context and rejects proof-bound nodes. Do not enable a bearer-only adapter as
a compatibility workaround. Use the separate private proof-authenticated staging path when testing sync; never share legacy bindings.
Protected local session envelopes are mode-bound and cannot resume on a
bearer-only client; the private signing key is not in the envelope. The API
accepts a keystore-backed signer but has not provisioned or validated any OS
keystore. No staging account, infrastructure, or production was modified.

Test separately: Go TLS signer fixture with envelope downgrade refusal; real
local Workerd staging with `WORKERD_TEST_DEVICE_PROOF=1` and synthetic enrolled
devices, including body and route substitution, wrong key, replay, revoke,
and denial of the private bearer bridge. Keep actual keystore provisioning
and staging-to-storage proof integration as open acceptance gates.

An opt-in proof-authenticated sync path is now documented at
[Private enrolled-node staging bridge](../sync/enrolled-bridge.md#proof-bound-staging-cp-18--r-06).
Legacy private identity remains unavailable to proof-bound nodes.

## Transactional local command prototype

The node client also has an explicit SQLite dispatch guard for local database
effects only. It rechecks the pinned command signature and TTL, invokes the
caller's local policy within the write transaction, and stores the outcome and
highest applied connector order with the same commit as the local effect.
A stable command ID cannot be reused for different content. A delayed older
order cannot roll back newer state even if it appears in another poll batch.
No runner calls this guard, and arbitrary shell, network, provider refresh or
other external effects must not be routed through it. Retention/cleanup of
receipts and integration with the active Wick transaction path remain gates.
