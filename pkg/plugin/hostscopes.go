package plugin

import (
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Host API scopes a plugin declares in host_scopes. The names are part of the
// wire contract (wick.host.v1): add, never rename.
//
// KEEP IN SYNC: adding or changing a scope, method/op, resource kind or admin
// label here MUST also update docs/plugins/host-api.md and the built-in
// skills internal/agents/skillsync/builtin/wick-plugin-authoring/SKILL.md and
// internal/agents/skillsync/builtin/wick-plugins/SKILL.md. A guard test fails
// when they drift.
const (
	ScopeHostWhoami               = "whoami"
	ScopeHostUsersRead            = "users.read"
	ScopeHostAccountsRead         = "accounts.read"
	ScopeHostSessionsRead         = "sessions.read"
	ScopeHostSessionsNotify       = "sessions.notify"
	ScopeHostTicketsRead          = "tickets.read"
	ScopeHostTicketsWrite         = "tickets.write"
	ScopeHostConfigReadOther      = "config.read_other"
	ScopeHostConfigReadSecret     = "config.read_secret"
	ScopeHostConnectorsRead       = "connectors.read"
	ScopeHostConnectorsExec       = "connectors.execute"
	ScopeHostConnectorsUnmask     = "connectors.unmask"
	ScopeHostRestRead             = "rest.read"
	ScopeHostRestWrite            = "rest.write"
	ScopeHostDBRead               = "db.read"
	ScopeHostDBWrite              = "db.write"
	ScopeHostReplicaMetadataRead  = "replica.metadata.read"
	ScopeHostReplicaMetadataApply = "replica.metadata.apply"
	ScopeHostEventsPublish        = "events.publish"
	ScopeHostDatadir              = "datadir"
	ScopeHostHTTPMount            = "http.mount"
	ScopeHostHTTPMountPublic      = "http.mount.public"
	ScopeHostNetListen            = "net.listen"
)

// Resource kinds a scope can require a host_resources declaration for.
//
// KEEP IN SYNC: adding or changing a scope, method/op, resource kind or admin
// label here MUST also update docs/plugins/host-api.md and the built-in
// skills internal/agents/skillsync/builtin/wick-plugin-authoring/SKILL.md and
// internal/agents/skillsync/builtin/wick-plugins/SKILL.md. A guard test fails
// when they drift.
const (
	HostResourceMount       = "http_routes"
	HostResourcePublicMount = "public_http_routes"
	HostResourceRest        = "rest"
	HostResourceDB          = "db"
	HostResourceConnectors  = "connectors"
	HostResourceConfig      = "config"
)

// HostScope describes one Host API scope: what the admin page shows for it
// and how wick decides a call under it.
type HostScope struct {
	Name string
	// Label and Description are the admin card text ("what this plugin can
	// do"); every scope must have both (TestHostScopesHaveAdminLabel).
	Label       string
	Description string
	// DefaultAllow is the decision when no admin overlay row exists.
	DefaultAllow bool
	// Destructive marks scopes whose calls change data or reach people.
	Destructive bool
	// Sensitive scopes read data an admin should look at twice (secrets);
	// the admin page highlights them even when they are not destructive.
	Sensitive bool
	// Declarative scopes have no RPC; they only describe the plugin.
	Declarative bool
	// Resource names the host_resources block every call must match ("" =
	// none). A plugin without that declaration gets no access at all.
	Resource string
}

// HostScopes is the one table of official scopes, in admin display order.
//
// KEEP IN SYNC: adding or changing a scope, method/op, resource kind or admin
// label here MUST also update docs/plugins/host-api.md and the built-in
// skills internal/agents/skillsync/builtin/wick-plugin-authoring/SKILL.md and
// internal/agents/skillsync/builtin/wick-plugins/SKILL.md. A guard test fails
// when they drift.
var HostScopes = []HostScope{
	{Name: ScopeHostWhoami, Label: "Identify itself", Description: "Ask wick which plugin it is and what it may call.", DefaultAllow: true},
	{Name: ScopeHostUsersRead, Label: "Read users", Description: "List wick users and look one up by id or email (name, email, approval, admin flag, tags).", DefaultAllow: true},
	{Name: ScopeHostAccountsRead, Label: "Read connected accounts", Description: "List the accounts linked to a connector instance.", DefaultAllow: true},
	{Name: ScopeHostSessionsRead, Label: "Read session details", Description: "List sessions and read their metadata (never the conversation itself), as the acting user.", DefaultAllow: true},
	{Name: ScopeHostSessionsNotify, Label: "Message sessions", Description: "Send a message into a session, as the acting user.", DefaultAllow: true, Destructive: true},
	{Name: ScopeHostTicketsRead, Label: "Read tickets", Description: "List and read tickets, as the acting user.", DefaultAllow: true},
	{Name: ScopeHostTicketsWrite, Label: "Change tickets", Description: "Create and update tickets and attach sessions to them, as the acting user.", DefaultAllow: true, Destructive: true},
	{Name: ScopeHostConfigReadOther, Label: "Read other configs", Description: "Read configuration values owned by something other than this plugin (secret values stay hidden).", DefaultAllow: true},
	{Name: ScopeHostConfigReadSecret, Label: "Read other secrets", Description: "Read the declared secret config values of other owners (needs config.read_other too).", Sensitive: true, Resource: HostResourceConfig},
	{Name: ScopeHostConnectorsRead, Label: "List connector instances", Description: "List the connector instances the acting user can see.", DefaultAllow: true},
	{Name: ScopeHostConnectorsExec, Label: "Run connector operations", Description: "Run the declared connector operations as the acting user.", DefaultAllow: true, Resource: HostResourceConnectors},
	{Name: ScopeHostConnectorsUnmask, Label: "Read connector results unmasked", Description: "Receive the results of the declared connector operations with their wick_enc_ values decoded (needs connectors.execute too). The plugin sees the plaintext; what it returns to an agent is masked again.", Sensitive: true, Resource: HostResourceConnectors},
	{Name: ScopeHostRestRead, Label: "Read wick API", Description: "Call the declared GET paths of wick's REST API as the acting user.", DefaultAllow: true, Resource: HostResourceRest},
	{Name: ScopeHostRestWrite, Label: "Change via wick API", Description: "Call the declared POST/PUT/PATCH/DELETE paths of wick's REST API as the acting user.", Destructive: true, Resource: HostResourceRest},
	{Name: ScopeHostDBRead, Label: "Read wick database", Description: "Run read-only SQL against the declared tables.", Resource: HostResourceDB},
	{Name: ScopeHostDBWrite, Label: "Write wick database", Description: "Run SQL that changes the declared tables.", Destructive: true, Resource: HostResourceDB},
	{
		Name:  ScopeHostReplicaMetadataRead,
		Label: "Read approved replica metadata",
		Description: "Capture approved logical records under an independent local replica policy. " +
			"Connector settings may include reviewed portable credentials, delivered only as ciphertext. " +
			"OAuth accounts, sessions, device-local secrets and ACLs are excluded.",
	},
	{
		Name:  ScopeHostReplicaMetadataApply,
		Label: "Apply approved replica metadata",
		Description: "Verify the exact signed receipt and apply only authorized logical records. " +
			"Approved portable connector credentials are decrypted and stored by core. " +
			"No OAuth accounts, sessions, device-local secrets, ACLs or arbitrary SQL.",
		Destructive: true,
	},
	{Name: ScopeHostEventsPublish, Label: "Wake watches", Description: "Publish an event under its own key; watches subscribed to it with wake_on run right away, as their owners.", DefaultAllow: true},
	{Name: ScopeHostDatadir, Label: "Keep a data folder", Description: "Store files in its own persistent data folder.", DefaultAllow: true, Declarative: true},
	{Name: ScopeHostHTTPMount, Resource: HostResourceMount, Label: "Mount connector pages", Description: "Serve connector pages and scripts on the Wick origin for signed-in users and token clients.", Sensitive: true},
	{Name: ScopeHostHTTPMountPublic, Resource: HostResourcePublicMount, Label: "Publish connector pages", Description: "Also serve public routes without Wick login. Requires http.mount.", Sensitive: true},
	{Name: ScopeHostNetListen, Label: "Open a local port", Description: "Listen on a local network port.", DefaultAllow: true, Declarative: true},
}

// LookupHostScope returns the official scope named name.
func LookupHostScope(name string) (HostScope, bool) {
	for _, s := range HostScopes {
		if s.Name == name {
			return s, true
		}
	}
	return HostScope{}, false
}

// HostMethod is one Host RPC as ListMethods reports it.
type HostMethod struct {
	Name        string
	Scope       string
	Summary     string
	Destructive bool
	// UserLevel RPCs touch data owned by a person and always run as one
	// (the caller, else the plugin's wick_pat); plugin-level ones need none.
	UserLevel bool
}

// HostMethods lists every Host RPC in contract order. Rest and Query pick
// their scope per call (rest.read/rest.write, db.read/db.write); the entry
// names the read scope and the write half is destructive.
//
// KEEP IN SYNC: adding or changing a scope, method/op, resource kind or admin
// label here MUST also update docs/plugins/host-api.md and the built-in
// skills internal/agents/skillsync/builtin/wick-plugin-authoring/SKILL.md and
// internal/agents/skillsync/builtin/wick-plugins/SKILL.md. A guard test fails
// when they drift.
var HostMethods = []HostMethod{
	{Name: "Whoami", Scope: ScopeHostWhoami, Summary: "Who this plugin is and which scopes it holds."},
	{Name: "ListMethods", Scope: ScopeHostWhoami, Summary: "The Host API methods and their scopes."},
	{Name: "ListUsers", Scope: ScopeHostUsersRead, Summary: "List wick users."},
	{Name: "GetUser", Scope: ScopeHostUsersRead, Summary: "Get a user by id."},
	{Name: "GetUserByEmail", Scope: ScopeHostUsersRead, Summary: "Get a user by email."},
	{Name: "ConnectedAccounts", Scope: ScopeHostAccountsRead, Summary: "Accounts linked to a connector instance."},
	{Name: "ListSessions", Scope: ScopeHostSessionsRead, Summary: "List session metadata.", UserLevel: true},
	{Name: "GetSessionMeta", Scope: ScopeHostSessionsRead, Summary: "Get one session's metadata.", UserLevel: true},
	{Name: "SendToSession", Scope: ScopeHostSessionsNotify, Summary: "Send a message into a session.", Destructive: true, UserLevel: true},
	{Name: "GetTicket", Scope: ScopeHostTicketsRead, Summary: "Get a ticket.", UserLevel: true},
	{Name: "ListTickets", Scope: ScopeHostTicketsRead, Summary: "List a project's tickets.", UserLevel: true},
	{Name: "CreateTicket", Scope: ScopeHostTicketsWrite, Summary: "Create a ticket.", Destructive: true, UserLevel: true},
	{Name: "UpdateTicket", Scope: ScopeHostTicketsWrite, Summary: "Update a ticket.", Destructive: true, UserLevel: true},
	{Name: "AttachSession", Scope: ScopeHostTicketsWrite, Summary: "Attach a session to a ticket.", Destructive: true, UserLevel: true},
	{Name: "GetConfig", Scope: ScopeHostConfigReadOther, Summary: "Read a config value (another owner's needs config.read_other; its secrets config.read_secret)."},
	{Name: "ListConnectorInstances", Scope: ScopeHostConnectorsRead, Summary: "List connector instances.", UserLevel: true},
	{Name: "ExecuteConnector", Scope: ScopeHostConnectorsExec, Summary: "Run a declared connector operation.", UserLevel: true},
	{Name: "Invoke", Scope: "", Summary: "Call a method by name; uses that method's scope."},
	{Name: "Rest", Scope: ScopeHostRestRead, Summary: "Call wick's REST API (non-GET needs rest.write).", Destructive: true, UserLevel: true},
	{Name: "Query", Scope: ScopeHostDBRead, Summary: "Run SQL (write=true needs db.write).", Destructive: true, UserLevel: true},
}

// LookupHostMethod returns the Host RPC named name.
func LookupHostMethod(name string) (HostMethod, bool) {
	for _, m := range HostMethods {
		if m.Name == name {
			return m, true
		}
	}
	return HostMethod{}, false
}

// HostResources is what a plugin names in detail for the scopes that need it
// (rest.*, db.*, connectors.execute, config.read_secret): no declaration, no
// access.
//
// KEEP IN SYNC: adding or changing a scope, method/op, resource kind or admin
// label here MUST also update docs/plugins/host-api.md and the built-in
// skills internal/agents/skillsync/builtin/wick-plugin-authoring/SKILL.md and
// internal/agents/skillsync/builtin/wick-plugins/SKILL.md. A guard test fails
// when they drift.
type HostResources struct {
	// Derived from the verified connector module, never from host_resources JSON.
	HTTPRoutes map[string]string       `json:"-"`
	Rest       []HostRestResource      `json:"rest,omitempty"`
	DB         []HostDBResource        `json:"db,omitempty"`
	Connectors []HostConnectorResource `json:"connectors,omitempty"`
	Config     []HostConfigResource    `json:"config,omitempty"`
}

// HostRestResource is one wick REST pattern: "*" matches one path segment,
// a final "**" the rest of the path (MatchRestPattern). HEAD counts as a
// read like GET.
type HostRestResource struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// HostDBResource is one table and the access mode ("read" or "write").
type HostDBResource struct {
	Table string `json:"table"`
	Mode  string `json:"mode"`
}

// HostConfigResource is one config value of another owner whose secret the
// plugin may read under config.read_secret.
type HostConfigResource struct {
	Owner string `json:"owner"`
	Key   string `json:"key"`
}

// HostConnectorResource is one connector module key and the ops it may run.
type HostConnectorResource struct {
	Connector string   `json:"connector"`
	Ops       []string `json:"ops"`
}

// Empty reports whether nothing is declared.
func (r *HostResources) Empty() bool {
	return r == nil || (len(r.HTTPRoutes) == 0 && len(r.Rest) == 0 && len(r.DB) == 0 && len(r.Connectors) == 0 && len(r.Config) == 0)
}

// Admin overlay items: the one place their shape is defined. A call is
// allowed only when its item is in Items(kind) (no declaration, no access)
// and no overlay row (scope, item, allowed=false) blocks it. Shapes:
//
//   - rest:       "<METHOD> <declared pattern>", e.g. "POST /api/tickets" or
//     "GET /api/tickets/*". The pattern as declared, not the concrete path:
//     the first declared pattern matching a call is its item, so blocking
//     one pattern blocks every path it matches.
//   - db:         "<table>:<mode>", e.g. "tickets:read", "tickets:write". A
//     "write" declaration yields both items (write implies read), so an
//     admin can keep reads and block writes of one table.
//   - connectors: "<connector>.<op>", e.g. "slack.send_message".
//   - config:     "<owner>/<key>", e.g. "notion-ticket-sync/token".
//
// Items lists the declared items of resource kind in those shapes.
func (r *HostResources) Items(kind string) []string {
	if r == nil {
		return nil
	}
	var out []string
	switch kind {
	case HostResourceMount, HostResourcePublicMount:
		for route, auth := range r.HTTPRoutes {
			if (auth == "public" && kind == HostResourcePublicMount) || ((auth == "session" || auth == "token") && kind == HostResourceMount) {
				out = append(out, route)
			}
		}
		slices.Sort(out)
	case HostResourceRest:
		for _, x := range r.Rest {
			out = append(out, RestItem(x.Method, x.Path))
		}
	case HostResourceDB:
		for _, x := range r.DB {
			out = append(out, DBItem(x.Table, "read"))
			if x.Mode == "write" {
				out = append(out, DBItem(x.Table, "write"))
			}
		}
	case HostResourceConnectors:
		for _, x := range r.Connectors {
			for _, op := range x.Ops {
				out = append(out, ConnectorItem(x.Connector, op))
			}
		}
	case HostResourceConfig:
		for _, x := range r.Config {
			out = append(out, ConfigItem(x.Owner, x.Key))
		}
	}
	return out
}

var restMethods = map[string]bool{
	http.MethodGet: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true,
}

// RestItem is the host_resources.rest item key of a declared pattern.
func RestItem(method, pattern string) string {
	return strings.ToUpper(strings.TrimSpace(method)) + " " + pattern
}

// DBItem is the host_resources.db item key of table under mode.
func DBItem(table, mode string) string { return table + ":" + mode }

// ConnectorItem is the host_resources.connectors item key of connector's op.
func ConnectorItem(connector, op string) string { return connector + "." + op }

// ConfigItem is the host_resources.config item key of owner's key.
func ConfigItem(owner, key string) string { return owner + "/" + key }

// UnknownHostScopes lists host_scopes this wick does not know. They do not
// fail the manifest (a plugin built for a newer wick must still load, §8):
// the loader logs them and every call under them is denied.
func (m Manifest) UnknownHostScopes() []string {
	var out []string
	for _, s := range m.HostScopes {
		if _, ok := LookupHostScope(s); !ok {
			out = append(out, s)
		}
	}
	return out
}

// ValidateHostAccess checks host_scopes and host_resources: every scope is
// listed once, every rest/db/connectors/config scope comes with a matching
// declaration, and every declaration is well formed (REST paths only under
// /api/ or /manager/api/, no dot segments). Unknown scopes are not an error
// (see UnknownHostScopes).
func (m Manifest) ValidateHostAccess() error {
	seen := map[string]bool{}
	for _, s := range m.HostScopes {
		if seen[s] {
			return fmt.Errorf("host_scopes: scope %q listed twice", s)
		}
		seen[s] = true
	}
	hasPublic := false
	for route, auth := range m.Module.HTTPRoutes {
		_, pattern, _ := strings.Cut(route, " ")
		if NormalizeKind(m.Kind) != KindConnector || len(route) > 255 || !exactMountRoute.MatchString(route) || path.Clean(pattern) != pattern {
			return fmt.Errorf("invalid exact connector route %q", route)
		}
		if !m.Module.Meta.Fixed || !seen[ScopeHostHTTPMount] {
			return fmt.Errorf("route %q requires a fixed connector and http.mount", route)
		}
		switch auth {
		case "session", "token":
		case "public":
			hasPublic = true
			if !seen[ScopeHostHTTPMountPublic] {
				return fmt.Errorf("route %q requires http.mount.public", route)
			}
		default:
			return fmt.Errorf("invalid authentication for route %q", route)
		}
	}
	if err := validateHTTPDuplexRoutes(m.Module.HTTPDuplexRoutes, m.Module.HTTPRoutes); err != nil {
		return err
	}
	if err := validateHTTPStreamRoutes(m.Module.HTTPStreamRoutes, m.Module.HTTPRoutes); err != nil {
		return err
	}
	if seen[ScopeHostHTTPMount] && len(m.Module.HTTPRoutes) == 0 {
		return fmt.Errorf("http.mount needs connector HTTP routes")
	}
	if seen[ScopeHostHTTPMountPublic] && !hasPublic {
		return fmt.Errorf("http.mount.public needs public HTTP routes")
	}
	res := m.HostResources
	if res == nil {
		res = &HostResources{}
	}
	var hasRestRead, hasRestWrite, hasDBRead, hasDBWrite bool
	for _, x := range res.Rest {
		method := strings.ToUpper(strings.TrimSpace(x.Method))
		if !restMethods[method] && method != http.MethodHead {
			return fmt.Errorf("host_resources.rest: invalid method %q", x.Method)
		}
		if err := validateRestPath(x.Path); err != nil {
			return fmt.Errorf("host_resources.rest %s: %w", x.Path, err)
		}
		if method == http.MethodGet || method == http.MethodHead {
			hasRestRead = true
		} else {
			hasRestWrite = true
		}
	}
	for _, x := range res.DB {
		if strings.TrimSpace(x.Table) == "" {
			return fmt.Errorf("host_resources.db: table is empty")
		}
		switch x.Mode {
		case "read":
			hasDBRead = true
		case "write":
			hasDBRead, hasDBWrite = true, true
		default:
			return fmt.Errorf("host_resources.db %s: mode must be read or write, got %q", x.Table, x.Mode)
		}
	}
	for _, x := range res.Connectors {
		if strings.TrimSpace(x.Connector) == "" {
			return fmt.Errorf("host_resources.connectors: connector is empty")
		}
		if len(x.Ops) == 0 {
			return fmt.Errorf("host_resources.connectors %s: ops is empty", x.Connector)
		}
	}
	for _, x := range res.Config {
		if strings.TrimSpace(x.Owner) == "" || strings.TrimSpace(x.Key) == "" {
			return fmt.Errorf("host_resources.config: owner and key are required")
		}
	}
	need := map[string]bool{
		ScopeHostConfigReadSecret: len(res.Config) > 0,
		ScopeHostRestRead:         hasRestRead,
		ScopeHostRestWrite:        hasRestWrite,
		ScopeHostDBRead:           hasDBRead,
		ScopeHostDBWrite:          hasDBWrite,
		ScopeHostConnectorsExec:   len(res.Connectors) > 0,
	}
	for _, s := range m.HostScopes {
		if ok, gated := need[s]; gated && !ok {
			sc, _ := LookupHostScope(s)
			return fmt.Errorf("host_scopes: %s needs a matching host_resources.%s declaration", s, sc.Resource)
		}
	}
	return nil
}

// RestPathReserved reports a wick REST path no plugin may reach through the
// Host API whatever it declares and whoever it acts for: plugin management
// (/manager/api/plugins..., plugin-sources, plugin-audit, service-plugins
// and the host access pages under them). A plugin must not install,
// replace or re-permission plugins, itself included.
//
// One exception: /manager/api/user-plugins, the caller-scoped API that
// installs a PERSONAL tool plugin for the person the call acts for (the
// plugin_manager connector). It cannot touch admin installs, sources or
// permissions, and declaring it is still a host resource an admin approves.
func RestPathReserved(p string) bool {
	rest, ok := strings.CutPrefix(p, "/manager/api/")
	if !ok {
		return false
	}
	seg, _, _ := strings.Cut(rest, "/")
	if seg == UserPluginsSegment {
		return false
	}
	return strings.Contains(seg, "plugin") || strings.Contains(seg, "*")
}

// UserPluginsSegment is the one plugin-management path segment a plugin may
// declare: see RestPathReserved.
const UserPluginsSegment = "user-plugins"

func validateRestPath(p string) error {
	if !strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/manager/api/") {
		return fmt.Errorf("path must start with /api/ or /manager/api/")
	}
	if RestPathReserved(p) {
		return fmt.Errorf("plugin management paths (and wildcards right under /manager/api/) cannot be declared")
	}
	if strings.ContainsAny(p, "?#%\\") {
		return fmt.Errorf("path must not contain a query, fragment, escape or backslash")
	}
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		if seg == "." || seg == ".." {
			return fmt.Errorf("path must not contain dot segments")
		}
		if seg == "**" && i != len(segs)-1 {
			return fmt.Errorf("** must be the last path segment")
		}
	}
	return nil
}

// MatchRestPattern reports whether a wick REST path (no query string)
// matches a declared pattern: "*" matches exactly one non-empty segment,
// a final "**" one or more remaining segments; every other segment must be
// equal byte for byte (no unescaping, no normalisation).
func MatchRestPattern(pattern, path string) bool {
	ps, xs := strings.Split(pattern, "/"), strings.Split(path, "/")
	for i, p := range ps {
		if p == "**" && i == len(ps)-1 {
			return len(xs) > i && xs[i] != ""
		}
		if i >= len(xs) {
			return false
		}
		switch {
		case p == "*":
			if xs[i] == "" {
				return false
			}
		case p != xs[i]:
			return false
		}
	}
	return len(xs) == len(ps)
}

var exactMountRoute = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) /[A-Za-z0-9._~/-]*$`)

// ExplicitItems requires a separate admin grant even when the parent scope is on.
func (s HostScope) ExplicitItems() bool {
	return s.Name == ScopeHostHTTPMount || s.Name == ScopeHostHTTPMountPublic
}
