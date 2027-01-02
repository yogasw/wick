# Optional Wick Realtime

Only install the trusted realtime service with the mcp.realtime callback
scope if you want to expose this extra transport. Use a single Wick
process or route the MCP caller and the service callback to the same
process. The app URL must be a trusted HTTPS origin. Restarting the host
drops its in-memory leases. Nothing is persisted or migrated.

Direct PAT and OAuth clients can discover wick_realtime in tools/list.
Request action skills to read the installed service instructions. The
service owns /x/realtime/ws and adapts JSON-RPC frames to Wick callbacks.
The host provides its private plugin credential through the normal
callback machinery. No MCP bearer is forwarded. Users do not supply IDs
to select a principal. Scoped, internal, stdio, session-bound and delegated
calls cannot open or refresh a ticket.

A client sends a base64url SHA-256 challenge with action open. It sends
the ticket, session and corresponding fresh verifier together only in
the first WSS frame to the trusted service. The service exchanges them
on POST /x/-/api/realtime for a private handle. A ticket alone is
insufficient. Treat the verifier and handle as secrets. Do not log
callback headers, request bodies or frames. The host allows four leases
per user, 64 overall, eight concurrent calls per lease, a 60 second ticket,
15 minutes idle and one hour absolute. A release or action close cancels
the lease. Use action status or close with session via the issuing
credential only. Reconnection always requires a fresh open.

Every forwarded request checks the original credential row, user approval
and current tags, then uses the existing MCP handler. A revoked or paused
credential fails the next check. Idle service checks run every 30 seconds.
Cancellation cannot undo work already committed. Revoking the service
callback or removing the plugin blocks new delegated requests.
