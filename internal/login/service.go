package login

import (
	"context"
	"errors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/ui"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type Service struct {
	repo        *repo
	adminEmails map[string]bool
	// tagCache holds each user's live filter-tag ids for tagCacheTTL. See
	// effectiveTagIDs for why the cookie alone cannot answer this.
	tagCache sync.Map
}

// tagCacheTTL bounds how stale a user's DB-read tag set may be. Access checks
// run per project and per data table on a single page, so re-querying for each
// would turn one dashboard load into dozens of queries.
const tagCacheTTL = 10 * time.Second

type tagCacheEntry struct {
	ids    []string
	expiry time.Time
}

// effectiveTagIDs resolves the filter tags to match a resource against.
//
// The context's set comes from the encrypted session cookie, which is minted
// at LOGIN. That makes it a snapshot: a tag an admin grants afterwards stays
// invisible until the person signs out and back in — which is exactly why a
// project shared by tag never showed up in the pickers that filter by it.
//
// So the live set is read from the DB and unioned with whatever the context
// carried. The union (rather than replacing) keeps callers that hand their
// tags in explicitly — MCP bearer contexts, tests — working unchanged.
//
// Known limit, unchanged from before: a REVOKED tag keeps working until the
// cookie is re-minted. The union cannot narrow that, and the cache adds at
// most tagCacheTTL on top. Revocation that has to bite immediately still means
// ending the user's session.
func (s *Service) effectiveTagIDs(ctx context.Context, userID string) []string {
	ids := GetUserTagIDs(ctx)
	if userID == "" {
		return ids
	}
	// The context's tags belong to whoever the request authenticated as. When
	// the question is about SOMEBODY ELSE — "can the workflow's owner reach
	// this project?", asked inside the viewer's request — unioning them in
	// would answer with the viewer's reach and call it the owner's.
	if u := GetUser(ctx); u != nil && u.ID != userID {
		ids = nil
	}
	var live []string
	if e, ok := s.tagCache.Load(userID); ok {
		if ent := e.(tagCacheEntry); time.Now().Before(ent.expiry) {
			live = ent.ids
		}
	}
	if live == nil {
		live = s.repo.GetUserFilterTagIDs(ctx, userID)
		s.tagCache.Store(userID, tagCacheEntry{ids: live, expiry: time.Now().Add(tagCacheTTL)})
	}
	if len(live) == 0 {
		return ids
	}
	if len(ids) == 0 {
		return live
	}
	seen := make(map[string]struct{}, len(ids)+len(live))
	out := make([]string, 0, len(ids)+len(live))
	for _, id := range append(append([]string{}, ids...), live...) {
		if _, dup := seen[id]; dup || id == "" {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func NewService(db *gorm.DB, adminEmailsCSV string) *Service {
	adminMap := make(map[string]bool)
	for _, e := range strings.Split(adminEmailsCSV, ",") {
		e = strings.TrimSpace(strings.ToLower(e))
		if e != "" {
			adminMap[e] = true
		}
	}
	return &Service{repo: newRepo(db), adminEmails: adminMap}
}

func (s *Service) UpsertUser(ctx context.Context, email, name, avatar string) (*entity.User, error) {
	return s.repo.UpsertUser(ctx, strings.ToLower(email), name, avatar, s.adminEmails)
}

// UpsertSSOUser records a provider sign-in under the provider's signup
// policy. See repo.UpsertSSOUser; ErrRegistrationClosed means the email has
// no account and the provider does not create one.
//
// tagIDs are given to the account only when this call approves it.
func (s *Service) UpsertSSOUser(ctx context.Context, email, name, avatar string, allowCreate, autoApprove bool, tagIDs []string) (*entity.User, error) {
	return s.repo.UpsertSSOUser(ctx, strings.ToLower(email), name, avatar, s.adminEmails, allowCreate, autoApprove, tagIDs)
}

// GetUserByEmail resolves an account by its email. The Source panel uses it
// to put a face on a commit: git records an author email, and when that email
// belongs to a wick account the panel can show that account's avatar instead
// of inventing one.
func (s *Service) GetUserByEmail(ctx context.Context, email string) (*entity.User, error) {
	return s.repo.GetUserByEmail(ctx, strings.ToLower(strings.TrimSpace(email)))
}

func (s *Service) GetUserByID(ctx context.Context, id string) (*entity.User, error) {
	return s.repo.GetUserByID(ctx, id)
}

// GetUsersByIDs resolves many accounts in a single query — for lists that
// put a name on each row, where one lookup per id would cost a DB round
// trip apiece.
func (s *Service) GetUsersByIDs(ctx context.Context, ids []string) ([]*entity.User, error) {
	return s.repo.GetUsersByIDs(ctx, ids)
}

// FirstAdmin returns the oldest admin user, or nil when no admin exists.
// Stdio MCP uses this to bind its synthetic context to a real admin so
// wick_enc_ tokens minted from MCP can be decrypted by that admin in
// the web UI (per-user keys are HKDF-salted with user.ID).
func (s *Service) FirstAdmin(ctx context.Context) (*entity.User, error) {
	return s.repo.FirstAdmin(ctx)
}

// GetUserFilterTagIDs fetches the filter-type tag IDs for a user.
// Called at login time; the result is embedded in the encrypted session cookie
// so subsequent requests do not need an extra DB query for tag matching.
func (s *Service) GetUserFilterTagIDs(ctx context.Context, userID string) []string {
	return s.repo.GetUserFilterTagIDs(ctx, userID)
}

var ErrInvalidCredentials = errors.New("invalid email or password")

func (s *Service) LoginWithPassword(ctx context.Context, email, password string) (*entity.User, error) {
	u, err := s.repo.GetUserByEmail(ctx, strings.ToLower(email))
	if err != nil {
		return nil, ErrInvalidCredentials
	}
	if u.PasswordHash == "" {
		return nil, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	return u, nil
}

// SetTheme updates the user's UI theme preference. Empty id means
// "no preference" and the UI falls back to the device system setting.
func (s *Service) SetTheme(ctx context.Context, userID, themeID string) error {
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	meta.Theme = themeID
	if t := ui.ThemeByID(themeID); t.ID != "" {
		if t.IsDark {
			meta.DarkTheme = t.ID
		} else {
			meta.LightTheme = t.ID
		}
	}
	return s.repo.SetMetadata(ctx, userID, meta)
}

// SetHomeView updates the user's home-grid view preference.
func (s *Service) SetHomeView(ctx context.Context, userID, view string) error {
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	switch view {
	case entity.HomeViewDetailed:
		meta.HomeView = entity.HomeViewDetailed
	default:
		meta.HomeView = entity.HomeViewCompact
	}
	return s.repo.SetMetadata(ctx, userID, meta)
}

// SetUIScale saves the user's interface size; an invalid value stores the
// default.
func (s *Service) SetUIScale(ctx context.Context, userID string, pct int) error {
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	meta.UIScale = entity.ValidUIScale(pct)
	return s.repo.SetMetadata(ctx, userID, meta)
}

// SetSkinButton saves where the person dragged the floating skin button
// (viewport fractions); see entity.ValidSkinButton.
func (s *Service) SetSkinButton(ctx context.Context, userID string, x, y float64) error {
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	meta.SkinButton = entity.ValidSkinButton(x, y)
	return s.repo.SetMetadata(ctx, userID, meta)
}

// SetTicketFilter saves the user's ticket-board filter for one project.
// A zero-value filter removes the entry so the metadata bag doesn't
// accumulate empty objects for every project ever visited.
func (s *Service) SetTicketFilter(ctx context.Context, userID, projectID string, f entity.TicketFilter) error {
	if projectID == "" {
		return errors.New("project id is required")
	}
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	empty := len(f.Statuses) == 0 && f.Assignee == "" && len(f.Assignees) == 0 &&
		f.ViewMode == "" && !f.ShowUntracked
	if empty {
		delete(meta.TicketFilters, projectID)
	} else {
		if meta.TicketFilters == nil {
			meta.TicketFilters = map[string]entity.TicketFilter{}
		}
		meta.TicketFilters[projectID] = f
	}
	return s.repo.SetMetadata(ctx, userID, meta)
}

// SetRailPrefs saves the user's conversation-rail layout. Stored as given:
// both lists are tab ids, and the client owns which ids exist — a server that
// filtered them would drop a tab added by a newer client and silently undo
// the layout that client had just saved. Labels is kept as it was; the
// profile owns it (see SetRailLabels).
func (s *Service) SetRailPrefs(ctx context.Context, userID string, p entity.RailPrefs) error {
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	meta.Rail = meta.Rail.WithLayout(p)
	return s.repo.SetMetadata(ctx, userID, meta)
}

// SetRailLabels saves whether the conversation rail prints tab names along
// the strip (true) or shows icons only (false). Both are stored explicitly,
// so the choice survives a later change of default. The layout is left alone.
func (s *Service) SetRailLabels(ctx context.Context, userID string, on bool) error {
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	meta.Rail.Labels = &on
	return s.repo.SetMetadata(ctx, userID, meta)
}

// SetSidebarWidth saves how wide the user dragged the "team" or "agents"
// sidebar. width 0 resets it to the page default; others are clamped.
func (s *Service) SetSidebarWidth(ctx context.Context, userID, space string, width int) error {
	if space != "team" && space != "agents" {
		return errors.New(`space must be "team" or "agents"`)
	}
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	w := entity.ClampSidebarWidth(width)
	if space == "team" {
		meta.Sidebar.Team = w
	} else {
		meta.Sidebar.Agents = w
	}
	return s.repo.SetMetadata(ctx, userID, meta)
}

// SetAutoDeleteEmptyTickets records the user's standing answer to "delete
// this ticket now that its last chat left?". Only the empty case: deleting a
// ticket that still holds chats always asks, because that one takes
// conversations with it.
func (s *Service) SetAutoDeleteEmptyTickets(ctx context.Context, userID, choice string) error {
	switch choice {
	case entity.AutoDeleteEmptyAsk, entity.AutoDeleteEmptyAlways, entity.AutoDeleteEmptyNever:
	default:
		return errors.New(`choice must be "", "always", or "never"`)
	}
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	meta.AutoDeleteEmptyTickets = choice
	return s.repo.SetMetadata(ctx, userID, meta)
}

// ErrHiddenLimit is returned by SetConnectorHidden when the user already
// hides entity.MaxHiddenConnectors instances that still exist.
var ErrHiddenLimit = errors.New("hide limit reached")

// SetConnectorHidden hides (hidden=true) or unhides one connector instance
// for this user only, and returns the hidden list as saved. Idempotent:
// hiding an already hidden id or unhiding an unknown one just returns the
// list. Unhide never checks the id, so a deleted instance can still be
// cleared.
//
// exists, when non-nil, reports whether an instance still exists; ids it
// rejects are pruned when a hide would hit the cap, before ErrHiddenLimit
// is decided. It is called before the write transaction, never inside it,
// so it may query the database freely.
//
// The write goes through repo.UpdateMetadata, so quick hide clicks or a
// second tab cannot drop each other's ids.
func (s *Service) SetConnectorHidden(ctx context.Context, userID, connectorID string, hidden bool, exists func(id string) bool) ([]string, error) {
	if connectorID == "" {
		return nil, errors.New("connector id is required")
	}
	stale := map[string]bool{}
	if hidden && exists != nil {
		u, err := s.repo.GetUserByID(ctx, userID)
		if err != nil {
			return nil, err
		}
		cur := u.Metadata
		if !cur.IsConnectorHidden(connectorID) && len(cur.HiddenConnectors) >= entity.MaxHiddenConnectors {
			for _, id := range cur.HiddenConnectors {
				if !exists(id) {
					stale[id] = true
				}
			}
		}
	}
	meta, err := s.repo.UpdateMetadata(ctx, userID, func(m *entity.UserMetadata) error {
		seen := make(map[string]bool, len(m.HiddenConnectors))
		list := make([]string, 0, len(m.HiddenConnectors)+1)
		for _, id := range m.HiddenConnectors {
			if id == "" || seen[id] || stale[id] || (!hidden && id == connectorID) {
				continue
			}
			seen[id] = true
			list = append(list, id)
		}
		if hidden && !seen[connectorID] {
			if len(list) >= entity.MaxHiddenConnectors {
				return ErrHiddenLimit
			}
			list = append(list, connectorID)
		}
		if len(list) == 0 {
			list = nil
		}
		m.HiddenConnectors = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	return meta.HiddenConnectors, nil
}

// SetPinnedAgentProject sets (or clears, when projectID is empty) the
// user's pinned agents Project — their personal default. One per user.
func (s *Service) SetPinnedAgentProject(ctx context.Context, userID, projectID string) error {
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	meta := u.Metadata
	meta.PinnedAgentProjectID = projectID
	return s.repo.SetMetadata(ctx, userID, meta)
}

func (s *Service) SetPushPermission(ctx context.Context, userID, permission string) error {
	permission = strings.TrimSpace(strings.ToLower(permission))
	if permission != "granted" && permission != "denied" {
		return nil
	}
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	meta := u.Metadata
	meta.PushPermission = permission
	meta.PushPermissionAt = &now
	return s.repo.SetMetadata(ctx, userID, meta)
}

func (s *Service) SetPassword(ctx context.Context, userID, currentPassword, newPassword string) error {
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	// If a password is already set, verify the current one first.
	if u.PasswordHash != "" {
		if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(currentPassword)); err != nil {
			return errors.New("current password is incorrect")
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return s.repo.SetPasswordHash(ctx, userID, string(hash))
}

// BootstrapAdmin seeds (or re-seeds) the default admin password while
// admin_password_changed is still false. Two cases:
//
//   - No admin yet → create one per configured admin email and set the
//     password.
//   - Admin exists but flag is false → reset the password (the operator
//     never completed first-login setup, so whatever hash is on disk is
//     either "admin" or another stale auto-generated value the operator
//     no longer has).
//
// Once admin_password_changed=true, this function is a no-op so a live
// rotated password is never overwritten on boot.
//
// If defaultPassword is empty, a 5-word passphrase is generated and
// returned so callers can surface it (logs, tray, INITIAL_CREDENTIALS
// file). The returned password is "" when nothing changed — either
// setup is already done or the explicit defaultPassword was used (and
// the caller already knows it from env).
func (s *Service) BootstrapAdmin(ctx context.Context, defaultPassword string, alreadyChanged bool) (generated string) {
	if alreadyChanged {
		return ""
	}
	password := defaultPassword
	if password == "" {
		password = GeneratePassphrase()
		generated = password
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return ""
	}
	for email := range s.adminEmails {
		name := email
		if i := strings.Index(email, "@"); i > 0 {
			name = strings.ToUpper(email[:1]) + email[1:i]
		}
		u, err := s.repo.UpsertUser(ctx, email, name, "", s.adminEmails)
		if err != nil {
			continue
		}
		_ = s.repo.SetPasswordHash(ctx, u.ID, string(hash))
	}
	return generated
}

// AdminCreateUser provisions a new, already-approved user from the
// admin panel and returns the generated password in plaintext. The
// password is a server-side 5-word passphrase (same generator as the
// first-boot admin seed); only its bcrypt hash is stored, so this return
// value is the single time the plaintext is recoverable. The caller is
// responsible for surfacing it to the admin exactly once.
//
// Returns ErrEmailExists when the email already belongs to a user.
func (s *Service) AdminCreateUser(ctx context.Context, email, name string) (*entity.User, string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") {
		return nil, "", errors.New("a valid email is required")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		// Fall back to the local-part of the email as a display name.
		name = email
		if i := strings.Index(email, "@"); i > 0 {
			name = email[:i]
		}
	}
	password := GeneratePassphrase()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, "", err
	}
	u, err := s.repo.CreateUserWithPassword(ctx, email, name, string(hash), s.adminEmails)
	if err != nil {
		return nil, "", err
	}
	return u, password, nil
}

// ListApprovedAdmins returns the admins who may be notified about account
// events. Both filters matter: unapproved accounts must not receive notices
// about a pending registration (they have not been vetted themselves), and
// non-admins cannot act on one.
//
// IsOwner counts as admin, matching entity.User.IsAdmin.
func (s *Service) ListApprovedAdmins(ctx context.Context) ([]*entity.User, error) {
	return s.repo.ListApprovedAdmins(ctx)
}

// FindUserIDByEmail resolves an email to a wick user id. Used by chat
// channels to decide whose identity a channel-started session runs as.
func (s *Service) FindUserIDByEmail(ctx context.Context, email string) (string, bool) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return "", false
	}
	u, err := s.repo.GetUserByEmail(ctx, email)
	if err != nil || u == nil {
		return "", false
	}
	return u.ID, true
}

// RegisterChannelUser creates an unapproved account for an identity that
// arrived over a chat channel, and returns its id.
//
// The account cannot act until an admin approves it. A channel reports an
// email address; it does not prove the sender controls it, so approval is
// where that judgement is made. See repo.CreateChannelUser for why this never
// grants admin.
func (s *Service) RegisterChannelUser(ctx context.Context, email, name, source string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") {
		return "", errors.New("a valid email is required")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = email
		if i := strings.Index(email, "@"); i > 0 {
			name = email[:i]
		}
	}
	u, err := s.repo.CreateChannelUser(ctx, email, name, source)
	if err != nil {
		return "", err
	}
	return u.ID, nil
}

// ApproveChannelUser approves an account a channel registered, once the
// install's signup policy says its email domain needs no admin, and gives it
// tagIDs. Returns true only when this call changed it, so the caller announces
// each approval once and tags are not re-added after an admin removed them.
// The role is untouched: an auto-approved account stays a plain user.
func (s *Service) ApproveChannelUser(ctx context.Context, id string, tagIDs []string) (bool, error) {
	if strings.TrimSpace(id) == "" {
		return false, errors.New("user id is required")
	}
	changed, err := s.repo.ApproveUser(ctx, id)
	if err != nil || !changed {
		return changed, err
	}
	return true, s.repo.AddUserTags(ctx, id, tagIDs)
}

// SplitIDs turns a comma-separated id list into a slice, dropping blanks.
func SplitIDs(raw string) []string {
	var out []string
	for _, id := range strings.Split(raw, ",") {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// SetEmail updates the user's email address. Used by the first-login
// setup flow so admins can rename the seed account (admin@admin.com)
// to a real address. Returns ErrEmailTaken when the new email already
// belongs to a different user.
func (s *Service) SetEmail(ctx context.Context, userID, newEmail string) error {
	return s.repo.SetEmail(ctx, userID, strings.ToLower(strings.TrimSpace(newEmail)))
}

func (s *Service) CanAccessTool(ctx context.Context, user *entity.User, toolPath string, defaultVis entity.ToolVisibility) bool {
	vis, disabled, owner := s.repo.GetToolPerm(ctx, toolPath, defaultVis)
	if disabled {
		// Disabled means hidden for everyone, admins included. Admins
		// manage the flag from /admin/tools.
		return false
	}
	if vis == entity.VisibilityPublic {
		return true
	}
	// Private: require approved login. If the tool has required tags,
	// the user must carry at least one of them (admins bypass).
	if user == nil || !user.Approved {
		return false
	}
	if owner != "" {
		// A personal plugin tool: its installer always sees it; anyone
		// else, admins included, only once an admin shares it by tag.
		if user.ID == owner {
			return true
		}
		filterTagIDs := s.repo.GetToolFilterTagIDs(ctx, toolPath)
		return len(filterTagIDs) > 0 && anyTagMatch(s.effectiveTagIDs(ctx, user.ID), filterTagIDs)
	}
	if user.IsAdmin() {
		return true
	}
	filterTagIDs := s.repo.GetToolFilterTagIDs(ctx, toolPath)
	if len(filterTagIDs) == 0 {
		return true
	}
	return anyTagMatch(s.effectiveTagIDs(ctx, user.ID), filterTagIDs)
}

// CanAccessSharedResource reports whether a non-owner may reach a resource that
// an admin shares purely by filter tag — a project or data table, keyed by a
// tool_tags path like "/projects/<id>" or "/data-tables/<slug>".
//
// It differs from CanAccessTool on the untagged case, and that difference is
// the whole point. A tool with no filter tags is open to everyone ("untagged =
// public"); a project/data table with no filter tags is NOT — it stays private
// to its owner (+ admins), reachable by others ONLY through an explicit tag
// grant. Callers pass owner/admin access separately; this answers just the
// tag-share question, so an untagged resource returns false here instead of
// leaking to every authenticated user.
func (s *Service) CanAccessSharedResource(ctx context.Context, user *entity.User, resourcePath string) bool {
	if user == nil || !user.Approved {
		return false
	}
	filterTagIDs := s.repo.GetToolFilterTagIDs(ctx, resourcePath)
	if len(filterTagIDs) == 0 {
		return false // no tag share — owner/admin handled by the caller
	}
	return anyTagMatch(s.effectiveTagIDs(ctx, user.ID), filterTagIDs)
}

// CanAccessOpenTaggedResource answers the tag question for a resource that is
// open to everyone until tagged — a provider instance, keyed by a tool_tags
// path like "/providers/claude/work". Untagged = any approved user; tagged =
// the user must carry one of the tags.
//
// Unlike CanAccessTool it has NO admin bypass: the caller decides whether the
// admin role walks past tags (an admin_see_all_* knob), and a bypass hidden in
// here would make turning that knob off do nothing.
func (s *Service) CanAccessOpenTaggedResource(ctx context.Context, user *entity.User, resourcePath string) bool {
	if user == nil || !user.Approved {
		return false
	}
	filterTagIDs := s.repo.GetToolFilterTagIDs(ctx, resourcePath)
	if len(filterTagIDs) == 0 {
		return true
	}
	return anyTagMatch(s.effectiveTagIDs(ctx, user.ID), filterTagIDs)
}

// anyTagMatch reports whether the two tag-id sets intersect. Pure helper so the
// tag-share rule is unit-testable without a DB.
func anyTagMatch(userTagIDs, filterTagIDs []string) bool {
	for _, uid := range userTagIDs {
		for _, fid := range filterTagIDs {
			if uid == fid {
				return true
			}
		}
	}
	return false
}

// SetCredentialIdleDays saves the inactivity period for the user's credentials.
func (s *Service) SetCredentialIdleDays(ctx context.Context, userID string, days int) error {
	return s.repo.db.WithContext(ctx).Model(&entity.User{}).
		Where("id = ?", userID).
		Update("credential_idle_days", days).Error
}
