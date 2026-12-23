package replication

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/postgres"
	"github.com/yogasw/wick/internal/services/plugin/hostapi"
	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/plugin/proto/hostpb"
	"github.com/yogasw/wick/pkg/replica"
	"gorm.io/gorm"
)

func coreFixture(t *testing.T) (*connectors.Service, *configs.Service, *gorm.DB, string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: postgres.NewLogLevel("silent")})
	require.NoError(t, err)
	raw, _ := db.DB()
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { raw.Close() })
	postgres.Migrate(db)
	c := configs.NewService(db)
	require.NoError(t, c.Bootstrap(t.Context()))
	s := connectors.NewServiceFromDB(db)
	s.SetConfigs(c)
	mod := connector.Module{Meta: connector.Meta{Key: "fixture", Name: "Fixture"}, Configs: []entity.Config{{Key: "token", Type: "text", IsSecret: true}}}
	require.NoError(t, s.Bootstrap(t.Context(), []connector.Module{mod, {Meta: connector.Meta{Key: "notion", Name: "Notion fixture"}, Configs: []entity.Config{{Key: "token", Type: "text", IsSecret: true}}}}))
	u := entity.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.invalid", Name: "Fixture admin", Role: entity.RoleAdmin, Approved: true}
	require.NoError(t, db.Create(&u).Error)
	return s, c, db, u.ID
}
func signBytes(t *testing.T, key *ecdsa.PrivateKey, b []byte) string {
	t.Helper()
	h := sha256.Sum256(b)
	r, s, e := ecdsa.Sign(rand.Reader, key, h[:])
	require.NoError(t, e)
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	s.FillBytes(raw[32:])
	return base64.RawURLEncoding.EncodeToString(raw)
}
func signPermit(t *testing.T, key *ecdsa.PrivateKey, p LocalPermit) SignedLocalPermit {
	t.Helper()
	raw, e := permitInput(p)
	require.NoError(t, e)
	return SignedLocalPermit{p, signBytes(t, key, raw)}
}
func writePrivate(t *testing.T, path string, value []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, value, 0600))
}
func writePermit(t *testing.T, dir string, p SignedLocalPermit) {
	t.Helper()
	raw, e := json.Marshal(p)
	require.NoError(t, e)
	name := "apply-" + p.Permit.RevisionID + ".json"
	if p.Permit.Action == "capture" {
		k, _ := json.Marshal(p.Permit.Key)
		h := sha256.Sum256(k)
		name = "capture-" + hex.EncodeToString(h[:]) + ".json"
	}
	writePrivate(t, filepath.Join(dir, name), raw)
}
func trustFixture(t *testing.T, workspace, graph, node string, grant, receipt *ecdsa.PrivateKey, recovery hpke.PrivateKey) (*ProvisionedResolver, string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0700))
	g, _ := x509.MarshalPKIXPublicKey(&grant.PublicKey)
	p, _ := x509.MarshalPKIXPublicKey(&receipt.PublicKey)
	gp, rp, kp := filepath.Join(dir, "grant.der"), filepath.Join(dir, "receipt.der"), filepath.Join(dir, "recovery.bin")
	writePrivate(t, gp, g)
	writePrivate(t, rp, p)
	privateRaw, e := recovery.Bytes()
	require.NoError(t, e)
	defer clear(privateRaw)
	writePrivate(t, kp, privateRaw)
	f := TrustFile{Workspace: workspace, Graph: graph, Node: node, RecoveryFingerprint: replica.Fingerprint(recovery.PublicKey().Bytes()), Epoch: 1, GrantPublicPath: gp, ReceiptPublicPath: rp, RecoveryPrivatePath: kp, PermitDirectory: dir}
	b, _ := json.Marshal(f)
	path := filepath.Join(dir, "trust.json")
	writePrivate(t, path, b)
	resolver, e := LoadProvisionedResolver(path)
	require.NoError(t, e)
	return resolver, dir
}

type testReplicaPlugins struct{}

func (testReplicaPlugins) Plugin(k string) (hostapi.PluginInfo, bool) {
	if k != "control_plane" {
		return hostapi.PluginInfo{}, false
	}
	return hostapi.PluginInfo{Key: k, Kind: wickplugin.KindService, Scopes: []string{wickplugin.ScopeHostReplicaMetadataRead, wickplugin.ScopeHostReplicaMetadataApply}}, true
}
func scopedHost(t *testing.T, service hostapi.ReplicaMetadata) *hostapi.Server {
	p := hostapi.NewPermissions(hostapi.NewMemoryPermissionStore())
	for _, scope := range []string{wickplugin.ScopeHostReplicaMetadataRead, wickplugin.ScopeHostReplicaMetadataApply} {
		require.NoError(t, p.Set(t.Context(), "control_plane", scope, "", true, "fixture-admin"))
	}
	return hostapi.NewServer(hostapi.Deps{Plugins: testReplicaPlugins{}, Perms: p, Replica: service})
}
func hostCall(ctx context.Context, s *hostapi.Server, method string, req, out any) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	response, err := s.Invoke(hostapi.WithCaller(ctx, hostapi.Caller{PluginKey: "control_plane", Kind: wickplugin.KindService}), &hostpb.InvokeRequest{Method: method, ArgsJson: raw})
	if err != nil {
		return err
	}
	return json.Unmarshal(response.ResultJson, out)
}
func TestProvisionedCoreTwoDatabaseCaptureEncryptedApply(t *testing.T) {
	ctx := t.Context()
	source, sourceCfg, _, sourceOwner := coreFixture(t)
	target, targetCfg, targetDB, targetOwner := coreFixture(t)
	srow, err := source.Create(ctx, "fixture", "Source label", nil, sourceOwner)
	require.NoError(t, err)
	trow, err := target.Create(ctx, "fixture", "Local label", nil, targetOwner)
	require.NoError(t, err)
	require.NoError(t, targetCfg.SetOwned(ctx, "connector:"+trow.ID, "token", "synthetic-local-secret"))
	require.NoError(t, targetDB.Model(&entity.Connector{}).Where("id=?", trow.ID).Update("allow_others_configure", true).Error)
	grant, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	receipt, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	sk, _ := hpke.MLKEM768X25519().GenerateKey()
	rk, _ := hpke.MLKEM768X25519().GenerateKey()
	workspace, graph := "lab", strings.Repeat("a", 64)
	sr, sd := trustFixture(t, workspace, graph, "kilo", grant, receipt, sk)
	tr, td := trustFixture(t, workspace, graph, "termux", grant, receipt, rk)
	remoteKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	trustPath := filepath.Join(td, "trust.json")
	rawTrust, err := os.ReadFile(trustPath)
	require.NoError(t, err)
	var remoteTrust TrustFile
	require.NoError(t, json.Unmarshal(rawTrust, &remoteTrust))
	remoteTrust.RemoteApplyPublicPath = filepath.Join(td, "remote.der")
	remoteDER, err := x509.MarshalPKIXPublicKey(&remoteKey.PublicKey)
	require.NoError(t, err)
	writePrivate(t, remoteTrust.RemoteApplyPublicPath, remoteDER)
	rawTrust, err = json.Marshal(remoteTrust)
	require.NoError(t, err)
	writePrivate(t, trustPath, rawTrust)
	tr, err = LoadProvisionedResolver(trustPath)
	require.NoError(t, err)
	ss := &MetadataService{Connectors: source, Configs: sourceCfg, Resolve: sr}
	ts := &MetadataService{Connectors: target, Configs: targetCfg, Resolve: tr}
	require.NoError(t, targetCfg.PrepareReplicaUI(ctx, func(context.Context) error { return nil }))
	now := time.Now()
	stable := replica.Key{Dataset: "connector", ID: "stable-fixture"}
	srcID := connectors.JoinConnectorIdentity{Workspace: workspace, StableID: stable.ID, LocalID: srow.ID, Kind: "fixture", Owner: sourceOwner}
	dstID := connectors.JoinConnectorIdentity{Workspace: workspace, StableID: stable.ID, LocalID: trow.ID, Kind: "fixture", Owner: targetOwner}
	capture := LocalPermit{Action: "capture", Workspace: workspace, Graph: graph, Node: "kilo", RecipientFingerprint: sr.Trust.RecoveryFingerprint, Epoch: 1, Key: stable, SourceNode: "kilo", Local: srcID, IssuedAt: now.Add(-time.Second).UnixMilli(), ExpiresAt: now.Add(time.Minute).UnixMilli()}
	writePermit(t, sd, signPermit(t, grant, capture))
	sourceHost, targetHost := scopedHost(t, ss), scopedHost(t, ts)
	var m replica.CaptureResult
	err = hostCall(ctx, sourceHost, "replica.metadata.capture", replica.CaptureRequest{Key: stable}, &m)
	require.NoError(t, err)
	require.Equal(t, "Source label", m.Metadata.Label)
	// Actual shared plugin/core wire contract, recipient-bound hybrid encryption
	// and P-256 authority receipt. The grant authority is independently pinned.
	rec := replica.Recipient{Node: "termux", RecoveryFingerprint: tr.Trust.RecoveryFingerprint, GrantEpoch: 1}
	approve := func(context.Context, replica.Event, replica.Recipient) error { return nil }
	sealed, err := replica.SealMetadataRevision(ctx, replica.Revision{Workspace: workspace, Key: stable, Actor: "kilo", Seq: 1, Epoch: 1}, m.Metadata, []replica.RecipientPublic{{Grant: rec, Public: rk.PublicKey().Bytes()}}, approve)
	require.NoError(t, err)
	out, err := replica.PrepareLogicalPublication(graph, sealed)
	require.NoError(t, err)
	p, err := replica.ValidateOutgoingLogical(out, graph, workspace, "kilo")
	require.NoError(t, err)
	wireRecipient := p.Recipients[0]
	d := replica.LogicalDelivery{Cursor: 1, GraphID: graph, Revision: p.Revision, RevisionID: p.RevisionID, ManifestSHA256: replica.Fingerprint([]byte(out.Manifest)), CipherBytes: p.CipherBytes, Recipient: wireRecipient}
	body, _ := json.Marshal([]any{"wick-logical-delivery-v1", d.ManifestSHA256, d.RevisionID, graph, workspace, "kilo", wireRecipient.Node, wireRecipient.RecoveryFingerprint, wireRecipient.GrantEpoch, wireRecipient.EnvelopeSHA256, d.Revision.BlobSHA, d.CipherBytes, wireRecipient.EnvelopeBytes, d.Cursor})
	d.Receipt = replica.LogicalReceipt{Body: string(body), Signature: signBytes(t, receipt, append([]byte("wick/logical-delivery-receipt/v1\x00"), body...))}
	req := replica.ApplyRequest{Delivery: d, Content: out.Content, Envelope: out.Envelopes[0]}
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("no local permit accepted")
	}
	expected := "Local label"
	permit := LocalPermit{Action: "apply", Workspace: workspace, Graph: graph, Node: "termux", RecipientFingerprint: tr.Trust.RecoveryFingerprint, Epoch: 1, Key: stable, SourceNode: "kilo", RevisionID: d.RevisionID, ReceiptSHA256: receiptFingerprint(d), Local: dstID, ExpectedLabel: &expected, IssuedAt: now.Add(-time.Second).UnixMilli(), ExpiresAt: now.Add(25 * time.Second).UnixMilli()}
	writePermit(t, td, signPermit(t, receipt, permit))
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("receipt key used as grant signer accepted")
	}
	writePermit(t, td, signPermit(t, grant, permit))
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("missing remote current-head authorization accepted")
	}
	remote := RemoteApplyPermit{Action: "apply", Workspace: workspace, Graph: graph, Node: "termux", RecipientFingerprint: permit.RecipientFingerprint, Epoch: permit.Epoch, Key: stable, SourceNode: "kilo", RevisionID: d.RevisionID, ReceiptSHA256: permit.ReceiptSHA256, MappingDigest: MappingCommitment(permit), IssuedAt: now.Add(-time.Second).UnixMilli(), ExpiresAt: now.Add(25 * time.Second).UnixMilli()}
	signRemote := func(p RemoteApplyPermit, key *ecdsa.PrivateKey) []byte {
		body, e := json.Marshal(p)
		require.NoError(t, e)
		raw, e := json.Marshal(SignedRemoteApplyPermit{Permit: p, Signature: signBytes(t, key, append([]byte(remoteApplyDomain), body...))})
		require.NoError(t, e)
		return raw
	}
	req.RemotePermit = signRemote(remote, grant)
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("local grant signer used as remote head authority")
	}
	wrongMapping := remote
	wrongMapping.MappingDigest = strings.Repeat("f", 64)
	req.RemotePermit = signRemote(wrongMapping, remoteKey)
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("mismatched private CAS commitment accepted")
	}
	expiredRemote := remote
	expiredRemote.ExpiresAt = now.Add(-time.Millisecond).UnixMilli()
	req.RemotePermit = signRemote(expiredRemote, remoteKey)
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("expired remote head permit accepted")
	}
	req.RemotePermit = signRemote(remote, remoteKey)
	tampered := req
	tampered.Content = append([]byte(nil), req.Content...)
	tampered.Content[0] ^= 1
	if _, err = ts.Apply(ctx, tampered); err == nil {
		t.Fatal("altered ciphertext accepted")
	}
	var result replica.ApplyResult
	err = hostCall(ctx, targetHost, "replica.metadata.apply", req, &result)
	require.NoError(t, err)
	require.Equal(t, "applied", result.Status)
	row, err := target.Get(ctx, trow.ID)
	require.NoError(t, err)
	require.Equal(t, "Source label", row.Label)
	require.True(t, row.AllowOthersConfigure)
	require.Equal(t, "synthetic-local-secret", targetCfg.GetOwned("connector:"+trow.ID, "token"))
	result, err = ts.Apply(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "duplicate", result.Status)
	require.NoError(t, target.Update(ctx, trow.ID, "Subsequent local label", nil, false))
	result, err = ts.Apply(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "duplicate", result.Status)
	row, _ = target.Get(ctx, trow.ID)
	require.Equal(t, "Subsequent local label", row.Label)
	// Removing or rotating local trust must invalidate cached credentials
	// even if the signed permit is still within its time window.
	originalTrust, err := os.ReadFile(trustPath)
	require.NoError(t, err)
	require.NoError(t, os.Remove(trustPath))
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("cached trust accepted after removal")
	}
	var rotated TrustFile
	require.NoError(t, json.Unmarshal(originalTrust, &rotated))
	rotated.Epoch++
	rotatedBytes, err := json.Marshal(rotated)
	require.NoError(t, err)
	writePrivate(t, trustPath, rotatedBytes)
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("cached trust accepted after epoch rotation")
	}
	writePrivate(t, trustPath, originalTrust)
	permit.ExpiresAt = now.Add(-time.Millisecond).UnixMilli()
	writePermit(t, td, signPermit(t, grant, permit))
	if _, err = ts.Apply(ctx, req); err == nil {
		t.Fatal("expired grant accepted")
	}
	// Actual connected-profile core authority: one owner-approved private
	// stable mapping, no per-delivery permit files or plugin-selected CAS.
	for _, foreign := range []bool{false, true} {
		t.Run(map[bool]string{false: "automatic local authority", true: "foreign connector first delivery"}[foreign], func(t *testing.T) {
			connected, cfg, _, ownerID := coreFixture(t)
			var localRow *entity.Connector
			var e error
			if foreign {
				localRow = &entity.Connector{ID: uuid.NewString()}
			} else {
				localRow, e = connected.Create(ctx, "fixture", "Approved label", nil, ownerID)
				require.NoError(t, e)
			}
			folder := t.TempDir()
			require.NoError(t, os.Chmod(folder, 0700))
			path := filepath.Join(folder, "trust.json")
			f := remoteTrust
			for _, pair := range []struct {
				source string
				dst    *string
			}{{f.GrantPublicPath, &f.GrantPublicPath}, {f.ReceiptPublicPath, &f.ReceiptPublicPath}, {f.RecoveryPrivatePath, &f.RecoveryPrivatePath}} {
				b, er := os.ReadFile(pair.source)
				require.NoError(t, er)
				*pair.dst = filepath.Join(folder, filepath.Base(pair.source))
				writePrivate(t, *pair.dst, b)
				clear(b)
			}
			f.PermitDirectory = folder
			var raw []byte
			ownerKey, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, e)
			f.RemoteApplyPublicPath = filepath.Join(folder, "remote.der")
			f.OwnerPolicyPublicPath = filepath.Join(folder, "owner.der")
			f.LocalGrantPrivatePath = filepath.Join(folder, "local-grant.key")
			f.LocalPolicyPath = filepath.Join(folder, "local-policy.json")
			f.AuthorityStatePath = filepath.Join(folder, "authority-state.json")
			writePrivate(t, f.RemoteApplyPublicPath, remoteDER)
			ownerDER, e := x509.MarshalPKIXPublicKey(&ownerKey.PublicKey)
			require.NoError(t, e)
			writePrivate(t, f.OwnerPolicyPublicPath, ownerDER)
			// Fresh installer generates a dedicated local grant keypair.
			require.NoError(t, os.Remove(f.GrantPublicPath))
			initial := "Approved label"
			policy := LocalPolicy{Workspace: workspace, Graph: graph, Node: "termux", RecoveryFingerprint: f.RecoveryFingerprint, Epoch: 1, Records: []LocalRecordPolicy{{Key: stable, Local: connectors.JoinConnectorIdentity{Workspace: workspace, StableID: stable.ID, LocalID: localRow.ID, Kind: "fixture", Owner: ownerID}, InitialLabel: &initial, Capture: true, Apply: true}}}

			if foreign {
				policy.Records[0].InitialLabel = nil
				policy.Records[0].Local.Kind = ""
			}
			draftPath, proposalPath, approvalPath := filepath.Join(folder, "draft.json"), filepath.Join(folder, "proposal.json"), filepath.Join(folder, "approval.json")
			writePrivate(t, draftPath, mustJSON(t, policy))
			raw, e = json.Marshal(f)
			require.NoError(t, e)
			writePrivate(t, path, raw)
			deferred := &DeferredMetadataService{TrustPath: path, Connectors: connected, Configs: cfg}
			_, e = deferred.Capture(ctx, replica.CaptureRequest{Key: stable})
			require.Error(t, e)
			require.NoError(t, PrepareCoreProposal(path, draftPath, proposalPath))
			require.NoError(t, PrepareCoreProposal(path, draftPath, proposalPath))
			proposalRaw, e := os.ReadFile(proposalPath)
			require.NoError(t, e)
			var proposal replica.MappingOwnerProposal
			require.NoError(t, json.Unmarshal(proposalRaw, &proposal))
			grantRaw, e := os.ReadFile(f.LocalGrantPrivatePath)
			require.NoError(t, e)
			parsed, e := x509.ParsePKCS8PrivateKey(grantRaw)
			clear(grantRaw)
			require.NoError(t, e)
			localGrant := parsed.(*ecdsa.PrivateKey)
			approval := LocalPolicyApproval{Workspace: workspace, Graph: graph, Node: "termux", RecoveryFingerprint: f.RecoveryFingerprint, Epoch: 1, PolicySHA256: hashJSON(policy), GrantFingerprint: pinFingerprint(&localGrant.PublicKey), ReceiptFingerprint: pinFingerprint(&receipt.PublicKey), RemoteFingerprint: pinFingerprint(&remoteKey.PublicKey), RecordKeys: []replica.Key{stable}}
			sig, e := signObject(ownerKey, localPolicyDomain, approval)
			require.NoError(t, e)
			require.Equal(t, approval, proposal.Approval)
			require.NotContains(t, string(proposalRaw), initial)
			require.NotContains(t, string(proposalRaw), localRow.ID)
			approved := replica.SignedMappingApproval{Approval: approval, Signature: sig, GrantPublicDER: proposal.GrantPublicDER, RecoveryPublic: proposal.RecoveryPublic}
			tamperedApproval := approved
			tamperedApproval.Approval.Epoch++
			writePrivate(t, approvalPath, mustJSON(t, tamperedApproval))
			require.Error(t, CompleteCoreProposal(path, draftPath, approvalPath))
			require.NoError(t, os.Remove(approvalPath))
			writePrivate(t, approvalPath, mustJSON(t, approved))
			require.NoError(t, CompleteCoreProposal(path, draftPath, approvalPath))
			require.NoError(t, CompleteCoreProposal(path, draftPath, approvalPath))
			require.Error(t, InitializeCoreAuthority(path))
			// Same service instance can access connected policy after approval,
			// no core restart and no default Host scope change.
			waiting, e := deferred.Capture(ctx, replica.CaptureRequest{Key: stable})
			if foreign {
				require.NoError(t, e)
				require.Equal(t, "awaiting-initial", waiting.Status)
			} else {
				require.NoError(t, e)
			}

			res, e := LoadCoreResolver(path)
			require.NoError(t, e)
			service := &MetadataService{Connectors: connected, Configs: cfg, Resolve: res}
			host := scopedHost(t, service)
			var att replica.MappingAttestation
			require.NoError(t, hostCall(ctx, host, "replica.metadata.prepare", d, &att))
			require.True(t, verifyObject(&localGrant.PublicKey, replica.MappingAttestationDomain, att.Claims, att.Signature))
			require.Equal(t, d.RevisionID, att.Claims.RevisionID)
			require.NotContains(t, string(mustJSON(t, att)), "Approved label")
			require.NotContains(t, string(mustJSON(t, att)), localRow.ID)
			proof := remote
			proof.MappingDigest = att.Claims.MappingDigest
			proof.IssuedAt = att.Claims.IssuedAt
			proof.ExpiresAt = att.Claims.ExpiresAt
			req.RemotePermit = signRemote(proof, remoteKey)
			// After approval, a direct local edit may not become the expected
			// value automatically: it must remain intact on a remote attempt.
			if !foreign {
				require.NoError(t, connected.Update(ctx, localRow.ID, "Local edit", nil, false))
				_, e = service.Apply(ctx, req)
				require.Error(t, e)
				actual, e := connected.Get(ctx, localRow.ID)
				require.NoError(t, e)
				require.Equal(t, "Local edit", actual.Label)
				require.NoError(t, connected.Update(ctx, localRow.ID, initial, nil, false))
			}
			result, e := service.Apply(ctx, req)
			require.NoError(t, e)
			require.Equal(t, "applied", result.Status)
			if foreign {
				created, err := connected.Get(ctx, localRow.ID)
				require.NoError(t, err)
				require.True(t, created.Disabled)
				require.Equal(t, "fixture", created.Key)
				captured, err := service.Capture(ctx, replica.CaptureRequest{Key: stable})
				require.NoError(t, err)
				require.Equal(t, "Source label", captured.Metadata.Label)
			}
			// Restart must retain approved prior state and the original receipt
			// expectation, so a duplicate cannot undo a subsequent edit.
			res, e = LoadCoreResolver(path)
			require.NoError(t, e)
			service.Resolve = res
			require.NoError(t, connected.Update(ctx, localRow.ID, "New local edit", nil, false))
			result, e = service.Apply(ctx, req)
			require.NoError(t, e)
			require.Equal(t, "duplicate", result.Status)
			actual, e := connected.Get(ctx, localRow.ID)
			require.NoError(t, e)
			require.Equal(t, "New local edit", actual.Label)
			// A second revision uses the last applied label, never that current
			// unreplicated local edit. Its signed commitment is based on history.
			nextSealed, e := replica.SealMetadataRevision(ctx, replica.Revision{Workspace: workspace, Key: stable, Actor: "kilo", Seq: 2, Epoch: 1, Parents: []string{d.RevisionID}}, replica.Metadata{Kind: "fixture", Label: "Next remote"}, []replica.RecipientPublic{{Grant: rec, Public: rk.PublicKey().Bytes()}}, approve)
			require.NoError(t, e)
			nextOut, e := replica.PrepareLogicalPublication(graph, nextSealed)
			require.NoError(t, e)
			nextPub, e := replica.ValidateOutgoingLogical(nextOut, graph, workspace, "kilo")
			require.NoError(t, e)
			nr := nextPub.Recipients[0]
			next := replica.LogicalDelivery{Cursor: 2, GraphID: graph, Revision: nextPub.Revision, RevisionID: nextPub.RevisionID, ManifestSHA256: replica.Fingerprint([]byte(nextOut.Manifest)), CipherBytes: nextPub.CipherBytes, Recipient: nr}
			nextBody, _ := json.Marshal([]any{"wick-logical-delivery-v1", next.ManifestSHA256, next.RevisionID, graph, workspace, "kilo", nr.Node, nr.RecoveryFingerprint, nr.GrantEpoch, nr.EnvelopeSHA256, next.Revision.BlobSHA, next.CipherBytes, nr.EnvelopeBytes, next.Cursor})
			next.Receipt = replica.LogicalReceipt{Body: string(nextBody), Signature: signBytes(t, receipt, append([]byte("wick/logical-delivery-receipt/v1\x00"), nextBody...))}
			authority := res.(*LocalAuthority)
			authority.mu.Lock()
			nextPermit, e := authority.prepare(ctx, next)
			authority.mu.Unlock()
			require.NoError(t, e)
			require.Equal(t, "Source label", *nextPermit.ExpectedLabel)
			require.Equal(t, d.RevisionID, nextPermit.PreviousRevision)
			// A self receipt acknowledges an already captured local edit without
			// overwriting it, advancing durable expectation for future arrivals.
			selfSealed, e := replica.SealMetadataRevision(ctx, replica.Revision{Workspace: workspace, Key: stable, Actor: "termux", Seq: 1, Epoch: 1, Parents: []string{d.RevisionID}}, replica.Metadata{Kind: "fixture", Label: "New local edit"}, []replica.RecipientPublic{{Grant: rec, Public: rk.PublicKey().Bytes()}}, approve)
			require.NoError(t, e)
			selfOut, e := replica.PrepareLogicalPublication(graph, selfSealed)
			require.NoError(t, e)
			selfPub, e := replica.ValidateOutgoingLogical(selfOut, graph, workspace, "termux")
			require.NoError(t, e)
			sr := selfPub.Recipients[0]
			self := replica.LogicalDelivery{Cursor: 2, GraphID: graph, Revision: selfPub.Revision, RevisionID: selfPub.RevisionID, ManifestSHA256: replica.Fingerprint([]byte(selfOut.Manifest)), CipherBytes: selfPub.CipherBytes, Recipient: sr}
			selfBody, _ := json.Marshal([]any{"wick-logical-delivery-v1", self.ManifestSHA256, self.RevisionID, graph, workspace, "termux", sr.Node, sr.RecoveryFingerprint, sr.GrantEpoch, sr.EnvelopeSHA256, self.Revision.BlobSHA, self.CipherBytes, sr.EnvelopeBytes, self.Cursor})
			self.Receipt = replica.LogicalReceipt{Body: string(selfBody), Signature: signBytes(t, receipt, append([]byte("wick/logical-delivery-receipt/v1\x00"), selfBody...))}
			selfAtt, e := service.PrepareCommitment(ctx, self)
			require.NoError(t, e)
			selfProof := RemoteApplyPermit{Action: "apply", Workspace: workspace, Graph: graph, Node: "termux", RecipientFingerprint: sr.RecoveryFingerprint, Epoch: 1, Key: stable, SourceNode: "termux", RevisionID: self.RevisionID, ReceiptSHA256: receiptFingerprint(self), MappingDigest: selfAtt.Claims.MappingDigest, IssuedAt: selfAtt.Claims.IssuedAt, ExpiresAt: selfAtt.Claims.ExpiresAt}
			selfReq := replica.ApplyRequest{Delivery: self, Content: selfOut.Content, Envelope: selfOut.Envelopes[0], RemotePermit: signRemote(selfProof, remoteKey)}
			require.NoError(t, connected.Update(ctx, localRow.ID, "Later local edit", nil, false))
			_, e = service.Apply(ctx, selfReq)
			require.Error(t, e)
			require.NoError(t, connected.Update(ctx, localRow.ID, "New local edit", nil, false))
			selfResult, e := service.Apply(ctx, selfReq)
			require.NoError(t, e)
			require.Equal(t, "applied", selfResult.Status)
			authority.mu.Lock()
			_, e = authority.prepare(ctx, next)
			authority.mu.Unlock()
			require.Error(t, e)

			stateRaw, e := os.ReadFile(f.AuthorityStatePath)
			require.NoError(t, e)
			require.NoError(t, os.Remove(f.AuthorityStatePath))
			require.Error(t, InitializeCoreAuthority(path))
			_, e = LoadCoreResolver(path)
			require.Error(t, e)
			writePrivate(t, f.AuthorityStatePath, stateRaw)
			// Policy removal revokes both capture and commitment without restart.
			require.NoError(t, os.Remove(f.LocalPolicyPath))
			_, e = service.PrepareCommitment(ctx, next)
			require.Error(t, e)
			_, e = service.Capture(ctx, replica.CaptureRequest{Key: stable})
			require.Error(t, e)
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, e := json.Marshal(v)
	require.NoError(t, e)
	return b
}
