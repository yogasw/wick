package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/connectors"
	customconn "github.com/yogasw/wick/internal/connectors/custom"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/pkg/connector"
)

// connectorRowJSON is the read model for one connector instance (row) the
// manager SPA renders on the per-connector list page. It mirrors the card
// built by connectorListCard: identity, status, and the access tag chips.
type connectorRowJSON struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Disabled     bool     `json:"disabled"`
	Status       string   `json:"status"`
	RateLimitRPM int      `json:"rate_limit_rpm"`
	Tags         []string `json:"tags"`
	// Private is true when the row carries an owner:<id> tag and no other
	// sharing tag — visible to its owner + admins only. The list renders a
	// 🔒 Private chip instead of the misleading "Everyone" fallback. Adding
	// a sharing tag flips it false (real tags then render).
	Private bool `json:"private"`
	// CanConfigure mirrors the detail page's can_configure for this row: the
	// caller may edit its credentials/settings (admin, owner tag, or the
	// row's allow-others-configure). The list uses it to hide the row menu's
	// configuring actions (Disable / Delete) from a view-only viewer instead
	// of offering buttons the server refuses.
	CanConfigure bool `json:"can_configure"`
	// OAuth/SSO surface, mirrored from the detail read model so the list
	// page can render the per-row Connect button + connected-account
	// sub-rows inline. OAuth is nil on the wire when the connector type has
	// no OAuth support; StartURL is only set when SSO is enabled, the caller
	// may connect, and client_id is configured (same gate as the detail page).
	OAuth        *connectorOAuthJSON    `json:"oauth"`
	EnableSSO    bool                   `json:"enable_sso"`
	MultiAccount bool                   `json:"multi_account"`
	Accounts     []connectorAccountJSON `json:"accounts"`
	// MCPAuth is the per-instance login state for an MCP-backed custom
	// connector whose server uses the oauth scheme. Every instance
	// authenticates as its own account against the shared server URL, so
	// Connect / Re-connect belongs on the row — not the connector header.
	// Nil for built-ins, non-MCP defs, and MCP servers on any other auth
	// scheme (those need no per-row login).
	MCPAuth *connectorMCPAuthJSON `json:"mcp_auth"`
	// HiddenForMe is true when the caller hid this instance for themselves
	// (POST …/{id}/hide). Per caller: other users see their own value.
	HiddenForMe bool `json:"hidden_for_me,omitempty"`
}

// connectorMCPAuthJSON drives one instance row's Connect / Re-connect
// button. Connected reflects a stored access token; Account is the
// identity label the login resolved (empty when never connected).
// StartURL is empty when the caller may not configure the row, which
// hides the button rather than failing the POST.
type connectorMCPAuthJSON struct {
	Connected bool   `json:"connected"`
	Account   string `json:"account"`
	StartURL  string `json:"start_url"`
	// Expired is true when the stored token's expiry has passed and no
	// refresh token remains to renew it — the row is "connected" on paper
	// but every call will 401 until someone re-connects. The UI flags this
	// in red rather than showing a reassuring account chip.
	Expired bool `json:"expired"`
	// AuthError is the last auth refusal recorded on the instance (failed
	// refresh, refused probe). Stored server-side so a reload keeps the
	// row flagged; empty once a token works again or after a re-connect.
	AuthError string `json:"auth_error,omitempty"`
	// TestURL runs the per-instance auth probe. Empty when the caller may
	// not configure the row (same gate as StartURL).
	TestURL string `json:"test_url"`
	// PerUser is true when the instance runs in per-user (SSO) mode: it
	// holds no credential of its own, each wick user connects their own
	// ConnectorAccount. The list then shows "Per-user login · N accounts"
	// and the viewer's own state instead of the red not-connected state.
	PerUser bool `json:"per_user"`
	// AccountCount is how many connected accounts the viewer may see
	// (admins/owners: all). Only set when PerUser.
	AccountCount int `json:"account_count"`
	// MineConnected is true when the viewer connected their own account.
	MineConnected bool `json:"mine_connected"`
	// ConnectMineURL is the "Connect my account" popup target (the SSO
	// start route). Empty when the viewer may not connect.
	ConnectMineURL string `json:"connect_mine_url"`
	// TokenFields is set for a per-user bearer / custom-header instance:
	// "Connect my account" opens a form with these fields and POSTs them
	// to ConnectTokenURL instead of opening a login popup. Empty
	// ConnectTokenURL = the viewer may not connect.
	TokenFields     []customconn.UserTokenField `json:"token_fields,omitempty"`
	ConnectTokenURL string                      `json:"connect_token_url,omitempty"`
}

// connectorListJSON is the shape served at GET /manager/api/connectors/{key}:
// the connector-type metadata plus the caller's manageable rows.
type connectorListJSON struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Fixed       bool   `json:"fixed"`
	OpCount     int    `json:"op_count"`
	Custom      bool   `json:"custom"`
	DefID       string `json:"def_id,omitempty"`
	MCP         bool   `json:"mcp"`
	MCPStatus   string `json:"mcp_status,omitempty"`
	NeedsReload bool   `json:"needs_reload"`
	// DisabledType is the connector-TYPE off-switch (header kebab). When true
	// the connector is hidden from the LLM but still manageable here.
	DisabledType bool `json:"disabled_type"`
	// Visibility / CanShare: connector-TYPE sharing (Share button). See
	// connectors_share_api.go.
	Visibility string             `json:"visibility"`
	CanShare   bool               `json:"can_share"`
	Rows       []connectorRowJSON `json:"rows"`
}

// configFieldJSON is the per-field config schema + value the SPA configs
// form renders. It is the JSON projection of entity.Config restricted to
// the presentation hints the widget renderer needs. Secret values are
// never disclosed — Value is blanked for secret fields, with HasValue
// signalling whether a stored secret exists (drives the "stored" badge).
type configFieldJSON struct {
	Key           string                 `json:"key"`
	Type          string                 `json:"type"`
	Value         string                 `json:"value"`
	Options       string                 `json:"options"`
	Required      bool                   `json:"required"`
	IsSecret      bool                   `json:"is_secret"`
	HasValue      bool                   `json:"has_value"`
	Description   string                 `json:"description"`
	VisibleWhen   string                 `json:"visible_when"`
	Group         string                 `json:"group,omitempty"`
	ColOptions    map[string]string      `json:"col_options,omitempty"`
	EnvOverride   string                 `json:"env_override"`
	SecretPreview *enc.CredentialPreview `json:"secret_preview,omitempty"`

	// Hidden keeps the row out of the form but still in the payload, because an
	// html widget writes sibling config through {fields} and ConfigsForm refuses
	// keys it has never seen — dropping hidden fields entirely made those writes
	// silently no-ops. The value is still withheld: see below.
	Hidden bool `json:"hidden,omitempty"`
}

// connectorOpJSON is the per-operation read model for the detail page's
// operations table: identity, the destructive hint, and effective state.
type connectorOpJSON struct {
	Key                  string `json:"key"`
	Name                 string `json:"name"`
	Description          string `json:"description"`
	Destructive          bool   `json:"destructive"`
	ConfigOnly           bool   `json:"config_only"`
	Enabled              bool   `json:"enabled"`
	SystemDisabled       bool   `json:"system_disabled"`
	SystemDisabledReason string `json:"system_disabled_reason"`
	AdminOnly            bool   `json:"admin_only"`
	Category             string `json:"category"`
	// VisibleWhen is the op's config predicate (`field:a|b`); HiddenByConfig
	// is true when this row's config does not satisfy it, so the op never
	// reaches agents. The admin table still lists it, greyed.
	VisibleWhen    string `json:"visible_when,omitempty"`
	HiddenByConfig bool   `json:"hidden_by_config"`
}

// connectorCategoryJSON is the section header the operations table renders
// per category: a stable key plus its human-facing title and description.
type connectorCategoryJSON struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// connectorAccountJSON is the per-account read model for the detail page's
// Accounts section: identity + the per-account disabled-op list. The access
// token is never serialized.
type connectorAccountJSON struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"display_name"`
	WickUserID  string   `json:"wick_user_id"`
	DisabledOps []string `json:"disabled_ops"`
	CanManage   bool     `json:"can_manage"`
	// AuthError is set when the account's last call failed on auth: the
	// row shows "Reconnect needed" until a reconnect or a working call.
	AuthError   string     `json:"auth_error,omitempty"`
	AuthErrorAt *time.Time `json:"auth_error_at,omitempty"`
}

// connectorOAuthJSON mirrors the subset of Module.OAuth the SPA needs to
// render the access-policy SSO toggles + the Connect button. Nil on the
// wire when the connector has no OAuth support.
type connectorOAuthJSON struct {
	DisplayName string `json:"display_name"`
	StartURL    string `json:"start_url"`
	// SharedCredential is the row's effective "allow shared instance
	// credential" answer: may a call with no connected account of its own
	// run on the instance user_token / refresh_token.
	SharedCredential bool `json:"shared_credential"`
	// SharedCredentialStored is true when the instance still holds a value
	// in those slots — the policy section offers to clear it while off.
	// Only set for a caller who may manage the policy.
	SharedCredentialStored bool `json:"shared_credential_stored,omitempty"`
	// NeedsConnect is true when SSO is on, the shared credential is off and
	// the viewer has no connected account: every call they make fails until
	// they connect, so the page says so up front.
	NeedsConnect bool `json:"needs_connect"`
}

// connectorDetailJSON is the shape served at
// GET /manager/api/connectors/{key}/{id}: the row identity, the connector
// type metadata, the visible config fields, and the operations table.
type connectorDetailJSON struct {
	Key            string `json:"key"`
	Name           string `json:"name"`
	Icon           string `json:"icon"`
	ID             string `json:"id"`
	Label          string `json:"label"`
	Description    string `json:"description"`
	Disabled       bool   `json:"disabled"`
	RateLimitRPM   int    `json:"rate_limit_rpm"`
	HasHealthCheck bool   `json:"has_health_check"`
	CanConfigure   bool   `json:"can_configure"`
	IsAdmin        bool   `json:"is_admin"`
	// RequireAIDescription mirrors Meta.RequireAIDescription: when true the
	// per-instance AI description is mandatory (a blank one keeps the instance
	// needs_setup). The SPA uses it to force the AI description section on and
	// mark it required.
	RequireAIDescription bool `json:"require_ai_description"`
	// CanManagePolicy is true for an admin OR the instance owner — gates the
	// Access policy + session-config sections (more than can_configure, which
	// also covers AllowOthersConfigure users who must NOT edit the policy).
	CanManagePolicy bool                    `json:"can_manage_policy"`
	Fields          []configFieldJSON       `json:"fields"`
	Operations      []connectorOpJSON       `json:"operations"`
	Categories      []connectorCategoryJSON `json:"categories"`
	Accounts        []connectorAccountJSON  `json:"accounts"`
	OAuth           *connectorOAuthJSON     `json:"oauth"`
	// Access policy (admin-controlled). Surfaced so the SPA can render
	// the toggles + decide whether the Connect button is offered.
	EnableSSO             bool `json:"enable_sso"`
	MultiAccount          bool `json:"multi_account"`
	AllowOthersConnectSSO bool `json:"allow_others_connect_sso"`
	AllowOthersConfigure  bool `json:"allow_others_configure"`
	// AllowOthersSeeAccounts: when false (default) the Accounts list below
	// only carries the caller's own connected account — accounts are private
	// to whoever connected them.
	AllowOthersSeeAccounts bool `json:"allow_others_see_accounts"`
	// Session config: capability is module-level, allowed is per-instance.
	SessionConfigCapable bool `json:"session_config_capable"`
	SessionConfigAllowed bool `json:"session_config_allowed"`
	// HiddenForMe: the caller hid this instance for themselves.
	HiddenForMe bool `json:"hidden_for_me,omitempty"`
}

// apiConnectorRows serves GET /manager/api/connectors/{key}: the connector
// type metadata plus the caller's manageable instance rows. Visibility +
// access reuse visibleRowsForKey, identical to connectorListPage.
func (h *Handler) apiConnectorRows(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	key := r.PathValue("key")

	mod, ok := h.connectors.Module(key)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown connector"})
		return
	}
	// Same gate the catalogue applies: system connectors are wick's own
	// maintenance surface, and a type-disabled one is declared unavailable.
	// Enforced here too, not just in the listing — a key is guessable, so a
	// hidden card must not mean a reachable endpoint. Reported as "not found"
	// so the response doesn't confirm the key exists.
	if !isConnectorVisibleTo(mod, user, h.connectors.DisabledTypeKeys()) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown connector"})
		return
	}
	if !h.typeVisibleTo(r, user, key) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown connector"})
		return
	}

	rows, err := h.visibleRowsForKey(r, user, key)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	tagsByRow, privateByRow := h.resolveRowTags(ctx, rows)
	// Resolved once: every row on this page is checked against the same
	// caller, and account visibility reads these tags per row.
	callerTags := h.userFilterTagIDs(ctx, user)
	var hiddenSet map[string]bool
	if user != nil {
		hiddenSet = user.Metadata.HiddenConnectorSet()
	}

	customInfo := h.customDefInfo(ctx, key, user)
	defID := ""
	if customInfo != nil {
		defID = customInfo.DefID
	}
	mcp, mcpStatus := h.mcpConnectorInfo(ctx, key)
	out := connectorListJSON{
		Key:          mod.Meta.Key,
		Name:         mod.Meta.Name,
		Description:  mod.Meta.Description,
		Icon:         mod.Meta.Icon,
		Fixed:        mod.Meta.Fixed,
		OpCount:      visibleOpCount(mod),
		Custom:       customInfo != nil,
		DefID:        defID,
		MCP:          mcp,
		MCPStatus:    mcpStatus,
		NeedsReload:  h.connectorNeedsReload(ctx, key),
		DisabledType: !h.connectors.TypeEnabled(key),
		Visibility:   visibilityLabel(h.connectors.TypeVisibleTo(ctx, key, "", false)),
		CanShare:     h.canShareType(ctx, mod, user),
		Rows:         make([]connectorRowJSON, 0, len(rows)),
	}
	for _, row := range rows {
		rowJSON := connectorRowJSON{
			ID:           row.ID,
			Label:        row.Label,
			Disabled:     row.Disabled,
			Status:       h.connectors.Status(row),
			RateLimitRPM: row.RateLimitRPM,
			Tags:         tagsByRow[row.ID],
			Private:      privateByRow[row.ID],
			CanConfigure: h.canConfigureRow(user, &row),
			EnableSSO:    row.EnableSSO,
			MultiAccount: row.MultiAccount,
			HiddenForMe:  hiddenSet[row.ID],
		}
		if mod.OAuth != nil {
			rowJSON.OAuth = h.rowOAuthJSON(mod, row, user)
			rowJSON.Accounts = h.rowAccountsJSON(ctx, row, user, callerTags)
			h.fillSharedCredentialJSON(ctx, rowJSON.OAuth, row, user, rowJSON.Accounts)
		}
		rowJSON.MCPAuth = h.rowMCPAuthJSON(ctx, key, row, user)
		out.Rows = append(out.Rows, rowJSON)
	}
	writeJSON(w, http.StatusOK, out)
}

// apiConnectorDetail serves GET /manager/api/connectors/{key}/{id}: the
// per-row admin read model. Reuses RowConfigs (schema overlaid with stored
// values) and OperationStatesFull, identical to connectorDetailPage. Hidden
// configs (machine-managed OAuth tokens, values an html widget owns) are
// flagged rather than dropped — see configFieldJSON.Hidden — and both their
// values and secrets' are blanked before serialization.
func (h *Handler) apiConnectorDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	key := r.PathValue("key")
	id := r.PathValue("id")

	mod, ok := h.connectors.Module(key)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown connector"})
		return
	}
	row, err := h.connectors.Get(ctx, id)
	if err != nil || row.Key != key {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "connector not found"})
		return
	}
	if !h.canSeeRow(r, user, row.ID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "connector not found"})
		return
	}

	cfgs := h.connectors.RowConfigs(*row)
	fields := make([]configFieldJSON, 0, len(cfgs))
	for _, cfg := range cfgs {
		f := configFieldJSON{
			Hidden:      cfg.Hidden,
			Key:         cfg.Key,
			Type:        cfg.Type,
			Value:       cfg.Value,
			Options:     cfg.Options,
			Required:    cfg.Required,
			IsSecret:    cfg.IsSecret,
			HasValue:    cfg.Value != "",
			Description: descJSON(cfg.Description),
			VisibleWhen: cfg.VisibleWhen,
			Group:       cfg.Group,
			ColOptions:  cfg.ColOptions,
			EnvOverride: cfg.EnvOverride,
		}
		// A hidden field's value is withheld like a secret's: nothing renders it, and
		// the widget that owns it reads config server-side. has_value still travels,
		// so a required-but-hidden field is not counted missing.
		if cfg.IsSecret || cfg.Hidden {
			f.Value = ""
		}
		fields = append(fields, f)
	}

	states, _ := h.connectors.OperationStatesFull(ctx, row.ID, row.Key)
	ops := make([]connectorOpJSON, 0)
	for _, cat := range mod.Operations {
		for _, op := range cat.Ops {
			st := states[op.Key]
			// ConfigOnly ops back a config-form widget (e.g. the datasource
			// picker). They stay visible in the admin table (admins can still
			// Test them) but the UI flags them "Config only" and hides the
			// enable toggle — they're not agent tools and never reach wick_get.
			ops = append(ops, connectorOpJSON{
				Key:                  op.Key,
				Name:                 op.Name,
				Description:          op.Description,
				Destructive:          op.Destructive,
				ConfigOnly:           op.ConfigOnly,
				Enabled:              st.Enabled,
				SystemDisabled:       st.SystemDisabled,
				SystemDisabledReason: st.SystemDisabledReason,
				AdminOnly:            st.AdminOnly,
				Category:             cat.Title,
				VisibleWhen:          op.VisibleWhen,
				HiddenByConfig:       st.HiddenByConfig,
			})
		}
	}
	categories := buildCategoryJSON(mod)

	isAdmin := user != nil && user.IsAdmin()
	canConfigure := h.canConfigureRow(user, row)
	canManagePolicy := h.canManageAccessPolicy(user, row)

	accounts := h.rowAccountsJSON(ctx, *row, user, h.userFilterTagIDs(ctx, user))

	var oauthJSON *connectorOAuthJSON
	if mod.OAuth != nil {
		oauthJSON = h.rowOAuthJSON(mod, *row, user)
		h.fillSharedCredentialJSON(ctx, oauthJSON, *row, user, accounts)
	}

	writeJSON(w, http.StatusOK, connectorDetailJSON{
		Key:                    mod.Meta.Key,
		Name:                   mod.Meta.Name,
		Icon:                   mod.Meta.Icon,
		ID:                     row.ID,
		Label:                  row.Label,
		Description:            row.Description,
		Disabled:               row.Disabled,
		RateLimitRPM:           row.RateLimitRPM,
		HasHealthCheck:         mod.HealthCheck != nil,
		CanConfigure:           canConfigure,
		IsAdmin:                isAdmin,
		RequireAIDescription:   mod.Meta.RequireAIDescription,
		CanManagePolicy:        canManagePolicy,
		Fields:                 fields,
		Operations:             ops,
		Categories:             categories,
		Accounts:               accounts,
		OAuth:                  oauthJSON,
		EnableSSO:              row.EnableSSO,
		MultiAccount:           row.MultiAccount,
		AllowOthersConnectSSO:  row.AllowOthersConnectSSO,
		AllowOthersConfigure:   row.AllowOthersConfigure,
		AllowOthersSeeAccounts: row.AllowOthersSeeAccounts,
		SessionConfigCapable:   mod.AllowSessionConfig,
		SessionConfigAllowed:   row.AllowSessionConfig,
		HiddenForMe:            user != nil && user.Metadata.IsConnectorHidden(row.ID),
	})
}

// buildCategoryJSON projects the section headers the detail page renders,
// one per titled category that has at least one operation, in declaration
// order. mod.Operations is the canonical []connector.Category; an op row's
// Category field equals its section Title, which the UI keys its grouping
// off (so the JSON key doubles as the title). Untitled categories carry the
// ungrouped ops and are omitted here — the UI renders those without a header.
func buildCategoryJSON(mod connector.Module) []connectorCategoryJSON {
	out := make([]connectorCategoryJSON, 0, len(mod.Operations))
	for _, c := range mod.Operations {
		if c.Title == "" || len(c.Ops) == 0 {
			continue
		}
		out = append(out, connectorCategoryJSON{Key: c.Title, Title: c.Title, Description: c.Description})
	}
	return out
}

// visibleOpCount counts a module's operations that are real agent tools —
// ConfigOnly helpers (config-form pickers) are excluded, so the top-level
// "Operations N" badge reflects the tool count, not the config plumbing. The
// ops themselves still render in the table (flagged "Config only").
func visibleOpCount(mod connector.Module) int {
	n := 0
	for _, c := range mod.Operations {
		for _, op := range c.Ops {
			if !op.ConfigOnly {
				n++
			}
		}
	}
	return n
}

// rowAccountsJSON projects a row's connected OAuth accounts into the read
// model shared by the list + detail pages. CanManage is true for the row's
// configurer or the account's own user.
func (h *Handler) rowAccountsJSON(ctx context.Context, row entity.Connector, user *entity.User, callerTags []string) []connectorAccountJSON {
	canConfigure := h.canConfigureRow(user, &row)
	accounts := make([]connectorAccountJSON, 0)
	for _, acc := range h.visibleAccountsForRow(ctx, row, user, callerTags) {
		accounts = append(accounts, connectorAccountJSON{
			ID:          acc.ID,
			DisplayName: acc.DisplayName,
			WickUserID:  acc.WickUserID,
			DisabledOps: accountDisabledOpKeys(&acc),
			CanManage:   canConfigure || (user != nil && acc.WickUserID == user.ID),
			AuthError:   acc.AuthError,
			AuthErrorAt: acc.AuthErrorAt,
		})
	}
	return accounts
}

// rowOAuthJSON builds the OAuth read model for a row. The caller guarantees
// mod.OAuth != nil. StartURL — the Connect target — is only populated when
// SSO is enabled, the caller may connect, and client_id is configured; an
// empty StartURL means "no Connect button" (shared gate, list + detail).
func (h *Handler) rowOAuthJSON(mod connector.Module, row entity.Connector, user *entity.User) *connectorOAuthJSON {
	out := &connectorOAuthJSON{DisplayName: mod.OAuth.DisplayName}
	if row.EnableSSO && h.canConnectSSO(user, &row) {
		// oauth MCP connectors keep their client material on the server
		// row (discovery / dynamic registration), not in a client_id config.
		if _, isMCP := h.customMCPOAuthServer(context.Background(), mod.Meta.Key); isMCP {
			out.StartURL = "/manager/connectors/" + mod.Meta.Key + "/oauth/start?connector_id=" + row.ID
		} else if strings.TrimSpace(h.connectors.LoadConfigs(row)["client_id"]) != "" {
			out.StartURL = "/manager/connectors/" + mod.Meta.Key + "/oauth/start?connector_id=" + row.ID
		}
	}
	return out
}

// fillSharedCredentialJSON sets the shared-credential policy and the
// viewer's "connect needed" state on a row's OAuth read model. accounts is
// the visible list already built for the row; the viewer's own accounts are
// always in it.
func (h *Handler) fillSharedCredentialJSON(ctx context.Context, out *connectorOAuthJSON, row entity.Connector, user *entity.User, accounts []connectorAccountJSON) {
	out.SharedCredential = h.sharedCredentialAllowed(ctx, row)
	if h.canManageAccessPolicy(user, &row) {
		out.SharedCredentialStored = h.connectors.SharedCredentialStored(row)
	}
	if !row.EnableSSO || out.SharedCredential || user == nil {
		return
	}
	for _, acc := range accounts {
		if acc.WickUserID == user.ID {
			return
		}
	}
	out.NeedsConnect = true
}

// sharedCredentialAllowed is the row's effective shared-credential policy.
// A lookup error reads as "off": the safe answer for both the callback that
// would otherwise write the slot and the notice that asks for a connect.
func (h *Handler) sharedCredentialAllowed(ctx context.Context, row entity.Connector) bool {
	ok, err := h.connectors.SharedCredentialAllowed(ctx, row)
	return err == nil && ok
}

// rowMCPAuthJSON builds the per-instance MCP login state, or nil when the
// row needs no per-instance login: non-custom keys, non-MCP defs, and MCP
// servers whose auth scheme is not "oauth" (a bearer/header/none server
// authenticates identically for every row, so there is nothing to connect).
//
// The oauth scheme is the case that matters: instances share only the
// server URL and connector name, each holding its own token in its own
// config rows, so the button belongs here rather than on the connector.
func (h *Handler) rowMCPAuthJSON(ctx context.Context, key string, row entity.Connector, user *entity.User) *connectorMCPAuthJSON {
	if h.custom == nil {
		return nil
	}
	defID, ok := h.custom.DefIDForKey(key)
	if !ok {
		return nil
	}
	def, err := h.custom.Store().GetDef(ctx, defID)
	if err != nil || def == nil {
		return nil
	}
	serverID := customconn.ServerIDForDef(def)
	if serverID == "" {
		return nil
	}
	srv, err := h.custom.Store().GetServer(ctx, serverID)
	if err != nil || srv == nil {
		return nil
	}
	if (srv.AuthScheme == "oauth" || srv.AuthScheme == "bearer" || srv.AuthScheme == "custom_header") && h.custom.InstancePerUser(row) {
		out := h.rowMCPPerUserJSON(ctx, key, row, user)
		if srv.AuthScheme != "oauth" {
			out.TokenFields = customconn.UserTokenFields(srv)
			if out.ConnectMineURL != "" {
				out.ConnectTokenURL = "/manager/api/connectors/" + key + "/" + row.ID + "/my-token"
			}
			out.ConnectMineURL = ""
		}
		return out
	}
	if srv.AuthScheme != "oauth" {
		return nil
	}
	cfgs := h.connectors.LoadConfigs(row)
	out := &connectorMCPAuthJSON{
		Connected: strings.TrimSpace(cfgs["oauth_access_token"]) != "",
		Account:   strings.TrimSpace(cfgs["oauth_account"]),
		AuthError: strings.TrimSpace(cfgs["oauth_auth_error"]),
	}
	// A token past its expiry with no refresh token left is dead: it still
	// looks connected but every call 401s. Surface it so the row can warn
	// before the next call fails. With a refresh token present the renewal
	// happens transparently, so that is NOT flagged.
	if out.Connected && strings.TrimSpace(cfgs["oauth_refresh_token"]) == "" {
		if exp := strings.TrimSpace(cfgs["oauth_expires_at"]); exp != "" {
			if t, perr := time.Parse(time.RFC3339, exp); perr == nil && time.Now().After(t) {
				out.Expired = true
			}
		}
	}
	// Attaching an account configures the row — same gate the POST enforces.
	if h.canConfigureRow(user, &row) {
		out.StartURL = "/manager/connectors/custom/mcp-servers/connect?instance_id=" + row.ID
		out.TestURL = "/manager/api/connectors/" + row.Key + "/" + row.ID + "/test-auth"
	}
	return out
}

// accountsForRow lists a row's connected accounts, swallowing the (rare)
// repo error into an empty slice so the detail read stays best-effort —
// account management has its own endpoints that surface failures.
func (h *Handler) accountsForRow(ctx context.Context, rowID string) []entity.ConnectorAccount {
	accs, err := h.connectors.ListAccounts(ctx, rowID)
	if err != nil {
		return nil
	}
	return accs
}

// visibleAccountsForRow narrows accountsForRow to the accounts the caller may
// see: their own plus any shared with a tag they carry, unless they
// administer the instance or the row opted into the shared pool.
func (h *Handler) visibleAccountsForRow(ctx context.Context, row entity.Connector, user *entity.User, callerTags []string) []entity.ConnectorAccount {
	accs, err := h.connectors.ListAccountsVisibleTo(ctx, row, h.accountCaller(user, row, callerTags))
	if err != nil {
		return nil
	}
	return accs
}

// accountCaller packs the identity the connectors service checks accounts
// against: who is asking, which filter tags they carry, and whether they
// administer this instance. callerTags is resolved once per request by the
// handler — a list page renders many rows and the caller's tags do not
// change between them.
func (h *Handler) accountCaller(user *entity.User, row entity.Connector, callerTags []string) connectors.AccountAccess {
	// Built by the service, not here: Execute decides with the same call, so
	// a dropdown can no longer offer an account the next click is refused.
	// That mismatch was the bug — the list and the gate each computed their
	// own idea of "privileged".
	return h.connectors.AccountAccessFor(row, userID(user), user != nil && user.IsAdmin(), callerTags)
}

// canSeeAllAccounts reports whether the caller administers this instance —
// its owner, or an admin while admin_see_all_connectors is on — and
// therefore sees every connected account on it regardless of the
// AllowOthersSeeAccounts policy.
//
// The knob matters here: with it off an admin is scoped like anyone else, so
// "I am an admin" no longer means "I may run as your Slack account". Owning
// the instance still does.
//
// Ownership here is the CREATOR of the row (connectors.OwnsConnector), not the
// "owner:{rowID}" tag ownsConnectorRow also accepts. The tag is a grant an
// admin can hand out for configuring a row; treating it as "sees every
// connected account" let a configure-grant read the whole account pool. It is
// also what Service.Execute enforces at dispatch — so listing by the same rule
// keeps the UI from offering accounts the caller would be refused on.
func (h *Handler) canSeeAllAccounts(user *entity.User, row entity.Connector) bool {
	if user == nil {
		return false
	}
	if connectors.OwnsConnector(row, user.ID) {
		return true
	}
	return user.IsAdmin() && h.connectors.AdminSeesAllConnectors()
}

// accountVisible reports whether the caller may see one connected account —
// and so whether they may act on it at all. An account they cannot see is
// reported as "not found" by the account endpoints, matching the listing.
func (h *Handler) accountVisible(ctx context.Context, user *entity.User, row entity.Connector, acc entity.ConnectorAccount) bool {
	tagIDs, err := h.connectors.AccountTagIDs(ctx, []entity.ConnectorAccount{acc})
	if err != nil {
		return false
	}
	return connectors.AccountVisibleTo(row, acc, tagIDs[acc.ID], h.accountCaller(user, row, h.userFilterTagIDs(ctx, user)))
}

// accountDisabledOpKeys returns the sorted op keys this account forces OFF,
// for the JSON projection's disabled_ops array. Keys the account forces ON
// are deliberately absent: the field has always meant "off here", and a
// forced-on key is the opposite of that.
func accountDisabledOpKeys(acc *entity.ConnectorAccount) []string {
	m := connectors.AccountOpOverrides(acc)
	out := make([]string, 0, len(m))
	for k, forcedOn := range m {
		if !forcedOn {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// apiCreateConnectorRow serves POST /manager/api/connectors/{key}/new. It
// reuses createConnectorRow's service calls (Create + owner-tag seeding)
// and returns the new row ID as JSON instead of redirecting.
func (h *Handler) apiCreateConnectorRow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	key := r.PathValue("key")

	mod, ok := h.connectors.Module(key)
	if !ok || !h.typeVisibleTo(r, user, key) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown connector"})
		return
	}
	row, err := h.connectors.Create(ctx, key, mod.Meta.Name+" (new)", map[string]string{}, userID(user))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if h.tags != nil && user != nil {
		// Seed the owner tag so the creator can see + manage this row.
		// Admins are included — see connectors_api_admin.go for why.
		// Visibility reads tag IDs live from the DB per request (see
		// Handler.userFilterTagIDs), so the new tag takes effect on the very
		// next request — no session-cookie re-issue needed.
		_ = h.tags.CreateOwnerTag(ctx, row.ID, user.ID)
	}
	if h.custom != nil {
		h.custom.EnsureTagsForKey(ctx, key)
		h.custom.SeedNewInstance(ctx, key, row.ID)
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": row.ID})
}

// apiSetConnectorLabel serves POST /manager/api/connectors/{key}/{id}/label.
// Body: {"label":"..."}. Reuses the same permission gate + Update path as
// the templ setConnectorLabel handler.
func (h *Handler) apiSetConnectorLabel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	row, errResp, ok := h.loadConfigurableRow(r, user)
	if !ok {
		writeJSON(w, errResp.status, map[string]string{"error": errResp.msg})
		return
	}
	var body struct {
		Label string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body: " + err.Error()})
		return
	}
	label := strings.TrimSpace(body.Label)
	if label == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "label is required"})
		return
	}
	stored := h.connectors.LoadConfigs(*row)
	if err := h.connectors.Update(ctx, row.ID, label, stored, row.Disabled); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"label": label})
}

// apiSetConnectorDescription serves
// POST /manager/api/connectors/{key}/{id}/description. Body:
// {"description":"..."}. Saves the per-instance AI-facing description (appended
// to the module description in wick_list/wick_get). Empty clears it.
func (h *Handler) apiSetConnectorDescription(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	row, errResp, ok := h.loadConfigurableRow(r, user)
	if !ok {
		writeJSON(w, errResp.status, map[string]string{"error": errResp.msg})
		return
	}
	var body struct {
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body: " + err.Error()})
		return
	}
	desc := strings.TrimSpace(body.Description)
	if err := h.connectors.SetDescription(ctx, row.ID, desc); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"description": desc})
}

// apiSetConnectorConfig serves
// POST /manager/api/connectors/{key}/{id}/configs/{configKey}. Body:
// {"value":"..."}. Mirrors setConnectorConfig: gates secret fields behind
// canConfigureSecretField, then persists via Update.
func (h *Handler) apiSetConnectorConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	configKey := r.PathValue("configKey")
	row, errResp, ok := h.loadConfigurableRow(r, user)
	if !ok {
		writeJSON(w, errResp.status, map[string]string{"error": errResp.msg})
		return
	}
	for _, cfg := range h.connectors.RowConfigs(*row) {
		if cfg.Key == configKey && cfg.IsSecret {
			if !h.canConfigureSecretField(user, row) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "secret fields require admin or connector owner"})
				return
			}
			break
		}
	}
	var body struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body: " + err.Error()})
		return
	}
	stored := h.connectors.LoadConfigs(*row)
	stored[configKey] = body.Value
	if err := h.connectors.Update(ctx, row.ID, row.Label, stored, row.Disabled); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

// apiClearConnectorConfig serves
// DELETE /manager/api/connectors/{key}/{id}/configs/{configKey}. Empties a
// stored value — the save endpoint treats a blank secret as "keep", so this
// is how a stored secret is removed. Same gate as apiSetConnectorConfig;
// required, locked and env-overridden fields are refused with 400.
func (h *Handler) apiClearConnectorConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	configKey := r.PathValue("configKey")
	row, errResp, ok := h.loadConfigurableRow(r, user)
	if !ok {
		writeJSON(w, errResp.status, map[string]string{"error": errResp.msg})
		return
	}
	for _, cfg := range h.connectors.RowConfigs(*row) {
		if cfg.Key == configKey && cfg.IsSecret {
			if !h.canConfigureSecretField(user, row) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "secret fields require admin or connector owner"})
				return
			}
			break
		}
	}
	if err := h.connectors.ClearConfig(ctx, row.ID, configKey); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

// apiToggleConnectorDisabled serves
// POST /manager/api/connectors/{key}/{id}/disable. Flips the row off-switch
// and returns the new state. Mirrors toggleConnectorDisabled.
func (h *Handler) apiToggleConnectorDisabled(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	// Turning an instance off is configuring it: seeing a row shared with
	// you never meant you could switch it off for everybody else.
	row, errResp, ok := h.loadConfigurableRow(r, user)
	if !ok {
		writeJSON(w, errResp.status, map[string]string{"error": errResp.msg})
		return
	}
	if err := h.connectors.SetDisabled(ctx, row.ID, !row.Disabled); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"disabled": !row.Disabled})
}

// apiSetConnectorTypeDisabled serves
// POST /manager/api/connectors/{key}/type-disable and /type-enable. It flips
// the connector-TYPE off-switch (admin-only): a disabled type vanishes from
// the LLM surface (every instance + operation) while the manager UI keeps
// listing it with a "Disabled" badge so it can be re-enabled. Distinct from
// the per-row {id}/disable flag. Returns a closure so one handler body serves
// both routes.
func (h *Handler) apiSetConnectorTypeDisabled(disabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		if _, ok := h.connectors.Module(key); !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown connector"})
			return
		}
		if err := h.connectors.SetTypeEnabled(key, !disabled); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"disabled_type": disabled})
	}
}

// apiDeleteConnectorRow serves
// POST /manager/api/connectors/{key}/{id}/delete. Reuses deleteConnector's
// gate + service calls (Delete + owner-tag cleanup).
// apiSetConnectorHidden serves POST /manager/api/connectors/{key}/{id}/hide
// with body {"hidden":bool}: hide or unhide one instance for the caller only.
// Hiding needs a row the caller can see (404 otherwise, so the id is not
// confirmed); unhiding skips that check so a deleted or no-longer-shared id
// can still be cleared. Idempotent, unlike the /disable toggle, so a double
// click cannot flip it back. Responds {"hidden":bool,"hidden_ids":[…]}; the
// SPA takes hidden_ids as the new state.
func (h *Handler) apiSetConnectorHidden(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	if h.users == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "user service unavailable"})
		return
	}
	if user == nil || user.ID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "login required"})
		return
	}
	id := r.PathValue("id")
	// Instances only: an account id (row/account) or a session workspace
	// connector (sw_…) never matches a listed instance, so storing one would
	// only waste a slot.
	if id == "" || strings.Contains(id, "/") || strings.HasPrefix(id, "sw_") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "only connector instances can be hidden"})
		return
	}
	var body struct {
		Hidden *bool `json:"hidden"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Hidden == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `body must be {"hidden":true|false}`})
		return
	}
	hidden := *body.Hidden
	if hidden {
		if _, errResp, ok := h.loadVisibleRow(r, user); !ok {
			writeJSON(w, errResp.status, map[string]string{"error": errResp.msg})
			return
		}
	}
	exists := func(cid string) bool {
		_, err := h.connectors.Get(ctx, cid)
		return err == nil
	}
	ids, err := h.users.SetConnectorHidden(ctx, user.ID, id, hidden, exists)
	if errors.Is(err, login.ErrHiddenLimit) {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": fmt.Sprintf("hide limit reached (%d): unhide some first", entity.MaxHiddenConnectors),
		})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if ids == nil {
		ids = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hidden": hidden, "hidden_ids": ids})
}

func (h *Handler) apiDeleteConnectorRow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	row, errResp, ok := h.loadConfigurableRow(r, user)
	if !ok {
		writeJSON(w, errResp.status, map[string]string{"error": errResp.msg})
		return
	}
	if err := h.connectors.Delete(ctx, row.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if h.tags != nil {
		_ = h.tags.DeleteOwnerTag(ctx, row.ID)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// rowErr bundles an HTTP status + message for the small row-loading
// helpers below so each API handler can fail uniformly.
type rowErr struct {
	status int
	msg    string
}

// loadVisibleRow resolves the {key}/{id} path values to a row the caller is
// allowed to see (manage), returning a structured error otherwise. It does
// NOT check write permission — use loadConfigurableRow for mutations.
func (h *Handler) loadVisibleRow(r *http.Request, user *entity.User) (*entity.Connector, rowErr, bool) {
	ctx := r.Context()
	key := r.PathValue("key")
	id := r.PathValue("id")
	row, err := h.connectors.Get(ctx, id)
	if err != nil || row.Key != key || !h.canSeeRow(r, user, row.ID) {
		return nil, rowErr{http.StatusNotFound, "connector not found"}, false
	}
	return row, rowErr{}, true
}

// loadConfigurableRow extends loadVisibleRow with the write gate
// (canConfigureRow), used by every mutating API handler.
func (h *Handler) loadConfigurableRow(r *http.Request, user *entity.User) (*entity.Connector, rowErr, bool) {
	row, errResp, ok := h.loadVisibleRow(r, user)
	if !ok {
		return nil, errResp, false
	}
	if !h.canConfigureRow(user, row) {
		return nil, rowErr{http.StatusForbidden, "not allowed"}, false
	}
	return row, rowErr{}, true
}

// descJSON expands the two-character `\n` escape carried in wick:"desc=…"
// tags into real newlines, matching the templ descText helper so the SPA
// renders multi-line descriptions identically.
func descJSON(s string) string {
	return strings.ReplaceAll(s, `\n`, "\n")
}

// rowMCPPerUserJSON is rowMCPAuthJSON for a per-user (SSO) instance. The
// instance itself holds no credential, so it is never "not connected":
// the state is how many accounts the viewer may see plus whether the
// viewer connected their own.
func (h *Handler) rowMCPPerUserJSON(ctx context.Context, key string, row entity.Connector, user *entity.User) *connectorMCPAuthJSON {
	out := &connectorMCPAuthJSON{PerUser: true}
	var uid string
	var isAdmin bool
	if user != nil {
		uid, isAdmin = user.ID, user.IsAdmin()
	}
	caller := h.connectors.AccountAccessFor(row, uid, isAdmin, h.userFilterTagIDs(ctx, user))
	if accs, err := h.connectors.ListAccountsVisibleTo(ctx, row, caller); err == nil {
		out.AccountCount = len(accs)
		for _, a := range accs {
			if uid != "" && a.WickUserID == uid {
				out.MineConnected = true
				if out.Account == "" {
					out.Account = a.DisplayName
				}
			}
		}
	}
	out.Connected = out.MineConnected
	if h.canConnectSSO(user, &row) {
		out.ConnectMineURL = "/manager/connectors/" + key + "/oauth/start?connector_id=" + row.ID
	}
	return out
}

// customMCPOAuthServer returns the MCP server row when key is a custom
// MCP connector whose server uses the oauth scheme.
func (h *Handler) customMCPOAuthServer(ctx context.Context, key string) (*entity.CustomConnectorMCPServer, bool) {
	if h.custom == nil {
		return nil, false
	}
	defID, ok := h.custom.DefIDForKey(key)
	if !ok {
		return nil, false
	}
	def, err := h.custom.Store().GetDef(ctx, defID)
	if err != nil || def == nil {
		return nil, false
	}
	serverID := customconn.ServerIDForDef(def)
	if serverID == "" {
		return nil, false
	}
	srv, err := h.custom.Store().GetServer(ctx, serverID)
	if err != nil || srv == nil || srv.AuthScheme != "oauth" {
		return nil, false
	}
	return srv, true
}
