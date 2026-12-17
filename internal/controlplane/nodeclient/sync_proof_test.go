package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestSyncProofBindsIntentAndSharesCounter(t *testing.T) {
	ticket := tokenOfByte(6)
	client, err := NewWithDeviceProof("https://fixture.example", testWorkspace, nil, newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	seq := new(fakeSequence)
	s := &Session{client: client, nodeID: "fixture", token: ticket, fingerprint: client.device.fingerprint, seq: seq, gate: make(chan struct{}, 1)}
	intent := SyncIntent{Action: "get", Workspace: testWorkspace, SourceNode: "other-node", Dataset: "all",
		ActorNode: s.nodeID, Generation: 2, KeyVersion: 3, Digest: strings.Repeat("a0", 32)}
	ctx := context.Background()
	callback := func(_ context.Context, a SyncAuthorization, got SyncIntent) error {
		if got != intent || a.sequence != 1 || a.nodeID != s.nodeID || a.token != ticket || len(a.proof) != 86 {
			t.Fatal("unexpected proof inputs")
		}
		if strings.Contains(fmt.Sprintf("%#v", a), ticket) {
			t.Fatal("ordinary formatting disclosed bearer")
		}
		return nil
	}
	if err := s.UseSyncAuthorization(ctx, intent, callback); err != nil {
		t.Fatal(err)
	}
	foreign := intent
	foreign.ActorNode = "different"
	if err := s.UseSyncAuthorization(ctx, foreign, callback); err == nil || seq.counter.Load() != 1 {
		t.Fatal("foreign actor received a proof or burned a sequence")
	}
	if err := s.withNodeSequence(ctx, func(n uint64) error {
		if n != 2 {
			t.Fatal("management did not share the same sequence")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	legacy, err := NewLegacyStaging("https://fixture.example", testWorkspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	copy := *s
	copy.client = legacy
	if err := copy.UseSyncAuthorization(ctx, intent, callback); err == nil || seq.counter.Load() != 2 {
		t.Fatal("bearer-only caller received a credential")
	}
}

// Launched only by the local Workerd fixture. Test-only HTTP is required to
// use a literal loopback host; this does not provide a production transport.
func TestWorkerdEnrolledProofFixture(t *testing.T) {
	raw := os.Getenv("WICK_ENROLLED_PROOF_FIXTURE")
	if raw == "" {
		t.Skip("run sync/enrolled-proof-smoke.mjs for Go-to-Workerd coverage")
	}
	var conf struct {
		Origin, Workspace, Ciphertext, Directory string
		Devices                                  []struct{ NodeID, Token, D string }
		Put, Get, Alternative                    SyncIntent
	}
	if err := json.Unmarshal([]byte(raw), &conf); err != nil || len(conf.Devices) != 2 {
		t.Fatal("invalid fixture configuration")
	}
	endpoint, err := url.Parse(conf.Origin)
	if err != nil || endpoint.Scheme != "http" || endpoint.Port() == "" || endpoint.User != nil ||
		endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.Fragment != "" ||
		!net.ParseIP(endpoint.Hostname()).IsLoopback() {
		t.Fatal("non-local test endpoint")
	}
	body, err := hex.DecodeString(conf.Ciphertext)
	if err != nil {
		t.Fatal("invalid fixture ciphertext")
	}
	var sessions []*Session
	for _, d := range conf.Devices {
		scalar, err := base64.RawURLEncoding.DecodeString(d.D)
		if err != nil || len(scalar) != 32 || !validToken(d.Token) {
			t.Fatal("invalid fixture identity")
		}
		n := new(big.Int).SetBytes(scalar)
		curve := elliptic.P256()
		x, y := curve.ScalarBaseMult(scalar)
		clear(scalar)
		key := &ecdsa.PrivateKey{D: n, PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y}}
		client, err := NewWithDeviceProof("https://fixture.example", conf.Workspace, nil, key)
		if err != nil {
			t.Fatal("invalid fixture signer")
		}
		sessions = append(sessions, &Session{client: client, nodeID: d.NodeID, token: d.Token,
			fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)})
	}
	request := func(ctx context.Context, a SyncAuthorization, i SyncIntent, omit bool) (int, []byte) {
		t.Helper()
		identity, err := json.Marshal(a)
		if err != nil {
			t.Fatal("cannot encode synthetic auth")
		}
		defer clear(identity)
		if omit {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(identity, &fields)
			delete(fields, "proof")
			identity, _ = json.Marshal(fields)
		}
		raw, err := json.Marshal(struct {
			Identity   json.RawMessage `json:"identity"`
			Intent     SyncIntent      `json:"intent"`
			Ciphertext string          `json:"ciphertext,omitempty"`
		}{identity, i, conf.Ciphertext})
		if err != nil {
			t.Fatal("cannot encode synthetic request")
		}
		defer clear(raw)
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, conf.Origin+"/fixture-sync", bytes.NewReader(raw))
		if err != nil {
			t.Fatal("invalid test URL")
		}
		r.Header.Set("Content-Type", "application/json")
		local := &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
		defer local.CloseIdleConnections()
		res, err := local.Do(r)
		if err != nil {
			t.Fatal("fixture request failed")
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, 4096))
		if err != nil {
			t.Fatal("fixture response failed")
		}
		return res.StatusCode, data
	}
	if err := sessions[0].UseSyncAuthorization(t.Context(), conf.Put, func(ctx context.Context, a SyncAuthorization, i SyncIntent) error {
		status, _ := request(ctx, a, i, false)
		if status != 200 {
			t.Fatalf("put did not reach grant and storage: %d", status)
		}
		status, _ = request(ctx, a, i, false)
		if status != 401 {
			t.Fatal("replayed proof reached storage")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := sessions[1].UseSyncAuthorization(t.Context(), conf.Get, func(ctx context.Context, a SyncAuthorization, i SyncIntent) error {
		for _, rejected := range []struct {
			scope SyncIntent
			omit  bool
		}{{conf.Alternative, false}, {i, true}} {
			if status, _ := request(ctx, a, rejected.scope, rejected.omit); status != 401 {
				t.Fatalf("invalid proof reached storage: %d", status)
			}
		}
		status, replayed := request(ctx, a, i, false)
		if status != 200 || !bytes.Equal(replayed, body) {
			t.Fatalf("proof-authenticated receiver did not obtain exact ciphertext: %d", status)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if conf.Directory != "" {
		fetch := func(ctx context.Context, limit int) ([]byte, error) {
			var image []byte
			err := sessions[1].UseSyncAuthorization(ctx, conf.Get, func(ctx context.Context, a SyncAuthorization, intent SyncIntent) error {
				status, current := request(ctx, a, intent, false)
				if status != 200 || len(current) == 0 || len(current) > limit {
					return errors.New("signed fixture read failed")
				}
				image = current
				return nil
			})
			return image, err
		}
		live := func(ctx context.Context) bool {
			payload, _ := json.Marshal(map[string]string{"workspace": conf.Workspace, "nodeId": conf.Get.ActorNode})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, conf.Origin+"/fixture-live", bytes.NewReader(payload))
			if err != nil {
				return false
			}
			local := &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}}
			defer local.CloseIdleConnections()
			req.Header.Set("Content-Type", "application/json")
			res, err := local.Do(req)
			if err != nil {
				return false
			}
			defer res.Body.Close()
			return res.StatusCode == 204
		}
		restoreWorkerdSQLiteFixture(t, conf.Directory, conf.Get, fetch, live)
	}

}
