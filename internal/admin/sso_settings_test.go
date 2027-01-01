package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/sso"
)

func TestSSOPolicyUsesSharedVariables(t *testing.T) {
	h, _, db := newAdminConnectorsHandler(t)
	h.sso = sso.NewService(db)
	ctx := context.Background()
	require.NoError(t, h.sso.Bootstrap(ctx))

	post := func(key, value, origin string) *httptest.ResponseRecorder {
		body := url.Values{"key": {key}, "value": {value}}
		req := httptest.NewRequest(http.MethodPost, "https://wick.example.com/admin/advanced/sso/policy", strings.NewReader(body.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.updateSSOPolicy(w, req)
		return w
	}
	require.Equal(t, http.StatusBadRequest, post(configs.KeySSORequired, "true", "").Code)
	require.False(t, h.configs.SSORequired())
	require.Equal(t, http.StatusBadRequest, post(configs.KeyAppURL, "true", "").Code)
	require.Equal(t, http.StatusBadRequest, post(configs.KeyPasskeyEnabled, "typo", "").Code)
	require.Equal(t, http.StatusForbidden, post(configs.KeyPasskeyEnabled, "true", "https://other.example.com").Code)
	require.False(t, h.configs.PasskeyEnabled())
	w := post(configs.KeyPasskeyEnabled, "true", "")
	require.Equal(t, http.StatusSeeOther, w.Code)
	require.True(t, h.configs.PasskeyEnabled())
	require.Equal(t, "/admin/advanced/authentication?tab=overview&saved=1", w.Header().Get("Location"))

	require.NoError(t, h.sso.Update(ctx, entity.SSOProviderGoogle, sso.UpdateInput{
		Enabled: true, ClientID: "client", ClientSecret: "secret",
	}))
	require.Equal(t, http.StatusSeeOther, post(configs.KeySSORequired, "true", "").Code)
	require.True(t, h.configs.SSORequired())
	// Disabling the last provider while SSO is required is not permitted.
	req := httptest.NewRequest(http.MethodPost, "/admin/advanced/sso/google", nil)
	req.SetPathValue("provider", "google")
	w = httptest.NewRecorder()
	h.updateSSO(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.True(t, h.sso.Enabled(entity.SSOProviderGoogle))

	t.Setenv("WICK_SSO_REQUIRED", "false")
	require.Equal(t, http.StatusBadRequest, post(configs.KeySSORequired, "true", "").Code)
	require.False(t, h.configs.SSORequired())
}
