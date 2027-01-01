# Private v2 promotion seam

This lab module copies a bounded authenticated v2 multipart attempt into the Go
canonical immutable namespace using the provider's FixedLengthStream and
conditional R2 put with SHA-256. Stage and immutable bindings must be separately
provisioned. The independently authenticated authority must verify the exact
source and destination scope, key epoch, retention and replay state; this
module does not authenticate an actor or choose a bucket. Distinct JS bindings
alone do not prove distinct provider buckets or retention policy. The default
ciphertext limit is 160 MiB; an isolated trial must explicitly set the same
trusted `maxCipherBytes` budget for staging and promotion (hard limit 192 MiB).
Neither a request nor provider object metadata may change the budget.

An uncertain PUT result never produces a receipt. A later authorized attempt
uses the same canonical key and conditional create, and independently streams
and verifies the stored object. It neither overwrites a conflicting key nor
deletes staging or immutable objects. Cleanup of obsolete attempts is a
separate action. The read-back receipt is only acceptable input for signing a
v3 publication grant and monotonic CAS in the trusted publisher. Recheck
authorization at the point of use; provider writes and ACL decisions are not
one transaction. Scope must come from trusted policy, not from object metadata.

No route, deployment, live authority binding, provider test or change to the
bounded v1 path is included. Provision and verify real binding/retention,
provider memory/CPU/stream limits and end-to-end signed publication in separate
isolated staging before making the seam operational.
