package nodeclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

const privateChunkPath = "/v1/chunks"
const compactChunkRequestLimit = 45 * time.Second

// chunkControlRequestLimit bounds one receipt/begin/commit/renew request. A
// staged rebaseline control call re-verifies the approval and the staged
// envelopes server-side (a full proof pass, 10-40 s live), so the 10 s
// device limit cancelled every staged receipt lookup before the authority
// answered. Per-chunk transfers keep their own limits.
var chunkControlRequestLimit = 2 * time.Minute

// VerifyBaselinePolicy obtains one current exact remote metadata check with
// the enrolled proof and sequence. No key material, local path, policy
// revision or source content is submitted. It never caches authorization.
func (s *Session) VerifyBaselinePolicy(ctx context.Context, i chunkwire.BaselinePolicyIntent) error {
	bad := errors.New("independent baseline authority policy unavailable")
	// Only fixed stage labels and an HTTP status are exposed. Never return
	// a server body, proof header, URL, token, or transport error string.
	stage := "invalid session or intent"
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || !i.Valid() || i.Workspace != s.client.workspace || i.ActorNode != s.nodeID {
		return fmt.Errorf("%w: %s", bad, stage)
	}
	stage = "durable sequence"
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	err := s.withNodeSequence(ctx, func(sequence uint64) error {
		stage = "encode intent"
		body, err := json.Marshal(i)
		if err != nil || len(body) > 1536 {
			return bad
		}
		stage = "sign device proof"
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, s.token, sequence, body)
		proof, err := s.client.device.signDeviceInput(input)
		clear(input)
		if err != nil {
			return bad
		}
		raw, err := json.Marshal(SyncAuthorization{s.nodeID, s.token, sequence, proof})
		if err != nil {
			return bad
		}
		defer clear(raw)
		stage = "create authenticated request"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+privateChunkPath+"/verify_policy", nil)
		if err != nil {
			return bad
		}
		req.Header.Set("Wick-Chunk-Intent", base64.RawURLEncoding.EncodeToString(body))
		req.Header.Set("Wick-Chunk-Credential", base64.RawURLEncoding.EncodeToString(raw))
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Accept", "application/json")
		stage = "transport"
		resp, err := s.client.http.Do(req)
		if err != nil {
			return bad
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			stage = fmt.Sprintf("HTTP %d", resp.StatusCode)
			return bad
		}
		stage = "unexpected response encoding"
		if resp.Uncompressed || resp.Header.Get("Content-Encoding") != "" {
			return bad
		}
		stage = "unexpected response media type"
		typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if err != nil || typ != "application/json" {
			return bad
		}
		stage = "bounded response read"
		data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
		if err != nil || len(data) > 4096 {
			return bad
		}
		stage = "response scope or policy epoch mismatch"
		var response chunkwire.BaselinePolicyResponse
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&response) != nil || decoder.Decode(new(any)) != io.EOF || !response.Matches(i) {
			return bad
		}
		stage = "noncanonical response"
		canonical, err := json.Marshal(response)
		if err != nil || !bytes.Equal(canonical, data) {
			return bad
		}
		// Head zero is legitimate only for initial backup; require it to be
		// present explicitly rather than accepting a missing numeric field.
		stage = "missing response fields"
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil || len(fields) != 14 || fields["headGeneration"] == nil || fields["policyEpoch"] == nil {
			return bad
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %s", bad, stage)
	}
	return nil
}

// SessionBaselineHTTPClient pins exact enrolled machine origin and allowed
// private chunk operations for the native full-baseline runner. It reuses
// enrolled TLS configuration and never follows redirects. This does not
// attach any proof or credential by itself.
func (s *Session) SessionBaselineHTTPClient(endpoint string) (*http.Client, error) {
	bad := errors.New("private baseline endpoint not bound to enrolled origin")
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || s.client.http == nil || s.client.http.Transport == nil || endpoint != s.client.origin+privateChunkPath {
		return nil, bad
	}
	base := s.client.http.Transport
	compact, control := base, base
	if clone, _, ok := cloneGateTransport(base, compactChunkRequestLimit); ok {
		compact = clone
	}
	// Receipt/begin/commit/renew answer only after a server-side proof pass
	// (10-40 s for a staged rebaseline); the enrolled transport's 10 s
	// response-header timeout hung up on every staged receipt lookup.
	if clone, _, ok := cloneGateTransport(base, chunkControlRequestLimit); ok {
		control = clone
	}
	// Ordinary per-chunk operations remain constrained by their existing 10s
	// proof context. The compact operation spans multiple independently
	// checked provider leases, so bind its own finite, longer deadline.
	return &http.Client{Transport: &baselineOriginTransport{origin: s.client.origin, base: base, compact: compact, control: control},
		Timeout: max(compactChunkRequestLimit, chunkControlRequestLimit), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

type baselineOriginTransport struct {
	origin  string
	base    http.RoundTripper
	compact http.RoundTripper
	control http.RoundTripper
}

func (t *baselineOriginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	bad := errors.New("unapproved private baseline request")
	if req == nil || req.URL == nil {
		return nil, bad
	}
	u := *req.URL
	if u.User != nil || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return nil, bad
	}
	action := strings.TrimPrefix(u.Path, privateChunkPath+"/")
	if u.Path != privateChunkPath+"/"+action {
		return nil, bad
	}
	u.Path = ""
	if u.String() != t.origin {
		return nil, bad
	}
	switch action {
	case "stage", "ensure", "ensure_range":
		if req.Method != http.MethodPut {
			return nil, bad
		}
	case "receipt", "begin", "status", "promote", "verify", "commit", "renew_receipt", "read_chunk":
		if req.Method != http.MethodPost {
			return nil, bad
		}
	default:
		return nil, bad
	}
	if (action == "ensure" || action == "ensure_range") && t.compact != nil {
		return t.compact.RoundTrip(req)
	}
	if chunkRequestLimit(action) == chunkControlRequestLimit && t.control != nil {
		return t.control.RoundTrip(req)
	}
	return t.base.RoundTrip(req)
}
