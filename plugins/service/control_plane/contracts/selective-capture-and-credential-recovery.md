# Review acceptance: selection and credential recovery

- [ ] E / R-11: implement the default filtered capture, connector-only, and
  custom capture. The four modes currently exist only in preview. Capture may
  accept explicit all with no filters; all other modes, omitted mode, and any
  filters must fail closed, never fall back to a full database. Preview does not
  grant authorization. A connector-owner configuration metadata projection is
  not a complete filtered export.
- Before enabling selective writes, create an isolated logical database via
  a reviewed, schema-versioned allowlist. Copy only approved rows and columns
  in one transaction, with explicit dependency closure (including foreign keys,
  owner/ACL relations and trigger/index semantics). Block unknown entities,
  unresolved scope or missing parents. Verify the target schema, foreign keys,
  row counts and exclusion of secrets/history/old SQLite pages before encryption.
  Do not publish malformed or partially filtered outputs.
- R-10: an authenticated owner view can show the non-secret refresh status.
  For reauthorization_required, show **Perlu otorisasi ulang** instead of
  Retry, Fail over, or automatic recovery. After owner confirmation, reconcile
  at the provider or revoke the old lineage and reconnect the account as an
  explicitly authorized new lineage. Keep the old tombstone and audit outcome;
  clear the UI only after the authority confirms the result. The status
  contract is implemented; provider reconnect UI and runtime wiring are not.
- R-12: Wick master vault APIs use Go strings for plaintext. These values
  are immutable and cannot be reliably zeroized; compiler copies and garbage
  collection can extend residual exposure. Process-memory compromise, core
  dumps, debugging and unprotected swap can expose values while the process
  is unlocked. Do not log or persist plaintext; minimize lifetime and copies,
  restrict process access, and disable/core-limit dumps and protect host swap.
  Do not claim zeroization without a separately reviewed byte-oriented API.
