package nodeclient

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strconv"
)

const deviceProofDomain = "wick-control-plane:node-request:v1"

var errDeviceProof = errors.New("management request device proof unavailable")

type deviceSigner struct {
	key         crypto.Signer
	fingerprint string
}

// New builds a proof-required client for the pinned HTTPS management origin.
// A hardware or OS keystore may implement the ECDSA crypto.Signer without
// exporting its private key; this client does not provision one.
func New(origin, workspace string, roots *x509.CertPool, key crypto.Signer) (*Client, error) {
	config, err := newDeviceSigner(key)
	if err != nil {
		return nil, err
	}
	c, err := newClientTransport(origin, workspace, roots)
	if err != nil {
		return nil, err
	}
	c.device = config
	if t, ok := c.http.Transport.(*http.Transport); ok {
		c.http.Transport = &backoffGateTransport{base: t, backoff: sharedGateBackoff(c.origin, c.workspace, config.fingerprint)}
	}
	return c, nil
}

// NewWithDeviceProof is the explicit name for the same secure constructor.
func NewWithDeviceProof(origin, workspace string, roots *x509.CertPool, key crypto.Signer) (*Client, error) {
	return New(origin, workspace, roots, key)
}

func newDeviceSigner(key crypto.Signer) (*deviceSigner, error) {
	if key == nil {
		return nil, errDeviceProof
	}
	if k, ok := key.(*ecdsa.PrivateKey); ok && k == nil {
		return nil, errDeviceProof
	}
	pub, ok := key.Public().(*ecdsa.PublicKey)
	if !ok {
		return nil, errDeviceProof
	}
	fp, err := Fingerprint(pub)
	if err != nil {
		return nil, errDeviceProof
	}
	return &deviceSigner{key: key, fingerprint: fp}, nil
}

// signDeviceInput converts the ECDSA crypto.Signer's ASN.1 result into
// the fixed P1363 wire format expected by Web Crypto.
func (d *deviceSigner) signDeviceInput(input []byte) (string, error) {
	public, ok := d.key.Public().(*ecdsa.PublicKey)
	if !ok {
		return "", errDeviceProof
	}
	fp, err := Fingerprint(public)
	if err != nil || fp != d.fingerprint {
		return "", errDeviceProof
	}
	sum := sha256.Sum256(input)
	der, err := d.key.Sign(rand.Reader, sum[:], crypto.SHA256)
	if err != nil || len(der) > 80 {
		return "", errDeviceProof
	}
	var rs struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(der, &rs)
	if err != nil || len(rest) != 0 || rs.R == nil || rs.S == nil ||
		!ecdsa.Verify(public, sum[:], rs.R, rs.S) {
		return "", errDeviceProof
	}
	var raw [64]byte
	rs.R.FillBytes(raw[:32])
	rs.S.FillBytes(raw[32:])
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func deviceProofInput(workspace, nodeID, path, token string, seq uint64, body []byte) []byte {
	tokenHash, bodyHash := sha256.Sum256([]byte(token)), sha256.Sum256(body)
	text, _ := json.Marshal([]string{
		deviceProofDomain, workspace, nodeID, http.MethodPost, path, strconv.FormatUint(seq, 10),
		base64.RawURLEncoding.EncodeToString(tokenHash[:]), base64.RawURLEncoding.EncodeToString(bodyHash[:]),
	})
	return text
}
