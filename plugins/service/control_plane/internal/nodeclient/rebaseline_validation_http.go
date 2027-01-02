package nodeclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

const rebaselineValidationPath = "/v1/device/rebaseline-validation/"
const rebaselineValidationIntentHeader = "Wick-Rebaseline-Validation-Intent"
const rebaselineValidationCredentialHeader = "Wick-Rebaseline-Validation-Credential"

type rebaselineValidationIntent struct {
	Action         string `json:"action"`
	Workspace      string `json:"workspace"`
	Actor          string `json:"actor_node"`
	OperationID    string `json:"operationId"`
	PermitSHA256   string `json:"permitSHA256,omitempty"`
	ManifestSHA256 string `json:"manifestSHA256,omitempty"`
	ReceiptSHA256  string `json:"receiptSHA256,omitempty"`
	ValidatorNode  string `json:"validatorNode"`
	EnvelopeSHA256 string `json:"envelopeSHA256,omitempty"`
	Index          *int   `json:"index,omitempty"`
	ChunkSHA256    string `json:"chunkSHA256,omitempty"`
	ReportSHA256   string `json:"reportSHA256,omitempty"`
}

// Poll only a locally known explicit active validation operation. There is
// no generic list/discovery or idle polling by this adapter.
func (s *Session) PollRebaselineValidation(ctx context.Context, operationID string) (*SignedRebaselineValidationPermit, error) {
	if s == nil || !joinHash.MatchString(operationID) {
		return nil, errRebaselineValidation
	}
	var r struct {
		Permit *SignedRebaselineValidationPermit `json:"permit"`
	}
	if e := s.rebaselineValidationCall(ctx, "poll", rebaselineValidationIntent{OperationID: operationID, ValidatorNode: s.nodeID}, nil, &r, 8192); e != nil {
		return nil, e
	}
	if r.Permit != nil {
		b := r.Permit.Body
		switch {
		case b.OperationID != operationID:
			return nil, fmt.Errorf("%w: poll_permit_operation", errRebaselineValidation)
		case b.Validator.NodeID != s.nodeID:
			return nil, fmt.Errorf("%w: poll_permit_validator_node", errRebaselineValidation)
		case b.Validator.ProofFingerprint != s.fingerprint:
			return nil, fmt.Errorf("%w: poll_permit_proof_fingerprint", errRebaselineValidation)
		case !ValidatorModeMatches(b.Validator.Mode, b.SourceNode, s.nodeID):
			return nil, fmt.Errorf("%w: poll_permit_mode:%s", errRebaselineValidation, b.Validator.Mode)
		}
	}
	return r.Permit, nil // caller independently verifies signed permit and local pins
}
func (s *Session) validationIntent(v VerifiedRebaselineValidationPermit) (rebaselineValidationIntent, error) {
	if !s.MatchesRebaselineValidator(v, time.Now()) {
		return rebaselineValidationIntent{}, errRebaselineValidation
	}
	b := v.Body()
	return rebaselineValidationIntent{OperationID: b.OperationID, PermitSHA256: v.Digest(), ManifestSHA256: b.ManifestSHA256, ReceiptSHA256: b.ReceiptSHA256, ValidatorNode: b.Validator.NodeID}, nil
}

// The fixed adapter exposes only exact permitted staged reads. It never
// accepts an arbitrary object key, bucket, path or live Join operation.
func (s *Session) ReadRebaselineValidationManifest(ctx context.Context, v VerifiedRebaselineValidationPermit) (JoinR2Manifest, error) {
	var r JoinR2Manifest
	i, e := s.validationIntent(v)
	if e != nil {
		return r, e
	}
	if e = s.rebaselineValidationCall(ctx, "read_manifest", i, nil, &r, 65536); e != nil {
		return JoinR2Manifest{}, e
	}
	m, b := r.Manifest, v.Body()
	mr, e := json.Marshal(m)
	if e != nil {
		return JoinR2Manifest{}, errRebaselineValidation
	}
	rr, e := json.Marshal(r.Receipt)
	if e != nil || joinDigest(mr) != b.ManifestSHA256 || joinDigest(rr) != b.ReceiptSHA256 || r.EnvelopeDigest != b.RecipientEnvelopeSHA256 ||
		m.Workspace != b.Workspace || m.Sender != b.SourceNode || m.Receiver != b.SourceNode || m.Dataset != "all" || m.SnapshotID != b.SnapshotID || m.KeyID != b.KeyID || m.KeyEpoch != b.KeyEpoch || m.PolicyEpoch != b.PolicyEpoch || m.Generation != b.Generation || m.GraphID != b.GraphID {
		return JoinR2Manifest{}, errRebaselineValidation
	}
	return r, nil
}
func (s *Session) ReadRebaselineValidationEnvelope(ctx context.Context, v VerifiedRebaselineValidationPermit) ([]byte, error) {
	i, e := s.validationIntent(v)
	if e != nil {
		return nil, e
	}
	i.EnvelopeSHA256 = v.Body().RecipientEnvelopeSHA256
	var b []byte
	if e = s.rebaselineValidationCall(ctx, "read_envelope", i, nil, &b, 16384); e != nil {
		return nil, e
	}
	if len(b) < 1024 || joinDigest(b) != i.EnvelopeSHA256 {
		clear(b)
		return nil, errRebaselineValidation
	}
	return b, nil
}
func (s *Session) ReadRebaselineValidationChunk(ctx context.Context, v VerifiedRebaselineValidationPermit, k snapshotstream.ImmutableChunkRequest) ([]byte, error) {
	i, e := s.validationIntent(v)
	if e != nil {
		return nil, e
	}
	if k.ManifestSHA256 != i.ManifestSHA256 || k.Index < 0 || k.Index >= 512 || k.Bytes <= 0 || k.Bytes > snapshotstream.ChunkBytes || !joinHash.MatchString(k.SHA256) {
		return nil, errRebaselineValidation
	}
	i.Index = &k.Index
	i.ChunkSHA256 = k.SHA256
	var b []byte
	if e = s.rebaselineValidationCall(ctx, "read_chunk", i, nil, &b, int(k.Bytes)); e != nil {
		return nil, e
	}
	if int64(len(b)) != k.Bytes || joinDigest(b) != k.SHA256 {
		clear(b)
		return nil, errRebaselineValidation
	}
	return b, nil
}

// RebaselineValidationBulk is the short-lived capability open_bulk returns:
// it names only this permit's staged chunks and expires with the permit.
type RebaselineValidationBulk struct {
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expiresAt"`
	MaxChunks int    `json:"maxChunks"`
}

// RebaselineValidationBulkMaxChunks is the server cap for one range read.
const RebaselineValidationBulkMaxChunks = 8

var bulkTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// OpenRebaselineValidationBulk spends the one device proof and server proof
// pass; the returned token then serves parallel range reads.
func (s *Session) OpenRebaselineValidationBulk(ctx context.Context, v VerifiedRebaselineValidationPermit) (*RebaselineValidationBulk, error) {
	i, e := s.validationIntent(v)
	if e != nil {
		return nil, e
	}
	var r RebaselineValidationBulk
	if e = s.rebaselineValidationCall(ctx, "open_bulk", i, nil, &r, 4096); e != nil {
		return nil, e
	}
	if !bulkTokenPattern.MatchString(r.Token) || r.MaxChunks < 1 || r.MaxChunks > RebaselineValidationBulkMaxChunks || r.ExpiresAt <= time.Now().Unix() || r.ExpiresAt > v.Body().ExpiresAt {
		return nil, fmt.Errorf("%w: open_bulk_response_shape", errRebaselineValidation)
	}
	return &r, nil
}

// ReadRebaselineValidationChunks reads one contiguous range with the bulk
// token. No node sequence is spent, so ranges can run in parallel; every
// chunk is checked against the permit-pinned manifest size and SHA-256.
func (s *Session) ReadRebaselineValidationChunks(ctx context.Context, v VerifiedRebaselineValidationPermit, bulk *RebaselineValidationBulk, ks []snapshotstream.ImmutableChunkRequest) ([][]byte, error) {
	i, e := s.validationIntent(v)
	if e != nil {
		return nil, e
	}
	if bulk == nil || !bulkTokenPattern.MatchString(bulk.Token) || len(ks) < 1 || len(ks) > bulk.MaxChunks || len(ks) > RebaselineValidationBulkMaxChunks {
		return nil, fmt.Errorf("%w: read_chunks_request_shape", errRebaselineValidation)
	}
	if bulk.ExpiresAt <= time.Now().Unix() {
		return nil, &RebaselineValidationRefused{Reason: "rebaseline_denied:client_bulk_token_expired"}
	}
	var total int64
	for j, k := range ks {
		if k.ManifestSHA256 != i.ManifestSHA256 || k.Index != ks[0].Index+j || k.Index < 0 || k.Index >= 512 || k.Bytes <= 0 || k.Bytes > snapshotstream.ChunkBytes || !joinHash.MatchString(k.SHA256) {
			return nil, fmt.Errorf("%w: read_chunks_request_shape", errRebaselineValidation)
		}
		total += k.Bytes
	}
	if s == nil || s.client == nil || s.client.http == nil {
		return nil, errRebaselineValidation
	}
	header, e := json.Marshal(struct {
		OperationID string `json:"operationId"`
		Token       string `json:"token"`
		Start       int    `json:"start"`
		Count       int    `json:"count"`
	}{i.OperationID, bulk.Token, ks[0].Index, len(ks)})
	if e != nil {
		return nil, errRebaselineValidation
	}
	ctx, cancel := context.WithTimeout(ctx, rebaselineValidationRequestLimit)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+rebaselineValidationPath+"read_chunks", nil)
	if e != nil {
		return nil, errRebaselineValidation
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Wick-Rebaseline-Validation-Bulk", base64.RawURLEncoding.EncodeToString(header))
	response, e := s.rebaselineValidationHTTP().Do(req)
	if e != nil {
		return nil, fmt.Errorf("%w: read_chunks_transport: %.160s", errRebaselineValidation, e.Error())
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusTooManyRequests {
		if n, e := strconv.Atoi(response.Header.Get("Retry-After")); e == nil && n > 0 && n <= 300 {
			return nil, &GateRateLimit{RetryAfter: time.Duration(n) * time.Second}
		}
	}
	if response.StatusCode == http.StatusForbidden {
		return nil, rebaselineValidationRefusal(response.Body)
	}
	if response.StatusCode != http.StatusOK || response.Uncompressed || response.Header.Get("Content-Encoding") != "" || response.Header.Get("Content-Type") != "application/octet-stream" {
		return nil, fmt.Errorf("%w: read_chunks_response status=%d type=%q encoding=%q", errRebaselineValidation, response.StatusCode, response.Header.Get("Content-Type"), response.Header.Get("Content-Encoding"))
	}
	b, e := io.ReadAll(io.LimitReader(response.Body, total+1))
	if e != nil {
		return nil, fmt.Errorf("%w: read_chunks_transport: %.160s", errRebaselineValidation, e.Error())
	}
	if int64(len(b)) != total {
		clear(b)
		return nil, fmt.Errorf("%w: read_chunks_length got=%d want=%d", errRebaselineValidation, len(b), total)
	}
	out, at := make([][]byte, len(ks)), int64(0)
	for j, k := range ks {
		part := b[at : at+k.Bytes : at+k.Bytes]
		if joinDigest(part) != k.SHA256 {
			clear(b)
			return nil, fmt.Errorf("%w: read_chunks_digest_mismatch index=%d", errRebaselineValidation, k.Index)
		}
		out[j], at = part, at+k.Bytes
	}
	return out, nil
}
func (s *Session) ReportRebaselineValidation(ctx context.Context, v VerifiedRebaselineValidationPermit, result SignedRebaselineDetachedValidation) error {
	i, e := s.validationIntent(v)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(result)
	if e != nil {
		return errRebaselineValidation
	}
	if _, e = s.VerifyRetainedRebaselineDetachedValidation(v, raw, time.Now()); e != nil {
		return e
	}
	i.ReportSHA256 = joinDigest(raw)
	var r struct {
		Status       string `json:"status"`
		ReportSHA256 string `json:"reportSHA256"`
	}
	if e = s.rebaselineValidationCall(ctx, "report", i, raw, &r, 4096); e != nil {
		return e
	}
	if r.Status != "accepted" || r.ReportSHA256 != i.ReportSHA256 {
		return errRebaselineValidation
	}
	return nil
}

// Reuses the existing enrolled sequence allocator, device proof-v1 signing,
// pinned HTTPS client and shared backoff. Paths are fixed by the methods;
// no generic caller-supplied route, object reference, or credential accessor.
func (s *Session) rebaselineValidationCall(ctx context.Context, op string, i rebaselineValidationIntent, payload []byte, out any, limit int) error {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || limit < 1 || limit > snapshotstream.ChunkBytes {
		return errRebaselineValidation
	}
	switch op {
	case "poll", "read_manifest", "read_envelope", "read_chunk", "report", "open_bulk":
	default:
		return errRebaselineValidation
	}
	i.Action = "rebaseline_validation_" + op
	i.Workspace = s.client.workspace
	i.Actor = s.nodeID
	raw, e := json.Marshal(i)
	if e != nil {
		return errRebaselineValidation
	}
	ctx, cancel := context.WithTimeout(ctx, rebaselineValidationRequestLimit)
	defer cancel()
	httpClient := s.rebaselineValidationHTTP()
	return s.withNodeSequence(ctx, func(seq uint64) error {
		input := deviceProofInput(i.Workspace, i.Actor, syncProofPath, s.token, seq, raw)
		proof, e := s.client.device.signDeviceInput(input)
		clear(input)
		if e != nil {
			return errRebaselineValidation
		}
		cred, e := json.Marshal(SyncAuthorization{s.nodeID, s.token, seq, proof})
		if e != nil {
			return errRebaselineValidation
		}
		defer clear(cred)
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+rebaselineValidationPath+op, bytes.NewReader(payload))
		if e != nil {
			return errRebaselineValidation
		}
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set(rebaselineValidationIntentHeader, base64.RawURLEncoding.EncodeToString(raw))
		req.Header.Set(rebaselineValidationCredentialHeader, base64.RawURLEncoding.EncodeToString(cred))
		typ := "application/json"
		if _, ok := out.(*[]byte); ok {
			typ = "application/octet-stream"
		}
		req.Header.Set("Accept", typ)
		if len(payload) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		response, e := httpClient.Do(req)
		if e != nil {
			return fmt.Errorf("%w: %s_transport: %.160s", errRebaselineValidation, op, e.Error())
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusTooManyRequests {
			if n, e := strconv.Atoi(response.Header.Get("Retry-After")); e == nil && n > 0 && n <= 300 {
				return &GateRateLimit{RetryAfter: time.Duration(n) * time.Second}
			}
		}
		if response.StatusCode == http.StatusForbidden {
			return rebaselineValidationRefusal(response.Body)
		}
		if response.StatusCode != http.StatusOK || response.Uncompressed || response.Header.Get("Content-Encoding") != "" || response.Header.Get("Content-Type") != typ {
			return fmt.Errorf("%w: %s_response status=%d type=%q encoding=%q", errRebaselineValidation, op, response.StatusCode, response.Header.Get("Content-Type"), response.Header.Get("Content-Encoding"))
		}
		b, e := io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
		if e != nil || len(b) > limit {
			return fmt.Errorf("%w: %s_body_too_large limit=%d", errRebaselineValidation, op, limit)
		}
		if dst, ok := out.(*[]byte); ok {
			*dst = b
			return nil
		}
		defer clear(b)
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if de := dec.Decode(out); de != nil {
			return fmt.Errorf("%w: %s_decode: %.160s", errRebaselineValidation, op, de.Error())
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return fmt.Errorf("%w: %s_trailing_data", errRebaselineValidation, op)
		}
		return nil
	})
}

// RebaselineValidationRefused carries the fixed denial code from a 403
// validation poll/read/report ("rebaseline_denied:<code>"). It still unwraps
// to the opaque validation error.
type RebaselineValidationRefused struct{ Reason string }

func (e *RebaselineValidationRefused) Error() string {
	return errRebaselineValidation.Error() + ": " + e.Reason
}
func (e *RebaselineValidationRefused) Unwrap() error { return errRebaselineValidation }

var rebaselineValidationDeniedCode = regexp.MustCompile(`^rebaseline_denied:[a-z0-9_-]{1,96}$`)

// rebaselineValidationRefusal reads a bounded 403 body; an unnamed body stays
// "rebaseline_unavailable" so the node log always shows a reason.
func rebaselineValidationRefusal(body io.Reader) error {
	var v struct {
		Error string `json:"error"`
	}
	raw, e := io.ReadAll(io.LimitReader(body, 512))
	if e != nil || json.Unmarshal(raw, &v) != nil || !rebaselineValidationDeniedCode.MatchString(v.Error) {
		return &RebaselineValidationRefused{Reason: "rebaseline_unavailable"}
	}
	return &RebaselineValidationRefused{Reason: v.Error}
}

// rebaselineValidationRequestLimit bounds one validation poll/read/report.
// Each answers only after a server-side proof pass (about 30 s live), which
// the enrolled transport's 10 s response-header timeout always hung up on.
var rebaselineValidationRequestLimit = 2 * time.Minute

func (s *Session) rebaselineValidationHTTP() *http.Client {
	base := s.client.http
	if base == nil || base.Transport == nil {
		return base
	}
	if clone, _, ok := cloneGateTransport(base.Transport, rebaselineValidationRequestLimit); ok {
		return &http.Client{Transport: clone, Timeout: rebaselineValidationRequestLimit, CheckRedirect: base.CheckRedirect}
	}
	return base
}
