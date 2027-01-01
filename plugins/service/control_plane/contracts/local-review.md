# Reproduce the Control Plane review locally

Run from the repository root with Go 1.26+ and Node 24+:

    bash plugins/service/control_plane/check-local.sh

This uses synthetic data, runs the scoped Go race tests and vet, and runs
the Worker, KMS, storage, and dashboard Node tests. Do not point fixtures at
a real account or SQLite database. Keep test package output separate from
full Wick builds, which require the normal repository generators.

Optional runtime checks:

- `WORKERD_BIN=/absolute/path/to/workerd bash plugins/service/control_plane/check-local.sh --workerd`
  adds local Workerd/SQLite integration, with synthetic identities and simulated
  storage only. Choose a free loopback `WORKERD_TEST_PORT` if needed.
- With the dashboard lockfile dependencies and Chromium already installed,
  add `--browser` for the demo and read-only owner browser suites.

Record the commit SHA, tool versions, exact command, tests skipped and any
failure with each review. A pass is not staging-account approval, R2 evidence,
a live connector activation, or authority to sign off a production pilot.

## Streaming dependency and release boundary

Retain the pinned upstream Tink implementation in the main Go module while the
capture, snapshotstream and coordinator packages share internal interfaces.
This adds module-resolution/test cost even when the normal Wick binary does
not import this staging path. A later module split needs its own standalone and
integrated CI, import-boundary decision, and unchanged artifact verification.
This is not approval to wire the streaming codec to production or to introduce
a second long-term archive format.
