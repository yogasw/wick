package view

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/entity"
)

func TestAuthenticationTabsAndPolicy(t *testing.T) {
	rows := []entity.SSOProvider{
		{Provider: entity.SSOProviderGoogle, Enabled: true, ClientID: "client", ClientSecret: "secret-value"},
		{Provider: entity.SSOProviderCloudflare, Enabled: true, CloudflareTeamDomain: "https://team.cloudflareaccess.com"},
	}
	user := &entity.User{ID: "admin", Role: entity.RoleAdmin, Approved: true}
	settings := SSOSettings{
		Tab: "overview", Ready: map[string]bool{"google": true}, CanRequire: true,
		Policy: []entity.Config{
			{Key: "sso_required", Value: "false", EnvOverride: "WICK_SSO_REQUIRED"},
			{Key: "passkey_enabled", Value: "true"},
		},
	}
	render := func() string {
		var b strings.Builder
		require.NoError(t, SSOPage(rows, "https://wick.example.com/auth/callback", user, nil, settings).Render(context.Background(), &b))
		return b.String()
	}
	out := render()
	for _, expected := range []string{"Authentication", "Require SSO", "Enable passkeys", "WICK_SSO_REQUIRED", "Configured", "Incomplete", `name="key" value="passkey_enabled"`, `aria-checked="true"`, `aria-checked="false"`} {
		require.Contains(t, out, expected)
	}
	require.NotContains(t, out, `name="client_secret"`)
	require.NotContains(t, out, `name="cloudflare_audience"`)
	settings.Tab = "cloudflare"
	out = render()
	require.Contains(t, out, `name="cloudflare_audience"`)
	require.NotContains(t, out, `name="client_secret"`)
	require.NotContains(t, out, `name="auto_register"`)
	settings.Tab = "google"
	out = render()
	require.Contains(t, out, `name="auto_register"`)
	require.Contains(t, out, `name="auto_approve_domains"`)
	require.NotContains(t, out, "secret-value")
	require.NotContains(t, out, `name="cloudflare_audience"`)
}
