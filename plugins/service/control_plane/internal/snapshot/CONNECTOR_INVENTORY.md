# Narrow connector inventory export

The opt-in dataset connector_inventory_v1 exports only explicit, exact
connector IDs authorized by a trusted source/scope ACL callback. The output
contains two purpose-built SQLite tables, sync_connector_inventory and
sync_operation_inventory. Allowed columns are connector ID, kind, source
disabled flag, and related operation key, source enabled/admin-only/system
disabled flags. Source IDs and operation relationships are exact and case-sensitive.
One read transaction provides a consistent source view; authorization is rechecked
before returning.

The input requires ordinary SQLite connectors and connector_operations
tables with current required columns. The output is a newly initialized database
on verified tmpfs with checked constraints, foreign keys, and structural
integrity. No source pages are copied. It does not include account credentials,
config values, users, owner/ACL records, custom definitions, display text,
history, provider details, arbitrary extra columns, or config material.
The destination schema cannot be activated as a Wick database. Selected
identifiers and availability metadata remain sensitive and should be sealed
and handled according to the granted dataset scope.

This slice is not the entire Connector Only mode, excluded/default export,
custom export, or credential portability. Do not change the generic filtered
capture gate or automatically fall back to all. A future coordinator should
use this distinct dataset key and explicit authorized row selection, then seal
as inventory, never bind or restore it as a complete Wick SQLite archive.
