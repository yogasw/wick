package accessreq

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/yogasw/wick/internal/entity"
)

// Limits that keep a card readable and an agent from flooding approvers.
const (
	// MaxActions is high enough for one plan step on one card: actions
	// run one after another and stop at the first failure, so a long
	// card is no riskier than several short ones.
	MaxActions = 50
	// MaxOpenPerSession leaves room for a plan's steps queued with after
	// (replaced cards do not count).
	MaxOpenPerSession   = 10
	maxResultChars      = 1500
	maxParamChars       = 300
	runTimeout          = 5 * time.Minute
	wakeResultCharLimit = 1200
)

// ErrNotFound is returned for an unknown request, grant or rule.
var ErrNotFound = errors.New("not found")

// Service files, shows and decides access requests.
type Service struct {
	store *Store
	cat   Catalog
	dir   Directory

	mu   sync.RWMutex
	pubs []Publisher
	wake Waker
	url  func(id string) string

	// sync runs approved actions inline (tests); production runs them in
	// the background so a Slack click is answered within Slack's 3s.
	sync bool
	now  func() time.Time

	// script runs rule scripts (SetScriptRunner); checks keeps how each
	// rule's script last went.
	script ScriptRunner
	checks ruleChecks

	// runLocks serializes execution per request, so actions approved in
	// separate clicks still run one after another in list order.
	runLocks sync.Map // request id -> *sync.Mutex

	// filled holds what approvers typed for Fill parameters, item id ->
	// values, from the approval until the action runs. Memory only.
	filled sync.Map
}

// New builds a service.
func New(store *Store, cat Catalog, dir Directory) *Service {
	return &Service{store: store, cat: cat, dir: dir, now: time.Now}
}

// AddPublisher registers a surface that draws requests.
func (s *Service) AddPublisher(p Publisher) {
	if p == nil {
		return
	}
	s.mu.Lock()
	s.pubs = append(s.pubs, p)
	s.mu.Unlock()
}

// SetWaker sets how outcomes reach the requesting session.
func (s *Service) SetWaker(w Waker) {
	s.mu.Lock()
	s.wake = w
	s.mu.Unlock()
}

// SetURL sets how a request's web page URL is built.
func (s *Service) SetURL(f func(id string) string) {
	s.mu.Lock()
	s.url = f
	s.mu.Unlock()
}

// HashParams is the stable hash an approval is bound to: a change to any
// parameter is a different action.
func HashParams(connectorID, opKey, accountID string, params map[string]any) string {
	b, _ := json.Marshal(params) // map keys marshal sorted
	h := sha256.Sum256([]byte(connectorID + "\x00" + opKey + "\x00" + accountID + "\x00" + string(b)))
	return hex.EncodeToString(h[:])
}

// Create files a request. Actions the rules deny are refused up front;
// actions an auto_approve rule covers run at once and show on the card as
// decided by that rule.
func (s *Service) Create(ctx context.Context, in CreateInput) (View, error) {
	ctx = WithSession(ctx, in.SessionID)
	if strings.TrimSpace(in.SessionID) == "" {
		return View{}, errors.New("an access request needs a session: call it from an agent session")
	}
	// The owner's Captain, with "Auto-approve the Captain's access
	// proposals" on All, saves access rules the way it changes a persona:
	// at once, as the owner, with the card kept for the record. Only a
	// request made of rule saves and nothing else qualifies.
	captainOwner, ruleSavePolicy := "", CaptainPolicyRuleName
	if onlyRuleSaves(in.Actions) {
		captainOwner = s.captainRuleOwner(ctx, in.SessionID)
		if captainOwner == "" {
			if captainOwner = s.ownerAskedRuleSave(ctx, in.SessionID, in.AgentID); captainOwner != "" {
				ruleSavePolicy = OwnerAskedRuleName
			}
		}
	}
	if !s.Enabled(in.SessionID) && captainOwner == "" {
		return View{}, ErrOff
	}
	if len(in.Actions) == 0 {
		return View{}, errors.New("actions is empty: list at least one {tool_id, params}")
	}
	if len(in.Actions) > MaxActions {
		return View{}, fmt.Errorf("at most %d actions per request", MaxActions)
	}
	pl, err := s.planFor(ctx, in)
	if err != nil {
		return View{}, err
	}
	if pl.after != "" {
		// Filing behind a request that already failed would only make a
		// card that can never run.
		if prev, _, err := s.store.request(ctx, pl.after); err == nil {
			if state, _ := s.afterState(ctx, &entity.AccessRequest{After: prev.ID}); state == AfterFailed {
				return View{}, fmt.Errorf("after: request %s already finished without success (failed, denied or cancelled), so this one would never run; fix that step first (file it again with its key) and run after the new one", refName(prev))
			}
		}
	}
	if pl.supersedes == nil && strings.TrimSpace(in.After) == "" && pl.after == "" && !in.Force {
		if sim := s.similarPending(ctx, in.SessionID, pl.key, in.Actions); sim != nil {
			return View{}, sim
		}
	}
	if n, err := s.store.countOpen(ctx, in.SessionID); err == nil {
		if pl.supersedes != nil {
			n-- // replaced, so no longer open
		}
		if n >= MaxOpenPerSession {
			return View{}, fmt.Errorf("this session already has %d open access requests; wait for a decision, cancel one, or replace one (same key, or supersedes)", n)
		}
	}
	now := s.now()
	req := entity.AccessRequest{
		ID:              uuid.NewString(),
		SessionID:       in.SessionID,
		AgentID:         in.AgentID,
		RequesterUserID: s.sessionOwner(in.SessionID),
		ProjectID:       s.sessionProject(in.SessionID),
		Reason:          strings.TrimSpace(in.Reason),
		Status:          StatusPending,
		Key:             pl.key,
		Version:         pl.version,
		After:           pl.after,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if s.dir != nil && in.AgentID != "" {
		req.AgentName = s.dir.AgentName(ctx, in.AgentID)
	}
	asker := s.lastAsker(in.SessionID)
	if asker != nil {
		if b, err := json.Marshal(asker); err == nil {
			req.AskedBy = string(b)
		}
	}
	items := make([]entity.AccessRequestItem, 0, len(in.Actions))
	seen := map[string]bool{}
	type auto struct {
		idx  int
		rule entity.AccessRule
	}
	var autos []auto
	for i, a := range in.Actions {
		meta, err := s.cat.Describe(ctx, a.ConnectorID, a.OpKey, overrideOf(a.Params))
		if err != nil {
			return View{}, fmt.Errorf("action %d: %w", i+1, err)
		}
		if ok, why := s.cat.Requestable(ctx, in.SessionID, in.AgentID, a.ConnectorID); !ok {
			return View{}, fmt.Errorf("action %d (%s.%s): %s", i+1, meta.ConnectorKey, a.OpKey, why)
		}
		if a.Params == nil {
			a.Params = map[string]any{}
		}
		fill, ferr := cleanFill(a.Fill)
		if ferr != nil {
			return View{}, fmt.Errorf("action %d: %w", i+1, ferr)
		}
		for _, k := range fill {
			delete(a.Params, k) // the approver supplies it, never the agent
		}
		hash := HashParams(a.ConnectorID, a.OpKey, a.AccountID, a.Params)
		if seen[hash] {
			return View{}, fmt.Errorf("action %d repeats an earlier action with the same parameters", i+1)
		}
		seen[hash] = true
		kind := ClassifyOp(a.OpKey, meta.Destructive)
		act := Action{SessionID: in.SessionID, AgentID: in.AgentID, AgentName: req.AgentName,
			ConnectorID: a.ConnectorID, ConnectorKey: meta.ConnectorKey, OpKey: a.OpKey, Kind: kind, Params: stringify(a.Params),
			AskedBy: asker}
		if sc, ok := s.cat.(SubjectConfigs); ok {
			act.Config = sc.SubjectConfig(ctx, a.ConnectorID)
		}
		v := s.Evaluate(ctx, act)
		if v.Effect == EffectDeny {
			return View{}, fmt.Errorf("action %d (%s.%s) is denied by rule %q", i+1, meta.ConnectorKey, a.OpKey, v.Rule.Name)
		}
		params, _ := json.Marshal(a.Params)
		item := entity.AccessRequestItem{
			ID: uuid.NewString(), RequestID: req.ID, Idx: i, ConnectorID: a.ConnectorID,
			ConnectorKey: meta.ConnectorKey, ConnectorLabel: meta.ConnectorLabel, OpKey: a.OpKey, OpName: meta.OpName,
			AccountID: a.AccountID, Params: string(params), ParamsHash: hash, Kind: kind, Status: ItemPending,
			// A "require" rule, or an action that names no clear target,
			// is approved one call at a time, never for a while. An
			// always_ask rule only puts a card in front of calls the agent
			// could make itself: its card offers the timed modes like any
			// request.
			OnceOnly: (v.Effect == EffectRequire && !ruleAlwaysAsks(v.Rule)) || !HasTarget(act.Params) || len(fill) > 0,
			FillKeys: strings.Join(fill, ","),
		}
		if len(v.Simulated) > 0 {
			item.Note = "would auto-approve (simulate): " + strings.Join(v.Simulated, ", ")
		}
		if len(v.Failed) > 0 {
			note := strings.Join(v.Failed, "; ") + ": approved once only until it runs again"
			if item.Note != "" {
				note = item.Note + "; " + note
			}
			item.Note = note
		}
		if len(fill) > 0 {
			// A person has to type the values: never auto-approved.
		} else if v.Effect == EffectAutoApprove {
			autos = append(autos, auto{idx: i, rule: *v.Rule})
		} else if captainOwner != "" {
			autos = append(autos, auto{idx: i, rule: captainPolicyRule(captainOwner, ruleSavePolicy)})
		}
		items = append(items, item)
	}
	if err := s.store.createRequest(ctx, &req, items); err != nil {
		return View{}, fmt.Errorf("save request: %w", err)
	}
	if pl.supersedes != nil {
		if ok, err := s.store.supersede(ctx, pl.supersedes.ID, req.ID); err != nil || !ok {
			// Someone decided on it meanwhile: keep both, in order.
			if req.After == "" {
				req.After = pl.supersedes.ID
				_ = s.store.setAfter(ctx, req.ID, req.After)
			}
			pl.supersedes = nil
		}
	}
	if len(autos) > 0 {
		var run []entity.AccessRequestItem
		for n, a := range autos {
			it := items[a.idx]
			if a.idx != n {
				// An earlier action still waits for a person; running this
				// one now would jump the queue. It stays for the approver.
				_ = s.store.setItemNote(ctx, it.ID, strings.TrimPrefix(it.Note+"; ", "; ")+
					"rule "+a.rule.Name+" would auto-approve, but an earlier action needs approval first")
				continue
			}
			by := "rule:" + a.rule.Name
			if ok, err := s.store.claimItem(ctx, it.ID, ItemRunning, ModeOnce, by, "auto-approved by rule "+a.rule.Name, s.now()); err == nil && ok {
				it.Status, it.Mode, it.DecidedBy = ItemRunning, ModeOnce, by
				run = append(run, it)
			}
		}
		autoOwner := map[string]string{}
		for _, a := range autos {
			autoOwner[items[a.idx].ID] = a.rule.OwnerID
		}
		runAs := func(it entity.AccessRequestItem) string { return autoOwner[it.ID] }
		showCard := in.ShowCard
		for _, a := range autos {
			showCard = showCard || ruleShowsCard(&a.rule)
		}
		if len(run) == len(items) && req.After == "" && pl.supersedes == nil && !showCard {
			// Every action is the rule's to approve: nobody has anything to
			// click, so no card. Run them now, like a plain execute, and
			// hand the results straight back to the caller.
			s.runQuiet(ctx, req, run, runAs)
			v, err := s.ViewFor(ctx, req.ID, "")
			v.AutoRan = err == nil
			return v, err
		}
		s.execute(req, run, runAs, "")
	}
	s.publish(ctx, req.ID)
	if pl.supersedes != nil {
		// After the new card is posted, so the old one can link to it.
		s.publish(ctx, pl.supersedes.ID)
		s.releaseFollowers(ctx, req.ID)
	}
	return s.ViewFor(ctx, req.ID, "")
}

// ViewFor computes the request as viewerID sees it ("" = the public card).
func (s *Service) ViewFor(ctx context.Context, id, viewerID string) (View, error) {
	req, items, err := s.store.request(ctx, id)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, req, items, viewerID), nil
}

func (s *Service) sessionOwner(sessionID string) string {
	if s.dir == nil {
		return ""
	}
	return s.dir.SessionOwner(sessionID)
}

// SessionProjects is the optional part of a Directory that names a
// session's project.
type SessionProjects interface {
	SessionProject(sessionID string) string
}

func (s *Service) sessionProject(sessionID string) string {
	if sp, ok := s.dir.(SessionProjects); ok && sessionID != "" {
		return sp.SessionProject(sessionID)
	}
	return ""
}

// ProjectSwitches is the optional part of a Directory that says whether
// a project turned access requests on. Off (the default) means none of
// this runs for its sessions: no cards, no rules, no grants, no
// overrides — a refused op stays refused as it always was.
type ProjectSwitches interface {
	AccessRequestsOn(projectID string) bool
}

// RulesConnectorID is the pseudo connector of save_rule, the action an
// agent files to propose a project's access rule.
const RulesConnectorID = "wick-access-rules"

// CaptainPolicyRuleName names, on the card, the Captain auto-approve
// setting that approved a rule save.
const CaptainPolicyRuleName = "Captain auto-approve (Settings › Captain)"

// OwnerAskedRuleName names, on the card, a rule save applied at once
// because the agent's own owner asked for it.
const OwnerAskedRuleName = "asked by the agent's owner"

// CaptainRules is the optional part of a Directory that says whether a
// session is the owner's Captain with its access proposals auto-approved
// for everything, asked by that owner. It returns the owner, or "".
type CaptainRules interface {
	CaptainRuleOwner(ctx context.Context, sessionID string) string
}

func (s *Service) captainRuleOwner(ctx context.Context, sessionID string) string {
	if cr, ok := s.dir.(CaptainRules); ok && sessionID != "" {
		return cr.CaptainRuleOwner(ctx, sessionID)
	}
	return ""
}

// ownerAskedRuleSave lets any agent save a rule at once when the person
// behind this turn is the agent's own owner (the platform's sender, never
// a typed claim): that owner is who would approve the card. It returns the
// owner, or "" when someone else (or nobody) asked.
func (s *Service) ownerAskedRuleSave(ctx context.Context, sessionID, agentID string) string {
	if agentID == "" {
		return ""
	}
	_, owner := s.owners(ctx, sessionID, agentID)
	asker := s.lastAsker(sessionID)
	if owner == "" || asker == nil || asker.WickUserID != owner {
		return ""
	}
	return owner
}

// CaptainRulesOn reports whether a session may save access rules through
// the Captain auto-approve setting, even where its project left access
// requests off.
func (s *Service) CaptainRulesOn(ctx context.Context, sessionID string) bool {
	return s.captainRuleOwner(ctx, sessionID) != ""
}

func onlyRuleSaves(actions []ActionInput) bool {
	if len(actions) == 0 {
		return false
	}
	for _, a := range actions {
		if a.ConnectorID != RulesConnectorID {
			return false
		}
	}
	return true
}

// captainPolicyRule stands in for a rule: the save runs as the owner,
// and the card stays posted so the change is on record.
func captainPolicyRule(owner, name string) entity.AccessRule {
	return entity.AccessRule{Name: name, OwnerID: owner, Doc: "name: captain\neffect: auto_approve\nshow_card: true\nwhen: {ops: [\"" + RulesConnectorID + ".save_rule\"], kind: [write]}"}
}

// Enabled reports whether access requests are on for a session.
// A Directory that cannot tell leaves them on (tests, simple setups).
func (s *Service) Enabled(sessionID string) bool {
	sw, ok := s.dir.(ProjectSwitches)
	if !ok {
		return true
	}
	pid := s.sessionProject(sessionID)
	return pid != "" && sw.AccessRequestsOn(pid)
}

// lastAsker names the person behind the session's latest turn, nil when
// none or unknown.
func (s *Service) lastAsker(sessionID string) *Asker {
	if sa, ok := s.dir.(SessionAskers); ok && sessionID != "" {
		return sa.LastAsker(sessionID)
	}
	return nil
}

// ErrOff refuses a request in a project that did not turn them on.
var ErrOff = errors.New("access requests are off for this session's project; the project's owner can turn them on in the project settings (Access requests). Until then, an action outside your access cannot be requested")

func (s *Service) owners(ctx context.Context, sessionID, agentID string) (sessionOwner, agentOwner string) {
	if s.dir == nil {
		return "", ""
	}
	sessionOwner = s.dir.SessionOwner(sessionID)
	if agentID != "" {
		agentOwner = s.dir.AgentOwner(ctx, agentID)
	}
	return sessionOwner, agentOwner
}

// approverRole reports whether viewerID is one of the people who may
// decide this request at all: an admin, the session's owner, or the
// agent's owner.
func (s *Service) approverRole(ctx context.Context, req *entity.AccessRequest, viewer Person) bool {
	if viewer.IsAdmin {
		return true
	}
	if viewer.ID == req.RequesterUserID && viewer.ID != "" {
		return true
	}
	if req.AgentID != "" && s.dir != nil && s.dir.AgentOwner(ctx, req.AgentID) == viewer.ID {
		return true
	}
	return false
}

// candidates are everyone with an approver role on the request.
func (s *Service) candidates(ctx context.Context, req *entity.AccessRequest) []Person {
	if s.dir == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []Person
	add := func(p Person, ok bool) {
		if !ok || p.ID == "" || seen[p.ID] || !p.Approved {
			return
		}
		seen[p.ID] = true
		out = append(out, p)
	}
	if req.RequesterUserID != "" {
		add(s.dir.User(ctx, req.RequesterUserID))
	}
	if req.AgentID != "" {
		if o := s.dir.AgentOwner(ctx, req.AgentID); o != "" {
			add(s.dir.User(ctx, o))
		}
	}
	for _, a := range s.dir.Admins(ctx) {
		add(a, true)
	}
	return out
}

func (s *Service) view(ctx context.Context, req *entity.AccessRequest, items []entity.AccessRequestItem, viewerID string) View {
	ctx = WithSession(ctx, req.SessionID)
	v := View{
		ID: req.ID, SessionID: req.SessionID, AgentID: req.AgentID, AgentName: req.AgentName,
		Reason: req.Reason, Status: req.Status, CreatedAt: req.CreatedAt, ViewerID: viewerID,
		Key: req.Key, Version: req.Version, SupersededBy: req.SupersededBy, After: req.After,
		Counts: map[string]int{},
	}
	if v.Version == 0 {
		v.Version = 1
	}
	if req.After != "" {
		v.AfterState, _ = s.afterState(ctx, req)
		v.AfterRef = s.refOf(ctx, req.After)
	}
	if req.SupersededBy != "" {
		v.Replacement = s.refOf(ctx, req.SupersededBy)
	}
	if s.dir != nil && req.RequesterUserID != "" {
		if p, ok := s.dir.User(ctx, req.RequesterUserID); ok {
			v.Requester = p.Name
		}
	}
	if req.AskedBy != "" {
		var a Asker
		if json.Unmarshal([]byte(req.AskedBy), &a) == nil && a.ID != "" {
			v.AskedBy = &a
		}
	}
	if req.Origin != "" {
		_ = json.Unmarshal([]byte(req.Origin), &v.Origin)
	}
	s.mu.RLock()
	if s.url != nil {
		v.URL = s.url(req.ID)
	}
	s.mu.RUnlock()

	var viewer Person
	viewerKnown := false
	if viewerID != "" && s.dir != nil {
		viewer, viewerKnown = s.dir.User(ctx, viewerID)
	}
	isRole := viewerKnown && viewer.Approved && s.approverRole(ctx, req, viewer)
	anyRole := isRole
	cands := s.candidates(ctx, req)
	agentOwner := ""
	if req.AgentID != "" && s.dir != nil {
		agentOwner = s.dir.AgentOwner(ctx, req.AgentID)
	}

	for _, it := range items {
		iv := ItemView{
			ID: it.ID, Idx: it.Idx, ConnectorID: it.ConnectorID, ConnectorKey: it.ConnectorKey,
			ConnectorLabel: it.ConnectorLabel, OpKey: it.OpKey, OpName: it.OpName, Kind: it.Kind,
			Status: it.Status, Mode: it.Mode, DecidedAt: it.DecidedAt, Note: it.Note,
			Result: it.Result, Error: it.Error, AccountID: it.AccountID,
		}
		iv.Fill = fillKeys(it)
		if al, ok := s.cat.(AccountLabels); ok && it.AccountID != "" {
			iv.AccountLabel = al.AccountLabel(ctx, it.AccountID)
		}
		iv.DecidedBy = s.personName(ctx, it.DecidedBy)
		var params map[string]any
		_ = json.Unmarshal([]byte(it.Params), &params)
		iv.Params, iv.ParamsJSON = maskParams(params)
		iv.Target = targetSummary(params)
		ov := overrideOf(params)
		for _, c := range cands {
			if ok, _ := s.cat.CanRun(ctx, c.ID, it.ConnectorID, it.OpKey, ov); ok {
				iv.Approvers = append(iv.Approvers, c)
			}
		}
		if it.Status == ItemPending {
			v.Pending++
		}
		if it.Status == ItemRunning || it.Status == ItemQueued {
			v.Pending++
		}
		v.Counts[it.Status]++
		if it.Status == ItemPending {
			// The rule label is computed for every undecided item, also
			// once the request ended, so no view falls back to names.
			act := s.actionOfItem(ctx, req, it)
			rules := s.approverRules(ctx, act)
			iv.approverNote = approverRuleNote(rules)
			iv.ApproversText = approversText(rules, approverNames(iv.Approvers))
			if req.Status != StatusPending {
				if viewerID != "" {
					s.lockFor(ctx, req, it, &iv, viewer, viewerKnown, isRole, agentOwner)
				}
			} else if viewerID != "" && viewerKnown && viewer.Approved {
				role, why := s.itemRole(ctx, act, viewer, isRole, rules)
				iv.roleReason = why
				if role {
					anyRole = true
				}
				s.lockFor(ctx, req, it, &iv, viewer, viewerKnown, role, agentOwner)
			} else if viewerID != "" {
				s.lockFor(ctx, req, it, &iv, viewer, viewerKnown, isRole, agentOwner)
			}
		} else if viewerID != "" {
			s.lockFor(ctx, req, it, &iv, viewer, viewerKnown, isRole, agentOwner)
		}
		if iv.CanDecide {
			v.ViewerCanDecide = true
		}
		v.Items = append(v.Items, iv)
	}
	if viewerID != "" && !v.ViewerCanDecide {
		v.ViewerReason, v.ViewerReasonCode = s.viewerReason(req, v, viewerKnown, viewer, anyRole)
	}
	return v
}

// lockFor fills the viewer-specific part of an item: can they decide it,
// with which modes, or why not.
func (s *Service) lockFor(ctx context.Context, req *entity.AccessRequest, it entity.AccessRequestItem, iv *ItemView, viewer Person, known, isRole bool, agentOwner string) {
	names := approverNames(iv.Approvers)
	extra := iv.approverNote
	if iv.ApproversText != "" {
		names, extra = []string{iv.ApproversText}, ""
	}
	switch {
	case req.Status == StatusCancelled || req.Status == StatusSuperseded:
		iv.LockedCode, iv.LockedReason = ReasonInactive, "This request is no longer active."
	case it.Status != ItemPending:
		iv.LockedCode = ReasonDecided
		iv.LockedReason = decidedText(*iv)
	case !known || !viewer.Approved:
		iv.LockedCode, iv.LockedReason = ReasonNotLinked, "Your account is not linked to an approved wick user."
	case !isRole:
		iv.LockedCode = ReasonNotApprover
		if iv.roleReason != "" {
			iv.LockedReason = iv.roleReason + whoCan(names) + extra
		} else {
			iv.LockedReason = "You are not an approver for this request." + whoCan(names) + extra
		}
	default:
		ov := overrideOfItem(it)
		if ok, why := s.cat.CanRun(ctx, viewer.ID, it.ConnectorID, it.OpKey, ov); !ok {
			iv.LockedCode = ReasonApproverAccess
			iv.LockedReason = fmt.Sprintf("You are an approver, but your own access cannot run %s on %s", it.OpKey, labelOr(it.ConnectorLabel, it.ConnectorKey))
			if why != "" {
				iv.LockedReason += ": " + why
			}
			iv.LockedReason += "." + whoCan(names) + extra
			return
		}
		iv.CanDecide = true
		for _, m := range ModesFor(it.Kind) {
			if m != ModeOnce && it.OnceOnly {
				continue // approved one call at a time
			}
			if m == ModeAlways && (req.AgentID == "" || !(viewer.IsAdmin || viewer.ID == agentOwner)) {
				continue
			}
			iv.Modes = append(iv.Modes, m)
		}
	}
}

func (s *Service) viewerReason(req *entity.AccessRequest, v View, known bool, viewer Person, isRole bool) (string, string) {
	if req.Status == StatusCancelled {
		return "This request is no longer active.", ReasonInactive
	}
	if req.Status == StatusSuperseded {
		return "A newer version replaced this request: decide that one instead.", ReasonInactive
	}
	if v.Pending == 0 {
		return "Every action in this request has been decided.", ReasonDecided
	}
	if !known || !viewer.Approved {
		return "Your account is not linked to an approved wick user, so you cannot approve this.", ReasonNotLinked
	}
	if !isRole {
		var all []Person
		seen := map[string]bool{}
		for _, it := range v.Items {
			for _, p := range it.Approvers {
				if !seen[p.ID] {
					seen[p.ID] = true
					all = append(all, p)
				}
			}
		}
		return "You do not have access to approve this request." + whoCan(approverNames(all)), ReasonNotApprover
	}
	return "Your own access cannot run any of the pending actions.", ReasonApproverAccess
}

func (s *Service) personName(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	if r, ok := strings.CutPrefix(id, "rule:"); ok {
		return "rule " + r
	}
	if s.dir != nil {
		if p, ok := s.dir.User(ctx, id); ok && p.Name != "" {
			return p.Name
		}
	}
	return id
}

// DecideResult reports what happened to each decision.
type DecideResult struct {
	ItemID string `json:"item_id"`
	OK     bool   `json:"ok"`
	Code   string `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Decide applies viewerID's decisions. Each one is checked against the
// viewer's own access at the moment of the click; a decision on an item
// someone else already decided reports already_decided and changes
// nothing. Approved actions run as the viewer.
func (s *Service) Decide(ctx context.Context, id, viewerID string, ds []Decision) (View, []DecideResult, error) {
	req, items, err := s.store.request(ctx, id)
	if err != nil {
		return View{}, nil, err
	}
	v := s.view(ctx, req, items, viewerID)
	byID := map[string]ItemView{}
	for _, it := range v.Items {
		byID[it.ID] = it
	}
	rawByID := map[string]entity.AccessRequestItem{}
	for _, it := range items {
		rawByID[it.ID] = it
	}
	var results []DecideResult
	var run []entity.AccessRequestItem
	denied := 0
	// Actions run in list order whatever order the decisions arrive in
	// (a Slack modal hands them over as a map). An action may only be
	// approved once every earlier action is decided, or decided with it
	// (a later action behind a denied or failed one is then skipped).
	deciding := map[string]bool{}
	for _, d := range ds {
		deciding[d.ItemID] = true
	}
	for _, d := range ds {
		iv, ok := byID[d.ItemID]
		if !ok {
			results = append(results, DecideResult{ItemID: d.ItemID, Code: "unknown_item", Error: "no such action in this request"})
			continue
		}
		if !iv.CanDecide {
			results = append(results, DecideResult{ItemID: d.ItemID, Code: iv.LockedCode, Error: iv.LockedReason})
			continue
		}
		if d.Mode != ModeDeny && !contains(iv.Modes, d.Mode) {
			results = append(results, DecideResult{ItemID: d.ItemID, Code: ReasonModeNotAllowed,
				Error: fmt.Sprintf("mode %q is not offered for this action (offered: %s)", d.Mode, strings.Join(iv.Modes, ", "))})
			continue
		}
		if d.Mode != ModeDeny {
			if missing := missingFill(fillKeys(rawByID[d.ItemID]), d.Values); len(missing) > 0 {
				results = append(results, DecideResult{ItemID: d.ItemID, Code: ReasonNeedsValues,
					Error: fmt.Sprintf("action %d needs you to fill in: %s", iv.Idx+1, strings.Join(missing, ", "))})
				continue
			}
			if prev, ok := earlierPending(items, rawByID[d.ItemID], deciding); ok {
				results = append(results, DecideResult{ItemID: d.ItemID, Code: ReasonEarlierPending,
					Error: fmt.Sprintf("action %d (%s) comes first in this request: approve it in the same submit, or decide it before this one", prev.Idx+1, prev.OpKey)})
				continue
			}
		}
		status, mode := ItemRunning, d.Mode
		if d.Mode == ModeDeny {
			status, mode = ItemDenied, ""
		}
		ok, err := s.store.claimItem(ctx, d.ItemID, status, mode, viewerID, strings.TrimSpace(d.Note), s.now())
		if err != nil {
			results = append(results, DecideResult{ItemID: d.ItemID, Code: "error", Error: err.Error()})
			continue
		}
		if !ok {
			results = append(results, DecideResult{ItemID: d.ItemID, Code: ReasonDecided, Error: "someone already decided this action"})
			continue
		}
		if d.Mode != ModeDeny {
			if keys := fillKeys(rawByID[d.ItemID]); len(keys) > 0 {
				s.filled.Store(d.ItemID, pickFill(keys, d.Values))
			}
		}
		results = append(results, DecideResult{ItemID: d.ItemID, OK: true})
		if d.Mode == ModeDeny {
			denied++
			continue
		}
		it := rawByID[d.ItemID]
		it.Status, it.Mode, it.DecidedBy = ItemRunning, mode, viewerID
		run = append(run, it)
	}
	sort.SliceStable(run, func(i, j int) bool { return run[i].Idx < run[j].Idx })
	decidedAny := len(run) > 0 || denied > 0
	if len(run) > 0 {
		// Show the decision at once (🔄 running) so the card does not look
		// stuck while the actions run; execute publishes again when done.
		s.publish(context.WithoutCancel(ctx), req.ID)
		s.execute(*req, run, func(entity.AccessRequestItem) string { return viewerID }, viewerID)
	} else if decidedAny {
		s.afterChange(context.WithoutCancel(ctx), req.ID, true)
	}
	out, err := s.ViewFor(ctx, id, viewerID)
	return out, results, err
}

// DenyAll denies every pending action viewerID may decide.
func (s *Service) DenyAll(ctx context.Context, id, viewerID, note string) (View, []DecideResult, error) {
	v, err := s.ViewFor(ctx, id, viewerID)
	if err != nil {
		return View{}, nil, err
	}
	var ds []Decision
	for _, it := range v.Items {
		if it.CanDecide {
			ds = append(ds, Decision{ItemID: it.ID, Mode: ModeDeny, Note: note})
		}
	}
	if len(ds) == 0 {
		return v, nil, nil
	}
	return s.Decide(ctx, id, viewerID, ds)
}

// Cancel withdraws a request from its own session.
func (s *Service) Cancel(ctx context.Context, id, sessionID string) error {
	req, _, err := s.store.request(ctx, id)
	if err != nil {
		return err
	}
	if req.SessionID != sessionID {
		return errors.New("this request belongs to another session")
	}
	ok, err := s.store.setRequestStatus(ctx, id, StatusPending, StatusCancelled)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("this request is no longer pending")
	}
	s.publish(ctx, id)
	s.releaseFollowers(ctx, id)
	return nil
}

// execute runs approved items as runAs(item) and records the outcome.
// grantBy, when set, is who leaves a standing grant for session/always
// modes.
func (s *Service) execute(req entity.AccessRequest, items []entity.AccessRequestItem, runAs func(entity.AccessRequestItem) string, grantBy string) {
	items = append([]entity.AccessRequestItem(nil), items...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Idx < items[j].Idx })
	work := func() {
		lk, _ := s.runLocks.LoadOrStore(req.ID, &sync.Mutex{})
		mu := lk.(*sync.Mutex)
		mu.Lock()
		defer mu.Unlock()
		ctx, cancel := context.WithTimeout(WithSession(context.Background(), req.SessionID), runTimeout)
		defer cancel()
		// A request that runs after another waits for it: approved
		// actions are queued until it finished OK, skipped when it did
		// not.
		if cur, _, err := s.store.request(ctx, req.ID); err == nil {
			switch state, prev := s.afterState(ctx, cur); state {
			case AfterWaiting:
				ids := make([]string, 0, len(items))
				for _, it := range items {
					ids = append(ids, it.ID)
				}
				if err := s.store.queueItems(ctx, ids); err != nil {
					log.Warn().Err(err).Str("request", req.ID).Msg("accessreq: queue items failed")
				}
				s.publish(ctx, req.ID)
				return
			case AfterFailed:
				s.skipAll(ctx, cur, prev)
				return
			}
		}
		s.runItems(ctx, req, items, runAs, grantBy)
		s.afterChange(ctx, req.ID, true)
	}
	if s.sync {
		work()
		return
	}
	go work()
}

// runQuiet runs a request whose actions a rule approved in full, inline
// and without a card or a wake: the caller gets the outcome in its own
// tool result. The request stays on record (web list, audit).
func (s *Service) runQuiet(ctx context.Context, req entity.AccessRequest, items []entity.AccessRequestItem, runAs func(entity.AccessRequestItem) string) {
	items = append([]entity.AccessRequestItem(nil), items...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Idx < items[j].Idx })
	lk, _ := s.runLocks.LoadOrStore(req.ID, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	rctx, cancel := context.WithTimeout(WithSession(context.WithoutCancel(ctx), req.SessionID), runTimeout)
	defer cancel()
	s.runItems(rctx, req, items, runAs, "")
	if n, err := s.store.pendingCount(rctx, req.ID); err == nil && n == 0 {
		if closed, _ := s.store.setRequestStatus(rctx, req.ID, StatusPending, StatusDone); closed {
			s.releaseFollowers(rctx, req.ID)
		}
	}
}

// runItems runs approved items in order and records each outcome; an
// item whose earlier action did not succeed is skipped.
func (s *Service) runItems(ctx context.Context, req entity.AccessRequest, items []entity.AccessRequestItem, runAs func(entity.AccessRequestItem) string, grantBy string) {
	for _, it := range items {
		// Re-read the request: an earlier action may have been denied,
		// failed, or run in another click since this one was approved.
		if _, cur, err := s.store.request(ctx, req.ID); err == nil {
			if prev, bad := earlierUnfinished(cur, it); bad {
				msg := fmt.Sprintf("skipped: action %d (%s) did not succeed (%s), so this one was not run", prev.Idx+1, prev.OpKey, prev.Status)
				if ferr := s.store.finishItem(ctx, it.ID, ItemSkipped, "", "", msg); ferr != nil {
					log.Warn().Err(ferr).Str("item", it.ID).Msg("accessreq: record skip failed")
				}
				continue
			}
		}
		var params map[string]any
		_ = json.Unmarshal([]byte(it.Params), &params)
		if keys := fillKeys(it); len(keys) > 0 {
			raw, ok := s.filled.LoadAndDelete(it.ID)
			if !ok {
				if ferr := s.store.finishItem(ctx, it.ID, ItemError, "", "", "the values typed on approval are gone (wick restarted?): file the request again"); ferr != nil {
					log.Warn().Err(ferr).Str("item", it.ID).Msg("accessreq: record fill loss failed")
				}
				continue
			}
			if params == nil {
				params = map[string]any{}
			}
			for k, v := range raw.(map[string]string) {
				params[k] = v
			}
		}
		user := runAs(it)
		runID, result, err := s.cat.Run(ctx, user, it.ConnectorID, it.OpKey, it.AccountID, params)
		status, errText := ItemOK, ""
		if err != nil {
			status, errText = ItemError, truncate(err.Error(), maxResultChars)
		}
		if ferr := s.store.finishItem(ctx, it.ID, status, runID, truncate(result, maxResultChars), errText); ferr != nil {
			log.Warn().Err(ferr).Str("item", it.ID).Msg("accessreq: record result failed")
		}
		if err == nil && grantBy != "" {
			s.leaveGrant(ctx, req, it, grantBy)
		}
	}
}

// earlierPending returns the first action before it that is still
// pending and is not being decided in the same submit.
func earlierPending(all []entity.AccessRequestItem, it entity.AccessRequestItem, deciding map[string]bool) (entity.AccessRequestItem, bool) {
	for _, o := range all {
		if o.Idx < it.Idx && o.Status == ItemPending && !deciding[o.ID] {
			return o, true
		}
	}
	return entity.AccessRequestItem{}, false
}

// earlierUnfinished returns the first action before it that did not end
// OK: denied, failed, skipped, or (after a race) never approved.
func earlierUnfinished(all []entity.AccessRequestItem, it entity.AccessRequestItem) (entity.AccessRequestItem, bool) {
	for _, o := range all {
		if o.Idx < it.Idx && o.Status != ItemOK {
			return o, true
		}
	}
	return entity.AccessRequestItem{}, false
}

func (s *Service) leaveGrant(ctx context.Context, req entity.AccessRequest, it entity.AccessRequestItem, by string) {
	var params map[string]any
	_ = json.Unmarshal([]byte(it.Params), &params)
	if it.OnceOnly || !HasTarget(stringify(params)) {
		return
	}
	g := entity.AccessGrant{ID: uuid.NewString(), ConnectorID: it.ConnectorID, OpKey: it.OpKey,
		Target: TargetKey(stringify(params)), ProjectID: req.ProjectID, ApproverID: by, ItemID: it.ID, CreatedAt: s.now()}
	switch it.Mode {
	case ModeHour, Mode8h, Mode24h:
		exp := g.CreatedAt.Add(modeTTL(it.Mode))
		g.ScopeType, g.ScopeID, g.ExpiresAt = ModeSession, req.SessionID, &exp
	case ModeSession:
		g.ScopeType, g.ScopeID = ModeSession, req.SessionID
	case ModeAlways:
		if req.AgentID == "" {
			return
		}
		g.ScopeType, g.ScopeID = "agent", req.AgentID
	default:
		return
	}
	if err := s.store.addGrant(ctx, &g); err != nil {
		log.Warn().Err(err).Msg("accessreq: save grant failed")
	}
}

// afterChange redraws the card, closes a fully decided request and, when
// wake is set, tells the session what happened.
func (s *Service) afterChange(ctx context.Context, id string, wake bool) {
	closed := false
	if n, err := s.store.pendingCount(ctx, id); err == nil && n == 0 {
		closed, _ = s.store.setRequestStatus(ctx, id, StatusPending, StatusDone)
	}
	s.publish(ctx, id)
	if wake {
		s.wakeSession(ctx, id)
	}
	if closed {
		s.releaseFollowers(ctx, id)
	}
}

func (s *Service) wakeSession(ctx context.Context, id string) {
	s.mu.RLock()
	w := s.wake
	s.mu.RUnlock()
	if w == nil {
		return
	}
	v, err := s.ViewFor(ctx, id, "")
	if err != nil {
		return
	}
	if err := w(ctx, v.SessionID, WakeText(v)); err != nil {
		log.Warn().Err(err).Str("request", id).Msg("accessreq: wake session failed")
	}
}

// WakeText is the message the requesting session receives: the outcome
// of every decided action, written by wick from the stored results.
func WakeText(v View) string {
	var b strings.Builder
	name := short(v.ID)
	if v.Key != "" {
		name = fmt.Sprintf("%s · key %q v%d", short(v.ID), v.Key, v.Version)
	}
	fmt.Fprintf(&b, "[access request %s] Update on the actions you asked for:\n", name)
	// A long card: one line per action that did not just run OK, and a
	// short result each, so the wake stays readable.
	long := len(v.Items) > 10
	resultLimit := wakeResultCharLimit
	if long {
		resultLimit = 200
		fmt.Fprintf(&b, "%d action(s): %s\n", len(v.Items), countsLine(v.Counts))
	}
	for _, it := range v.Items {
		if long && it.Status == ItemOK && it.Result == "" {
			continue
		}
		fmt.Fprintf(&b, "%d. %s.%s", it.Idx+1, it.ConnectorKey, it.OpKey)
		if it.Target != "" {
			fmt.Fprintf(&b, " (%s)", it.Target)
		}
		switch it.Status {
		case ItemOK:
			fmt.Fprintf(&b, " — approved %s, ran OK", modeLabel(it.Mode))
			if it.Result != "" {
				fmt.Fprintf(&b, "\n   result: %s", truncate(it.Result, resultLimit))
			}
		case ItemQueued:
			after := "the request it runs after"
			if v.AfterRef != nil {
				after = v.AfterRef.Name()
			}
			fmt.Fprintf(&b, " — approved %s, waiting for %s to finish OK", modeLabel(it.Mode), after)
		case ItemSkipped:
			fmt.Fprintf(&b, " — not run: %s", it.Error)
		case ItemError:
			fmt.Fprintf(&b, " — approved %s, FAILED: %s", modeLabel(it.Mode), it.Error)
		case ItemDenied:
			b.WriteString(" — denied")
			if it.Note != "" {
				fmt.Fprintf(&b, ": %q", it.Note)
			}
		case ItemRunning:
			b.WriteString(" — approved, still running")
		default:
			b.WriteString(" — still waiting for a decision")
		}
		b.WriteString("\n")
	}
	switch {
	case v.Status == StatusCancelled:
		b.WriteString("The request was cancelled.")
	case v.Status == StatusSuperseded:
		b.WriteString("A newer version replaced this request.")
	case v.Pending > 0:
		fmt.Fprintf(&b, "%d action(s) still pending; you will be told when they are decided. Do not re-run approved actions yourself.", v.Pending)
	default:
		b.WriteString("All actions are decided. Approved actions already ran: do not run them again.")
	}
	b.WriteString("\nWhen you tell the person, do not repeat the request id, who decided, the params or any config_override: the card already shows them.")
	return b.String()
}

func (s *Service) publish(ctx context.Context, id string) {
	s.mu.RLock()
	pubs := append([]Publisher(nil), s.pubs...)
	s.mu.RUnlock()
	if len(pubs) == 0 {
		return
	}
	req, items, err := s.store.request(ctx, id)
	if err != nil {
		return
	}
	v := s.view(ctx, req, items, "")
	origin := map[string]string{}
	for k, val := range v.Origin {
		origin[k] = val
	}
	changed := false
	for _, p := range pubs {
		o, err := p.Publish(ctx, v)
		if err != nil {
			log.Warn().Err(err).Str("request", id).Msg("accessreq: publish failed")
			continue
		}
		for k, val := range o {
			if origin[k] != val {
				origin[k] = val
				changed = true
			}
		}
	}
	if changed {
		b, _ := json.Marshal(origin)
		_ = s.store.setOrigin(ctx, id, string(b))
	}
}

// List returns recent requests (newest first) as the public card view.
func (s *Service) List(ctx context.Context, status string, limit int) ([]View, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	reqs, err := s.store.listRequests(ctx, status, limit)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(reqs))
	for i := range reqs {
		v, err := s.ViewFor(ctx, reqs[i].ID, "")
		if err == nil {
			out = append(out, v)
		}
	}
	return out, nil
}

// Check is the connector-side hook, asked only when an agent's own access
// refused an operation. It answers with who the call may run as instead
// (a standing grant's approver, or an auto_approve rule's owner), or an
// error when a deny rule matches. ("", "", nil) leaves the refusal as is.
func (s *Service) Check(ctx context.Context, a Action) (runAs, note string, err error) {
	ctx = WithSession(ctx, a.SessionID)
	if !s.Enabled(a.SessionID) {
		return "", "", nil
	}
	if a.AgentName == "" && a.AgentID != "" && s.dir != nil {
		a.AgentName = s.dir.AgentName(ctx, a.AgentID)
	}
	if a.AskedBy == nil {
		a.AskedBy = s.lastAsker(a.SessionID)
	}
	v := s.Evaluate(ctx, a)
	if v.Effect == EffectDeny {
		return "", "", fmt.Errorf("denied by access rule %q", v.Rule.Name)
	}
	scopes := map[string]string{ModeSession: a.SessionID, "agent": a.AgentID}
	grants, gerr := s.store.grants(ctx, a.ConnectorID, a.OpKey, scopes, s.now())
	// A standing grant never covers a call a "require" rule matches
	// (approved one call at a time) or one that names no clear target. A
	// call with a config override is covered only by a grant left for that
	// same override (the target key carries it), by someone who may still
	// configure the connector.
	if gerr == nil && v.Effect != EffectRequire && HasTarget(a.Params) {
		target := TargetKey(a.Params)
		ov := overrideOfAction(a)
		for _, g := range grants {
			if g.Target != target {
				continue
			}
			if ok, _ := s.cat.CanRun(ctx, g.ApproverID, a.ConnectorID, a.OpKey, ov); ok {
				return g.ApproverID, "grant " + g.ID, nil
			}
		}
	}
	if v.Effect == EffectAutoApprove {
		return v.Rule.OwnerID, "rule " + v.Rule.Name, nil
	}
	return "", "", nil
}

// ruleAlwaysAsks reports whether a stored rule carries always_ask.
func ruleAlwaysAsks(r *entity.AccessRule) bool {
	if r == nil {
		return false
	}
	d, err := ParseRule(r.Doc)
	return err == nil && d.AlwaysAsk
}

// ruleShowsCard reports whether an auto_approve rule asks for the card
// even when it approves a request in full.
func ruleShowsCard(r *entity.AccessRule) bool {
	if r == nil {
		return false
	}
	d, err := ParseRule(r.Doc)
	return err == nil && d.ShowCard
}

// ErrNeedsApproval marks a call an always_ask rule holds for a person.
var ErrNeedsApproval = errors.New("needs a person's approval")

// Gate is the connector-side hook for a call the agent's own access
// allows. Only always_ask rules speak here: a deny one refuses, a
// require one holds the call until a person approves that exact call on
// a card (wick_request_access; the approved run never comes back here).
// A grant left by an earlier card for the same operation on the same
// target (an hour, this session…) lets it through until it lapses.
func (s *Service) Gate(ctx context.Context, a Action) error {
	ctx = WithSession(ctx, a.SessionID)
	if !s.Enabled(a.SessionID) {
		return nil
	}
	if a.AgentName == "" && a.AgentID != "" && s.dir != nil {
		a.AgentName = s.dir.AgentName(ctx, a.AgentID)
	}
	if a.AskedBy == nil {
		a.AskedBy = s.lastAsker(a.SessionID)
	}
	v := s.evaluate(ctx, a, true)
	switch v.Effect {
	case EffectDeny:
		return fmt.Errorf("denied by access rule %q", v.Rule.Name)
	case EffectRequire:
		if s.store != nil && HasTarget(a.Params) {
			scopes := map[string]string{ModeSession: a.SessionID, "agent": a.AgentID}
			if grants, err := s.store.grants(ctx, a.ConnectorID, a.OpKey, scopes, s.now()); err == nil {
				target := TargetKey(a.Params)
				for _, g := range grants {
					if g.Target == target {
						return nil
					}
				}
			}
		}
		return fmt.Errorf("%w (access rule %q): do not retry it; file this exact call with wick_request_access (same tool_id and params, plus a reason) and end your turn — a person approves or rejects it on a card, and a rejection comes back with their note", ErrNeedsApproval, v.Rule.Name)
	}
	return nil
}

// Grants lists standing grants (all when scopeType is "").
func (s *Service) Grants(ctx context.Context, scopeType, scopeID string) ([]entity.AccessGrant, error) {
	return s.store.listGrants(ctx, scopeType, scopeID, s.now())
}

// RevokeGrant ends a standing grant. Its approver, the agent's owner or an
// admin may revoke it.
func (s *Service) RevokeGrant(ctx context.Context, id, by string) error {
	g, err := s.store.grant(ctx, id)
	if err != nil {
		return err
	}
	p, ok := Person{}, false
	if s.dir != nil {
		p, ok = s.dir.User(ctx, by)
	}
	allowed := by == g.ApproverID || (ok && p.IsAdmin)
	if !allowed && g.ScopeType == "agent" && s.dir != nil {
		allowed = s.dir.AgentOwner(ctx, g.ScopeID) == by
	}
	if !allowed && g.ScopeType == ModeSession {
		allowed = s.sessionOwner(g.ScopeID) == by
	}
	if !allowed {
		return errors.New("only the approver, the owner or an admin can revoke this grant")
	}
	return s.store.revokeGrant(ctx, id, by)
}

// ConnectorRemoved forgets a session connector that was removed: its
// grants in the session end and its pending actions are withdrawn, so a
// card can no longer approve them. The history stays.
func (s *Service) ConnectorRemoved(ctx context.Context, sessionID, connectorID, by string) error {
	if sessionID == "" || connectorID == "" {
		return nil
	}
	ctx = WithSession(ctx, sessionID)
	if by == "" {
		by = "connector removed"
	}
	if err := s.store.revokeConnectorGrants(ctx, sessionID, connectorID, by); err != nil {
		return err
	}
	items, err := s.store.pendingItemsFor(ctx, sessionID, connectorID)
	if err != nil {
		return err
	}
	touched := map[string]bool{}
	for _, it := range items {
		if ok, err := s.store.claimItem(ctx, it.ID, ItemDenied, "", "system", "the session connector was removed", s.now()); err == nil && ok {
			touched[it.RequestID] = true
		}
	}
	for id := range touched {
		s.afterChange(ctx, id, false)
	}
	return nil
}

// HoldsConnector reports whether a session connector still has actions
// waiting for an approver (or running) on it, so it must outlive an idle
// session: the person may take longer to click than the session's idle
// window. Unknown (a DB error) holds, to stay on the safe side.
func (s *Service) HoldsConnector(ctx context.Context, sessionID, connectorID string) bool {
	if sessionID == "" || connectorID == "" {
		return false
	}
	n, err := s.store.openItemsOn(ctx, sessionID, connectorID)
	return err != nil || n > 0
}

// RevokeSessionGrant ends a "this session" grant from the session's own
// Workspace panel: whoever may use the session may take it back (the web
// layer checked the session access).
func (s *Service) RevokeSessionGrant(ctx context.Context, sessionID, id, by string) error {
	g, err := s.store.grant(ctx, id)
	if err != nil {
		return err
	}
	if g.ScopeType != ModeSession || g.ScopeID != sessionID {
		return errors.New("this grant does not belong to this session")
	}
	return s.store.revokeGrant(ctx, id, by)
}

// ----- helpers -----

func stringify(params map[string]any) map[string]string {
	out := make(map[string]string, len(params))
	for k, v := range params {
		switch x := v.(type) {
		case string:
			out[k] = x
		case nil:
			out[k] = ""
		default:
			b, _ := json.Marshal(x)
			out[k] = string(b)
		}
	}
	return out
}

var secretKeyHints = []string{"token", "secret", "password", "passwd", "apikey", "api_key", "auth", "cookie", "credential", "private_key", "session_key"}

var secretValuePrefixes = []string{"xoxb-", "xoxp-", "xoxa-", "xapp-", "ghp_", "gho_", "github_pat_", "sk-", "Bearer ", "bearer ", "AKIA", "glpat-"}

func isSecretKey(k string) bool {
	k = strings.ToLower(k)
	for _, h := range secretKeyHints {
		if strings.Contains(k, h) {
			return true
		}
	}
	return false
}

func maskValue(k, v string) string {
	if strings.HasPrefix(v, "wick_enc_") {
		return v
	}
	if isSecretKey(k) && v != "" {
		return "••••••"
	}
	for _, p := range secretValuePrefixes {
		if strings.HasPrefix(v, p) {
			return p + "••••••"
		}
	}
	return v
}

func maskAny(k string, v any) any {
	switch x := v.(type) {
	case string:
		return maskValue(k, x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for kk, vv := range x {
			out[kk] = maskAny(kk, vv)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, vv := range x {
			out[i] = maskAny(k, vv)
		}
		return out
	}
	if isSecretKey(k) && v != nil {
		return "••••••"
	}
	return v
}

// maskParams lists the parameters for display with secrets masked.
func maskParams(params map[string]any) ([]Param, string) {
	masked, _ := maskAny("", params).(map[string]any)
	if masked == nil {
		masked = map[string]any{}
	}
	keys := make([]string, 0, len(masked))
	for k := range masked {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]Param, 0, len(keys))
	for _, k := range keys {
		var s string
		if str, ok := masked[k].(string); ok {
			s = str
		} else {
			b, _ := json.Marshal(masked[k])
			s = string(b)
		}
		p := Param{Name: k, Value: s}
		if len(s) > maxParamChars {
			p.Long = true
		}
		out = append(out, p)
	}
	b, _ := json.MarshalIndent(masked, "", "  ")
	return out, string(b)
}

// grantTargetKeys are the parameters that name WHAT an action touches.
// A standing grant is bound to their values: "this session" on
// update_page of page p1 does not cover page p2.
var grantTargetKeys = []string{
	"page_id", "database_id", "block_id", "parent_id",
	"channel", "channel_id", "conversation",
	"repo", "repository", "repo_slug", "project", "workspace", "branch", "branch_name",
	"app_code", "app_id", "appCode", "appId", "appid",
	"room_id", "ticket_id", "issue_id", "document_id", "sheet_id", "spreadsheet_id", "table_id", "file_id",
	"path", "url", "id", "email", "user_id",
}

// HasTarget reports whether an action names what it touches (one of the
// target parameters). One that does not ("resolve every room", a bulk
// filter) is only ever approved once.
func HasTarget(params map[string]string) bool {
	for _, k := range grantTargetKeys {
		if strings.TrimSpace(params[k]) != "" {
			return true
		}
	}
	return false
}

// TargetKey is the target signature of an action's parameters: the
// values of its target parameters in a fixed order, or, when it names
// none, a hash of all its parameters (exactly that action again).
func TargetKey(params map[string]string) string {
	var parts []string
	for _, k := range grantTargetKeys {
		if v, ok := params[k]; ok && strings.TrimSpace(v) != "" {
			parts = append(parts, k+"="+strings.TrimSpace(v))
		}
	}
	if len(parts) > 0 {
		// The config override an action runs with is part of what was
		// approved: a grant for mode=write covers mode=write only.
		if raw := params[ConfigOverrideParam]; raw != "" {
			b, _ := json.Marshal(overrideOf(map[string]any{ConfigOverrideParam: raw}))
			parts = append(parts, ConfigOverrideParam+"="+string(b))
		}
		return strings.Join(parts, "&")
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k + "\x00" + params[k] + "\x00"))
	}
	return "params:" + hex.EncodeToString(h.Sum(nil))[:32]
}

// targetKeys are tried in this order: WHERE the action lands first (the
// repository, branch, page, channel, app), then what it is called, so a
// pull request reads "repo_slug=… · source_branch=…" before its title.
var targetKeys = []string{
	"workspace", "project_key", "repo", "repository", "repo_slug", "project", "project_id",
	"branch", "branch_name", "source_branch", "destination_branch", "target_branch", "ref",
	"page_id", "database_id", "channel", "channel_id", "app_code", "app_id", "room_id", "ticket_id",
	"path", "url", "id", "email", "title", "name", "query",
}

// targetSummaryParts is how many target parameters the summary shows.
const targetSummaryParts = 4

// targetSummary is a short line saying what the action touches, built
// from its real parameters (never from the agent's description).
func targetSummary(params map[string]any) string {
	masked, _ := maskAny("", params).(map[string]any)
	var parts []string
	for _, k := range targetKeys {
		v, ok := masked[k]
		if !ok || v == nil {
			continue
		}
		s, isStr := v.(string)
		if !isStr {
			b, _ := json.Marshal(v)
			s = string(b)
		}
		if s == "" {
			continue
		}
		parts = append(parts, k+"="+truncate(s, 60))
		if len(parts) == targetSummaryParts {
			break
		}
	}
	if len(parts) == 0 {
		keys := make([]string, 0, len(masked))
		for k := range masked {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s, isStr := masked[k].(string)
			if !isStr {
				continue
			}
			parts = append(parts, k+"="+truncate(s, 60))
			if len(parts) == 2 {
				break
			}
		}
	}
	return strings.Join(parts, " · ")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func contains(list []string, x string) bool {
	for _, v := range list {
		if v == x {
			return true
		}
	}
	return false
}

func labelOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func approverNames(ps []Person) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		n := p.Name
		if n == "" {
			n = p.ID
		}
		out = append(out, n)
	}
	return out
}

func whoCan(names []string) string {
	if len(names) == 0 {
		return " Nobody can approve it right now: ask an admin to give an approver access."
	}
	return " Who can: " + strings.Join(names, ", ") + "."
}

func modeLabel(m string) string {
	switch m {
	case ModeOnce:
		return "once"
	case ModeHour:
		return "for an hour"
	case Mode8h:
		return "for 8 hours"
	case Mode24h:
		return "for 24 hours"
	case ModeSession:
		return "for this session"
	case ModeAlways:
		return "always"
	}
	return m
}

// ModeLabel is the human label of a mode.
func ModeLabel(m string) string {
	switch m {
	case ModeOnce:
		return "Once"
	case ModeHour:
		return "1 hour"
	case Mode8h:
		return "8 hours"
	case Mode24h:
		return "24 hours"
	case ModeSession:
		return "This session"
	case ModeAlways:
		return "Always"
	case ModeDeny:
		return "Deny"
	}
	return m
}

func decidedText(it ItemView) string {
	at := ""
	if it.DecidedAt != nil {
		at = " at " + it.DecidedAt.Format("15:04")
	}
	switch it.Status {
	case ItemDenied:
		return fmt.Sprintf("Denied by %s%s.", it.DecidedBy, at)
	case ItemRunning:
		return fmt.Sprintf("Approved %s by %s%s, running now.", modeLabel(it.Mode), it.DecidedBy, at)
	case ItemOK:
		return fmt.Sprintf("Approved %s by %s%s. Result: OK.", modeLabel(it.Mode), it.DecidedBy, at)
	case ItemError:
		return fmt.Sprintf("Approved %s by %s%s. Result: error.", modeLabel(it.Mode), it.DecidedBy, at)
	case ItemQueued:
		return fmt.Sprintf("Approved %s by %s%s, waiting for the request it runs after.", modeLabel(it.Mode), it.DecidedBy, at)
	case ItemSkipped:
		return "Not run: " + it.Error
	}
	return "Already decided."
}

// countsLine is "3 ok · 1 failed · 2 waiting" in a fixed order.
func countsLine(c map[string]int) string {
	order := []struct{ st, label string }{
		{ItemOK, "ok"}, {ItemError, "failed"}, {ItemSkipped, "skipped"}, {ItemDenied, "denied"},
		{ItemRunning, "running"}, {ItemQueued, "queued"}, {ItemPending, "waiting"},
	}
	var parts []string
	for _, o := range order {
		if n := c[o.st]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, o.label))
		}
	}
	return strings.Join(parts, " · ")
}

// CountsLine is countsLine for channels.
func CountsLine(c map[string]int) string { return countsLine(c) }

// ReasonNeedsValues: an approval came without the values the approver
// must type for the action's Fill parameters.
const ReasonNeedsValues = "needs_values"

// maxFillKeys bounds how many values one action may ask the approver for.
const maxFillKeys = 5

// cleanFill validates an action's Fill list: plain parameter names, no
// duplicates, at most maxFillKeys.
func cleanFill(in []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, k := range in {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		if strings.ContainsAny(k, ", \t\n") {
			return nil, fmt.Errorf("fill %q is not a plain parameter name", k)
		}
		seen[k] = true
		out = append(out, k)
	}
	if len(out) > maxFillKeys {
		return nil, fmt.Errorf("fill asks for %d values; at most %d", len(out), maxFillKeys)
	}
	return out, nil
}

// fillKeys reads an item's Fill parameters.
func fillKeys(it entity.AccessRequestItem) []string {
	if strings.TrimSpace(it.FillKeys) == "" {
		return nil
	}
	return strings.Split(it.FillKeys, ",")
}

// missingFill lists the Fill parameters a decision did not give a value.
func missingFill(keys []string, values map[string]string) []string {
	var out []string
	for _, k := range keys {
		if strings.TrimSpace(values[k]) == "" {
			out = append(out, k)
		}
	}
	return out
}

// pickFill keeps only the values for the item's Fill parameters.
func pickFill(keys []string, values map[string]string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = strings.TrimSpace(values[k])
	}
	return out
}
