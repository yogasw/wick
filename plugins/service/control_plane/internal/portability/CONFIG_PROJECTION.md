# CP-01: ordinary connector configuration inventory

`ProjectConnectorConfigMetadata` is a metadata-only SQLite projection.
Pass exact connector instance IDs already authorized by the server and a
read-only transaction on a synthetic or authorized local snapshot. The
projection counts only rows whose owner exactly equals
`connector:<authorized connector id>`, with binary comparison. Each result
reports its row count and how many secret flags are set or unknown. A scoped
connector with no settings reports zero; a missing connector invalidates the
scope rather than silently returning partial results.

Neither configuration keys nor values are selected, even for rows not marked
secret. Stored flags do not certify whether a value is safe to copy. Instance
settings are distinct from per-user OAuth accounts and custom MCP
credentials, which this projection does not query.

This is not a backup export, ACL check, or portable import. A later
authenticated Wick integration must derive the allowed instance selection
from actual tenant/connector ACLs plus an explicit transfer grant, verify
connector type and owner mapping, approve a schema-based field allowlist, and
encrypt any explicitly authorized value without exposing it in diagnostics.
