package configs

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/replica"
)

func TestPortableGithubOrdinaryFieldsAndEndpointFence(t *testing.T) {
	ctx := t.Context()
	s := newTestSvc(t)
	s.SetEncryptor(newEncSvcForTest(t))
	owner, id := uuid.NewString(), uuid.NewString()
	require.NoError(t, s.repo.db.Create(&entity.User{ID: owner, Email: "synthetic@example.invalid", Name: "Owner", Approved: true, IsOwner: true}).Error)
	require.NoError(t, s.repo.db.Create(&entity.Connector{ID: id, Key: "github", Label: "Synthetic", CreatedBy: owner, Disabled: true}).Error)
	scope := "connector:" + id
	require.NoError(t, s.EnsureOwned(ctx, scope, entity.Config{Key: "base_url", Type: "url"}, entity.Config{Key: "default_owner", Type: "text"}, entity.Config{Key: "default_repo", Type: "text"}, entity.Config{Key: "token", Type: "text", IsSecret: true}, entity.Config{Key: "other_secret", Type: "text", IsSecret: true}))
	require.NoError(t, s.SetOwned(ctx, scope, "other_secret", "excluded"))
	i := ReplicaConnectorIdentity{LocalID: id, Owner: owner, Kind: "github", StableID: strings.Repeat("a", 64)}
	allow := func(context.Context) error { return nil }
	require.NoError(t, s.PrepareReplicaConnector(ctx, allow))
	want := replica.ConnectorSettings{Kind: "github", Fields: []replica.ConnectorSettingField{{Key: "default_owner", Value: "fixture"}, {Key: "default_repo", Value: "repo"}, {Key: "token", Secret: true, Value: "synthetic-pat"}}}
	_, e := s.ApplyReplicaConnector(ctx, i, strings.Repeat("c", 64), want, InitialPortableDefaults, allow)
	require.NoError(t, e)
	got, e := s.CaptureReplicaConnector(ctx, i, allow)
	require.NoError(t, e)
	require.Equal(t, want, got)
	r, e := s.repo.FindByOwnerKey(ctx, scope, "token")
	require.NoError(t, e)
	require.True(t, enc.IsMasterToken(r.Value))
	require.NotEqual(t, "synthetic-pat", r.Value)
	require.Equal(t, "excluded", s.GetOwned(scope, "other_secret"))
	// No token may be projected or applied when the endpoint is not exactly
	// the reviewed public provider. No account or custom connector export.
	require.NoError(t, s.SetOwned(ctx, scope, "base_url", "https://enterprise.example.invalid/api/v3"))
	_, e = s.CaptureReplicaConnector(ctx, i, allow)
	require.Error(t, e)
	_, e = s.ApplyReplicaConnector(ctx, i, strings.Repeat("d", 64), want, func(replica.ConnectorSettings) bool { return true }, allow)
	require.Error(t, e)
	require.NoError(t, s.SetOwned(ctx, scope, "base_url", ""))
	require.NoError(t, s.repo.db.Model(&entity.Connector{}).Where("id=?", id).Update("enable_sso", true).Error)
	_, e = s.CaptureReplicaConnector(ctx, i, allow)
	require.Error(t, e)
	// A legacy OAuth account may exist even while the connector's SSO flag
	// is off. Neither account credentials nor ordinary instance credentials
	// are portable on a row with any connected account.
	require.NoError(t, s.repo.db.Model(&entity.Connector{}).Where("id=?", id).Update("enable_sso", false).Error)
	require.NoError(t, s.repo.db.Create(&entity.ConnectorAccount{ConnectorID: id, WickUserID: owner, ExternalUserID: "synthetic-account", DisplayName: "Synthetic OAuth", AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh"}).Error)
	_, e = s.CaptureReplicaConnector(ctx, i, allow)
	require.Error(t, e)
	_, e = s.ApplyReplicaConnector(ctx, i, strings.Repeat("e", 64), want, func(replica.ConnectorSettings) bool { return true }, allow)
	require.Error(t, e)
	require.Equal(t, "synthetic-pat", s.GetOwned(scope, "token"))
}
