package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const testWorkspace = "wick-staging"

type fakeSequence struct {
	counter atomic.Uint64
}

func (s *fakeSequence) Next(_ context.Context, _, _ string) (uint64, error) {
	return s.counter.Add(1), nil
}

func testClient(t *testing.T, server *httptest.Server) *Client {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	c, err := NewLegacyStaging(server.URL, testWorkspace, roots)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.http.CloseIdleConnections)
	return c
}

func tokenOfByte(b byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = b
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func jsonReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestEnrollAndHeartbeatTLS(t *testing.T) {
	ticket, bearer := tokenOfByte(5), tokenOfByte(7)
	key := newKey(t)
	fp, err := Fingerprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	node := Node{ID: "device-1", Label: "Fixture", Platform: "linux", Fingerprint: fp, CreatedAt: 1000}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "POST" || req.Header.Get("Content-Type") != "application/json" {
			t.Errorf("wrong request method or media type")
			w.WriteHeader(405)
			return
		}
		switch req.URL.Path {
		case "/v1/enroll":
			var body enrollmentRequest
			err := json.NewDecoder(req.Body).Decode(&body)
			if err != nil || body.Ticket != ticket || body.Platform != "linux" ||
				body.Fingerprint != fp || req.Header.Get("Authorization") != "" {
				t.Errorf("unexpected enrollment body or auth header")
				w.WriteHeader(400)
				return
			}
			expectedThumbprint := fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, body.PublicKey.X, body.PublicKey.Y)
			jwkHash := sha256.Sum256([]byte(expectedThumbprint))
			if base64.RawURLEncoding.EncodeToString(jwkHash[:]) != body.Fingerprint {
				t.Error("RFC 7638 thumbprint does not match the transmitted public JWK")
			}
			data := fmt.Sprintf(`["wick-control-plane:enroll:v1","%s","%s","%s","linux"]`, testWorkspace, ticket, fp)
			sum := sha256.Sum256([]byte(data))
			signature, err := base64.RawURLEncoding.DecodeString(body.Proof)
			if err != nil || len(signature) != 64 || !ecdsa.Verify(&key.PublicKey, sum[:],
				new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
				t.Error("Worker-format signature failed verification")
				w.WriteHeader(401)
				return
			}
			jsonReply(w, 201, enrollmentResponse{Node: node, Token: bearer, Workspace: testWorkspace})
		case "/v1/nodes/device-1/heartbeat":
			n := calls.Add(1)
			if req.Header.Get("Authorization") != "Bearer "+bearer || req.Header.Get("X-Wick-Sequence") != fmt.Sprint(n) {
				t.Error("heartbeat did not bind node bearer and next sequence")
				w.WriteHeader(401)
				return
			}
			var body struct{ Version string }
			if json.NewDecoder(req.Body).Decode(&body) != nil || body.Version != "1.0.0" {
				t.Error("invalid heartbeat body")
			}
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			value := "1.0.0"
			ms := int64(2000)
			fresh := node
			fresh.Version, fresh.LastSeen = &value, &ms
			jsonReply(w, 200, map[string]Node{"node": fresh})
		default:
			t.Error("unknown path")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := testClient(t, server)
	sequencePath := filepath.Join(t.TempDir(), "node-state.db")
	db, err := sql.Open("sqlite", sequencePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	seq, err := NewSQLiteSequences(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	session, enrolled, err := c.Enroll(context.Background(), ticket, "linux", key, seq)
	if err != nil || enrolled.ID != node.ID || session == nil {
		t.Fatalf("could not enroll device: %v", err)
	}
	if err := seq.Initialize(context.Background(), testWorkspace, enrolled.ID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%+v %#v", session, session), bearer) {
		t.Fatal("session formatting leaked the bearer")
	}
	if _, err := session.Heartbeat(context.Background(), "1.0.0"); err == nil {
		t.Fatal("expected transient heartbeat failure")
	}
	if calls.Load() != 1 {
		t.Fatal("client retried without reserving a new sequence")
	}
	wrappingKey := bytes.Repeat([]byte{42}, 32)
	protected, err := session.SealSession(wrappingKey)
	if err != nil {
		t.Fatal(err)
	}
	identity := SessionIdentity{NodeID: enrolled.ID, Platform: enrolled.Platform, Device: &key.PublicKey}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sql.Open("sqlite", sequencePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	resumeSeq, err := NewSQLiteSequences(context.Background(), reopened)
	if err != nil {
		t.Fatal(err)
	}
	session, err = c.ResumeSession(wrappingKey, protected, identity, resumeSeq)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := session.Heartbeat(context.Background(), "1.0.0"); err != nil || n.LastSeen == nil || *n.LastSeen != 2000 {
		t.Fatalf("heartbeat failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatal("second call did not reach server")
	}
}

func TestNoRedirectNoServerEcho(t *testing.T) {
	ticket := tokenOfByte(9)
	var called atomic.Bool
	destination := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called.Store(true)
	}))
	defer destination.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", destination.URL+"/"+ticket)
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, ticket)
	}))
	defer server.Close()
	c := testClient(t, server)
	_, _, err := c.Enroll(context.Background(), ticket, "android", newKey(t), new(fakeSequence))
	var status *HTTPError
	if !errors.As(err, &status) || status.Status != 307 || strings.Contains(err.Error(), ticket) || called.Load() {
		t.Fatalf("redirect or untrusted error handling failed: %v", err)
	}
}

func TestBoundedSuccessResponse(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		w.(http.Flusher).Flush()
		fmt.Fprintf(w, `{"token":"%s"}`, strings.Repeat("x", maxReply+100))
	}))
	defer server.Close()
	c := testClient(t, server)
	if _, _, err := c.Enroll(context.Background(), tokenOfByte(4), "linux", newKey(t), new(fakeSequence)); err == nil {
		t.Fatal("oversized chunked reply accepted")
	}
}

func TestOriginsAndWorkspace(t *testing.T) {
	for _, origin := range []string{
		"http://example.com", "https://user:password@example.com", "https://example.com/api",
		"https://example.com?q=1", "https://example.com/#section", "https://example.com:70000/",
		"file://localhost/tmp/db", "https://[fe80::1%25eth0]",
	} {
		if _, err := NewLegacyStaging(origin, testWorkspace, nil); err == nil {
			t.Errorf("unexpected accepted origin: %s", origin)
		}
	}
	if _, err := NewLegacyStaging("https://example.com", "../foreign", nil); err == nil {
		t.Error("invalid workspace accepted")
	}
}

func TestNativeRuntimeHeartbeatFallsBackWithFreshSequence(t *testing.T) {
	key := newKey(t)
	fp, err := Fingerprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	version := "1.0.0"
	ms := int64(2000)
	node := Node{ID: "node-1", Platform: "linux", Fingerprint: fp, Label: "fixture", Version: &version, LastSeen: &ms}
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := calls.Add(1)
		if req.Header.Get("X-Wick-Sequence") != fmt.Sprint(n) {
			t.Error("reused sequence")
		}
		var body map[string]json.RawMessage
		if json.NewDecoder(req.Body).Decode(&body) != nil {
			t.Error("invalid request")
		}
		if n == 1 {
			if len(body["nativeRuntime"]) == 0 {
				t.Error("observation missing")
			}
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, ok := body["nativeRuntime"]; ok {
			t.Error("fallback still includes unsupported field")
		}
		jsonReply(w, http.StatusOK, map[string]Node{"node": node})
	}))
	defer server.Close()
	c := testClient(t, server)
	session := &Session{client: c, nodeID: node.ID, fingerprint: fp, platform: node.Platform, token: tokenOfByte(7), seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	observation := NativeRuntimeObservation{PhysicalDelta: "off", R2Restore: "waiting-scratch", LogicalSync: "waiting-restore"}
	if _, err := session.HeartbeatWithRuntime(context.Background(), version, observation); err != nil || calls.Load() != 2 {
		t.Fatalf("legacy fallback failed after %d calls: %v", calls.Load(), err)
	}
}

func TestHeartbeatExactRebaselineAssignment(t *testing.T) {
	key := newKey(t)
	fp, e := Fingerprint(&key.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	version := "1.0.0"
	at := int64(2000)
	node := Node{ID: "node-1", Platform: "linux", Fingerprint: fp, Version: &version, LastSeen: &at}
	a := RebaselineValidationAssignment{OperationID: strings.Repeat("a", 64), ProposalSHA256: strings.Repeat("b", 64)}
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Runtime map[string]json.RawMessage `json:"nativeRuntime"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid heartbeat")
		}
		if _, ok := body.Runtime["rebaselineValidation"]; ok {
			t.Error("assignment must not be echoed")
		}
		switch calls.Add(1) {
		case 1:
			jsonReply(w, 200, map[string]any{"node": node, "rebaselineValidation": a})
		case 2:
			jsonReply(w, 200, map[string]any{"node": node})
		case 3:
			jsonReply(w, 200, map[string]any{"node": node, "rebaselineValidation": map[string]string{"operationId": "wrong", "proposalSHA256": a.ProposalSHA256}})
		default:
			t.Error("unexpected polling")
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	c := testClient(t, server)
	session := &Session{client: c, nodeID: node.ID, fingerprint: fp, platform: node.Platform, token: tokenOfByte(7), seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	observation := NativeRuntimeObservation{PhysicalDelta: "off", R2Restore: "waiting-scratch", LogicalSync: "waiting-restore", RebaselineValidation: &a}
	for i := 0; i < 3; i++ {
		r, e := session.HeartbeatWithRuntime(context.Background(), version, observation)
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			if r.RebaselineValidation == nil || *r.RebaselineValidation != a {
				t.Fatal("exact assignment not retained")
			}
		} else if r.RebaselineValidation != nil {
			t.Fatal("absent or malformed assignment accepted")
		}
	}
	if calls.Load() != 3 {
		t.Fatal("extra discovery poll")
	}
}
