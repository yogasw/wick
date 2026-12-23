# Wick Control Plane

## Shipped as a plugin, not part of core

Everything Control Plane lives here, in the `control_plane` service plugin:
the Go node-side libraries under `internal/` (owner approval, node client,
snapshot capture/restore, R2 sync staging, credential portability), and the
Cloudflare Workers (`worker/`, `kms/`, `sync/`) plus the `dashboard/`. Wick
core imports none of it; only the hybrid PQ encryption stays in core.

Build and install like any service plugin:

```sh
wick plugin build --kind service control_plane --target linux/amd64
<app> plugin install ./bin/control_plane-<version>-linux-amd64.zip
```

Under wick it serves one read-only route for signed-in **admins**:
`GET /x/control_plane/v1/sync/preview?mode=connector` (same query format as
`syncplan.OwnerPreviewHandler`). Set the `sqlite_path` config on the plugin
page to this node's Wick SQLite file; empty keeps the preview off. The admin pairing page contacts only the explicitly pinned Gate device origin for identity enrollment and heartbeat. The plugin does not contact R2 or a KMS or write the Wick application database; the other pieces stay library code until their gates in `contracts/rollout.md` are met. The same binary runs the CLI preview: `control_plane preview -db …`.

In Gate, open **Devices → Pair device**, enter a device label and generate a one-time pairing token. On Linux Wick, open **Admin → Advanced → Wick Control Plane**, paste the token and confirm the protected storage exclusions if prompted. Wick reads the HTTPS origin and exact workspace, creates its local identity if needed, and enrolls with proof of key possession. The first device with the token can claim it; it expires after five minutes. Copy it only to the intended device. If a build version is configured, Wick also verifies a heartbeat automatically. The standalone [native pairing and heartbeat commands](NATIVE_PAIRING.md) remain an alternative for operators. Opt-in automatic heartbeat from the plugin must not run concurrently with a CLI supervisor. Device pairing does not enable R2 sync.

## Cloudflare side: one command

```sh
cp deploy.env.example deploy.env   # fill in once, see the comments inside
./deploy.sh --dry-run              # build and validate, uploads nothing
./deploy.sh                        # KMS, signer, then dashboard + management
```

Three Workers, kept apart on purpose: the management Worker (registry
`/v1/*` and the owner dashboard, served from the same origin), the private
command signer (holds the signing key) and the KMS. Merging the signer or KMS
into the management Worker would put their keys in the internet-facing
Worker. `deploy.sh` wires the service bindings, sets the variables from
`deploy.env`, checks the signer secret before management goes out and stops
at the first problem. `DASHBOARD_MODE=readonly` in `deploy.env` makes the
owner view read-only, enforced by the Worker. Snapshot revocation (`SNAPSHOT_REVOKER`) is not wired
yet, so a revoke shows the snapshot step as pending.

## Dataset preview

This directory starts the Control Plane with a local, read-only SQLite dataset
preview. The preview is an input to the future dashboard, not a backup, an
upload plan that grants permission, or a way to activate remote KMS.

The Control Plane works on SQLite Wick nodes only. Its node-side stores,
previews, projections and snapshots use SQLite-specific SQL and file-level
capture; a Wick instance running on PostgreSQL (`DATABASE_URL`) cannot be
enrolled, backed up or restored through it.

An isolated [PostgreSQL Data Table delta pilot](internal/pgdelta/README.md)
records and replays scoped row changes into detached storage. It does not
change the SQLite-only runtime, install automatically, or wire PostgreSQL to R2.

## Preview with synthetic data

From the repository root, using the repository's Go toolchain:

```sh
go run ./plugins/service/control_plane preview -db /path/to/test-wick.sqlite
go run ./plugins/service/control_plane preview -db /path/to/test-wick.sqlite -mode connector -count
go run ./plugins/service/control_plane preview -db /path/to/test-wick.sqlite -mode custom -include connector_accounts
go run ./plugins/service/control_plane preview -db /path/to/test-wick.sqlite -mode all
```

| Mode | What the preview selects |
|---|---|
| `exclude` (default) | Classified DB tables except classified history, logs, worker runs and short-lived jobs. Use `-exclude` to omit more. |
| `connector` | Classified connector records, including tables that can hold connector credentials. |
| `all` | All logical application tables discovered in the main DB, including unclassified tables and history. Rejects hidden filters. |
| `custom` | Explicit tables or groups and known dependencies. Conflicting exclusions are errors. |

The catalog is intentionally partial. Unclassified tables are visible. The
default preview does not select them and reports that review is needed. With
`all`, those tables are selected and still flagged for review. These outputs
do not authorize sharing or restore; there is no execution path for either.
Mode `connector` does not implicitly select the local `users` table. A later
transfer will need explicit source-to-destination owner mapping, and must
project out identity data that is not required. It must also project only
the relevant connector-owned rows from the shared `configs` table and map
destination access policy before enabling the connector. Preview reports these
missing prerequisites and flags selections that include sensitive configuration.
Use `group:history` or `table:history` if a group and a table share a name.

A local snapshot codec now seals a consistent SQLite image using a separate
dataset key and authenticates expected workspace, dataset, source node,
generation, and key version. The 32 MiB plaintext limit is intentional until
a streaming design is tested. No production key, selective exporter, remote
manifest, or R2 integration is supplied by this codec.

Only table names, policy decisions and optional counts are serialized. SQLite
is opened in read-only, query-only mode with a single read transaction; no row
values, tokens or credential objects are returned. Counts are off by default
and can scan large tables. The report does not include SQLite implementation
tables, views or files outside the DB. Physical snapshot coverage is a separate
contract; do not use the table list to construct a full restore.

## Implementation order

1. Complete a schema and credential portability inventory using fixtures.
   Lock the API contract and add a dashboard preview for the four scope modes.
2. Add an authenticated, encrypted snapshot pipeline on synthetic data first.
   Introduce immutable R2 manifests, integrity and replay tests, and keep
   uploading a backup distinct from granting a receiving node access.
3. Pair isolated nodes and add external one-time unlock approval. Prove
   Worker/Go interoperability against #1500's formats before integrating
   remote KMS. No fallback to local keys after choosing remote mode.
4. Add connector identity mapping, credential import, single-owner token
   refresh, revocation, audit, and full restore tests on two isolated nodes.
5. Run dashboard accessibility and mobile tests and disaster recovery drills
   before any explicitly authorized pilot or production activation.

No new server routes, runtime defaults, cloud deployments or key migrations
are included in the preview. Do not retire legacy encryption keys based on an
inventory or a successful health response.

### Bounded full SQLite capture on an isolated node

`snapshot.CaptureSealed` takes a logical, read-only source capture with
[SQLite VACUUM INTO](https://www.sqlite.org/lang_vacuum.html). It includes
committed pages in the source WAL without manually copying or checkpointing
sidecars. It can change implicit rowids, so it is not a forensic page copy.
A capture may delay a concurrent checkpoint while its read is active.

Use a dedicated, trusted Linux tmpfs staging root (operator must ensure swap
is disabled or encrypted). Capture stages plaintext only inside a newly
created private directory, fails closed on other filesystems, and removes
staging on success or failure. It will not fall back to disk-backed scratch.
The caller receives only an encrypted full-scope image. The full capture is
bounded to 32 MiB at the source preflight and at encoding, and has a 30-second
database deadline. Growth during capture may hit the staging mount limit;
size the dedicated tmpfs accordingly. A process kill or system crash may leave
a private staging directory behind; add validated stale-staging recovery,
verified swap policy, and an enforced mount quota before unattended runtime
use. No unbounded or filtered raw export is
enabled by this path.

The synthetic two-DB acceptance test pins a committed source row in a live
WAL, seals and signs an image for an isolated receiver, checks SQLite
integrity, and applies the fixture row through transactional replay twice.
It does not start a restored Wick instance or use actual account data.

The opt-in local `CaptureFullStream` uses Tink Streaming AEAD to seal the
consistent image without allocating the whole SQLite file in the Go heap.
The integration fixture captures and verifies more than 32 MiB from a live
WAL. This still stages a full image on trusted tmpfs and does not bypass the
scratch resource budget. The streaming format is separate from the current
bounded R2 format. A separate signed stream grant binds the exact ciphertext, size, generation,
key epoch and intended receiver before returning a decrypted staging path.
Remote transport, verified authority bindings, production scratch policy and
durable replay integration for this format are still required. No streaming
R2 upload or production restore is provided.

## TypeScript

The Workers (`worker/`, `kms/`, `sync/`) are written in TypeScript using only
erasable syntax, so Node 24+ runs the `.ts` files directly (tests and smoke
scripts need no build step) and Wrangler bundles them for deploy.

```sh
bun install        # TypeScript + Workers types, dev only
bun run typecheck  # tsc --strict over the Worker sources
bun run test       # node --test over worker, kms and sync
```

Sources are strict-typechecked; tests and smoke scripts are TypeScript too
but are not typechecked (they feed deliberately malformed input). Workerd smoke
scripts embed the sources through `tools/worker-module.ts`, which strips the
types and serves each file under its `.mjs` module name.
