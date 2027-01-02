//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestNativeNodeEnrollmentAndRestart(t *testing.T) {
	const workspace, version, nodeID = "isolated-fixture", "wick-test-build", "node-test"
	ctx := context.Background()
	root := t.TempDir()
	state := filepath.Join(root, "state")
	credential := filepath.Join(root, "credential")
	key := bytes.Repeat([]byte{0x5a}, 32)
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credential, key, 0600); err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	ticket := encode(bytes.Repeat([]byte{0x3b}, 32))
	bearer := encode(bytes.Repeat([]byte{0x59}, 32))
	var mu sync.Mutex
	var verifyKey *ecdsa.PublicKey
	var fingerprint string
	var enrolls, beats int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		w.Header().Set("Content-Type", "application/json")
		if err != nil || r.Method != http.MethodPost {
			t.Error("invalid native request")
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/v1/enroll":
			var req struct {
				Ticket, Platform, Fingerprint, Proof string
				PublicKey                            struct{ Crv, Kty, X, Y string }
			}
			enrolls++
			if json.Unmarshal(raw, &req) != nil || req.Ticket != ticket || req.Platform != "linux" || req.PublicKey.Crv != "P-256" || req.PublicKey.Kty != "EC" || enrolls != 1 {
				t.Error("invalid enrollment payload")
				w.WriteHeader(401)
				return
			}
			x, ex := base64.RawURLEncoding.DecodeString(req.PublicKey.X)
			y, ey := base64.RawURLEncoding.DecodeString(req.PublicKey.Y)
			key := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
			fp, fpErr := nodeclient.Fingerprint(key)
			signed, _ := json.Marshal([]string{"wick-control-plane:enroll:v1", workspace, ticket, fp, "linux"})
			if ex != nil || ey != nil || fpErr != nil || fp != req.Fingerprint || !verifyNodeFixtureProof(key, signed, req.Proof) {
				t.Error("invalid enrollment proof")
				w.WriteHeader(401)
				return
			}
			fingerprint, verifyKey = fp, key
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"node": nodeclient.Node{ID: nodeID, Label: "Fixture", Platform: "linux", Fingerprint: fp, CreatedAt: 100}, "token": bearer, "workspace": workspace})
		case "/v1/nodes/" + nodeID + "/heartbeat":
			beats++
			n := strconv.Itoa(beats)
			tokenHash, bodyHash := sha256.Sum256([]byte(bearer)), sha256.Sum256(raw)
			signed, _ := json.Marshal([]string{"wick-control-plane:node-request:v1", workspace, nodeID, "POST", r.URL.Path, n, encode(tokenHash[:]), encode(bodyHash[:])})
			if verifyKey == nil || r.Header.Get("Authorization") != "Bearer "+bearer || r.Header.Get("X-Wick-Sequence") != n ||
				!verifyNodeFixtureProof(verifyKey, signed, r.Header.Get("X-Wick-Device-Proof")) {
				t.Error("bad restart proof or non-monotonic sequence")
				w.WriteHeader(401)
				return
			}
			seen := int64(200)
			v := version
			_ = json.NewEncoder(w).Encode(map[string]any{"node": nodeclient.Node{ID: nodeID, Label: "Fixture", Platform: "linux", Fingerprint: fingerprint, LastSeen: &seen, Version: &v}})
		default:
			t.Error("pairing runtime contacted an unrelated endpoint")
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	var out bytes.Buffer
	run := func(op string, extra ...string) error {
		args := append([]string{op, "-state", state, "-credential", credential}, extra...)
		return runNode(ctx, args, &out, func() ([]byte, error) { return []byte(ticket), nil }, roots)
	}
	if err := run("prepare", "-origin", server.URL, "-workspace", workspace); err != nil {
		t.Fatal(err)
	}
	shown := strings.TrimSpace(out.String())
	out.Reset()
	if err := run("fingerprint"); err != nil || strings.TrimSpace(out.String()) != shown {
		t.Fatal("reopened identity did not preserve its public fingerprint")
	}
	out.Reset()
	if err := run("prepare", "-origin", server.URL, "-workspace", workspace); err == nil {
		t.Fatal("identity was overwritten")
	}
	if err := run("enroll"); err != nil {
		t.Fatal(err)
	}
	if err := run("enroll"); err == nil {
		t.Fatal("enrollment automatically re-created")
	}
	// Separate CLI invocations each reload signer, envelope and SQLite store.
	for i := 0; i < 2; i++ {
		if err := run("heartbeat", "-version", version); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(state, sequenceFile)); err != nil {
		t.Fatal(err)
	}
	if err := run("heartbeat", "-version", version); err == nil {
		t.Fatal("lost sequence storage was ignored")
	}
	if _, err := os.Stat(filepath.Join(state, sequenceFile)); !os.IsNotExist(err) {
		t.Fatal("lost counter was recreated")
	}
	mu.Lock()
	defer mu.Unlock()
	if enrolls != 1 || beats != 2 || shown != fingerprint {
		t.Fatal("unexpected enrollment identity or count")
	}
	for _, filename := range []string{deviceFile, sessionFile, attemptFile} {
		b, err := os.ReadFile(filepath.Join(state, filename))
		if err != nil || bytes.Contains(b, key) || bytes.Contains(b, []byte(ticket)) || bytes.Contains(b, []byte(bearer)) {
			t.Fatalf("secret or missing state in %s", filename)
		}
	}
	if strings.Contains(out.String(), ticket) || strings.Contains(out.String(), bearer) {
		t.Fatal("secret in native CLI output")
	}
}

func verifyNodeFixtureProof(key *ecdsa.PublicKey, input []byte, proof string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(proof)
	sum := sha256.Sum256(input)
	return err == nil && len(raw) == 64 && ecdsa.Verify(key, sum[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:]))
}

func TestNodeCredentialProtection(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{42}, 32)
	near := filepath.Join(state, "key")
	external := filepath.Join(root, "key")
	alias := filepath.Join(root, "symlink")
	if err := os.WriteFile(near, key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(external, key, 0600); err != nil {
		t.Fatal(err)
	}
	// WriteFile applies umask. Explicitly create the insecure test case even
	// when a service runner uses umask 077.
	if err := os.Chmod(external, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, alias); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{near, external, alias} {
		if _, err := nodeKeys(p, state); err == nil {
			t.Fatal("accepted unprotected credential provisioning")
		}
	}
	if err := os.Chmod(external, 0400); err != nil {
		t.Fatal(err)
	}
	keys, err := nodeKeys(external, state)
	if err != nil {
		t.Fatal(err)
	}
	defer keys.clear()
	if bytes.Equal(keys.device, keys.session) {
		t.Fatal("device and session keys not separated")
	}
}

// testNodeSyncCLI resumes the actual protected node enrollment and durable
// sequence rather than creating a synthetic Session outside the entrypoint.
