package replication

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/replica"
)

func TestTwoOwnersConnectorCatalogUnion(t *testing.T) {
	ctx := t.Context()
	a, _, adb, ao := coreFixture(t)
	b, _, bdb, bo := coreFixture(t)
	require.NoError(t, adb.Model(&entity.User{}).Where("id=?", ao).Update("is_owner", true).Error)
	require.NoError(t, bdb.Model(&entity.User{}).Where("id=?", bo).Update("is_owner", true).Error)
	ar, e := a.Create(ctx, "fixture", "Same label", nil, ao)
	require.NoError(t, e)
	br, e := b.Create(ctx, "fixture", "Same label", nil, bo)
	require.NoError(t, e)
	as, bs := MetadataService{Connectors: a}, MetadataService{Connectors: b}
	af := TrustFile{Workspace: "lab", Graph: strings.Repeat("a", 64), Node: "kilo", Epoch: 1}
	bf := af
	bf.Node = "termux"
	permit := func(context.Context) error { return nil }
	ac, e := as.privateCatalog(ctx, af, permit)
	require.NoError(t, e)
	bc, e := bs.privateCatalog(ctx, bf, permit)
	require.NoError(t, e)
	require.Len(t, ac.Public.Keys, 1)
	require.Len(t, bc.Public.Keys, 1)
	require.NotEqual(t, ac.Public.Keys[0], bc.Public.Keys[0])
	require.NotContains(t, string(mustJSON(t, ac.Public)), ar.ID)
	require.NotContains(t, string(mustJSON(t, ac.Public)), ao)
	require.NotContains(t, string(mustJSON(t, ac.Public)), "Same label")
	keys := append(append([]replica.Key{}, ac.Public.Keys...), bc.Public.Keys...)
	sort.Slice(keys, func(i, j int) bool { return keys[i].ID < keys[j].ID })
	ap, e := as.buildConnectorDraft(ctx, af, keys, ac.Public, permit)
	require.NoError(t, e)
	bp, e := bs.buildConnectorDraft(ctx, bf, keys, bc.Public, permit)
	require.NoError(t, e)
	require.Len(t, ap.Records, 2)
	require.Len(t, bp.Records, 2)
	for i, r := range ap.Records {
		other := bp.Records[i]
		require.Equal(t, r.Key, other.Key)
		require.NotEqual(t, r.Local.LocalID, other.Local.LocalID)
		if r.Key == ac.Public.Keys[0] {
			require.Equal(t, ar.ID, r.Local.LocalID)
			require.Nil(t, other.InitialLabel)
			require.Empty(t, other.Local.Kind)
		} else {
			require.Equal(t, br.ID, other.Local.LocalID)
			require.Nil(t, r.InitialLabel)
			require.Empty(t, r.Local.Kind)
		}
	}
	again, e := as.buildConnectorDraft(ctx, af, keys, ac.Public, permit)
	require.NoError(t, e)
	require.Equal(t, ap, again)
	_, e = as.buildConnectorDraft(ctx, af, bc.Public.Keys, ac.Public, permit)
	require.Error(t, e)
	_, e = as.privateCatalog(ctx, af, nil)
	require.Error(t, e)
	_, e = a.Create(ctx, "fixture", "New after catalog", nil, ao)
	require.NoError(t, e)
	_, e = as.buildConnectorDraft(ctx, af, keys, ac.Public, permit)
	require.Error(t, e)
}
