package nodeclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	wakeTicketLifetime = 30 * time.Second
	wakePingInterval   = 30 * time.Second
	wakeReadTimeout    = 90 * time.Second
	wakeMessageLimit   = 256
)

// WakeTicket is a short-lived, single-use upgrade capability for a pinned
// Gate. It contains no device bearer or signing key and grants no operations.
type WakeTicket struct {
	mu        sync.Mutex
	path      string
	ticket    string
	expiresAt time.Time
	transport *backoffGateTransport
}

func (*WakeTicket) String() string     { return "nodeclient.WakeTicket(redacted)" }
func (t *WakeTicket) GoString() string { return t.String() }

type wakeTicketReply struct {
	Ticket    string `json:"ticket"`
	ExpiresAt int64  `json:"expiresAt"`
}

// PrepareWake reserves and commits a fresh durable proof sequence for the
// fixed ticket POST. A caller using a protected cross-process node lock may
// release that lock immediately after this call, before the socket is opened.
func (s *Session) PrepareWake(ctx context.Context) (*WakeTicket, error) {
	if s == nil || s.client == nil || s.client.device == nil || !idPattern.MatchString(s.nodeID) {
		return nil, errors.New("wake requires a proof-bound enrollment")
	}
	transport, ok := s.client.http.Transport.(*backoffGateTransport)
	if !ok {
		return nil, errors.New("wake requires the enrolled Gate transport")
	}
	var raw json.RawMessage
	if err := s.nodePost(ctx, "wake-ticket", struct{}{}, &raw); err != nil {
		return nil, err
	}
	defer clear(raw)
	var reply wakeTicketReply
	if !exactWakeJSON(raw, &reply) {
		return nil, errors.New("invalid wake ticket")
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(reply.Ticket)
	defer clear(decoded)
	now := time.Now()
	expiry := time.UnixMilli(reply.ExpiresAt)
	if err != nil || len(decoded) != 32 || len(reply.Ticket) != 43 ||
		!expiry.After(now) || expiry.After(now.Add(wakeTicketLifetime)) {
		return nil, errors.New("invalid wake ticket")
	}
	return &WakeTicket{
		path:      "wss://" + strings.TrimPrefix(s.client.origin, "https://") + "/v1/nodes/" + s.nodeID + "/wake",
		ticket:    reply.Ticket,
		expiresAt: expiry,
		transport: transport,
	}, nil
}

// Accept only the bounded, canonical wire shape, including one occurrence of
// each expected field. No payload outside that shape can be a wake hint.
func exactWakeJSON(raw []byte, value any) bool {
	if len(raw) == 0 || len(raw) > wakeMessageLimit || json.Unmarshal(raw, value) != nil {
		return false
	}
	canonical, err := json.Marshal(value)
	defer clear(canonical)
	var compact bytes.Buffer
	return err == nil && json.Compact(&compact, raw) == nil && bytes.Equal(canonical, compact.Bytes())
}

type wakeRevision struct {
	Revision uint64 `json:"revision"`
}

type wakeAcknowledgement struct {
	Ack uint64 `json:"ack"`
}

func (t *WakeTicket) take() (string, time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	value := t.ticket
	t.ticket = ""
	return value, t.expiresAt, value != "" && time.Now().Before(t.expiresAt)
}

// Listen consumes the one-use capability, opens a pinned WSS connection and
// reports the initial revision and strictly newer revisions. Connection
// closure, malformed messages and replay older than the current revision
// return errors; callers retain their bounded signed polling fallback.
func (t *WakeTicket) Listen(ctx context.Context, onRevision func(uint64) error) error {
	if t == nil || t.transport == nil || onRevision == nil {
		return errors.New("invalid wake listener")
	}
	value, expiry, valid := t.take()
	if !valid {
		return errors.New("wake ticket already used or expired")
	}
	dialCtx, cancel := context.WithDeadline(ctx, expiry)
	defer cancel()
	probe, generation, err := t.transport.backoff.begin()
	if err != nil {
		return err
	}
	dialer := websocket.Dialer{
		TLSClientConfig:  t.transport.base.TLSClientConfig.Clone(),
		HandshakeTimeout: requestLimit,
	}
	headers := http.Header{"Authorization": {"WickWake " + value}}
	conn, response, err := dialer.DialContext(dialCtx, t.path, headers)
	headers.Del("Authorization")
	t.transport.backoff.finish(probe, generation, response, err)
	if err != nil {
		if response != nil {
			response.Body.Close()
			return &HTTPError{Status: response.StatusCode}
		}
		return errors.New("wake HTTPS upgrade failed")
	}
	defer conn.Close()
	conn.SetReadLimit(wakeMessageLimit)
	return readWakeRevisions(ctx, conn, onRevision)
}

func readWakeRevisions(ctx context.Context, conn *websocket.Conn, onRevision func(uint64) error) error {
	deadline := func() error { return conn.SetReadDeadline(time.Now().Add(wakeReadTimeout)) }
	if err := deadline(); err != nil {
		return errors.New("wake deadline unavailable")
	}
	conn.SetPongHandler(func(string) error { return deadline() })
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(wakePingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				conn.Close()
				return
			case <-ticker.C:
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(requestLimit)) != nil {
					conn.Close()
					return
				}
			}
		}
	}()
	var last uint64
	initial := true
	for {
		kind, raw, err := conn.ReadMessage()
		if err != nil {
			return errors.New("wake socket closed")
		}
		var frame wakeRevision
		if kind != websocket.TextMessage || !exactWakeJSON(raw, &frame) ||
			frame.Revision > maxSequence || !initial && frame.Revision < last {
			return errors.New("invalid wake revision")
		}
		if err := deadline(); err != nil {
			return errors.New("wake deadline unavailable")
		}
		if initial || frame.Revision > last {
			initial = false
			last = frame.Revision
			if onRevision(last) != nil {
				return errors.New("wake revision rejected")
			}
		}
		// An ACK confirms only that the coalesced local catch-up was
		// scheduled. The signed request path still owns authorization.
		// Re-ACK retransmitted revisions without waking the scheduler again.
		ack, err := json.Marshal(wakeAcknowledgement{Ack: frame.Revision})
		if err != nil || conn.SetWriteDeadline(time.Now().Add(requestLimit)) != nil ||
			conn.WriteMessage(websocket.TextMessage, ack) != nil {
			return errors.New("wake acknowledgement failed")
		}
	}
}
