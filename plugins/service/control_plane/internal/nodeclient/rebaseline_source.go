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
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

var errRebaselineSource = errors.New("staged source rebaseline authorization unavailable")

// proposalAckError is intentionally opaque except for an allowlisted stage.
// It never includes the request, credential, response bytes or provider error.
type proposalAckError struct {
	stage string
	cause error
}

func (e *proposalAckError) Error() string { return e.cause.Error() }
func (e *proposalAckError) Unwrap() error { return e.cause }

// RebaselineProposalAckStage reports only a local fixed diagnostic category.
func RebaselineProposalAckStage(err error) string {
	var e *proposalAckError
	if !errors.As(err, &e) || e == nil {
		return ""
	}
	if ValidRebaselineProposalAckStage(e.stage) {
		return e.stage
	}
	return ""
}

func ValidRebaselineProposalAckStage(stage string) bool {
	switch stage {
	case "request", "sequence", "sequence-timeout", "transport", "transport-timeout", "response-status", "response-media", "response-body", "response-body-timeout", "response-canonical", "result":
		return true
	}
	return false
}

func rebaselineAckTimeout(ctx context.Context, err error) bool {
	var timeout net.Error
	return errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &timeout) && timeout.Timeout())
}

const rebaselineSourceLimit = 256 << 10

// rebaselineSourceRequestLimit bounds one staged rebaseline-source request.
// It is longer than the heartbeat requestLimit on purpose: the approval poll
// may sign the automatic approval through the independent signer inside the
// same request, and envelope/custody requests carry proof-bound bodies.
// Heartbeats and every other device call keep requestLimit. A var only so
// tests can shorten it.
var rebaselineSourceRequestLimit = 2 * time.Minute

// rebaselineTransientError marks a staged rebaseline-source failure that is
// worth retrying soon (transport, timeout, 429/5xx). Its text stays the
// opaque cause; no request, credential or provider text is attached.
type rebaselineTransientError struct{ cause error }

func (e *rebaselineTransientError) Error() string { return e.cause.Error() }
func (e *rebaselineTransientError) Unwrap() error { return e.cause }

// RebaselineSourceRefused carries the fixed reason code the authority
// returns (HTTP 409) when it refuses the approval read, e.g. an automatic
// approval the signer declined. It still unwraps to the opaque source error.
type RebaselineSourceRefused struct{ Reason string }

func (e *RebaselineSourceRefused) Error() string {
	return errRebaselineSource.Error() + ": " + e.Reason
}
func (e *RebaselineSourceRefused) Unwrap() error { return errRebaselineSource }

var rebaselineRefusedCode = regexp.MustCompile(`^rebaseline_(approval_refused|denied):[a-z0-9_-]{1,96}$`)

// rebaselineRefusal reads a bounded 409/403 body carrying a fixed code
// ("rebaseline_approval_refused:<code>" or "rebaseline_denied:<code>").
func rebaselineRefusal(body io.Reader) error {
	var v struct {
		Error string `json:"error"`
	}
	raw, e := io.ReadAll(io.LimitReader(body, 512))
	if e != nil || json.Unmarshal(raw, &v) != nil || !rebaselineRefusedCode.MatchString(v.Error) {
		return errRebaselineSource
	}
	return &RebaselineSourceRefused{Reason: strings.TrimPrefix(v.Error, "rebaseline_approval_refused:")}
}

// RebaselineStagingWait: the authority answered the approval read with a
// named staging state (HTTP 503): still staging the signed approval
// ("rebaseline_staging_pending[:reason]") or its last bounded staging round
// failed ("rebaseline_staging_failed:<reason>"). Reason is the authority's
// fixed-charset "<phase>:<code>". Not transient: the supervisor backs off
// 1, 2, 5, then 15 minutes instead of retrying every minute.
type RebaselineStagingWait struct {
	Failed bool
	Reason string
}

func (e *RebaselineStagingWait) Error() string {
	state := "rebaseline_staging_pending"
	if e.Failed {
		state = "rebaseline_staging_failed"
	}
	if e.Reason != "" {
		state += ":" + e.Reason
	}
	return errRebaselineSource.Error() + ": " + state
}
func (e *RebaselineStagingWait) Unwrap() error { return errRebaselineSource }

var rebaselineStagingCode = regexp.MustCompile(`^rebaseline_staging_(pending|failed)(?::([a-z0-9_.:-]{1,160}))?$`)

// rebaselineStagingState reads a bounded 503 body; nil unless it carries an
// exact staging state name.
func rebaselineStagingState(body io.Reader) *RebaselineStagingWait {
	var v struct {
		Error string `json:"error"`
	}
	raw, e := io.ReadAll(io.LimitReader(body, 512))
	if e != nil || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	m := rebaselineStagingCode.FindStringSubmatch(v.Error)
	if m == nil {
		return nil
	}
	return &RebaselineStagingWait{Failed: m[1] == "failed", Reason: m[2]}
}

// RebaselineSourceTransient reports whether a staged rebaseline-source error
// is a transport/timeout/rate-limit condition (retry soon), as opposed to a
// refusal or a missing approval (wait for the owner or authority).
func RebaselineSourceTransient(err error) bool {
	if err == nil {
		return false
	}
	var t *rebaselineTransientError
	var g *GateRateLimit
	var n net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &t) || errors.As(err, &g) || (errors.As(err, &n) && n.Timeout()) {
		return true
	}
	switch RebaselineProposalAckStage(err) {
	case "transport", "transport-timeout", "sequence-timeout", "response-body-timeout":
		return true
	}
	return false
}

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

// rebaselineSourceHTTP clones the session client (same origin, TLS roots and
// Gate backoff) with the rebaseline-source limit for both the client timeout
// and the response-header timeout; the shared client keeps requestLimit.
func (s *Session) rebaselineSourceHTTP() (*http.Client, func(), bool) {
	clone, closeIdle, ok := cloneGateTransport(s.client.http.Transport, rebaselineSourceRequestLimit)
	if !ok {
		return nil, func() {}, false
	}
	private := *s.client.http
	private.Transport = clone
	private.Timeout = rebaselineSourceRequestLimit
	return &private, closeIdle, true
}

// No caller-selected route or signing method is exposed. Each exported
// operation below constructs its own canonical exact proof/credential.
func (s *Session) rebaselineSourceRequest(ctx context.Context, path string, intent any, body []byte, contentType string, result any) error {
	fail := func(stage string) error {
		if path == "propose" {
			return &proposalAckError{stage: stage, cause: errRebaselineSource}
		}
		return errRebaselineSource
	}
	failTransient := func(stage string) error {
		cause := &rebaselineTransientError{cause: errRebaselineSource}
		if path == "propose" {
			return &proposalAckError{stage: stage, cause: cause}
		}
		return cause
	}
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || len(body) > rebaselineSourceLimit {
		return fail("request")
	}
	ctx, cancel := context.WithTimeout(ctx, rebaselineSourceRequestLimit)
	defer cancel()
	err := s.withNodeSequence(ctx, func(sequence uint64) error {
		i, e := json.Marshal(intent)
		if e != nil || len(i) > 1536 {
			return fail("request")
		}
		input := deviceProofInput(s.client.workspace, s.nodeID, syncProofPath, s.token, sequence, i)
		proof, e := s.client.device.signDeviceInput(input)
		clear(input)
		if e != nil {
			return fail("request")
		}
		credential, e := json.Marshal(SyncAuthorization{s.nodeID, s.token, sequence, proof})
		if e != nil {
			return fail("request")
		}
		defer clear(credential)
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+rebaselineSourceOrigin+path, bytes.NewReader(body))
		if e != nil {
			return fail("request")
		}
		req.Header.Set("Wick-Chunk-Intent", base64.RawURLEncoding.EncodeToString(i))
		req.Header.Set("Wick-Chunk-Credential", base64.RawURLEncoding.EncodeToString(credential))
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Accept", "application/json")
		if len(body) > 0 {
			req.Header.Set("Content-Type", contentType)
		}
		client, closeIdle, ok := s.rebaselineSourceHTTP()
		if !ok {
			return fail("request")
		}
		defer closeIdle()
		resp, e := client.Do(req)
		if e != nil {
			if rebaselineAckTimeout(ctx, e) {
				return failTransient("transport-timeout")
			}
			return failTransient("transport")
		}
		defer resp.Body.Close()
		typ, _, e := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if resp.StatusCode == http.StatusServiceUnavailable && path == "approval" {
			if wait := rebaselineStagingState(resp.Body); wait != nil {
				return wait
			}
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return failTransient("response-status")
		}
		if resp.StatusCode == http.StatusConflict && path == "approval" || resp.StatusCode == http.StatusForbidden && path != "propose" {
			return rebaselineRefusal(resp.Body)
		}
		if resp.StatusCode != 200 {
			return fail("response-status")
		}
		if e != nil || typ != "application/json" || resp.Uncompressed || resp.Header.Get("Content-Encoding") != "" {
			return fail("response-media")
		}
		raw, e := io.ReadAll(io.LimitReader(resp.Body, rebaselineSourceLimit+1))
		if e != nil || len(raw) > rebaselineSourceLimit {
			if e != nil && rebaselineAckTimeout(ctx, e) {
				return failTransient("response-body-timeout")
			}
			return fail("response-body")
		}
		defer clear(raw)
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(result) != nil || decoder.Decode(new(any)) != io.EOF {
			return fail("response-canonical")
		}
		canonical, e := json.Marshal(result)
		if e != nil || !bytes.Equal(canonical, raw) {
			return fail("response-canonical")
		}
		return nil
	})
	if err != nil {
		if path == "propose" {
			stage := RebaselineProposalAckStage(err)
			if stage == "" {
				stage = "sequence"
				if rebaselineAckTimeout(ctx, err) {
					stage = "sequence-timeout"
				}
			}
			var cause error = errRebaselineSource
			var transient *rebaselineTransientError
			if ctx.Err() != nil {
				cause = ctx.Err()
			} else if errors.As(err, &transient) {
				cause = transient
			}
			return &proposalAckError{stage: stage, cause: cause}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var transient *rebaselineTransientError
		if errors.As(err, &transient) {
			return transient
		}
		var refused *RebaselineSourceRefused
		if errors.As(err, &refused) {
			return refused
		}
		var wait *RebaselineStagingWait
		if errors.As(err, &wait) {
			return wait
		}
		return errRebaselineSource
	}
	return nil
}

func (s *Session) ProposeRebaselineSource(ctx context.Context, prepared []byte) (RebaselineSourceProposalResult, error) {
	var result RebaselineSourceProposalResult
	if s == nil || s.client == nil || !json.Valid(prepared) || len(prepared) > 32<<10 {
		return result, &proposalAckError{stage: "request", cause: errRebaselineSource}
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
		return RebaselineSourceProposalResult{}, &proposalAckError{stage: "result", cause: errRebaselineSource}
	}
	return result, nil
}

// RebaselineCandidateAck is metadata readback only, never approval or readiness.
// An expired result must not be published as a current proposal reference.
type RebaselineCandidateAck struct {
	Status         string `json:"status"`
	ProposalSHA256 string `json:"proposalSHA256,omitempty"`
}

func (s *Session) ReadRebaselineCandidateAck(ctx context.Context, prepared []byte) (RebaselineCandidateAck, error) {
	var result RebaselineCandidateAck
	var n struct {
		Preparation json.RawMessage `json:"preparation"`
	}
	var p struct {
		OperationID                  string `json:"operationId"`
		Workspace                    string `json:"workspace"`
		NodeID                       string `json:"sourceNode"`
		PriorPhysicalProvisionSHA256 string `json:"priorPhysicalProvisionSHA256"`
	}
	if s == nil || s.client == nil || len(prepared) > 32<<10 || json.Unmarshal(prepared, &n) != nil || json.Unmarshal(n.Preparation, &p) != nil || p.Workspace != s.client.workspace || p.NodeID != s.nodeID || !setupDigest.MatchString(p.OperationID) || !setupDigest.MatchString(p.PriorPhysicalProvisionSHA256) {
		return result, errRebaselineSource
	}
	i := struct {
		Action                       string `json:"action"`
		Workspace                    string `json:"workspace"`
		ActorNode                    string `json:"actor_node"`
		OperationID                  string `json:"operationId"`
		PreparationSHA256            string `json:"preparationSHA256"`
		PriorPhysicalProvisionSHA256 string `json:"priorPhysicalProvisionSHA256"`
		CandidateSHA256              string `json:"candidateSHA256"`
	}{"read_rebaseline_candidate_ack", p.Workspace, p.NodeID, p.OperationID, RebaselinePreparationSHA256(n.Preparation), p.PriorPhysicalProvisionSHA256, sourceDigest(append([]byte("wick/control-plane-rebaseline-candidate/v1\x00"), prepared...))}
	if e := s.rebaselineSourceRequest(ctx, "ack", i, nil, "", &result); e != nil {
		return RebaselineCandidateAck{}, e
	}
	if result.Status == "not-recorded" && result.ProposalSHA256 == "" || (result.Status == "recorded-current" || result.Status == "recorded-expired") && setupDigest.MatchString(result.ProposalSHA256) {
		return result, nil
	}
	return RebaselineCandidateAck{}, errRebaselineSource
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
	Status                     string `json:"status"`
	OperationID                string `json:"operationId"`
	PreparationSHA256          string `json:"preparationSHA256"`
	ProposalSHA256             string `json:"proposalSHA256,omitempty"`
	ContinuationGrantSHA256    string `json:"continuationGrantSHA256,omitempty"`
	ContinuationGrantExpiresAt int64  `json:"continuationGrantExpiresAt,omitempty"`
}

func RebaselinePreparationSHA256(raw []byte) string {
	return sourceDigest(append([]byte("wick/control-plane-rebaseline-preparation/v1\x00"), raw...))
}

// RecoverExpiredRebaselineSource signs the bounded canonical preparation,
// never the unprepared envelope or a caller-selected machine route.
func (s *Session) RecoverExpiredRebaselineSource(ctx context.Context, raw []byte) (RebaselineExpiredRecovery, error) {
	return s.recoverRebaselineSource(ctx, raw, "")
}

// RecoverRebaselineContinuation requires one exact owner-authorized grant;
// no caller-selected route or grant-free continuation is exposed.
func (s *Session) RecoverRebaselineContinuation(ctx context.Context, raw []byte, grant string) (RebaselineExpiredRecovery, error) {
	if !setupDigest.MatchString(grant) {
		return RebaselineExpiredRecovery{}, errRebaselineSource
	}
	return s.recoverRebaselineSource(ctx, raw, grant)
}
func (s *Session) recoverRebaselineSource(ctx context.Context, raw []byte, grant string) (RebaselineExpiredRecovery, error) {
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
	path, action := "recover_expired", "recover_expired_rebaseline_preparation"
	if grant != "" {
		path, action = "recover_continuation", "recover_rebaseline_continuation"
	}
	intent := struct {
		Action                       string `json:"action"`
		Workspace                    string `json:"workspace"`
		ActorNode                    string `json:"actor_node"`
		OperationID                  string `json:"operationId"`
		PreparationSHA256            string `json:"preparationSHA256"`
		PriorPhysicalProvisionSHA256 string `json:"priorPhysicalProvisionSHA256"`
		ExpiresAt                    int64  `json:"expiresAt"`
		ContinuationGrantSHA256      string `json:"continuationGrantSHA256,omitempty"`
	}{action, p.Workspace, p.NodeID, p.OperationID, digest, p.PriorPhysicalProvisionSHA256, p.ExpiresAt, grant}
	if e := s.rebaselineSourceRequest(ctx, path, intent, raw, "application/json", &result); e != nil {
		return RebaselineExpiredRecovery{}, e
	}
	if result.OperationID != p.OperationID || result.PreparationSHA256 != digest || result.ContinuationGrantSHA256 != grant || (grant != "" && (!setupDigest.MatchString(result.ProposalSHA256) || result.ContinuationGrantExpiresAt <= 0)) || (grant == "" && result.ContinuationGrantExpiresAt != 0) ||
		(result.ProposalSHA256 != "" && !setupDigest.MatchString(result.ProposalSHA256)) ||
		(result.Status != "expired-unsigned-abandoned" && result.Status != "retained") ||
		(result.Status == "retained" && result.ProposalSHA256 == "") {
		return RebaselineExpiredRecovery{}, errRebaselineSource
	}
	return result, nil
}
