# Three Worker Control Plane

The target topology is exactly three production Workers: the Gate dashboard
(public owner and machine ingress, Registry only), private Control & Security
(named RPC, scoped signing, approval, passkey and sync authority), and private
R2 Storage (ciphertext only). No new Worker or bucket is needed. Keep the
existing Gate domains, Access configuration and registry. Storage must never
receive signing or approval secrets.

## Migration gates

1. Reconcile actual provider settings using `tools/three-worker-plan.ts`.
   Resolve every named service binding before retiring an old script.
2. Reuse the existing authority and gradually add private signing entrypoints
   (`signed-control-entrypoint.ts`). Verify the exact public pins of all
   copied private signing keys; install them as secret bindings only. If
   original key custody cannot be proven, require a reviewed, owner-authorized
   key transition, preserving historical receipt verification. Never export
   a secret using a new endpoint.
3. Re-export the approved stateful classes through
   `three-worker-security-entrypoint.ts`. Integrate the **exact original**
   deployed legacy GatePasskeys class as a deployment overlay, including its
   existing WebAuthn implementation. Transfer the KeyEnvelopeRegistry,
   OwnerPolicyStepUpState, ApprovalState and GatePasskeys namespaces to the
   target through Cloudflare's same-account namespace transfer mechanism.
   Verify the namespace IDs are unchanged. Do not create new namespaces for
   existing state, reset counters, or read credentials out of the DO.
4. Verify the existing physical backup receipt, restore, passkey step-up,
   revocation and logical Join/receipt flows in isolation and provider runtime.
   Keep all Join and delta flags at their previous values during cutover.
5. Rebind the Gate and storage, verify the live graph, and only then retire
   old scripts after the rollback window. Never retire a namespace owner
   with live state, a key without verified continuity, or an inbound binding.

The offline planner returns a review-required plan, exact namespace transfer
IDs and private key names (never key values). Existing scripts and buckets
are not altered by running it.

Run `node --test tools/three-worker-plan.test.ts`, and execute the two actual
Workerd physical/logical smoke tests with
`WICK_THREE_WORKER_SECURITY_TEST=true`. Synthetic storage, identity and
signing keys are used; these tests do not assert that a provider namespace
transfer or production data has already been verified.
