package nodeclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

var errRebaselineSource = errors.New("staged source rebaseline authorization unavailable")

const rebaselineSourceLimit = 256 << 10
const rebaselineSourceOrigin = "/v1/device/rebaseline-source/"

type RebaselineSourcePackage struct {
	Trust          string `json:"trust"`
	Policy         string `json:"policy"`
	OwnerPublicDER []byte `json:"owner_public_der"`
}
type RebaselineSourceProposalResult struct {
	ProposalSHA256 string `json:"proposalSHA256"`
	Status         string `json:"status"`
}
type RebaselineSourceSetup struct {
	Approval json.RawMessage         `json:"approval"`
	Package  RebaselineSourcePackage `json:"package"`
}
type rebaselineSourceRef struct {
	Action         string `json:"action"`
	Workspace      string `json:"workspace"`
	ActorNode      string `json:"actor_node"`
	OperationID    string `json:"operationId"`
	ProposalSHA256 string `json:"proposalSHA256"`
}
type rebaselineSourceVerified struct {
	Verified bool `json:"verified"`
}

func sourceDigest(raw []byte) string {
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}
func (s *Session) rebaselineSourceRef(action, operation, digest string) (rebaselineSourceRef, error) {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || !setupDigest.MatchString(operation) || !setupDigest.MatchString(digest) {
		return rebaselineSourceRef{}, errRebaselineSource
	}
	return rebaselineSourceRef{action, s.client.workspace, s.nodeID, operation, digest}, nil
}

// No caller-selected route or signing method is exposed. Each exported
// operation below constructs its own canonical exact proof/credential.
func (s *Session) rebaselineSourceRequest(ctx context.Context, path string, intent any, body []byte, contentType string, result any) error {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || len(body) > rebaselineSourceLimit {
		return errRebaselineSource
	}
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	err := s.withNodeSequence(ctx, func(sequence uint64) error {
		i, e := json.Marshal(intent)
		if e != nil || len(i) > 1536 {
			return errRebaselineSource
		}
		input := deviceProofInput(s.client.workspace, s.nodeID, syncProofPath, s.token, sequence, i)
		proof, e := s.client.device.signDeviceInput(input)
		clear(input)
		if e != nil {
			return errRebaselineSource
		}
		credential, e := json.Marshal(SyncAuthorization{s.nodeID, s.token, sequence, proof})
		if e != nil {
			return errRebaselineSource
		}
		defer clear(credential)
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+rebaselineSourceOrigin+path, bytes.NewReader(body))
		if e != nil {
			return errRebaselineSource
		}
		req.Header.Set("Wick-Chunk-Intent", base64.RawURLEncoding.EncodeToString(i))
		req.Header.Set("Wick-Chunk-Credential", base64.RawURLEncoding.EncodeToString(credential))
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Accept", "application/json")
		if len(body) > 0 {
			req.Header.Set("Content-Type", contentType)
		}
		resp, e := s.client.http.Do(req)
		if e != nil {
			return errRebaselineSource
		}
		defer resp.Body.Close()
		typ, _, e := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if e != nil || typ != "application/json" || resp.StatusCode != 200 || resp.Uncompressed || resp.Header.Get("Content-Encoding") != "" {
			return errRebaselineSource
		}
		raw, e := io.ReadAll(io.LimitReader(resp.Body, rebaselineSourceLimit+1))
		if e != nil || len(raw) > rebaselineSourceLimit {
			return errRebaselineSource
		}
		defer clear(raw)
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(result) != nil || decoder.Decode(new(any)) != io.EOF {
			return errRebaselineSource
		}
		canonical, e := json.Marshal(result)
		if e != nil || !bytes.Equal(canonical, raw) {
			return errRebaselineSource
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errRebaselineSource
	}
	return nil
}

func (s *Session) ProposeRebaselineSource(ctx context.Context, prepared []byte) (RebaselineSourceProposalResult, error) {
	var result RebaselineSourceProposalResult
	if s == nil || s.client == nil || !json.Valid(prepared) || len(prepared) > 32<<10 {
		return result, errRebaselineSource
	}
	i := struct {
		Action          string `json:"action"`
		Workspace       string `json:"workspace"`
		ActorNode       string `json:"actor_node"`
		CandidateSHA256 string `json:"candidateSHA256"`
	}{"propose_rebaseline_candidate", s.client.workspace, s.nodeID, sourceDigest(append([]byte("wick/control-plane-rebaseline-candidate/v1\x00"), prepared...))}
	if e := s.rebaselineSourceRequest(ctx, "propose", i, prepared, "application/json", &result); e != nil {
		return RebaselineSourceProposalResult{}, e
	}
	if result.Status != "awaiting-owner" || !setupDigest.MatchString(result.ProposalSHA256) {
		return RebaselineSourceProposalResult{}, errRebaselineSource
	}
	return result, nil
}
func (s *Session) ReadRebaselineSourceApproval(ctx context.Context, operation, digest string) (json.RawMessage, error) {
	i, e := s.rebaselineSourceRef("read_rebaseline_approval", operation, digest)
	if e != nil {
		return nil, e
	}
	var result struct {
		Approval json.RawMessage `json:"approval"`
	}
	if e = s.rebaselineSourceRequest(ctx, "approval", i, nil, "", &result); e != nil {
		return nil, e
	}
	if len(result.Approval) < 2 || !json.Valid(result.Approval) {
		return nil, errRebaselineSource
	}
	// The native source must verify the pinned owner signature and full
	// proposal/target independently before using the returned approval.
	return result.Approval, nil
}
func (s *Session) ReadRebaselineSourceSetup(ctx context.Context, operation, digest string) (RebaselineSourceSetup, error) {
	var result RebaselineSourceSetup
	i, e := s.rebaselineSourceRef("read_rebaseline_setup", operation, digest)
	if e != nil {
		return result, e
	}
	if e = s.rebaselineSourceRequest(ctx, "setup", i, nil, "", &result); e != nil {
		return RebaselineSourceSetup{}, e
	}
	if len(result.Approval) < 2 || result.Package.Trust == "" || result.Package.Policy == "" || len(result.Package.OwnerPublicDER) == 0 || len(result.Package.OwnerPublicDER) > 512 {
		return RebaselineSourceSetup{}, errRebaselineSource
	}
	return result, nil
}
func (s *Session) VerifyRebaselineSourceSetup(ctx context.Context, operation, digest string) error {
	i, e := s.rebaselineSourceRef("verify_rebaseline_setup", operation, digest)
	if e != nil {
		return e
	}
	var result rebaselineSourceVerified
	if e = s.rebaselineSourceRequest(ctx, "verify_setup", i, nil, "", &result); e != nil {
		return e
	}
	if !result.Verified {
		return errRebaselineSource
	}
	return nil
}
func (s *Session) RecordRebaselineSourceCustody(ctx context.Context, operation, digest string, bundle []byte) error {
	ref, e := s.rebaselineSourceRef("record_rebaseline_custody", operation, digest)
	if e != nil {
		return e
	}
	if !json.Valid(bundle) || len(bundle) > rebaselineSourceLimit {
		return errRebaselineSource
	}
	i := struct {
		rebaselineSourceRef
		CustodySHA256 string `json:"custodySHA256"`
	}{ref, sourceDigest(bundle)}
	var result rebaselineSourceVerified
	if e = s.rebaselineSourceRequest(ctx, "custody", i, bundle, "application/json", &result); e != nil {
		return e
	}
	if !result.Verified {
		return errRebaselineSource
	}
	return nil
}
func (s *Session) StoreRebaselineSourceEnvelope(ctx context.Context, operation, digest string, scope chunkwire.KeyEnvelopeIntent, body []byte) error {
	ref, e := s.rebaselineSourceRef("store_rebaseline_key_envelope", operation, digest)
	if e != nil {
		return e
	}
	if !scope.Valid() || scope.Action != chunkwire.StoreKeyEnvelope || scope.Workspace != ref.Workspace || scope.ActorNode != ref.ActorNode || scope.Sender != ref.ActorNode || len(body) < 1024 || len(body) > 16<<10 || sourceDigest(body) != scope.EnvelopeSHA256 {
		return errRebaselineSource
	}
	i := struct {
		rebaselineSourceRef
		Purpose             string `json:"purpose"`
		Dataset             string `json:"dataset"`
		Sender              string `json:"sender"`
		Receiver            string `json:"receiver"`
		KeyID               string `json:"keyId"`
		KeyEpoch            uint32 `json:"keyEpoch"`
		RecoveryFingerprint string `json:"recoveryFingerprint"`
		EnvelopeSHA256      string `json:"envelopeSHA256"`
	}{ref, scope.Purpose, scope.Dataset, scope.Sender, scope.Receiver, scope.KeyID, scope.KeyEpoch, scope.RecoveryFingerprint, scope.EnvelopeSHA256}
	var result rebaselineSourceVerified
	if e = s.rebaselineSourceRequest(ctx, "envelope", i, body, "application/octet-stream", &result); e != nil {
		return e
	}
	if !result.Verified {
		return errRebaselineSource
	}
	return nil
}

// A finalized decision is returned only by the exact authoritative source
// status path, never by a generic receipt or source-supplied flag.
type RebaselineSourceActivation struct {
	Approval     json.RawMessage `json:"approval"`
	Activation   json.RawMessage `json:"activation"`
	Provisioning string          `json:"provisioning"`
	Finalized    bool            `json:"finalized"`
}

func (s *Session) ReadRebaselineSourceActivation(ctx context.Context, operation, digest string) (RebaselineSourceActivation, error) {
	var result RebaselineSourceActivation
	i, e := s.rebaselineSourceRef("read_rebaseline_activation", operation, digest)
	if e != nil {
		return result, e
	}
	if e = s.rebaselineSourceRequest(ctx, "activation", i, nil, "", &result); e != nil {
		return RebaselineSourceActivation{}, e
	}
	if len(result.Approval) < 2 || len(result.Activation) < 2 || result.Provisioning == "" || len(result.Provisioning) > 65536 || !result.Finalized {
		return RebaselineSourceActivation{}, errRebaselineSource
	}
	return result, nil
}

// RebaselineExpiredRecovery is an authority decision for one exact expired
// preparation. It does not grant a new owner approval or authorize capture.
type RebaselineExpiredRecovery struct {
	Status            string `json:"status"`
	OperationID       string `json:"operationId"`
	PreparationSHA256 string `json:"preparationSHA256"`
	ProposalSHA256    string `json:"proposalSHA256,omitempty"`
}

func RebaselinePreparationSHA256(raw []byte) string {
	return sourceDigest(append([]byte("wick/control-plane-rebaseline-preparation/v1\x00"), raw...))
}

// RecoverExpiredRebaselineSource signs the bounded canonical preparation,
// never the unprepared envelope or a caller-selected machine route.
func (s *Session) RecoverExpiredRebaselineSource(ctx context.Context, raw []byte) (RebaselineExpiredRecovery, error) {
	var result RebaselineExpiredRecovery
	var p struct {
		OperationID                  string `json:"operationId"`
		Workspace                    string `json:"workspace"`
		NodeID                       string `json:"sourceNode"`
		PriorPhysicalProvisionSHA256 string `json:"priorPhysicalProvisionSHA256"`
		ExpiresAt                    int64  `json:"expiresAt"`
	}
	if s == nil || s.client == nil || len(raw) > 32<<10 || json.Unmarshal(raw, &p) != nil ||
		!setupDigest.MatchString(p.OperationID) || !setupDigest.MatchString(p.PriorPhysicalProvisionSHA256) ||
		p.Workspace != s.client.workspace || p.NodeID != s.nodeID || p.ExpiresAt <= 0 {
		return result, errRebaselineSource
	}
	digest := RebaselinePreparationSHA256(raw)
	intent := struct {
		Action                       string `json:"action"`
		Workspace                    string `json:"workspace"`
		ActorNode                    string `json:"actor_node"`
		OperationID                  string `json:"operationId"`
		PreparationSHA256            string `json:"preparationSHA256"`
		PriorPhysicalProvisionSHA256 string `json:"priorPhysicalProvisionSHA256"`
		ExpiresAt                    int64  `json:"expiresAt"`
	}{"recover_expired_rebaseline_preparation", p.Workspace, p.NodeID, p.OperationID, digest, p.PriorPhysicalProvisionSHA256, p.ExpiresAt}
	if e := s.rebaselineSourceRequest(ctx, "recover_expired", intent, raw, "application/json", &result); e != nil {
		return RebaselineExpiredRecovery{}, e
	}
	if result.OperationID != p.OperationID || result.PreparationSHA256 != digest ||
		(result.ProposalSHA256 != "" && !setupDigest.MatchString(result.ProposalSHA256)) ||
		(result.Status != "expired-unsigned-abandoned" && result.Status != "retained") ||
		(result.Status == "retained" && result.ProposalSHA256 == "") {
		return RebaselineExpiredRecovery{}, errRebaselineSource
	}
	return result, nil
}
