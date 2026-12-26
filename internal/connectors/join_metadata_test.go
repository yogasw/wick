package connectors

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/connector"
	"gorm.io/gorm"
)

func joinFixture(t *testing.T) (*Service, *gorm.DB, string) {
	t.Helper()
	db := newSQLite(t)
	c := configs.NewService(db)
	require.NoError(t, c.Bootstrap(context.Background()))
	s := NewServiceFromDB(db)
	s.SetConfigs(c)
	m := ssoDefaultModule()
	m.AllowSessionConfig = true
	m.Configs = []entity.Config{{Key: "token", Type: "text", IsSecret: true}}
	require.NoError(t, s.Bootstrap(context.Background(), []connector.Module{m, echoModule()}))
	u := entity.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.invalid", Name: "Fixture admin", Role: entity.RoleAdmin, Approved: true}
	require.NoError(t, db.Create(&u).Error)
	return s, db, u.ID
}

func TestConnectorJoinMetadataTwoDatabases(t *testing.T) {
	ctx := context.Background()
	source, sourceDB, sourceOwner := joinFixture(t)
	target, targetDB, targetOwner := joinFixture(t)
	sourceRow, err := source.Create(ctx, "sso-default", "Source metadata", nil, sourceOwner)
	require.NoError(t, err)
	targetRow, err := target.Create(ctx, "sso-default", "Local prior label", nil, targetOwner)
	require.NoError(t, err)
	require.NoError(t, targetDB.Model(&entity.Connector{}).Where("id = ?", targetRow.ID).Updates(map[string]any{"description": "local-only guidance", "allow_others_configure": true, "allow_others_see_accounts": true, "disabled": false, "rate_limit_rpm": 3}).Error)
	// Use synthetic secrets without exposing them through the new projection.
	account := entity.ConnectorAccount{ConnectorID: targetRow.ID, ID: uuid.NewString(), WickUserID: targetOwner, DisplayName: "Local account", AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh"}
	require.NoError(t, targetDB.Create(&account).Error)
	require.NoError(t, target.cfgs.SetOwned(ctx, ownerForConnector(targetRow.ID), "token", "synthetic-local-config"))
	permission := entity.ToolPermission{ToolPath: "/connectors/" + targetRow.ID, OwnerUserID: targetOwner}
	require.NoError(t, targetDB.Create(&permission).Error)
	prior, err := target.Get(ctx, targetRow.ID)
	require.NoError(t, err)

	sourceID := JoinConnectorIdentity{"workspace", "shared", sourceRow.ID, "sso-default", sourceOwner}
	projection, err := source.CaptureJoinMetadata(ctx, sourceID, func(_ context.Context, i JoinConnectorIdentity) error {
		require.Equal(t, sourceID, i)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, ConnectorJoinProjection{"shared", "sso-default", "Source metadata"}, projection)

	targetID := JoinConnectorIdentity{"workspace", "shared", targetRow.ID, "sso-default", targetOwner}
	expected := "Local prior label"
	req := ConnectorJoinApplyRequest{targetID, &expected, projection.Label, strings.Repeat("a", 64)}
	verifyCalls := 0
	verify := func(_ context.Context, got ConnectorJoinApplyRequest) error {
		verifyCalls++
		require.Equal(t, req, got)
		return nil
	}
	ack, err := target.ApplyJoinMetadata(ctx, req, verify)
	require.NoError(t, err)
	require.Equal(t, ConnectorJoinAck{req.Receipt, targetRow.ID, false}, ack)
	after, err := target.Get(ctx, targetRow.ID)
	require.NoError(t, err)
	expectedRow := *prior
	expectedRow.Label = projection.Label
	expectedRow.UpdatedAt = after.UpdatedAt
	require.Equal(t, expectedRow, *after)
	var preserved entity.ConnectorAccount
	require.NoError(t, targetDB.Where("id = ?", account.ID).First(&preserved).Error)
	require.Equal(t, account.AccessToken, preserved.AccessToken)
	require.Equal(t, account.RefreshToken, preserved.RefreshToken)
	require.Equal(t, targetOwner, preserved.WickUserID)
	require.Equal(t, "synthetic-local-config", target.cfgs.GetOwned(ownerForConnector(targetRow.ID), "token"))
	var preservedPermission entity.ToolPermission
	require.NoError(t, targetDB.Where("tool_path = ?", permission.ToolPath).First(&preservedPermission).Error)
	require.Equal(t, permission.OwnerUserID, preservedPermission.OwnerUserID)

	// A new process/service receives an identical receipt after ACK loss.
	restart := NewServiceFromDB(targetDB)
	restart.SetConfigs(target.cfgs)
	m := ssoDefaultModule()
	m.AllowSessionConfig = true
	m.Configs = []entity.Config{{Key: "token", Type: "text", IsSecret: true}}
	require.NoError(t, restart.Bootstrap(ctx, []connector.Module{m, echoModule()}))
	ack, err = restart.ApplyJoinMetadata(ctx, req, verify)
	require.NoError(t, err)
	require.True(t, ack.AlreadyApplied)
	require.Equal(t, 2, verifyCalls)
	_, err = restart.ApplyJoinMetadata(ctx, req, nil)
	require.ErrorIs(t, err, ErrJoinDenied)
	// Stale concurrent change must not be overwritten.
	conflict := req
	conflict.Receipt = strings.Repeat("b", 64)
	conflict.Label = "New proposal"
	_, err = restart.ApplyJoinMetadata(ctx, conflict, allowFixtureJoin)
	require.ErrorIs(t, err, ErrJoinConflict)
	// Same receipt cannot be repurposed to modify labels.
	conflict.Receipt = req.Receipt
	_, err = restart.ApplyJoinMetadata(ctx, conflict, allowFixtureJoin)
	require.ErrorIs(t, err, ErrJoinConflict)
	var n int64
	require.NoError(t, targetDB.Model(&entity.ConnectorJoinReceipt{}).Count(&n).Error)
	require.EqualValues(t, 1, n)

	// Capture target-only metadata back onto a different new UUID on source.
	unique, err := target.Create(ctx, "sso-default", "Only target", nil, targetOwner)
	require.NoError(t, err)
	projected, err := target.CaptureJoinMetadata(ctx, JoinConnectorIdentity{"workspace", "target-only", unique.ID, unique.Key, targetOwner}, func(context.Context, JoinConnectorIdentity) error { return nil })
	require.NoError(t, err)
	newID := uuid.NewString()
	create := ConnectorJoinApplyRequest{JoinConnectorIdentity{"workspace", projected.StableID, newID, projected.Kind, sourceOwner}, nil, projected.Label, strings.Repeat("c", 64)}
	_, err = source.ApplyJoinMetadata(ctx, create, allowFixtureJoin)
	require.NoError(t, err)
	row, err := source.Get(ctx, newID)
	require.NoError(t, err)
	require.True(t, row.Disabled)
	require.False(t, row.EnableSSO)
	require.False(t, row.AllowSessionConfig)
	require.False(t, row.AllowOthersConfigure)
	require.False(t, row.AllowOthersConnectSSO)
	require.False(t, row.AllowOthersSeeAccounts)
	require.False(t, row.MultiAccount)
	require.Equal(t, sourceOwner, row.CreatedBy)
	require.Equal(t, projected.Label, row.Label)
	require.NoError(t, sourceDB.Model(&entity.Config{}).Where("owner = ?", ownerForConnector(newID)).Count(&n).Error)
	require.Zero(t, n)
	ack, err = source.ApplyJoinMetadata(ctx, create, allowFixtureJoin)
	require.NoError(t, err)
	require.True(t, ack.AlreadyApplied)
	// Unique local ID cannot be rebound under a new stable identity.
	reused := create
	reused.Identity.StableID = "other"
	reused.Receipt = strings.Repeat("d", 64)
	_, err = source.ApplyJoinMetadata(ctx, reused, allowFixtureJoin)
	require.ErrorIs(t, err, ErrJoinConflict)
	// Deletion does not permit replay to recreate a connector.
	require.NoError(t, sourceDB.Delete(&entity.Connector{}, "id = ?", newID).Error)
	ack, err = source.ApplyJoinMetadata(ctx, create, allowFixtureJoin)
	require.NoError(t, err)
	require.True(t, ack.AlreadyApplied)
	_, err = source.Get(ctx, newID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func allowFixtureJoin(context.Context, ConnectorJoinApplyRequest) error { return nil }

func TestConnectorJoinMetadataDeniedAndOrphanCollision(t *testing.T) {
	ctx := context.Background()
	s, db, owner := joinFixture(t)
	req := ConnectorJoinApplyRequest{JoinConnectorIdentity{"workspace", "stable", uuid.NewString(), "sso-default", owner}, nil, "Imported", strings.Repeat("e", 64)}
	_, err := s.ApplyJoinMetadata(ctx, req, func(context.Context, ConnectorJoinApplyRequest) error { return errors.New("revoked") })
	require.ErrorIs(t, err, ErrJoinDenied)
	_, err = s.CaptureJoinMetadata(ctx, req.Identity, nil)
	require.ErrorIs(t, err, ErrJoinDenied)
	// Local orphan secret must not become attached to the imported connector.
	require.NoError(t, db.Create(&entity.Config{Owner: ownerForConnector(req.Identity.LocalID), Key: "token", Value: "synthetic-orphan", IsSecret: true}).Error)
	_, err = s.ApplyJoinMetadata(ctx, req, allowFixtureJoin)
	require.ErrorIs(t, err, ErrJoinConflict)
	_, err = s.Get(ctx, req.Identity.LocalID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	var n int64
	require.NoError(t, db.Model(&entity.ConnectorJoinMapping{}).Count(&n).Error)
	require.Zero(t, n)
	require.NoError(t, db.Model(&entity.ConnectorJoinReceipt{}).Count(&n).Error)
	require.Zero(t, n)

	fixed := req
	fixed.Identity.LocalID = uuid.NewString()
	fixed.Identity.Kind = "stub"
	_, err = s.ApplyJoinMetadata(ctx, fixed, allowFixtureJoin)
	require.ErrorIs(t, err, ErrJoinDenied)
	unknown := req
	unknown.Identity.Kind = "not-installed"
	_, err = s.ApplyJoinMetadata(ctx, unknown, allowFixtureJoin)
	require.ErrorIs(t, err, ErrJoinDenied)
}
