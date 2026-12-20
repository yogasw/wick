# Gate machine ingress (disabled by default)

The Gate owner application stays behind the existing Cloudflare Access wrapper.
A dedicated machine-only HTTPS origin can admit **only**:

- POST /v1/enroll, with an owner-created pairing ticket and the existing
  enrollment proof.
- POST /v1/nodes/<node-id>/heartbeat, with the enrolled token, increasing
  sequence, and existing device signature over the original path and body.

No GET, CORS preflight, owner APIs, polling, acknowledgement, command,
key-management, or snapshot routes are exported by this origin. No deployment
manifest is changed here; the existing Worker entrypoint is unchanged.

## Activation prerequisites

1. In the Gate Worker bundle, wrap the existing Access-protected owner ingress
   using withMachineIngress(ownerIngress) from src/machine-ingress.mjs.
   Keep the owner ingress and its allowlist as-is. Never point the machine
   hostname at the raw registry Worker or forward misses to it. Keep
   workers.dev and preview URLs disabled. Only use a proxied Cloudflare HTTPS
   custom hostname with no bypass origin; keep Cloudflare Access on the
   owner hostname, not the device hostname.
2. Keep the **same Registry Durable Object class, namespace, and WORKSPACE_ID**
   that the owner dashboard uses. This is one Worker with two origins, not a
   fresh Registry. Export the existing Registry class unchanged by the outer
   wrapper. Do not add a second migration or initialize a new namespace.
3. Bind the canonical, distinct HTTPS origins as DASHBOARD_ORIGIN and
   GATE_MACHINE_ORIGIN. Set NODE_REQUEST_AUTH=proof-v1 on the same Worker
   version as the Registry instance. Proof mode is required explicitly, even
   when the base registry defaults to proof. No legacy/bearer-only fallback.
4. Provision a Cloudflare Workers Rate Limiting binding named
   GATE_MACHINE_RATE_LIMITER (Wrangler >= 4.36; use the ratelimit
   binding documented by Cloudflare). Use a separately allocated rate-limit
   namespace and a 60-second period; size the limit for expected heartbeat
   traffic and shared NATs. The limiter keys by workspace, route and canonical
   client IP. An absent, errored, or malformed binding prevents forwarding.
5. At the zone edge, block Worker-originated requests to the machine hostname
   (use the WAF field cf.worker.upstream_zone) and remove any routes that
   bypass this wrapper. Keep CF-Connecting-IP enabled. The application accepts
   Cloudflare's direct-client address, rejects the cross-zone Worker sentinel,
   and never uses alternate forwarded headers. Cloudflare rate limiting is
   approximate and per location; it is an abuse budget, not global
   quota, request authentication, or a substitute for the signed proof.
6. Only after verifying those controls in isolated staging, set
   GATE_MACHINE_INGRESS_ENABLED=true on the Worker. Verify that a synthetic
   pairing from the owner origin can enroll on the device origin and that
   the signed heartbeat appears in the same owner registry. Confirm a denied
   rate limit and that every off-scope route remains unavailable. To stop
   machine ingress, remove the flag and/or hostname route; do not delete or
   recreate the shared Registry.

The private Durable Object entry checks the deployment flag, proof mode,
machine origin, workspace and route again and restores the original signed
path. The raw Worker continues to reject private URLs. Binding and transport
errors do not disclose provider details. No token, raw IP, signature, or body
is logged by the ingress. Production binding behavior and WAF configuration
must be verified separately from the local tests.

Cloudflare references: [Workers Rate Limiting binding][rate-limit],
[CF-Connecting-IP semantics][connecting-ip], and [blocking Worker subrequests][waf].

[rate-limit]: https://developers.cloudflare.com/workers/runtime-apis/bindings/rate-limit/
[connecting-ip]: https://developers.cloudflare.com/fundamentals/reference/http-headers/#cf-connecting-ip
[waf]: https://developers.cloudflare.com/waf/custom-rules/use-cases/block-worker-subrequests/

## Optional delta sync request

`GATE_DELTA_SYNC_REQUESTS` is on by default as soon as the dedicated
proof-v1 machine ingress is enabled; set it to `false` to turn it off (any
other value is treated as off). Being on does not make a device sync: a
device must itself report `deltaSyncReady: true` in a proof-verified
heartbeat, which the native service only does once it has a verified
initial baseline, a durable delta cursor and a private authenticated R2
transport. Pairing alone is not readiness.

`GET /v1/nodes` always reports `syncNow.status` for active nodes in manage
mode: `unavailable` (switched off or no machine ingress), `not_ready` (no
recent readiness heartbeat), `ready`, `pending`, or the device-reported
`published` / `up_to_date` / `failed`.

- An authenticated manage-mode owner can send a same-origin
  `POST /v1/nodes/<id>/sync-now` with exactly `{}`. Only a proof-verified
  heartbeat from that paired device can advertise `deltaSyncReady: true`;
  readiness expires after two minutes. Dashboard actions appear only when
  Gate reports readiness. They request delta sync, not a full snapshot.
- There is one pending request per node. Repeat POSTs return the same request
  while pending. Requests expire after ten minutes and a recorded result
  enforces a one-minute cooldown. Revocation removes pending work.
- An eligible proof-verified machine heartbeat can receive
  `syncRequest: { id, kind: "delta", expiresAt }`. Gate redelivers the same
  ID until a signed receipt or expiry. The native service must deduplicate
  this ID durably, respect expiry, and never fall back to a full upload.
- Subsequent signed heartbeats may report
  `syncReceipt: { id, result: "published" | "up_to_date" | "failed" }`.
  Report `published` only after verified remote publication and durable
  cursor advancement. Report `up_to_date` only after confirming there is
  nothing new to publish. A scheduled or queued job is not a receipt.
  Gate returns `syncReceiptStatus: "recorded" | "expired"` and rejects a
  conflicting duplicate. Dashboard results are device-reported.
- The machine origin never exposes the owner endpoint. No arbitrary command,
  storage URL, snapshot selector, or credentials are accepted by this route.

The Gate deployment's owner ingress wrapper must forward the exact same-origin
`POST /v1/nodes/<id>/sync-now` path to the registry, after existing owner
authentication. The previously deployed wrapper only allows pairing and
revocation POSTs and otherwise returns 404. Update and test that owner-only
allowlist separately before enabling the flag; do not add this path to the
machine ingress allowlist. Keep the flag off until the native consumer and
private R2 transport pass an end-to-end test.
