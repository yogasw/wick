# Private R2 usage metadata

The protocol-neutral module `storage-metadata-entrypoint.ts` exposes a **named private RPC**
entrypoint, `StorageMetadata`, for the reviewed private storage Worker to re-export. It exposes `usage()` for the immutable backup destination and `temporaryUsage()` for the optional, separate private temporary upload bucket. The
management Gate must bind that entrypoint as `STORAGE_METADATA`, never bind
the ciphertext read/write entrypoint to its metadata page. There is no public
URL, no account-wide Cloudflare token, and the browser never receives object
names, contents, keys, credentials or provider errors.

The metadata entrypoint uses the deployment's dedicated private
`METADATA_BUCKET` binding, targeting the approved immutable destination. This does not enable the legacy bounded ciphertext path or provision its `SNAPSHOT_BUCKET` binding. An operator must verify that the non-secret
`METADATA_BUCKET_NAME` variable matches the actual R2 binding in the deployed
version before connecting Gate. Use a dedicated bucket for one deployment;
the aggregate covers the bucket, not a tenant-filtered shared bucket. When temporary storage is used, configure the distinct `TEMPORARY_METADATA_BUCKET` binding and `TEMPORARY_METADATA_BUCKET_NAME` verified label. It is not a development environment; this is the temporary encrypted upload area.

Illustrative deployment configuration (not an install command or a provisioned
bucket):

```toml
# private storage Worker
workers_dev = false
preview_urls = false

[[r2_buckets]]
binding = "METADATA_BUCKET"
bucket_name = "<owner-approved-private-bucket>"

# Optional private temporary upload area (distinct from destination)
[[r2_buckets]]
binding = "TEMPORARY_METADATA_BUCKET"
bucket_name = "<owner-approved-private-temporary-bucket>"

[vars]
TEMPORARY_METADATA_BUCKET_NAME = "<same-verified-temporary-bucket-name>"
METADATA_BUCKET_NAME = "<same-verified-bucket-name>"
```

For Gate add **only** the private service binding after approval:

```toml
[[services]]
binding = "STORAGE_METADATA"
service = "<reviewed-private-storage-worker>"
entrypoint = "StorageMetadata"
```

The authenticated owner route `GET /v1/storage/status` exposes either
unconfigured, unavailable, or validated bucket metadata. If the private RPC supports temporary usage, it includes a separate `temporary` status object using the same schema. Read and provider failures are independent; a duplicate destination label is rejected for the temporary role. If the deployment
has a separate owner-ingress allowlist, add the exact GET route to that
allowlist only (do not expose it on the device hostname). No new grants or
uploads are made. Existing pairing, registry and sync flags are unchanged.

The scan returns only total observed bytes, object count, a completeness
flag and check time. Each read is bounded to five pages of 1000 objects;
an incomplete scan is a lower bound. It is not an atomic or billed usage
figure. A per-isolate 60-second cache coalesces concurrent calls; errors do
not produce an empty-bucket success. No GET/PUT/delete/listing keys cross the
RPC boundary. R2 requests may incur Class B operations; limit automatic checks
to page visits/manual refresh.

This capability does not establish production storage authorization or native
delivery. Keep sync disabled until the authority, private transport, receipt
and isolated provider restore rollout are approved. Do not attach a real
bucket without owner approval.

See [Private R2 rollout review](PRIVATE_R2_ROLLOUT_REVIEW.md) for the staged service graph, streaming limits, and acceptance gates.
