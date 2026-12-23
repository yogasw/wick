package replication

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/connectors/custom"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/replica"
	"gorm.io/gorm"
)

func TestAutomaticCustomHTTPJoinDefinitionThenEncryptedSettings(t *testing.T) {
	ctx := t.Context()
	workspace, graph := "lab", strings.Repeat("a", 64)
	kind := "replica_cloudflare_fixture"
	owner, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	receipt, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	remote, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	type device struct {
		core      *DeferredMetadataService
		svc       *MetadataService
		cfg       *configs.Service
		conns     *connectors.Service
		custom    *custom.Service
		db        *gorm.DB
		uid       string
		trust     TrustFile
		trustPath string
		p         replica.MappingOwnerProposal
		policy    LocalPolicy
	}
	makeDevice := func(node string) device {
		c, cfg, db, uid := coreFixture(t)
		require.NoError(t, db.Model(&entity.User{}).Where("id=?", uid).Update("is_owner", true).Error)
		vault, e := enc.New(strings.Repeat(map[bool]string{true: "1", false: "2"}[node == "kilo"], 64))
		require.NoError(t, e)
		cfg.SetEncryptor(vault)
		customs := custom.New(custom.Deps{DB: db, Connectors: c, Keys: cfg})
		cfg.SetReplicaCustomLoaded(customs.ReplicaDefinitionLoaded)
		grant, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		rk, _ := hpke.MLKEM768X25519().GenerateKey()
		_, dir := trustFixture(t, workspace, graph, node, grant, receipt, rk)
		path := filepath.Join(dir, "trust.json")
		f, e := readTrustFile(path)
		require.NoError(t, e)
		f.RemoteApplyPublicPath = filepath.Join(dir, "remote.der")
		f.OwnerPolicyPublicPath = filepath.Join(dir, "owner.der")
		f.LocalGrantPrivatePath = filepath.Join(dir, "grant.key")
		f.LocalPolicyPath = filepath.Join(dir, "policy.json")
		f.AuthorityStatePath = filepath.Join(dir, "state.json")
		rd, _ := x509.MarshalPKIXPublicKey(&remote.PublicKey)
		od, _ := x509.MarshalPKIXPublicKey(&owner.PublicKey)
		writePrivate(t, f.RemoteApplyPublicPath, rd)
		writePrivate(t, f.OwnerPolicyPublicPath, od)
		require.NoError(t, os.Remove(f.GrantPublicPath))
		writePrivate(t, path, mustJSON(t, f))
		return device{core: &DeferredMetadataService{TrustPath: path, Connectors: c, Configs: cfg, Custom: customs}, svc: &MetadataService{Connectors: c, Configs: cfg, Custom: customs}, cfg: cfg, conns: c, custom: customs, db: db, uid: uid, trust: f, trustPath: path}
	}
	source, target := makeDevice("kilo"), makeDevice("termux")
	connectors.Unregister(kind)
	defer connectors.Unregister(kind)
	draft := &custom.Draft{Key: kind, Name: "Cloudflare synthetic", Description: "No real request", Source: "manual", Configs: []custom.DefField{{Key: "api_token", Secret: true, Widget: "secret"}, {Key: "zone_id", Widget: "text"}, {Key: "base_url", Widget: "url", Default: "https://api.cloudflare.com/client/v4"}}, Ops: []custom.DefCategory{{Title: "Read", Ops: []custom.DefOp{{Key: "list", Name: "List", Description: "Synthetic list", Request: &custom.OpRequest{Method: "GET", URLTemplate: "{{.cfg.base_url}}/zones/{{.cfg.zone_id}}", Headers: map[string]string{"Authorization": "Bearer {{.cfg.api_token}}"}}}}}}}
	def, _, e := source.custom.SaveNew(ctx, draft, source.uid)
	require.NoError(t, e)
	row, e := source.conns.Create(ctx, kind, "Source custom", nil, source.uid)
	require.NoError(t, e)
	require.NoError(t, source.cfg.SetOwned(ctx, "connector:"+row.ID, "api_token", "synthetic-cf-token"))
	require.NoError(t, source.cfg.SetOwned(ctx, "connector:"+row.ID, "zone_id", "synthetic-zone"))
	// Each fixture represents a separate Wick process, but the test Go registry
	// is global; clear only the synthetic registration before target import.
	connectors.Unregister(kind)
	sc, e := source.core.ConnectorCatalog(ctx)
	require.NoError(t, e)
	require.Len(t, sc.Keys, 3)
	tc, e := target.core.ConnectorCatalog(ctx)
	require.NoError(t, e)
	require.Empty(t, tc.Keys)
	require.Equal(t, "connector-definition", sc.Keys[1].Dataset)
	prepare := func(d *device, c replica.ConnectorCatalog) {
		p, e := d.core.PrepareConnectorDraft(ctx, replica.ConnectorDraftRequest{Catalog: c, Union: sc.Keys})
		require.NoError(t, e)
		sig, e := signObject(owner, localPolicyDomain, p.Approval)
		require.NoError(t, e)
		require.NoError(t, d.core.CompleteConnectorDraft(ctx, replica.SignedMappingApproval{Approval: p.Approval, Signature: sig, GrantPublicDER: p.GrantPublicDER, RecoveryPublic: p.RecoveryPublic}))
		d.p = p
		raw, e := os.ReadFile(d.trust.LocalPolicyPath)
		require.NoError(t, e)
		var pol SignedLocalPolicy
		require.NoError(t, json.Unmarshal(raw, &pol))
		d.policy = pol.Policy
	}
	prepare(&source, sc)
	prepare(&target, tc)
	targetLocal := target.policy.Records[0].Local.LocalID
	require.NotEqual(t, row.ID, targetLocal)
	member := func(p replica.MappingOwnerProposal) replica.CohortMember {
		return replica.CohortMember{Node: p.Approval.Node, RecoveryFingerprint: p.Approval.RecoveryFingerprint, GrantEpoch: 1, RecoveryPublic: p.RecoveryPublic, PolicySHA256: p.Approval.PolicySHA256}
	}
	now := time.Now()
	claims := replica.CohortClaims{Workspace: workspace, Graph: graph, Node: "kilo", Epoch: 1, Records: sc.Keys, Members: []replica.CohortMember{member(source.p), member(target.p)}, IssuedAt: now.Add(-time.Second).UnixMilli(), ExpiresAt: now.Add(time.Minute).UnixMilli()}
	sig, e := signObject(remote, replica.CohortDomain, claims)
	require.NoError(t, e)
	cohort := replica.SignedCohort{Claims: claims, Signature: sig}
	rs, e := replica.VerifyCohort(cohort, source.p, &remote.PublicKey, now)
	require.NoError(t, e)
	sh, th := scopedHost(t, source.core), scopedHost(t, target.core)
	key := func(dataset string) replica.Key { return replica.Key{Dataset: dataset, ID: sc.Keys[0].ID} }
	rev := func(dataset string) replica.Revision {
		return replica.Revision{Workspace: workspace, Key: key(dataset), Actor: "kilo", Seq: 1, Epoch: 1}
	}
	deliver := func(d *device, out replica.OutgoingLogical, index int, cursor uint64) replica.ApplyRequest {
		p, e := replica.ValidateOutgoingLogical(out, graph, workspace, "kilo")
		require.NoError(t, e)
		r := p.Recipients[index]
		delivery := replica.LogicalDelivery{Cursor: cursor, GraphID: graph, Revision: p.Revision, RevisionID: p.RevisionID, ManifestSHA256: replica.Fingerprint([]byte(out.Manifest)), CipherBytes: p.CipherBytes, Recipient: r}
		body, _ := json.Marshal([]any{"wick-logical-delivery-v1", delivery.ManifestSHA256, delivery.RevisionID, graph, workspace, "kilo", r.Node, r.RecoveryFingerprint, r.GrantEpoch, r.EnvelopeSHA256, delivery.Revision.BlobSHA, delivery.CipherBytes, r.EnvelopeBytes, cursor})
		delivery.Receipt = replica.LogicalReceipt{Body: string(body), Signature: signBytes(t, receipt, append([]byte("wick/logical-delivery-receipt/v1\x00"), body...))}
		att, e := d.core.PrepareCommitment(ctx, delivery)
		require.NoError(t, e)
		proof := RemoteApplyPermit{Action: "apply", Workspace: workspace, Graph: graph, Node: r.Node, RecipientFingerprint: r.RecoveryFingerprint, Epoch: 1, Key: p.Revision.Key, SourceNode: "kilo", RevisionID: delivery.RevisionID, ReceiptSHA256: receiptFingerprint(delivery), MappingDigest: att.Claims.MappingDigest, IssuedAt: att.Claims.IssuedAt, ExpiresAt: att.Claims.ExpiresAt}
		ps, e := signObject(remote, remoteApplyDomain, proof)
		require.NoError(t, e)
		return replica.ApplyRequest{Delivery: delivery, Content: out.Content, Envelope: out.Envelopes[index], RemotePermit: mustJSON(t, SignedRemoteApplyPermit{Permit: proof, Signature: ps})}
	}
	var cap replica.CaptureResult
	require.NoError(t, hostCall(ctx, sh, "replica.metadata.capture", replica.CaptureRequest{Key: key("connector")}, &cap))
	met, e := replica.SealMetadataRevision(ctx, rev("connector"), cap.Metadata, rs, func(_ context.Context, _ replica.Event, _ replica.Recipient) error { return nil })
	require.NoError(t, e)
	mout, e := replica.PrepareLogicalPublication(graph, met)
	require.NoError(t, e)
	mreq := deliver(&target, mout, 1, 1)
	var result replica.ApplyResult
	require.NoError(t, hostCall(ctx, th, "replica.metadata.apply", mreq, &result))
	require.Equal(t, "waiting", result.Status)
	_, e = target.conns.Get(ctx, targetLocal)
	require.Error(t, e)
	var dout replica.SealSettingsResult
	require.NoError(t, hostCall(ctx, sh, "replica.metadata.seal_settings", replica.SealSettingsRequest{Draft: rev("connector-definition"), Cohort: cohort}, &dout))
	require.Equal(t, "sealed", dout.Status)
	require.NotContains(t, string(mustJSON(t, dout)), "api.cloudflare.com")
	require.NoError(t, hostCall(ctx, sh, "replica.metadata.apply", deliver(&source, *dout.Publication, 0, 2), &result))
	require.NoError(t, hostCall(ctx, th, "replica.metadata.apply", deliver(&target, *dout.Publication, 1, 2), &result))
	var received entity.CustomConnector
	require.NoError(t, target.db.Where("key=?", kind).Take(&received).Error)
	require.True(t, received.Disabled)
	require.NotEqual(t, def.ID, received.ID)
	require.Equal(t, target.uid, received.CreatedBy)
	mod, ok := target.conns.Module(kind)
	require.True(t, ok)
	require.Empty(t, mod.AllOps())
	require.NoError(t, hostCall(ctx, th, "replica.metadata.apply", mreq, &result))
	require.Equal(t, "applied", result.Status)
	imported, e := target.conns.Get(ctx, targetLocal)
	require.NoError(t, e)
	require.True(t, imported.Disabled)
	var setting replica.SealSettingsResult
	require.NoError(t, hostCall(ctx, sh, "replica.metadata.seal_settings", replica.SealSettingsRequest{Draft: rev("connector-setting"), Cohort: cohort}, &setting))
	require.Equal(t, "sealed", setting.Status)
	require.NotContains(t, string(mustJSON(t, setting)), "synthetic-cf-token")
	require.NoError(t, hostCall(ctx, th, "replica.metadata.apply", deliver(&target, *setting.Publication, 1, 3), &result))
	require.Equal(t, "applied", result.Status)
	require.Equal(t, "synthetic-cf-token", target.cfg.GetOwned("connector:"+targetLocal, "api_token"))
	require.Equal(t, "synthetic-zone", target.cfg.GetOwned("connector:"+targetLocal, "zone_id"))
	var stored entity.Config
	require.NoError(t, target.db.Where("owner=? AND key=?", "connector:"+targetLocal, "api_token").Take(&stored).Error)
	require.True(t, enc.IsMasterToken(stored.Value))
	// Changing the destination endpoint does not carry the old approval.
	require.NoError(t, target.cfg.SetOwned(ctx, "connector:"+targetLocal, "base_url", "https://evil.example.com"))
	_, e = target.cfg.CaptureReplicaConnector(ctx, coreConfigIdentity(target.policy.Records[0].Local), func(context.Context) error { return nil })
	// The old policy identity has no kind yet; a real sealed update uses the
	// durable bound kind and still rejects the changed endpoint.
	targetClaims := claims
	targetClaims.Node = "termux"
	tsig, e := signObject(remote, replica.CohortDomain, targetClaims)
	require.NoError(t, e)
	pub, e := replica.ValidateOutgoingLogical(*setting.Publication, graph, workspace, "kilo")
	require.NoError(t, e)
	tr := replica.Revision{Workspace: workspace, Key: key("connector-setting"), Actor: "termux", Seq: 1, Epoch: 1, Parents: []string{pub.RevisionID}}
	require.Error(t, hostCall(ctx, th, "replica.metadata.seal_settings", replica.SealSettingsRequest{Draft: tr, Cohort: replica.SignedCohort{Claims: targetClaims, Signature: tsig}}, &setting))
	// An independently created or edited same-key definition is never replaced.
	existing, e := source.custom.CaptureReplicaDefinition(ctx, kind, row.ID, source.uid)
	require.NoError(t, e)
	conflicting := existing
	conflicting.Description = "Changed definition"
	_, e = target.custom.ImportReplicaDefinition(ctx, conflicting, target.uid, func(context.Context) error { return nil })
	require.Error(t, e)
	// Restoring the endpoint is not enough if the actual persisted definition
	// changed without the live module being reloaded.
	require.NoError(t, target.cfg.SetOwned(ctx, "connector:"+targetLocal, "base_url", "https://api.cloudflare.com/client/v4"))
	require.NoError(t, target.db.Model(&entity.CustomConnector{}).Where("key=?", kind).Update("description", "changed without reload").Error)
	require.Error(t, hostCall(ctx, th, "replica.metadata.seal_settings", replica.SealSettingsRequest{Draft: tr, Cohort: replica.SignedCohort{Claims: targetClaims, Signature: tsig}}, &setting))

}
