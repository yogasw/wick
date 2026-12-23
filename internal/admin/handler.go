package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/accesstoken"
	"github.com/yogasw/wick/internal/admin/view"
	agentproject "github.com/yogasw/wick/internal/agents/project"
	"github.com/yogasw/wick/internal/agents/workflow/datatable"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/oauth"
	"github.com/yogasw/wick/internal/sso"
	"github.com/yogasw/wick/internal/updater"
	"github.com/yogasw/wick/pkg/tool"

	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// JobListProvider is the subset of manager.Service that the admin panel needs.
type JobListProvider interface {
	ListJobs(ctx context.Context) ([]entity.Job, error)
}

// ProjectLister lists all projects from the in-memory registry.
type ProjectLister interface {
	Projects() map[string]agentproject.Project
}

// WorkflowInfo carries the fields the admin page needs for a workflow row.
type WorkflowInfo struct {
	Name      string
	CreatedBy string
}

// WorkflowLister lists workflow IDs and loads individual workflow metadata.
type WorkflowLister interface {
	List() ([]string, error)
	LoadInfo(id string) (WorkflowInfo, error)
}

// WorkflowOwnerWriter re-stamps a workflow's owner. Optional, like
// ProjectWriter: nil leaves the Owner column a label instead of a picker,
// which is the right answer for a file-backed install where there is no row
// to re-stamp.
type WorkflowOwnerWriter interface {
	SetOwner(id, userID string) error
}

// SetWorkflowOwnerWriter wires the writer behind the workflows Owner picker.
func (h *Handler) SetWorkflowOwnerWriter(w WorkflowOwnerWriter) { h.workflowOwner = w }

// SkillLister lists all skills from the DB.
type SkillLister interface {
	List(ctx context.Context) ([]entity.Skill, error)
}

// DataTableLister lists data tables + their schema for the admin grant page.
// Satisfied directly by datatable.Service (wfMgr.DataTables).
type DataTableLister interface {
	ListTables() []string
	LoadSchema(slug string) (datatable.Schema, error)
}

func filterOutOwnerTags(tags []*entity.Tag) []*entity.Tag {
	out := tags[:0:0]
	for _, t := range tags {
		if !strings.HasPrefix(t.Name, "owner:") {
			out = append(out, t)
		}
	}
	return out
}

// filterOwnerTagsForIDs keeps only owner: tags whose extracted ID is in the
// given set. Non-owner tags always pass through unchanged.
func filterOwnerTagsForIDs(tags []*entity.Tag, ids map[string]struct{}) []*entity.Tag {
	out := tags[:0:0]
	for _, t := range tags {
		if !strings.HasPrefix(t.Name, "owner:") {
			out = append(out, t)
			continue
		}
		if _, ok := ids[strings.TrimPrefix(t.Name, "owner:")]; ok {
			out = append(out, t)
		}
	}
	return out
}

type Handler struct {
	// onUserApproved, when set, is called after an account is approved so the
	// user can be told — on whatever channel they registered from, which is
	// usually where they are waiting. Optional: nil simply sends nothing.
	onUserApproved func(ctx context.Context, userID string)
	// midd is stored at Register time so the impersonation handlers can swap
	// the session cookie.
	midd *login.Middleware

	repo       *repo
	tools      []tool.Tool
	toolsFn    func() []tool.Tool
	configs    *configs.Service
	sso        *sso.Service
	svc        JobListProvider
	connectors *connectors.Service
	tokens     *accesstoken.Service
	oauth      *oauth.Service
	auth       *login.Service
	projects   ProjectLister
	workflows  WorkflowLister
	// workflowOwner persists an owner change from the workflows admin page.
	// Nil when unwired — the picker stays hidden and the endpoint refuses.
	workflowOwner WorkflowOwnerWriter
	skillsDB      SkillLister
	// agentAccess lists Team agents' connector access for usage_connectors
	// (SetAgentAccess); nil = the report has no per-agent access lists.
	agentAccess AgentAccessLister
	dataTables  DataTableLister // optional; wired post-construction via SetDataTables
	// schedules + projectNames back /admin/schedule, where the identity a
	// scheduled fire runs as is inspected and changed. Optional: nil renders
	// the page as "scheduling is not configured".
	schedules    ScheduleLister
	projectNames ProjectNamer
	// projectWriter backs the projects Owner picker. Optional and wired
	// post-construction (SetProjectWriter): the page lists projects through
	// ProjectLister, and only this one endpoint needs to write one back.
	projectWriter ProjectWriter
	// projectTrash backs the Deleted filter and Restore on /admin/projects
	// (SetProjectTrash); nil hides deleted projects.
	projectTrash ProjectTrash
	// teamAgents backs /admin/team-agents (SetTeamAgents); nil = 503.
	teamAgents TeamAgentLister

	// sys bundles everything the System config page needs: the update
	// coordinator (nil-safe — page shows "not configured" when absent),
	// the resolved app name for the auto-update toggle, and the static
	// build metadata mirrored from wick_info.
	sys SystemConfig
}

// SystemConfig carries the System-page dependencies into the admin
// Handler. Grouped so NewHandler doesn't grow a long tail of positional
// params each time the page needs another build field.
type SystemConfig struct {
	Coordinator *updater.Coordinator
	// VersionCache is the background-refreshed version + update snapshot.
	// The System page reads the wick-framework version, update status, and
	// cached changelog from it instead of doing a live request on load.
	VersionCache *updater.VersionCache
	AppName      string
	// DataDir is wick's data directory — where a draining predecessor leaves
	// the record of what it is still finishing.
	DataDir string
	// AppVersion is the version THIS process is running — compared against
	// the binary on disk to spot a build that is installed but not yet
	// swapped in.
	AppVersion  string
	WickVersion string
	Commit      string
	BuildTime   string
}

// dbInfo mirrors the MCP wick_info db probe: returns (type, status)
// from a live gorm handle. nil db → ("none", "disabled"). Kept local
// to admin so the System page doesn't import the mcp handlers package.
func (h *Handler) dbInfo() (dbType, dbStatus string) {
	db := h.repo.db
	if db == nil {
		return "none", "disabled"
	}
	dbType = db.Dialector.Name()
	sqlDB, err := db.DB()
	if err != nil {
		return dbType, "error: " + err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		return dbType, "error: " + err.Error()
	}
	return dbType, "connected"
}

func NewHandler(
	db *gorm.DB,
	tools []tool.Tool,
	configsSvc *configs.Service,
	ssoSvc *sso.Service,
	svc JobListProvider,
	connectorsSvc *connectors.Service,
	tokensSvc *accesstoken.Service,
	oauthSvc *oauth.Service,
	authSvc *login.Service,
	projects ProjectLister,
	workflows WorkflowLister,
	skillsDB SkillLister,
	sys SystemConfig,
) *Handler {
	return &Handler{
		repo:       newRepo(db),
		tools:      tools,
		configs:    configsSvc,
		sso:        ssoSvc,
		svc:        svc,
		connectors: connectorsSvc,
		tokens:     tokensSvc,
		oauth:      oauthSvc,
		auth:       authSvc,
		projects:   projects,
		workflows:  workflows,
		skillsDB:   skillsDB,
		sys:        sys,
	}
}

// SetDataTables wires the data-tables lister for the /admin/data-tables grant
// page. Optional — when unset the page returns 503. Kept as a post-construction
// setter so NewHandler's positional signature doesn't grow another param.
func (h *Handler) SetDataTables(l DataTableLister) { h.dataTables = l }

func (h *Handler) Register(mux *http.ServeMux, sessionMidd *login.Middleware) {
	// Kept for the impersonation routes, which have to rewrite the session
	// cookie rather than only read it.
	h.midd = sessionMidd
	admin := func(next http.HandlerFunc) http.Handler {
		return sessionMidd.RequireAuth(sessionMidd.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gate := login.AdminSensitiveGate(r)
			if gate != "" && !login.SensitiveGateChecked(r.Context(), gate) && !sessionMidd.RequireSensitivePasskey(w, r, gate) {
				return
			}
			next(w, r)
		})))
	}
	redirect := func(to string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, to, http.StatusFound)
		}
	}

	// Dashboard is the admin landing page.
	mux.Handle("GET /admin", admin(h.dashboardPage))

	// User management
	mux.Handle("GET /admin/users", admin(h.usersPage))

	// Tool permissions (visibility, enable/disable, tags)
	mux.Handle("GET /admin/tools", admin(h.toolsPage))

	// Tool detail pages now live in Manager — redirect old URLs.
	mux.Handle("GET /admin/tools/{key}", admin(func(w http.ResponseWriter, r *http.Request) {
		redirect("/manager/tools/"+r.PathValue("key"))(w, r)
	}))

	// Jobs admin page (visibility, tags — schedule/run lives in Manager)
	mux.Handle("GET /admin/jobs", admin(h.adminJobsPage))
	mux.Handle("GET /admin/jobs/{key}", admin(func(w http.ResponseWriter, r *http.Request) {
		redirect("/manager/jobs/"+r.PathValue("key"))(w, r)
	}))

	// Plugins: sources, install/upload, updates, enable/disable for every
	// plugin kind. The page hosts the manager SPA's plugins view; its JSON
	// API stays at /manager/api/plugins (admin-gated per action there).
	mux.Handle("GET /admin/plugins", admin(h.pluginsPage))

	// Job actions
	mux.Handle("POST /admin/jobs/{path}/disabled", admin(h.setJobDisabled))
	mux.Handle("POST /admin/jobs/{path}/tags", admin(h.setJobTags))

	// People & usage: who still logs in, through which channel, on what.
	// Admin-only — it names every account and what they touched.
	mux.Handle("GET /admin/analytics", admin(h.analyticsPage))
	// Audit: Code Mode script runs and every connector call, with who,
	// where and how it ended. Hosts the manager SPA's audit views.
	mux.Handle("GET /admin/audit", admin(h.auditPage))
	mux.Handle("GET /admin/analytics/users.json", admin(h.analyticsUsersJSON))
	// The token ledger, same report the providers page reads.
	mux.Handle("GET /admin/analytics/ledger/", admin(h.analyticsLedgerJSON))
	mux.Handle("GET "+spaAssetBase, admin(h.spaAssetHandler))

	mux.Handle("GET /admin/tags", admin(h.tagsPage))
	mux.Handle("GET /admin/advanced", admin(h.configsHubPage))
	mux.Handle("GET /admin/advanced/network", admin(h.networkPage))
	mux.Handle("POST /admin/advanced/network", admin(h.updateNetwork))
	mux.Handle("GET /admin/advanced/authentication", admin(h.ssoPage))
	mux.Handle("GET /admin/advanced/sso", admin(h.ssoPage))
	mux.Handle("POST /admin/advanced/sso/policy", admin(h.updateSSOPolicy))
	mux.Handle("POST /admin/advanced/sso/{provider}", admin(h.updateSSO))

	// Software Update: version, self-update (SSE progress), apply+restart, auto-update toggle.
	mux.Handle("GET /admin/advanced/software-update", admin(h.systemPage))
	mux.Handle("GET /admin/advanced/software-update/status", admin(h.systemUpdateStatus))
	mux.Handle("POST /admin/advanced/software-update/check", admin(h.systemUpdateCheck))
	mux.Handle("POST /admin/advanced/software-update/apply", admin(h.systemUpdateApply))
	mux.Handle("GET /admin/advanced/software-update/serving", admin(h.systemServingInfo))
	mux.Handle("GET /admin/advanced/software-update/serving/stream", admin(h.systemServingStream))
	mux.Handle("POST /admin/advanced/software-update/swap", admin(h.systemSwapNow))
	mux.Handle("POST /admin/advanced/software-update/restart", admin(h.systemRestartNow))
	mux.Handle("POST /admin/advanced/software-update/auto-update", admin(h.systemSetAutoUpdate))
	mux.Handle("POST /admin/advanced/software-update/swap-wait-for", admin(h.systemSetSwapWaitFor))

	// Variables (app-level configs)
	mux.Handle("GET /admin/variables", admin(h.variablesPage))
	mux.Handle("POST /admin/variables/{key}", admin(h.setVariable))
	mux.Handle("POST /admin/variables/{key}/regenerate", admin(h.regenerateVariable))
	mux.Handle("GET /admin/variables/lan-ips", admin(h.lanIPs))

	// User actions
	mux.Handle("POST /admin/users/create", admin(h.createUser))
	// Impersonation: "view as" a user, and switch back. Admin-only; the
	// handler additionally refuses admin targets.
	mux.Handle("POST /admin/users/{id}/impersonate", admin(h.startImpersonation))
	// Stop is NOT admin-gated: while impersonating, the session IS the target
	// user, so an admin-only route would trap them with no way back.
	mux.Handle("POST /admin/impersonate/stop", sessionMidd.RequireAuth(http.HandlerFunc(h.stopImpersonation)))
	mux.Handle("POST /admin/users/{id}/approve", admin(h.approveUser))
	mux.Handle("POST /admin/users/{id}/sessions/revoke", admin(h.revokeUserSessions))
	mux.Handle("POST /admin/users/{id}/passkeys/reset", admin(h.resetUserPasskeys))
	mux.Handle("POST /admin/users/{id}/unapprove", admin(h.unapproveUser))
	mux.Handle("POST /admin/users/{id}/role", admin(h.setRole))
	mux.Handle("POST /admin/users/{id}/tags", admin(h.setUserTags))

	// Tool actions (admin-only permission management)
	mux.Handle("POST /admin/tools/{path}/visibility", admin(h.setToolVisibility))
	mux.Handle("POST /admin/tools/{path}/tags", admin(h.setToolTags))
	mux.Handle("POST /admin/tools/{path}/disabled", admin(h.setToolDisabled))

	// Tag CRUD
	mux.Handle("GET /admin/tags.json", admin(h.listTagsJSON))
	// Access reach: who can actually see one tag-gated item, and what one tag
	// opens. Read-only JSON behind the badge / "i" button on every listing.
	mux.Handle("GET /admin/access/users", admin(h.accessUsersPage))
	mux.Handle("GET /admin/tags/{id}/usage", admin(h.tagUsagePage))
	mux.Handle("POST /admin/tags", admin(h.createTag))
	mux.Handle("POST /admin/tags/{id}/update", admin(h.updateTag))
	mux.Handle("POST /admin/tags/{id}/delete", admin(h.deleteTag))

	// Connector instance management (cross-definition list).
	mux.Handle("GET /admin/connectors", admin(h.connectorsAdminPage))
	mux.Handle("POST /admin/connectors/{id}/tags", admin(h.setConnectorTagsAdmin))
	mux.Handle("POST /admin/connectors/{id}/owner", admin(h.setConnectorOwner))
	mux.Handle("POST /admin/connectors/{id}/accounts/{accountID}/tags", admin(h.setConnectorAccountTagsAdmin))

	// Projects, Workflows, Skills — ownership/access tag management.
	mux.Handle("GET /admin/projects", admin(h.projectsAdminPage))

	// Schedules: which user each scheduled fire runs as. Admin-only, because
	// run-as decides whose access a job borrows.
	mux.Handle("GET /admin/schedule", admin(h.schedulesAdminPage))
	mux.Handle("POST /admin/schedule/{id}/run-as", admin(h.setScheduleRunAs))
	mux.Handle("POST /admin/schedule/{id}/owner", admin(h.setScheduleOwner))
	mux.Handle("POST /admin/projects/{id}/tags", admin(h.setProjectTags))
	mux.Handle("POST /admin/projects/{id}/owner", admin(h.setProjectOwner))
	mux.Handle("POST /admin/projects-trash/{key}/restore", admin(h.restoreDeletedProject))

	mux.Handle("GET /admin/workflows", admin(h.workflowsAdminPage))
	mux.Handle("POST /admin/workflows/{id}/tags", admin(h.setWorkflowTags))
	mux.Handle("POST /admin/workflows/{id}/owner", admin(h.setWorkflowOwner))

	mux.Handle("GET /admin/skills", admin(h.skillsAdminPage))
	mux.Handle("POST /admin/skills/{name}/tags", admin(h.setSkillTags))

	// Provider sharing: who may SEE an instance (access tags, empty =
	// everyone) and who may RECONNECT it (manage tags, empty = admins).
	mux.Handle("GET /admin/providers", admin(h.providersAdminPage))
	mux.Handle("POST /admin/providers/{type}/{name}/access-tags", admin(h.setProviderAccessTags))
	mux.Handle("POST /admin/providers/{type}/{name}/manage-tags", admin(h.setProviderManageTags))
	mux.Handle("POST /admin/providers/{type}/{name}/owner", admin(h.setProviderOwner))

	mux.Handle("GET /admin/data-tables", admin(h.dataTablesAdminPage))
	mux.Handle("GET /admin/team-agents", admin(h.teamAgentsAdminPage))
	mux.Handle("POST /admin/team-agents/{id}/tags", admin(h.setTeamAgentTags))
	mux.Handle("POST /admin/data-tables/{slug}/tags", admin(h.setDataTableTags))

	// Personal access tokens (admin override view). PATs authenticate
	// any wick HTTP API — MCP is just one caller — so the surface is
	// /admin/access-tokens, not /admin/mcp.
	mux.Handle("GET /admin/access-tokens", admin(h.accessTokensAdminPage))
	mux.Handle("POST /admin/access-tokens/{id}/revoke", admin(h.revokeTokenAdmin))

	// Plugin test requests: the admin page decides, the /api routes are the
	// CLI side (PAT bearer) a locally run plugin binary talks to.
	mux.Handle("GET /admin/plugins/dev-mode", admin(h.pluginTestsPage))
	mux.Handle("POST /admin/plugins/dev-mode/settings", admin(h.pluginTestsSettings))
	mux.Handle("POST /admin/plugins/dev-mode/{id}/{action}", admin(h.pluginTestDecide))
	mux.HandleFunc("POST /api/plugin-tests", h.apiPluginTestCreate)
	mux.HandleFunc("GET /api/plugin-tests/{id}", h.apiPluginTestGet)
	mux.HandleFunc("POST /api/plugin-tests/{id}/config", h.apiPluginTestConfig)
	mux.HandleFunc("POST /api/plugin-tests/{id}/run", h.apiPluginTestRun)

	// OAuth connected apps (admin override view).
	mux.Handle("GET /admin/connections", admin(h.connectionsAdminPage))
	mux.Handle("POST /admin/connections/{userID}/{clientID}/disconnect", admin(h.disconnectGrantAdmin))
}

// ── Dashboard ──────────────────────────────────────────────────

func (h *Handler) dashboardPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)

	jobs, _ := h.svc.ListJobs(ctx)
	running := 0
	enabled := 0
	for _, j := range jobs {
		if j.Enabled {
			enabled++
		}
		if j.LastStatus == entity.JobStatusRunning {
			running++
		}
	}

	totalConfigs, missingTotal, entries := h.gatherMissing(ctx, jobs)

	conns, _ := h.connectors.List(ctx)
	disabledConns := 0
	for _, c := range conns {
		if c.Disabled {
			disabledConns++
		}
	}
	tokens, _ := h.tokens.ListAllActive(ctx)
	grants, _ := h.oauth.ListAllGrants(ctx)

	stats := view.DashboardStats{
		TotalJobs:          len(jobs),
		EnabledJobs:        enabled,
		RunningJobs:        running,
		TotalTools:         h.countTools(),
		TotalConfigs:       totalConfigs,
		MissingConfigs:     missingTotal,
		TotalConnectors:    len(conns),
		DisabledConnectors: disabledConns,
		ActiveTokens:       len(tokens),
		ConnectedApps:      len(grants),
	}
	view.DashboardPage(stats, entries, user).Render(ctx, w)
}

func (h *Handler) countTools() int {
	n := 0
	for _, t := range h.toolsNow() {
		if strings.HasPrefix(t.Path, "/tools/") {
			n++
		}
	}
	return n
}

func (h *Handler) gatherMissing(ctx context.Context, jobs []entity.Job) (total int, missing int, entries []view.MissingEntry) {
	// App-level variables
	vars := h.configs.ListOwned("")
	total += len(vars)
	if keys := requiredMissingKeys(vars); len(keys) > 0 {
		entries = append(entries, view.MissingEntry{
			Scope:   "variables",
			Name:    "App variables",
			Icon:    "🔧",
			URL:     "/admin/variables",
			Missing: keys,
		})
		missing += len(keys)
	}

	// Tools — link to manager for config editing
	for _, t := range h.toolsNow() {
		if !strings.HasPrefix(t.Path, "/tools/") {
			continue
		}
		rows := h.configs.ListOwned(t.Key)
		total += len(rows)
		if keys := requiredMissingKeys(rows); len(keys) > 0 {
			entries = append(entries, view.MissingEntry{
				Scope:   "tool",
				Key:     t.Key,
				Name:    t.Name,
				Icon:    t.Icon,
				URL:     "/manager/tools/" + t.Key,
				Missing: keys,
			})
			missing += len(keys)
		}
	}

	// Jobs — link to manager
	for _, j := range jobs {
		rows := h.configs.ListOwned(j.Key)
		total += len(rows)
		if keys := requiredMissingKeys(rows); len(keys) > 0 {
			entries = append(entries, view.MissingEntry{
				Scope:   "job",
				Key:     j.Key,
				Name:    j.Name,
				Icon:    j.Icon,
				URL:     "/manager/jobs/" + j.Key,
				Missing: keys,
			})
			missing += len(keys)
		}
	}
	return
}

func requiredMissingKeys(rows []entity.Config) []string {
	values := make(map[string]string, len(rows))
	for _, v := range rows {
		values[v.Key] = v.Value
	}
	var out []string
	for _, v := range rows {
		if !v.Required || v.Value != "" {
			continue
		}
		// A field required only under a visible_when condition (e.g. token
		// when auth_mode=token) is not "missing" while that condition is
		// false — it is hidden and irrelevant to the current mode.
		if !entity.VisibleWhenMatches(v.VisibleWhen, values) {
			continue
		}
		out = append(out, v.Key)
	}
	return out
}

// ── Variables ──────────────────────────────────────────────────

func (h *Handler) variablesPage(w http.ResponseWriter, r *http.Request) {
	user := login.GetUser(r.Context())
	editKey := r.URL.Query().Get("edit")
	all := h.configs.List()
	rows := all[:0:len(all)]
	for _, r := range all {
		if !r.Hidden {
			rows = append(rows, r)
		}
	}
	view.VariablesPage(rows, editKey, user).Render(r.Context(), w)
}

// setAdminVariable applies the same policy checks from Variables and SSO.
func (h *Handler) setAdminVariable(r *http.Request, key, value string) error {
	if key == configs.KeyPasskeySensitiveRequired && strings.TrimSpace(value) != "" {
		if !h.configs.PasskeyEnabled() {
			return errors.New("enable passkeys first")
		}
		u := login.GetUser(r.Context())
		if u == nil || h.midd == nil {
			return errors.New("an enrolled admin is required")
		}
		if _, pk := h.midd.SessionCounts(r.Context(), []string{u.ID}); pk[u.ID] == 0 {
			return errors.New("register a passkey on your account before requiring sensitive passkeys")
		}
	}

	if key == configs.KeySSORequired && value == "true" && (h.sso == nil || !h.sso.AnyEnabled()) {
		return errors.New("configure and test an SSO provider before requiring SSO")
	}
	if key == configs.KeyPasskeyLogin && value == "true" && !h.configs.PasskeyEnabled() {
		return errors.New("enable passkeys before allowing sign-in with a passkey")
	}
	if key == configs.KeyPasskeyRequired && value == "true" {
		if !h.configs.PasskeyEnabled() {
			return errors.New("enable passkeys before requiring them")
		}
		// Proof that enrolment works on this install (HTTPS app URL, a
		// browser that supports passkeys), and that the admin turning it
		// on is not the first one sent to the enrol page.
		if u := login.GetUser(r.Context()); u != nil && h.midd != nil {
			if _, pk := h.midd.SessionCounts(r.Context(), []string{u.ID}); pk[u.ID] == 0 {
				return errors.New("register a passkey on your own account (Profile › Passkeys) before requiring them for everyone")
			}
		}
	}
	return h.configs.Set(r.Context(), key, value)
}

func (h *Handler) setVariable(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if key == configs.KeySSORequired || key == configs.KeyPasskeyEnabled || key == configs.KeyPasskeyReverifyHours || key == configs.KeyPasskeyRequired || key == configs.KeyPasskeyLogin || key == configs.KeyPasskeySensitiveRequired || key == configs.KeyPasskeyPeriodicReverify {
		if err := http.NewCrossOriginProtection().Check(r); err != nil {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
	}
	value := r.FormValue("value")
	if err := h.setAdminVariable(r, key, value); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin/variables", http.StatusFound)
}

func (h *Handler) networkPage(w http.ResponseWriter, r *http.Request) {
	if !isTermuxHost() {
		http.NotFound(w, r)
		return
	}
	view.NetworkPage(h.configs.Get(configs.KeyDNSServers), login.GetUser(r.Context())).Render(r.Context(), w)
}

func (h *Handler) updateNetwork(w http.ResponseWriter, r *http.Request) {
	if !isTermuxHost() {
		http.NotFound(w, r)
		return
	}
	var dnsServers string
	switch r.FormValue("dns_provider") {
	case "google":
		dnsServers = "8.8.8.8,8.8.4.4"
	case "cloudflare":
		dnsServers = "1.1.1.1,1.0.0.1"
	case "custom":
		servers := strings.FieldsFunc(r.FormValue("dns_custom"), func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n'
		})
		if len(servers) == 0 || len(servers) > 4 {
			http.Error(w, "custom DNS requires 1 to 4 IP addresses", http.StatusBadRequest)
			return
		}
		for _, server := range servers {
			if net.ParseIP(server) == nil {
				http.Error(w, "custom DNS contains an invalid IP address", http.StatusBadRequest)
				return
			}
		}
		dnsServers = strings.Join(servers, ",")
	default:
		http.Error(w, "invalid DNS provider", http.StatusBadRequest)
		return
	}
	if err := h.configs.Set(r.Context(), configs.KeyDNSServers, dnsServers); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin/advanced/network?saved=1", http.StatusFound)
}

func (h *Handler) regenerateVariable(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if err := h.configs.Regenerate(r.Context(), key); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin/variables", http.StatusFound)
}

// ── Page handlers ──────────────────────────────────────────────

func (h *Handler) usersPage(w http.ResponseWriter, r *http.Request) {
	h.renderUsers(w, r, view.UserCreateResult{})
}

// renderUsers renders the admin users page. created carries the one-time
// outcome of an "Add user" submit (generated password or error) so the
// create handler can render the result inline — a POST→GET redirect
// would drop the plaintext password, which we surface only once.
func (h *Handler) renderUsers(w http.ResponseWriter, r *http.Request, created view.UserCreateResult) {
	currentUser := login.GetUser(r.Context())
	users, err := h.repo.ListUsers(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	allTags, _ := h.repo.ListTags(r.Context())
	h.repo.ResolveOwnerDisplayNames(r.Context(), allTags)
	// Strip System tags from the user picker — they're code-owned and
	// rejected by SetUserTags. Other admin surfaces (tools, jobs,
	// connectors) keep them so admins can still see them as labels.
	pickerTags := make([]*entity.Tag, 0, len(allTags))
	for _, t := range allTags {
		if t.IsSystem {
			continue
		}
		pickerTags = append(pickerTags, t)
	}
	adminCount, _ := h.repo.CountAdmins(r.Context())
	// Accounts a channel created but could not identify (no email reported, so
	// nothing to match on) are offered a merge instead of a plain approval:
	// approving one on its own would leave that person holding two accounts.
	//
	// The target list is built once and shared by every such row — every
	// candidate has the same set of possible destinations.
	mergeTargets := make([]view.MergeTarget, 0, len(users))
	for _, u := range users {
		// Only approved, real accounts can receive a merge. A pending or
		// synthetic destination would just move the problem.
		if !u.Approved || isChannelPlaceholderEmail(u.Email) {
			continue
		}
		label := u.Name
		if label == "" {
			label = u.Email
		} else {
			label = label + " (" + u.Email + ")"
		}
		mergeTargets = append(mergeTargets, view.MergeTarget{ID: u.ID, Label: label})
	}

	userIDs := make([]string, len(users))
	for i, u := range users {
		userIDs[i] = u.ID
	}
	var sessionCounts, passkeyCounts map[string]int
	if h.midd != nil {
		sessionCounts, passkeyCounts = h.midd.SessionCounts(r.Context(), userIDs)
	}
	items := make([]view.UserRow, len(users))
	for i, u := range users {
		ids, _ := h.repo.GetUserTagIDs(r.Context(), u.ID)
		needsMerge := !u.Approved && isChannelPlaceholderEmail(u.Email)
		row := view.UserRow{
			User:       u,
			TagIDs:     ids,
			NeedsMerge: needsMerge,
			Self:       currentUser != nil && currentUser.ID == u.ID,
			Sessions:   sessionCounts[u.ID],
			Passkeys:   passkeyCounts[u.ID],
		}
		if needsMerge {
			row.MergeTargets = mergeTargets
		}
		items[i] = row
	}
	view.UsersPage(items, pickerTags, currentUser, int(adminCount), created).Render(r.Context(), w)
}

// createUser provisions a new user with an auto-generated password and
// re-renders the users page with that password shown once in a banner.
func (h *Handler) createUser(w http.ResponseWriter, r *http.Request) {
	user, password, err := h.auth.AdminCreateUser(r.Context(), r.FormValue("email"), r.FormValue("name"))
	if err != nil {
		h.renderUsers(w, r, view.UserCreateResult{ErrMsg: err.Error()})
		return
	}
	h.renderUsers(w, r, view.UserCreateResult{Email: user.Email, Password: password})
}

func (h *Handler) toolsPage(w http.ResponseWriter, r *http.Request) {
	currentUser := login.GetUser(r.Context())

	var toolsOnly []tool.Tool
	for _, t := range h.toolsNow() {
		if strings.HasPrefix(t.Path, "/tools/") {
			toolsOnly = append(toolsOnly, t)
		}
	}

	paths := make([]string, len(toolsOnly))
	for i, t := range toolsOnly {
		paths[i] = t.Path
	}
	perms, _ := h.repo.ListToolPerms(r.Context(), paths)
	allTags, _ := h.repo.ListTags(r.Context())
	h.repo.ResolveOwnerDisplayNames(r.Context(), allTags)
	allTags = filterOutOwnerTags(allTags)

	items := make([]view.ToolRow, len(toolsOnly))
	for i, t := range toolsOnly {
		items[i] = view.ToolRow{
			Tool:        t,
			Visibility:  perms[i].Visibility,
			Disabled:    perms[i].Disabled,
			TagIDs:      perms[i].TagIDs,
			ConfigCount: len(h.configs.ListOwned(t.Key)),
		}
	}
	// Reach badge: a tool set to public visibility is reachable without a
	// login at all, which outranks whatever its tags say.
	access := h.accessSummaries(r.Context(), paths)
	h.personalToolReach(r.Context(), perms, access)
	for i := range items {
		sum := access[items[i].Tool.Path]
		sum.Anyone = items[i].Visibility == entity.VisibilityPublic
		items[i].Access = sum
		items[i].TagNames = view.TagNames(allTags, items[i].TagIDs)
	}
	view.ToolsPage(items, allTags, currentUser).Render(r.Context(), w)
}

func (h *Handler) tagsPage(w http.ResponseWriter, r *http.Request) {
	currentUser := login.GetUser(r.Context())
	tags, err := h.repo.ListTags(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	editID := r.URL.Query().Get("edit")
	// Per-tag counters: how many people carry it, how many things it opens.
	// A failed lookup renders as zeroes rather than failing the page — the
	// counters are decoration on a page whose real job is renaming tags.
	usage := map[string]view.TagCounts{}
	if counts, err := h.repo.TagUsageCounts(r.Context()); err == nil {
		for id, u := range counts {
			usage[id] = view.TagCounts{Users: u.UserCount, Items: u.ItemCount}
		}
	}
	view.TagsPage(filterOutOwnerTags(tags), currentUser, editID, usage).Render(r.Context(), w)
}

// ── User action handlers ───────────────────────────────────────

func (h *Handler) approveUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.repo.SetApproved(r.Context(), id, true); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Announce the approval. Fired after the write succeeds and deliberately
	// not allowed to fail the request: the account IS approved either way, and
	// a failed notice must not look to the admin like a failed approval.
	if h.onUserApproved != nil {
		h.onUserApproved(r.Context(), id)
	}
	redirectOrNoContent(w, r, "/admin/users")
}

// revokeUserSessions signs every browser of a user out (lost laptop, left
// the team). Takes effect within the session cache window (~30s).
func (h *Handler) revokeUserSessions(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	n, err := h.midd.RevokeAllSessions(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Warn().Str("admin_id", userIDOf(login.GetUser(r.Context()))).Str("target_id", id).Int64("sessions", n).Msg("admin: signed a user's devices out")
	redirectOrNoContent(w, r, "/admin/users")
}

// resetUserPasskeys removes every passkey of a user and signs them out, so a
// person who lost their passkey can sign in again and enrol a new one.
func (h *Handler) resetUserPasskeys(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	n, err := h.midd.ResetPasskeys(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Warn().Str("admin_id", userIDOf(login.GetUser(r.Context()))).Str("target_id", id).Int64("passkeys", n).Msg("admin: reset a user's passkeys")
	redirectOrNoContent(w, r, "/admin/users")
}

// SetOnUserApproved wires the post-approval notice hook. Called once at boot.
func (h *Handler) SetOnUserApproved(fn func(ctx context.Context, userID string)) {
	h.onUserApproved = fn
}

func (h *Handler) unapproveUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.repo.SetApproved(r.Context(), id, false); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	redirectOrNoContent(w, r, "/admin/users")
}

func (h *Handler) setRole(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	role := entity.UserRole(r.FormValue("role"))
	if role != entity.RoleAdmin && role != entity.RoleUser {
		http.Error(w, "invalid role", http.StatusBadRequest)
		return
	}
	if err := h.repo.SetRole(r.Context(), id, role); err != nil {
		if errors.Is(err, ErrLastAdmin) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	redirectOrNoContent(w, r, "/admin/users")
}

func (h *Handler) setUserTags(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ids, ok := tagIDsFromForm(r)
	if !ok {
		refuseUnreadableTagForm(w)
		return
	}
	if err := h.repo.SetUserTags(r.Context(), id, ids); err != nil {
		if errors.Is(err, ErrUserNotApproved) || errors.Is(err, ErrSystemTagAssignment) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	redirectOrNoContent(w, r, "/admin/users")
}

// ── Job page handler ──────────────────────────────────────────

func (h *Handler) adminJobsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	jobs, err := h.svc.ListJobs(ctx)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	paths := make([]string, len(jobs))
	for i, j := range jobs {
		paths[i] = "/jobs/" + j.Key
	}
	perms, err := h.repo.ListToolPerms(ctx, paths)
	if err != nil {
		http.Error(w, "cannot load tag assignments: "+err.Error(), http.StatusInternalServerError)
		return
	}
	allTags, _, tagsOK := h.tagPageData(w, r, nil)
	if !tagsOK {
		return
	}
	allTags = filterOutOwnerTags(allTags)

	systemTagIDs := make(map[string]bool)
	for _, t := range allTags {
		if t.IsSystem {
			systemTagIDs[t.ID] = true
		}
	}

	rows := make([]view.JobRow, len(jobs))
	for i, j := range jobs {
		isSystem := false
		for _, id := range perms[i].TagIDs {
			if systemTagIDs[id] {
				isSystem = true
				break
			}
		}
		rows[i] = view.JobRow{
			Job:         j,
			Disabled:    perms[i].Disabled,
			IsSystem:    isSystem,
			TagIDs:      perms[i].TagIDs,
			ConfigCount: len(h.configs.ListOwned(j.Key)),
		}
	}
	access := h.accessSummaries(ctx, paths)
	for i := range rows {
		rows[i].Access = access["/jobs/"+rows[i].Job.Key]
		rows[i].TagNames = view.TagNames(allTags, rows[i].TagIDs)
	}
	view.AdminJobsPage(rows, allTags, user).Render(ctx, w)
}

// ── Job action handlers ────────────────────────────────────────

func (h *Handler) setJobDisabled(w http.ResponseWriter, r *http.Request) {
	path := "/jobs/" + r.PathValue("path")
	if isSystem, _ := h.repo.HasSystemTag(r.Context(), path); isSystem {
		http.Error(w, ErrSystemEntityImmutable.Error(), http.StatusBadRequest)
		return
	}
	disabled := boolParam(r, "disabled")
	if err := h.repo.SetToolDisabled(r.Context(), path, disabled); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/jobs", http.StatusFound)
}

func (h *Handler) setJobTags(w http.ResponseWriter, r *http.Request) {
	path := "/jobs/" + r.PathValue("path")
	if isSystem, _ := h.repo.HasSystemTag(r.Context(), path); isSystem {
		http.Error(w, ErrSystemEntityImmutable.Error(), http.StatusBadRequest)
		return
	}
	ids, ok := tagIDsFromForm(r)
	if !ok {
		refuseUnreadableTagForm(w)
		return
	}
	if err := h.repo.SetToolTags(r.Context(), path, ids); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/jobs", http.StatusFound)
}

// ── Tool action handlers ───────────────────────────────────────

func (h *Handler) setToolVisibility(w http.ResponseWriter, r *http.Request) {
	path := "/tools/" + r.PathValue("path")
	vis := entity.ToolVisibility(r.FormValue("visibility"))
	if vis != entity.VisibilityPublic && vis != entity.VisibilityPrivate {
		http.Error(w, "invalid visibility", http.StatusBadRequest)
		return
	}
	if err := h.repo.SetToolVisibility(r.Context(), path, vis); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	redirectOrNoContent(w, r, "/admin/tools")
}

func (h *Handler) setToolDisabled(w http.ResponseWriter, r *http.Request) {
	path := "/tools/" + r.PathValue("path")
	disabled := boolParam(r, "disabled")
	if err := h.repo.SetToolDisabled(r.Context(), path, disabled); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	redirectOrNoContent(w, r, "/admin/tools")
}

func (h *Handler) setToolTags(w http.ResponseWriter, r *http.Request) {
	path := "/tools/" + r.PathValue("path")
	ids, ok := tagIDsFromForm(r)
	if !ok {
		refuseUnreadableTagForm(w)
		return
	}
	if err := h.repo.SetToolTags(r.Context(), path, ids); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	redirectOrNoContent(w, r, "/admin/tools")
}

// ── Tag CRUD handlers ──────────────────────────────────────────

func (h *Handler) listTagsJSON(w http.ResponseWriter, r *http.Request) {
	tags, err := h.repo.ListTags(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]map[string]any, len(tags))
	for i, t := range tags {
		out[i] = tagToMap(t)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func (h *Handler) createTag(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	isGroup := boolParam(r, "is_group")
	isFilter := boolParam(r, "is_filter")
	tag, err := h.repo.CreateTag(r.Context(), name, isGroup, isFilter)
	if err != nil {
		if errors.Is(err, ErrTagNameTaken) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(tagToMap(tag))
		return
	}
	http.Redirect(w, r, "/admin/tags", http.StatusFound)
}

func (h *Handler) updateTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := strings.TrimSpace(r.FormValue("name"))
	desc := r.FormValue("description")
	isGroup := boolParam(r, "is_group")
	isFilter := boolParam(r, "is_filter")
	sortOrder, _ := strconv.Atoi(r.FormValue("sort_order"))
	if err := h.repo.UpdateTag(r.Context(), id, name, desc, isGroup, isFilter, sortOrder); err != nil {
		if errors.Is(err, ErrTagNameTaken) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin/tags", http.StatusFound)
}

func (h *Handler) deleteTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.repo.DeleteTag(r.Context(), id); err != nil {
		if errors.Is(err, ErrSystemTagImmutable) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/tags", http.StatusFound)
}

// ── helpers ───────────────────────────────────────────────────

func dedupNonEmpty(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

func boolParam(r *http.Request, key string) bool {
	v := r.FormValue(key)
	return v == "on" || v == "true" || v == "1"
}

func tagToMap(t *entity.Tag) map[string]any {
	return map[string]any{
		"id":          t.ID,
		"name":        t.Name,
		"description": t.Description,
		"is_group":    t.IsGroup,
		"is_filter":   t.IsFilter,
		"sort_order":  t.SortOrder,
	}
}

// channelPlaceholderDomain marks the synthetic address given to an account from
// a channel that reports no email (Telegram). Mirrors
// channelidentity.PlaceholderEmail; pinned equal by a test.
const channelPlaceholderDomain = "@channel.local"

// isChannelPlaceholderEmail reports whether an address is one wick invented for
// an unidentifiable channel sender, rather than a real contact address.
func isChannelPlaceholderEmail(email string) bool {
	return strings.HasSuffix(email, channelPlaceholderDomain)
}

// SetToolsSource makes the handler read its tool list from fn on every use
// instead of the slice given to NewHandler, so a tool plugin loaded or
// unloaded while wick runs is listed (or not) without a restart.
func (h *Handler) SetToolsSource(fn func() []tool.Tool) *Handler {
	h.toolsFn = fn
	return h
}

func (h *Handler) toolsNow() []tool.Tool {
	if h.toolsFn != nil {
		return h.toolsFn()
	}
	return h.tools
}
