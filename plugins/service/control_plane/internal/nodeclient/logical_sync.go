package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/logicalmerge"
	"io"
	"net/http"
	"strconv"
	"time"
)

var errLogicalSync = errors.New("logical sync unavailable or not authorized")

const logicalMaxReply = 128 << 10

// LogicalRateLimit carries a bounded retry delay; callers persist the outbox
// and wait rather than reusing a proof or polling in a busy loop.
type LogicalRateLimit struct{ RetryAfter time.Duration }

func (e *LogicalRateLimit) Error() string { return "logical sync rate limited" }

type logicalIntent struct {
	Action    string `json:"action"`
	Workspace string `json:"workspace"`
	ActorNode string `json:"actor_node"`
	Reference string `json:"reference"`
}

// LogicalPublishReceipt is only the server response to the authenticated
// publication. Sender and each recipient verify pinned receipts before accepting.
type LogicalPublishReceipt = logicalmerge.LogicalPublicationReceipt
type LogicalRecipientPolicy func(context.Context, logicalmerge.LogicalDelivery) (logicalmerge.Recipient, error)

func logicalHash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// PublishLogical sends exact persisted outbound ciphertext; the caller must
// retain the outbox on ambiguous errors and re-use identical bytes later.
func (s *Session) PublishLogical(ctx context.Context, p logicalmerge.OutgoingLogical, graph string, pin *ecdsa.PublicKey) ([]LogicalPublishReceipt, error) {
	if s == nil || s.client == nil || pin == nil {
		return nil, errLogicalSync
	}
	manifest, err := logicalmerge.ValidateOutgoingLogical(p, graph, s.client.workspace, s.nodeID)
	if err != nil {
		return nil, errLogicalSync
	}
	if len(p.Manifest) < 1 || len(p.Manifest) > 32768 || len(p.Content) > replica.LogicalCipherLimit(manifest.Revision.Key) || len(p.Envelopes) < 1 || len(p.Envelopes) > 32 {
		return nil, errLogicalSync
	}
	envelopes := make([]string, len(p.Envelopes))
	for i, e := range p.Envelopes {
		if len(e) > 4096 {
			return nil, errLogicalSync
		}
		envelopes[i] = base64.RawURLEncoding.EncodeToString(e)
	}
	request, err := json.Marshal(struct {
		Manifest  string   `json:"manifest"`
		Content   string   `json:"content"`
		Envelopes []string `json:"envelopes"`
	}{p.Manifest, base64.RawURLEncoding.EncodeToString(p.Content), envelopes})
	if err != nil || len(request) > 256<<10 {
		return nil, errLogicalSync
	}
	defer clear(request)
	var reply struct {
		Receipts []LogicalPublishReceipt `json:"receipts"`
	}
	if err = s.logicalCall(ctx, "publish", logicalHash(p.Manifest), request, &reply); err != nil {
		return nil, err
	}
	if len(reply.Receipts) != len(envelopes) {
		return nil, errLogicalSync
	}
	for n, r := range reply.Receipts {
		rec := manifest.Recipients[n]
		if r.Node != rec.Node {
			return nil, errLogicalSync
		}
		d := logicalmerge.LogicalDelivery{Cursor: r.Cursor, GraphID: graph, Revision: manifest.Revision, RevisionID: manifest.RevisionID, ManifestSHA256: logicalHash(p.Manifest), CipherBytes: manifest.CipherBytes, Recipient: rec, Receipt: r.Receipt}
		grant := logicalmerge.Recipient{Node: rec.Node, RecoveryFingerprint: rec.RecoveryFingerprint, GrantEpoch: rec.GrantEpoch}
		if logicalmerge.VerifyLogicalDelivery(d, graph, s.client.workspace, grant, pin) != nil {
			return nil, errLogicalSync
		}
	}
	return reply.Receipts, nil
}

// PullLogical verifies the next exact cursor receipt under the configured
// authority pin before returning. The caller's grant resolver is mandatory.
// Empty inbox is not a durable checkpoint; commit only after detached replay.
func (s *Session) PullLogical(ctx context.Context, after uint64, graph string, pin *ecdsa.PublicKey, policy LogicalRecipientPolicy) (*logicalmerge.LogicalDelivery, error) {
	if after > 4096 || policy == nil || s == nil {
		return nil, errLogicalSync
	}
	var reply struct {
		Delivery *logicalmerge.LogicalDelivery `json:"delivery"`
	}
	if err := s.logicalCall(ctx, "pull", strconv.FormatUint(after, 10), nil, &reply); err != nil {
		return nil, err
	}
	if reply.Delivery == nil {
		return nil, nil
	}
	d := *reply.Delivery
	if d.Cursor != after+1 || d.Recipient.Node != s.nodeID {
		return nil, errLogicalSync
	}
	grant, err := policy(ctx, d)
	if err != nil || grant.Node != s.nodeID || logicalmerge.VerifyLogicalDelivery(d, graph, s.client.workspace, grant, pin) != nil {
		return nil, errLogicalSync
	}
	return &d, nil
}
func (s *Session) DownloadLogical(ctx context.Context, d logicalmerge.LogicalDelivery, graph string, pin *ecdsa.PublicKey, policy LogicalRecipientPolicy) ([]byte, []byte, error) {
	c, w, _, err := s.downloadLogical(ctx, d, graph, pin, policy, false, nil)
	return c, w, err
}
func (s *Session) DownloadLogicalWithPermit(ctx context.Context, d logicalmerge.LogicalDelivery, graph string, pin *ecdsa.PublicKey, policy LogicalRecipientPolicy) ([]byte, []byte, json.RawMessage, error) {
	return s.downloadLogical(ctx, d, graph, pin, policy, true, nil)
}
func (s *Session) downloadLogical(ctx context.Context, d logicalmerge.LogicalDelivery, graph string, pin *ecdsa.PublicKey, policy LogicalRecipientPolicy, wantPermit bool, attestation *replica.MappingAttestation) ([]byte, []byte, json.RawMessage, error) {
	if policy == nil || s == nil || s.client == nil || d.Recipient.Node != s.nodeID {
		return nil, nil, nil, errLogicalSync
	}
	grant, err := policy(ctx, d)
	if err != nil || grant.Node != s.nodeID || logicalmerge.VerifyLogicalDelivery(d, graph, s.client.workspace, grant, pin) != nil {
		return nil, nil, nil, errLogicalSync
	}
	var reply struct {
		Content      string          `json:"content"`
		Envelope     string          `json:"envelope"`
		RemotePermit json.RawMessage `json:"remotePermit,omitempty"`
	}
	ref := strconv.FormatUint(d.Cursor, 10)
	var body []byte
	if wantPermit {
		ref += ":apply"
		if attestation != nil {
			body, err = json.Marshal(attestation)
			if err != nil || len(body) > 8192 {
				return nil, nil, nil, errLogicalSync
			}
			ref += ":" + logicalHash(string(body))
		}
	}
	if err = s.logicalCall(ctx, "download", ref, body, &reply); err != nil {
		return nil, nil, nil, err
	}
	c, err := base64.RawURLEncoding.Strict().DecodeString(reply.Content)
	if err != nil || base64.RawURLEncoding.EncodeToString(c) != reply.Content {
		return nil, nil, nil, errLogicalSync
	}
	w, err := base64.RawURLEncoding.Strict().DecodeString(reply.Envelope)
	if err != nil || base64.RawURLEncoding.EncodeToString(w) != reply.Envelope || logicalmerge.VerifyLogicalDownload(d, c, w) != nil {
		return nil, nil, nil, errLogicalSync
	}
	again, err := policy(ctx, d)
	if err != nil || again != grant {
		return nil, nil, nil, errLogicalSync
	}
	if len(reply.RemotePermit) > 8192 || (!wantPermit && len(reply.RemotePermit) > 0) {
		return nil, nil, nil, errLogicalSync
	}
	return c, w, reply.RemotePermit, nil
}
func (s *Session) logicalCall(ctx context.Context, action, reference string, body []byte, out any) error {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || out == nil {
		return errLogicalSync
	}
	i := logicalIntent{"logical_" + action, s.client.workspace, s.nodeID, reference}
	raw, err := json.Marshal(i)
	if err != nil {
		return errLogicalSync
	}
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	return s.withNodeSequence(ctx, func(sequence uint64) error {
		input := deviceProofInput(s.client.workspace, s.nodeID, syncProofPath, s.token, sequence, raw)
		proof, err := s.client.device.signDeviceInput(input)
		clear(input)
		if err != nil {
			return errLogicalSync
		}
		a, err := json.Marshal(SyncAuthorization{s.nodeID, s.token, sequence, proof})
		if err != nil {
			return errLogicalSync
		}
		defer clear(a)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+"/v1/logical-sync/"+action, bytes.NewReader(body))
		if err != nil {
			return errLogicalSync
		}
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Wick-Logical-Intent", base64.RawURLEncoding.EncodeToString(raw))
		req.Header.Set("Wick-Logical-Credential", base64.RawURLEncoding.EncodeToString(a))
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		r, err := s.client.http.Do(req)
		if err != nil {
			return errLogicalSync
		}
		defer r.Body.Close()
		if r.StatusCode == http.StatusTooManyRequests {
			seconds, err := strconv.Atoi(r.Header.Get("Retry-After"))
			if err != nil || seconds < 1 || seconds > 3600 {
				seconds = 60
			}
			return &LogicalRateLimit{RetryAfter: time.Duration(seconds) * time.Second}
		}
		if r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != "application/json" {
			return errLogicalSync
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, logicalMaxReply+1))
		if err != nil || len(b) > logicalMaxReply {
			return errLogicalSync
		}
		defer clear(b)
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if dec.Decode(out) != nil {
			return errLogicalSync
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return errLogicalSync
		}
		return nil
	})
}

// DownloadLogicalWithCommitment carries a core-signed opaque mapping
// attestation; proof-v1 binds the exact canonical body digest.
func (s *Session) DownloadLogicalWithCommitment(ctx context.Context, d logicalmerge.LogicalDelivery, graph string, pin *ecdsa.PublicKey, policy LogicalRecipientPolicy, a replica.MappingAttestation) ([]byte, []byte, json.RawMessage, error) {
	if a.Claims.RevisionID != d.RevisionID || a.Claims.Node != d.Recipient.Node || a.Claims.Graph != graph || len(a.Signature) != 86 {
		return nil, nil, nil, errLogicalSync
	}
	return s.downloadLogical(ctx, d, graph, pin, policy, true, &a)
}

// ProposeMapping submits only a public policy commitment generated by the
// trusted local core. It cannot grant access, read local policy or sign.
func (s *Session) ProposeMapping(ctx context.Context, p replica.MappingOwnerProposal) (string, error) {
	if s == nil || s.client == nil || p.Approval.Workspace != s.client.workspace || p.Approval.Node != s.nodeID || !replica.Digest(p.Approval.PolicySHA256) || !replica.Digest(p.Approval.Graph) || len(p.Approval.RecordKeys) == 0 || len(p.Approval.RecordKeys) > 1024 || len(p.GrantPublicDER) > 4096 || len(p.RecoveryPublic) != 1622 {
		return "", errLogicalSync
	}
	body, e := json.Marshal(p)
	if e != nil || len(body) > 65536 {
		return "", errLogicalSync
	}
	var reply struct {
		Status       string `json:"status"`
		PolicySHA256 string `json:"policySHA256"`
	}
	if e = s.logicalCall(ctx, "mapping_propose", logicalHash(string(body)), body, &reply); e != nil {
		return "", e
	}
	if reply.PolicySHA256 != p.Approval.PolicySHA256 || (reply.Status != "awaiting-owner" && reply.Status != "approved") {
		return "", errLogicalSync
	}
	return reply.Status, nil
}
func (s *Session) ReadMappingApproval(ctx context.Context, p replica.MappingOwnerProposal) (replica.SignedMappingApproval, error) {
	var reply replica.SignedMappingApproval
	if s == nil || s.client == nil || p.Approval.Workspace != s.client.workspace || p.Approval.Node != s.nodeID || !replica.Digest(p.Approval.PolicySHA256) {
		return reply, errLogicalSync
	}
	if e := s.logicalCall(ctx, "mapping_read", p.Approval.PolicySHA256, nil, &reply); e != nil {
		return replica.SignedMappingApproval{}, e
	}
	want, _ := json.Marshal(p.Approval)
	have, _ := json.Marshal(reply.Approval)
	if !bytes.Equal(want, have) || reply.GrantPublicDER != p.GrantPublicDER || reply.RecoveryPublic != p.RecoveryPublic || len(reply.Signature) != 86 {
		return replica.SignedMappingApproval{}, errLogicalSync
	}
	// Core independently validates exact owner signature using protected pin.
	return reply, nil
}

// ReadCohort uses the exact enrolled identity and previously approved policy
// commitment. It may trigger only the private verified join grant graph;
// the returned public cohort is verified independently with the pinned key.
func (s *Session) ReadCohort(ctx context.Context, p replica.MappingOwnerProposal, pin *ecdsa.PublicKey) (replica.SignedCohort, []replica.RecipientPublic, error) {
	var v replica.SignedCohort
	if s == nil || s.client == nil || p.Approval.Workspace != s.client.workspace || p.Approval.Node != s.nodeID || !replica.Digest(p.Approval.PolicySHA256) {
		return v, nil, errLogicalSync
	}
	if e := s.logicalCall(ctx, "mapping_cohort", p.Approval.PolicySHA256, nil, &v); e != nil {
		return replica.SignedCohort{}, nil, e
	}
	members, e := replica.VerifyCohort(v, p, pin, time.Now())
	if e != nil {
		return replica.SignedCohort{}, nil, errLogicalSync
	}
	return v, members, nil
}

func (s *Session) SubmitConnectorCatalog(ctx context.Context, c replica.ConnectorCatalog) error {
	if s == nil || s.client == nil || c.Workspace != s.client.workspace || c.Node != s.nodeID || !replica.Digest(c.Graph) || len(c.Keys) > 256 {
		return errLogicalSync
	}
	raw, e := json.Marshal(c)
	if e != nil {
		return e
	}
	var result struct {
		Status string `json:"status"`
	}
	if e = s.logicalCall(ctx, "mapping_catalog", logicalHash(string(raw)), raw, &result); e != nil {
		return e
	}
	if result.Status != "accepted" {
		return errLogicalSync
	}
	return nil
}
func (s *Session) ReadConnectorUnion(ctx context.Context, c replica.ConnectorCatalog) ([]replica.Key, bool, error) {
	raw, e := json.Marshal(c)
	if e != nil {
		return nil, false, e
	}
	var result struct {
		Status string        `json:"status"`
		Keys   []replica.Key `json:"keys"`
	}
	if e = s.logicalCall(ctx, "mapping_union", logicalHash(string(raw)), nil, &result); e != nil {
		return nil, false, e
	}
	if result.Status == "waiting" && len(result.Keys) == 0 {
		return nil, false, nil
	}
	if result.Status != "ready" || len(result.Keys) == 0 || len(result.Keys) > 256 {
		return nil, false, errLogicalSync
	}
	for i, k := range result.Keys {
		if (k.Dataset != "connector" && !replica.OpaqueLogicalKey(k)) || !replica.Digest(k.ID) || (i > 0 && (result.Keys[i-1].Dataset > k.Dataset || result.Keys[i-1].Dataset == k.Dataset && result.Keys[i-1].ID >= k.ID)) {
			return nil, false, errLogicalSync
		}
	}
	return result.Keys, true, nil
}

// SubmitMatchEvidence carries a core-signed current-head attestation. The
// private authority independently verifies the local mapping pin and current
// committed heads; zero or pending heads never imply data equality.
func (s *Session) SubmitMatchEvidence(ctx context.Context, e replica.MatchEvidence) error {
	if s == nil || s.client == nil || e.Workspace != s.client.workspace || e.Node != s.nodeID || !replica.Digest(e.GraphID) || !replica.Digest(e.MappingDigest) || len(e.Heads) > 1024 || len(e.Signature) != 86 {
		return errLogicalSync
	}
	raw, err := json.Marshal(e)
	if err != nil || len(raw) > 262144 {
		return errLogicalSync
	}
	var reply struct {
		Status string `json:"status"`
	}
	if err = s.logicalCall(ctx, "mapping_match", logicalHash(string(raw)), raw, &reply); err != nil {
		return err
	}
	if reply.Status != "accepted" {
		return errLogicalSync
	}
	return nil
}
