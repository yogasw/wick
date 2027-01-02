//go:build linux && !android

package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

const physicalPath = "/v1/physical-delta"
const maxPhysicalCipher = 8 << 20
const maxPhysicalReply = 8192

var errPhysicalTransport = errors.New("private physical delta transport unavailable")

// PhysicalTransportStatus: the authority answered a physical request with a
// non-200 HTTP status (errors.Is errPhysicalTransport). Only the status code
// is kept, never the response body.
type PhysicalTransportStatus struct {
	Action string
	Status int
}

func (e *PhysicalTransportStatus) Error() string {
	return fmt.Sprintf("%s: %s answered http %d", errPhysicalTransport.Error(), e.Action, e.Status)
}
func (e *PhysicalTransportStatus) Unwrap() error { return errPhysicalTransport }

var physicalDigest = regexp.MustCompile("^[a-f0-9]{64}$")

type physicalIntent struct {
	Action         string `json:"action"`
	Workspace      string `json:"workspace"`
	ActorNode      string `json:"actor_node"`
	ManifestSHA256 string `json:"manifestSHA256"`
}

// PhysicalDeltaTransport uses only the resumed enrolled device proof and
// independently pinned receipt authority. No arbitrary URL or token.
type PhysicalDeltaTransport struct {
	session       *Session
	policy        sqlitepages.PhysicalWirePolicy
	authority     *ecdsa.PublicKey
	BeforeRequest func(context.Context) error
	// mirrorSource is set for a read-only mirror: it follows this source's
	// chain with next/read only (Gate checks the mirror approval).
	mirrorSource string
}

// NewPhysicalDeltaMirror returns a read-only transport that follows the
// source's signed physical-delta chain (next/read only).
func NewPhysicalDeltaMirror(s *Session, p sqlitepages.PhysicalWirePolicy, key *ecdsa.PublicKey, source string) (*PhysicalDeltaTransport, error) {
	t, e := NewPhysicalDeltaTransport(s, p, key)
	if e != nil || !idPattern.MatchString(source) || source == s.nodeID {
		return nil, errPhysicalTransport
	}
	t.mirrorSource = source
	return t, nil
}

func NewPhysicalDeltaTransport(s *Session, p sqlitepages.PhysicalWirePolicy, key *ecdsa.PublicKey) (*PhysicalDeltaTransport, error) {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || key == nil ||
		key.Curve != elliptic.P256() || key.X == nil || key.Y == nil || !key.Curve.IsOnCurve(key.X, key.Y) || !physicalDigest.MatchString(p.GraphID) || p.Epoch < 1 || p.Epoch > (1<<53)-1 {
		return nil, errPhysicalTransport
	}
	return &PhysicalDeltaTransport{session: s, policy: p, authority: key}, nil
}

func (t *PhysicalDeltaTransport) request(ctx context.Context, method, suffix, action string, manifest []byte, body io.Reader, size int64, allowAbsent, binary bool) (out []byte, retErr error) {
	if t == nil || t.session == nil || len(manifest) == 0 || len(manifest) > 4096 || size <= 0 || size > maxPhysicalCipher || body == nil {
		return nil, errPhysicalTransport
	}
	s := t.session
	if s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) ||
		t.mirrorSource != "" && action != "physical_delta_next" && action != "physical_delta_read" {
		return nil, errPhysicalTransport
	}
	digest := sha256.Sum256(manifest)
	intent, err := json.Marshal(physicalIntent{action, s.client.workspace, s.nodeID, hex.EncodeToString(digest[:])})
	if err != nil || len(intent) > 1536 {
		return nil, errPhysicalTransport
	}
	if t.BeforeRequest != nil {
		if err = t.BeforeRequest(ctx); err != nil {
			return nil, err
		}
	}
	limit := requestLimit
	if method == http.MethodPut || binary {
		limit = 120 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err = s.withNodeSequence(ctx, func(sequence uint64) error {
		input := deviceProofInput(s.client.workspace, s.nodeID, syncProofPath, s.token, sequence, intent)
		proof, err := s.client.device.signDeviceInput(input)
		clear(input)
		if err != nil {
			return errPhysicalTransport
		}
		cred, err := json.Marshal(SyncAuthorization{s.nodeID, s.token, sequence, proof})
		if err != nil {
			return errPhysicalTransport
		}
		defer clear(cred)
		req, err := http.NewRequestWithContext(ctx, method, s.client.origin+physicalPath+suffix, body)
		if err != nil {
			return errPhysicalTransport
		}
		req.ContentLength = size
		req.Header.Set("Wick-Physical-Intent", base64.RawURLEncoding.EncodeToString(intent))
		req.Header.Set("Wick-Physical-Credential", base64.RawURLEncoding.EncodeToString(cred))
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Accept", "application/json")
		if binary {
			req.Header.Set("Accept", "application/octet-stream")
		}
		if method == http.MethodPut {
			req.Header.Set("Content-Type", "application/octet-stream")
			req.Header.Set("Wick-Physical-Manifest", base64.RawURLEncoding.EncodeToString(manifest))
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
		client := s.client.http
		if method == http.MethodPut || binary {
			clone, closeIdle, ok := cloneGateTransport(s.client.http.Transport, limit)
			if !ok {
				return errPhysicalTransport
			}
			defer closeIdle()
			private := *s.client.http
			private.Transport = clone
			private.Timeout = limit
			client = &private
		}
		resp, err := client.Do(req)
		if err != nil {
			return errPhysicalTransport
		}
		defer resp.Body.Close()
		if resp.Uncompressed || resp.Header.Get("Content-Encoding") != "" {
			return errPhysicalTransport
		}
		if allowAbsent && resp.StatusCode == 404 && resp.Header.Get("Wick-Physical-Status") == "absent" {
			b, err := io.ReadAll(io.LimitReader(resp.Body, 65))
			if err != nil || !bytes.Equal(b, []byte(`{"status":"absent"}`)) {
				return errPhysicalTransport
			}
			return nil
		}
		if resp.StatusCode != 200 {
			return &PhysicalTransportStatus{Action: action, Status: resp.StatusCode}
		}
		typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		want := "application/json"
		max := int64(maxPhysicalReply)
		if binary {
			want = "application/octet-stream"
			max = maxPhysicalCipher
		}
		if err != nil || typ != want || (resp.ContentLength > max) {
			return errPhysicalTransport
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
		if err != nil || len(data) == 0 || int64(len(data)) > max {
			return errPhysicalTransport
		}
		out = data
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var refused *PhysicalTransportStatus
		if errors.As(err, &refused) {
			return nil, refused
		}
		return nil, errPhysicalTransport
	}
	return out, nil
}

func (t *PhysicalDeltaTransport) manifest(p sqlitepages.PendingDelta) ([]byte, error) {
	if t == nil || t.session == nil || p.Scope.Workspace != t.session.client.workspace || p.Scope.Sender != t.session.nodeID || p.Scope.Receiver != t.session.nodeID || p.Scope.Dataset != "sqlite-db" {
		return nil, errPhysicalTransport
	}
	return sqlitepages.EncodePhysicalWireManifest(p, t.policy)
}

// Lookup returns nil only for an authenticated authoritative absence marker.
func (t *PhysicalDeltaTransport) Lookup(ctx context.Context, p sqlitepages.PendingDelta) ([]byte, error) {
	raw, err := t.manifest(p)
	if err != nil {
		return nil, err
	}
	receipt, err := t.request(ctx, http.MethodPost, "/receipt", "receipt", raw, bytes.NewReader(raw), int64(len(raw)), true, false)
	if err != nil || receipt == nil {
		return receipt, err
	}
	if sqlitepages.VerifyPhysicalWireReceipt(ctx, p.Scope, p.Identity, t.policy, t.authority, receipt) != nil {
		return nil, errPhysicalTransport
	}
	return receipt, nil
}

// Publish sends the exact retained ciphertext; no implicit retry or reseal.
func (t *PhysicalDeltaTransport) Publish(ctx context.Context, p sqlitepages.PendingDelta, body io.Reader) ([]byte, error) {
	raw, err := t.manifest(p)
	if err != nil {
		return nil, err
	}
	receipt, err := t.request(ctx, http.MethodPut, "/publish", "publish", raw, body, p.Identity.Bytes, false, false)
	if err != nil {
		return nil, err
	}
	if sqlitepages.VerifyPhysicalWireReceipt(ctx, p.Scope, p.Identity, t.policy, t.authority, receipt) != nil {
		return nil, errPhysicalTransport
	}
	return receipt, nil
}

type PhysicalChain struct {
	Workspace         string `json:"workspace"`
	Sender            string `json:"sender"`
	Receiver          string `json:"receiver"`
	Dataset           string `json:"dataset"`
	KeyID             string `json:"keyId"`
	KeyEpoch          uint32 `json:"keyEpoch"`
	GraphID           string `json:"graphId"`
	RootReceiptSHA256 string `json:"rootReceiptSHA256"`
	PolicyEpoch       uint64 `json:"policyEpoch"`
}
type PhysicalHead struct {
	Generation    uint64 `json:"generation"`
	ReceiptSHA256 string `json:"receiptSHA256"`
}

func (t *PhysicalDeltaTransport) chain(s sqlitepages.DeltaScope) (PhysicalChain, error) {
	if t == nil || t.session == nil {
		return PhysicalChain{}, errPhysicalTransport
	}
	owner := t.session.nodeID
	if t.mirrorSource != "" {
		owner = t.mirrorSource
	}
	if s.Workspace != t.session.client.workspace || s.Sender != owner || s.Receiver != owner || s.Dataset != "sqlite-db" || !physicalDigest.MatchString(s.RootReceiptSHA256) {
		return PhysicalChain{}, errPhysicalTransport
	}
	return PhysicalChain{s.Workspace, s.Sender, s.Receiver, s.Dataset, s.KeyID, s.KeyEpoch, t.policy.GraphID, s.RootReceiptSHA256, t.policy.Epoch}, nil
}

// Initialize explicitly establishes the exact generation-one root remotely.
// It is idempotent only for the same still-authorized chain.
func (t *PhysicalDeltaTransport) Initialize(ctx context.Context, s sqlitepages.DeltaScope) (PhysicalHead, error) {
	if s.Generation != 1 || s.PreviousReceiptSHA256 != s.RootReceiptSHA256 {
		return PhysicalHead{}, errPhysicalTransport
	}
	return t.getHead(ctx, s, "/initialize", "initialize_physical_delta")
}

// Status reads the current authenticated chain without initializing it.
func (t *PhysicalDeltaTransport) Status(ctx context.Context, s sqlitepages.DeltaScope) (PhysicalHead, error) {
	return t.getHead(ctx, s, "/status", "physical_delta_status")
}
func (t *PhysicalDeltaTransport) getHead(ctx context.Context, s sqlitepages.DeltaScope, path, action string) (PhysicalHead, error) {
	chain, err := t.chain(s)
	if err != nil {
		return PhysicalHead{}, err
	}
	raw, err := json.Marshal(chain)
	if err != nil {
		return PhysicalHead{}, errPhysicalTransport
	}
	data, err := t.request(ctx, http.MethodPost, path, action, raw, bytes.NewReader(raw), int64(len(raw)), false, false)
	if err != nil {
		return PhysicalHead{}, err
	}
	var head PhysicalHead
	if json.Unmarshal(data, &head) != nil || head.Generation < 1 || head.Generation > (1<<53)-1 || !physicalDigest.MatchString(head.ReceiptSHA256) || (head.Generation == 1 && head.ReceiptSHA256 != s.RootReceiptSHA256) {
		return PhysicalHead{}, errPhysicalTransport
	}
	canonical, err := json.Marshal(head)
	if err != nil || !bytes.Equal(canonical, data) {
		return PhysicalHead{}, errPhysicalTransport
	}
	return head, nil
}

type PhysicalDelivery struct {
	Manifest string          `json:"manifest"`
	Receipt  json.RawMessage `json:"receipt"`
}

// Next reads exactly the next requested generation's signed receipt. The
// caller must independently check previous receipt and apply detached.
func (t *PhysicalDeltaTransport) Next(ctx context.Context, s sqlitepages.DeltaScope, generation uint64) (*PhysicalDelivery, error) {
	chain, err := t.chain(s)
	if err != nil || generation < 2 {
		return nil, errPhysicalTransport
	}
	raw, err := json.Marshal(struct {
		Chain      PhysicalChain `json:"chain"`
		Generation uint64        `json:"generation"`
	}{chain, generation})
	if err != nil {
		return nil, errPhysicalTransport
	}
	data, err := t.request(ctx, http.MethodPost, "/next", "physical_delta_next", raw, bytes.NewReader(raw), int64(len(raw)), false, false)
	if err != nil {
		return nil, err
	}
	var response struct {
		Entry *PhysicalDelivery `json:"entry"`
	}
	if json.Unmarshal(data, &response) != nil {
		return nil, errPhysicalTransport
	}
	canonical, err := json.Marshal(response)
	if err != nil || !bytes.Equal(canonical, data) {
		return nil, errPhysicalTransport
	}
	if response.Entry == nil {
		return nil, nil
	}
	scope, identity, err := sqlitepages.DecodePhysicalWireManifest([]byte(response.Entry.Manifest), t.policy)
	if err != nil {
		return nil, errPhysicalTransport
	}
	actual, err := t.chain(scope)
	if err != nil || actual != chain || scope.Generation != generation || sqlitepages.VerifyPhysicalWireReceipt(ctx, scope, identity, t.policy, t.authority, response.Entry.Receipt) != nil {
		return nil, errPhysicalTransport
	}
	return response.Entry, nil
}

// Read verifies exact signed ciphertext identity before detached replay.
func (t *PhysicalDeltaTransport) Read(ctx context.Context, delivery PhysicalDelivery) ([]byte, error) {
	raw := []byte(delivery.Manifest)
	scope, identity, err := sqlitepages.DecodePhysicalWireManifest(raw, t.policy)
	if err != nil {
		return nil, errPhysicalTransport
	}
	if _, err = t.chain(scope); err != nil || sqlitepages.VerifyPhysicalWireReceipt(ctx, scope, identity, t.policy, t.authority, delivery.Receipt) != nil {
		return nil, errPhysicalTransport
	}
	body, err := t.request(ctx, http.MethodPost, "/read", "physical_delta_read", raw, bytes.NewReader(raw), int64(len(raw)), false, true)
	if err != nil || int64(len(body)) != identity.Bytes || sha256.Sum256(body) != identity.SHA {
		return nil, errPhysicalTransport
	}
	return body, nil
}
