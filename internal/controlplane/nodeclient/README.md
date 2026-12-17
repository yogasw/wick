# Management node client

This package handles the node side of the management Worker v1 protocol. It
does not own the dashboard login, issue owner-side pairing tickets, run
commands, enable remote KMS or upload data.

1. Provision the expected workspace and HTTPS origin from a trusted source.
   Generate the device ECDSA P-256 key locally. Compare the RFC 7638 public-key
   fingerprint out of band with the owner before a pairing ticket is issued.
2. Use the one-time ticket with `Client.Enroll`. The endpoint validates the
   fingerprint and proof over the exact workspace, ticket and platform. Never
   retry enrollment automatically after an ambiguous response; verify the
   registry and request a replacement ticket as appropriate.
3. Supply a `SequenceAllocator` that atomically reserves a positive sequence
   and commits it durably before returning. Bind it to the workspace and node
   ID. Keep one active process per enrollment. A failed HTTPS request can have
   reached the server; retries must allocate a fresh sequence.
4. Call `Session.Heartbeat` using the returned in-memory session. No redirect,
   bearer persistence or response-derived endpoint is used. Do not serialize
   secrets or add them to diagnostics.

Restart recovery requires an independently reviewed protected credential store
and durable counter implementation; this package intentionally does not write
production credentials to disk. A TLS fixture covers the Worker signing
format, fresh sequence on retry, response bounds, secret-safe errors, and
redirect refusal. It does not prove internet staging or Cloudflare Access
deployment.
