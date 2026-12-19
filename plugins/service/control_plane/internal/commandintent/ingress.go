package commandintent

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const accessHeader = "Cf-Access-Jwt-Assertion"
const ownerApprovalBase = "/v1/private/control-plane/approval/"

// ErrReauthRequired is a correctly signed owner token outside MaxAge or past
// its expiry. It wraps ErrDenied; the handler answers 401 instead of 403.
var ErrReauthRequired = fmt.Errorf("%w: owner must sign in again", ErrDenied)

// ApprovalAccessTrust is separate from the management/Registry app. The
// trusted resolver may use only its deployed issuer's vetted JWKS cache. It
// must not take keys or URLs from tokens, requests or the management Worker.
type ApprovalAccessTrust struct {
	Issuer           string
	Audience         string
	ResolvePinnedKey func(context.Context, string) (*rsa.PublicKey, error)
	MaxAge           time.Duration
}

// OwnerActionResolver loads and cryptographically validates a current mailbox
// proposal with independent key, workspace and node pins. It must resolve
// by exact ID from a trusted private store, not from the request. It must
// enforce the owner's current eligibility for this proposal.
type OwnerActionResolver func(context.Context, Owner, string) (Action, error)

type ApprovalIngress struct {
	signer    *ReceiptAuthority
	trust     ApprovalAccessTrust
	proposals OwnerActionResolver
	now       func() time.Time
}

// NewApprovalIngress creates an opt-in handler. It never mounts a route,
// provisions an Access app or enrollment, or dispatches the proposal.
func NewApprovalIngress(signer *ReceiptAuthority, trust ApprovalAccessTrust, proposals OwnerActionResolver) (*ApprovalIngress, error) {
	if signer == nil || signer.approval == nil || proposals == nil || trust.ResolvePinnedKey == nil ||
		!validAccessIssuer(trust.Issuer) || len(trust.Audience) < 16 || !ownerRE.MatchString(trust.Audience) ||
		trust.MaxAge < 15*time.Second || trust.MaxAge > 15*time.Minute {
		return nil, ErrDenied
	}
	return &ApprovalIngress{signer: signer, trust: trust, proposals: proposals, now: time.Now}, nil
}

func exactJSON(raw []byte) (map[string]json.RawMessage, error) {
	if len(raw) == 0 || !utf8.Valid(raw) {
		return nil, ErrDenied
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, e := d.Token(); e != nil || t != json.Delim('{') {
		return nil, ErrDenied
	}
	m := map[string]json.RawMessage{}
	for d.More() {
		t, e := d.Token()
		k, ok := t.(string)
		if e != nil || !ok || len(k) == 0 || len(k) > 128 || len(m) >= 64 || m[k] != nil {
			return nil, ErrDenied
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, ErrDenied
		}
		m[k] = value
	}
	if t, e := d.Token(); e != nil || t != json.Delim('}') {
		return nil, ErrDenied
	}
	if _, e := d.Token(); e != io.EOF {
		return nil, ErrDenied
	}
	return m, nil
}

func decodeSegment(input string, limit int) ([]byte, error) {
	if len(input) == 0 || len(input) > rawURL.EncodedLen(limit) {
		return nil, ErrDenied
	}
	b, e := rawURL.DecodeString(input)
	if e != nil || len(b) > limit || rawURL.EncodeToString(b) != input {
		return nil, ErrDenied
	}
	return b, nil
}

func stringMember(m map[string]json.RawMessage, k string) string {
	var v string
	if json.Unmarshal(m[k], &v) != nil {
		return ""
	}
	return v
}

func claimsTime(m map[string]json.RawMessage, k string) (int64, error) {
	var v int64
	if json.Unmarshal(m[k], &v) != nil || v <= 0 || v > maxTimestampMS/1000 {
		return 0, ErrDenied
	}
	return v, nil
}

func (h *ApprovalIngress) authenticate(ctx context.Context, assert string) (Owner, error) {
	bad := func() (Owner, error) { return Owner{}, ErrDenied }
	if len(assert) == 0 || len(assert) > 8192 {
		return bad()
	}
	s := strings.Split(assert, ".")
	if len(s) != 3 {
		return bad()
	}
	hb, e := decodeSegment(s[0], 1024)
	if e != nil {
		return bad()
	}
	hm, e := exactJSON(hb)
	if e != nil {
		return bad()
	}
	for k := range hm {
		if k != "alg" && k != "kid" && k != "typ" {
			return bad()
		}
	}
	kid := stringMember(hm, "kid")
	if stringMember(hm, "alg") != "RS256" || !ownerRE.MatchString(kid) || (hm["typ"] != nil && stringMember(hm, "typ") != "JWT") {
		return bad()
	}
	pb, e := decodeSegment(s[1], 4096)
	if e != nil {
		return bad()
	}
	pm, e := exactJSON(pb)
	if e != nil {
		return bad()
	}
	cfg := h.signer.approval.cfg
	if stringMember(pm, "iss") != h.trust.Issuer || stringMember(pm, "sub") != cfg.Owner.Subject || stringMember(pm, "type") != "app" {
		return bad()
	}
	var aud []string
	if json.Unmarshal(pm["aud"], &aud) != nil || len(aud) != 1 || aud[0] != h.trust.Audience {
		return bad()
	}
	validTime := func() bool {
		at := h.now().Unix()
		issued, e := claimsTime(pm, "iat")
		if e != nil {
			return false
		}
		expires, e := claimsTime(pm, "exp")
		if e != nil || issued > at || expires <= at || expires <= issued || at-issued > int64(h.trust.MaxAge/time.Second) {
			return false
		}
		if pm["nbf"] != nil {
			nb, e := claimsTime(pm, "nbf")
			if e != nil || nb > at {
				return false
			}
		}
		return true
	}
	// Malformed time claims are refused before any key lookup. Age and
	// expiry are judged only after the signature checks out, so the caller
	// learns "sign in again" only for a genuine, merely stale token.
	if issued, e := claimsTime(pm, "iat"); e != nil {
		return bad()
	} else if expires, e := claimsTime(pm, "exp"); e != nil || expires <= issued {
		return bad()
	}
	signature, e := decodeSegment(s[2], 512)
	if e != nil {
		return bad()
	}
	key, e := h.trust.ResolvePinnedKey(ctx, kid)
	if e != nil || ctx.Err() != nil || key == nil || key.N == nil || key.N.BitLen() < 2048 || key.N.BitLen() > 4096 || key.E < 3 || key.E%2 == 0 || key.Size() != len(signature) {
		return bad()
	}
	hash := sha256.Sum256([]byte(s[0] + "." + s[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, hash[:], signature) != nil {
		return bad()
	}
	if !validTime() {
		return Owner{}, ErrReauthRequired
	}
	return cfg.Owner, nil
}

func (h *ApprovalIngress) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	blank := func(code int) { w.WriteHeader(code) }
	if h == nil || h.signer == nil {
		blank(http.StatusNotFound)
		return
	}
	command := strings.TrimPrefix(r.URL.Path, ownerApprovalBase)
	if command == r.URL.Path || (command != "challenge" && command != "consume" && command != "receipt") ||
		r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		blank(http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		blank(http.StatusMethodNotAllowed)
		return
	}
	origin := r.Header.Values("Origin")
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	auth := r.Header.Values(accessHeader)
	if len(origin) != 1 || origin[0] != h.signer.approval.cfg.Origin || e != nil || media != "application/json" || len(auth) != 1 {
		blank(http.StatusForbidden)
		return
	}
	owner, e := h.authenticate(r.Context(), auth[0])
	if errors.Is(e, ErrReauthRequired) {
		// A valid owner token that is too old or expired: sign in to the
		// approval Access application again. Distinct from a refusal.
		blank(http.StatusUnauthorized)
		return
	}
	if e != nil {
		blank(http.StatusForbidden)
		return
	}
	body, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if e != nil {
		blank(http.StatusBadRequest)
		return
	}
	m, e := exactJSON(body)
	id := stringMember(m, "proposal_id")
	if e != nil || !uuidRE.MatchString(id) {
		blank(http.StatusBadRequest)
		return
	}
	var ch string
	var assertion Assertion
	switch command {
	case "challenge":
		if len(m) != 1 {
			blank(http.StatusBadRequest)
			return
		}
	case "receipt":
		ch = stringMember(m, "challenge_id")
		if len(m) != 2 || !canonicalLength(ch, 16) {
			blank(http.StatusBadRequest)
			return
		}
	case "consume":
		ch = stringMember(m, "challenge_id")
		fields, err := exactJSON(m["assertion"])
		if len(m) != 3 || !canonicalLength(ch, 16) || err != nil || len(fields) != 5 ||
			json.Unmarshal(fields["credential_id"], &assertion.CredentialID) != nil ||
			json.Unmarshal(fields["user_handle"], &assertion.UserHandle) != nil ||
			json.Unmarshal(fields["client_data"], &assertion.ClientData) != nil ||
			json.Unmarshal(fields["authenticator_data"], &assertion.AuthenticatorData) != nil ||
			json.Unmarshal(fields["signature"], &assertion.Signature) != nil {
			blank(http.StatusBadRequest)
			return
		}
	}
	action, e := h.proposals(r.Context(), owner, id)
	if e != nil || r.Context().Err() != nil || action.ID != id || action.Workspace != h.signer.approval.cfg.Workspace {
		blank(http.StatusForbidden)
		return
	}
	var result any
	switch command {
	case "challenge":
		result, e = h.signer.approval.Issue(r.Context(), owner, action)
	case "consume":
		result, e = h.signer.Consume(r.Context(), owner, action, ch, assertion)
	case "receipt":
		result, e = h.signer.Read(r.Context(), owner, action, ch)
	}
	if e != nil {
		blank(http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
