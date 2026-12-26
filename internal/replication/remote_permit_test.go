package replication

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/connectors"
)

// Optional cross-runtime fixture produced by the actual Workerd named RPC
// smoke, with a generated synthetic public key (no private key in fixture).
func TestWorkerdRemotePermitInterop(t *testing.T) {
	path := os.Getenv("WICK_REMOTE_PERMIT_VECTOR")
	if path == "" {
		t.Skip("run logical-runtime-smoke.ts with WICK_REMOTE_PERMIT_VECTOR")
	}
	raw, e := os.ReadFile(path)
	require.NoError(t, e)
	var v struct {
		PublicDER []byte          `json:"publicDER"`
		Signed    json.RawMessage `json:"signed"`
	}
	require.NoError(t, json.Unmarshal(raw, &v))
	pin, e := x509.ParsePKIXPublicKey(v.PublicDER)
	require.NoError(t, e)
	var signed SignedRemoteApplyPermit
	require.NoError(t, json.Unmarshal(v.Signed, &signed))
	q := signed.Permit
	grant, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, e)
	receipt, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, e)
	r := ProvisionedResolver{Trust: Trust{RemotePin: pin.(*ecdsa.PublicKey), GrantPin: &grant.PublicKey, ReceiptPin: &receipt.PublicKey}, Now: func() time.Time { return time.UnixMilli(q.IssuedAt + 1) }}
	label := "Local label"
	local := LocalPermit{Action: "apply", Workspace: q.Workspace, Graph: q.Graph, Node: q.Node, RecipientFingerprint: q.RecipientFingerprint, Epoch: q.Epoch, Key: q.Key, SourceNode: q.SourceNode, RevisionID: q.RevisionID, ReceiptSHA256: q.ReceiptSHA256, Local: connectors.JoinConnectorIdentity{Workspace: "lab", StableID: "stable", LocalID: "11111111-1111-4111-8111-111111111111", Kind: "fixture", Owner: "22222222-2222-4222-8222-222222222222"}, ExpectedLabel: &label}
	require.Equal(t, q.MappingDigest, MappingCommitment(local))
	require.NoError(t, r.verifyRemoteApply(v.Signed, local))
	label = "Changed label"
	require.Error(t, r.verifyRemoteApply(v.Signed, local))
}
