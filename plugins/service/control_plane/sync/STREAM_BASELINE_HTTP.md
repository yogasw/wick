# Private baseline HTTP authority seam

The isolated `privateBaselineHandler` connects the native HTTPS transport
contract to the private streaming multipart and immutable promotion adapters.
The module exports a factory only; it registers no route and does not
provision any R2 binding. Never expose it on a public Worker.

The operator must provide a private HTTPS URL, two distinct private and
verified R2 bindings, and concrete registry/authority dependencies:

- `authenticate` verifies a fresh enrolled-source proof for the exact method,
  URL, and metadata and returns a live policy lease for that exact scope.
  Every recheck must return literal `true` only while the device, recipient,
  key epoch and dataset authorization are current. Repeated rechecks do not
  replay the original one-use proof.
- `findReceipt` returns a verified publication receipt from durable storage,
  or `null` only for authoritative absence. Transport or registry failure is
  not absence. Expired receipts must be securely renewed by the authority or
  fail closed; they never request a resend.
- `commitReceipt` verifies the exact immutable promotion evidence, checks
  current policy, atomically advances the monotonic generation using CAS,
  and signs or returns the durable idempotent immutable grant. A stage
  acknowledgement is not a valid receipt. The scope must be serialized or
  guarded by the authority's transaction; the helper does not provide a
  cross-service transaction.

The adapter emits `Wick-Baseline-Status: absent` only after an authenticated
lookup actually finds no receipt. Provider failures, policy revocation and
receipt mismatch produce no marker. The native source separately verifies
the entire signed immutable receipt and independently rechecks current
policy before the caller may acknowledge the baseline.

The Node fixture uses synthetic streaming bytes and mock bucket/lease/receipt
dependencies; it exercises actual helper composition, not Cloudflare R2,
production signing or service deployment. The live authority binding and
actual provider limits remain unverified.
