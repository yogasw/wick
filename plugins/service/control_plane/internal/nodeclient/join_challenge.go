package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"time"
)

var errJoinProof = errors.New("database join recovery proof unavailable")
var joinHash = regexp.MustCompile(`^[a-f0-9]{64}$`)
var joinUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

const joinChallengeDomain = "wick/join-recovery-challenge/v1\x00"
const joinResponseDomain = "wick/join-recovery-response/v1\x00"

type JoinDecision struct {
	Workspace      string `json:"workspace"`
	SourceNode     string `json:"sourceNode"`
	Dataset        string `json:"dataset"`
	Strategy       string `json:"strategy"`
	ManifestDigest string `json:"manifestDigest"`
	ReceiptDigest  string `json:"receiptDigest"`
	Generation     uint64 `json:"generation"`
	KeyEpoch       uint32 `json:"keyEpoch"`
	GraphID        string `json:"graphId"`
	TicketHash     string `json:"ticketHash"`
	ExpiresAt      int64  `json:"expiresAt"`
	Signature      string `json:"signature"`
}
type JoinChallengeScope struct {
	Workspace           string `json:"workspace"`
	GraphID             string `json:"graphId"`
	TicketHash          string `json:"ticketHash"`
	SourceNode          string `json:"sourceNode"`
	RecipientNode       string `json:"recipientNode"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	ReceiptDigest       string `json:"receiptDigest"`
	ChallengeID         string `json:"challengeId"`
	ExpiresAt           int64  `json:"expiresAt"`
}
type JoinBootstrapPins struct {
	JoinPublicDER    string `json:"joinPublicDER"`
	OwnerPublicDER   string `json:"ownerPublicDER"`
	ReceiptPublicDER string `json:"receiptPublicDER"`
	RemotePublicDER  string `json:"remotePublicDER"`
}
type SourceJoinResume struct {
	RecipientNode        string `json:"recipientNode"`
	RecipientFingerprint string `json:"recipientFingerprint"`
	RecoveryFingerprint  string `json:"recoveryFingerprint"`
}
type SourceJoinTrustClaims struct {
	Decision                  JoinDecision      `json:"decision"`
	Pins                      JoinBootstrapPins `json:"pins"`
	SourceRecoveryFingerprint string            `json:"sourceRecoveryFingerprint"`
	Origin                    string            `json:"origin"`
	IssuedAt                  int64             `json:"issuedAt"`
	ExpiresAt                 int64             `json:"expiresAt"`
	Resume                    *SourceJoinResume `json:"resume,omitempty"`
}
type SignedSourceJoinTrust struct {
	Claims    SourceJoinTrustClaims `json:"claims"`
	Signature []byte                `json:"signature"`
}
type JoinSourceChallenge struct {
	Scope           JoinChallengeScope     `json:"scope"`
	Decision        JoinDecision           `json:"decision"`
	RecipientPublic string                 `json:"recipientPublic"`
	SourceTrust     *SignedSourceJoinTrust `json:"sourceTrust,omitempty"`
}
type JoinRecipientChallenge struct {
	Scope      JoinChallengeScope `json:"scope"`
	Decision   JoinDecision       `json:"decision"`
	Ciphertext string             `json:"ciphertext"`
}
type JoinChallengeOffer struct {
	Scope          JoinChallengeScope `json:"scope"`
	Ciphertext     string             `json:"ciphertext"`
	ResponseSHA256 string             `json:"responseSHA256"`
}
type JoinChallengeAnswer struct {
	Scope    JoinChallengeScope `json:"scope"`
	Response string             `json:"response"`
}

// JoinChallengePolicy verifies independently provisioned workspace, exact
// source receipt, graph, node identity and current owner grant. Authority
// signature and proof of possession alone do not authorize database access.
type JoinChallengePolicy func(context.Context, JoinDecision, JoinChallengeScope) error

func joinDigest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func joinAAD(s JoinChallengeScope) ([]byte, error) {
	if !idPattern.MatchString(s.Workspace) || !idPattern.MatchString(s.SourceNode) || !idPattern.MatchString(s.RecipientNode) || s.SourceNode == s.RecipientNode || !joinHash.MatchString(s.GraphID) || !validToken(s.TicketHash) || !joinHash.MatchString(s.RecoveryFingerprint) || !joinHash.MatchString(s.ReceiptDigest) || !joinUUID.MatchString(s.ChallengeID) || s.ExpiresAt < 1 {
		return nil, errJoinProof
	}
	raw, err := json.Marshal([]any{s.Workspace, s.GraphID, s.TicketHash, s.SourceNode, s.RecipientNode, s.RecoveryFingerprint, s.ReceiptDigest, s.ChallengeID, s.ExpiresAt})
	if err != nil {
		return nil, errJoinProof
	}
	return append([]byte(joinChallengeDomain), raw...), nil
}
func verifyJoinChallenge(ctx context.Context, s JoinChallengeScope, d JoinDecision, pin *ecdsa.PublicKey, now time.Time, policy JoinChallengePolicy) error {
	if _, err := joinAAD(s); err != nil || ctx.Err() != nil || now.IsZero() || s.ExpiresAt <= now.UnixMilli() || s.ExpiresAt > now.Add(5*time.Minute+10*time.Second).UnixMilli() || d.Workspace != s.Workspace || d.GraphID != s.GraphID || d.TicketHash != s.TicketHash || d.SourceNode != s.SourceNode || d.ReceiptDigest != s.ReceiptDigest || !idPattern.MatchString(d.Dataset) || (d.Strategy != "logical-merge" && d.Strategy != "empty-bootstrap") || !joinHash.MatchString(d.ManifestDigest) || d.Generation < 1 || d.Generation > 1<<53-1 || d.KeyEpoch < 1 || d.ExpiresAt <= 0 || pin == nil || pin.Curve != elliptic.P256() || pin.X == nil || pin.Y == nil || !pin.Curve.IsOnCurve(pin.X, pin.Y) || policy == nil {
		return errJoinProof
	}
	// The 5-minute invitation may expire after a verified enrollment claim;
	// only the separately scoped possession challenge remains valid. Policy
	// must independently verify that exact earlier claim and source custody.
	raw, err := json.Marshal([]any{"wick-database-join-v1", d.Workspace, d.SourceNode, d.Dataset, d.Strategy, d.GraphID, d.TicketHash, d.ExpiresAt, d.ManifestDigest, d.ReceiptDigest, d.Generation, d.KeyEpoch})
	if err != nil {
		return errJoinProof
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(d.Signature)
	if err != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != d.Signature {
		return errJoinProof
	}
	h := sha256.Sum256(raw)
	if !ecdsa.Verify(pin, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) || policy(ctx, d, s) != nil {
		return errJoinProof
	}
	return nil
}
func challengeResponse(aad, secret []byte) []byte {
	h := sha256.New()
	h.Write([]byte(joinResponseDomain))
	h.Write(aad)
	h.Write(secret)
	return h.Sum(nil)
}

// CreateJoinChallengeOffer runs on authorized source custody only. It sends
// neither a raw challenge nor the expected response; only X-Wing ciphertext
// and SHA-256(response). Persist/retry the exact offer if ACK is ambiguous.
func CreateJoinChallengeOffer(ctx context.Context, c JoinSourceChallenge, pin *ecdsa.PublicKey, now time.Time, policy JoinChallengePolicy) (JoinChallengeOffer, error) {
	if verifyJoinChallenge(ctx, c.Scope, c.Decision, pin, now, policy) != nil {
		return JoinChallengeOffer{}, errJoinProof
	}
	pub, err := base64.RawURLEncoding.Strict().DecodeString(c.RecipientPublic)
	if err != nil || len(pub) != 1216 || base64.RawURLEncoding.EncodeToString(pub) != c.RecipientPublic || joinDigest(pub) != c.Scope.RecoveryFingerprint {
		return JoinChallengeOffer{}, errJoinProof
	}
	recipient, err := hpke.MLKEM768X25519().NewPublicKey(pub)
	if err != nil {
		return JoinChallengeOffer{}, errJoinProof
	}
	aad, err := joinAAD(c.Scope)
	if err != nil {
		return JoinChallengeOffer{}, err
	}
	secret := make([]byte, 32)
	defer clear(secret)
	if _, err = rand.Read(secret); err != nil {
		return JoinChallengeOffer{}, errJoinProof
	}
	sealed, err := hpke.Seal(recipient, hpke.HKDFSHA256(), hpke.AES256GCM(), aad, secret)
	if err != nil || len(sealed) > 3072 {
		return JoinChallengeOffer{}, errJoinProof
	}
	response := challengeResponse(aad, secret)
	defer clear(response)
	if policy(ctx, c.Decision, c.Scope) != nil {
		return JoinChallengeOffer{}, errJoinProof
	}
	return JoinChallengeOffer{c.Scope, base64.RawURLEncoding.EncodeToString(sealed), joinDigest(response)}, nil
}

// AnswerJoinChallenge runs only with the destination's existing private
// recovery key. A proof response authorizes no credential or data transfer.
func AnswerJoinChallenge(ctx context.Context, c JoinRecipientChallenge, pin *ecdsa.PublicKey, now time.Time, private hpke.PrivateKey, policy JoinChallengePolicy) (JoinChallengeAnswer, error) {
	if verifyJoinChallenge(ctx, c.Scope, c.Decision, pin, now, policy) != nil || private == nil || private.KEM().ID() != hpke.MLKEM768X25519().ID() || joinDigest(private.PublicKey().Bytes()) != c.Scope.RecoveryFingerprint {
		return JoinChallengeAnswer{}, errJoinProof
	}
	cipher, err := base64.RawURLEncoding.Strict().DecodeString(c.Ciphertext)
	if err != nil || len(cipher) < 1 || len(cipher) > 3072 || base64.RawURLEncoding.EncodeToString(cipher) != c.Ciphertext {
		return JoinChallengeAnswer{}, errJoinProof
	}
	aad, err := joinAAD(c.Scope)
	if err != nil {
		return JoinChallengeAnswer{}, err
	}
	secret, err := hpke.Open(private, hpke.HKDFSHA256(), hpke.AES256GCM(), aad, cipher)
	if err != nil || len(secret) != 32 {
		clear(secret)
		return JoinChallengeAnswer{}, errJoinProof
	}
	defer clear(secret)
	response := challengeResponse(aad, secret)
	defer clear(response)
	if policy(ctx, c.Decision, c.Scope) != nil {
		return JoinChallengeAnswer{}, errJoinProof
	}
	return JoinChallengeAnswer{c.Scope, base64.RawURLEncoding.EncodeToString(response)}, nil
}

func (s *Session) PollJoinSourceChallenge(ctx context.Context) (*JoinSourceChallenge, error) {
	var reply struct {
		Challenge *JoinSourceChallenge `json:"challenge"`
	}
	if err := s.joinProofCall(ctx, "source", "next", nil, &reply); err != nil {
		return nil, err
	}
	if reply.Challenge != nil && (reply.Challenge.Scope.SourceNode != s.nodeID || reply.Challenge.Scope.Workspace != s.client.workspace) {
		return nil, errJoinProof
	}
	return reply.Challenge, nil
}
func (s *Session) PollJoinRecipientChallenge(ctx context.Context) (*JoinRecipientChallenge, error) {
	var reply struct {
		Challenge *JoinRecipientChallenge `json:"challenge"`
	}
	if err := s.joinProofCall(ctx, "recipient", "next", nil, &reply); err != nil {
		return nil, err
	}
	if reply.Challenge != nil && (reply.Challenge.Scope.RecipientNode != s.nodeID || reply.Challenge.Scope.Workspace != s.client.workspace) {
		return nil, errJoinProof
	}
	return reply.Challenge, nil
}
func (s *Session) SubmitJoinChallengeOffer(ctx context.Context, o JoinChallengeOffer) error {
	if s == nil || s.client == nil || o.Scope.SourceNode != s.nodeID || o.Scope.Workspace != s.client.workspace {
		return errJoinProof
	}
	raw, err := json.Marshal(o)
	if err != nil || len(raw) > 8192 {
		return errJoinProof
	}
	var reply struct {
		Accepted bool `json:"accepted"`
	}
	if err = s.joinProofCall(ctx, "offer", joinDigest(raw), raw, &reply); err != nil || !reply.Accepted {
		return errJoinProof
	}
	return nil
}
func (s *Session) SubmitJoinChallengeAnswer(ctx context.Context, a JoinChallengeAnswer) error {
	if s == nil || s.client == nil || a.Scope.RecipientNode != s.nodeID || a.Scope.Workspace != s.client.workspace {
		return errJoinProof
	}
	raw, err := json.Marshal(a)
	if err != nil || len(raw) > 4096 {
		return errJoinProof
	}
	defer clear(raw)
	var reply struct {
		Accepted bool `json:"accepted"`
	}
	if err = s.joinProofCall(ctx, "answer", joinDigest(raw), raw, &reply); err != nil || !reply.Accepted {
		return errJoinProof
	}
	return nil
}
func (s *Session) joinProofCall(ctx context.Context, op, reference string, body []byte, out any) error {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) {
		return errJoinProof
	}
	i := logicalIntent{"join_challenge_" + op, s.client.workspace, s.nodeID, reference}
	raw, err := json.Marshal(i)
	if err != nil {
		return errJoinProof
	}
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	return s.withNodeSequence(ctx, func(sequence uint64) error {
		input := deviceProofInput(s.client.workspace, s.nodeID, syncProofPath, s.token, sequence, raw)
		proof, err := s.client.device.signDeviceInput(input)
		clear(input)
		if err != nil {
			return errJoinProof
		}
		credential, err := json.Marshal(SyncAuthorization{s.nodeID, s.token, sequence, proof})
		if err != nil {
			return errJoinProof
		}
		defer clear(credential)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+"/v1/database-join/"+op, bytes.NewReader(body))
		if err != nil {
			return errJoinProof
		}
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Wick-Join-Intent", base64.RawURLEncoding.EncodeToString(raw))
		req.Header.Set("Wick-Join-Credential", base64.RawURLEncoding.EncodeToString(credential))
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		r, err := s.client.http.Do(req)
		if err != nil {
			return errJoinProof
		}
		defer r.Body.Close()
		if r.StatusCode != 200 || r.Header.Get("Content-Type") != "application/json" {
			return errJoinProof
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, 16385))
		if err != nil || len(b) > 16384 {
			return errJoinProof
		}
		defer clear(b)
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if dec.Decode(out) != nil {
			return errJoinProof
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return errJoinProof
		}
		return nil
	})
}

// JoinProofTick services one source and one recipient challenge using the
// independently provisioned authority pin and live grant resolver. Polling
// after an ambiguous response is safe: source sees only unoffered challenges,
// recipient sees only unanswered challenges. Do not log proof/token payloads.
// It does not restore, upload or change the database. The native supervisor
// must be explicitly authorized and bound to the provisioned device state.
type JoinProofTick struct{ Offered, Answered bool }

func (s *Session) RunJoinProofTick(ctx context.Context, pin *ecdsa.PublicKey, private hpke.PrivateKey, policy JoinChallengePolicy) (JoinProofTick, error) {
	if s == nil || pin == nil || policy == nil {
		return JoinProofTick{}, errJoinProof
	}
	var result JoinProofTick
	source, err := s.PollJoinSourceChallenge(ctx)
	if err != nil {
		return result, err
	}
	if source != nil {
		offer, err := CreateJoinChallengeOffer(ctx, *source, pin, time.Now(), policy)
		if err != nil {
			return result, err
		}
		if err = s.SubmitJoinChallengeOffer(ctx, offer); err != nil {
			return result, err
		}
		result.Offered = true
	}
	recipient, err := s.PollJoinRecipientChallenge(ctx)
	if err != nil {
		return result, err
	}
	if recipient != nil {
		answer, err := AnswerJoinChallenge(ctx, *recipient, pin, time.Now(), private, policy)
		if err != nil {
			return result, err
		}
		if err = s.SubmitJoinChallengeAnswer(ctx, answer); err != nil {
			return result, err
		}
		result.Answered = true
	}
	return result, nil
}

// VerifyJoinInvitationDecision validates the exact owner-authorized decision
// inside the one-token envelope against its public authority pin and inner
// ticket. No private recovery or storage capability is contained in it.
func VerifyJoinInvitationDecision(d JoinDecision, pin *ecdsa.PublicKey, workspace, ticket string, expires int64, now time.Time) error {
	if d.Workspace != workspace || d.ExpiresAt != expires || d.ExpiresAt <= now.UnixMilli() || d.ExpiresAt > now.Add(5*time.Minute+10*time.Second).UnixMilli() || !idPattern.MatchString(d.SourceNode) || !idPattern.MatchString(d.Dataset) || d.Strategy != "logical-merge" || !joinHash.MatchString(d.GraphID) || !joinHash.MatchString(d.ManifestDigest) || !joinHash.MatchString(d.ReceiptDigest) || d.Generation < 1 || d.Generation > 1<<53-1 || d.KeyEpoch < 1 || !validToken(ticket) || pin == nil || pin.Curve != elliptic.P256() || pin.X == nil || pin.Y == nil || !pin.Curve.IsOnCurve(pin.X, pin.Y) {
		return errJoinProof
	}
	h := sha256.Sum256([]byte(ticket))
	if d.TicketHash != base64.RawURLEncoding.EncodeToString(h[:]) {
		return errJoinProof
	}
	raw, e := json.Marshal([]any{"wick-database-join-v1", d.Workspace, d.SourceNode, d.Dataset, d.Strategy, d.GraphID, d.TicketHash, d.ExpiresAt, d.ManifestDigest, d.ReceiptDigest, d.Generation, d.KeyEpoch})
	if e != nil {
		return errJoinProof
	}
	sig, e := base64.RawURLEncoding.Strict().DecodeString(d.Signature)
	if e != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != d.Signature {
		return errJoinProof
	}
	sum := sha256.Sum256(raw)
	if !ecdsa.Verify(pin, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return errJoinProof
	}
	return nil
}
