# Wick Control Plane

This directory starts the Control Plane with a local, read-only SQLite dataset
preview. The preview is an input to the future dashboard, not a backup, an
upload plan that grants permission, or a way to activate remote KMS.

## Preview with synthetic data

From the repository root, using the repository's Go toolchain:

```sh
go run ./wick-control-plane/cmd/preview -db /path/to/test-wick.sqlite
go run ./wick-control-plane/cmd/preview -db /path/to/test-wick.sqlite -mode connector -count
go run ./wick-control-plane/cmd/preview -db /path/to/test-wick.sqlite -mode custom -include connector_accounts
go run ./wick-control-plane/cmd/preview -db /path/to/test-wick.sqlite -mode all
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
