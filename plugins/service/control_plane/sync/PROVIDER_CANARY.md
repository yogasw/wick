# 185 MiB isolated R2 provider canary (prepared locally, not deployed)

**Requires owner approval before any Cloudflare change.** This candidate uses
only the existing private review worker and its existing synthetic buckets;
never deploy to Gate, to a production storage worker, or to the selected production destination.

## Verify the isolated review environment before execution

- Select an explicitly authorized private review Worker; capture its exact active version for rollback.
- The review-only `STAGING` and `IMMUTABLE` bindings must reference two distinct pre-approved synthetic test buckets. Do not modify production bindings or use a production destination.
- Confirm Cron empty, both buckets private, no public bucket URL or custom domains, and Worker routes/previews disabled.
- Capture exact current deployment/route/trigger/binding metadata (not secrets). If state differs, stop rather than overwrite or reuse an unknown Worker.

## Candidate version

Build the four `.mjs` modules using `tools/worker-module.ts`; main module `provider-canary-worker.mjs`. Record and verify the bundle hashes before deployment.
Production `stream-multipart.ts` and `stream-promotion.ts` are unmodified and
stripped with repository's `tools/worker-module.ts`. Entry handler exports
`scheduled` only for actual operation, and `fetch` returns unconditional 404.
Do not expose preview URLs, webhooks, grants, upload or HTTP debug routes.

Only after explicit approval, and after operator determines invocation method:

1. Verify hashes. Generate one fresh UUID v4 locally, choose one future UTC
   minute (Unix epoch **milliseconds**, exactly divisible by 60000). Set
   temporary trusted plain-text vars `CANARY_RUN_ID` and
   `CANARY_SCHEDULED_MINUTE`; missing/wrong minute is inert. Preserve both
   approved existing bucket bindings. The script takes no credentials/body/key
   from a request. Use scheduled runtime (not a public URL); verify account
   plan CPU limits, R2 access and scheduling availability. Invocation timeout
   signal = 12 minutes, event must arrive within 15 minutes of expected minute.
2. Upload a new review-worker version and capture its version ID; deploy only
   that review worker. Verify actual binding graph and private access. Do not
   add/modify a binding or cron until separately approved if not covered by
   owner's instruction. If no authorized private scheduled invocation method
   is available, stop. If a one-time cron is approved, configure only the
   target UTC minute, observe event, and remove cron promptly after execution.
3. Observe event outcome (safe status, phase and synthetic keys only), and in
   STAGING inspect exact private marker `wick-r2-canary/v1/<UUID>/run.json`.
   The create-only marker prevents reruns. No listing, existing object reads,
   overwrites or deletion across bucket namespaces. On success, the marker's
   `status=passed`, `phase=complete` proves code completed actual R2 calls;
   verify exact `stageRef`/`immutableRef` are absent after cleanup. Record
   execution status/time (and CPU/memory/latency evidence if available). If
   runtime termination leaves `running`, treat it as ambiguous, not passed.
4. Restore original cron set (empty) and prior version, verify active version
   and no test configuration/routes remain. Restore the prior bound vars if
   service versions do not automatically do so. Only after old version and
   trigger state reverified may you clean that exact owned synthetic marker;
   keeping the tiny private marker until signoff is safest. Preserve all other
   prior bucket data, keys and rollback versions. On any failure, remove new
   trigger/rollback as above. Do not automatically reschedule a failed run.

## Actual operations and failure boundary

- One 1 MiB random synthetic block streamed 185 times. No real encrypted data,
  actual Wick database, keys or credential is used. Mock run stores only the
  first MiB per object. Worker application does not buffer full input, uses
  existing 8 MiB multipart chunks and native digest/fixed-length stream.
- 185 MiB = 193,986,560 bytes, below trusted hard max 192 MiB; 24 multipart
  part uploads (23 full + 1 partial). Temporary stored bytes <=370 MiB plus
  marker; runtime/provider internal overhead and CPU are not proven by mocks.
- One multipart attempt with unique key beneath
  `wick-snapshot-stream-stage/v2/r2-canary-<UUID>/synthetic-source/synthetic-receiver/<attempt-UUID>`.
  One canonical immutable key beneath
  `wick-snapshot-stream-immutable/v2/r2-canary-<UUID>/synthetic/synthetic-source/synthetic-receiver/1/1/<sha256>`.
  Both keys recorded in private marker before write; upload ID recorded after
  successful create (private marker only, not printed or returned). No listing
  or wildcard cleanup. Conditional put is retried exactly once. No production
  immutable object is overwritten. Two exact owned objects removed only
  after genuine confirmed create + conditional null response + full SHA-256
  read-back. Recheck HEAD absence. Marker remains as durable repeat fence.
- Synthetic loss: wrapper discards first **confirmed successful** provider
  immutable PUT response, then retry must obtain actual provider's conditional
  rejection and independently verify the entire final object. Not simulation
  of real random network interruption. A genuine ambiguous provider write is
  treated as failure, not inferred successful. No further automatic retry.
- If status fails or runtime terminates, preserve marker and exact candidate
  objects/attempt. Reconcile only the recorded exact synthetic refs and exact
  upload ID if known. Do not delete even the candidate object if successful
  ownership/commit is uncertain until reviewed and approved. A runtime stop
  between create and ID persistence may leave a synthetic orphan; do not
  broadly enumerate/delete or change existing retention policies without
  permission. The failure marker is deliberately retained.

## Local evidence vs live status

`node --test sync/provider-canary.test.ts` (2/2 pass) confirms one-shot guard,
24 parts, lost-ACK + retry, verified hash, exact cleanup, failure preservation.
`WORKERD_BIN=... node sync/provider-canary-smoke.ts` passes using actual local
Workerd `crypto.DigestStream`, `FixedLengthStream`, scheduled guard (disabled,
wrong minute and matching minute), unconditional 404 and synthetic mock bucket.
Neither test calls Cloudflare provider. Only a separately approved runtime
canary validates real provider R2 multipart, conditional behavior, custom
metadata, checksum and read-back at this volume. It does **not** validate
trusted dynamic policy, signed receipts, actual encrypted baseline format,
production key authorization, database restore, native incremental writer,
revocation during provider transfer or production deployment readiness.
