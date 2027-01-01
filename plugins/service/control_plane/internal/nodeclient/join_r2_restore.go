package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

var workspaceRecoveryKeyID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

var errJoinR2 = errors.New("authorized R2 Join restore unavailable")

type JoinRestoreIntent struct {
	Kind                            string `json:"kind"`
	Workspace                       string `json:"workspace"`
	GraphID                         string `json:"graphId"`
	TicketHash                      string `json:"ticketHash"`
	SourceNode                      string `json:"sourceNode"`
	RecipientNode                   string `json:"recipientNode"`
	SourceRecoveryFingerprint       string `json:"sourceRecoveryFingerprint"`
	RecipientFingerprint            string `json:"recipientFingerprint"`
	RecipientRecoveryFingerprint    string `json:"recipientRecoveryFingerprint"`
	Dataset                         string `json:"dataset"`
	ManifestDigest                  string `json:"manifestDigest"`
	ReceiptDigest                   string `json:"receiptDigest"`
	Generation                      uint64 `json:"generation"`
	KeyEpoch                        uint32 `json:"keyEpoch"`
	PolicyEpoch                     uint64 `json:"policyEpoch"`
	ExpiresAt                       int64  `json:"expiresAt"`
	WorkspaceRecoveryFingerprint    string `json:"workspaceRecoveryFingerprint,omitempty"`
	WorkspaceRecoveryEnvelopeSHA256 string `json:"workspaceRecoveryEnvelopeSHA256,omitempty"`
	WorkspaceRecoveryKeyID          string `json:"workspaceRecoveryKeyId,omitempty"`
}

type JoinRestorePreview struct {
	ManifestDigest        string `json:"manifestDigest"`
	ReceiptDigest         string `json:"receiptDigest"`
	SchemaDigest          string `json:"schemaDigest"`
	ConnectorCount        int64  `json:"connectorCount"`
	CustomDefinitionCount int64  `json:"customDefinitionCount"`
	VerifiedAt            int64  `json:"verifiedAt"`
}
type SignedJoinRestorePermit struct {
	Intent            JoinRestoreIntent   `json:"intent"`
	Signature         string              `json:"signature"`
	RecipientPublic   string              `json:"recipientPublic"`
	EnvelopeDigest    string              `json:"envelopeDigest,omitempty"`
	EnvelopeCommitted bool                `json:"envelopeCommitted"`
	SchemaDigest      string              `json:"schemaDigest,omitempty"`
	ArtifactSignature string              `json:"artifactSignature,omitempty"`
	Preview           *JoinRestorePreview `json:"preview,omitempty"`
	PreviewSignature  string              `json:"previewSignature,omitempty"`
}

// VerifiedJoinRestorePermit has no exported mutable authority fields. A
// caller must supply its independently pinned local Join authority and exact
// expected decision, local node/recovery fingerprint before using it.
type VerifiedJoinRestorePermit struct {
	permit SignedJoinRestorePermit
}

func (v VerifiedJoinRestorePermit) Intent() JoinRestoreIntent { return v.permit.Intent }
func (v VerifiedJoinRestorePermit) EnvelopeDigest() string    { return v.permit.EnvelopeDigest }
func (v VerifiedJoinRestorePermit) PreviewReady() bool {
	return v.permit.Preview != nil && v.permit.PreviewSignature != ""
}
func (v VerifiedJoinRestorePermit) SchemaDigest() string { return v.permit.SchemaDigest }
func (v VerifiedJoinRestorePermit) EnvelopeReady() bool {
	return v.permit.EnvelopeCommitted && joinHash.MatchString(v.permit.EnvelopeDigest)
}
func (v VerifiedJoinRestorePermit) RecipientPublic() ([]byte, error) {
	return base64.RawURLEncoding.Strict().DecodeString(v.permit.RecipientPublic)
}

func VerifyJoinRestorePermit(p SignedJoinRestorePermit, pin *ecdsa.PublicKey, d JoinDecision, localNode, localRecovery string, now time.Time) (VerifiedJoinRestorePermit, error) {
	i := p.Intent
	if pin == nil || pin.Curve != elliptic.P256() || pin.X == nil || pin.Y == nil || !pin.Curve.IsOnCurve(pin.X, pin.Y) || i.Kind != "r2-existing-baseline" || i.Workspace != d.Workspace || i.GraphID != d.GraphID || i.TicketHash != d.TicketHash || i.SourceNode != d.SourceNode || i.Dataset != d.Dataset || i.ManifestDigest != d.ManifestDigest || i.ReceiptDigest != d.ReceiptDigest || i.Generation != d.Generation || i.KeyEpoch != d.KeyEpoch || i.SourceNode == i.RecipientNode || !idPattern.MatchString(i.SourceNode) || !idPattern.MatchString(i.RecipientNode) || !joinHash.MatchString(i.GraphID) || !validToken(i.TicketHash) || !validToken(i.RecipientFingerprint) || !joinHash.MatchString(i.SourceRecoveryFingerprint) || !joinHash.MatchString(i.RecipientRecoveryFingerprint) || i.SourceRecoveryFingerprint == i.RecipientRecoveryFingerprint || !joinHash.MatchString(i.ManifestDigest) || !joinHash.MatchString(i.ReceiptDigest) || i.Generation == 0 || i.Generation > 1<<53-1 || i.KeyEpoch == 0 || i.PolicyEpoch == 0 || i.PolicyEpoch > 1<<53-1 || i.ExpiresAt <= now.UnixMilli() || i.ExpiresAt > now.Add(4*time.Hour+2*time.Second).UnixMilli() || (p.EnvelopeDigest != "" && !joinHash.MatchString(p.EnvelopeDigest) || p.EnvelopeCommitted && !joinHash.MatchString(p.EnvelopeDigest)) {
		return VerifiedJoinRestorePermit{}, errJoinR2
	}
	if !(localNode == i.SourceNode && localRecovery == i.SourceRecoveryFingerprint || localNode == i.RecipientNode && localRecovery == i.RecipientRecoveryFingerprint) {
		return VerifiedJoinRestorePermit{}, errJoinR2
	}
	pubBytes, e := base64.RawURLEncoding.Strict().DecodeString(p.RecipientPublic)
	if e != nil || base64.RawURLEncoding.EncodeToString(pubBytes) != p.RecipientPublic || len(pubBytes) != 1216 || joinDigest(pubBytes) != i.RecipientRecoveryFingerprint {
		return VerifiedJoinRestorePermit{}, errJoinR2
	}
	if _, e = hpke.MLKEM768X25519().NewPublicKey(pubBytes); e != nil {
		return VerifiedJoinRestorePermit{}, errJoinR2
	}
	claims := []any{"wick-join-r2-restore-v1", i.Workspace, i.GraphID, i.TicketHash, i.SourceNode, i.RecipientNode, i.SourceRecoveryFingerprint, i.RecipientFingerprint, i.RecipientRecoveryFingerprint, i.Dataset, i.ManifestDigest, i.ReceiptDigest, i.Generation, i.KeyEpoch, i.PolicyEpoch, i.ExpiresAt}
	if i.WorkspaceRecoveryFingerprint != "" || i.WorkspaceRecoveryEnvelopeSHA256 != "" || i.WorkspaceRecoveryKeyID != "" {
		if !joinHash.MatchString(i.WorkspaceRecoveryFingerprint) || !joinHash.MatchString(i.WorkspaceRecoveryEnvelopeSHA256) || !workspaceRecoveryKeyID.MatchString(i.WorkspaceRecoveryKeyID) || i.WorkspaceRecoveryFingerprint == i.SourceRecoveryFingerprint || i.WorkspaceRecoveryFingerprint == i.RecipientRecoveryFingerprint {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
		claims = append(claims, "workspace-recovery", i.WorkspaceRecoveryFingerprint, i.WorkspaceRecoveryEnvelopeSHA256, i.WorkspaceRecoveryKeyID)
	}
	raw, e := json.Marshal(claims)
	if e != nil {
		return VerifiedJoinRestorePermit{}, errJoinR2
	}
	sig, e := base64.RawURLEncoding.Strict().DecodeString(p.Signature)
	if e != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != p.Signature {
		return VerifiedJoinRestorePermit{}, errJoinR2
	}
	sum := sha256.Sum256(raw)
	if !ecdsa.Verify(pin, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return VerifiedJoinRestorePermit{}, errJoinR2
	}
	if p.EnvelopeCommitted {
		if !joinHash.MatchString(p.SchemaDigest) || !joinHash.MatchString(p.EnvelopeDigest) {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
		artifact, err := json.Marshal([]any{"wick-join-r2-artifact-v1", i.Workspace, i.GraphID, i.TicketHash, i.ManifestDigest, i.ReceiptDigest, i.RecipientNode, i.RecipientRecoveryFingerprint, p.EnvelopeDigest, p.SchemaDigest})
		if err != nil {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
		as, err := base64.RawURLEncoding.Strict().DecodeString(p.ArtifactSignature)
		if err != nil || len(as) != 64 || base64.RawURLEncoding.EncodeToString(as) != p.ArtifactSignature {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
		h := sha256.Sum256(artifact)
		if !ecdsa.Verify(pin, h[:], new(big.Int).SetBytes(as[:32]), new(big.Int).SetBytes(as[32:])) {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
	}
	if p.Preview != nil {
		v := p.Preview
		if !p.EnvelopeCommitted || v.ManifestDigest != i.ManifestDigest || v.ReceiptDigest != i.ReceiptDigest || v.SchemaDigest != p.SchemaDigest || v.ConnectorCount < 0 || v.ConnectorCount > 100000 || v.CustomDefinitionCount < 0 || v.CustomDefinitionCount > 100000 || v.VerifiedAt <= 0 || v.VerifiedAt > now.UnixMilli() || v.VerifiedAt >= i.ExpiresAt {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
		body, err := json.Marshal([]any{"wick-join-r2-preview-v1", i.Workspace, i.GraphID, i.TicketHash, i.SourceNode, i.RecipientNode, i.ManifestDigest, i.ReceiptDigest, v.SchemaDigest, v.ConnectorCount, v.CustomDefinitionCount, v.VerifiedAt})
		if err != nil {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
		ps, err := base64.RawURLEncoding.Strict().DecodeString(p.PreviewSignature)
		if err != nil || len(ps) != 64 || base64.RawURLEncoding.EncodeToString(ps) != p.PreviewSignature {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
		h := sha256.Sum256(body)
		if !ecdsa.Verify(pin, h[:], new(big.Int).SetBytes(ps[:32]), new(big.Int).SetBytes(ps[32:])) {
			return VerifiedJoinRestorePermit{}, errJoinR2
		}
	} else if p.PreviewSignature != "" {
		return VerifiedJoinRestorePermit{}, errJoinR2
	}
	return VerifiedJoinRestorePermit{permit: p}, nil
}

// VerifyHistoricalJoinRestorePreview checks a completed signed snapshot
// acknowledgement at its verification timestamp. It returns no live access
// permit: all manifest, envelope and chunk access must use current-time
// VerifyJoinRestorePermit and private authority freshness checks.
func VerifyHistoricalJoinRestorePreview(p SignedJoinRestorePermit, pin *ecdsa.PublicKey, d JoinDecision, localNode, localRecovery string, now time.Time) error {
	if p.Preview == nil || p.Preview.VerifiedAt <= 0 || p.Preview.VerifiedAt > now.UnixMilli() {
		return errJoinR2
	}
	v, err := VerifyJoinRestorePermit(p, pin, d, localNode, localRecovery, time.UnixMilli(p.Preview.VerifiedAt))
	if err != nil || !v.PreviewReady() {
		return errJoinR2
	}
	return nil
}

type joinR2Intent struct {
	Action         string `json:"action"`
	Workspace      string `json:"workspace"`
	Actor          string `json:"actor_node"`
	TicketHash     string `json:"ticketHash,omitempty"`
	ManifestDigest string `json:"manifestDigest,omitempty"`
	RecipientNode  string `json:"recipientNode,omitempty"`
	EnvelopeDigest string `json:"envelopeDigest,omitempty"`
	SchemaDigest   string `json:"schemaDigest,omitempty"`
	Index          *int   `json:"index,omitempty"`
	ChunkDigest    string `json:"chunkDigest,omitempty"`
	PreviewDigest  string `json:"previewDigest,omitempty"`
}

func (s *Session) PollJoinR2Restore(ctx context.Context) (*SignedJoinRestorePermit, error) {
	var reply struct {
		Permit *SignedJoinRestorePermit `json:"permit"`
	}
	e := s.joinR2Call(ctx, "poll", joinR2Intent{}, nil, &reply, 16384)
	return reply.Permit, e
}

// PollJoinR2RestoreForTicket retrieves only the protected local pairing's
// exact ticket. The selector is included in the fresh enrolled device proof.
func (s *Session) PollJoinR2RestoreForTicket(ctx context.Context, ticketHash string) (*SignedJoinRestorePermit, error) {
	if !validToken(ticketHash) {
		return nil, errJoinR2
	}
	var reply struct {
		Permit *SignedJoinRestorePermit `json:"permit"`
	}
	err := s.joinR2Call(ctx, "poll", joinR2Intent{TicketHash: ticketHash}, nil, &reply, 16384)
	if err != nil {
		return nil, err
	}
	if reply.Permit != nil && reply.Permit.Intent.TicketHash != ticketHash {
		return nil, errJoinR2
	}
	return reply.Permit, nil
}

func (s *Session) joinR2Operation(v VerifiedJoinRestorePermit, op string) (joinR2Intent, error) {
	i := v.Intent()
	if s == nil || s.client == nil || i.Workspace != s.client.workspace || i.ExpiresAt <= time.Now().UnixMilli() || !joinHash.MatchString(i.ManifestDigest) || !validToken(i.TicketHash) || v.permit.Signature == "" {
		return joinR2Intent{}, errJoinR2
	}
	if (op == "publish_envelope" && s.nodeID != i.SourceNode) || (op != "publish_envelope" && (s.nodeID != i.RecipientNode || s.fingerprint != i.RecipientFingerprint)) {
		return joinR2Intent{}, errJoinR2
	}
	return joinR2Intent{TicketHash: i.TicketHash, ManifestDigest: i.ManifestDigest, RecipientNode: i.RecipientNode}, nil
}
func (s *Session) PublishJoinR2Envelope(ctx context.Context, v VerifiedJoinRestorePermit, body []byte, schemaDigest string) error {
	i, e := s.joinR2Operation(v, "publish_envelope")
	if e != nil || len(body) < 1024 || len(body) > 16384 || !joinHash.MatchString(schemaDigest) {
		return errJoinR2
	}
	i.EnvelopeDigest = joinDigest(body)
	i.SchemaDigest = schemaDigest
	var reply struct {
		Digest  string `json:"digest"`
		Stored  bool   `json:"stored"`
		Created bool   `json:"created"`
	}
	if e = s.joinR2Call(ctx, "publish_envelope", i, body, &reply, 4096); e != nil {
		return e
	}
	if !reply.Stored || reply.Digest != i.EnvelopeDigest {
		return errJoinR2
	}
	return nil
}
func (s *Session) ReadJoinR2Envelope(ctx context.Context, v VerifiedJoinRestorePermit) ([]byte, error) {
	i, e := s.joinR2Operation(v, "read_envelope")
	if e != nil || !v.EnvelopeReady() {
		return nil, errJoinR2
	}
	i.EnvelopeDigest = v.EnvelopeDigest()
	var b []byte
	if e = s.joinR2Call(ctx, "read_envelope", i, nil, &b, 16384); e != nil {
		return nil, e
	}
	if len(b) < 1024 || joinDigest(b) != i.EnvelopeDigest {
		return nil, errJoinR2
	}
	return b, nil
}

// ReadJoinR2WorkspaceKey returns the shared workspace key released to this
// recipient after the owner-approved Join (epoch + HPKE-sealed seed). The
// caller opens it with its own enrolled Join recovery key.
func (s *Session) ReadJoinR2WorkspaceKey(ctx context.Context, v VerifiedJoinRestorePermit) (uint32, []byte, error) {
	i, e := s.joinR2Operation(v, "read_workspace_key")
	if e != nil || !v.EnvelopeReady() || v.Intent().WorkspaceRecoveryFingerprint == "" {
		return 0, nil, errJoinR2
	}
	i.EnvelopeDigest = v.EnvelopeDigest()
	var b []byte
	if e = s.joinR2Call(ctx, "read_workspace_key", i, nil, &b, 4100); e != nil {
		return 0, nil, e
	}
	if len(b) < 4+64 {
		return 0, nil, errJoinR2
	}
	epoch := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	if epoch == 0 {
		return 0, nil, errJoinR2
	}
	return epoch, b[4:], nil
}

type JoinR2Manifest struct {
	Manifest       snapshotstream.ChunkManifest `json:"manifest"`
	Receipt        snapshotstream.ChunkReceipt  `json:"receipt"`
	EnvelopeDigest string                       `json:"envelopeDigest"`
}

func (s *Session) ReadJoinR2Manifest(ctx context.Context, v VerifiedJoinRestorePermit) (JoinR2Manifest, error) {
	var r JoinR2Manifest
	i, e := s.joinR2Operation(v, "read_manifest")
	if e != nil || !v.EnvelopeReady() {
		return r, errJoinR2
	}
	if e = s.joinR2Call(ctx, "read_manifest", i, nil, &r, 64<<10); e != nil {
		return r, e
	}
	raw, e := json.Marshal(r.Manifest)
	if e != nil || joinDigest(raw) != v.Intent().ManifestDigest || r.EnvelopeDigest != v.EnvelopeDigest() {
		return JoinR2Manifest{}, errJoinR2
	}
	receipt, e := json.Marshal(r.Receipt)
	if e != nil || joinDigest(receipt) != v.Intent().ReceiptDigest {
		return JoinR2Manifest{}, errJoinR2
	}
	return r, nil
}
func (s *Session) ReadJoinR2Chunk(ctx context.Context, v VerifiedJoinRestorePermit, expected snapshotstream.ImmutableChunkRequest) ([]byte, error) {
	i, e := s.joinR2Operation(v, "read_chunk")
	if e != nil || expected.ManifestSHA256 != v.Intent().ManifestDigest || expected.Index < 0 || expected.Index >= 512 || !joinHash.MatchString(expected.SHA256) || expected.Bytes < 1 || expected.Bytes > snapshotstream.ChunkBytes {
		return nil, errJoinR2
	}
	i.Index = &expected.Index
	i.ChunkDigest = expected.SHA256
	var b []byte
	if e = s.joinR2Call(ctx, "read_chunk", i, nil, &b, int(expected.Bytes)); e != nil {
		return nil, e
	}
	if int64(len(b)) != expected.Bytes || joinDigest(b) != expected.SHA256 {
		return nil, errJoinR2
	}
	return b, nil
}
func (s *Session) joinR2Call(ctx context.Context, op string, i joinR2Intent, body []byte, out any, limit int) error {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || limit < 1 || limit > snapshotstream.ChunkBytes {
		return errJoinR2
	}
	i.Action = "join_r2_" + op
	i.Workspace = s.client.workspace
	i.Actor = s.nodeID
	raw, e := json.Marshal(i)
	if e != nil {
		return errJoinR2
	}
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	return s.withNodeSequence(ctx, func(seq uint64) error {
		input := deviceProofInput(s.client.workspace, s.nodeID, syncProofPath, s.token, seq, raw)
		proof, e := s.client.device.signDeviceInput(input)
		clear(input)
		if e != nil {
			return errJoinR2
		}
		cred, e := json.Marshal(SyncAuthorization{s.nodeID, s.token, seq, proof})
		if e != nil {
			return errJoinR2
		}
		defer clear(cred)
		method := http.MethodPost
		if op == "publish_envelope" {
			method = http.MethodPut
		}
		req, e := http.NewRequestWithContext(ctx, method, s.client.origin+"/v1/database-join/r2/"+op, bytes.NewReader(body))
		if e != nil {
			return errJoinR2
		}
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Wick-Join-Intent", base64.RawURLEncoding.EncodeToString(raw))
		req.Header.Set("Wick-Join-Credential", base64.RawURLEncoding.EncodeToString(cred))
		if len(body) > 0 {
			if op == "report_preview" {
				req.Header.Set("Content-Type", "application/json")
			} else {
				req.Header.Set("Content-Type", "application/octet-stream")
			}
		}
		r, e := s.client.http.Do(req)
		if e != nil {
			return errJoinR2
		}
		defer r.Body.Close()
		if r.StatusCode == http.StatusTooManyRequests {
			if seconds, e := strconv.Atoi(r.Header.Get("Retry-After")); e == nil && seconds > 0 && seconds <= 300 {
				return &LogicalRateLimit{RetryAfter: time.Duration(seconds) * time.Second}
			}
		}
		if r.StatusCode != http.StatusOK {
			return errJoinR2
		}
		typ := "application/json"
		if _, ok := out.(*[]byte); ok {
			typ = "application/octet-stream"
		}
		if r.Header.Get("Content-Type") != typ {
			return errJoinR2
		}
		b, e := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
		if e != nil || len(b) > limit {
			return errJoinR2
		}
		if dst, ok := out.(*[]byte); ok {
			*dst = b
			return nil
		}
		defer clear(b)
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if dec.Decode(out) != nil {
			return errJoinR2
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return errJoinR2
		}
		return nil
	})
}

// ReportJoinR2Preview is an authenticated device-reported integrity result,
// not an import receipt or claim that live databases match.
func (s *Session) ReportJoinR2Preview(ctx context.Context, v VerifiedJoinRestorePermit, preview []byte) error {
	i, e := s.joinR2Operation(v, "report_preview")
	if e != nil || !v.EnvelopeReady() || len(preview) == 0 || len(preview) > 4096 {
		return errJoinR2
	}
	i.PreviewDigest = joinDigest(preview)
	var reply struct {
		Status string `json:"status"`
	}
	if e = s.joinR2Call(ctx, "report_preview", i, preview, &reply, 4096); e != nil {
		return e
	}
	if reply.Status != "accepted" {
		return errJoinR2
	}
	return nil
}
