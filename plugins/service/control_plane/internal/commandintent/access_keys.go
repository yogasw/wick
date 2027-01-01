package commandintent

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const approvalJWKSPath = "/cdn-cgi/access/certs"
const approvalKeyTTL = 3 * time.Minute
const approvalRefreshFloor = 10 * time.Second

// ApprovalJWKS resolves only the configured Access authority's keys, over
// HTTPS without redirects. The caller independently configures a dedicated
// approval application audience; keys alone do not authorize a request.
type ApprovalJWKS struct {
	url                  string
	fetch                *http.Client
	now                  func() time.Time
	mu                   sync.Mutex
	keys                 map[string]*rsa.PublicKey
	expires, lastAttempt time.Time
}

func validAccessIssuer(value string) bool {
	u, e := url.Parse(value)
	return e == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" &&
		u.Port() == "" && strings.HasSuffix(u.Host, ".cloudflareaccess.com") && u.Host != ".cloudflareaccess.com" && u.Host == strings.ToLower(u.Host) && len(u.Host) <= 253
}

// NewApprovalJWKS configures no endpoints, sends no login credentials, and
// cannot load keys from a JWT jku/x5u value. Cache expiry and refresh failure
// fail closed; a noisy unknown kid cannot force unbounded provider requests.
func NewApprovalJWKS(issuer string) (*ApprovalJWKS, error) {
	if !validAccessIssuer(issuer) {
		return nil, ErrDenied
	}
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, TLSHandshakeTimeout: 3 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second, IdleConnTimeout: 30 * time.Second, MaxIdleConnsPerHost: 2}
	client := &http.Client{Transport: tr, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &ApprovalJWKS{url: issuer + approvalJWKSPath, fetch: client, now: time.Now}, nil
}

func copyRSA(key *rsa.PublicKey) *rsa.PublicKey {
	return &rsa.PublicKey{N: new(big.Int).Set(key.N), E: key.E}
}

// Resolve can be used as ApprovalAccessTrust.ResolvePinnedKey. Only a
// trusted deployment-time Issuer supplies the fixed URL. Key refresh is
// serialized, bounded, and never retries or follows a redirect.
func (s *ApprovalJWKS) Resolve(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if s == nil || s.fetch == nil || s.now == nil || ctx.Err() != nil || !ownerRE.MatchString(kid) {
		return nil, ErrDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if ctx.Err() != nil || (!s.lastAttempt.IsZero() && now.Before(s.lastAttempt)) {
		return nil, ErrDenied
	}
	if k := s.keys[kid]; k != nil && now.Before(s.expires) {
		return copyRSA(k), nil
	}
	if !s.lastAttempt.IsZero() && now.Sub(s.lastAttempt) < approvalRefreshFloor {
		return nil, ErrDenied
	}
	s.lastAttempt = now
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if e != nil {
		return nil, ErrDenied
	}
	req.Header.Set("Accept", "application/json")
	r, e := s.fetch.Do(req)
	if e != nil {
		return nil, ErrDenied
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, ErrDenied
	}
	body, e := io.ReadAll(io.LimitReader(r.Body, 128*1024+1))
	if e != nil || len(body) > 128*1024 || ctx.Err() != nil {
		return nil, ErrDenied
	}
	keys, e := approvalRS256Keys(body)
	at := s.now()
	if e != nil || at.Before(now) {
		return nil, ErrDenied
	}
	s.keys, s.expires = keys, at.Add(approvalKeyTTL)
	if k := keys[kid]; k != nil {
		return copyRSA(k), nil
	}
	return nil, ErrDenied
}

func approvalRS256Keys(body []byte) (map[string]*rsa.PublicKey, error) {
	m, e := exactJSON(body)
	if e != nil {
		return nil, ErrDenied
	}
	var records []json.RawMessage
	if json.Unmarshal(m["keys"], &records) != nil || len(records) == 0 || len(records) > 8 {
		return nil, ErrDenied
	}
	keys := map[string]*rsa.PublicKey{}
	for _, raw := range records {
		fields, e := exactJSON(raw)
		if e != nil {
			return nil, ErrDenied
		}
		id := stringMember(fields, "kid")
		if !ownerRE.MatchString(id) || keys[id] != nil || stringMember(fields, "kty") != "RSA" ||
			stringMember(fields, "alg") != "RS256" || (fields["use"] != nil && stringMember(fields, "use") != "sig") {
			return nil, ErrDenied
		}
		nb, e := decodeSegment(stringMember(fields, "n"), 512)
		if e != nil || len(nb) < 256 || nb[0] == 0 {
			return nil, ErrDenied
		}
		eb, e := decodeSegment(stringMember(fields, "e"), 4)
		if e != nil || len(eb) == 0 || eb[0] == 0 {
			return nil, ErrDenied
		}
		n := new(big.Int).SetBytes(nb)
		ex := new(big.Int).SetBytes(eb)
		if n.BitLen() < 2048 || n.BitLen() > 4096 || n.Bit(0) != 1 || !ex.IsInt64() || ex.Int64() < 3 || ex.Int64() > 1<<31-1 || ex.Bit(0) != 1 {
			return nil, ErrDenied
		}
		keys[id] = &rsa.PublicKey{N: n, E: int(ex.Int64())}
	}
	return keys, nil
}
