# Full-database physical SQLite delta candidate

The page diff/replay pilot works on **immutable detached SQLite images**,
not a live database or raw WAL tail. It sends only changed pages in a
strictly ordered generation, plus target size and exact image digest. A
shrink truncates the detached target; growth requires every new page. A
page-size change, missing base, corrupt page, out-of-order/repeated
generation or mismatched whole image fails closed. There is no automatic
full-network fallback.

This would cover all database tables and opaque encrypted credential
bytes at backup boundaries, including inserts, updates, deletes and
schema changes. It coalesces changes between consistent capture points;
it does not retain a separate event for every intermediate SQL
transaction. Individual commit FIFO would need an independently reviewed
native WAL/checkpoint ownership mechanism, not external WAL tailing.

The current normal capture uses VACUUM INTO, which may reorder pages on
each capture. Do not use it to claim efficient page deltas. A production
physical chain needs a reviewed page-preserving SQLite online backup
implementation for generation one and subsequent capture. The currently
pinned SQLite wrapper does not expose a supported online-backup method;
a safe typed native adapter or dependency update and file-backed WAL
concurrency tests are prerequisites. Use a dedicated bounded RAM scratch,
verify the source lifecycle lease, cache only an encrypted/authenticated
previous page-hash index and target digest after durable receipt, retain
the exact encrypted delta for retry, and atomically advance the local
checkpoint only after a verified remote receipt. A missing index pauses
sync. Restore replays into a separate protected output, checks resulting
whole digest, SQLite integrity/FK/schema, and only then installs a
detached recovery directory. Never replay into the live Wick DB.

Synthetic detached test: 1,650,688-byte SQLite image with DML, ALTER,
opaque 512-byte credential BLOB and rolled-back write required 24,576
bytes of changed pages (approx 1.5% before encryption/metadata). Result
matched every byte, SQLite quick_check and opaque fixture value. Corrupt,
missing, extra, wrong-base/target and generation replay/gap were denied.
No live data or R2 was accessed. Local full capture/read I/O still costs
resources; choose a conservative configurable interval based on Kilo
load rather than a default repeating full network upload.
