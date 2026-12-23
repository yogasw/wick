//go:build linux && !android

package main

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
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitedelta"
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
	testNodeSyncCLI(t, ctx, root, state, credential, workspace, nodeID, version, roots, &out, server.URL)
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
	if enrolls != 1 || beats != 3 || shown != fingerprint {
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
func testNodeSyncCLI(t *testing.T, ctx context.Context, root, state, credential, workspace, nodeID, version string, roots *x509.CertPool, out *bytes.Buffer, endpoint string) {
	t.Helper()
	args := []string{"sync-supervisor", "-state", state, "-credential", credential, "-version", version}
	if err := runNode(ctx, args, out, nil, roots); !errors.Is(err, errSyncBindings) {
		t.Fatalf("default CLI enabled: %v", err)
	}
	sourcePath := filepath.Join(root, "synthetic-source.sqlite")
	source, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	source.SetMaxOpenConns(1)
	detached, err := sql.Open("sqlite", filepath.Join(root, "synthetic-replica.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer detached.Close()
	schema := `{"mode":"strict","access":{"row_filter":"none"},"columns":[{"id":"c1","type":"int"}]}`
	digest := sha256.Sum256([]byte(schema))
	scope := sqlitedelta.Scope{Stream: "selected", Workspace: workspace, Source: nodeID, Receiver: "receiver", Slug: "fixture", Owner: "owner", SchemaDigest: hex.EncodeToString(digest[:]), BaselineDigest: strings.Repeat("a", 64), BaselineGeneration: 1, KeyEpoch: 1, Columns: []sqlitedelta.Column{{ID: "c1", Kind: "int"}}}
	if _, err := source.Exec(`CREATE TABLE wick_data_tables(slug TEXT PRIMARY KEY,created_by TEXT,mode TEXT,schema_json TEXT);
 CREATE TABLE wick_data_table_rows(table_slug TEXT,id INTEGER,data TEXT,PRIMARY KEY(table_slug,id));
 INSERT INTO wick_data_tables VALUES('fixture','owner','strict',?);
 INSERT INTO wick_data_table_rows VALUES('fixture',1,'{"c1":7}');`, schema); err != nil {
		t.Fatal(err)
	}
	tx, err := source.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlitedelta.Install(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := sqlitedelta.InstallDeltaSpool(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	verify := func(_ context.Context, s sqlitedelta.Scope, b []byte) error {
		if s.BaselineDigest != scope.BaselineDigest || string(b) != `[{"row_id":1,"values":{"c1":7}}]` {
			return errSyncPolicy
		}
		return nil
	}
	if err := sqlitedelta.RegisterSourceBaseline(ctx, source, scope, verify); err != nil {
		t.Fatal(err)
	}
	if err := sqlitedelta.RegisterDetachedBaseline(ctx, detached, scope, []sqlitedelta.Change{{RowID: 1, Values: map[string]int64{"c1": 7}}}, verify); err != nil {
		t.Fatal(err)
	}
	if err := sqlitedelta.CaptureDataTableTransaction(ctx, source, scope, []int64{1}, func(context.Context, sqlitedelta.Scope, []int64) error { return nil }, func(ctx context.Context, tx sqlitedelta.DataTableMutationTx) error {
		_, err := tx.ExecContext(ctx, "UPDATE wick_data_table_rows SET data='{\"c1\":8}' WHERE id=1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	deltaKey := bytes.Repeat([]byte{7}, 32)
	codec, err := sqlitedelta.NewDeltaCodec(deltaKey)
	if err != nil {
		t.Fatal(err)
	}
	recipientFP, err := nodeclient.Fingerprint(&recipient.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	selection := nodeSyncSelection{SourcePath: sourcePath, Scope: scope, WrappedKeyRef: "fixture-wrapped", ReceiverKeyRef: "fixture-receiver", ReceiverFingerprint: recipientFP, RecoveryFingerprint: strings.Repeat("b", 64), DeltaKeyID: "fixture-delta-key", TransportEndpoint: endpoint + "/private-delta"}
	now := time.Now().Unix()
	policy := nodeSyncPolicy{Format: nodeSyncPolicyVersion, Workspace: workspace, NodeID: nodeID, Revision: "fixture-revision", IssuedAt: now - 1, ExpiresAt: now + 600, Streams: []nodeSyncSelection{selection}}
	raw, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(append([]byte(nodeSyncPolicyDomain), raw...))
	sig, err := ecdsa.SignASN1(rand.Reader, authority, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(signedNodeSyncPolicy{Policy: raw, Signature: sig})
	if err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(state, nodeSyncPolicyFile)
	if err := os.WriteFile(policyPath, envelope, 0600); err != nil {
		t.Fatal(err)
	}
	recipientOK := true
	recoveryOK := true
	authorized := true
	fenced := true
	healthy := true
	opens := 0
	unwraps := 0
	sends := 0
	checkSelected := func(s nodeSyncSelection) error {
		if s.SourcePath != sourcePath || s.Scope.Stream != scope.Stream || s.WrappedKeyRef != selection.WrappedKeyRef || s.Scope.BaselineDigest != scope.BaselineDigest {
			return errSyncPolicy
		}
		return nil
	}
	bindings := &nodeSyncBindings{
		PolicyAuthority: func(context.Context, *nodeclient.Session) (*ecdsa.PublicKey, error) { return &authority.PublicKey, nil },
		VerifyCurrent: func(_ context.Context, _ *nodeclient.Session, p nodeSyncPolicy) error {
			if !authorized || p.Revision != policy.Revision {
				return errSyncPolicy
			}
			return nil
		},
		VerifyFence: func(_ context.Context, _ *nodeclient.Session, s nodeSyncSelection) error {
			if !fenced {
				return errSyncPolicy
			}
			return checkSelected(s)
		},
		VerifyTransport: func(_ context.Context, _ *nodeclient.Session, s nodeSyncSelection) error {
			if !healthy {
				return errSyncPolicy
			}
			return checkSelected(s)
		},
		OpenVerifiedSource: func(_ context.Context, s nodeSyncSelection) (*sql.DB, error) {
			if err := checkSelected(s); err != nil {
				return nil, err
			}
			opens++
			db, err := sql.Open("sqlite", sourcePath)
			if err == nil {
				db.SetMaxOpenConns(1)
			}
			return db, err
		},
		UnwrapDeltaKey: func(_ context.Context, _ *nodeclient.Session, s nodeSyncSelection) (unwrappedNodeDeltaKey, error) {
			if err := checkSelected(s); err != nil {
				return unwrappedNodeDeltaKey{}, err
			}
			unwraps++
			fp := selection.RecoveryFingerprint
			if !recoveryOK {
				fp = strings.Repeat("c", 64)
			}
			return unwrappedNodeDeltaKey{Material: bytes.Clone(deltaKey), Scope: scope, WrappedKeyRef: selection.WrappedKeyRef, DeltaKeyID: selection.DeltaKeyID, RecoveryFingerprint: fp}, nil
		},
		ReceiverKey: func(_ context.Context, _ *nodeclient.Session, s nodeSyncSelection) (*ecdsa.PublicKey, error) {
			if !recipientOK {
				return &authority.PublicKey, nil
			}
			return &recipient.PublicKey, checkSelected(s)
		},
		Send: func(ctx context.Context, _ *nodeclient.Session, s nodeSyncSelection, d sqlitedelta.EncryptedDelta) (sqlitedelta.DeltaAcknowledgement, error) {
			sends++
			if err := checkSelected(s); err != nil {
				return sqlitedelta.DeltaAcknowledgement{}, err
			}
			return codec.ApplyEncryptedDetached(ctx, detached, scope, d, func(context.Context, sqlitedelta.DeltaSenderIntent) (sqlitedelta.DeltaSenderLease, error) {
				return func(context.Context, sqlitedelta.DeltaSenderIntent) error {
					if !authorized {
						return errSyncPolicy
					}
					return nil
				}, nil
			}, recipient)
		},
	}
	run := func(op string) error {
		a := slices.Clone(args)
		a[0] = op
		return runNodeWithSyncBindings(ctx, a, out, nil, roots, bindings)
	}
	if err := run("sync-status"); err == nil || opens != 0 || unwraps != 0 || sends != 0 {
		t.Fatalf("missing durable journal created by status: %v", err)
	}
	fenced = false
	if err := run("sync-supervisor"); err == nil || opens != 0 || unwraps != 0 || sends != 0 {
		t.Fatalf("unfenced opened: %v", err)
	}
	fenced = true
	healthy = false
	if err := run("sync-supervisor"); err == nil || opens != 0 || unwraps != 0 || sends != 0 {
		t.Fatalf("unhealthy opened: %v", err)
	}
	healthy = true
	recipientOK = false
	if err := run("sync-supervisor"); err == nil || opens != 0 || unwraps != 0 || sends != 0 {
		t.Fatalf("wrong recipient opened source: %v", err)
	}
	recipientOK = true
	if err := run("sync-supervisor"); err != nil || opens != 1 || unwraps != 1 || sends != 1 {
		t.Fatalf("native command: %v, opens=%d unwraps=%d sends=%d", err, opens, unwraps, sends)
	}
	var n int
	if err := detached.QueryRow("SELECT json_extract(values_json,'$.c1') FROM wick_cp_sqlitedelta_restore_row").Scan(&n); err != nil || n != 8 {
		t.Fatalf("restored value: %d %v", n, err)
	}
	if err := run("sync-status"); err != nil || sends != 1 {
		t.Fatalf("status published: %v", err)
	}
	recoveryOK = false
	if err := run("sync-supervisor"); err == nil || opens != 3 || unwraps != 3 || sends != 1 {
		t.Fatalf("wrong recovery key used: %v", err)
	}
	recoveryOK = true
	authorized = false
	if err := run("sync-supervisor"); err == nil || opens != 3 || unwraps != 3 || sends != 1 {
		t.Fatalf("revocation reached source: %v", err)
	}
	authorized = true
	envelope[len(envelope)-5] ^= 1
	if err := os.WriteFile(policyPath, envelope, 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("sync-supervisor"); err == nil || opens != 3 || unwraps != 3 || sends != 1 {
		t.Fatalf("tampered policy reached source: %v", err)
	}
}
