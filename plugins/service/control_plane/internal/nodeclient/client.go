// Package nodeclient implements the Wick management Worker v1 node protocol.
package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	maxReply     = 16 << 10
	maxSequence  = 1<<53 - 1
	requestLimit = 10 * time.Second
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var dnsPattern = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)

type Client struct {
	origin    string
	workspace string
	http      *http.Client
	device    *deviceSigner
}

// NewLegacyStaging is only for explicitly configured legacy staging servers.
// It cannot resume a proof-bound session or sign sync requests. Prefer New.
func NewLegacyStaging(origin, workspace string, roots *x509.CertPool) (*Client, error) {
	return newClientTransport(origin, workspace, roots)
}

// Require a pinned HTTPS origin. With nil roots the system PKI is used;
// additional roots are trusted only as an explicit provisioning step.
func newClientTransport(origin, workspace string, roots *x509.CertPool) (*Client, error) {
	if !idPattern.MatchString(workspace) {
		return nil, errors.New("invalid management workspace")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return nil, errors.New("management endpoint must be an HTTPS origin")
	}
	hostname := u.Hostname()
	if hostname == "" || (net.ParseIP(hostname) == nil && !dnsPattern.MatchString(hostname)) ||
		strings.Contains(u.Host, "%") {
		return nil, errors.New("invalid management host")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("invalid management port")
		}
	}
	if roots != nil {
		roots = roots.Clone()
	}
	t := &http.Transport{
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		TLSHandshakeTimeout:    requestLimit,
		ResponseHeaderTimeout:  requestLimit,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 16 << 10,
		DisableCompression:     true,
	}
	return &Client{
		origin: "https://" + u.Host, workspace: workspace,
		http: &http.Client{
			Timeout: requestLimit, Transport: t,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

type Node struct {
	ID                   string                          `json:"id"`
	Label                string                          `json:"label"`
	Platform             string                          `json:"platform"`
	Fingerprint          string                          `json:"fingerprint"`
	CreatedAt            int64                           `json:"createdAt"`
	LastSeen             *int64                          `json:"lastSeen"`
	RevokedAt            *int64                          `json:"revokedAt"`
	Version              *string                         `json:"version"`
	RebaselineValidation *RebaselineValidationAssignment `json:"-"`
	SyncWake             *SyncRequest                    `json:"-"`
	Targets              *DeviceTargets                  `json:"-"`
}

// SequenceAllocator must atomically commit the next sequence for a node to
// durable storage before returning it. An error or retry must never reuse a
// committed value. Use one active node process per enrollment.
type SequenceAllocator interface {
	Next(ctx context.Context, workspace, nodeID string) (uint64, error)
}

// Session keeps the one-time-issued bearer in memory. There is no plaintext
// credential accessor; persistence requires the explicit encrypted envelope.
type Session struct {
	client      *Client
	nodeID      string
	fingerprint string
	platform    string
	token       string
	seq         SequenceAllocator
	gate        chan struct{}
}

func (*Session) String() string     { return "nodeclient.Session(redacted)" }
func (s *Session) GoString() string { return s.String() }

type publicKey struct {
	Crv string `json:"crv"`
	Kty string `json:"kty"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func publicJWK(key *ecdsa.PublicKey) (publicKey, error) {
	if key == nil || key.Curve != elliptic.P256() || key.X == nil || key.Y == nil ||
		!elliptic.P256().IsOnCurve(key.X, key.Y) {
		return publicKey{}, errors.New("invalid P-256 device public key")
	}
	return publicKey{
		Crv: "P-256", Kty: "EC",
		X: base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, 32))),
		Y: base64.RawURLEncoding.EncodeToString(key.Y.FillBytes(make([]byte, 32))),
	}, nil
}

func thumbprint(jwk publicKey) string {
	// RFC 7638 requires these four members in lexical order, with no spacing.
	body, _ := json.Marshal(jwk)
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Fingerprint returns the RFC 7638 thumbprint to verify out of band before
// the owner issues a one-time pairing ticket.
func Fingerprint(key *ecdsa.PublicKey) (string, error) {
	jwk, err := publicJWK(key)
	if err != nil {
		return "", err
	}
	return thumbprint(jwk), nil
}

func validToken(s string) bool {
	if len(s) != 43 {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	defer clear(raw)
	return err == nil && len(raw) == 32
}

func validPlatform(platform string) bool {
	switch platform {
	case "linux", "android", "darwin", "windows":
		return true
	default:
		return false
	}
}

type enrollmentRequest struct {
	Ticket      string    `json:"ticket"`
	Platform    string    `json:"platform"`
	Fingerprint string    `json:"fingerprint"`
	PublicKey   publicKey `json:"publicKey"`
	Proof       string    `json:"proof"`
}

type enrollmentResponse struct {
	Node      Node   `json:"node"`
	Token     string `json:"token"`
	Workspace string `json:"workspace"`
}

// Enroll proves possession of the paired device key. Do not automatically
// retry: loss of a successful response can leave the one-time ticket consumed.
func (c *Client) Enroll(ctx context.Context, ticket, platform string, key *ecdsa.PrivateKey, seq SequenceAllocator) (*Session, Node, error) {
	device, err := newDeviceSigner(key)
	if err != nil {
		return nil, Node{}, err
	}
	return c.enroll(ctx, ticket, platform, device, seq)
}

// EnrollWithDeviceProof uses the signer already supplied to NewWithDeviceProof.
func (c *Client) EnrollWithDeviceProof(ctx context.Context, ticket, platform string, seq SequenceAllocator) (*Session, Node, error) {
	if c == nil || c.device == nil {
		return nil, Node{}, errDeviceProof
	}
	return c.enroll(ctx, ticket, platform, c.device, seq)
}

func (c *Client) enroll(ctx context.Context, ticket, platform string, device *deviceSigner, seq SequenceAllocator) (*Session, Node, error) {
	if c == nil || c.http == nil || !validToken(ticket) || !validPlatform(platform) || seq == nil {
		return nil, Node{}, errors.New("invalid management enrollment")
	}
	if c.device != nil && c.device.fingerprint != device.fingerprint {
		return nil, Node{}, errDeviceProof
	}
	key, ok := device.key.Public().(*ecdsa.PublicKey)
	if !ok {
		return nil, Node{}, errDeviceProof
	}
	jwk, err := publicJWK(key)
	if err != nil || thumbprint(jwk) != device.fingerprint {
		return nil, Node{}, errDeviceProof
	}
	fingerprint := device.fingerprint
	input, _ := json.Marshal([]string{"wick-control-plane:enroll:v1", c.workspace, ticket, fingerprint, platform})
	defer clear(input)
	proof, err := device.signDeviceInput(input)
	if err != nil {
		return nil, Node{}, err
	}
	var reply enrollmentResponse
	request := enrollmentRequest{
		Ticket: ticket, Platform: platform, Fingerprint: fingerprint,
		PublicKey: jwk, Proof: proof,
	}
	if err := c.post(ctx, "/v1/enroll", "", "", 0, http.StatusCreated, request, &reply); err != nil {
		return nil, Node{}, err
	}
	if reply.Workspace != c.workspace || !idPattern.MatchString(reply.Node.ID) ||
		reply.Node.Fingerprint != fingerprint || reply.Node.Platform != platform ||
		reply.Node.RevokedAt != nil || !validToken(reply.Token) {
		return nil, Node{}, errors.New("management enrollment response did not match the device")
	}
	session := &Session{
		client: c, nodeID: reply.Node.ID, fingerprint: fingerprint, platform: platform,
		token: reply.Token, seq: seq, gate: make(chan struct{}, 1),
	}
	return session, reply.Node, nil
}

func displayVersion(version string) bool {
	if strings.TrimSpace(version) == "" || len(version) > 80*4 {
		return false
	}
	for _, r := range version {
		if r < 32 || r == 127 {
			return false
		}
	}
	return len(utf16.Encode([]rune(version))) <= 80
}

// Heartbeat reserves a new sequence before each attempt. Use an explicit retry
// with a new sequence after a retryable transport error.
func (s *Session) Heartbeat(ctx context.Context, version string) (Node, error) {
	return s.heartbeat(ctx, version, nil, nil)
}

// DeviceBuild is the advisory build report of the device: core version and
// commit, plugin commit and the optional features this plugin build
// supports. It is display data only, never authorization.
type DeviceBuild struct {
	CoreVersion  string   `json:"coreVersion,omitempty"`
	CoreCommit   string   `json:"coreCommit,omitempty"`
	PluginCommit string   `json:"pluginCommit,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// DeviceTargets are the core/plugin refs the owner set in Gate settings
// (TARGET_CORE_REF, TARGET_PLUGIN_REF, TARGET_REPO). Empty when unset.
type DeviceTargets struct {
	CoreRef   string `json:"coreRef,omitempty"`
	PluginRef string `json:"pluginRef,omitempty"`
	Repo      string `json:"repo,omitempty"`
}

// HeartbeatWithBuild adds the build report. A Gate without build support
// rejects the unknown field with 400: retry without it (fresh sequence),
// which itself falls back to a plain heartbeat on an even older Gate.
func (s *Session) HeartbeatWithBuild(ctx context.Context, version string, runtime NativeRuntimeObservation, build DeviceBuild) (Node, error) {
	node, err := s.heartbeat(ctx, version, &runtime, &build)
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusBadRequest && ctx.Err() == nil {
		return s.HeartbeatWithRuntime(ctx, version, runtime)
	}
	return node, err
}

// NativeRuntimeObservation contains bounded advisory states, never credentials,
// paths, payloads, or authority evidence.
type RebaselineValidationAssignment struct {
	OperationID    string `json:"operationId"`
	ProposalSHA256 string `json:"proposalSHA256"`
}

func (a RebaselineValidationAssignment) Valid() bool {
	return joinHash.MatchString(a.OperationID) && joinHash.MatchString(a.ProposalSHA256)
}

type NativeRuntimeObservation struct {
	PhysicalDelta        string                          `json:"physicalDelta"`
	R2Restore            string                          `json:"r2Restore"`
	LogicalSync          string                          `json:"logicalSync"`
	RebaselineValidation *RebaselineValidationAssignment `json:"-"`
	SyncWake             *SyncRequest                    `json:"-"`
}

// HeartbeatWithRuntime uses the existing device-proof and durable sequence.
// Older Gates reject the added field with 400; retry a plain heartbeat using
// a fresh sequence, so a staged rollout does not disconnect an enrolled node.
func (s *Session) HeartbeatWithRuntime(ctx context.Context, version string, runtime NativeRuntimeObservation) (Node, error) {
	node, err := s.heartbeat(ctx, version, &runtime, nil)
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusBadRequest && ctx.Err() == nil {
		return s.Heartbeat(ctx, version)
	}
	return node, err
}

func (s *Session) heartbeat(ctx context.Context, version string, runtime *NativeRuntimeObservation, build *DeviceBuild) (Node, error) {
	if s == nil || s.client == nil || !displayVersion(version) {
		return Node{}, errors.New("invalid management heartbeat")
	}
	var reply struct {
		Node                 Node                            `json:"node"`
		RebaselineValidation *RebaselineValidationAssignment `json:"rebaselineValidation,omitempty"`
		SyncWake             *SyncRequest                    `json:"syncWake,omitempty"`
		Targets              *DeviceTargets                  `json:"targets,omitempty"`
	}
	request := struct {
		Version string                    `json:"version"`
		Runtime *NativeRuntimeObservation `json:"nativeRuntime,omitempty"`
		Build   *DeviceBuild              `json:"build,omitempty"`
	}{Version: version, Runtime: runtime, Build: build}
	if err := s.nodePost(ctx, "heartbeat", request, &reply); err != nil {
		return Node{}, err
	}
	node := reply.Node
	if node.ID != s.nodeID || node.Fingerprint != s.fingerprint || node.Platform != s.platform ||
		node.RevokedAt != nil || node.LastSeen == nil || node.Version == nil || *node.Version != version {
		return Node{}, errors.New("management heartbeat response did not match the device")
	}
	if reply.RebaselineValidation != nil && reply.RebaselineValidation.Valid() {
		node.RebaselineValidation = reply.RebaselineValidation
	}
	if runtime != nil && validSyncWake(reply.SyncWake, time.Now(), *node.LastSeen) {
		node.SyncWake = reply.SyncWake
	}
	if build != nil && reply.Targets != nil {
		node.Targets = reply.Targets
	}
	return node, nil
}

// nodePost serializes network attempts so an older sequence cannot
// overtake a newer one when multiple session operations are in flight.
func (s *Session) nodePost(ctx context.Context, op string, in, out any) error {
	return s.withNodeSequence(ctx, func(number uint64) error {
		return s.client.post(ctx, "/v1/nodes/"+s.nodeID+"/"+op, s.nodeID, s.token, number, http.StatusOK, in, out)
	})
}

// withNodeSequence serializes authenticated management and sync transports.
func (s *Session) withNodeSequence(ctx context.Context, submit func(uint64) error) error {
	if s == nil || s.client == nil || s.seq == nil || s.gate == nil {
		return errors.New("invalid management session")
	}
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := s.client.gatePending(ctx); err != nil {
		return err
	}
	number, err := s.seq.Next(ctx, s.client.workspace, s.nodeID)
	if err != nil || number == 0 || number > maxSequence {
		return errors.New("could not allocate a valid durable node sequence")
	}
	return submit(number)
}

// HTTPError intentionally exposes only the status, never the response body,
// redirect target, credential, request input or server-supplied error text.
type HTTPError struct{ Status int }

func (e *HTTPError) Error() string {
	return fmt.Sprintf("management server returned HTTP %d", e.Status)
}

func (c *Client) post(ctx context.Context, path, nodeID, token string, sequence uint64, status int, in any, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return errors.New("cannot encode management request")
	}
	defer clear(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot create management request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Wick-Sequence", strconv.FormatUint(sequence, 10))
		if c.device != nil {
			input := deviceProofInput(c.workspace, nodeID, path, token, sequence, body)
			proof, err := c.device.signDeviceInput(input)
			clear(input)
			if err != nil {
				return err
			}
			req.Header.Set("X-Wick-Device-Proof", proof)
		}
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("management HTTPS request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != status {
		return &HTTPError{Status: res.StatusCode}
	}
	mimeType, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || mimeType != "application/json" || res.ContentLength > maxReply {
		return errors.New("invalid management response")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	defer clear(raw)
	if err != nil || len(raw) > maxReply || json.Unmarshal(raw, out) != nil {
		return errors.New("invalid management response")
	}
	return nil
}
