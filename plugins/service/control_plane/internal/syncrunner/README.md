# Native scheduler candidate (not active)

The already-enrolled Linux node heartbeat CLI owns an exclusive private
state lock, a protected resumed session and a durable sequence DB. A future
activation explicitly opens a verified file-backed source, installs the
transaction spool migration and core writer fence, independently verifies current private transport health, validates selected scalar
projection baseline and policy, then constructs Runner and a SyncJournal
on the protected sequence database. Only that single node supervisor may
call Serve. The current Module is admin-preview-only and auto-offable; no
background goroutine, new CLI flag, database opening or readiness bit has
been wired into its production Register or ordinary heartbeat.

Baseline publication via SendChunkedBaseline is a separate privileged
operation. Successful ciphertext receipt alone does not prove the detached
receiver's exact approved scalar projection or writer fence; authorize,
verify and register the projection with RegisterSourceBaseline first. A
missing/mismatched baseline never triggers another whole snapshot. PostgreSQL,
full Wick database CDC, legacy source writers, and edits of unsupported
dataset types are not supported by this runner.

The synthetic test uses actual file-backed source and detached replica, exact
ciphertext spool and receiver signatures with a test-only authorization stub,
including a lost publication response, reopening the source, revocation and
atomic ACK/prune. It also uses an enrolled loopback TLS session and durable
SyncJournal to exercise scheduled and owner-request passes sharing one FIFO.
The real storage/provider transport, core durable writer fence, authority
policy, trusted receiver and restoring production Wick remain rollout blockers.
