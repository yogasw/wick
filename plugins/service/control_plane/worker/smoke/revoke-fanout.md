# Local Workerd revocation acceptance

Run from the Wick repository:

    WORKERD_BIN=/path/to/workerd node plugins/service/control_plane/worker/smoke/workerd.mjs --revoke-fanout

Use WORKERD_TEST_PORT to override the default loopback port 18758. This
fixture uses fresh synthetic Access, P-256 device identities, a scoped
synthetic snapshot grant, and a synthetic approved KMS request. The management,
snapshot-grant, and KMS approval Workers use actual SQLite Durable Objects in
a temporary directory. The KMS fixture relay rejects the first revoke call
before forwarding anything; subsequent calls go through the actual private
ManagementNodeRevoker binding.

After a real owner revoke, the snapshot grant is denied and the KMS approval
remains inspectable while KMS is pending. Exact local readback reports this
incomplete state. Explicitly retrying the revoke fences both services, and
the old KMS approval is subsequently rejected as node_inactive. The KMS
runtime does not support key release; this test does not imply that it does.

All added gateway routes are in the loopback test fixture only. No Cloudflare
account, live credentials, R2 bucket, public route or deployment is involved.
