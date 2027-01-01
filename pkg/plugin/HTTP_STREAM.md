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

## Opt-in duplex connector relay

A fixed connector can separately declare an exact public GET mount in
`Module.HTTPRoutes` and `Module.HTTPDuplexRoutes`, and implement
`Module.HTTPDuplex(ctx, path, session)`. This optional transport does not
change existing POST SSE/unary routes. The host and leased worker independently
verify the exact declared route; it requires separate existing public mount
permission approval for that GET route. An ordinary HTTP request to an
opted-in duplex route is never forwarded as an upgrade or unary operation.

The host accepts only a WebSocket upgrade from a syntactically valid
Chrome extension Origin, with exact subprotocol
`wick-connector-duplex-v1`, no request body or URL query. Origin/protocol
are not authentication. The worker **must authenticate the first JSON
message**, including its own exact lease/device/version/session policy, before
sending app frames or accepting commands. No request Cookie, Authorization,
Origin, user identity, query or arbitrary headers are forwarded to the
worker; messages are excluded from normal operation history.

The host bridges one reader and one writer to a separate bounded
bidirectional gRPC method. 64 concurrent slots, 5s admission/first-frame
read/write deadline, 15s subsequent read deadline, 60s total host lifetime,
64KiB UTF-8 JSON text frame, 16MiB total each direction, no binary frames,
compression or unbounded message queue. The worker verifies the same bounds.
Every frame and one-second idle check revalidates current exact mount
permission and connector instance. Context cancellation closes both
directions and releases the leased worker. HTTP hijack is already excluded
from graceful HTTP drain; this is not a generic external tunnel. Plugins
must preserve their own command/acknowledgement, liveness and revocation
fences and treat loss as uncertain, not replayable.

Tests: `go test -race ./pkg/plugin -run 'TestHTTPDuplex|TestHTTPStreamTransport'`
and `go test ./internal/pkg/api -run 'TestConnectorDuplexExactMount|TestConnectorStreamExactMount|TestConnectorWakeStreamDrain'`.
