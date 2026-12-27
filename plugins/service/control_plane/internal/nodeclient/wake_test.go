package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func wakeSession(t *testing.T, server *httptest.Server, key *ecdsa.PrivateKey, sequence SequenceAllocator) *Session {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := New(server.URL, testWorkspace, roots, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.http.CloseIdleConnections)
	return &Session{
		client: client, nodeID: "node", fingerprint: client.device.fingerprint,
		platform: "linux", token: tokenOfByte(7), seq: sequence, gate: make(chan struct{}, 1),
	}
}

func TestWakeProofTLSAndReconnect(t *testing.T) {
	key := newKey(t)
	bearer := tokenOfByte(7)
	ticket := tokenOfByte(4)
	var issued, opened atomic.Uint64
	upgrader := websocket.Upgrader{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/nodes/node/wake-ticket":
			raw, _ := io.ReadAll(r.Body)
			seq, _ := strconv.ParseUint(r.Header.Get("X-Wick-Sequence"), 10, 64)
			proof, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Wick-Device-Proof"))
			input := deviceProofInput(testWorkspace, "node", r.URL.Path, bearer, seq, raw)
			sum := sha256.Sum256(input)
			want := issued.Add(1)
			if r.Method != http.MethodPost || string(raw) != "{}" || seq != want ||
				r.Header.Get("Authorization") != "Bearer "+bearer || len(proof) != 64 ||
				!ecdsa.Verify(&key.PublicKey, sum[:], new(big.Int).SetBytes(proof[:32]), new(big.Int).SetBytes(proof[32:])) {
				t.Error("wake ticket proof mismatch")
				w.WriteHeader(401)
				return
			}
			jsonReply(w, 200, wakeTicketReply{Ticket: ticket, ExpiresAt: time.Now().Add(20 * time.Second).UnixMilli()})
		case "/v1/nodes/node/wake":
			if r.Method != http.MethodGet || r.URL.RawQuery != "" ||
				r.Header.Get("Authorization") != "WickWake "+ticket ||
				r.Header.Get("X-Wick-Device-Proof") != "" {
				t.Error("wake upgrade scope mismatch")
				w.WriteHeader(401)
				return
			}
			n := opened.Add(1)
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error("wake upgrade failed")
				return
			}
			defer conn.Close()
			frames := []uint64{0, 0, 2, 1}
			if n == 2 {
				frames = []uint64{2, 2, 3}
			}
			for i, rev := range frames {
				if err := conn.WriteJSON(wakeRevision{Revision: rev}); err != nil {
					return
				}
				// The last frame on the first connection regresses and
				// must close without acknowledging. The repeated revision
				// models a lost first ACK and must be ACKed but not re-run.
				if n == 1 && i == len(frames)-1 {
					return
				}
				conn.SetReadDeadline(time.Now().Add(time.Second))
				kind, ack, err := conn.ReadMessage()
				if err != nil || kind != websocket.TextMessage ||
					string(ack) != fmt.Sprintf("{\"ack\":%d}", rev) {
					t.Error("missing canonical wake acknowledgement bytes")
					return
				}
			}
		default:
			t.Error("unexpected wake path")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "wake.db")+"?_pragma=synchronous(FULL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sequences, err := NewSQLiteSequences(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err = sequences.Initialize(context.Background(), testWorkspace, "node"); err != nil {
		t.Fatal(err)
	}
	s := wakeSession(t, server, key, sequences)
	for i, want := range [][]uint64{{0, 2}, {2, 3}} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		capability, err := s.PrepareWake(ctx)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		var got []uint64
		err = capability.Listen(ctx, func(rev uint64) error {
			got = append(got, rev)
			return nil
		})
		if err == nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("connection %d revisions %v error %v", i, got, err)
		}
		if capability.Listen(ctx, func(uint64) error { return nil }) == nil {
			t.Fatal("wake capability reused")
		}
		cancel()
	}
	if issued.Load() != 2 || opened.Load() != 2 {
		t.Fatal("unexpected attempt count")
	}
}

func TestWakeTicketRejectsMalformedAndExpired(t *testing.T) {
	for index, response := range []string{
		`{"ticket":"invalid","expiresAt":1}`,
		fmt.Sprintf(`{"ticket":%q,"expiresAt":1}`, tokenOfByte(1)),
		fmt.Sprintf(`{"ticket":%q,"expiresAt":%d,"extra":"secret"}`, tokenOfByte(1), time.Now().Add(20*time.Second).UnixMilli()),
		fmt.Sprintf(`{"ticket":%q,"expiresAt":%d}`, tokenOfByte(1), time.Now().Add(time.Minute).UnixMilli()),
	} {
		t.Run(strconv.Itoa(index), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, response)
			}))
			defer server.Close()
			s := wakeSession(t, server, newKey(t), &fakeSequence{})
			if _, err := s.PrepareWake(context.Background()); err == nil {
				t.Fatal("invalid wake ticket accepted")
			}
		})
	}
}

func TestWakeFrameShape(t *testing.T) {
	for _, invalid := range []string{
		`{}`, `{"revision":-1}`, `{"revision":1.5}`, `{"revision":null}`,
		`{"revision":1,"command":"sync"}`, `{"revision":1,"revision":1}`, `{"revision":"1"}`,
	} {
		var frame wakeRevision
		if exactWakeJSON([]byte(invalid), &frame) {
			t.Fatalf("malformed frame accepted: %s", invalid)
		}
	}
}

func TestWakeRejectsRedirectAndMalformedSocket(t *testing.T) {
	var otherCalls atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherCalls.Add(1)
		w.WriteHeader(200)
	}))
	defer other.Close()
	var mode atomic.Int32
	upgrader := websocket.Upgrader{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/nodes/node/wake-ticket" {
			if mode.Load() == 0 {
				http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
				return
			}
			jsonReply(w, 200, wakeTicketReply{Ticket: tokenOfByte(4), ExpiresAt: time.Now().Add(20 * time.Second).UnixMilli()})
			return
		}
		if mode.Load() == 1 {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error("upgrade failed")
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"revision":1,"command":"execute"}`))
	}))
	defer server.Close()
	s := wakeSession(t, server, newKey(t), &fakeSequence{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.PrepareWake(ctx); err == nil {
		t.Fatal("ticket redirect accepted")
	}
	for _, next := range []int32{1, 2, 3} {
		mode.Store(next)
		ticket, err := s.PrepareWake(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if next == 3 {
			ticket.expiresAt = time.Now().Add(-time.Second)
		}
		if err := ticket.Listen(ctx, func(uint64) error {
			t.Error("unverified frame delivered")
			return nil
		}); err == nil {
			t.Fatal("invalid wake path accepted")
		}
	}
	if otherCalls.Load() != 0 {
		t.Fatal("wake redirected to another host")
	}
}
