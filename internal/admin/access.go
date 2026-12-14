package admin

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	adminview "github.com/yogasw/wick/internal/admin/view"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/adminscope"
)

// Access reach — "who can actually see this thing".
//
// Every tag-gated surface in the admin panel (tools, jobs, connectors and
// their accounts, projects, workflows, skills, data tables, providers) hangs
// its access tags off the same tool_tags table, so the answer to "who reaches
// this row" is one shape for all of them:
//
//   - no FILTER tag on the row  → PUBLIC: every approved user reaches it
//   - ≥1 filter tag             → RESTRICTED: only users carrying one of them
//
// The number is what an admin actually wants on screen — "restricted" with no
// hint of how many people that is reads the same whether it means two people
// or the whole company, and a restricted row that reaches ZERO users is
// almost always a mistake nobody notices.

// accessKinds maps the tool_path namespace to a human label, used by the tag
// usage breakdown. Paths outside this map fall back to the raw namespace.
var accessKinds = map[string]string{
	"tools":              "Tools",
	"jobs":               "Jobs",
	"connectors":         "Connectors",
	"connector-accounts": "Connected accounts",
	"manager":            "Connector types",
	"projects":           "Projects",
	"workflows":          "Workflows",
	"skills":             "Skills",
	"data-tables":        "Data Tables",
	"providers":          "Providers",
	"team-agents":        "Team agents",
}

// accessKindsOne is the SINGULAR of each label, for prose: the modal says
// "no access tag on this tool", not "on this tools".
var accessKindsOne = map[string]string{
	"tools":              "tool",
	"jobs":               "job",
	"connectors":         "connector",
	"connector-accounts": "connected account",
	"manager":            "connector type",
	"projects":           "project",
	"workflows":          "workflow",
	"skills":             "skill",
	"data-tables":        "data table",
	"providers":          "provider",
	"team-agents":        "Team agent",
}

// accessKindOneOf is accessKindOf in the singular, for a sentence.
func accessKindOneOf(path string) string {
	ns := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 2)[0]
	if label, ok := accessKindsOne[ns]; ok {
		return label
	}
	return "item"
}

// accessKindOf names the surface a tool_path belongs to ("/jobs/foo" → Jobs).
func accessKindOf(path string) string {
	ns := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 2)[0]
	if label, ok := accessKinds[ns]; ok {
		return label
	}
	if ns == "" {
		return "Other"
	}
	return ns
}

// accessSummaries resolves the reach of every given path in one round trip and
// returns it keyed by path, ready to hand to adminview.AccessBadge. Paths with
// no row in the map are public by definition (no tags), so callers can index
// the map directly and get the right zero value.
// accessSpec is one row to summarise: its tag path plus the ownership facts
// an owner-scoped surface needs. Path alone is enough for tools/jobs/
// connectors/providers; projects, data tables, workflows and skills also need
// to know who owns the thing.
type accessSpec struct {
	Path       string
	ResourceID string // the id an "owner:<id>" tag would name
	OwnerID    string // the creator recorded on the row, when there is one
}

// accessSummaries is the badge for surfaces where the path says everything.
func (h *Handler) accessSummaries(ctx context.Context, paths []string) map[string]adminview.AccessSummary {
	specs := make([]accessSpec, 0, len(paths))
	for _, p := range paths {
		specs = append(specs, accessSpec{Path: p})
	}
	return h.accessSummariesFor(ctx, specs)
}

// accessSummariesFor resolves the reach of each row under ITS OWN surface
// rule (see accessRules). One query for the tag holders, one for the admins,
// one for the owner tags — not one per row.
func (h *Handler) accessSummariesFor(ctx context.Context, specs []accessSpec) map[string]adminview.AccessSummary {
	out := make(map[string]adminview.AccessSummary, len(specs))
	total, totalErr := h.repo.ApprovedUserCount(ctx)
	if totalErr != nil {
		// The count could not be read. Rendering 0 here would say "nobody
		// has access", which is the one answer a database hiccup must never
		// be allowed to give.
		for _, sp := range specs {
			out[sp.Path] = adminview.AccessSummary{Path: sp.Path, Unknown: true}
		}
		return out
	}

	paths := make([]string, 0, len(specs))
	ownerTagNames := make([]string, 0, len(specs))
	for _, sp := range specs {
		paths = append(paths, sp.Path)
		if sp.ResourceID != "" {
			ownerTagNames = append(ownerTagNames, "owner:"+sp.ResourceID)
		}
	}

	sets, err := h.repo.AccessUserIDs(ctx, paths)
	if err != nil {
		for _, sp := range specs {
			out[sp.Path] = adminview.AccessSummary{Path: sp.Path, Unknown: true}
		}
		return out
	}
	owners, ownerErr := h.repo.OwnerTagHolders(ctx, ownerTagNames)
	admins, adminErr := h.repo.AdminUsers(ctx)

	for _, sp := range specs {
		rule := ruleFor(sp.Path)
		tagHolders, tagged := sets[sp.Path]

		sum := adminview.AccessSummary{Path: sp.Path, TotalUser: total}
		// Tags that the reader never consults are not access. Saying so on
		// the badge is the only way an admin finds out that the picker on
		// that page does nothing.
		sum.TagsInert = tagged && !rule.FilterTagsGrant

		if rule.UntaggedIsPublic && !tagged {
			sum.Public = true
			out[sp.Path] = sum
			continue
		}

		reach := map[string]bool{}
		if tagged && rule.FilterTagsGrant {
			for id := range tagHolders {
				reach[id] = true
			}
		}
		if rule.OwnerScoped {
			sum.OwnerScoped = true
			if sp.OwnerID != "" {
				reach[sp.OwnerID] = true
			}
			if ownerErr == nil && sp.ResourceID != "" {
				for _, u := range owners["owner:"+sp.ResourceID] {
					reach[u.ID] = true
				}
			}
		}
		if adminErr == nil && h.adminBypassFor(sp.Path) {
			for _, a := range admins {
				reach[a.ID] = true
			}
		}
		sum.UserCount = len(reach)
		out[sp.Path] = sum
	}
	return out
}

// accessUsersPage serves GET /admin/access/users?path=… — the modal behind the
// reach number. Returns JSON; the page renders it client-side (the admin panel
// has no htmx, see layout.templ).
func (h *Handler) accessUsersPage(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" || !strings.HasPrefix(path, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path is required"})
		return
	}
	// Connected accounts do not follow the plain tag rule — see
	// accountAccessUsers — so they get their own resolution.
	if strings.HasPrefix(path, connectors.AccountTagPath("")) {
		detail, err := h.accountAccessDetail(r.Context(), path)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, detail)
		return
	}
	if rule := ruleFor(path); rule.OwnerScoped {
		detail, err := h.ownerScopedDetail(r.Context(), path, rule)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, detail)
		return
	}
	detail, err := h.repo.AccessDetail(r.Context(), path)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	detail.Path = path
	detail.Kind = accessKindOf(path)
	detail.KindOne = accessKindOneOf(path)
	if !detail.Public {
		// A public item already lists everyone, admins included.
		detail.Users = h.withAdminBypass(r.Context(), path, detail.Users)
	}
	writeJSON(w, http.StatusOK, detail)
}

// tagUsagePage serves GET /admin/tags/{id}/usage — the "!" detail behind a
// tag's counters: which users carry it, and what it grants access to.
func (h *Handler) tagUsagePage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tag id is required"})
		return
	}
	usage, err := h.repo.TagUsageDetail(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// Group the granted items by surface so the modal reads as
	// "Connectors (3) · Jobs (1)" rather than a flat list of raw paths.
	byKind := map[string][]AccessItem{}
	for _, it := range usage.Items {
		it.Kind = accessKindOf(it.Path)
		byKind[it.Kind] = append(byKind[it.Kind], it)
	}
	kinds := make([]AccessItemGroup, 0, len(byKind))
	for kind, items := range byKind {
		sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
		kinds = append(kinds, AccessItemGroup{Kind: kind, Items: items})
	}
	sort.Slice(kinds, func(i, j int) bool { return kinds[i].Kind < kinds[j].Kind })
	usage.Groups = kinds
	usage.Items = nil
	writeJSON(w, http.StatusOK, usage)
}

// adminUser is the projection the access modals render — enough to recognise
// a person, nothing more. Email is already visible on /admin/users.
type adminUser struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Email    string   `json:"email"`
	Role     string   `json:"role"`
	Approved bool     `json:"approved"`
	ViaTags  []string `json:"via_tags"`
}

// AccessDetail answers "who reaches this one item, and how".
type AccessDetail struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	// KindOne is Kind in the singular, for the modal's sentence.
	KindOne string `json:"kind_one"`
	// Public: the item carries no filter tag, so every approved user reaches
	// it and Users lists all of them.
	Public bool     `json:"public"`
	Tags   []string `json:"tags"`
	// OwnerScoped: untagged here means owner-only, not everyone.
	OwnerScoped bool `json:"owner_scoped"`
	// TagsInert: the tags below are never read by this surface's visibility
	// check, so they grant nobody anything.
	TagsInert bool        `json:"tags_inert"`
	Users     []adminUser `json:"users"`
}

// AccessItem is one thing a tag grants access to.
type AccessItem struct {
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

// AccessItemGroup buckets a tag's granted items by surface.
type AccessItemGroup struct {
	Kind  string       `json:"kind"`
	Items []AccessItem `json:"items"`
}

// TagUsage is the counters shown on the Tags page plus the detail behind them.
type TagUsage struct {
	TagID     string            `json:"tag_id"`
	TagName   string            `json:"tag_name"`
	UserCount int               `json:"user_count"`
	ItemCount int               `json:"item_count"`
	Users     []adminUser       `json:"users,omitempty"`
	Items     []AccessItem      `json:"items,omitempty"`
	Groups    []AccessItemGroup `json:"groups,omitempty"`
}

// decorateResourceRows fills the reach badge and the search blob on a
// ResourcesAdminPage listing (Projects / Workflows / Skills / Data Tables).
// One call per page keeps the four handlers from each growing their own copy
// of the same two lookups.
func (h *Handler) decorateResourceRows(ctx context.Context, rows []adminview.ResourceAdminRow, allTags []*entity.Tag) []adminview.ResourceAdminRow {
	specs := make([]accessSpec, 0, len(rows))
	for _, r := range rows {
		specs = append(specs, accessSpec{Path: r.Path, ResourceID: r.ID, OwnerID: r.CreatedBy})
	}
	access := h.accessSummariesFor(ctx, specs)
	// One user lookup for the whole page, not one per row: the Owner column
	// names a person, and every row on every one of these surfaces resolves
	// its id out of the same map.
	names := h.userLabels(ctx)
	for i := range rows {
		rows[i].Access = access[rows[i].Path]
		rows[i].TagNames = adminview.TagNames(allTags, rows[i].TagIDs)
		rows[i].OwnerLabel = labelFor(names, rows[i].CreatedBy)
	}
	return rows
}

// ── Connected accounts ────────────────────────────────────────────────────
//
// An account's reach is NOT just "who carries its tags". connectors.
// AccountVisibleTo also lets in the person who connected it, the instance
// owner, admins (while admin_see_all_connectors is on) and — when the
// instance opted into AllowOthersSeeAccounts — everybody who can see the row
// at all. Counting only the tags would understate exactly the case that
// matters: who can post as this Slack identity.

// accountReasons labels why a user reaches an account, shown as the "via"
// chips in the modal.
const (
	reasonConnected = "connected it"
	reasonOwner     = "instance owner"
	reasonPool      = "pool shared"
)

// accountAccessUsers resolves the full set of people who can see — and
// therefore run as — one connected account, each with the reason(s) they get
// in. Order is stable: tag holders first, then the implicit grants.
func (h *Handler) accountAccessUsers(ctx context.Context, row entity.Connector, acc entity.ConnectorAccount) ([]adminUser, error) {
	merged := map[string]*adminUser{}
	order := []string{}
	add := func(u adminUser, reason string) {
		cur, ok := merged[u.ID]
		if !ok {
			if reason != "" {
				u.ViaTags = append(u.ViaTags, reason)
			}
			cp := u
			merged[u.ID] = &cp
			order = append(order, u.ID)
			return
		}
		if reason != "" && !containsString(cur.ViaTags, reason) {
			cur.ViaTags = append(cur.ViaTags, reason)
		}
	}

	// 1. Tagged share: an admin handed this one account to a team.
	detail, err := h.repo.AccessDetail(ctx, connectors.AccountTagPath(acc.ID))
	if err != nil {
		return nil, err
	}
	if !detail.Public { // Public here just means "no tags on the account".
		for _, u := range detail.Users {
			add(u, "")
		}
	}

	// 2. Whole pool shared by the instance's access policy.
	if row.AllowOthersSeeAccounts {
		rowDetail, err := h.repo.AccessDetail(ctx, "/connectors/"+row.ID)
		if err != nil {
			return nil, err
		}
		for _, u := range rowDetail.Users {
			add(u, reasonPool)
		}
	}

	// 3. The person who connected it, and the person who created the row.
	for _, pair := range []struct{ id, reason string }{
		{acc.WickUserID, reasonConnected},
		{row.CreatedBy, reasonOwner},
	} {
		if pair.id == "" {
			continue
		}
		u, err := h.repo.AdminUserByID(ctx, pair.id)
		if err != nil || u == nil {
			continue
		}
		add(*u, pair.reason)
	}

	// 4. Admins, but only while the knob that grants them the bypass is on —
	//    with it off an admin is scoped like anyone else here. Same rule and
	//    same wording as every other surface (adminBypassFor).
	if h.adminBypassFor(connectors.AccountTagPath(acc.ID)) {
		admins, err := h.repo.AdminUsers(ctx)
		if err == nil {
			reason := h.adminReason(connectors.AccountTagPath(acc.ID))
			for _, u := range admins {
				add(u, reason)
			}
		}
	}

	out := make([]adminUser, 0, len(order))
	for _, id := range order {
		out = append(out, *merged[id])
	}
	return out, nil
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// accountAccessDetail is the modal body for a connected account: the full set
// from accountAccessUsers, tagged with the reason each person gets in.
func (h *Handler) accountAccessDetail(ctx context.Context, path string) (AccessDetail, error) {
	out := AccessDetail{Path: path, Kind: accessKindOf(path), KindOne: accessKindOneOf(path)}
	accID := strings.TrimPrefix(path, connectors.AccountTagPath(""))
	if h.connectors == nil || accID == "" {
		return out, errNoAccount
	}
	acc, err := h.connectors.GetAccount(ctx, accID)
	if err != nil || acc == nil {
		return out, errNoAccount
	}
	row, err := h.connectors.Get(ctx, acc.ConnectorID)
	if err != nil || row == nil {
		return out, errNoAccount
	}
	tagDetail, err := h.repo.AccessDetail(ctx, path)
	if err != nil {
		return out, err
	}
	if !tagDetail.Public {
		out.Tags = tagDetail.Tags
	}
	users, err := h.accountAccessUsers(ctx, *row, *acc)
	if err != nil {
		return out, err
	}
	out.Users = users
	return out, nil
}

// errNoAccount keeps the modal honest when an account id no longer resolves —
// better a clear error than an empty list that reads as "nobody".
var errNoAccount = errors.New("connected account not found")

// ── The admin bypass ──────────────────────────────────────────────────────
//
// "Who can reach this" is never just the tag holders: on most surfaces the
// admin ROLE walks past the tags. How far it walks differs per surface, and
// three of them are behind knobs, so the reach has to be the UNION of the tag
// holders with whichever admins currently bypass — not the tag count alone.
//
//	/tools, /jobs, /manager  — login.CanAccessTool returns true for any admin,
//	                           unconditionally. No knob.
//	/providers               — adminscope.AdminSeeAllProviderInstances
//	                           (default ON): providerPerm grants admins access
//	                           and manage only while it is on.
//	/connectors, accounts    — adminscope.AdminSeeAllConnectors (default ON).
//	/projects, /data-tables,
//	/workflows, /skills      — adminscope.AdminSeeAllSessions (default OFF).
//
// An admin who ALSO carries a matching tag must be counted once, so callers
// union user ids rather than adding two numbers.
func (h *Handler) adminBypassFor(path string) bool {
	return h.adminBypassForRule(ruleFor(path))
}

// adminBypassForRule is the same answer when the caller already has the rule
// in hand, which is every caller inside a loop.
func (h *Handler) adminBypassForRule(rule accessRule) bool {
	switch rule.AdminKnob {
	case "":
		return true // no knob: the admin role always passes on this surface
	case knobConnectors:
		if h.connectors != nil {
			return h.connectors.AdminSeesAllConnectors()
		}
		return adminscope.AdminSeeAllConnectors(h.configs)
	case knobSessions:
		return adminscope.AdminSeeAllSessions(h.configs)
	case knobProviders:
		return adminscope.AdminSeeAllProviderInstances(h.configs)
	case knobWorkflows:
		return adminscope.AdminSeeAllWorkflows(h.configs)
	default:
		return false
	}
}

// adminReason names why an admin is in a reach list, naming the knob when one
// is involved — "admin" alone invites the question this string answers.
func (h *Handler) adminReason(path string) string {
	switch ruleFor(path).AdminKnob {
	case knobConnectors:
		return "admin (see-all connectors on)"
	case knobSessions:
		return "admin (see-all sessions on)"
	case knobProviders:
		return "admin (see-all providers on)"
	case knobWorkflows:
		return "admin (see-all workflows on)"
	default:
		return "admin role"
	}
}

// withAdminBypass appends the admins who walk past this path's tags, each
// labelled with the rule that lets them. Users already listed keep their
// place and just gain the extra reason.
func (h *Handler) withAdminBypass(ctx context.Context, path string, users []adminUser) []adminUser {
	if !h.adminBypassFor(path) {
		return users
	}
	admins, err := h.repo.AdminUsers(ctx)
	if err != nil {
		return users
	}
	reason := h.adminReason(path)
	seen := make(map[string]int, len(users))
	for i, u := range users {
		seen[u.ID] = i
	}
	for _, a := range admins {
		if i, ok := seen[a.ID]; ok {
			if !containsString(users[i].ViaTags, reason) {
				users[i].ViaTags = append(users[i].ViaTags, reason)
			}
			continue
		}
		a.ViaTags = []string{reason}
		users = append(users, a)
	}
	return users
}

// resourceOwnerID looks up who created the thing at this path, for the
// owner-scoped surfaces. "" when the surface has no owner concept or the
// backing service is not wired.
func (h *Handler) resourceOwnerID(path string) string {
	ns, id, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !ok || id == "" {
		return ""
	}
	switch ns {
	case "projects":
		if h.projects == nil {
			return ""
		}
		if p, found := h.projects.Projects()[id]; found {
			return p.Meta.OwnerUserID
		}
	case "team-agents":
		return h.teamAgentOwner(id)
	case "workflows":
		if h.workflows == nil {
			return ""
		}
		if info, err := h.workflows.LoadInfo(id); err == nil {
			return info.CreatedBy
		}
	case "data-tables":
		if h.dataTables == nil {
			return ""
		}
		if sc, err := h.dataTables.LoadSchema(id); err == nil {
			return sc.UserID
		}
	case "skills":
		if h.skillsDB == nil {
			return ""
		}
		if skills, err := h.skillsDB.List(context.Background()); err == nil {
			for _, sk := range skills {
				if sk.Name == id && sk.CreatedBy != nil {
					return *sk.CreatedBy
				}
			}
		}
	}
	return ""
}

// ownerScopedDetail is the modal for a surface where untagged means
// owner-only: the owner, whoever holds its "owner:<id>" tag, the filter-tag
// holders IF this surface reads them, and the admins who bypass.
func (h *Handler) ownerScopedDetail(ctx context.Context, path string, rule accessRule) (AccessDetail, error) {
	out := AccessDetail{Path: path, Kind: accessKindOf(path), KindOne: accessKindOneOf(path), OwnerScoped: true}
	_, id, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")

	tagDetail, err := h.repo.AccessDetail(ctx, path)
	if err != nil {
		return out, err
	}
	tagged := !tagDetail.Public // Public here only means "carries no filter tag".
	out.Tags = tagDetail.Tags
	out.TagsInert = tagged && !rule.FilterTagsGrant

	merged := map[string]int{}
	add := func(u adminUser, reason string) {
		if i, ok := merged[u.ID]; ok {
			if reason != "" && !containsString(out.Users[i].ViaTags, reason) {
				out.Users[i].ViaTags = append(out.Users[i].ViaTags, reason)
			}
			return
		}
		if reason != "" {
			u.ViaTags = append(u.ViaTags, reason)
		}
		merged[u.ID] = len(out.Users)
		out.Users = append(out.Users, u)
	}

	if ownerID := h.resourceOwnerID(path); ownerID != "" {
		if u, _ := h.repo.AdminUserByID(ctx, ownerID); u != nil {
			add(*u, "owner")
		}
	}
	if id != "" {
		holders, err := h.repo.OwnerTagHolders(ctx, []string{"owner:" + id})
		if err == nil {
			for _, u := range holders["owner:"+id] {
				add(u, "owner tag")
			}
		}
	}
	if tagged && rule.FilterTagsGrant {
		for _, u := range tagDetail.Users {
			add(u, "")
		}
	}
	out.Users = h.withAdminBypass(ctx, path, out.Users)
	return out, nil
}

// ── Batched account reach ─────────────────────────────────────────────────
//
// The connectors page lists every instance with its connected accounts, and
// resolving each account on its own cost ~6 round trips — tags, the row's
// tags, two owner lookups, the admin list. Against a remote Postgres at ~40ms
// that is seconds of page load for a number.
//
// Nothing here needs a NAME, only a count, so the whole page resolves from
// three sets loaded once: the tag holders of every path on the page, the
// approved user ids, and the admins. Per account the work is then pure set
// union with no query at all.
//
// Deliberately not a cache: this is the page where an admin EDITS those tags,
// and a count that lags the edit that produced it is worse than a slow one.

// accountReachBatch is the page-level state the per-account count reads from.
type accountReachBatch struct {
	tagSets  map[string]map[string]bool // tool_path → user ids carrying its tags
	approved map[string]bool
	adminIDs []string
	bypass   bool
	total    int
	failed   bool
}

// newAccountReachBatch loads everything the accounts on one page need, in
// three queries total regardless of how many accounts there are.
func (h *Handler) newAccountReachBatch(ctx context.Context, paths []string) accountReachBatch {
	b := accountReachBatch{}
	total, err := h.repo.ApprovedUserCount(ctx)
	if err != nil {
		b.failed = true
		return b
	}
	b.total = total
	sets, err := h.repo.AccessUserIDs(ctx, paths)
	if err != nil {
		b.failed = true
		return b
	}
	b.tagSets = sets
	if approved, err := h.repo.ApprovedUserIDs(ctx); err == nil {
		b.approved = approved
	}
	if admins, err := h.repo.AdminUsers(ctx); err == nil {
		for _, a := range admins {
			b.adminIDs = append(b.adminIDs, a.ID)
		}
	}
	// Every account on the page is on the same surface, so the knob is read
	// once rather than per row — by NAMESPACE, not by inventing a fake path
	// to look one up with.
	b.bypass = h.adminBypassForRule(accessRules[nsConnectorAccounts])
	return b
}

// summaryFor counts one account's reach from the batch — no queries. Mirrors
// connectors.AccountVisibleTo: tag share, the connector, the row's creator,
// admins under the knob, and the whole pool when the instance shares it.
func (b accountReachBatch) summaryFor(row entity.Connector, acc entity.ConnectorAccount) adminview.AccessSummary {
	path := connectors.AccountTagPath(acc.ID)
	if b.failed {
		return adminview.AccessSummary{Path: path, Unknown: true}
	}
	reach := map[string]bool{}
	for id := range b.tagSets[path] {
		reach[id] = true
	}
	for _, id := range []string{acc.WickUserID, row.CreatedBy} {
		if id != "" && b.approved[id] {
			reach[id] = true
		}
	}
	if b.bypass {
		for _, id := range b.adminIDs {
			reach[id] = true
		}
	}
	if row.AllowOthersSeeAccounts {
		rowPath := "/connectors/" + row.ID
		if holders, tagged := b.tagSets[rowPath]; tagged {
			for id := range holders {
				reach[id] = true
			}
		} else {
			// An untagged row is visible to everyone, so sharing its pool
			// shares every account with everyone.
			return adminview.AccessSummary{Path: path, UserCount: b.total, TotalUser: b.total}
		}
	}
	return adminview.AccessSummary{Path: path, UserCount: len(reach), TotalUser: b.total}
}

// personalToolReach rewrites the badge of every personal plugin tool (one
// with an installer recorded): it is not public when untagged, admins do
// not bypass it, and its reach is the installer plus whoever holds one of
// its filter tags — the rule login.CanAccessTool applies.
func (h *Handler) personalToolReach(ctx context.Context, perms []*ToolPerm, access map[string]adminview.AccessSummary) {
	var owned []string
	for _, p := range perms {
		if p != nil && p.Owner != "" {
			owned = append(owned, p.Path)
		}
	}
	if len(owned) == 0 {
		return
	}
	sets, err := h.repo.AccessUserIDs(ctx, owned)
	for _, p := range perms {
		if p == nil || p.Owner == "" {
			continue
		}
		sum := access[p.Path]
		sum.Path, sum.Public, sum.OwnerScoped, sum.TagsInert = p.Path, false, true, false
		if err != nil {
			sum.Unknown = true
			access[p.Path] = sum
			continue
		}
		reach := map[string]bool{p.Owner: true}
		for id := range sets[p.Path] {
			reach[id] = true
		}
		sum.UserCount = len(reach)
		access[p.Path] = sum
	}
}
