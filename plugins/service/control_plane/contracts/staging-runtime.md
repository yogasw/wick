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

## Cloudflare execution smoke without an HTTP route

The separately provisioned synthetic canary can exercise Cloudflare runtime
features without enabling a public endpoint. Give its handler a fixed expiry
and an unguessable per-run result key, bind only the canary R2 bucket and its
own SQLite Durable Object, deploy only that throwaway Worker with public ingress
and previews disabled, and use a handful of calendar-specific Cron runs. Arm a
separate cleanup before adding Cron. The handler always returns 404 to HTTP,
verifies the exact stored synthetic fixture, checks the name and a storage
readback from its named Durable Object, and records an idempotent result marker
in the canary bucket. Verify the result nonce, timestamp, and test checks through
the authenticated management API. Remove just the temporary schedule once
confirmed, checking that no unrelated schedules were touched. Do not reuse any
production bucket, route, secret, or actual dataset. This smoke does not authorize
the control-plane build, invoke the production services, or simulate Termux.

For a native device with Python and enough space, run
`python3 plugins/service/control_plane/tools/device_preflight.py` from a checked-out copy.
This uses a temporary synthetic database in the app-private home, reports whether
a candidate scratch path actually sits on tmpfs, and does not contact the
network. `--backup` explicitly makes and verifies a private **core-only** SQLite
backup with any supported config/key files, without stopping Wick. It is not a
backup of workspace files, plugin payloads, external credentials or remote
stores, so do not treat it as rollback coverage for unrelated changes.
Run `python3 -m unittest discover -s plugins/service/control_plane/tools -p '*_test.py'` for the synthetic helper tests.
