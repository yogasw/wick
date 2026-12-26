# Plugin-first acceptance

This checklist tracks the architecture change separately from
[native runtime E2E](NATIVE_RUNTIME_E2E_TODO.md). A local fixture passing does
not establish live recovery, replication, or deployment. Record the exact
revision, command, and result for each check, including skipped checks.

## Boundaries to preserve

- Wick owns verified executable admission, passkey and local authorization,
  SQLite lifecycle, credential vault and transactions, and verified
  pre-database key release. No plugin may grant itself authority.
- Control Plane owns pairing and heartbeat behavior, snapshot and incremental
  transport, restore orchestration, logical delivery and Data Match, and
  Gate/Worker/dashboard behavior.
- Secure Exchange remains an independent plugin. Existing pins, service
  identity, release validation and fail-closed handling must remain intact.
- Existing pairing and installer entry points and trust configuration remain
  compatible; no forced migration, data reset or new Worker.

## Acceptance matrix

| Check | Evidence required |
| --- | --- |
| Wick without Control Plane | Actual core executable starts with a fresh isolated app home and database, no Control Plane binary or trust file, healthy local DB, and no Control Plane request. |
| Generic plugin lifecycle | Install the local verified archive, enable, disable and update without replacing the Wick binary; reject an invalid manifest/binary. Verify legacy installer shortcuts separately using the shell fixture. |
| Pairing compatibility | Exact current and legacy entry points on an isolated local setup; token input is not exposed in arguments, env or logs. No unsupported executable or capability proceeds. |
| Replica trust | Default-off behavior, configured path, exact legacy fallback and denied invalid ownership/symlink/input; host authority, scope and local write checks unchanged. |
| RKMS boot and recovery | Verify the pinned provider and consumer, legacy compatibility, failing identity/hash and bad release cases, no unauthorized release and no unverified path-based execution. Do not use live keys for fixtures. |
| Backup and restore | Verify private ciphertext upload, authenticated partial resume, detached restoration and signed import receipt on the authorized recipient. |
| Physical delta | Verify an independent signed generation greater than one, in addition to synthetic capture/replay checks; a no-change cycle is not a receipt. |
| Logical sync and Data Match | Verify both peers’ exact approved mapping, signed cursor movement and independent current matching proof. |
| Other plugins and rollout | Run affected core/plugin/Worker tests and actual builds. Record baseline/executor failures separately. Require approval before merge to develop or deployment. |

## Scope separation

Core terminal/passkey prerequisite #1528 was merged into develop at
`7aed6ea6`; #1520 feature branch incorporated it at `9a072b3b` without
changing the verified feature tree `6b569b1c`. This removes the standalone
global-auth delta from the PR comparison, not from Wick. It is not a deployment
or acceptance result for the additional changes.

## Compatibility limits

- `plugin control-plane-status`, `plugin control-plane-pair` and
  `--control-plane` stay as compatibility aliases. New Linux installations
  can use the verified service setup command and the explicit `--with-service`
  option. This is not automatic pairing and does not enable an installed
  disabled service.
- Existing RKMS bootstrap files without a protocol keep the pinned legacy
  command. The owner can select the fixed native release protocol with a
  compatible pinned executable; an unknown protocol fails closed.
- Secure Exchange is still the only supported independent remote connector
  consumer. The connector manager does not grant this role from plugin
  manifests or expose the bootstrap locator to other connectors it spawns in
  remote mode. This is not an isolation claim about shared UID code or other
  launcher types.
- The intent is to update a plugin independently within these compatible,
  tested contracts. A change to the core security or Host API contract may
  still require a matching Wick build.
