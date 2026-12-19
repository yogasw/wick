# Owner-approved refresh recovery

An uncertain expired attempt still may have rotated its upstream credential.
The dashboard demo exposes recovery instructions and never retries the attempt
or sends an owner mutation. It asks the owner to reconnect through Wick's
connector settings, then wait for confirmation; it does not collect a token.

The server-side planning boundary accepts only the current expired lineage
and fence. A trusted verifier must check current owner permissions, verify a
new authorization for the same provider account, and reserve an unused
lineage. The caller must persist the old tombstone and new credential/lineage
in one compare-and-set transaction. No provider URL, credential store,
OAuth callback, production status route or provider mutation is implemented
by the planner.
