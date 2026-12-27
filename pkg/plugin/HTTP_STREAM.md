# Mounted connector SSE transport

This capability is opt-in. A fixed connector declares an existing exact public
POST mount in both `Module.HTTPRoutes` and `Module.HTTPStreamRoutes`. Manifest
validation rejects unknown, duplicate, non-POST and non-public stream routes.
Existing mount scopes and per-route approvals still apply. A stream request
uses header `X-Connector-Stream: 1`. It is not an authentication credential.

The host forwards the bounded body and existing sanitized headers to a separate
server-streaming gRPC method. The worker revalidates method, path, route
declaration and public auth mode. An opted-in handler must authenticate its
own narrowly scoped request (e.g. a Browser Bridge bearer), and can call
`plugin.HTTPStreaming(r)` to distinguish the actual transport from a unary
recorder. Do not authorize operations from this header alone.

A successful response must use `text/event-stream`; the host forwards headers
once and flushes bounded chunks as they arrive. The existing graceful-drain
middleware recognizes this content type. Normal HTTP mount requests still
use the original unary RPC; no handler can opt itself into streaming by
returning a MIME type on that path.

Limits: 64 active streams per host process, at most eight declared routes
per connector, 64 KiB request, 16 KiB body frame, 256 KiB total response,
60-second lifetime including body admission, five-second HTTP read and write deadlines. An oversized declared body is rejected before admission; an incomplete timed-out body is rejected with 408 and cannot keep its slot indefinitely. A fully read body clears the read deadline before streaming; rejected HTTP/1 bodies close with the read deadline still enforced. Slow-client failures
cancel the RPC. Current host route permission and enabled instance are
rechecked per frame and during idle periods at five-second intervals. No
HTTP hijack, arbitrary request stream, URL bearer or new public mount is
introduced. Successful stream consumers must independently authenticate
their next authoritative operation; a wake event is not a command.

Tests:
- `go test ./pkg/plugin -run 'TestHTTPStream|TestConnectorHTTPTransport'`
- `go test ./internal/pkg/api -run 'TestConnectorStreamExactMount|TestConnectorRemount|TestConnectorWakeStreamDrain'`
