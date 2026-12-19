# Reviewed data-table scalar content

The opt-in datatable_scalar_v1 scope exports explicitly reviewed bool and int
cells from a strict Wick data table. SQLite CreatedBy must match the expected
owner and the raw schema JSON hash must match an independently approved schema.
The authority still must authenticate the owner and permit the exact source,
destination, pinned schema, table slug, row IDs and column allowlist. Ownership
alone does not grant read or transfer rights. Row-filter policies other than
none are unsupported; never infer creator-level permission from a table row.

Supply either a nonempty include list or a nonempty exclude list applied
only within the explicitly reviewed ID allowlist. Missing or duplicate cells,
missing rows, duplicate row requests, stale schema, unsupported scalar type,
or unknown source tables fail closed. A separate SQLite file on verified tmpfs
receives only selected numeric/bool cells and minimal row/column identifiers
with referential/structural verification. Never copy raw JSON, metadata,
credentials, owner records, deleted bytes, or an unfiltered database.

This is not a complete data table backup or a valid Wick SQLite restore.
No coordinator wiring or allowlist is registered by this package. A production
integration must obtain the real actor/destination policy, provision an
approved schema digest and exact selected rows/columns, encrypt the resulting
partial dataset, and reject it from the Wick restore/install routes.
