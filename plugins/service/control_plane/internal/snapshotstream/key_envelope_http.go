package snapshotstream

import (
	"bytes"
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tink-crypto/tink-go/v2/keyset"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

const keyEnvelopeMinBytes = 1024
const keyEnvelopeResponseLimit = 4096
const KeyEnvelopePath = "/v1/key-envelopes"

// ErrKeyEnvelopeAbsent is solely an authenticated authorized absence from
// the private registry. It must never trigger key generation, upload or
// recovery fallback. Missing proof/policy, revocation and ordinary 404 are
// errors distinct from this marker.
var ErrKeyEnvelopeAbsent = errors.New("approved recovery envelope absent")
var errKeyEnvelope = errors.New("invalid private recovery envelope")

// keyEnvelopeFailure intentionally retains only fixed operation/class and
// numeric HTTP status; never response bodies, request proofs, URLs or keys.
type keyEnvelopeFailure struct {
	action, class string
	status        int
}

func (e *keyEnvelopeFailure) Error() string {
	return fmt.Sprintf("private recovery envelope %s failed (%s, HTTP %d)", e.action, e.class, e.status)
}
func keyEnvelopeFail(action, class string, status int) error {
	return &keyEnvelopeFailure{action: action, class: class, status: status}
}

// KeyEnvelopeDiagnostic exposes only safe fixed classes and HTTP status for
// test/operational diagnostics. status=0 means no observed HTTP response.
func KeyEnvelopeDiagnostic(err error) (int, string) {
	if err == nil {
		return http.StatusOK, "ok"
	}
	if errors.Is(err, ErrKeyEnvelopeAbsent) {
		return http.StatusNotFound, "authenticated_absence"
	}
	var failure *keyEnvelopeFailure
	if errors.As(err, &failure) {
		return failure.status, failure.class
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 0, "cancelled"
	}
	return 0, "local_preflight"
}

// KeyEnvelopeScope is pinned by independently verified owner policy before
// network submission. The exact ciphertext SHA-256 is approved, not merely
// the key ID or recovery public fingerprint.
type KeyEnvelopeScope struct {
	Purpose        string
	KeyScope       ChunkKeyScope
	EnvelopeSHA256 string
}

func (s KeyEnvelopeScope) intent(action string) chunkwire.KeyEnvelopeIntent {
	k := s.KeyScope
	actor := k.Sender
	if action == chunkwire.ReadKeyEnvelope {
		actor = k.Receiver
	}
	return chunkwire.KeyEnvelopeIntent{Action: action, Workspace: k.Workspace, ActorNode: actor, Purpose: s.Purpose, Dataset: k.Dataset, Sender: k.Sender, Receiver: k.Receiver, KeyID: k.KeyID, KeyEpoch: k.KeyEpoch, RecoveryFingerprint: k.RecoveryFingerprint, EnvelopeSHA256: s.EnvelopeSHA256}
}
func (s KeyEnvelopeScope) matches(raw []byte) bool {
	if len(raw) < keyEnvelopeMinBytes || len(raw) > maxChunkKeyEnvelope {
		return false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]) == s.EnvelopeSHA256
}
func preparedKeyEnvelope(k ChunkKeyScope, purpose string, raw []byte, err error) (KeyEnvelopeScope, []byte, error) {
	if err != nil {
		return KeyEnvelopeScope{}, nil, err
	}
	sum := sha256.Sum256(raw)
	result := KeyEnvelopeScope{Purpose: purpose, KeyScope: k, EnvelopeSHA256: hex.EncodeToString(sum[:])}
	if !result.intent(chunkwire.StoreKeyEnvelope).Valid() || !result.matches(raw) {
		clear(raw)
		return KeyEnvelopeScope{}, nil, errKeyEnvelope
	}
	return result, raw, nil
}

// PrepareSnapshotRecoveryEnvelope uses the hybrid public recovery key helper.
// The resulting opaque bytes must be durably retained BEFORE owner approval
// and upload; do not call this again to retry the same approved epoch.
func PrepareSnapshotRecoveryEnvelope(k ChunkKeyScope, approvedPublic []byte, h *keyset.Handle) (KeyEnvelopeScope, []byte, error) {
	raw, err := WrapChunkKeyForRecipient(k, approvedPublic, h)
	return preparedKeyEnvelope(k, chunkwire.KeyEnvelopeSnapshot, raw, err)
}

// PrepareWorkspaceRecoveryEnvelope wraps an already retained source keyset
// to the separately pinned workspace custodian. The caller must retain the
// exact bytes for owner approval; no device read operation is permitted.
func PrepareWorkspaceRecoveryEnvelope(k ChunkKeyScope, approvedPublic []byte, h *keyset.Handle) (KeyEnvelopeScope, []byte, error) {
	raw, err := WrapChunkKeyForRecipient(k, approvedPublic, h)
	return preparedKeyEnvelope(k, chunkwire.KeyEnvelopeWorkspace, raw, err)
}

// PrepareDeltaRecoveryEnvelope uses a separate purpose-bound delta key, not
// a baseline keyset. The exact retained ciphertext/digest is approved later.
func PrepareDeltaRecoveryEnvelope(k ChunkKeyScope, key, approvedPublic []byte) (KeyEnvelopeScope, []byte, error) {
	raw, err := WrapDeltaKeyForRecipient(k, key, approvedPublic)
	return preparedKeyEnvelope(k, chunkwire.KeyEnvelopeDelta, raw, err)
}

// PrepareWorkspaceDeltaEnvelope wraps the same delta key to the shared
// workspace key so approved read-only mirrors can follow the source chain.
func PrepareWorkspaceDeltaEnvelope(k ChunkKeyScope, key, workspacePublic []byte) (KeyEnvelopeScope, []byte, error) {
	raw, err := WrapDeltaKeyForRecipient(k, key, workspacePublic)
	return preparedKeyEnvelope(k, chunkwire.KeyEnvelopeWorkspaceDelta, raw, err)
}

// OpenWorkspaceDeltaEnvelope opens it with the in-memory workspace key.
func OpenWorkspaceDeltaEnvelope(s KeyEnvelopeScope, raw []byte, workspace hpke.PrivateKey) ([]byte, error) {
	if s.EnvelopeSHA256 == AdoptedCopy {
		sum := sha256.Sum256(raw)
		s.EnvelopeSHA256 = hex.EncodeToString(sum[:])
	}
	if s.Purpose != chunkwire.KeyEnvelopeWorkspaceDelta || !s.intent(chunkwire.StoreKeyEnvelope).Valid() || !s.matches(raw) {
		return nil, errKeyEnvelope
	}
	return OpenDeltaKeyForRecipient(s.KeyScope, raw, workspace)
}
func OpenSnapshotRecoveryEnvelope(s KeyEnvelopeScope, raw []byte, recovery hpke.PrivateKey) (*keyset.Handle, error) {
	if s.Purpose != chunkwire.KeyEnvelopeSnapshot || !s.intent(chunkwire.ReadKeyEnvelope).Valid() || !s.matches(raw) {
		return nil, errKeyEnvelope
	}
	return OpenChunkKeyForRecipient(s.KeyScope, raw, recovery)
}
func OpenDeltaRecoveryEnvelope(s KeyEnvelopeScope, raw []byte, recovery hpke.PrivateKey) ([]byte, error) {
	if s.Purpose != chunkwire.KeyEnvelopeDelta || !s.intent(chunkwire.ReadKeyEnvelope).Valid() || !s.matches(raw) {
		return nil, errKeyEnvelope
	}
	return OpenDeltaKeyForRecipient(s.KeyScope, raw, recovery)
}

type AuthorizeKeyEnvelopeRequest func(context.Context, chunkwire.KeyEnvelopeIntent, func(context.Context, []byte) error) error

type HTTPKeyEnvelopeTransport struct {
	origin    *url.URL
	client    *http.Client
	authorize AuthorizeKeyEnvelopeRequest
}
type keyEnvelopeReceipt struct {
	SHA256  string `json:"envelopeSHA256"`
	Stored  *bool  `json:"stored"`
	Created *bool  `json:"created"`
}

// NewHTTPKeyEnvelopeTransport accepts only a fixed trusted HTTPS origin; the
// machine path and action are derived locally. Prefer the enrolled session
// adapter, which reuses the pinned origin, trusted TLS roots and proof counter.
func NewHTTPKeyEnvelopeTransport(origin string, client *http.Client, authorize AuthorizeKeyEnvelopeRequest) (*HTTPKeyEnvelopeTransport, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" || (u.Path != "" && u.Path != "/") || authorize == nil {
		return nil, errKeyEnvelope
	}
	u.Path = ""
	return &HTTPKeyEnvelopeTransport{origin: u, client: baselinePrivateHTTPClient(client), authorize: authorize}, nil
}

// Publish accepts only exact retained ciphertext matching the independently
// approved scope/digest. An ambiguous result returns an error: the caller
// must retain and retry these exact bytes, using a fresh proof. A registry
// response is a storage acknowledgement, not key recovery or sync readiness.
func (t *HTTPKeyEnvelopeTransport) Publish(ctx context.Context, s KeyEnvelopeScope, wrapped []byte) (bool, error) {
	i := s.intent(chunkwire.StoreKeyEnvelope)
	if !i.Valid() || !s.matches(wrapped) {
		return false, keyEnvelopeFail(i.Action, "invalid_approved_envelope", 0)
	}
	stable := bytes.Clone(wrapped)
	defer clear(stable)
	if !s.matches(stable) {
		return false, keyEnvelopeFail(i.Action, "invalid_approved_envelope", 0)
	}
	raw, err := t.request(ctx, i, stable)
	if err != nil {
		return false, err
	}
	var receipt keyEnvelopeReceipt
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&receipt) != nil || d.Decode(new(any)) != io.EOF || receipt.SHA256 != s.EnvelopeSHA256 || receipt.Stored == nil || !*receipt.Stored || receipt.Created == nil {
		return false, keyEnvelopeFail(i.Action, "receipt_mismatch", http.StatusOK)
	}
	return *receipt.Created, nil
}

// ReadMirror reads a workspace-delta envelope as an approved mirror node.
func (t *HTTPKeyEnvelopeTransport) ReadMirror(ctx context.Context, s KeyEnvelopeScope, actor string) ([]byte, error) {
	i := s.intent(chunkwire.ReadKeyEnvelope)
	i.ActorNode = actor
	if s.Purpose != chunkwire.KeyEnvelopeWorkspaceDelta || !i.Valid() {
		return nil, keyEnvelopeFail(i.Action, "invalid_scope", 0)
	}
	raw, err := t.request(ctx, i, nil)
	if err != nil {
		return nil, err
	}
	if s.EnvelopeSHA256 != AdoptedCopy && !s.matches(raw) || len(raw) < keyEnvelopeMinBytes || len(raw) > maxChunkKeyEnvelope {
		clear(raw)
		return nil, keyEnvelopeFail(i.Action, "digest_mismatch", http.StatusOK)
	}
	return raw, nil
}

// AdoptedCopy asks the registry for the adopted workspace-delta copy of the
// exact key id, epoch and workspace fingerprint (a mirror does not know its digest).
var AdoptedCopy = strings.Repeat("0", 64)

// Read never creates an envelope. It verifies length and digest before any
// caller attempts authenticated hybrid recovery.
func (t *HTTPKeyEnvelopeTransport) Read(ctx context.Context, s KeyEnvelopeScope) ([]byte, error) {
	i := s.intent(chunkwire.ReadKeyEnvelope)
	if !i.Valid() {
		return nil, keyEnvelopeFail(i.Action, "invalid_scope", 0)
	}
	raw, err := t.request(ctx, i, nil)
	if err != nil {
		return nil, err
	}
	if !s.matches(raw) {
		clear(raw)
		return nil, keyEnvelopeFail(i.Action, "digest_mismatch", http.StatusOK)
	}
	return raw, nil
}
func (t *HTTPKeyEnvelopeTransport) request(ctx context.Context, i chunkwire.KeyEnvelopeIntent, body []byte) ([]byte, error) {
	if t == nil || t.origin == nil || t.client == nil || t.authorize == nil || !i.Valid() {
		return nil, keyEnvelopeFail(i.Action, "invalid_scope", 0)
	}
	intent, err := json.Marshal(i)
	if err != nil || len(intent) > 1536 {
		return nil, keyEnvelopeFail(i.Action, "invalid_intent", 0)
	}
	u := *t.origin
	u.Path = KeyEnvelopePath + "/" + i.Action
	method := http.MethodPost
	if i.Action == chunkwire.StoreKeyEnvelope {
		method = http.MethodPut
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	submitted := false
	var response []byte
	var requestErr error
	authErr := t.authorize(ctx, i, func(proofCtx context.Context, credential []byte) error {
		if submitted {
			requestErr = keyEnvelopeFail(i.Action, "proof_reuse", 0)
			return requestErr
		}
		submitted = true
		requestErr = func() error {
			if proofCtx == nil || len(credential) == 0 || len(credential) > 2048 {
				return keyEnvelopeFail(i.Action, "invalid_credential", 0)
			}
			reqCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(proofCtx, cancel)
			defer stop()
			if err := proofCtx.Err(); err != nil {
				return err
			}
			var rd io.Reader
			if body != nil {
				rd = bytes.NewReader(body)
			}
			req, err := http.NewRequestWithContext(reqCtx, method, u.String(), rd)
			if err != nil {
				return keyEnvelopeFail(i.Action, "request_construction", 0)
			}
			req.Header.Set("Accept-Encoding", "identity")
			req.Header.Set("Wick-Key-Intent", base64.RawURLEncoding.EncodeToString(intent))
			req.Header.Set("Wick-Key-Credential", base64.RawURLEncoding.EncodeToString(credential))
			if body != nil {
				req.ContentLength = int64(len(body))
				req.GetBody = nil
				req.Header.Set("Content-Type", "application/octet-stream")
				req.Header.Set("Accept", "application/json")
			} else {
				req.Header.Set("Accept", "application/octet-stream")
			}
			resp, err := t.client.Do(req)
			if err != nil {
				return keyEnvelopeFail(i.Action, "network_or_tls", 0)
			}
			defer resp.Body.Close()
			if i.Action == chunkwire.ReadKeyEnvelope && resp.StatusCode == http.StatusNotFound {
				marks := resp.Header.Values("Wick-Key-Status")
				if len(marks) == 1 && marks[0] == "absent" {
					return ErrKeyEnvelopeAbsent
				}
			}
			if resp.StatusCode != http.StatusOK {
				return keyEnvelopeFail(i.Action, "http_status", resp.StatusCode)
			}
			typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			if resp.Uncompressed || strings.TrimSpace(resp.Header.Get("Content-Encoding")) != "" {
				return keyEnvelopeFail(i.Action, "response_encoding", resp.StatusCode)
			}
			if err != nil {
				return keyEnvelopeFail(i.Action, "response_media_type", resp.StatusCode)
			}
			limit := int64(keyEnvelopeResponseLimit)
			if i.Action == chunkwire.ReadKeyEnvelope {
				if typ != "application/octet-stream" {
					return keyEnvelopeFail(i.Action, "response_media_type", resp.StatusCode)
				}
				if resp.ContentLength < keyEnvelopeMinBytes || resp.ContentLength > maxChunkKeyEnvelope {
					return keyEnvelopeFail(i.Action, "response_length", resp.StatusCode)
				}
				limit = resp.ContentLength
			} else if typ != "application/json" {
				return keyEnvelopeFail(i.Action, "response_media_type", resp.StatusCode)
			}
			raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
			if err != nil || int64(len(raw)) > limit || (i.Action == chunkwire.ReadKeyEnvelope && int64(len(raw)) != resp.ContentLength) {
				clear(raw)
				return keyEnvelopeFail(i.Action, "response_body", resp.StatusCode)
			}
			response = raw
			return nil
		}()
		return requestErr
	})
	if authErr != nil || !submitted || requestErr != nil {
		clear(response)
		if requestErr != nil {
			return nil, requestErr
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, keyEnvelopeFail(i.Action, "authorization", 0)
	}
	return response, nil
}
