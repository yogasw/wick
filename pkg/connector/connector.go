// Package connector defines the public contract every connector module
// must satisfy. Connectors are the third class of wick module — sibling
// to Tools (human, web UI) and Jobs (scheduler, background) — built
// specifically to be consumed by LLM clients via MCP.
//
// One connector definition is a Go module that wraps a single external
// API. A definition exposes one shared credential set (URL, token, ...)
// and N Operations — small, named actions an LLM can invoke. Each
// operation has its own input schema and Execute function.
//
// At runtime an admin or user creates N instances of a definition
// through the web UI; each instance carries its own credential values
// and tag-based access control. Per instance, every operation can be
// toggled on or off, so admins can disable destructive or unverified
// operations without giving up the rest of the connector.
//
// Connectors are not surfaced to MCP clients as N×M static tools. The
// MCP layer exposes a fixed three-tool meta surface (wick_list /
// wick_search / wick_execute), and the LLM discovers individual
// (instance, operation) pairs at runtime via wick_list. Each pair is
// addressed by an opaque tool_id of the form "conn:{connector_id}/
// {op_key}", which wick_execute resolves back to a single ExecuteFunc
// call. Adding or removing instances therefore never changes the
// client's cached tool list — no manual "Refresh tool list" needed.
//
// A typical downstream registration looks like:
//
//	package main
//
//	import (
//	    "github.com/yogasw/wick/app"
//	    "myproject/connectors/loki"
//	)
//
//	func main() {
//	    app.RegisterConnector(loki.Meta(), loki.Creds{}, loki.Operations())
//	    app.Run()
//	}
//
// Wick reflects the typed Creds struct and each operation's typed Input
// struct into entity.Configs rows (via `wick:"..."` tags), so both the
// admin form for a new instance and the per-operation MCP JSON Schema
// can be auto-generated.
package connector

import (
	"context"
	"net/http"

	"github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/wickdocs"
)

// Meta is the static metadata for a connector definition. Key must be
// a unique slug across every connector; entity.Connector.Key references
// it (one Meta.Key, many entity rows for multi-instance setups).
//
// Description is shown to the admin in the manager UI. The LLM never
// sees it directly — it only reads per-operation Description fields
// surfaced through wick_list / wick_search.
type Meta struct {
	Key         string
	Name        string
	Description string
	Icon        string
	// Fixed marks this connector as single-instance. Wick auto-seeds one
	// row on first boot, the admin UI hides the "Add new instance"
	// button, and connectors.Repo.Create rejects a second insert with
	// ErrFixedInstanceViolation. Useful when the connector wraps a
	// single in-process resource (e.g. wickmanager) or an external
	// service that can only have one configuration.
	//
	// Default false = many instances allowed (existing behaviour).
	//
	// Fixed is also the only case wick auto-seeds an instance row: the
	// admin UI hides "+ New row" for fixed modules, so the single row
	// must exist up front. Every other connector starts with zero rows
	// — instances are created explicitly via "+ New row" and deleting
	// the last one does not bring it back on restart.
	Fixed bool
	// LiveCatalog marks modules whose operation set mirrors an external
	// live source (custom MCP connectors): zero operations may just
	// mean "not synced yet", not "nothing to offer". wick_list runs the
	// lazy catalog refresh before deciding to hide such a connector.
	LiveCatalog bool
	// RequireAIDescription makes the per-instance AI description
	// (entity.Connector.Description — the free-text guidance an admin
	// writes for the LLM) mandatory: an instance whose description is
	// blank reports as "needs_setup" exactly like a missing required
	// config field, so it shows as unfinished in the admin UI and is
	// treated as not-ready everywhere Status is consulted.
	//
	// Use it for connectors where an undocumented instance is a
	// liability — e.g. notion_unofficial authenticates with a personal
	// session token, so every instance must record who may use it and
	// what for before it is considered set up.
	//
	// Default false = description stays optional (existing behaviour).
	RequireAIDescription bool
	// DefaultTags is the list of tags wick auto-attaches to each newly
	// seeded row for this connector at boot. Tags are reused across
	// connectors via the central tags package; admins can add or remove
	// links from the admin UI without redeploy. Existing rows are
	// untouched on subsequent boots — admin unlinks survive restarts.
	//
	// Convention: every connector should set at least `tags.Connector`
	// so the home page groups it under "Connector". Add module-specific
	// tags (e.g. `tags.System` for built-in maintenance connectors) on
	// top of that.
	DefaultTags []entity.DefaultTag
}

// ExecuteFunc is the per-operation handler signature. It receives a
// *Ctx carrying the resolved per-instance credential map, the per-call
// input arguments from the LLM, and a configured *http.Client. The
// returned value is JSON-marshaled into the MCP tools/call result —
// return a typed struct or slice for a stable, ramping shape rather
// than the raw upstream payload.
type ExecuteFunc func(c *Ctx) (any, error)

// Operation is one named action exposed by a connector definition. A
// single connector can carry many operations: a "github" connector
// might have list_repos, create_issue, list_issues, add_comment.
//
// Description is the load-bearing field for the LLM — it is shown
// verbatim in the wick_list / wick_search payload and is the primary
// signal the model uses to decide whether to call this op. Use action
// verbs and be specific ("List repositories visible to the
// authenticated user", not "list").
//
// Destructive marks operations that mutate state in a way that is
// hard or impossible to undo (delete, force-push, send message, post
// comment). Wick uses this hint to default the per-instance toggle to
// off so admins must explicitly opt in, and to surface a warning chip
// in the admin UI.
type Operation struct {
	Key         string
	Name        string
	Description string
	Input       []entity.Config
	Execute     ExecuteFunc `json:"-"`
	Destructive bool
	// ReadOnly marks an op that only reads: it changes nothing anywhere, so
	// running it twice is harmless. MCP advertises it with readOnlyHint and
	// idempotentHint, which lets a client run it without asking. Leave it
	// false when unsure — an op that queues work, hands over a result once,
	// or notifies someone is NOT read-only even though it destroys nothing.
	// Mutually exclusive with Destructive (ValidateModule rejects both).
	ReadOnly bool
	// ConfigOnly marks an operation that exists only to back a config-form
	// widget (e.g. an `html=<op>` datasource/browser picker) — NOT a tool the
	// LLM should ever call. Such an op is hidden from the entire MCP surface
	// (wick_list counts, wick_search, wick_get) yet stays runnable from the
	// manager's config UI via the /test path, so the widget can still fetch
	// its data. Use it for read-only "list options for a picker" helpers.
	ConfigOnly bool
	// VisibleWhen gates the op on the instance's own config, using the same
	// "<field>:<a|b|c>" grammar as the config `visible_when=` tag (evaluated
	// by entity.VisibleWhenMatches). When the instance's value for <field>
	// (its default when unsaved) is not one of the listed values, the op is
	// hidden from the agent surface (MCP, host API, session instances) and
	// Execute refuses it — except from the manager's /test paths. Empty =
	// always visible. ValidateModule rejects a malformed predicate.
	//
	//	op.VisibleWhen = "browser:chromium|moli"
	VisibleWhen string
	// Track marks an op that starts long-running work and how to follow it
	// (see Track). nil = nothing to follow. An instance's op pref can set or
	// override it.
	Track *Track `json:",omitempty"`
	// Docs carries the opt-in self-documentation fields the workflow
	// MCP `workflow_node_detail` op surfaces to AI clients (examples,
	// quirks, templateable fields, pair-with, common pitfalls).
	// Zero-value Docs = current behaviour; populate per op when worth
	// it. See pkg/wickdocs + internal/planning/archive/workflow/24-describe-contract.md.
	wickdocs.Docs
}

// Op is a small constructor that reflects a typed input struct into
// the Operation's Input rows. Equivalent to building Operation{} by
// hand and calling entity.StructToConfigs(input) yourself, but reads
// nicer when listing many operations inline.
//
// docs carries the optional self-documentation bundle exposed by the
// workflow MCP `workflow_node_detail` op — quirks, examples, sample
// payloads, pair-with, common pitfalls. Pass `wickdocs.Docs{}` when
// the op has no extra guidance; the description + reflected schema
// alone are already enough for callers in that case.
//
//	connector.Op("query", "Query Logs",
//	    "Search Loki using LogQL.",
//	    QueryInput{}, queryExec, wickdocs.Docs{})
//
// Pass struct{}{} as input when the operation takes no input arguments.
func Op[I any](key, name, description string, input I, exec ExecuteFunc, docs wickdocs.Docs) Operation {
	return Operation{
		Key:         key,
		Name:        name,
		Description: description,
		Input:       entity.StructToConfigs(input),
		Execute:     exec,
		Docs:        docs,
	}
}

// OpDestructive is the destructive-marked variant of Op. The resulting
// Operation defaults to disabled when a new instance is created, and
// the admin UI flags it so admins know to verify before enabling.
func OpDestructive[I any](key, name, description string, input I, exec ExecuteFunc, docs wickdocs.Docs) Operation {
	op := Op(key, name, description, input, exec, docs)
	op.Destructive = true
	return op
}

// OpReadOnly is the read-only variant of Op, for an op that only reads
// and changes nothing (see Operation.ReadOnly).
func OpReadOnly[I any](key, name, description string, input I, exec ExecuteFunc, docs wickdocs.Docs) Operation {
	op := Op(key, name, description, input, exec, docs)
	op.ReadOnly = true
	return op
}

// OpConfigOnly is the config-form-helper variant of Op. The resulting
// Operation is hidden from the whole MCP surface (wick_list / wick_search /
// wick_get) so the LLM never sees it, but stays runnable from the manager's
// config UI via /test — so an `html=<op>` picker widget can still call it to
// fetch its options. Use it for read-only "list options" helpers that exist
// only to populate a config field, never as an agent tool.
func OpConfigOnly[I any](key, name, description string, input I, exec ExecuteFunc, docs wickdocs.Docs) Operation {
	op := Op(key, name, description, input, exec, docs)
	op.ConfigOnly = true
	return op
}

// Category is one operation group on a connector's admin detail page. The
// category owns its operations: a connector's Operations() returns a slice
// of Category, each wrapping the ops that belong under its Title +
// Description section header. This keeps the title, the description, and
// the member ops in one place, so an op can never reference a missing or
// mistyped category — it is physically inside the one it belongs to.
//
// Category is the ONLY representation of a connector's operations: it is
// what Operations() returns and what Module.Operations stores. Code that
// just needs to iterate every op regardless of group calls Module.AllOps().
//
// Build one with Cat().
type Category struct {
	Title       string
	Description string
	Ops         []Operation
}

// Cat groups operations under a titled, described section for the admin
// UI. It reads as a nested literal in Operations():
//
//	connector.Cat("Drive", "Browse, read, and upload Drive files.",
//	    connector.Op("list_files", "List Files", "...", ListInput{}, listFiles, wickdocs.Docs{}),
//	    connector.OpDestructive("upload_file", "Upload File", "...", UpInput{}, upload, wickdocs.Docs{}),
//	)
func Cat(title, description string, ops ...Operation) Category {
	return Category{Title: title, Description: description, Ops: ops}
}

// OpHealth is one entry in the report returned by Module.HealthCheck.
// OK=true means the configured credential has every upstream permission
// the operation needs; OK=false means the op should be system-disabled
// and Reason explains what is missing (e.g. "needs scope: chat:write").
//
// HealthCheck implementations should return one OpHealth per operation
// the module exposes that can be permission-checked; ops omitted from
// the report are left untouched (neither system-disabled nor cleared).
type OpHealth struct {
	Key    string
	OK     bool
	Reason string
}

// HealthCheckFunc verifies that the configured credentials carry the
// upstream permissions every operation needs. The framework calls it
// from the admin UI's "Check Permissions" button. Implementations
// should make one cheap probe call (e.g. Slack's auth.test) and
// project the granted permissions against each operation's requirements.
type HealthCheckFunc func(c *Ctx) ([]OpHealth, error)

// ConfigValidateFunc rejects a config value the connector can tell is
// wrong from its shape alone (e.g. a Slack user token pasted into the bot
// token field). It sees the value as submitted, and only values that
// differ from the stored one, so a bad value already saved never blocks
// editing another field. A non-nil error aborts the whole save.
type ConfigValidateFunc func(key, value string) error

// OAuthMeta describes how a connector participates in the OAuth 2.0 flow.
// The generic manager handler uses AuthorizeURL and Scopes to build the
// consent redirect; GetUserIdentity is called after the token exchange to
// resolve who the token belongs to.
//
// Set Module.OAuth to a non-nil pointer to opt in. The manager UI will
// render a "Connect" button on each instance row automatically. Client ID
// and Client Secret are configured per-instance (in the row's Configs),
// not at the connector level.
type OAuthMeta struct {
	// AuthorizeURL is the OAuth consent redirect URL
	// (e.g. https://slack.com/oauth/v2/authorize).
	AuthorizeURL string
	// TokenURL is the standard OAuth2 token exchange endpoint (RFC 6749).
	// When set, oauthCallback uses a generic HTTP POST exchange.
	// When empty, the Slack-specific slackgo path is used (backward-compat).
	TokenURL string
	// ExtraParams are appended to the authorization URL redirect.
	// Use for provider-specific requirements, e.g.:
	//   Google: {"access_type":"offline","prompt":"consent"} → gets refresh_token
	ExtraParams map[string]string
	// Scopes is the space- or comma-separated list of requested scopes
	// (sent as user_scope for Slack when TokenURL is empty, or scope for standard OAuth2).
	Scopes string
	// DisplayName is shown on the Connect button (e.g. "Slack", "Google Drive").
	DisplayName string
	// Icon is an SVG string or emoji rendered next to the Connect button.
	Icon string
	// GetUserIdentity exchanges a fresh access token for a unique user ID
	// and human-readable display name. Called after the code→token exchange
	// to route the token to the correct connector row.
	GetUserIdentity func(ctx context.Context, accessToken string) (userID, displayName string, err error) `json:"-"`
	// ResolveScopes optionally asks the provider which scopes the app is
	// allowed to request, instead of trusting the static Scopes list.
	// Called on every connect and re-connect with the instance's configs;
	// save persists config changes the lookup produced (a rotated
	// credential, say) so the next call does not have to redo them.
	//
	// Return "" to mean "no opinion" — the manager then falls back to
	// Scopes. An error is logged and treated the same way: a provider
	// lookup that is down must not block a connect that would otherwise
	// have worked. Whatever it returns is still overridden by the
	// instance's own oauth_user_scopes config.
	ResolveScopes func(ctx context.Context, cfgs map[string]string, save func(map[string]string) error) (string, error) `json:"-"`
}

// Module is the internal, fully-resolved registration record wick keeps
// for every connector definition. It is produced by app.RegisterConnector
// — the Meta, the configs reflected from the typed Creds struct, and
// the list of operations the connector exposes. Downstream code does
// not construct Module directly.
//
// HealthCheck is optional. When non-nil, the connector detail page
// renders a "Check Permissions" button that invokes it and toggles
// per-operation system_disabled flags based on the report.
//
// OAuth is non-nil when this connector supports user OAuth. The manager UI
// shows an "OAuth App" section on the list page and a "Connect" button on
// detail pages automatically — no per-connector handler wiring needed.
// DuplexSession is a bounded JSON message channel over an exact mounted
// connector route. The implementation must authenticate its first frame;
// transport admission does not confer a user or credential.
type DuplexSession interface {
	Receive() ([]byte, error)
	Send([]byte) error
}

type Module struct {
	// HTTPRoutes maps exact "METHOD /path" keys to session, token or public.
	// Only fixed connectors can mount under /c/{key}. HTTP runs inside the worker.
	HTTPRoutes map[string]string `json:"http_routes,omitempty"`
	// HTTPStreamRoutes opts exact existing public POST routes into bounded
	// server streaming; the handler must independently authenticate its body.
	HTTPStreamRoutes []string `json:"http_stream_routes,omitempty"`
	// HTTPDuplexRoutes are opt-in exact public GET upgrades. No unary handler
	// or arbitrary host connection is implicitly made duplex.
	HTTPDuplexRoutes []string                                           `json:"http_duplex_routes,omitempty"`
	HTTPDuplex       func(context.Context, string, DuplexSession) error `json:"-"`
	HTTP             http.Handler                                       `json:"-"`
	Meta             Meta
	Configs          []entity.Config
	// Operations is the connector's operations grouped into titled
	// sections, in display order — the single, canonical representation.
	// The admin detail page renders one section per Category (Title +
	// Description header); code that needs to iterate every op regardless
	// of group calls AllOps().
	Operations  []Category
	HealthCheck HealthCheckFunc `json:"-"`
	// HasHealthCheck travels in a plugin manifest in place of HealthCheck
	// (a func cannot be marshalled): the plugin SDK sets it when the module
	// registers a hook, and the host wires a HealthCheck that runs it in the
	// plugin. Module authors leave it alone.
	HasHealthCheck bool `json:"has_health_check,omitempty"`
	// ValidateConfig is optional. When non-nil, every instance config
	// write (create, edit, OAuth, the manager MCP tool) runs it first.
	ValidateConfig ConfigValidateFunc `json:"-"`
	// OAuth is non-nil when this connector supports user OAuth.
	OAuth *OAuthMeta
	// AllowSessionConfig lets this connector be cloned into a per-session
	// instance (the session Config tab + the wick_session_workspace MCP
	// tool). Default false: most connectors — especially OAuth/SSO ones,
	// which have no replaceable config keys — should not be cloneable. Set
	// true only when a connector has config (base_url, API key, …) that a
	// user may legitimately want to swap for one session.
	AllowSessionConfig bool
	// SessionBaseFromDefinition offers this connector as a session base
	// straight from its definition, with no saved instance as parent and
	// to every caller: the session brings its own config. Set by custom
	// connectors whose definition toggle is on.
	SessionBaseFromDefinition bool
	// DefaultAccess seeds the access-policy flags onto every freshly
	// created instance row of this connector (Create + the Fixed auto-seed).
	// Zero value = the historical default (everything off → admin opts in
	// per row). An OAuth-only connector like Google Workspace sets
	// {EnableSSO: true, AllowOthersConnectSSO: true} so a new row is ready
	// to Connect without an extra Access Policy step. These are starting
	// values only — admins can still change them per row afterwards.
	DefaultAccess AccessDefaults
}

// AccessDefaults are the per-row access-policy starting values a Module
// can declare. Each field maps to the same-named column on
// entity.Connector and is copied verbatim onto a new row at creation.
type AccessDefaults struct {
	EnableSSO             bool
	AllowOthersConnectSSO bool
	MultiAccount          bool
	AllowOthersConfigure  bool
	// AllowOthersSeeAccounts starts the row as a shared account pool
	// (every connected account visible to every user with tag access).
	// Zero value keeps accounts private to whoever connected them.
	AllowOthersSeeAccounts bool
}

// AllOps flattens the module's categorized operations into a single slice
// in declaration order, for callers that address ops by key or expose the
// flat tool list (MCP, per-op state, history) and do not care about the
// grouping. The grouping itself lives in Operations ([]Category).
func (m Module) AllOps() []Operation {
	var ops []Operation
	for _, c := range m.Operations {
		ops = append(ops, c.Ops...)
	}
	return ops
}

// CategoryOf returns the section title the operation with opKey belongs to,
// or "" when no such op exists. Used by the admin detail projection to tag
// each op row with its group without a separate lookup table.
func (m Module) CategoryOf(opKey string) string {
	for _, c := range m.Operations {
		for _, op := range c.Ops {
			if op.Key == opKey {
				return c.Title
			}
		}
	}
	return ""
}
