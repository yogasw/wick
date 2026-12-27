package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Synthetic enrollment issued by the actual isolated Workerd Registry.
// The test is deliberately opt-in and rejects non-loopback fixture URLs.
type wakeWorkerdFixture struct {
	URL         string `json:"url"`
	Workspace   string `json:"workspace"`
	NodeID      string `json:"nodeId"`
	Token       string `json:"token"`
	Sequence    uint64 `json:"sequence"`
	OwnerJWT    string `json:"ownerJWT"`
	OwnerOrigin string `json:"ownerOrigin"`
	PrivateJWK  struct {
		Crv string `json:"crv"`
		Kty string `json:"kty"`
		X   string `json:"x"`
		Y   string `json:"y"`
		D   string `json:"d"`
	} `json:"privateJWK"`
}

func readWakeWorkerdFixture(t *testing.T, name string) (wakeWorkerdFixture, *ecdsa.PrivateKey, *url.URL) {
	t.Helper()
	var f wakeWorkerdFixture
	info, err := os.Stat(name)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 16<<10 {
		t.Fatal("invalid private synthetic wake fixture")
	}
	raw, err := os.ReadFile(name)
	defer clear(raw)
	if err != nil || json.Unmarshal(raw, &f) != nil || f.Sequence > 1000 ||
		!idPattern.MatchString(f.Workspace) || !idPattern.MatchString(f.NodeID) {
		t.Fatal("invalid synthetic enrollment fixture")
	}
	target, err := url.Parse(f.URL)
	if err != nil || target.Scheme != "http" || target.User != nil ||
		target.Path != "" || target.RawQuery != "" || target.Fragment != "" ||
		net.ParseIP(target.Hostname()) == nil || !net.ParseIP(target.Hostname()).IsLoopback() {
		t.Fatal("Workerd fixture must be a loopback origin")
	}
	decode := func(value string) *big.Int {
		data, e := base64.RawURLEncoding.Strict().DecodeString(value)
		defer clear(data)
		if e != nil || len(data) != 32 {
			t.Fatal("invalid synthetic P-256 fixture")
		}
		return new(big.Int).SetBytes(data)
	}
	jwk := f.PrivateJWK
	curve := elliptic.P256()
	key := &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{
		Curve: curve, X: decode(jwk.X), Y: decode(jwk.Y),
	}, D: decode(jwk.D)}
	if jwk.Crv != "P-256" || jwk.Kty != "EC" || key.D.Sign() <= 0 ||
		key.D.Cmp(curve.Params().N) >= 0 || !curve.IsOnCurve(key.X, key.Y) {
		t.Fatal("invalid synthetic device proof key")
	}
	x, y := curve.ScalarBaseMult(key.D.FillBytes(make([]byte, 32)))
	if x.Cmp(key.X) != 0 || y.Cmp(key.Y) != 0 {
		t.Fatal("synthetic device key mismatch")
	}
	return f, key, target
}

func workerdOwnerSync(ctx context.Context, f wakeWorkerdFixture) (SyncRequest, error) {
	var result struct {
		Request SyncRequest `json:"syncRequest"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		f.URL+"/v1/nodes/"+f.NodeID+"/sync-now", strings.NewReader("{}"))
	if err != nil {
		return result.Request, errors.New("fixture owner request unavailable")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", f.OwnerOrigin)
	req.Header.Set("CF-Access-JWT-Assertion", f.OwnerJWT)
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		return result.Request, errors.New("fixture owner request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusAccepted || json.NewDecoder(res.Body).Decode(&result) != nil ||
		!idPattern.MatchString(result.Request.ID) || result.Request.Kind != "delta" {
		return result.Request, errors.New("fixture owner sync request not accepted")
	}
	return result.Request, nil
}

// TestWakeWorkerdBridge exercises the native proof client, not a JS imitation.
// The Workerd smoke owns ephemeral enrollment and the isolated real DO graph.
// The TLS reverse proxy only bridges the fixture's local HTTP machine route;
// it preserves the exact signed request and WebSocket upgrade protocol.
func TestWakeWorkerdBridge(t *testing.T) {
	name := os.Getenv("WICK_WAKE_WORKERD_FIXTURE")
	if name == "" {
		t.Skip("requires running isolated Workerd wake fixture")
	}
	f, key, target := readWakeWorkerdFixture(t, name)
	proxy := httputil.NewSingleHostReverseProxy(target)
	director := proxy.Director
	proxy.Director = func(r *http.Request) {
		director(r)
		r.URL.Path = "/fixture-machine" + r.URL.Path
		r.Host = target.Host
	}
	proxy.ErrorLog = nil
	tlsServer := httptest.NewTLSServer(proxy)
	defer tlsServer.Close()
	roots := x509.NewCertPool()
	roots.AddCert(tlsServer.Certificate())
	client, err := New(tlsServer.URL, f.Workspace, roots, key)
	if err != nil {
		t.Fatal("cannot open fixture TLS client")
	}
	defer client.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "counter.db")+"?_pragma=synchronous(FULL)")
	if err != nil {
		t.Fatal("cannot open fixture counter")
	}
	defer db.Close()
	seq, err := NewSQLiteSequences(ctx, db)
	if err != nil || seq.Initialize(ctx, f.Workspace, f.NodeID) != nil {
		t.Fatal("cannot initialize fixture counter")
	}
	for n := uint64(0); n < f.Sequence; n++ {
		if _, err = seq.Next(ctx, f.Workspace, f.NodeID); err != nil {
			t.Fatal("cannot advance fixture counter")
		}
	}
	s := &Session{client: client, nodeID: f.NodeID, fingerprint: client.device.fingerprint,
		platform: "linux", token: f.Token, seq: seq, gate: make(chan struct{}, 1)}
	// Readiness is synthetic only; no database data, R2 or real device is used.
	reply, err := s.SyncHeartbeat(ctx, "wake-fixture", true, nil)
	if err != nil || reply.Request != nil {
		t.Fatal("synthetic node not ready or already has work")
	}
	ticket, err := s.PrepareWake(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var job SyncRequest
	var seen uint64
	calls := 0
	caught := make(chan struct{}, 1)
	result := make(chan error, 1)
	go func() {
		result <- ticket.Listen(ctx, func(revision uint64) error {
			calls++
			if calls == 1 {
				seen = revision
				issued, e := workerdOwnerSync(ctx, f)
				job = issued
				return e
			}
			if calls != 2 || revision <= seen {
				return errors.New("revision was not coalesced")
			}
			node, e := s.HeartbeatWithRuntime(ctx, "wake-fixture", NativeRuntimeObservation{
				PhysicalDelta: "cycle-verified", R2Restore: "waiting-scratch", LogicalSync: "waiting-restore",
			})
			if e != nil || node.SyncWake == nil || node.SyncWake.ID != job.ID {
				return errors.New("signed catchup did not return exact accepted job")
			}
			caught <- struct{}{}
			return nil
		})
	}()
	select {
	case <-caught:
		// Leave time for the exact ACK write and any queued duplicate; the
		// fixture also verifies the durable pending row is consumed.
		select {
		case err := <-result:
			t.Fatalf("wake closed before acknowledgement: %v", err)
		case <-time.After(250 * time.Millisecond):
		}
		cancel()
	case err := <-result:
		t.Fatalf("wake closed before signed catchup: %v", err)
	case <-ctx.Done():
		t.Fatal("fixture wake missing")
	}
	select {
	case <-result:
	case <-time.After(time.Second):
		t.Fatal("wake socket did not close after context cancellation")
	}
	if calls != 2 {
		t.Fatal("duplicate revision repeated signed catchup")
	}
	// Exact job ID is never output. The owner fixture inspects its own row.
	t.Log("actual Workerd proof ticket, WSS revision, signed owner-job catchup and ACK passed")
}
