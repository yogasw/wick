package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yogasw/wick/internal/pkg/upgrade"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/metrics"
	"github.com/yogasw/wick/internal/pkg/adminscope"
	"github.com/yogasw/wick/internal/tags"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/tool"
)

// ErrFixedInstanceViolation is returned by Service.Create / Duplicate
// when trying to add a second instance for a connector whose Meta.Fixed
// is true. Wick auto-seeds exactly one row for a Fixed connector at
// Bootstrap; admins cannot add or duplicate beyond that.
var ErrFixedInstanceViolation = errors.New("connector is fixed: only one instance allowed")

// opTimeout is the server-side hard ceiling on a single connector op, applied to
// EVERY execution path (MCP, panel test, browser widget) in Service.Execute — so
// a run can never wedge "running" even on a caller path that passes a
// deadline-less context. Deliberately generous: above the plugin's own 45s op
// deadline and any realistic op, so only a genuine hang trips it. A shorter
// inbound deadline (e.g. the MCP SSE path's 5m) still wins — context takes the
// earliest. When it fires the op is recorded "cancelled" (reason: timeout), not
// "error", since the op didn't fail on its own.
const opTimeout = 3 * time.Minute

// ownerForConnector returns the configs.Service owner string used to
// scope a connector instance's per-field config rows. Each instance
// (even multiple instances of the same Key) gets its own slot.
func ownerForConnector(connectorID string) string {
	return "connector:" + connectorID
}

// Status returns "ready" when every Required field on the connector
// has a non-empty value, "needs_setup" otherwise. Reads from the
// configs.Service cache (RWMutex, no DB hit per call).
func (s *Service) Status(c entity.Connector) string {
	if len(s.cfgs.Missing(ownerForConnector(c.ID))) != 0 {
		return "needs_setup"
	}
	// A connector may also require the per-instance AI description (the
	// admin's free-text guidance for the LLM). When the module opts in
	// via Meta.RequireAIDescription, a blank description is treated the
	// same as a missing required config field — the instance is not
	// finished being set up. Used by e.g. notion_unofficial, where an
	// undocumented instance running on a personal token is a liability.
	if mod, ok := s.Module(c.Key); ok && mod.Meta.RequireAIDescription && strings.TrimSpace(c.Description) == "" {
		return "needs_setup"
	}
	return "ready"
}

// LoadConfigs returns the credential map for a connector row, keyed
// by the Creds-struct field names. Values are pulled from the configs
// table (owner = "connector:{id}").
func (s *Service) LoadConfigs(c entity.Connector) map[string]string {
	rows := s.cfgs.ListOwned(ownerForConnector(c.ID))
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Key] = r.Value
	}
	return out
}

// RowConfigs returns the connector module's declared config schema
// overlaid with the row's stored values. Used by the admin UI so the
// form always reflects the latest declaration even when EnsureOwned
// has not yet seeded a brand-new field. Returns nil when the row's
// Key has no registered module (e.g. after a deploy that dropped the
// connector — admins should delete the orphan row).
func (s *Service) RowConfigs(c entity.Connector) []entity.Config {
	mod, ok := s.Module(c.Key)
	if !ok {
		return nil
	}
	vals := s.LoadConfigs(c)
	out := make([]entity.Config, len(mod.Configs))
	for i, spec := range mod.Configs {
		spec.Owner = ownerForConnector(c.ID)
		spec.Value = vals[spec.Key]
		out[i] = spec
	}
	return out
}

// Service is the runtime façade between code-side connector definitions
// (kept in-memory by the registry) and DB-side connector rows. The
// admin UI, the panel-test handler, and the future MCP dispatcher all
// go through it.
//
// Unlike the jobs Service, Bootstrap does NOT seed DB rows from code:
// connector instances are admin-created on demand. Bootstrap only wires
// the dispatch table so Execute can find the right ExecuteFunc when a
// row references its definition by Key.
type Service struct {
	repo       *Repo
	httpClient *http.Client
	rl         *rateLimiter

	// catalogRefresh is the lazy re-sync hook wick_get fires before
	// reading a module — see SetCatalogRefresh. Set once at boot.
	catalogRefresh func(ctx context.Context, key, instanceID string)

	// identity loads a user and their filter tags, for running a lent
	// connector as its lender — see SetIdentityLookup. nil lends nothing.
	identity IdentityLookup

	// accessCheck is asked when an agent's own access refuses an op:
	// a standing approval or an access rule may let it run as a person —
	// see SetAccessCheck. nil changes nothing.
	accessCheck AccessCheck

	// ruleGate is asked when an agent's own access ALLOWS an op: an
	// always_ask rule may still hold it for a person's approval — see
	// SetRuleGate. nil changes nothing.
	ruleGate RuleGate

	// ownerCheck tells whether a user owns an instance (its owner tag),
	// for who may approve a config override — see SetOwnerCheck.
	ownerCheck OwnerCheck

	// accessGate tells whether a session's project turned access
	// requests on — see SetAccessGate. nil = off everywhere.
	accessGate AccessGate

	// sessionPolicyFn reads a session's per-connector policy (Workspace
	// panel) — see SetSessionPolicy. nil = allow everywhere.
	sessionPolicyFn SessionPolicyLookup

	mu      sync.RWMutex
	modules map[string]connector.Module // key -> registered module

	// oauth serializes and remembers access-token refreshes for
	// generic-OAuth connectors — see ensureOAuthToken.
	oauth oauthRefreshState

	// cfgs delegates per-instance configuration storage to the central
	// configs table (owner = "connector:{id}"). nil means storage falls
	// back to the legacy entity.Connector.Configs JSON column — set
	// during the dual-write migration window so reads never miss.
	cfgs *configs.Service

	// enc is the encrypted-fields cipher. nil when wick boots without
	// a configs.Service (e.g. legacy tests) or with WICK_ENC_DISABLE
	// set to true. When non-nil, Execute auto-decrypts wick_enc_ tokens
	// found in the input/credential maps before calling the connector,
	// and auto-encrypts sensitive plaintext appearing in the response.
	enc *enc.Service

	// metrics records connector run telemetry. Defaults to Noop when
	// not wired — safe to call unconditionally.
	metrics metrics.Recorder

	// tags is the central tag service used to seed Meta.DefaultTags onto
	// freshly created connector rows. nil disables tag seeding (tests
	// that don't care about the home-page grouping can leave it unset).
	tags tagSeeder

	// typeState is the connector-TYPE enable/disable overlay (the manager
	// header kebab's Disable/Enable). nil -> every type is enabled. Wired
	// via SetTypeStateDB; built-in and plugin connectors share it.
	typeState *typeStateStore

	// sessionOwnerBot resolves an agent session id to the bot user id of
	// the channel instance that owns it (e.g. the Slack bot whose thread
	// spawned the session). Wired at boot via SetSessionOwnerBotResolver
	// where the channel registry is in scope; nil leaves OwnerBotID empty
	// so connectors fall back to their own identity. Returns ("", false)
	// when the session isn't channel-backed or the instance is gone.
	sessionOwnerBot func(sessionID string) (botUserID string, ok bool)

	// sessionOwnerUser resolves an agent session id to the wick user id that
	// owns it (session.Meta.UserID). Wired at boot via
	// SetSessionOwnerUserResolver where the agents registry is in scope; nil
	// or a miss leaves the caller as p.UserID. Used to attribute per-owner
	// data (data tables) to the human behind an agent session — agent spawns
	// authenticate with a shared internal token, so p.UserID alone is not the
	// real owner.
	sessionOwnerUser func(sessionID string) (userID string, ok bool)

	// userName resolves a wick user id to a display name. Wired at boot via
	// SetUserNameResolver where the login service is in scope; nil leaves
	// Ctx.UserName empty and connectors fall back to the raw id (or omit it).
	// Lets an op report "written by Yoga" to the model instead of a uuid it
	// can neither read nor use.
	userName func(userID string) (name string, ok bool)

	// userTags resolves a wick user id to its filter tag ids. Wired at boot
	// via SetUserFilterTagResolver; nil means no per-account tag share can be
	// proven for a caller known only by id (see AccountUsableBy).
	userTags func(ctx context.Context, userID string) []string
	// typeOwner resolves a connector key to its creator (custom connectors),
	// used by the type-level sharing gate (type_share.go). nil = no owners.
	typeOwner func(ctx context.Context, key string) string
	// typeCache memoises restrictedTypes (type_share.go) so the sharing gate
	// adds no query to hot listings; writes through Service invalidate it.
	typeCache typeShareCache

	// runObserver, when set, is notified as a run enters "running" and again when
	// it reaches a terminal status, so the agent conversation UI can surface a
	// per-tool-call Cancel button (it needs the connector run id, which is created
	// here and otherwise never leaves this package). Wired at boot via
	// SetRunObserver where the agents SSE broadcaster is in scope; nil = no-op.
	// Fired only for runs that have a sessionID (an agent turn) — a PAT call has
	// no conversation to surface a button in.
	runObserver func(ev RunEvent)

	// inflight tracks the cancel func of EVERY op currently executing, keyed by
	// run id, so CancelRun can abort one run (the per-run Kill button) regardless
	// of whether it has a session. bySession is a secondary index (sessionID ->
	// set of runIDs) so CancelSession can abort every op bound to a live session
	// at once. Both guarded by inflightMu.
	inflightMu sync.Mutex
	inflight   map[string]context.CancelFunc  // runID -> cancel
	bySession  map[string]map[string]struct{} // sessionID -> set of runIDs
}

// tagSeeder is the slice of the tags service Bootstrap needs. Keeping
// it as an interface avoids an import cycle and makes the test double
// trivial.
type tagSeeder interface {
	EnsureToolDefaultTags(ctx context.Context, toolPath string, defaults []tool.DefaultTag) error
}

// tagSwapper is the optional half of a tagSeeder that re-tags rows seeded
// before their connector's DefaultTags changed.
type tagSwapper interface {
	SwapToolTag(ctx context.Context, toolPath, from string, to tool.DefaultTag) error
}

// retiredTags lists, per connector key, a tag an older build seeded that
// DefaultTags has since replaced. EnsureToolDefaultTags never touches a
// row that already has links, so without this the old tag would stick.
var retiredTags = map[string]struct {
	from string
	to   tool.DefaultTag
}{
	"notifications": {from: tags.Communication.Name, to: tags.Platform},
}

// SetTags wires the tags service used to attach Meta.DefaultTags onto
// every connector row at boot. Call before Bootstrap. nil disables tag
// seeding.
func (s *Service) SetTags(t tagSeeder) {
	s.tags = t
}

// SetSessionOwnerBotResolver wires the hook that maps an agent session id
// to the bot user id of the channel instance owning it. Called once at boot
// from the API server where the channel registry is available. The Slack
// connector's "Sent using @bot" footer uses the resolved id so a send
// always names the session owner's bot rather than the sending connector's.
func (s *Service) SetSessionOwnerBotResolver(fn func(sessionID string) (string, bool)) {
	s.sessionOwnerBot = fn
}

// effectiveCaller is the user id an op sees as its caller. An agent turn
// authenticates with a shared principal, so the session's owner is the
// real person; a lent connector overrides that and keeps the lender.
func (s *Service) effectiveCaller(userID, sessionID string, lent bool) string {
	if lent || s.sessionOwnerUser == nil || sessionID == "" {
		return userID
	}
	if uid, ok := s.sessionOwnerUser(sessionID); ok && uid != "" {
		return uid
	}
	return userID
}

// SetSessionOwnerUserResolver wires the hook that maps an agent session id to
// the wick user id that owns it. Called once at boot from the API server where
// the agents registry is available. Lets per-owner connector ops (data tables)
// attribute create/access to the human behind the session rather than the
// shared internal agent principal.
func (s *Service) SetSessionOwnerUserResolver(fn func(sessionID string) (string, bool)) {
	s.sessionOwnerUser = fn
}

// SetUserNameResolver wires the hook that maps a wick user id to a display
// name. Called once at boot from the API server where the login service is
// available. Connectors use it to name people to the model rather than
// handing it a uuid — see Ctx.UserName.
func (s *Service) SetUserNameResolver(fn func(userID string) (string, bool)) {
	s.userName = fn
}

// SetUserFilterTagResolver wires the hook that maps a wick user id to its
// filter tag ids. Called once at boot from the API server.
func (s *Service) SetUserFilterTagResolver(fn func(ctx context.Context, userID string) []string) {
	s.userTags = fn
}

// AccountUsableBy reports whether userID may run as acc on row, by the same
// rule the account list uses (AccountVisibleTo): their own account, the
// shared pool, an account shared with a tag they carry, or an instance they
// own. Admin rights are deliberately not consulted: callers that only know
// the effective user id (a connector's own second gate) must not widen
// access past what that user could pick on the connector page as a
// non-admin.
func (s *Service) AccountUsableBy(ctx context.Context, row entity.Connector, acc entity.ConnectorAccount, userID string) (bool, error) {
	caller := AccountAccess{UserID: userID, Privileged: OwnsConnector(row, userID)}
	if s.userTags != nil && userID != "" {
		caller.TagIDs = s.userTags(ctx, userID)
	}
	accTags, err := s.repo.AccountFilterTagIDs(ctx, []string{acc.ID})
	if err != nil {
		return false, fmt.Errorf("resolve account tags: %w", err)
	}
	return AccountVisibleTo(row, acc, accTags[acc.ID], caller), nil
}

// RunEvent is emitted to the runObserver as a run starts and finishes, so the
// conversation UI can show/hide a per-tool-call Cancel button. Running=true is
// the start (Status "running"); Running=false is the terminal update carrying
// the final Status. RunID is what the FE passes to the cancel route.
type RunEvent struct {
	SessionID    string
	RunID        string
	ConnectorID  string
	OperationKey string
	Status       entity.ConnectorRunStatus
	Running      bool
}

// SetRunObserver wires the hook notified as connector runs start/finish. Called
// once at boot where the agents SSE broadcaster is in scope, so a running
// connector run (and its run id) can be surfaced to the conversation UI for a
// per-run Cancel button. nil disables it.
func (s *Service) SetRunObserver(fn func(RunEvent)) {
	s.runObserver = fn
}

// emitRun notifies the observer (if set) for a session-scoped run. No-op for
// runs with no session — there's no conversation to surface a button in.
func (s *Service) emitRun(sessionID, runID, connectorID, opKey string, status entity.ConnectorRunStatus, running bool) {
	if s.runObserver == nil || sessionID == "" {
		return
	}
	s.runObserver(RunEvent{
		SessionID:    sessionID,
		RunID:        runID,
		ConnectorID:  connectorID,
		OperationKey: opKey,
		Status:       status,
		Running:      running,
	})
}

// SetEnc wires the encrypted-fields cipher in after construction. Call
// once at boot from server.go, before Execute is reachable. Passing nil
// is allowed — Execute then runs without any masking.
func (s *Service) SetEnc(e *enc.Service) {
	s.enc = e
}

// Enc exposes the encrypted-fields cipher for callers that must
// tokenize values outside an Execute round-trip (wick_session_workspace
// encrypts user-typed secrets before persisting instance config). May be
// nil — callers must treat that as "encryption unavailable".
func (s *Service) Enc() *enc.Service {
	return s.enc
}

// SetConfigs wires the central configs.Service used to store per-
// instance config rows under owner = "connector:{id}". When nil,
// reads fall back to the legacy JSON blob on entity.Connector. Call
// at boot before Bootstrap so seeded rows get their config rows
// reconciled into the configs table.
func (s *Service) SetConfigs(c *configs.Service) {
	s.cfgs = c
}

// NewService wires a Service around an existing Repo and the default
// HTTP client. The HTTP client is the one Ctx.HTTP exposes to every
// ExecuteFunc — replace with a custom client at construction time when
// tests need a transport hook.
// InflightCount is how many connector operations are executing right now. A
// single op can legitimately take minutes (a big Metabase query, a slow
// third-party API), which is exactly why a restart must not cut it off.
func (s *Service) InflightCount() int {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return len(s.inflight)
}

func NewService(r *Repo) *Service {
	svc := &Service{
		repo:       r,
		httpClient: connector.NewHTTPClient(),
		modules:    make(map[string]connector.Module),
		rl:         newRateLimiter(),
		metrics:    metrics.Noop{},
		inflight:   make(map[string]context.CancelFunc),
		bySession:  make(map[string]map[string]struct{}),
	}
	upgrade.Register("connector ops", svc.InflightCount)
	return svc
}

// SetMetrics wires a telemetry recorder into the service. Call once at
// boot before the server starts accepting requests. Passing nil is safe
// — the Noop recorder is used instead.
func (s *Service) SetMetrics(rec metrics.Recorder) {
	if rec == nil {
		s.metrics = metrics.Noop{}
		return
	}
	s.metrics = rec
}

// IdentityLookup returns a user and their filter tag ids.
type IdentityLookup func(ctx context.Context, userID string) (*entity.User, []string, error)

// SetIdentityLookup wires the user lookup lent connectors run through
// (see LendingScope). Set once at boot.
func (s *Service) SetIdentityLookup(f IdentityLookup) { s.identity = f }

// internalAgentUserID mirrors mcp.InternalAgentUserID (not imported here to
// keep connectors free of the mcp package): the synthetic principal of
// wick's own internal token, which is nobody in particular.
const internalAgentUserID = "wick-agent-internal"

// lendRequester is who really asked for a lent call. The token principal
// (the caller before the lend swapped in the lender) is that person: a
// per-sender spawn's token is minted for whoever triggered it, so in a
// shared thread it names the person who spoke, not the session owner.
// Only when the principal is wick itself (or absent) does the session
// owner stand in.
func (s *Service) lendRequester(principal, sessionID string) string {
	if principal != "" && principal != internalAgentUserID {
		return principal
	}
	return s.effectiveCaller(principal, sessionID, false)
}

// callDetails describes a refused call for its error message: the
// effective caller, the lend if any, and the account with its owner.
func (s *Service) callDetails(c entity.Connector, p ExecuteParams, lent bool, requester string, acc *entity.ConnectorAccount) connector.CallDetails {
	d := connector.CallDetails{ConnectorLabel: c.Label, ConnectorID: c.ID, CallerID: p.UserID, AccountID: p.AccountID}
	if lent {
		d.LenderID = p.UserID
		d.RequesterID = s.lendRequester(requester, p.SessionID)
	}
	if acc != nil {
		d.AccountOwnerID = acc.WickUserID
	}
	if s.userName != nil {
		d.Name = func(id string) string { n, _ := s.userName(id); return n }
	}
	return d
}

// lendIdentity is who a call on connectorID runs as when the agent scope
// on ctx lends it and the caller cannot reach it on their own: the
// lender, with their tags. false keeps the caller — nothing is lent, the
// caller reaches it already (their own access comes first), or the
// lender lost it.
func (s *Service) lendIdentity(ctx context.Context, connectorID, userID string, userTagIDs []string, isAdmin bool) (*entity.User, []string, bool) {
	ls, ok := AgentScopeFrom(ctx).(LendingScope)
	if !ok || s.identity == nil {
		return nil, nil, false
	}
	lenderID, ok := ls.LentBy(connectorID)
	if !ok || lenderID == "" || lenderID == userID {
		return nil, nil, false
	}
	own, err := s.isVisibleDirect(ctx, connectorID, userID, userTagIDs, isAdmin)
	if err != nil || (own && !s.lendFillsMissingAccount(ctx, connectorID, userID, lenderID)) {
		return nil, nil, false
	}
	if lv, _, _ := callerLevel(ctx, userID, connectorID, true); lv == "off" {
		return nil, nil, false
	}
	lender, tags, err := s.identity(ctx, lenderID)
	if err != nil || lender == nil {
		return nil, nil, false
	}
	if vis, err := s.isVisibleDirect(ctx, connectorID, lender.ID, tags, lender.IsAdmin()); err != nil || !vis {
		return nil, nil, false
	}
	return lender, tags, true
}

// isLenderOf reports whether userID is who the agent scope on ctx lends
// connectorID from.
func isLenderOf(ctx context.Context, connectorID, userID string) bool {
	ls, ok := AgentScopeFrom(ctx).(LendingScope)
	if !ok || userID == "" {
		return false
	}
	lender, ok := ls.LentBy(connectorID)
	return ok && lender == userID
}

// lendFillsMissingAccount reports whether a caller who reaches a connector
// on their own still needs the lend: the instance runs every call on the
// caller's own connected account (per-user / SSO), the caller has none and
// the lender has one. Without this, reaching the row would win over the
// lend and the call would fail asking the caller to connect an account the
// owner already lends them. The shared-credential policy is not consulted:
// custom per-user rows never fall back to it, and the owner chose to lend.
func (s *Service) lendFillsMissingAccount(ctx context.Context, connectorID, userID, lenderID string) bool {
	row, err := s.repo.Get(ctx, connectorID)
	if err != nil || row == nil || !row.EnableSSO {
		return false
	}
	if mine, err := s.OwnAccount(ctx, connectorID, userID); err != nil || mine != nil {
		return false
	}
	theirs, err := s.OwnAccount(ctx, connectorID, lenderID)
	return err == nil && theirs != nil
}

// NewServiceFromDB is a convenience constructor for the web server and
// worker — both already hold a *gorm.DB.
func NewServiceFromDB(db *gorm.DB) *Service {
	s := NewService(NewRepo(db))
	s.typeState = newTypeStateStore(db)
	return s
}

// SetTypeStateDB wires the connector-type enable/disable overlay after
// construction (for call sites that build the Service via NewService). nil db
// leaves every type enabled.
func (s *Service) SetTypeStateDB(db *gorm.DB) {
	s.typeState = newTypeStateStore(db)
}

// registerInflight records an in-flight op's cancel func by run id (so CancelRun
// can abort exactly this run) and, when it has a session, indexes it under that
// session (so CancelSession can abort the whole group).
func (s *Service) registerInflight(sessionID, runID string, cancel context.CancelFunc) {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	s.inflight[runID] = cancel
	if sessionID != "" {
		set := s.bySession[sessionID]
		if set == nil {
			set = make(map[string]struct{})
			s.bySession[sessionID] = set
		}
		set[runID] = struct{}{}
	}
}

// deregisterInflight drops a finished op's entry from both indexes, pruning the
// session bucket once empty so the maps don't grow unbounded.
func (s *Service) deregisterInflight(sessionID, runID string) {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	delete(s.inflight, runID)
	if sessionID != "" {
		if set := s.bySession[sessionID]; set != nil {
			delete(set, runID)
			if len(set) == 0 {
				delete(s.bySession, sessionID)
			}
		}
	}
}

// CancelRun aborts one in-flight op by run id (the per-run Kill button). Returns
// true if a running op was found and cancelled. Cancelling its context unblocks
// the plugin gRPC stream so op.Execute returns and its deferred finalizer flips
// the row to "cancelled". Unknown / already-finished run → false.
func (s *Service) CancelRun(runID string) bool {
	if strings.TrimSpace(runID) == "" {
		return false
	}
	s.inflightMu.Lock()
	cancel := s.inflight[runID]
	s.inflightMu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	log.Info().Str("run_id", runID).Msg("connectors: cancelled run on request")
	return true
}

// CancelSession aborts every op currently executing under sessionID and returns
// how many it cancelled. Cancelling each op's context unblocks its plugin gRPC
// stream, so op.Execute returns and its deferred finalizer flips the run row to
// "cancelled" — no op is left running in the background against a session that's
// gone. Called when a live browser session is closed (session_close). Safe to
// call for an unknown session (returns 0). Entries are removed by the ops' own
// deferred deregister, so a cancelled op won't be cancelled twice.
func (s *Service) CancelSession(sessionID string) int {
	if strings.TrimSpace(sessionID) == "" {
		return 0
	}
	s.inflightMu.Lock()
	set := s.bySession[sessionID]
	cancels := make([]context.CancelFunc, 0, len(set))
	for runID := range set {
		if c := s.inflight[runID]; c != nil {
			cancels = append(cancels, c)
		}
	}
	s.inflightMu.Unlock()
	// Cancel outside the lock: cancel() is fast but a deferred deregister on the
	// aborting goroutine also takes inflightMu, so holding it here could contend.
	for _, c := range cancels {
		c()
	}
	if len(cancels) > 0 {
		log.Info().Str("session_id", sessionID).Int("cancelled", len(cancels)).Msg("connectors: aborted in-flight ops for closed session")
	}
	return len(cancels)
}

// TypeEnabled reports whether the connector type key is enabled. Default-on:
// an unknown key or a nil overlay returns true.
func (s *Service) TypeEnabled(key string) bool {
	return s.typeState.Enabled(key)
}

// SetTypeEnabled flips the connector-type switch. Disabling hides the whole
// connector type from the LLM surface (every instance + operation); the
// manager UI still lists it with a "Disabled" badge so it can be re-enabled.
func (s *Service) SetTypeEnabled(key string, enabled bool) error {
	return s.typeState.SetEnabled(key, enabled)
}

// DisabledTypeKeys returns the set of connector type keys explicitly disabled,
// for the manager list to badge them in one shot.
func (s *Service) DisabledTypeKeys() map[string]bool {
	return s.typeState.disabledKeys()
}

// Bootstrap registers code-side connector definitions for dispatch and
// ensures every registered Key has at least one row in the database.
// Call once at startup with the All() slice from the registry.
//
// For each module: if zero rows currently exist for the Key, an empty
// row is auto-created with Label = Meta.Name and Configs = "{}". This
// makes a fresh deploy ready to use — the admin opens the UI and only
// has to fill in the credentials. Existing rows (and their cred edits)
// are NEVER touched, so an admin who has already filled cred won't see
// the row reset on restart.
//
// Duplicate Keys are an error — one Key may not back two definitions.
// DB rows whose Key has no registered module are tolerated: they show
// up as "deactivated" in the admin UI, and Execute on them returns an
// error.
func (s *Service) Bootstrap(ctx context.Context, mods []connector.Module) error {
	s.mu.Lock()
	for _, m := range mods {
		if _, dup := s.modules[m.Meta.Key]; dup {
			s.mu.Unlock()
			return fmt.Errorf("bootstrap connector: duplicate key %q", m.Meta.Key)
		}
		s.modules[m.Meta.Key] = m
	}
	s.mu.Unlock()

	for _, m := range mods {
		if err := s.seedModuleRows(ctx, m); err != nil {
			return err
		}
	}
	s.backfillSessionConfigDefault(ctx, mods)

	// Reclaim runs left in "running" by a crash/restart or the pre-fix era when a
	// hung op never finalized its row. Anything still "running" and older than a
	// couple of minutes at boot can't be a live op of THIS process, so flip it to
	// "cancelled" — the history UI never wedges on a stale "running". Best-effort.
	if n, err := s.repo.ResetStuckRuns(ctx, time.Now().Add(-2*time.Minute)); err != nil {
		log.Ctx(ctx).Warn().Err(err).Msg("connectors bootstrap: reset stuck runs failed")
	} else if n > 0 {
		log.Ctx(ctx).Info().Int64("count", n).Msg("connectors bootstrap: reclaimed stale running runs")
	}
	// Warm the connector-type sharing cache so the first listing pays nothing.
	_, _ = s.restrictedTypes(ctx)
	return nil
}

// sessionConfigBackfillKey marks that the one-time per-instance
// AllowSessionConfig backfill has run, so it never re-enables a row an
// admin later turns off.
const sessionConfigBackfillKey = "connector_session_config_backfilled"

// backfillSessionConfigDefault flips existing rows of session-config
// capable modules ON once. New rows already inherit the module flag at
// seed/create; this covers rows created before the per-instance toggle
// existed (which sat at the gorm default of false). Runs a single time,
// guarded by a marker — a later admin OFF then sticks.
func (s *Service) backfillSessionConfigDefault(ctx context.Context, mods []connector.Module) {
	if s.cfgs == nil || s.cfgs.Get(sessionConfigBackfillKey) == "done" {
		return
	}
	for _, m := range mods {
		if !m.AllowSessionConfig {
			continue
		}
		rows, err := s.repo.ListByKey(ctx, m.Meta.Key)
		if err != nil {
			continue
		}
		for _, row := range rows {
			if !row.AllowSessionConfig {
				_ = s.repo.SetSessionConfigAllowed(ctx, row.ID, true)
			}
		}
	}
	_ = s.cfgs.Set(ctx, sessionConfigBackfillKey, "done")
}

// seedModuleRows is the per-module half of Bootstrap: auto-create the
// single row of a Fixed module when the Key has none (Fixed hides
// "+ New row", so the row must exist up front), then reconcile every
// row of the Key with the module's declared config schema. Non-fixed
// connectors are never auto-seeded — instances are created explicitly
// via "+ New row" and deleting the last one keeps the connector empty
// across restarts. Existing values are preserved; metadata
// (description, required, secret, ...) is refreshed so renames in code
// propagate without a migration.
func (s *Service) seedModuleRows(ctx context.Context, m connector.Module) error {
	n, err := s.repo.CountByKey(ctx, m.Meta.Key)
	if err != nil {
		return fmt.Errorf("count rows for %q: %w", m.Meta.Key, err)
	}
	if n == 0 && m.Meta.Fixed {
		row := &entity.Connector{
			Key:                    m.Meta.Key,
			Label:                  m.Meta.Name,
			AllowSessionConfig:     m.AllowSessionConfig,
			EnableSSO:              m.DefaultAccess.EnableSSO,
			AllowOthersConnectSSO:  m.DefaultAccess.AllowOthersConnectSSO,
			MultiAccount:           m.DefaultAccess.MultiAccount,
			AllowOthersConfigure:   m.DefaultAccess.AllowOthersConfigure,
			AllowOthersSeeAccounts: m.DefaultAccess.AllowOthersSeeAccounts,
		}
		if err := s.repo.Create(ctx, row); err != nil {
			return fmt.Errorf("seed initial row for %q: %w", m.Meta.Key, err)
		}
	}
	rows, err := s.repo.ListByKey(ctx, m.Meta.Key)
	if err != nil {
		return fmt.Errorf("list rows for %q: %w", m.Meta.Key, err)
	}
	for _, row := range rows {
		configs := m.Configs
		// OAuth connectors get a framework-managed connected_user field
		// injected automatically — no need for each connector to declare it.
		if m.OAuth != nil {
			configs = append(configs, entity.Config{
				Key:         "connected_user",
				Description: "Display name of the connected " + m.OAuth.DisplayName + " account. Set automatically after OAuth connect.",
			})
		}
		if err := s.cfgs.EnsureOwned(ctx, ownerForConnector(row.ID), configs...); err != nil {
			return fmt.Errorf("ensure configs for %q: %w", row.ID, err)
		}
		if s.tags != nil && len(m.Meta.DefaultTags) > 0 {
			path := "/connectors/" + row.ID
			if err := s.tags.EnsureToolDefaultTags(ctx, path, m.Meta.DefaultTags); err != nil {
				return fmt.Errorf("ensure tags for %q: %w", row.ID, err)
			}
			if len(m.Meta.PreviousDefaultTags) > 0 {
				if migrator, ok := s.tags.(interface {
					MigrateDefaultTags(context.Context, string, []string, []tool.DefaultTag) error
				}); ok {
					if err := migrator.MigrateDefaultTags(ctx, path, m.Meta.PreviousDefaultTags, m.Meta.DefaultTags); err != nil {
						return fmt.Errorf("migrate defaults for %q: %w", row.ID, err)
					}
				}
			}
			if r, ok := retiredTags[m.Meta.Key]; ok {
				if sw, ok := s.tags.(tagSwapper); ok {
					if err := sw.SwapToolTag(ctx, path, r.from, r.to); err != nil {
						return fmt.Errorf("swap tag for %q: %w", row.ID, err)
					}
				}
			}
		}
	}
	return nil
}

// SetCatalogRefresh installs the hook wick_get fires before reading a
// module's operations — custom MCP connectors lazily re-sync their
// live tool catalog there. Nil (the default) is a no-op; set once at
// boot before serving.
func (s *Service) SetCatalogRefresh(h func(ctx context.Context, key, instanceID string)) {
	s.catalogRefresh = h
}

// CatalogRefresh runs the lazy catalog re-sync hook, when installed.
// instanceID is the row whose account should authenticate the probe
// (oauth scheme) — servers may expose different tools per account.
func (s *Service) CatalogRefresh(ctx context.Context, key, instanceID string) {
	if s.catalogRefresh != nil {
		s.catalogRefresh(ctx, key, instanceID)
	}
}

// UpsertModule installs or replaces one module in the dispatch map at
// runtime and runs the same row seeding / config reconciliation as
// Bootstrap. This is the post-boot registration path for DB-defined
// custom connectors (save + reload) — built-in modules never change
// after boot. The map swap is atomic under the service mutex: in-
// flight Execute calls keep the module they already resolved, new
// calls see the replacement.
func (s *Service) UpsertModule(ctx context.Context, m connector.Module) error {
	s.mu.Lock()
	s.modules[m.Meta.Key] = m
	s.mu.Unlock()
	return s.seedModuleRows(ctx, m)
}

// RemoveModule drops a module definition at runtime (the reverse of
// UpsertModule), used by the plugin hot-reloader when a plugin is
// uninstalled. The connector vanishes from the LLM surface immediately;
// any DB instance rows persist and become inert (Module() returns false)
// until a module with the same key is registered again.
func (s *Service) RemoveModule(key string) {
	s.mu.Lock()
	delete(s.modules, key)
	s.mu.Unlock()
}

// Modules returns the registered definitions, useful for the
// "+ New instance" picker in the admin UI.
func (s *Service) Modules() []connector.Module {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]connector.Module, 0, len(s.modules))
	for _, m := range s.modules {
		out = append(out, m)
	}
	return out
}

// SessionBases lists the connectors the caller may clone into a session
// workspace: every module offered from its definition, plus capable
// modules with a visible instance whose per-instance toggle is on.
// Deduped by key; instance-backed first, the rest sorted by key.
func (s *Service) SessionBases(ctx context.Context, userID string, tagIDs []string, isAdmin bool) []connector.Module {
	seen := map[string]bool{}
	out := make([]connector.Module, 0)
	if rows, err := s.ListVisibleTo(ctx, userID, tagIDs, isAdmin); err == nil {
		for _, row := range rows {
			if seen[row.Key] {
				continue
			}
			mod, ok := s.Module(row.Key)
			if !ok || !mod.AllowSessionConfig || !row.AllowSessionConfig {
				continue
			}
			seen[row.Key] = true
			out = append(out, mod)
		}
	}
	var defs []connector.Module
	for _, mod := range s.Modules() {
		if mod.SessionBaseFromDefinition && !seen[mod.Meta.Key] {
			defs = append(defs, mod)
		}
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Meta.Key < defs[j].Meta.Key })
	return append(out, defs...)
}

// Module looks up a definition by Key. The second return is false when
// no module is registered for the key (typical when a DB row outlives
// its code definition after a deploy that drops the connector).
func (s *Service) Module(key string) (connector.Module, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.modules[key]
	return m, ok
}

// ── Connector CRUD ───────────────────────────────────────────────────

// Create inserts a new Connector row for the given code-defined Key
// and seeds its per-field config rows in the configs table (owner =
// "connector:{id}"). configs is the credential map keyed by the
// Creds-struct field names; values are written one row per field.
//
// Returns the freshly stored row (with ID stamped).
func (s *Service) Create(ctx context.Context, key, label string, configs map[string]string, createdBy string) (*entity.Connector, error) {
	mod, ok := s.Module(key)
	if !ok {
		return nil, fmt.Errorf("unknown connector key %q", key)
	}
	if mod.Meta.Fixed {
		n, err := s.repo.CountByKey(ctx, key)
		if err != nil {
			return nil, err
		}
		if n >= 1 {
			return nil, ErrFixedInstanceViolation
		}
	}
	if err := s.validateConfigs(mod, "", configs); err != nil {
		return nil, err
	}
	c := &entity.Connector{
		Key:                    key,
		Label:                  label,
		CreatedBy:              createdBy,
		AllowSessionConfig:     mod.AllowSessionConfig,
		EnableSSO:              mod.DefaultAccess.EnableSSO,
		AllowOthersConnectSSO:  mod.DefaultAccess.AllowOthersConnectSSO,
		MultiAccount:           mod.DefaultAccess.MultiAccount,
		AllowOthersConfigure:   mod.DefaultAccess.AllowOthersConfigure,
		AllowOthersSeeAccounts: mod.DefaultAccess.AllowOthersSeeAccounts,
	}
	if err := s.repo.Create(ctx, c); err != nil {
		return nil, err
	}
	owner := ownerForConnector(c.ID)
	if err := s.cfgs.EnsureOwned(ctx, owner, mod.Configs...); err != nil {
		return nil, fmt.Errorf("seed config rows: %w", err)
	}
	for k, v := range configs {
		if err := s.cfgs.SetOwned(ctx, owner, k, v); err != nil {
			return nil, fmt.Errorf("set %s: %w", k, err)
		}
	}
	return c, nil
}

// Get is a thin pass-through to the repo.
func (s *Service) Get(ctx context.Context, id string) (*entity.Connector, error) {
	return s.repo.Get(ctx, id)
}

// List returns every connector row newest first, regardless of tag
// filter or visibility. Used by the admin manager and the retention
// dashboard. UI-layer code is responsible for tag-filtering for
// non-admin views.
func (s *Service) ListByKey(ctx context.Context, key string) ([]entity.Connector, error) {
	return s.repo.ListByKey(ctx, key)
}

func (s *Service) List(ctx context.Context) ([]entity.Connector, error) {
	return s.repo.List(ctx)
}

// ListVisibleTo returns the not-disabled connector rows the caller
// can access, applying the same tag-filter rule as Tools (see
// Repo.ListAccessibleTo). Pass isAdmin=true to bypass tag filtering —
// admins see every row whether or not they carry the row's tags, unless
// the admin_see_all_connectors knob is off (see AdminSeesAllConnectors).
//
// Use this from MCP tools/list and any user-facing surface that
// enumerates connectors; only the admin manager should call List.
//
// Rows the caller CREATED are included regardless of tags, the same rule
// ListForManager applies — otherwise a creator can administer a row from
// the dashboard while their own agent session cannot see it, which is how
// an admin-created custom connector ended up present in /admin/connectors
// and absent from wick_list. See ownershipReaches for when this applies.
func (s *Service) ListVisibleTo(ctx context.Context, userID string, userTagIDs []string, isAdmin bool) ([]entity.Connector, error) {
	rows, err := s.listVisibleTo(ctx, userID, userTagIDs, isAdmin)
	if err != nil {
		return nil, err
	}
	// An agent session sees only its checklist, whatever its owner reaches.
	rows = filterRowsByScope(ctx, rows)
	// Plus what the agent's owner lends and the caller cannot reach.
	if ls, ok := AgentScopeFrom(ctx).(LendingScope); ok {
		have := make(map[string]bool, len(rows))
		for _, r := range rows {
			have[r.ID] = true
		}
		for _, id := range ls.LentIDs() {
			if have[id] {
				continue
			}
			if _, _, lent := s.lendIdentity(ctx, id, userID, userTagIDs, isAdmin); !lent {
				continue
			}
			if row, err := s.repo.Get(ctx, id); err == nil && !row.Disabled {
				rows = append(rows, *row)
			}
		}
	}
	return rows, nil
}

func (s *Service) listVisibleTo(ctx context.Context, userID string, userTagIDs []string, isAdmin bool) ([]entity.Connector, error) {
	rows, err := s.listVisibleByTags(ctx, userID, userTagIDs, isAdmin)
	if err != nil {
		return nil, err
	}
	return s.filterRowsByType(ctx, rows, userID, isAdmin, true), nil
}

func (s *Service) listVisibleByTags(ctx context.Context, userID string, userTagIDs []string, isAdmin bool) ([]entity.Connector, error) {
	if s.adminBypassUse(isAdmin) {
		rows, err := s.repo.List(ctx)
		if err != nil {
			return nil, err
		}
		// Admin sees disabled rows in the manager but not in MCP/test
		// surfaces — strip them here so callers don't have to.
		filtered := rows[:0]
		for _, r := range rows {
			if !r.Disabled {
				filtered = append(filtered, r)
			}
		}
		return filtered, nil
	}
	rows, err := s.repo.ListAccessibleTo(ctx, userTagIDs)
	if err != nil {
		return nil, err
	}
	if !s.ownershipReaches(ctx, userID) {
		return rows, nil
	}
	owned, err := s.repo.ListOwnedBy(ctx, userID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		seen[r.ID] = struct{}{}
	}
	for _, r := range owned {
		// Disabled rows stay out of every MCP/test surface, owned or not —
		// the tag query already excludes them and an owner is no exception.
		if r.Disabled {
			continue
		}
		if _, dup := seen[r.ID]; dup {
			continue
		}
		seen[r.ID] = struct{}{}
		rows = append(rows, r)
	}
	return rows, nil
}

// ownershipReaches reports whether ownership may widen what this caller
// sees. False for an anonymous caller — CreatedBy "" must never match
// userID "", which would hand every ownerless row to an unauthenticated
// request — and false for an already-narrowed principal, where a
// sub-agent would otherwise inherit its parent's rows past the profile's
// allow list (see login.WithScopedUser).
func (s *Service) ownershipReaches(ctx context.Context, userID string) bool {
	return userID != "" && !login.IsScopedPrincipal(ctx)
}

// AdminSeesAllConnectors reports whether an admin bypasses tag filtering on
// connector instances and account visibility — the admin_see_all_connectors
// knob, which is deliberately NOT the same switch as the sessions/projects
// one: answering both with one switch is how an admin who wanted to see a
// project ends up able to post as somebody else's Slack account.
//
// Missing/blank config reads as ON — the behaviour every install had before
// the knob existed. Only an explicit "false" scopes admins like regular
// users. The /admin/connectors panel is NOT affected: it is the
// administration surface and always lists everything.
func (s *Service) AdminSeesAllConnectors() bool {
	if s.cfgs == nil {
		return true
	}
	return adminscope.AdminSeeAllConnectors(s.cfgs)
}

// AdminUsesAllConnectors reports whether an admin may list and run every
// instance — the admin_use_all_connectors knob, which can only narrow the
// look-only admin_see_all_connectors: what the dashboard hides cannot be used.
func (s *Service) AdminUsesAllConnectors() bool {
	if !s.AdminSeesAllConnectors() {
		return false
	}
	if s.cfgs == nil {
		return true
	}
	return adminscope.AdminUseAllConnectors(s.cfgs)
}

// adminBypass reports whether this caller's admin role currently bypasses
// tag filtering in the dashboard — isAdmin AND the see-all knob.
func (s *Service) adminBypass(isAdmin bool) bool {
	return isAdmin && s.AdminSeesAllConnectors()
}

// adminBypassUse is adminBypass for the surfaces that act on a connector:
// wick_list, wick_search and dispatch. Same rule plus the use-all knob.
func (s *Service) adminBypassUse(isAdmin bool) bool {
	return isAdmin && s.AdminUsesAllConnectors()
}

// FilterBotSlot removes non-SSO instance rows from a row set when at least
// one SSO-enabled row (EnableSSO=true) exists for the same connector key in
// the visible set.
//
// Connectors without OAuthMeta are left untouched — they have no SSO concept.
// Call this after ListVisibleTo before surfacing rows to the LLM via wick_list.
func (s *Service) FilterBotSlot(rows []entity.Connector) []entity.Connector {
	// Collect which keys have ≥1 EnableSSO row in the visible set.
	ssoKeys := map[string]bool{}
	for _, row := range rows {
		mod, ok := s.Module(row.Key)
		if !ok || mod.OAuth == nil {
			continue
		}
		if row.EnableSSO {
			ssoKeys[row.Key] = true
		}
	}
	if len(ssoKeys) == 0 {
		return rows
	}
	out := rows[:0:len(rows)]
	for _, row := range rows {
		mod, ok := s.Module(row.Key)
		if !ok || mod.OAuth == nil {
			out = append(out, row)
			continue
		}
		// Hide non-SSO rows when SSO rows exist for this key.
		if ssoKeys[row.Key] && !row.EnableSSO {
			continue
		}
		out = append(out, row)
	}
	return out
}

// IsVisibleTo reports whether a single connector row is accessible to
// the caller. Used by tools/call to re-check authorization at dispatch
// time so a stale tools/list snapshot can't be replayed for access.
//
// Must agree with ListVisibleTo, ownership included: a row the caller can
// see but not dispatch is a listing that lies.
//
// A connector the agent's owner lends counts as visible (see
// LendingScope).
func (s *Service) IsVisibleTo(ctx context.Context, connectorID, userID string, userTagIDs []string, isAdmin bool) (bool, error) {
	ok, err := s.isVisibleDirect(ctx, connectorID, userID, userTagIDs, isAdmin)
	if err != nil || ok {
		return ok, err
	}
	_, _, lent := s.lendIdentity(ctx, connectorID, userID, userTagIDs, isAdmin)
	return lent, nil
}

// isVisibleDirect is IsVisibleTo without lending: the caller's own reach,
// narrowed by the agent scope.
func (s *Service) isVisibleDirect(ctx context.Context, connectorID, userID string, userTagIDs []string, isAdmin bool) (bool, error) {
	if scope := AgentScopeFrom(ctx); scope != nil && !scope.AllowConnector(connectorID) {
		return false, nil
	}
	if lv, _, _ := callerLevel(ctx, userID, connectorID, false); lv == "off" {
		return false, nil
	}
	if fs, ok := AgentScopeFrom(ctx).(AgentFeatureScope); ok {
		row, err := s.repo.Get(ctx, connectorID)
		if err != nil {
			return false, err
		}
		if !fs.AllowKey(row.Key) {
			return false, nil
		}
	}
	if s.adminBypassUse(isAdmin) {
		c, err := s.repo.Get(ctx, connectorID)
		if err != nil {
			return false, err
		}
		return !c.Disabled, nil
	}
	if s.ownershipReaches(ctx, userID) {
		row, err := s.repo.Get(ctx, connectorID)
		if err == nil && !row.Disabled && OwnsConnector(*row, userID) {
			return true, nil
		}
	}
	ok, err := s.repo.IsAccessibleTo(ctx, connectorID, userTagIDs)
	if err != nil || !ok {
		return ok, err
	}
	// Type-level sharing (type_share.go): a hidden connector type is not
	// dispatchable by someone it was not shared with.
	row, err := s.repo.Get(ctx, connectorID)
	if err != nil {
		return false, err
	}
	return s.typeVisibleToUse(ctx, row.Key, userID, isAdmin), nil
}

// ListForManager returns rows the caller can see in the admin manager.
// Unlike ListVisibleTo, disabled rows are included so users can re-
// enable or delete them. Admins see every row while
// admin_see_all_connectors is on.
//
// Rows the caller CREATED are always included, regardless of tags. A new
// instance inherits the connector type's default tags, which are usually
// filter tags the creator does not carry — so without this the person who
// just made an instance could not see it, and with
// admin_see_all_connectors off not even being an admin helped. Creating
// something and immediately losing it is not an access policy.
func (s *Service) ListForManager(ctx context.Context, userID string, userTagIDs []string, isAdmin bool) ([]entity.Connector, error) {
	if s.adminBypass(isAdmin) {
		return s.repo.List(ctx)
	}
	rows, err := s.repo.ListAccessibleForManager(ctx, userTagIDs)
	if err != nil {
		return nil, err
	}
	owned, err := s.repo.ListOwnedBy(ctx, userID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		seen[r.ID] = struct{}{}
	}
	for _, r := range owned {
		if _, dup := seen[r.ID]; !dup {
			rows = append(rows, r)
		}
	}
	return s.filterRowsByType(ctx, rows, userID, isAdmin, false), nil
}

// IsManageableBy reports whether the caller may operate on a row from
// the manager UI. Disabled rows are still manageable — the caller may
// be re-enabling them.
//
// Three ways in, and ownership is one of them: admin while
// admin_see_all_connectors is on, the row's creator, or a tag the row
// carries. Ownership used to be missing, which is how a freshly created
// instance answered "connector not found" to the person who created it.
func (s *Service) IsManageableBy(ctx context.Context, connectorID, userID string, userTagIDs []string, isAdmin bool) (bool, error) {
	row, err := s.repo.Get(ctx, connectorID)
	if err != nil {
		return false, err
	}
	if s.adminBypass(isAdmin) || OwnsConnector(*row, userID) {
		return true, nil
	}
	ok, err := s.repo.IsAccessibleForManager(ctx, connectorID, userTagIDs)
	if err != nil || !ok {
		return ok, err
	}
	return s.TypeVisibleTo(ctx, row.Key, userID, isAdmin), nil
}

// Update writes label / configs / disabled changes. Identity fields
// (Key, CreatedBy, CreatedAt) are immutable and untouched.
//
// Per-field config values land in the configs table (owner =
// "connector:{id}"); only declared keys are written, unknown keys are
// silently dropped to keep stale form fields from polluting storage.
func (s *Service) Update(ctx context.Context, id, label string, configs map[string]string, disabled bool) error {
	if row, err := s.repo.Get(ctx, id); err == nil {
		if mod, ok := s.Module(row.Key); ok {
			if err := s.validateConfigs(mod, ownerForConnector(id), configs); err != nil {
				return err
			}
		}
	}
	if err := s.repo.Update(ctx, &entity.Connector{
		ID:       id,
		Label:    label,
		Disabled: disabled,
	}); err != nil {
		return err
	}
	owner := ownerForConnector(id)
	declared := make(map[string]bool, len(configs))
	for _, row := range s.cfgs.ListOwned(owner) {
		declared[row.Key] = true
	}
	for k, v := range configs {
		if !declared[k] {
			continue
		}
		if err := s.cfgs.SetOwned(ctx, owner, k, v); err != nil {
			return fmt.Errorf("set %s: %w", k, err)
		}
	}
	return nil
}

// validateConfigs runs mod's ValidateConfig over the values a write would
// change. Skipped: empty values (a blank secret keeps the stored one),
// encrypted tokens (nothing to read), and values equal to what owner
// already stores, so a bad value saved before validation existed never
// blocks editing another field. owner "" is a new instance.
func (s *Service) validateConfigs(mod connector.Module, owner string, configs map[string]string) error {
	if mod.ValidateConfig == nil {
		return nil
	}
	for k, v := range configs {
		if strings.TrimSpace(v) == "" || enc.IsToken(v) || enc.IsMasterToken(v) {
			continue
		}
		if owner != "" && s.cfgs.GetOwned(owner, k) == v {
			continue
		}
		if err := mod.ValidateConfig(k, v); err != nil {
			return err
		}
	}
	return nil
}

// ClearConfig empties one stored config value on connector id. Update
// treats a blank secret as "keep", so this is the only way to remove a
// stored secret. The key must be declared by the module and not Required
// (a required field is replaced, never emptied); locked and env-overridden
// rows are refused by configs.ClearOwned.
func (s *Service) ClearConfig(ctx context.Context, id, key string) error {
	row, err := s.repo.Get(ctx, id)
	if err != nil {
		return err
	}
	mod, ok := s.Module(row.Key)
	if !ok {
		return fmt.Errorf("connector module %q is not registered", row.Key)
	}
	var spec *entity.Config
	for i := range mod.Configs {
		if mod.Configs[i].Key == key {
			spec = &mod.Configs[i]
			break
		}
	}
	if spec == nil {
		return fmt.Errorf("config %q is not declared by connector %q", key, row.Key)
	}
	if spec.Required {
		return fmt.Errorf("config %q is required — replace its value instead of clearing it", key)
	}
	return s.cfgs.ClearOwned(ctx, ownerForConnector(id), key)
}

// SetDisabled toggles the row-level off-switch.
func (s *Service) SetDisabled(ctx context.Context, id string, disabled bool) error {
	return s.repo.SetDisabled(ctx, id, disabled)
}

// SetOwner re-stamps the instance's owner — the user OwnsConnector reads.
// Admin-only by construction: the only caller is the admin connectors page,
// because an owner who could hand ownership on would also be handing on the
// right to see every account connected to the row.
func (s *Service) SetOwner(ctx context.Context, id, userID string) error {
	return s.repo.SetCreatedBy(ctx, id, userID)
}

// SetDescription updates the per-instance AI-facing description (empty clears).
func (s *Service) SetDescription(ctx context.Context, id, description string) error {
	return s.repo.SetDescription(ctx, id, description)
}

// SetRateLimit updates the calls-per-minute cap for a connector instance.
// Pass 0 to remove the limit.
func (s *Service) SetRateLimit(ctx context.Context, id string, rpm int) error {
	return s.repo.SetRateLimit(ctx, id, rpm)
}

// ── ConnectorAccount ─────────────────────────────────────────────────

// ListAccounts returns all connected OAuth accounts for a connector instance.
// ListAccountsFor is ListAccounts for many instances at once — one query
// instead of one per row. See Repo.ListAccountsFor.
func (s *Service) ListAccountsFor(ctx context.Context, connectorIDs []string) (map[string][]entity.ConnectorAccount, error) {
	return s.repo.ListAccountsFor(ctx, connectorIDs)
}

func (s *Service) ListAccounts(ctx context.Context, connectorID string) ([]entity.ConnectorAccount, error) {
	return s.repo.ListAccounts(ctx, connectorID)
}

func (s *Service) SaveAccount(ctx context.Context, connectorID, wickUserID, externalUserID, displayName, accessToken string) error {
	row, err := s.repo.Get(ctx, connectorID)
	if err != nil {
		return err
	}
	acc := &entity.ConnectorAccount{
		ConnectorID:    connectorID,
		WickUserID:     wickUserID,
		ExternalUserID: externalUserID,
		DisplayName:    displayName,
		AccessToken:    accessToken,
	}
	return s.repo.UpsertAccount(ctx, acc, row.MultiAccount)
}

// SaveAccountTokens is SaveAccount for flows that also carry a refresh
// token and expiry (OAuth MCP per-user connect). Same MultiAccount upsert
// rules as SaveAccount.
func (s *Service) SaveAccountTokens(ctx context.Context, connectorID, wickUserID, externalUserID, displayName, accessToken, refreshToken string, expiresAt *time.Time) error {
	row, err := s.repo.Get(ctx, connectorID)
	if err != nil {
		return err
	}
	// A refresh token outlives the access token, so it is never stored in
	// plaintext. Callers that already encrypted it pass it through.
	if refreshToken != "" && s.enc != nil && !s.enc.Disabled() &&
		!enc.IsMasterToken(refreshToken) && !strings.HasPrefix(refreshToken, "wick_enc_") {
		if refreshToken, err = s.enc.EncryptMaster(refreshToken); err != nil {
			return fmt.Errorf("encrypt refresh token: %w", err)
		}
	}
	acc := &entity.ConnectorAccount{
		ConnectorID:    connectorID,
		WickUserID:     wickUserID,
		ExternalUserID: externalUserID,
		DisplayName:    displayName,
		AccessToken:    accessToken,
		RefreshToken:   refreshToken,
		ExpiresAt:      expiresAt,
		UpdatedAt:      time.Now(),
	}
	if err := s.repo.UpsertAccount(ctx, acc, row.MultiAccount); err != nil {
		return err
	}
	// A failed permission probe must not turn a successful consent into a failed login.
	if mod, ok := s.Module(row.Key); ok && mod.HealthCheck != nil {
		if _, err := s.RunAccountHealthCheck(ctx, connectorID, acc.ID, wickUserID); err != nil {
			log.Warn().Str("connector_id", connectorID).Str("account_id", acc.ID).Msg("account connected; permission check failed, retry from Manage Operations")
		}
	}
	return nil
}

// UpdateAccountTokens persists a refreshed token set onto one account.
func (s *Service) UpdateAccountTokens(ctx context.Context, accountID, accessToken, refreshToken string, expiresAt *time.Time) error {
	return s.repo.UpdateAccountTokens(ctx, accountID, accessToken, refreshToken, expiresAt)
}

// DeleteAccount removes one connected account by ID.
func (s *Service) DeleteAccount(ctx context.Context, accountID string) error {
	return s.repo.DeleteAccount(ctx, accountID)
}

// AccountOpState values accepted by SetAccountOpOverride.
const (
	// AccountOpInherit drops the override so the account follows the instance.
	AccountOpInherit = "inherit"
	// AccountOpOn forces the operation on for this account even when the
	// instance has it off.
	AccountOpOn = "on"
	// AccountOpOff forces it off even when the instance has it on.
	AccountOpOff = "off"
)

// SetAccountOpOverride sets one operation's state for one account.
//
// "inherit" DELETES the key rather than storing a value: an override that
// happens to agree with the instance today would silently stop agreeing the
// moment the instance changed, which is exactly the surprise inheritance is
// supposed to prevent.
func (s *Service) SetAccountOpOverride(ctx context.Context, accountID, opKey, state string) error {
	acc, err := s.repo.GetAccountByID(ctx, accountID)
	if err != nil {
		return err
	}
	overrides := AccountOpOverrides(acc)
	if overrides == nil {
		overrides = map[string]bool{}
	}
	switch state {
	case AccountOpInherit:
		delete(overrides, opKey)
	case AccountOpOn:
		overrides[opKey] = true
	case AccountOpOff:
		overrides[opKey] = false
	default:
		return fmt.Errorf("unknown account op state %q (want inherit, on or off)", state)
	}
	if len(overrides) == 0 {
		// Store "" rather than "{}" so "has no overrides" is one value, not
		// two that the reader has to treat alike.
		return s.repo.SetAccountOpOverrides(ctx, accountID, "")
	}
	b, err := json.Marshal(overrides)
	if err != nil {
		return err
	}
	return s.repo.SetAccountOpOverrides(ctx, accountID, string(b))
}

// SetAccountDisabledOps updates which operations are disabled for an account.
// opKeys is the list of op keys to disable — empty slice clears all.
// Every listed key becomes a forced OFF override and everything else goes
// back to inheriting, which is what the binary editor this backs means by
// "unchecked". It writes the override map, not the legacy array, so the two
// representations can never drift apart.
func (s *Service) SetAccountDisabledOps(ctx context.Context, accountID string, opKeys []string) error {
	if len(opKeys) == 0 {
		return s.repo.SetAccountOpOverrides(ctx, accountID, "")
	}
	overrides := make(map[string]bool, len(opKeys))
	for _, k := range opKeys {
		overrides[k] = false
	}
	b, err := json.Marshal(overrides)
	if err != nil {
		return err
	}
	return s.repo.SetAccountOpOverrides(ctx, accountID, string(b))
}

// AccountOpOverrides parses an account's per-operation overrides into
// opKey → forced state. A present key means this account overrides the
// instance; an absent key means it inherits. nil is a perfectly good
// "inherits everything".
//
// Falls back to the legacy DisabledOps array when OpOverrides is empty, so
// accounts configured before the three-state model keep the behaviour they
// were given — every key in that array reads as a forced OFF.
func AccountOpOverrides(acc *entity.ConnectorAccount) map[string]bool {
	if acc == nil {
		return nil
	}
	if acc.OpOverrides != "" {
		var m map[string]bool
		if err := json.Unmarshal([]byte(acc.OpOverrides), &m); err == nil && len(m) > 0 {
			return m
		}
	}
	if acc.DisabledOps == "" {
		return nil
	}
	var keys []string
	if err := json.Unmarshal([]byte(acc.DisabledOps), &keys); err != nil {
		return nil
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = false
	}
	return out
}

// AccountOpState is one operation's state for one account, resolved: what
// actually applies, whether that came from an override or from the instance,
// and what the instance says — so the UI can show "inherited (off)" and
// "overridden on" as different things rather than one checkbox.
type AccountOpState struct {
	Key string
	// Enabled is what applies to this account right now.
	Enabled bool
	// Overridden is true when this account states its own answer; false
	// means it follows the instance.
	Overridden bool
	// Inherited is what the instance says, shown as the value the account
	// would fall back to when the override is cleared.
	Inherited bool
	// SystemDisabled is the health-check lock on this credential. It is a
	// ceiling, not a default: an override cannot switch an operation back
	// on when the credential genuinely lacks the upstream permission, so
	// forcing it would only buy an error from the provider.
	SystemDisabled bool
	Reason         string
}

// ResolveAccountOps resolves every operation in opKeys for one account
// against the instance's own operation state.
//
// Precedence: the account health lock, its manual override, then the instance Enabled flag.
// The instance health report belongs to its shared credential, never to an account.
func ResolveAccountOps(acc *entity.ConnectorAccount, instance map[string]OpState, opKeys []string) []AccountOpState {
	overrides := AccountOpOverrides(acc)
	out := make([]AccountOpState, 0, len(opKeys))
	for _, key := range opKeys {
		st := accountHealthState(acc, key, instance[key])
		inherited := st.Enabled
		forced, overridden := overrides[key]
		enabled := inherited && !st.SystemDisabled
		if overridden {
			enabled = forced && !st.SystemDisabled
		}
		out = append(out, AccountOpState{
			Key:            key,
			Enabled:        enabled,
			Overridden:     overridden,
			Inherited:      inherited,
			SystemDisabled: st.SystemDisabled,
			Reason:         st.SystemDisabledReason,
		})
	}
	return out
}

// AccountOpEnabled answers the single question Execute needs: may this
// account run this operation? Same precedence as ResolveAccountOps.
func AccountOpEnabled(acc *entity.ConnectorAccount, opKey string, st OpState) bool {
	st = accountHealthState(acc, opKey, st)
	if st.SystemDisabled {
		return false
	}
	if forced, ok := AccountOpOverrides(acc)[opKey]; ok {
		return forced
	}
	return st.Enabled
}

// accountHealthLocks is independent of the manual override map.
func accountHealthLocks(acc *entity.ConnectorAccount) map[string]string {
	locks := make(map[string]string)
	if acc != nil && acc.HealthDisabledOps != "" {
		if err := json.Unmarshal([]byte(acc.HealthDisabledOps), &locks); err != nil || locks == nil {
			return make(map[string]string)
		}
	}
	return locks
}

func accountHealthState(acc *entity.ConnectorAccount, key string, st OpState) OpState {
	if acc != nil {
		st.SystemDisabledReason, st.SystemDisabled = accountHealthLocks(acc)[key]
	}
	return st
}

// GetAccount returns one ConnectorAccount by ID.
func (s *Service) GetAccount(ctx context.Context, accountID string) (*entity.ConnectorAccount, error) {
	return s.repo.GetAccountByID(ctx, accountID)
}

// ClearSystemDisabled removes the health-check lock from one operation,
// allowing admin to override a stale or incorrect health-check result.
func (s *Service) ClearSystemDisabled(ctx context.Context, connectorID, opKey string) error {
	return s.repo.ClearSystemDisabled(ctx, connectorID, opKey)
}

// AccessPolicy is the per-instance access policy, written as one unit by
// the Access policy form (SPA POST or the legacy form-post). Grouped into a
// struct rather than positional bools so adding a flag does not silently
// re-order every call site.
type AccessPolicy struct {
	// AllowOthersConfigure: non-admin users with tag access may edit credentials.
	AllowOthersConfigure bool
	// AllowOthersConnectSSO: non-admin users may connect their OAuth account.
	AllowOthersConnectSSO bool
	// EnableSSO: the OAuth flow is active on this instance.
	EnableSSO bool
	// MultiAccount: each OAuth connect adds an account (true) or replaces the
	// existing one (false).
	MultiAccount bool
	// AllowOthersSeeAccounts: connected accounts are a shared pool visible to
	// every user with tag access (true), or private to whoever connected them
	// (false, the default).
	AllowOthersSeeAccounts bool
}

// SetAccessPolicy updates the access policy for a connector instance.
func (s *Service) SetAccessPolicy(ctx context.Context, id string, p AccessPolicy) error {
	return s.repo.SetAccessPolicy(ctx, id, p)
}

// accountTagPathPrefix is the tool_tags path namespace for connected
// accounts. Kept next to AccountTagPath so the prefix and the builder cannot
// drift apart.
const accountTagPathPrefix = "/connector-accounts/"

// AccountTagPath is the tool_tags path an account's access tags live on —
// the account-level sibling of "/connectors/{id}". Admin tags an account
// here to share it with a team without opening the whole pool.
func AccountTagPath(accountID string) string { return accountTagPathPrefix + accountID }

// AccountAccess is who is asking, for account-visibility decisions.
//
// Privileged means "administers this instance" — an admin or the instance
// owner. TagIDs are the caller's filter tags, matched against the tags an
// admin put on the account itself.
type AccountAccess struct {
	UserID     string
	TagIDs     []string
	Privileged bool
}

// AccountAccessFor builds the caller identity that decides which connected
// accounts a person may SEE and may RUN AS.
//
// One function, used by both the listing and the execute gate, because the
// bug it exists to prevent is the two drifting: a dropdown that offers an
// account Execute then refuses. The offer is a promise, and a promise the
// next click breaks is worse than not offering it — the person cannot tell
// whether they lack access or the thing is broken.
//
// Privileged means "administers this instance": its creator, or an admin
// while admin_see_all_connectors is on. With that knob off an admin is
// scoped like anybody else, which is the point of the knob.
func (s *Service) AccountAccessFor(row entity.Connector, userID string, isAdmin bool, tagIDs []string) AccountAccess {
	return AccountAccess{
		UserID:     userID,
		TagIDs:     tagIDs,
		Privileged: OwnsConnector(row, userID) || s.adminBypass(isAdmin),
	}
}

// AccountVisibleTo reports whether a connected account may be seen — and run
// as — by the caller. accountTagIDs are the account's own filter tags (see
// AccountTagPath); pass nil when it has none.
//
// Visible when ANY of these holds:
//   - the caller administers the instance (admin or owner);
//   - the row opted into AllowOthersSeeAccounts (the shared pool);
//   - the caller connected the account themselves;
//   - the account carries a filter tag the caller also carries — the
//     per-account share, for handing one account to a team without opening
//     every other account on the row;
//   - the account has no owner recorded (legacy/system connect), so an
//     existing install does not lose the account it has been running on.
func AccountVisibleTo(row entity.Connector, acc entity.ConnectorAccount, accountTagIDs []string, caller AccountAccess) bool {
	if caller.Privileged || row.AllowOthersSeeAccounts || acc.WickUserID == "" {
		return true
	}
	if caller.UserID != "" && acc.WickUserID == caller.UserID {
		return true
	}
	return tagIDsIntersect(accountTagIDs, caller.TagIDs)
}

// tagIDsIntersect reports whether the two tag-id sets share a member. Both
// are short (a handful of tags), so the nested loop beats building a map.
func tagIDsIntersect(a, b []string) bool {
	for _, x := range a {
		if x == "" {
			continue
		}
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// AccountsVisibleTo filters a row's connected accounts down to the ones the
// caller may see. accountTagIDs maps account id → its filter tags.
// See AccountVisibleTo for the rule.
func AccountsVisibleTo(row entity.Connector, accs []entity.ConnectorAccount, accountTagIDs map[string][]string, caller AccountAccess) []entity.ConnectorAccount {
	out := make([]entity.ConnectorAccount, 0, len(accs))
	for _, acc := range accs {
		if AccountVisibleTo(row, acc, accountTagIDs[acc.ID], caller) {
			out = append(out, acc)
		}
	}
	return out
}

// ListAccountsVisibleTo lists the connected accounts of a row that the given
// caller may see — the account-level twin of ListVisibleTo.
func (s *Service) ListAccountsVisibleTo(ctx context.Context, row entity.Connector, caller AccountAccess) ([]entity.ConnectorAccount, error) {
	accs, err := s.repo.ListAccounts(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	accs = filterAccountsByScope(ctx, row.ID, accs)
	// Skip the tag lookup entirely when the answer cannot depend on it.
	if caller.Privileged || row.AllowOthersSeeAccounts {
		return accs, nil
	}
	tagIDs, err := s.AccountTagIDs(ctx, accs)
	if err != nil {
		return nil, err
	}
	return AccountsVisibleTo(row, accs, tagIDs, caller), nil
}

// AccountTagIDs resolves the filter tags attached to each of the given
// accounts, keyed by account id.
func (s *Service) AccountTagIDs(ctx context.Context, accs []entity.ConnectorAccount) (map[string][]string, error) {
	ids := make([]string, 0, len(accs))
	for _, acc := range accs {
		ids = append(ids, acc.ID)
	}
	return s.repo.AccountFilterTagIDs(ctx, ids)
}

// OwnsConnector reports whether the user created the instance. The owner is
// the non-admin counterpart of admin for instance-level decisions (managing
// the access policy, seeing every connected account).
func OwnsConnector(row entity.Connector, userID string) bool {
	return userID != "" && row.CreatedBy == userID
}

// SetSessionConfigAllowed flips the per-instance opt-in for per-session
// cloning (Config tab + wick_session_workspace). Only meaningful when the
// module declares AllowSessionConfig.
func (s *Service) SetSessionConfigAllowed(ctx context.Context, id string, allowed bool) error {
	return s.repo.SetSessionConfigAllowed(ctx, id, allowed)
}

// SessionConfigCapable reports whether a connector's MODULE opted into
// per-session config (the capability). The per-instance toggle is only
// shown / honored for capable connectors.
func (s *Service) SessionConfigCapable(key string) bool {
	mod, ok := s.Module(key)
	return ok && mod.AllowSessionConfig
}

// Delete hard-deletes the connector row plus its operation toggles
// and its per-field config rows. Run history is intentionally
// preserved for audit.
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	if err := s.cfgs.DeleteOwned(ctx, ownerForConnector(id)); err != nil {
		return fmt.Errorf("delete config rows: %w", err)
	}
	return nil
}

// Duplicate copies an existing connector row with credentials reset.
// The new row carries the same Key (so it dispatches to the same code
// definition) and a "(copy)"-suffixed Label; Configs is "{}" so the
// admin must re-fill secrets. Tag inheritance is intentionally NOT
// performed — the caller is responsible for assigning the creator's
// own tags via the existing ToolTag system.
func (s *Service) Duplicate(ctx context.Context, sourceID, createdBy string) (*entity.Connector, error) {
	src, err := s.repo.Get(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if mod, ok := s.Module(src.Key); ok && mod.Meta.Fixed {
		return nil, ErrFixedInstanceViolation
	}
	c := &entity.Connector{
		Key:                src.Key,
		Label:              src.Label + " (copy)",
		CreatedBy:          createdBy,
		AllowSessionConfig: src.AllowSessionConfig,
	}
	if err := s.repo.Create(ctx, c); err != nil {
		return nil, err
	}
	if mod, ok := s.Module(c.Key); ok {
		if err := s.cfgs.EnsureOwned(ctx, ownerForConnector(c.ID), mod.Configs...); err != nil {
			return nil, fmt.Errorf("seed config rows: %w", err)
		}
	}
	return c, nil
}

// ── Operation toggles ───────────────────────────────────────────────

// SetOperationEnabled flips the per-(connector, op) toggle.
func (s *Service) SetOperationEnabled(ctx context.Context, connectorID, opKey string, enabled bool) error {
	return s.repo.SetOperation(ctx, connectorID, opKey, enabled)
}

// SetOperationAdminOnly sets the admin_only restriction for a (connector, op)
// pair. When true, only admin users may call the operation via MCP.
func (s *Service) SetOperationAdminOnly(ctx context.Context, connectorID, opKey string, adminOnly bool) error {
	return s.repo.SetOperationAdminOnly(ctx, connectorID, opKey, adminOnly)
}

// OperationStates returns the resolved enable state for every op the
// connector's definition declares: stored toggle when the row exists,
// otherwise the per-op default (off for Destructive, on for the rest).
//
// Map key is OperationKey. Returned map is empty when the connector's
// Key has no registered module.
func (s *Service) OperationStates(ctx context.Context, connectorID, key string) (map[string]bool, error) {
	full, err := s.OperationStatesFull(ctx, connectorID, key)
	if err != nil {
		return nil, err
	}
	return s.liveOpStates(ctx, connectorID, key, full), nil
}

// liveOpStates collapses full states into the enabled map the MCP catalog
// reads (see OperationStates).
func (s *Service) liveOpStates(ctx context.Context, connectorID, key string, full map[string]OpState) map[string]bool {
	out := make(map[string]bool, len(full))
	for k, st := range full {
		// SystemDisabled is advisory — admin override via Enabled takes precedence.
		// ConfigOnly ops are collapsed to false here so every MCP catalog builder
		// (which reads this bool map) hides them from the LLM — they remain
		// runnable from the config UI because Execute reads OperationStatesFull,
		// where Enabled is untouched.
		// HiddenByConfig ops (VisibleWhen not met by this row's config) are
		// collapsed the same way; Execute re-checks the predicate itself.
		out[k] = st.Enabled && !st.ConfigOnly && !st.HiddenByConfig
	}
	// An agent's checklist can switch ops off for the catalog the LLM
	// reads; Execute re-checks the same rule at dispatch.
	if scope := AgentScopeFrom(ctx); scope != nil {
		if mod, ok := s.Module(key); ok {
			for _, op := range mod.AllOps() {
				if out[op.Key] && !scope.AllowOp(connectorID, op.Key, op.Destructive) {
					out[op.Key] = false
				}
			}
		}
	}
	return out
}

// ConfigOffOps maps every op the row's own config switches off (its
// VisibleWhen is not met) to the reason, limited to ops that would
// otherwise be live for the caller. wick_get lists them as unavailable so
// the agent knows they exist and why it cannot call them.
func (s *Service) ConfigOffOps(ctx context.Context, connectorID, key, sessionID string) map[string]string {
	full, err := s.OperationStatesFull(ctx, connectorID, key)
	if err != nil {
		return nil
	}
	mod, _ := s.Module(key)
	row, rowErr := s.repo.Get(ctx, connectorID)
	scope := AgentScopeFrom(ctx)
	var out map[string]string
	for _, op := range mod.AllOps() {
		st, ok := full[op.Key]
		if !ok || !st.HiddenByConfig || !st.Enabled || st.ConfigOnly {
			continue
		}
		if scope != nil && !scope.AllowOp(connectorID, op.Key, op.Destructive) {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		if rowErr == nil {
			out[op.Key] = s.configOffReasonFor(*row, op, s.accessOn(sessionID))
		} else {
			out[op.Key] = ConfigOffReason(op)
		}
	}
	return out
}

// ConfigOffReason is the note shown for an op a saved connector's config
// has switched off. Running (or borrowing) a connector never includes
// changing its config: that is for an admin, the instance's owner, or
// anyone it lets configure it ("Allow others to configure").
func ConfigOffReason(op connector.Operation) string {
	field, values := configOffNeed(op)
	return fmt.Sprintf("turned off by this connector's config (needs %s = %s); its config can be changed by an admin, the connector's owner, or anyone it allows to configure it, so ask one of them (or use a session connector you can configure)", field, values)
}

// ConfigOffReasonSession is the same note for a session connector. It
// never tells the agent to open the gate itself: a person with access to
// the session switches it in the Session Workspace tab, or (where access
// requests are on) approves one call with a config override.
func ConfigOffReasonSession(op connector.Operation, instanceID string, lockSeals map[string]string) string {
	field, values := configOffNeed(op)
	if _, locked := lockSeals[field]; locked {
		return fmt.Sprintf("turned off by this session connector's config (needs %s = %s); a person locked %s, so ask them to change it in the Session Workspace tab", field, values, field)
	}
	first, _, _ := strings.Cut(values, "|")
	return fmt.Sprintf("turned off by this session connector's config (needs %s = %s); do not switch it yourself: a person with access to this session can change it in the Session Workspace tab, or, where access requests are on, ask with wick_request_access adding %s {%q: %q} to the action's params (tool_id %s)", field, values, ConfigOverrideParam, field, first, instanceID)
}

func configOffNeed(op connector.Operation) (field, values string) {
	f, v, _ := strings.Cut(op.VisibleWhen, ":")
	return strings.TrimSpace(f), strings.TrimSpace(v)
}

// OpState bundles the effective state of one operation on one connector
// row: the admin-controlled Enabled flag, the health-check-controlled
// SystemDisabled flag, and the reason surfaced alongside the lock when
// SystemDisabled is true. Effective availability is
// `Enabled AND NOT SystemDisabled`. AdminOnly restricts the operation to
// admin MCP callers and is toggled separately by admins.
type OpState struct {
	Enabled              bool
	SystemDisabled       bool
	SystemDisabledReason string
	AdminOnly            bool
	// ConfigOnly mirrors connector.Operation.ConfigOnly (a module-level flag,
	// not a per-row DB toggle): the op backs a config-form widget and must be
	// hidden from the MCP catalog. OperationStates collapses it into false;
	// Execute (which reads this full state) leaves Enabled intact so /test can
	// still run it.
	ConfigOnly bool
	// VisibleWhen mirrors connector.Operation.VisibleWhen; HiddenByConfig is
	// true when the row's effective config does not satisfy it. Like
	// ConfigOnly it leaves Enabled (the admin toggle) untouched and is only
	// collapsed into false by OperationStates.
	VisibleWhen    string
	HiddenByConfig bool
}

// OperationStatesFull returns the full per-operation state map for a
// connector row, folding stored rows + system-disabled flag + the
// Destructive-default rule. Missing rows mean "use the default" — on
// for non-destructive, off for destructive.
func (s *Service) OperationStatesFull(ctx context.Context, connectorID, key string) (map[string]OpState, error) {
	mod, ok := s.Module(key)
	if !ok {
		return map[string]OpState{}, nil
	}
	rows, err := s.repo.ListOperations(ctx, connectorID)
	if err != nil {
		return nil, err
	}
	full := foldOpStates(mod, rows)
	applyVisibleWhen(mod, func() map[string]string { return s.LoadConfigs(entity.Connector{ID: connectorID}) }, full)
	return full, nil
}

// applyVisibleWhen marks every op whose VisibleWhen the row's config does
// not satisfy as HiddenByConfig. stored loads the row's saved config
// (LoadConfigs, an in-memory read) — only when some op has a predicate;
// module defaults fill unsaved fields.
func applyVisibleWhen(mod connector.Module, stored func() map[string]string, full map[string]OpState) {
	var vals map[string]string
	for _, op := range mod.AllOps() {
		if op.VisibleWhen == "" {
			continue
		}
		st, ok := full[op.Key]
		if !ok {
			continue
		}
		if vals == nil {
			vals = connector.EffectiveConfigValues(mod, stored())
		}
		st.VisibleWhen = op.VisibleWhen
		st.HiddenByConfig = !connector.OpVisible(op, vals)
		full[op.Key] = st
	}
}

// foldOpStates folds a connector's stored toggle rows over its module's
// ops (see OperationStatesFull).
func foldOpStates(mod connector.Module, rows []entity.ConnectorOperation) map[string]OpState {
	stored := make(map[string]entity.ConnectorOperation, len(rows))
	for _, r := range rows {
		stored[r.OperationKey] = r
	}
	modOps := mod.AllOps()
	out := make(map[string]OpState, len(modOps))
	for _, op := range modOps {
		st := OpState{Enabled: true, ConfigOnly: op.ConfigOnly} // destructive ops now default ON; LLM confirms before executing
		if row, ok := stored[op.Key]; ok {
			st.Enabled = row.Enabled
			st.SystemDisabled = row.SystemDisabled
			st.SystemDisabledReason = row.SystemDisabledReason
			st.AdminOnly = row.AdminOnly
		}
		out[op.Key] = st
	}
	return out
}

// HealthCheckResult bundles the outcome of a health-check run for one
// connector row. Per-op transitions describe what changed in the DB so
// the UI can surface a useful summary toast ("3 ops disabled, 1 cleared").
type HealthCheckResult struct {
	Ops          []connector.OpHealth
	NewlyLocked  []string // ops that became system-disabled this run
	NewlyCleared []string // ops whose system-disabled flag was cleared this run
}

// RunHealthCheck invokes the module's HealthCheck hook and reconciles
// the per-operation system_disabled flags against the report. Ops the
// hook reports OK have their lock cleared (if previously set); ops it
// reports failing get system-disabled with the reported reason.
// Returns ErrNoHealthCheck when the module did not register a hook.
//
// The hook itself runs against a Ctx populated from the row's stored
// configs — encrypted credentials are decrypted on read, identical to
// Execute. callerUserID is the user who triggered the test: wick_enc_
// tokens are user-scoped, so they decrypt under that user's key, the
// same as Execute's p.UserID. Pass "" when no user triggered the run
// (background job) to fall back to the empty-user key. The caller's
// permission to act on this row is the manager handler's job; this
// method is unauthenticated by design.
func (s *Service) RunHealthCheck(ctx context.Context, connectorID, callerUserID string) (*HealthCheckResult, error) {
	c, err := s.repo.Get(ctx, connectorID)
	if err != nil {
		return nil, fmt.Errorf("connector not found: %w", err)
	}
	mod, ok := s.Module(c.Key)
	if !ok {
		return nil, fmt.Errorf("no implementation registered for connector key %q", c.Key)
	}
	if mod.HealthCheck == nil {
		return nil, ErrNoHealthCheck
	}

	cfg := s.LoadConfigs(*c)
	// Decrypt any wick_enc_ tokens in the credential map before handing
	// them to the hook — the hook calls upstream APIs the same way an
	// Execute would, so decrypt under the triggering user's key. A token
	// that user cannot open stays ciphertext and the hook fails upstream.
	if s.enc != nil && !s.enc.Disabled() {
		decoded, _, derr := unmaskMap(s.enc, cfg, callerUserID)
		if derr == nil {
			cfg = decoded
		}
	}

	cctx := connector.NewCtx(ctx, c.ID, cfg, nil, s.httpClient, nil, nil)
	report, err := mod.HealthCheck(cctx)
	if errors.Is(err, ErrNoHealthCheck) {
		return nil, ErrNoHealthCheck
	}
	if err != nil {
		return nil, fmt.Errorf("health check: %w", err)
	}

	prev, err := s.OperationStatesFull(ctx, c.ID, c.Key)
	if err != nil {
		return nil, fmt.Errorf("load op states: %w", err)
	}

	result := &HealthCheckResult{Ops: report}
	for _, h := range report {
		was := prev[h.Key].SystemDisabled
		if h.OK {
			if was {
				if err := s.repo.ClearSystemDisabled(ctx, c.ID, h.Key); err != nil {
					return nil, fmt.Errorf("clear system_disabled for %q: %w", h.Key, err)
				}
				result.NewlyCleared = append(result.NewlyCleared, h.Key)
			}
			continue
		}
		if err := s.repo.SetSystemDisabled(ctx, c.ID, h.Key, h.Reason); err != nil {
			return nil, fmt.Errorf("set system_disabled for %q: %w", h.Key, err)
		}
		if !was {
			result.NewlyLocked = append(result.NewlyLocked, h.Key)
		}
	}
	return result, nil
}

// ErrNoHealthCheck is returned by RunHealthCheck when the target
// connector's module did not register a HealthCheck hook. The manager
// handler treats this as a 404-ish — admins should not see the button
// on that connector at all.
var ErrNoHealthCheck = errors.New("connector does not implement HealthCheck")

// decryptInstanceConfig resolves a session-workspace instance's config
// map to plaintext: wick_cenc_ master tokens (the secret fields) via the
// system master key, plus any wick_enc_ tokens via callerUserID's key
// ("" = empty-user key). Used by the virtual health path, which has no
// DB row to read credentials from.
func (s *Service) decryptInstanceConfig(config map[string]string, callerUserID string) (map[string]string, error) {
	out := make(map[string]string, len(config))
	for k, v := range config {
		out[k] = v
	}
	if s.enc == nil || s.enc.Disabled() {
		return out, nil
	}
	for k, v := range out {
		if !enc.IsMasterToken(v) {
			continue
		}
		plain, err := s.enc.DecryptMaster(v)
		if err != nil {
			return nil, fmt.Errorf("decrypt session config %q: %w", k, err)
		}
		out[k] = plain
	}
	if decoded, _, derr := unmaskMap(s.enc, out, callerUserID); derr == nil {
		out = decoded
	}
	return out, nil
}

// HealthCheckSessionInstance runs a base module's HealthCheck hook
// against a session-workspace instance's own config — the "test setup"
// button for an ephemeral instance. Returns ErrNoHealthCheck when the
// base module registers no hook, so the caller can fall back to running
// a real operation as the probe. callerUserID decrypts wick_enc_ tokens
// the same way as RunHealthCheck.
func (s *Service) HealthCheckSessionInstance(ctx context.Context, baseKey, instanceID string, config, lockSeals map[string]string, callerUserID string) ([]connector.OpHealth, error) {
	mod, ok := s.Module(baseKey)
	if !ok {
		return nil, fmt.Errorf("no implementation registered for base connector key %q", baseKey)
	}
	if mod.HealthCheck == nil {
		return nil, ErrNoHealthCheck
	}
	cfg, err := s.decryptInstanceConfig(s.ResolveSessionConfig(mod, instanceID, config, lockSeals), callerUserID)
	if err != nil {
		return nil, err
	}
	cctx := connector.NewCtx(ctx, instanceID, cfg, nil, s.httpClient, nil, nil)
	report, err := mod.HealthCheck(cctx)
	if errors.Is(err, ErrNoHealthCheck) {
		// A plugin hook that turned out absent: the caller falls back to
		// running an operation, as for a module without a hook.
		return nil, ErrNoHealthCheck
	}
	if err != nil {
		return nil, fmt.Errorf("health check: %w", err)
	}
	return report, nil
}

// ── Execution ───────────────────────────────────────────────────────

// ExecuteParams bundles the ambient context for one execution. Keeping
// it as a struct keeps the call site readable when more fields are
// added (e.g. retry parent, MCP session id).
type ExecuteParams struct {
	ConnectorID  string
	OperationKey string
	Input        map[string]string
	// RawInput is the caller's arguments with original JSON types preserved
	// (bool, number, string, …), keyed identically to Input. Optional — only
	// the MCP tools/call path sets it. It is forwarded to the connector via
	// Ctx.SetRawInput so MCP-proxy connectors can relay a scalar in its
	// original type instead of the stringified Input form. nil elsewhere.
	RawInput  map[string]any
	Source    entity.ConnectorRunSource
	UserID    string
	IPAddress string
	UserAgent string
	// SessionID is the agent session this call was made within, when the
	// caller supplied it (MCP tools/call session_id). Empty on panel-test
	// and retry. Forwarded to the connector Ctx so identity-aware ops (e.g.
	// the Slack footer) can resolve the session-owning bot.
	SessionID string
	// IsAdmin indicates whether the caller holds admin role. When false,
	// operations marked AdminOnly in the connector_operations table are
	// blocked before execution starts.
	IsAdmin bool
	// TagIDs are the caller's filter tags. Used to honour per-account share
	// tags when the call names an AccountID — an account shared with a tag
	// the caller carries is theirs to run as.
	TagIDs []string
	// ParentRunID is set when this call replays an earlier run.
	// Intended for use with Source == ConnectorRunSourceRetry.
	ParentRunID *string
	// Progress, when non-nil, receives incremental progress events the
	// connector emits via Ctx.ReportProgress. The MCP SSE handler wires
	// a reporter that frames each event as a notifications/progress
	// JSON-RPC message; the JSON transport leaves this nil so events
	// are dropped harmlessly.
	Progress connector.ProgressReporter
	// AccountID, when non-empty, selects a specific ConnectorAccount
	// whose access token overrides the row's user_token config. Used by
	// the test panel when multiple accounts are connected to one instance.
	AccountID string
	// ConfigOverride sets a few config keys differently for this call
	// only (see config_override.go). The instance must list each key as
	// overridable, and the caller must be allowed to configure it (an
	// agent gets there only through an approval or a rule).
	ConfigOverride map[string]string
	// SessionInstance, when non-nil, runs against a session-workspace
	// instance instead of a DB connector row: there is no row to load,
	// so the base module is cloned and the instance's own Config map is
	// used verbatim. ConnectorID is the synthetic "sw_<uuid>" id (used
	// for run logging + rate limiting only). Per-row checks (op enable/
	// disable rows, admin-only flags, OAuth accounts) are skipped — a
	// session instance has none of that backing state.
	SessionInstance *SessionInstanceTarget
	// ModuleOverride, when non-nil, executes this module instead of the one
	// registered for the row's key — a candidate plugin binary under an
	// admin-approved plugin test request. Everything else is the row's: its
	// config, access checks, op states, masking and run log. The override's
	// Meta.Key must equal the row's key.
	ModuleOverride *connector.Module
}

// SessionInstanceTarget describes an ephemeral session-workspace
// connector for Execute. BaseKey is the module it clones; Config is its
// full config map (secret values stored as wick_cenc_ master tokens,
// decrypted by the shared master-token pass in Execute).
type SessionInstanceTarget struct {
	BaseKey string
	Label   string
	Config  map[string]string
	// LockSeals are the instance's seals for session-locked keys a human
	// set (sessionworkspace.Instance.LockSeals).
	LockSeals map[string]string
}

// sessionLockPlain is what a lock seal encrypts: the instance, key and
// value it vouches for, so a seal cannot be moved to another instance,
// key or value.
func sessionLockPlain(instanceID, key, value string) string {
	return "wick-session-lock\x00" + instanceID + "\x00" + key + "\x00" + value
}

// SealSessionLock vouches that a human set key=value on a session
// instance. Only the session Config tab calls it; the agent's paths
// refuse locked keys outright.
func (s *Service) SealSessionLock(instanceID, key, value string) (string, error) {
	if s.enc == nil || s.enc.Disabled() {
		return "", fmt.Errorf("encryption is disabled on this server — a locked value cannot be sealed")
	}
	return s.enc.EncryptMaster(sessionLockPlain(instanceID, key, value))
}

// ResolveSessionConfig is the config a session instance runs with: its
// stored values, except that a session-locked key keeps its stored value
// only when a human set it (a valid seal) — otherwise the module default
// applies.
func (s *Service) ResolveSessionConfig(mod connector.Module, instanceID string, stored, seals map[string]string) map[string]string {
	out := connector.SessionConfig(mod, stored)
	if s.enc == nil || s.enc.Disabled() {
		return out
	}
	for _, c := range mod.Configs {
		if !c.SessionLocked {
			continue
		}
		v, ok := stored[c.Key]
		seal := seals[c.Key]
		if !ok || seal == "" {
			continue
		}
		if plain, err := s.enc.DecryptMaster(seal); err == nil && plain == sessionLockPlain(instanceID, c.Key, v) {
			out[c.Key] = v
		}
	}
	return out
}

// ExecuteResult carries the outcome of one Execute call. Returned
// alongside an error so the caller (panel-test or MCP) can render the
// run details even when the operation itself failed.
type ExecuteResult struct {
	RunID        string
	Status       entity.ConnectorRunStatus
	ResponseJSON string
	ErrorMessage string
	LatencyMs    int
}

// baseAllowsOp reports whether scope permits op on any row of the base
// connector key a session-workspace instance clones. Grants name rows,
// not keys, so the instance inherits the widest grant among them.
func (s *Service) baseAllowsOp(ctx context.Context, scope AgentScope, key string, op *connector.Operation) (bool, error) {
	// A base offered from its definition has no row to grant: any
	// agent may run it with the config its session brought.
	if mod, ok := s.Module(key); ok && mod.SessionBaseFromDefinition {
		return true, nil
	}
	rows, err := s.repo.ListByKey(ctx, key)
	if err != nil {
		return false, fmt.Errorf("resolve base connector: %w", err)
	}
	for _, r := range rows {
		if scope.AllowConnector(r.ID) && scope.AllowOp(r.ID, op.Key, op.Destructive) {
			return true, nil
		}
	}
	return false, nil
}

// Execute runs one operation against one connector row, logging a
// ConnectorRun with the request, response, latency, and IP/UA.
//
// The same code path serves panel-test, MCP tools/call, and retry —
// the caller distinguishes via params.Source so the run row is tagged
// correctly. On success the returned ResponseJSON is the marshaled
// ExecuteFunc return value; on error ErrorMessage carries the message
// (the run row also stores it).
//
// Validation order:
//  1. connector row exists and is not Disabled
//  2. connector's Key has a registered module (post-Bootstrap)
//  3. requested OperationKey exists on the module
//  4. operation is currently Enabled (per OperationStates)
func (s *Service) Execute(ctx context.Context, p ExecuteParams) (*ExecuteResult, error) {
	var c *entity.Connector
	var mod connector.Module
	virtual := p.SessionInstance != nil
	// lent: the call runs as the lender (see lendIdentity), so the
	// session's own human never picks the account below.
	lent := false
	// asLender: not lent, but the caller already is this connector's
	// lender, so the call keeps them as its caller like a lent one.
	asLender := false
	// requester is who asked for this call, kept before a lend swaps the
	// identity to the lender (see lendIdentity).
	requester := p.UserID
	if virtual {
		// Session-workspace instance: clone the base module, no DB row.
		m, ok := s.Module(p.SessionInstance.BaseKey)
		if !ok {
			return nil, fmt.Errorf("no implementation registered for base connector key %q", p.SessionInstance.BaseKey)
		}
		mod = m
		c = &entity.Connector{ID: p.ConnectorID, Key: p.SessionInstance.BaseKey, Label: p.SessionInstance.Label}
		if err := s.rl.Allow(c.ID, c.RateLimitRPM); err != nil {
			return nil, err
		}
	} else {
		row, err := s.repo.Get(ctx, p.ConnectorID)
		if err != nil {
			return nil, fmt.Errorf("connector not found: %w", err)
		}
		c = row
		if c.Disabled {
			return nil, fmt.Errorf("connector %q is disabled", c.ID)
		}
		// A connector the agent's owner lends, which the caller cannot
		// reach, runs as the owner: their accounts, their audit row.
		if lender, tags, ok := s.lendIdentity(ctx, c.ID, p.UserID, p.TagIDs, p.IsAdmin); ok {
			p.UserID, p.IsAdmin, p.TagIDs = lender.ID, lender.IsAdmin(), tags
			lent = true
			if p.AccountID == "" {
				p.AccountID = lentAccountID(ctx, c.ID)
			}
		} else if isLenderOf(ctx, c.ID, p.UserID) {
			// The turn already runs as the person who lends this connector
			// (a bot's message runs as the channel owner): keep them, so the
			// session owner below does not win back and the call looks for
			// an account the lender never asked them to have.
			asLender = true
		}
		if err := s.rl.Allow(c.ID, c.RateLimitRPM); err != nil {
			return nil, err
		}
		m, ok := s.Module(c.Key)
		if !ok {
			return nil, fmt.Errorf("no implementation registered for connector key %q", c.Key)
		}
		mod = m
		if p.ModuleOverride != nil {
			if p.ModuleOverride.Meta.Key != c.Key {
				return nil, fmt.Errorf("candidate plugin %q cannot run against a %q instance", p.ModuleOverride.Meta.Key, c.Key)
			}
			mod = *p.ModuleOverride
		}
	}

	// Type-level off-switch (manager header kebab). Disabling a connector
	// type hides every instance from the LLM and blocks execution, even if
	// an individual row stayed enabled.
	if !s.TypeEnabled(c.Key) {
		return nil, fmt.Errorf("connector type %q is disabled", c.Key)
	}

	var op *connector.Operation
	ops := mod.AllOps()
	for i := range ops {
		if ops[i].Key == p.OperationKey {
			op = &ops[i]
			break
		}
	}
	if op == nil {
		return nil, fmt.Errorf("unknown operation %q on connector %q", p.OperationKey, c.Key)
	}

	// ConfigOnly ops back a config-form widget (e.g. an html= picker) and must
	// never run as an agent tool. They are hidden from the MCP catalog, but a
	// caller that already knows the tool_id could still reach here — so block
	// every non-config source. The manager config UI drives them via the test
	// path, which is the only source allowed through.
	if op.ConfigOnly && p.Source != entity.ConnectorRunSourceTest {
		return nil, fmt.Errorf("operation %q is a config-only helper and cannot be called as a tool", p.OperationKey)
	}

	// Agent calls are checked against the op's declared inputs before
	// anything runs: a wrong guess comes back as an InputError (the MCP
	// layer attaches the schema) instead of reaching the upstream service.
	if validatesInput(p.Source) {
		raw := p.RawInput
		if raw == nil {
			raw = make(map[string]any, len(p.Input))
			for k, v := range p.Input {
				raw[k] = v
			}
		}
		if ierr := ValidateInput(*op, raw); ierr != nil {
			return nil, ierr
		}
	}

	// Resolve the named account BEFORE the per-row op gate, not after. The
	// gate used to reject an operation the instance had turned off and
	// return before any account was loaded — which made a per-account
	// "force on" override unreachable by construction. The account is also
	// the thing the ownership check and the token injection below need, so
	// it is loaded once here and reused.
	var acct *entity.ConnectorAccount
	if !virtual && p.AccountID != "" {
		if acc, err := s.repo.GetAccountByID(ctx, p.AccountID); err == nil && acc.ConnectorID == c.ID {
			// Ownership gate: an account the caller cannot see is an account
			// the caller cannot run as. Without this, a tool_id carrying
			// someone else's @accountID would still execute under their
			// identity even though the account never appeared in wick_list.
			caller := s.AccountAccessFor(*c, p.UserID, p.IsAdmin, p.TagIDs)
			accTags, tagErr := s.repo.AccountFilterTagIDs(ctx, []string{acc.ID})
			if tagErr != nil {
				return nil, fmt.Errorf("resolve account tags: %w", tagErr)
			}
			if !AccountVisibleTo(*c, *acc, accTags[acc.ID], caller) {
				return nil, fmt.Errorf("account %q is not accessible: it belongs to another user and this connector keeps connected accounts private %s", p.AccountID, s.callDetails(*c, p, lent, requester, acc))
			}
			acct = acc
		}
	}

	// No account named on a per-user (SSO) OAuth row whose shared instance
	// credential is OFF: run as the caller's OWN connected account, exactly
	// as if they had picked it. With the credential ON (the default) the
	// call keeps running on the instance's configured credential. The caller is
	// the human behind the agent session when there is one — agent spawns
	// authenticate with a shared principal, so p.UserID alone is not them.
	// Only the spawn's own session id counts here, never a session_id op
	// input: that one is model-controlled and must not choose whose account
	// runs. Same visibility check as an explicit pick.
	if !virtual && acct == nil && p.AccountID == "" && mod.OAuth != nil && c.EnableSSO {
		shared, err := s.SharedCredentialAllowed(ctx, *c)
		if err != nil {
			return nil, err
		}
		if !shared {
			owner := p.UserID
			if !lent && !asLender && s.sessionOwnerUser != nil && p.SessionID != "" {
				if uid, ok := s.sessionOwnerUser(p.SessionID); ok && uid != "" {
					owner = uid
				}
			}
			acc, err := s.OwnAccount(ctx, c.ID, owner)
			if err != nil {
				return nil, fmt.Errorf("resolve your connected account: %w", err)
			}
			if acc != nil {
				accTags, tagErr := s.repo.AccountFilterTagIDs(ctx, []string{acc.ID})
				if tagErr != nil {
					return nil, fmt.Errorf("resolve account tags: %w", tagErr)
				}
				if AccountVisibleTo(*c, *acc, accTags[acc.ID], s.AccountAccessFor(*c, owner, p.IsAdmin, p.TagIDs)) {
					acct = acc
				}
			}
		}
	}

	// A per-call config override: only on a saved instance, only keys it
	// lists, only values the field offers.
	if len(p.ConfigOverride) > 0 {
		if AgentScopeFrom(ctx) != nil && !s.accessOn(p.SessionID) {
			return nil, fmt.Errorf("%s is part of access requests, which are off for this session's project (its owner can turn them on in the project settings, Access requests)", ConfigOverrideParam)
		}
		if err := s.checkOverride(mod, *c, p.ConfigOverride); err != nil {
			return nil, err
		}
	}

	// An agent feature switched off takes every instance of its connector
	// type with it, session instances included.
	if !KeyAllowed(ctx, c.Key) {
		return nil, fmt.Errorf("connector %q is switched off for this agent", c.Key)
	}

	// The session's own say over this connector (Workspace panel): blocked
	// refuses every agent call.
	if AgentScopeFrom(ctx) != nil && s.sessionPolicy(p.SessionID, c.ID) == SessionPolicyBlock {
		return nil, fmt.Errorf("connector %q is blocked for this session (Workspace panel, Connector access)", c.Label)
	}

	// Agent checklist: the instance, the identity it runs as, and the op
	// must all be on it. A session-workspace instance is no checklist
	// entry of its own; it runs with what the checklist grants the base
	// connector it clones, so a session instance is no way around a
	// "read only" grant.
	if scope := AgentScopeFrom(ctx); scope != nil && virtual {
		ok, err := s.baseAllowsOp(ctx, scope, c.Key, op)
		if err != nil {
			return nil, err
		}
		if !ok || len(p.ConfigOverride) > 0 {
			// A session connector runs on its own config (its app, its
			// tokens), so a rule or a standing approval only decides
			// whether it may run; the call keeps its identity. A config
			// override is never the agent's own to use.
			who, err := s.accessOverride(ctx, p, c, op)
			if err != nil {
				return nil, err
			}
			if who == nil {
				if len(p.ConfigOverride) > 0 {
					return nil, fmt.Errorf("operation %q with a %s needs approval%s", op.Key, ConfigOverrideParam, s.requestHint(p.SessionID))
				}
				return nil, fmt.Errorf("operation %q is not allowed for this agent on a %q session instance%s", op.Key, c.Key, s.requestHint(p.SessionID))
			}
		} else if err := s.checkRuleGate(ctx, p, c, op); err != nil {
			return nil, err
		}
	}
	if scope := AgentScopeFrom(ctx); scope != nil && !virtual {
		if !scope.AllowConnector(c.ID) {
			return nil, fmt.Errorf("connector %q is not in this agent's access list", c.ID)
		}
		accountID := ""
		if acct != nil {
			accountID = acct.ID
		}
		if !scope.AllowAccount(c.ID, accountID) {
			return nil, fmt.Errorf("this agent may not run connector %q as that account", c.ID)
		}
		var refusal error
		if !scope.AllowOp(c.ID, op.Key, op.Destructive) {
			refusal = fmt.Errorf("operation %q is not allowed for this agent", op.Key)
		} else if err := roleAllowsOp(ctx, requester, c.ID, op.Key, op.Destructive, lent); err != nil {
			refusal = err
		} else if len(p.ConfigOverride) > 0 {
			// An agent never uses an override on its own, whoever it works
			// for: someone who may configure the instance approves it on a
			// card (or a rule they wrote does).
			refusal = fmt.Errorf("operation %q with a %s needs approval", op.Key, ConfigOverrideParam)
		}
		if refusal != nil {
			// The agent's own access said no. A standing approval (an
			// access request decided "this session"/"always") or an
			// auto_approve rule may still let it run, as the person who
			// approved it; a deny rule refuses outright.
			who, err := s.accessOverride(ctx, p, c, op)
			if err != nil {
				return nil, err
			}
			if who == nil {
				return nil, fmt.Errorf("%w%s", refusal, s.requestHint(p.SessionID))
			}
			if len(p.ConfigOverride) > 0 && !s.CanConfigure(ctx, who.user.ID, c.ID) {
				return nil, fmt.Errorf("operation %q: the person who approved it may not configure connector %q, so its %s cannot run as them", op.Key, c.Label, ConfigOverrideParam)
			}
			p.UserID, p.IsAdmin, p.TagIDs = who.user.ID, who.user.IsAdmin(), who.tags
			lent = true
			if acct != nil {
				accTags, tagErr := s.repo.AccountFilterTagIDs(ctx, []string{acct.ID})
				if tagErr != nil || !AccountVisibleTo(*c, *acct, accTags[acct.ID], s.AccountAccessFor(*c, p.UserID, p.IsAdmin, p.TagIDs)) {
					acct, p.AccountID = nil, ""
				}
			}
			if acct == nil && p.AccountID == "" && mod.OAuth != nil && c.EnableSSO {
				if shared, err := s.SharedCredentialAllowed(ctx, *c); err == nil && !shared {
					if own, err := s.OwnAccount(ctx, c.ID, p.UserID); err == nil && own != nil {
						acct = own
					}
				}
			}
		} else if err := s.checkRuleGate(ctx, p, c, op); err != nil {
			return nil, err
		}
	}

	// Without an agent, the caller itself must be allowed to configure the
	// instance to change its config, even for one call.
	// (A session connector belongs to its session: whoever may use the
	// session may set its config, so there is nothing more to check.)
	if len(p.ConfigOverride) > 0 && !virtual && AgentScopeFrom(ctx) == nil && !s.CanConfigure(ctx, p.UserID, c.ID) {
		return nil, fmt.Errorf("you may not configure connector %q, so you cannot override its config", c.Label)
	}

	// Per-row state checks (op enable/disable, admin-only) only apply to
	// real DB rows; a session-workspace instance has no such backing
	// rows — every base op is available.
	if !virtual {
		states, err := s.OperationStatesFull(ctx, c.ID, c.Key)
		if err != nil {
			return nil, fmt.Errorf("load op states: %w", err)
		}
		if st, ok := states[p.OperationKey]; ok {
			// With an account in play the answer is the account's, which may
			// differ from the instance's in EITHER direction: an override can
			// switch an operation off that the instance allows, or on that the
			// instance has turned off. SystemDisabled still wins over both.
			if acct != nil {
				if !AccountOpEnabled(acct, p.OperationKey, st) {
					return nil, fmt.Errorf("operation %q is disabled for account @%s", p.OperationKey, acct.DisplayName)
				}
			} else if !st.Enabled {
				return nil, fmt.Errorf("operation %q is disabled on this connector", p.OperationKey)
			}
			// SystemDisabled is a warning, not a hard block — admin can override by
			// explicitly enabling the op. If enabled=true, we let it through and log
			// the warning so the run history captures the context.
		}

		if !p.IsAdmin {
			adminOnly, err := s.repo.IsOperationAdminOnly(ctx, c.ID, p.OperationKey)
			if err != nil {
				return nil, fmt.Errorf("check op access: %w", err)
			}
			if adminOnly {
				return nil, fmt.Errorf("operation %q is restricted to admin users", p.OperationKey)
			}
		}
	}

	// Load the credential map. A session-workspace instance carries its
	// own config in the params; a real row reads the configs table (one
	// row per field, owner = "connector:{id}").
	var configs map[string]string
	if virtual {
		configs = s.ResolveSessionConfig(mod, p.ConnectorID, p.SessionInstance.Config, p.SessionInstance.LockSeals)
		for k, v := range p.ConfigOverride {
			configs[k] = v
		}
	} else {
		configs = s.LoadConfigs(*c)
		for k, v := range p.ConfigOverride {
			configs[k] = v
		}
	}

	// No account resolved and the instance credential is off: fail here with
	// a message that says what to do, instead of calling the provider with an
	// empty (or somebody else's) token and relaying its confusing refusal.
	if !virtual && acct == nil && mod.OAuth != nil {
		allowed, err := s.SharedCredentialAllowed(ctx, *c)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, s.connectNeededError(mod, *c)
		}
	}

	// VisibleWhen gates the op on the instance's own config (e.g. an op only
	// one browser engine supports). It can only be checked here, once the
	// config is loaded, and before the account token lands in the map. The
	// manager's test paths stay open so an admin can still try the op — but
	// not for a session instance, whose test action the agent itself can
	// call: an op switched off by config stays off there.
	testPath := p.Source == entity.ConnectorRunSourceTest || p.Source == entity.ConnectorRunSourcePluginTest
	if op.VisibleWhen != "" && (virtual || !testPath) &&
		!connector.OpVisible(*op, connector.EffectiveConfigValues(mod, configs)) {
		if virtual {
			return nil, fmt.Errorf("operation %q is %s", p.OperationKey, ConfigOffReasonSession(*op, p.ConnectorID, p.SessionInstance.LockSeals))
		}
		return nil, fmt.Errorf("operation %q is %s", p.OperationKey, s.configOffReasonFor(*c, *op, s.accessOn(p.SessionID)))
	}

	// Inject the selected account's token. Ownership and per-account op
	// state were settled above, when the account was resolved.
	if acct != nil {
		configs["user_token"] = acct.AccessToken
		configs["auth_mode"] = "user_token"
		// The account's own refresh token wins over the instance-level one,
		// which is shared by every account on the row. Only for connectors on
		// the generic OAuth flow: that is the flow that writes refresh_token,
		// and custom connectors refresh from the account themselves.
		if acct.RefreshToken != "" && mod.OAuth != nil {
			configs["refresh_token"] = acct.RefreshToken
		}
	}

	// Session-workspace instance secrets are stored as MASTER (wick_cenc_)
	// tokens — system-only, never per-user decryptable, never shown to
	// the agent. Decrypt them to plaintext here so the connector gets
	// usable creds. The plaintext then flows into the per-call masker
	// below (via collectSensitiveValues on secret-tagged fields), so it
	// is re-masked in the response. Failure is fatal: running against an
	// undecryptable credential authenticates as nothing. (No-op for a
	// normal row whose secrets are wick_enc_ — handled by the pass below.)
	if s.enc != nil && !s.enc.Disabled() {
		for k, v := range configs {
			if !enc.IsMasterToken(v) {
				continue
			}
			plain, err := s.enc.DecryptMaster(v)
			if err != nil {
				return nil, fmt.Errorf("decrypt session config %q: %w", k, err)
			}
			configs[k] = plain
		}
	}

	// Snapshot the request BEFORE we decrypt anything — by design the
	// audit log stores wick_enc_ tokens (not plaintext) in
	// request_json, so a retry can re-decrypt under the retrier's key.
	reqBytes, _ := json.Marshal(p.Input)
	if len(p.ConfigOverride) > 0 {
		// The override is part of what ran: keep it in the run's record so
		// the session's Workspace panel and the audit show it.
		rec := make(map[string]any, len(p.Input)+1)
		for k, v := range p.Input {
			rec[k] = v
		}
		rec[ConfigOverrideParam] = p.ConfigOverride
		reqBytes, _ = json.Marshal(rec)
	}

	// Auto-decrypt: scan configs + input for wick_enc_ tokens and
	// replace each with its plaintext. The connector only ever sees
	// plaintext via Ctx.Cfg / Ctx.Input. A failed decrypt is fatal
	// here — running the op against a still-encrypted credential
	// would silently authenticate as nothing.
	//
	// The plaintexts produced by these decrypts are seeded into the
	// per-call masker (below) so the post-Execute auto-mask phase
	// re-tokenizes them on the way out, even when the receiving
	// field carries no `secret` tag — the LLM treats wick_enc_ as
	// opaque and may pass it into any field, so the round trip must
	// not depend on tag discipline alone.
	input := p.Input
	masker := newMaskerAdapter(s.enc, p.UserID)
	if s.enc != nil && !s.enc.Disabled() {
		var (
			err    error
			decCfg []string
			decIn  []string
		)
		configs, decCfg, err = unmaskMap(s.enc, configs, p.UserID)
		if err != nil {
			return nil, fmt.Errorf("decrypt configs: %w", err)
		}
		input, decIn, err = unmaskMap(s.enc, input, p.UserID)
		if err != nil {
			return nil, fmt.Errorf("decrypt input: %w", err)
		}
		masker.add(decCfg)
		masker.add(decIn)
		masker.add(collectSensitiveValues(mod, op, configs, input))
	}

	// Renew an expired OAuth access token before the op sees it and keep
	// the result, so a provider like Google is not asked for a new token on
	// every call (the connector cannot write its config back itself).
	if !virtual {
		if minted := s.ensureOAuthToken(ctx, mod, *c, acct, configs); minted != "" {
			masker.add([]string{minted})
		}
	}

	// Resolve the session id up front (an explicit `session_id` op input wins
	// over the per-spawn p.SessionID) so it can be stamped on the run record and
	// used to register this op for session-scoped cancellation below.
	sessionID := p.SessionID
	if v := strings.TrimSpace(input["session_id"]); v != "" {
		sessionID = v
	}

	// An auto-picked account is recorded like a named one, so the history
	// shows who the call ran as.
	runAccountID := p.AccountID
	if acct != nil {
		runAccountID = acct.ID
	}

	s.metrics.IncActive()
	startedAt := time.Now()
	run := &entity.ConnectorRun{
		ConnectorID:  c.ID,
		OperationKey: op.Key,
		UserID:       p.UserID,
		SessionID:    sessionID,
		AccountID:    runAccountID,
		AgentID:      agentIDOf(ctx),
		Source:       p.Source,
		RequestJSON:  string(reqBytes),
		Status:       entity.ConnectorRunStatusRunning,
		IPAddress:    p.IPAddress,
		UserAgent:    p.UserAgent,
		ParentRunID:  p.ParentRunID,
		StartedAt:    startedAt,
	}
	if err := s.repo.CreateRun(ctx, run); err != nil {
		return nil, fmt.Errorf("create run: %w", err)
	}
	// usageUser is who the daily usage rollup credits: the requester of a
	// lent run, else the run's own user.
	usageUser := p.UserID
	if lent {
		// The run row names the lender; this names who actually asked.
		// Best effort: the run itself is already recorded, and refusing a
		// call because its audit side-row failed would break the lend.
		l := &entity.ConnectorRunLend{
			RunID: run.ID, OnBehalfOf: p.UserID, CallerUserID: s.lendRequester(requester, sessionID),
			AgentID: agentIDOf(ctx), SessionID: sessionID,
		}
		if l.CallerUserID != "" {
			usageUser = l.CallerUserID
		}
		if err := s.repo.CreateRunLend(ctx, l); err != nil {
			log.Warn().Err(err).Str("run", run.ID).Msg("connectors: record lend of run failed")
		}
	}

	// Make the op's context cancelable AND time-bounded, then register it under
	// its session. Two guarantees flow from this:
	//   - CancelSession (session_close) / CancelRun (per-run Kill) cancel opCtx →
	//     the plugin gRPC stream's Recv() unblocks with context.Canceled → the op
	//     returns instead of hanging.
	//   - the WithTimeout is the server-side backstop: even if nothing cancels it
	//     and the plugin never times out itself, the op can't run past opTimeout —
	//     opCtx fires, the op unwinds, and the deferred finalizer records it. This
	//     is what stops a run from wedging "running" on the timeout-less manager
	//     path. It's deliberately generous (well above any real op) so only a
	//     genuine hang trips it; a shorter inbound deadline (e.g. the MCP path's)
	//     still wins because context takes the earliest.
	opCtx, cancel := context.WithTimeout(ctx, opTimeout)
	s.registerInflight(sessionID, run.ID, cancel)
	// Tell the conversation UI a run just went in-flight (carries the run id it
	// needs for a per-run Cancel button). The terminal counterpart fires in
	// finalize below.
	s.emitRun(sessionID, run.ID, c.ID, op.Key, entity.ConnectorRunStatusRunning, true)

	// finalize is the SINGLE terminal-status writer for this run. It runs from a
	// defer so the row is never left "running": whether op.Execute returns
	// normally, its context is cancelled by a session_close, or it panics, the
	// row lands on success/error/cancelled exactly once (guarded by `done`).
	// Without this a hung/panicking op left the row "running" forever, and there
	// was no reaper to reclaim it. FinishRun uses the parent ctx (not opCtx) on
	// purpose — opCtx may be the very context that was just cancelled, and we
	// still need to persist the terminal state.
	done := false
	var res *ExecuteResult
	var execErr error
	finalize := func() {
		cancel()
		s.deregisterInflight(sessionID, run.ID)
		if done {
			return
		}
		done = true
		if res == nil {
			// op.Execute panicked before res was assigned — record it as an error
			// so the row is finalized rather than stuck.
			res = &ExecuteResult{RunID: run.ID, Status: entity.ConnectorRunStatusError, ErrorMessage: "operation panicked"}
		}
		latencyMs := int(time.Since(startedAt).Milliseconds())
		if ferr := s.repo.FinishRun(ctx, run.ID, res.Status, res.ResponseJSON, res.ErrorMessage, latencyMs, 0); ferr != nil {
			log.Warn().Err(ferr).Str("run_id", run.ID).Msg("connectors: finish run failed")
		}
		// Durable daily rollup (connector_runs is purged). Best effort: one
		// upsert, never fails the call.
		if uerr := s.repo.RecordUsage(ctx, run, usageUser, res.Status, time.Now()); uerr != nil {
			log.Warn().Err(uerr).Str("run_id", run.ID).Msg("connectors: record usage failed")
		}
		s.trackAccountAuth(ctx, acct, res)
		s.metrics.DecActive()
		s.metrics.RecordRun(c.Key, op.Key, string(res.Status), latencyMs)
		// Terminal counterpart of the running notice — tells the UI to drop the
		// per-run Cancel button and reflect the final status.
		s.emitRun(sessionID, run.ID, c.ID, op.Key, res.Status, false)
	}
	defer finalize()

	// Pass a nil interface (not a typed-nil *maskerAdapter) when enc is
	// disabled so connector.Ctx's nil-check on c.Mask short-circuits.
	var ctxMasker connector.Masker
	if masker != nil {
		ctxMasker = masker
	}
	cctx := connector.NewCtx(opCtx, c.ID, configs, input, s.httpClient, p.Progress, ctxMasker)
	// Hand the connector the caller's original argument types (when the
	// caller supplied them) so MCP-proxy ops can forward bools/numbers in
	// their native JSON type rather than the stringified Input form.
	cctx.SetRawInput(p.RawInput)
	cctx.SetRequestID(run.ID)
	// Stamp the effective caller so ops that scope data per owner (data-table
	// ops) can gate access. Agent spawns authenticate with a shared internal
	// token (a synthetic admin, NOT the human), so the SESSION's owner — not
	// p.UserID — is the true principal. Fall back to p.UserID for direct PAT
	// calls with no session. Empty result → unrestricted (internal/system).
	// A lent connector already runs as its lender (p.UserID was swapped
	// above): the session owner must not win back here, or the lender's
	// own account is looked up under the owner's id and never found.
	cctx.SetCallerUserID(s.effectiveCaller(p.UserID, sessionID, lent || asLender))
	if lent {
		cctx.SetLend(p.UserID, s.lendRequester(requester, sessionID))
	}
	if acct != nil {
		cctx.SetAccountID(acct.ID)
	}
	// Names, so an op can tell the model who wrote something instead of
	// quoting a uuid at it.
	if s.userName != nil {
		cctx.SetUserNameResolver(s.userName)
	}
	// The row's connected accounts, listed only when an op asks — the Slack
	// token_access widget names them; no other op pays for the query.
	rowID := c.ID
	cctx.SetAccountsLister(func() []connector.AccountRef {
		accs, err := s.repo.ListAccounts(opCtx, rowID)
		if err != nil {
			return nil
		}
		out := make([]connector.AccountRef, 0, len(accs))
		for _, a := range accs {
			out = append(out, connector.AccountRef{ID: a.ID, DisplayName: a.DisplayName, WickUserID: a.WickUserID})
		}
		return out
	})
	// Ops that act ON the calling conversation rather than on an external
	// API need to know which session that is — sub-agent delegation keys
	// the parent, the tree, and the project scope off it.
	cctx.SetSessionID(sessionID)
	// Resolve the session-owning bot and stamp it onto the Ctx so the Slack
	// footer names the owner's bot regardless of which connector sends. All
	// optional — no session, no resolver, or no match just leaves OwnerBotID
	// empty and the footer uses the app name.
	if s.sessionOwnerBot != nil && sessionID != "" {
		if id, ok := s.sessionOwnerBot(sessionID); ok {
			cctx.SetOwnerBotID(id)
		}
	}
	// Recover a panicking op so finalize (deferred above) still writes a terminal
	// status instead of the row hanging in "running". Re-raise nothing — the run
	// is recorded as an error and the caller gets the error result.
	var value any
	func() {
		defer func() {
			if r := recover(); r != nil {
				execErr = fmt.Errorf("connector op panicked: %v", r)
			}
		}()
		value, execErr = op.Execute(cctx)
	}()
	latencyMs := int(time.Since(startedAt).Milliseconds())

	// maskOut replays every sensitive plaintext seen during this call
	// against an outgoing string — used by both the success and error
	// paths so plaintext can never reach the LLM or audit log via an
	// error message either. The masker has been fed by three sources:
	//   1. plaintexts produced by decrypting wick_enc_ tokens in
	//      configs / input — round-trip protection that does not
	//      depend on the receiving field's tag.
	//   2. plaintext values of every Configs/Input field tagged
	//      `secret` (covers credentials sent in plaintext, e.g. by
	//      the admin form).
	//   3. values the connector explicitly passed to c.Mask /
	//      c.MaskIgnoreCase — dynamic sensitive data the connector
	//      pulled from upstream.
	// Dedup happens inside snapshot() so identical values collapse
	// to a single Mask invocation.
	maskOut := func(s string) string {
		if masker == nil || s == "" {
			return s
		}
		exact, folded := masker.snapshot()
		s = masker.svc.Mask(s, exact, p.UserID)
		if len(folded) > 0 {
			s = masker.svc.MaskIgnoreCase(s, folded, p.UserID)
		}
		return s
	}

	res = &ExecuteResult{
		RunID:     run.ID,
		LatencyMs: latencyMs,
	}
	switch {
	case errors.Is(opCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		// The server-side op timeout fired: the op ran past opTimeout without
		// anyone cancelling it (a genuine hang). Record it as "cancelled" (aborted,
		// not a failure the op hit) and tell the agent it timed out so it doesn't
		// assume a result.
		res.Status = entity.ConnectorRunStatusCancelled
		res.ErrorMessage = maskOut(fmt.Sprintf("This operation timed out after %s and was aborted. It did not complete — do not assume any result.", opTimeout))
		if execErr == nil {
			execErr = errors.New("operation timed out")
		}
	case opCtx.Err() != nil && ctx.Err() == nil:
		// opCtx was cancelled (not timed out) while the parent ctx is still alive —
		// this op was aborted on purpose (a per-run Kill or a session_close via
		// CancelSession), NOT a genuine failure. Mark it "cancelled" so the UI shows
		// "aborted", and give the AGENT an explicit, self-explanatory tool result:
		// the message is what the model sees, so it must make clear the user stopped
		// this call and the agent should not silently retry it. Set regardless of
		// whether op.Execute already returned an error — cancellation wins the label.
		res.Status = entity.ConnectorRunStatusCancelled
		res.ErrorMessage = maskOut("This operation was cancelled by the user before it finished. It was not completed — do not assume any result. Ask the user how to proceed rather than automatically retrying.")
		if execErr == nil {
			// The op happened to return just as it was cancelled; surface the cancel
			// as the error so the caller's result is unambiguously "cancelled".
			execErr = errors.New("operation cancelled by user")
		}
	case execErr != nil:
		res.Status = entity.ConnectorRunStatusError
		res.ErrorMessage = maskOut(execErr.Error())
	default:
		// A binary file an in-process op returned goes to artifacts/ before
		// the result is marshalled: its bytes are never copied into JSON nor
		// run through masking. Text content keeps mask → extract below.
		v, ferr := takeBinaryFile(value, sessionID)
		if ferr != nil {
			res.Status = entity.ConnectorRunStatusError
			res.ErrorMessage = maskOut(ferr.Error())
			execErr = ferr
			break
		}
		bytes, mErr := json.Marshal(v)
		if mErr != nil {
			res.Status = entity.ConnectorRunStatusError
			res.ErrorMessage = maskOut("marshal response: " + mErr.Error())
			execErr = mErr
		} else {
			res.Status = entity.ConnectorRunStatusSuccess
			res.ResponseJSON = maskOut(string(bytes))
			// A file the op returned goes to the session's artifacts/
			// folder after masking; only its path stays in the result
			// (and in the run log).
			if out, ferr := extractFileOutput(res.ResponseJSON, sessionID); ferr != nil {
				res.Status = entity.ConnectorRunStatusError
				res.ResponseJSON = ""
				res.ErrorMessage = maskOut(ferr.Error())
				execErr = ferr
			} else {
				res.ResponseJSON = out
			}
		}
	}

	// finalize (deferred) writes the terminal status + metrics exactly once.
	return res, execErr
}

// Retry replays an earlier run against the current Connector.Configs.
// The new run's ParentRunID points to the original; cred edits made
// since the original are honored.
func (s *Service) Retry(ctx context.Context, originalRunID, userID, ipAddr, userAgent string) (*ExecuteResult, error) {
	orig, err := s.repo.GetRun(ctx, originalRunID)
	if err != nil {
		return nil, fmt.Errorf("original run not found: %w", err)
	}
	var input map[string]string
	if orig.RequestJSON != "" {
		if err := json.Unmarshal([]byte(orig.RequestJSON), &input); err != nil {
			return nil, fmt.Errorf("decode original request: %w", err)
		}
	}
	parent := orig.ID
	return s.Execute(ctx, ExecuteParams{
		ConnectorID:  orig.ConnectorID,
		OperationKey: orig.OperationKey,
		Input:        input,
		Source:       entity.ConnectorRunSourceRetry,
		UserID:       userID,
		IPAddress:    ipAddr,
		UserAgent:    userAgent,
		ParentRunID:  &parent,
	})
}

// ── Retention ───────────────────────────────────────────────────────

// GetRun loads a single ConnectorRun by ID. Backs the test page's
// prefill flow when a Retry link is followed from the history view.
// RecentRunLendsByAgent returns the latest lent runs of a Team agent.
func (s *Service) RecentRunLendsByAgent(ctx context.Context, agentID string, limit int) ([]RunLendView, error) {
	return s.repo.RecentRunLendsByAgent(ctx, agentID, limit)
}

// RunLends returns who asked for each lent run in runIDs, keyed by run id.
func (s *Service) RunLends(ctx context.Context, runIDs []string) (map[string]entity.ConnectorRunLend, error) {
	return s.repo.RunLends(ctx, runIDs)
}

func (s *Service) GetRun(ctx context.Context, runID string) (*entity.ConnectorRun, error) {
	return s.repo.GetRun(ctx, runID)
}

// FinalizeStaleRun flips one still-"running" row to "cancelled". Used when a
// per-run cancel is requested but no live cancel func is registered — the op
// already returned or the row is a crash leftover, yet the DB still shows
// "running". Reclaims exactly that row so the UI doesn't wedge. No-op-safe: if
// the row isn't "running" the update matches nothing.
func (s *Service) FinalizeStaleRun(ctx context.Context, runID string) error {
	return s.repo.FinishRun(ctx, runID, entity.ConnectorRunStatusCancelled, "", "run reclaimed (no longer active)", 0, 0)
}

// ListRuns returns the most recent ConnectorRun rows for a connector,
// newest first. Used by the admin detail page to render history under
// the test panel.
func (s *Service) ListRuns(ctx context.Context, connectorID string, limit int) ([]entity.ConnectorRun, error) {
	return s.repo.ListRunsByConnector(ctx, connectorID, limit)
}

// ListRunsFiltered returns runs filtered by op / source / status / user.
// Backs the history page; pass zero-value filter for "no filter".
func (s *Service) ListRunsFiltered(ctx context.Context, connectorID string, f RunFilter, limit, offset int) ([]entity.ConnectorRun, error) {
	return s.repo.ListRunsFiltered(ctx, connectorID, f, limit, offset)
}

// CountRunsFiltered returns total runs matching the filter — companion
// of ListRunsFiltered for paging.
func (s *Service) CountRunsFiltered(ctx context.Context, connectorID string, f RunFilter) (int64, error) {
	return s.repo.CountRunsFiltered(ctx, connectorID, f)
}

// ListRunsAudit returns connector runs across all instances with optional
// filters. Intended for the cross-connector admin audit log.
func (s *Service) ListRunsAudit(ctx context.Context, f AuditFilter, limit, offset int) ([]entity.ConnectorRun, error) {
	return s.repo.ListRunsAudit(ctx, f, limit, offset)
}

// CountRunsAudit returns total runs for the audit filter — pagination companion.
func (s *Service) CountRunsAudit(ctx context.Context, f AuditFilter) (int64, error) {
	return s.repo.CountRunsAudit(ctx, f)
}

// SummariseRuns returns aggregate stats (total, success, error, avg latency)
// for the given audit filter window.
func (s *Service) SummariseRuns(ctx context.Context, f AuditFilter) (RunSummary, error) {
	return s.repo.SummariseRuns(ctx, f)
}

// AuditBreakdown groups the connector runs matching f for the audit summary.
func (s *Service) AuditBreakdown(ctx context.Context, f AuditFilter) (AuditBreakdown, error) {
	return s.repo.AuditBreakdown(ctx, f)
}

// AuditOptions lists instance/operation pairs with runs matching f.
func (s *Service) AuditOptions(ctx context.Context, f AuditFilter, limit int) ([]AuditCount, error) {
	return s.repo.AuditOptions(ctx, f, limit)
}

// DistinctRunUsers lists the user ids with connector runs matching f.
func (s *Service) DistinctRunUsers(ctx context.Context, f AuditFilter, limit int) ([]string, error) {
	return s.repo.DistinctRunUsers(ctx, f, limit)
}

// RecordCodeRun stores one Code Mode script run for the audit.
func (s *Service) RecordCodeRun(ctx context.Context, run *entity.CodeModeRun) error {
	return s.repo.RecordCodeRun(ctx, run)
}

// ListCodeRuns pages the Code Mode run audit, newest first.
func (s *Service) ListCodeRuns(ctx context.Context, f CodeRunFilter, limit, offset int) ([]entity.CodeModeRun, error) {
	return s.repo.ListCodeRuns(ctx, f, limit, offset)
}

// CountCodeRuns counts the Code Mode runs matching f.
func (s *Service) CountCodeRuns(ctx context.Context, f CodeRunFilter) (int64, error) {
	return s.repo.CountCodeRuns(ctx, f)
}

// SummariseCodeRuns aggregates the Code Mode runs matching f.
func (s *Service) SummariseCodeRuns(ctx context.Context, f CodeRunFilter) (CodeRunSummary, error) {
	return s.repo.SummariseCodeRuns(ctx, f)
}

// PurgeOldRuns deletes ConnectorRun rows older than retentionDays.
// Returns the number of rows removed. Called by the cleanup job on a
// daily cadence (set up in a later phase).
func (s *Service) PurgeOldRuns(ctx context.Context, retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		return 0, fmt.Errorf("retentionDays must be positive, got %d", retentionDays)
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	return s.repo.PurgeRunsOlderThan(ctx, cutoff)
}
