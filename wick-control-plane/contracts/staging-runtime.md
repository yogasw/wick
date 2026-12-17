# Runtime and device acceptance gate

Use the same Cloudflare compatibility date, 2026-12-17, for management, the
private command signer, KMS and the Workerd acceptance fixtures. Named Durable
Object IDs must arrive through getByName/idFromName; converting them through an
ID string loses the name. Cloudflare's [named ID note](https://developers.cloudflare.com/changelog/post/2026-03-15-durable-object-id-name/)
describes that distinction. An account API upload is not a runtime smoke test.
Keep workers.dev, preview URLs and routes off by default. Staging use requires
separate services and secrets and approved, non-public ingress.

## Termux

The device protocol needs outbound HTTPS only; SSH is an operator convenience, not
a runtime dependency. Provision the proof signer with a host-protected private
key, and put the durable request-counter SQLite on internal app-private
persistent storage; do not place it in shared storage, tmpfs, or a database
subject to backup rollback. Never substitute a raw bearer after failure.

Snapshot capture and restore have a separate contract: use only provisioned,
verified Linux tmpfs with protected/negligible swap and an explicit lifecycle.
On Android with no usable private tmpfs, **capture and restore are unavailable**.
Pairing, heartbeat and scoped transfer of ciphertext can be tested independently;
do not redirect plaintext staging to the Termux app home or shared storage. An
encrypted staging backend would require separate implementation and review. Do not
grant root, mount filesystems or weaken the guard just to make a test pass.

Before any changes to a live Termux node, verify a private local backup from that
device. Record evidence separately for Workerd in a test environment, Workerd on
Kilo, Cloudflare's real runtime, R2, and native Termux. A working readback from
the Cloudflare management API does not tick the runtime or device boxes.
