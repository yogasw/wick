# Connector metadata join (internal core adapter)

This API is deliberately unbound. No HTTP, MCP, public plugin operation,
scheduler, credentials, or remote storage activation is provided by it.

The trusted core runtime must supply a grant verifier that authorizes the
exact local stable mapping for capture, and validates the current recipient
grant, signed receipt and encrypted logical revision for apply. It must
choose a fresh canonical local UUID for a previously absent mapping and
derive the local owner from approved local identity. It must also resolve
concurrent logical heads before requesting apply. A remote JSON boolean
or an unconditional callback is not a verifier. Retry is authorized again.

New rows require a locally approved admin/owner, a registered non-fixed
kind, and a fresh explicitly mapped UUID. They are disabled, with every
sharing, OAuth and session-config flag off; no configuration or credential
values are created/imported. Normal local configuration reconciliation can
be performed later. Existing mappings only change the label with an exact
prior-label CAS and preserve all other state. A changed owner, kind, mapping
or prior label is a conflict. No deletes are applied.

The migration adds two local tables (`connector_join_mappings`,
`connector_join_receipts`). Their rows commit in the same transaction as
the connector mutation. They are destination-local application evidence:
do not replicate them into another workspace/device or use a sender's
mapping/receipt journal as local authority. A prior acknowledged operation
does not recreate a locally deleted row. Restoring a same-device database
must preserve these journal records and revalidate active grant authority.

A full snapshot is disaster recovery, not a join or combine mechanism. The
detached logical metadata projection stays narrowly typed; no shared UI
setting is applied by this adapter because the current configuration service
does not provide a transactional CAS with the receipt journal/cache.

Remaining integration: trusted grant/receipt verification and stable mapping
resolver in the core runtime; secure private worker grant and delivery
transport; source/recipient orchestration and conflict selection; tests in
a controlled provider environment; explicit review of live rollout.

A companion core config adapter (`internal/configs/replica_ui.go`) handles
only the allowlisted boolean `config_groups_collapsed`. It requires explicit
local preparation, an independently verified receipt/grant callback, prior
revision and expected local value. The value, receipt and revision advance
in one DB transaction, followed by normal cache update/change hook. Ordinary
local writes of this setting share the narrow lock. A replay of an old receipt
never overwrites a newer local change; conflicting local value fails closed.
The setting may be mapped to one workspace only. SSO, paths, credentials and
other settings are not enabled by this adapter. No public API or production
runtime binding is introduced by these core methods.
