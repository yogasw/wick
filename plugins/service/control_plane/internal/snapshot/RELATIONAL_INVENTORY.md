# Relational inventory selection (R-11 / G3)

This is an explicitly partial inventory, not an application backup. It uses
the dedicated authenticated dataset scope relational_inventory_v1. A trusted
authority must allow the exact source, destination scope, and each requested
workflow ID and data-table slug. Scope is checked before reading and before a
completed image is released.

| Mode | Reviewed behavior |
| --- | --- |
| default | Both reviewed metadata groups, and explicit allowed IDs for each |
| exclude | Omit one of the reviewed groups and request IDs only for the retained group |
| custom | Select one or both reviewed groups and specify exact allowed IDs |
| omitted, unknown, full, or mixed filtering | Reject; never fall back |

The workflow group contains only ID, source enabled flag, version, and
associated test case IDs (not names, bodies, revision history or environment).
The data-table group contains only slug, strict/lax mode, associated row IDs
(not schemas, access policy or arbitrary data). The fixed output tables are
strict and enforce foreign keys. The source requires ordinary persistent tables
with all selected columns and compatible row types; views, absent shapes,
unknown groups, unresolved IDs and inconsistent relations fail closed.
Unknown or unselected columns in an otherwise supported table are never read.
The scratch image is new SQLite on verified tmpfs; no source pages, deleted
records, DB backups, WAL, connector data or credentials are copied.

This does not implement general default-filtered, custom, or exclude backup,
restore, or connector-credential movement. Keep the generic full capture
gate unchanged. To integrate with the coordinator, bind this exact dataset and
authorization policy, seal as an inventory-only object, and do not grant
offline Wick installation for this dataset.
