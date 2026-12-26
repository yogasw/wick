package replication

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/replica"
)

func TestCorePortableSettingsEncryptedTwoDeviceCAS(t *testing.T) {
	ctx := t.Context()
	work, graph := "lab", strings.Repeat("a", 64)
	id := strings.Repeat("b", 64)
	key := replica.Key{Dataset: "connector-setting", ID: id}
	parent := replica.Key{Dataset: "connector", ID: id}
	owner, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	receipt, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	remote, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	type local struct {
		service  *DeferredMetadataService
		cfg      *configs.Service
		row      string
		storage  func() string
		proposal replica.MappingOwnerProposal
	}
	makeLocal := func(node string, origin bool, value string) local {
		c, cfg, db, uid := coreFixture(t)
		require.NoError(t, db.Model(&entity.User{}).Where("id=?", uid).Update("is_owner", true).Error)
		e, e2 := enc.New(strings.Repeat(map[bool]string{true: "1", false: "2"}[origin], 64))
		require.NoError(t, e2)
		cfg.SetEncryptor(e)
		row, err := c.Create(ctx, "notion", "Fixture", nil, uid)
		require.NoError(t, err)
		require.NoError(t, cfg.SetOwned(ctx, "connector:"+row.ID, "token", value))
		if !origin {
			require.NoError(t, c.Update(ctx, row.ID, "Fixture", nil, true))
		}
		grant, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		recovery, _ := hpke.MLKEM768X25519().GenerateKey()
		_, dir := trustFixture(t, work, graph, node, grant, receipt, recovery)
		path := filepath.Join(dir, "trust.json")
		f, err := readTrustFile(path)
		require.NoError(t, err)
		f.RemoteApplyPublicPath = filepath.Join(dir, "remote.der")
		f.OwnerPolicyPublicPath = filepath.Join(dir, "owner.der")
		f.LocalGrantPrivatePath = filepath.Join(dir, "grant.key")
		f.LocalPolicyPath = filepath.Join(dir, "policy.json")
		f.AuthorityStatePath = filepath.Join(dir, "authority-state.json")
		der, _ := x509.MarshalPKIXPublicKey(&remote.PublicKey)
		writePrivate(t, f.RemoteApplyPublicPath, der)
		der, _ = x509.MarshalPKIXPublicKey(&owner.PublicKey)
		writePrivate(t, f.OwnerPolicyPublicPath, der)
		require.NoError(t, os.Remove(f.GrantPublicPath))
		writePrivate(t, path, mustJSON(t, f))
		var label *string
		if origin {
			v := "Fixture"
			label = &v
		}
		policy := LocalPolicy{Workspace: work, Graph: graph, Node: node, RecoveryFingerprint: f.RecoveryFingerprint, Epoch: 1, Records: []LocalRecordPolicy{
			{Key: parent, Local: connectors.JoinConnectorIdentity{Workspace: work, StableID: id, LocalID: row.ID, Kind: "notion", Owner: uid}, InitialLabel: label, Capture: true, Apply: true},
			{Key: key, Capture: true, Apply: true},
		}}
		draft, proposalPath, approvalPath := filepath.Join(dir, "draft.json"), filepath.Join(dir, "proposal.json"), filepath.Join(dir, "approval.json")
		writePrivate(t, draft, mustJSON(t, policy))
		require.NoError(t, PrepareCoreProposal(path, draft, proposalPath))
		raw, e3 := os.ReadFile(proposalPath)
		require.NoError(t, e3)
		var p replica.MappingOwnerProposal
		require.NoError(t, json.Unmarshal(raw, &p))
		signature, err := signObject(owner, localPolicyDomain, p.Approval)
		require.NoError(t, err)
		writePrivate(t, approvalPath, mustJSON(t, replica.SignedMappingApproval{Approval: p.Approval, Signature: signature, GrantPublicDER: p.GrantPublicDER, RecoveryPublic: p.RecoveryPublic}))
		require.NoError(t, CompleteCoreProposal(path, draft, approvalPath))
		return local{service: &DeferredMetadataService{TrustPath: path, Connectors: c, Configs: cfg}, cfg: cfg, row: row.ID, proposal: p, storage: func() string {
			var r entity.Config
			require.NoError(t, db.Where("owner=? AND key=?", "connector:"+row.ID, "token").Take(&r).Error)
			return r.Value
		}}
	}
	source := makeLocal("kilo", true, "synthetic-notion-secret")
	target := makeLocal("termux", false, "")
	member := func(p replica.MappingOwnerProposal) replica.CohortMember {
		return replica.CohortMember{Node: p.Approval.Node, RecoveryFingerprint: p.Approval.RecoveryFingerprint, GrantEpoch: 1, RecoveryPublic: p.RecoveryPublic, PolicySHA256: p.Approval.PolicySHA256}
	}
	now := time.Now()
	claims := replica.CohortClaims{Workspace: work, Graph: graph, Node: "kilo", Epoch: 1, Records: []replica.Key{parent, key}, Members: []replica.CohortMember{member(source.proposal), member(target.proposal)}, IssuedAt: now.Add(-time.Second).UnixMilli(), ExpiresAt: now.Add(time.Minute).UnixMilli()}
	signature, e := signObject(remote, replica.CohortDomain, claims)
	require.NoError(t, e)
	cohort := replica.SignedCohort{Claims: claims, Signature: signature}
	sourceHost, targetHost := scopedHost(t, source.service), scopedHost(t, target.service)
	draft := replica.Revision{Workspace: work, Key: key, Actor: "kilo", Seq: 1, Epoch: 1}
	q := replica.SealSettingsRequest{Draft: draft, Cohort: cohort}
	var out replica.SealSettingsResult
	require.NoError(t, hostCall(ctx, sourceHost, "replica.metadata.seal_settings", q, &out))
	require.Equal(t, "sealed", out.Status)
	require.NotNil(t, out.Publication)
	require.NotContains(t, string(mustJSON(t, out)), "synthetic-notion-secret")
	p, e := replica.ValidateOutgoingLogical(*out.Publication, graph, work, "kilo")
	require.NoError(t, e)
	deliver := func(l local, index int, cursor uint64) (replica.ApplyRequest, replica.MappingAttestation) {
		r := p.Recipients[index]
		d := replica.LogicalDelivery{Cursor: cursor, GraphID: graph, Revision: p.Revision, RevisionID: p.RevisionID, ManifestSHA256: replica.Fingerprint([]byte(out.Publication.Manifest)), CipherBytes: p.CipherBytes, Recipient: r}
		body, _ := json.Marshal([]any{"wick-logical-delivery-v1", d.ManifestSHA256, d.RevisionID, graph, work, d.Revision.Actor, r.Node, r.RecoveryFingerprint, r.GrantEpoch, r.EnvelopeSHA256, d.Revision.BlobSHA, d.CipherBytes, r.EnvelopeBytes, d.Cursor})
		d.Receipt = replica.LogicalReceipt{Body: string(body), Signature: signBytes(t, receipt, append([]byte("wick/logical-delivery-receipt/v1\x00"), body...))}
		a, e := l.service.PrepareCommitment(ctx, d)
		require.NoError(t, e)
		proof := RemoteApplyPermit{Action: "apply", Workspace: work, Graph: graph, Node: r.Node, RecipientFingerprint: r.RecoveryFingerprint, Epoch: 1, Key: key, SourceNode: d.Revision.Actor, RevisionID: d.RevisionID, ReceiptSHA256: receiptFingerprint(d), MappingDigest: a.Claims.MappingDigest, IssuedAt: a.Claims.IssuedAt, ExpiresAt: a.Claims.ExpiresAt}
		sig, e := signObject(remote, remoteApplyDomain, proof)
		require.NoError(t, e)
		return replica.ApplyRequest{Delivery: d, Content: out.Publication.Content, Envelope: out.Publication.Envelopes[index], RemotePermit: mustJSON(t, SignedRemoteApplyPermit{Permit: proof, Signature: sig})}, a
	}
	sourceReq, _ := deliver(source, 0, 1)
	targetReq, _ := deliver(target, 1, 1)
	var result replica.ApplyResult
	require.NoError(t, hostCall(ctx, sourceHost, "replica.metadata.apply", sourceReq, &result))
	require.NoError(t, target.cfg.SetOwned(ctx, "connector:"+target.row, "token", "unsynced-local-edit"))
	require.Error(t, hostCall(ctx, targetHost, "replica.metadata.apply", targetReq, &result))
	require.Equal(t, "unsynced-local-edit", target.cfg.GetOwned("connector:"+target.row, "token"))
	require.NoError(t, target.cfg.ClearOwned(ctx, "connector:"+target.row, "token"))
	require.NoError(t, hostCall(ctx, targetHost, "replica.metadata.apply", targetReq, &result))
	require.Equal(t, "applied", result.Status)
	require.Equal(t, "synthetic-notion-secret", target.cfg.GetOwned("connector:"+target.row, "token"))
	require.True(t, enc.IsMasterToken(target.storage()))
	require.NotEqual(t, target.storage(), source.storage())
	// Match evidence is based on actual decrypted core state, not a
	// delivered receipt or raw database equality. Separate master keys
	// produce different ciphertext but the approved logical revision matches.
	matchClaims := claims
	matchClaims.Node = "termux"
	matchSig, err := signObject(remote, replica.CohortDomain, matchClaims)
	require.NoError(t, err)
	matchCohort := replica.SignedCohort{Claims: matchClaims, Signature: matchSig}
	var sourceMatch, targetMatch replica.MatchEvidence
	require.NoError(t, hostCall(ctx, sourceHost, "replica.metadata.attest_heads", cohort, &sourceMatch))
	require.NoError(t, hostCall(ctx, targetHost, "replica.metadata.attest_heads", matchCohort, &targetMatch))
	require.Len(t, sourceMatch.Heads, 1)
	require.Equal(t, sourceMatch.Heads, targetMatch.Heads)
	require.Equal(t, sourceMatch.MappingDigest, targetMatch.MappingDigest)
	require.Equal(t, p.RevisionID, targetMatch.Heads[0].Revision)
	require.NotContains(t, string(mustJSON(t, targetMatch)), "synthetic-notion-secret")
	require.NoError(t, target.cfg.SetOwned(ctx, "connector:"+target.row, "token", "later-local-edit"))
	require.NoError(t, hostCall(ctx, targetHost, "replica.metadata.apply", targetReq, &result))
	require.Equal(t, "duplicate", result.Status)
	require.Equal(t, "later-local-edit", target.cfg.GetOwned("connector:"+target.row, "token"))
	require.NoError(t, hostCall(ctx, targetHost, "replica.metadata.attest_heads", matchCohort, &targetMatch))
	require.Empty(t, targetMatch.Heads, "local edit must invalidate prior verified head despite duplicate receipt")
	q.Draft.Seq = 2
	q.Draft.Parents = []string{p.RevisionID}
	out = replica.SealSettingsResult{}
	require.NoError(t, hostCall(ctx, sourceHost, "replica.metadata.seal_settings", q, &out))
	require.Equal(t, "unchanged", out.Status)
	require.Nil(t, out.Publication)
	q.Cohort.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
	require.Error(t, hostCall(ctx, sourceHost, "replica.metadata.seal_settings", q, &out))
	// The other device can publish an actual local change, then clear it.
	targetClaims := claims
	targetClaims.Node = "termux"
	targetSig, e := signObject(remote, replica.CohortDomain, targetClaims)
	require.NoError(t, e)
	targetCohort := replica.SignedCohort{Claims: targetClaims, Signature: targetSig}
	targetDraft := replica.Revision{Workspace: work, Key: key, Actor: "termux", Seq: 1, Epoch: 1, Parents: []string{p.RevisionID}}
	out = replica.SealSettingsResult{}
	require.NoError(t, hostCall(ctx, targetHost, "replica.metadata.seal_settings", replica.SealSettingsRequest{Draft: targetDraft, Cohort: targetCohort}, &out))
	require.Equal(t, "sealed", out.Status)
	p, e = replica.ValidateOutgoingLogical(*out.Publication, graph, work, "termux")
	require.NoError(t, e)
	sourceReq, _ = deliver(source, 0, 2)
	targetReq, _ = deliver(target, 1, 2)
	require.NoError(t, hostCall(ctx, targetHost, "replica.metadata.apply", targetReq, &result))
	require.NoError(t, hostCall(ctx, sourceHost, "replica.metadata.apply", sourceReq, &result))
	require.Equal(t, "later-local-edit", source.cfg.GetOwned("connector:"+source.row, "token"))
	require.NoError(t, target.cfg.ClearOwned(ctx, "connector:"+target.row, "token"))
	targetDraft.Seq = 2
	targetDraft.Parents = []string{p.RevisionID}
	out = replica.SealSettingsResult{}
	require.NoError(t, hostCall(ctx, targetHost, "replica.metadata.seal_settings", replica.SealSettingsRequest{Draft: targetDraft, Cohort: targetCohort}, &out))
	require.Equal(t, "sealed", out.Status)
	p, e = replica.ValidateOutgoingLogical(*out.Publication, graph, work, "termux")
	require.NoError(t, e)
	sourceReq, _ = deliver(source, 0, 3)
	targetReq, _ = deliver(target, 1, 3)
	require.NoError(t, hostCall(ctx, targetHost, "replica.metadata.apply", targetReq, &result))
	require.NoError(t, hostCall(ctx, sourceHost, "replica.metadata.apply", sourceReq, &result))
	require.Empty(t, source.cfg.GetOwned("connector:"+source.row, "token"))
	require.Empty(t, source.storage())

}
