package connectors

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A refused connector says why: a missing row is "not found", a row the
// turn's caller cannot reach names the reason, so an agent does not file
// access requests for a wrong id nor guess at an expired grant.
func TestAccessDeniedMessage(t *testing.T) {
	bg := context.Background()
	svc, db := newSvcAccountVisDB(t)
	row, err := svc.Create(bg, "acct-vis", "Gated Row", nil, "u-owner")
	require.NoError(t, err)
	tagRow(t, db, row.ID, "custom:gated_row")

	t.Run("missing row is not found", func(t *testing.T) {
		msg := svc.AccessDeniedMessage(bg, "tool_id", "no-such-id", "u-a", nil, false)
		assert.Equal(t, "tool_id not found: no connector with this id", msg)
	})

	t.Run("outside the agent checklist", func(t *testing.T) {
		ctx := lendScope{conn: "another"}.ctx(bg)
		msg := svc.AccessDeniedMessage(ctx, "tool_id", row.ID, "u-a", nil, false)
		assert.Contains(t, msg, "tool_id not accessible: this agent's access settings")
	})

	t.Run("caller lacks reach and nothing is lent", func(t *testing.T) {
		ctx := lendScope{conn: row.ID}.ctx(bg)
		ok, err := svc.IsVisibleTo(ctx, row.ID, "u-stranger", nil, false)
		require.NoError(t, err)
		require.False(t, ok)
		msg := svc.AccessDeniedMessage(ctx, "tool_id", row.ID, "u-stranger", nil, false)
		assert.Contains(t, msg, "person who started this turn")
		assert.Contains(t, msg, "wick_request_access")
	})

	t.Run("lent by an owner who lost reach", func(t *testing.T) {
		ctx := lendScope{conn: row.ID}.withLender("u-gone").ctx(bg)
		msg := svc.AccessDeniedMessage(ctx, "connector", row.ID, "u-stranger", nil, false)
		assert.Equal(t, "connector not accessible: the agent owner lends this connector, but the owner can no longer reach it", msg)
	})

	t.Run("no agent scope names the tags", func(t *testing.T) {
		msg := svc.AccessDeniedMessage(bg, "connector", row.ID, "u-stranger", nil, false)
		assert.Equal(t, "connector not accessible: your account's tags do not include this connector", msg)
	})
}
