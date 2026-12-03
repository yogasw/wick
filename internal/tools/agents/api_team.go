package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/yogasw/wick/internal/agents/project"
	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/skillsync"
	"github.com/yogasw/wick/internal/agents/store"
	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/agents/teamlink"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/pkg/tool"
)

// globalTeam backs the Agents app (/team). nil = the app is off and
// every /api/team/agents route answers 503.
var globalTeam *team.Service

// SetTeam wires the Agents-app store.
func SetTeam(s *team.Service) {
	globalTeam = s
	if s != nil {
		s.SetShareBlock(shareBlockOf)
		s.SetChangeHook(agentChangeHook)
		startTeamJobs()
	}
}

/* ── DTOs ────────────────────────────────────────────────────────────────── */

// TeamAgentItem is one agent as the Agents app renders it. The persona text
// (name … preset) is read from the agent's project at response time, never
// stored on the row, so it can never disagree with the project settings.
type TeamAgentItem struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	// Kind is "" for a local agent, "a2a-remote" for a remote one; Remote
	// carries the remote's settings then (never its secret).
	Kind   string           `json:"kind"`
	Remote *RemoteAgentInfo `json:"remote,omitempty"`
	// SlackRemote carries a Slack remote agent's settings (kind
	// "slack-remote"); never a token.
	SlackRemote          *SlackRemoteInfo      `json:"slack_remote,omitempty"`
	IsCaptain            bool                  `json:"is_captain"`
	ProjectID            string                `json:"project_id"`
	Name                 string                `json:"name"`
	Icon                 string                `json:"icon"`
	Tagline              string                `json:"tagline"`
	Description          string                `json:"description"`
	SystemPrompt         string                `json:"system_prompt"`
	Provider             string                `json:"provider"`
	Model                string                `json:"model"`
	Effort               string                `json:"effort,omitempty"`
	Preset               string                `json:"preset"`
	Features             team.Features         `json:"features"`
	Avatar               team.Avatar           `json:"avatar"`
	AllowedConnectors    []team.ConnectorGrant `json:"allowed_connectors"`
	IncludeNewConnectors bool                  `json:"include_new_connectors"`
	// AccessMode is team.AccessChoose or team.AccessOwner ("Same as me").
	AccessMode string `json:"access_mode"`
	// AllowedNativeTools, BashRules and DisabledSkills are the Tools &
	// features and Skills tabs (team/tools.go). NativeToolsEnforced is
	// false when the agent's provider cannot be held to them.
	AllowedNativeTools  []string        `json:"allowed_native_tools"`
	BashRules           []team.BashRule `json:"bash_rules"`
	DisabledSkills      []string        `json:"disabled_skills"`
	NativeToolsEnforced bool            `json:"native_tools_enforced"`
	// RunAs is team.RunAsCaller or team.RunAsOwner: whose access a turn
	// runs with (see team.SpawnIdentity).
	RunAs    string `json:"run_as"`
	Disabled bool   `json:"disabled"`
	// MentionFrom, MentionAllow and MaxHops are the Mention tab: who may
	// hand the agent a turn and its agent-to-agent turn cap (effective
	// value, default applied). See teamlink/policy.go.
	MentionFrom  string   `json:"mention_from"`
	MentionAllow []string `json:"mention_allow"`
	MaxHops      int      `json:"max_hops"`
	// ReachAllow: agents that may message any session of this agent with
	// chat= (entity.AgentPersona.ReachAllow).
	ReachAllow []string `json:"reach_allow"`
	// UseGlobalPrompt is stored but no longer read (every Team spawn
	// carries system_prompt); kept for API compatibility.
	UseGlobalPrompt bool `json:"use_global_prompt"`
	// OwnProject: the agent's project is its own (Team tag), so
	// ShowInProjects applies; a project it was pointed at always shows.
	OwnProject bool `json:"own_project"`
	// ShowInProjects: the project is listed in the sidebar's Projects
	// too (project.ShowsInProjects).
	ShowInProjects bool `json:"show_in_projects"`
	// AllowProviderSwitch is the effective value (default applied).
	AllowProviderSwitch bool `json:"allow_provider_switch"`
	// ForceDefaultProvider: every chat is held to the default provider
	// (team.SessionPolicy.ForceDefaultProvider).
	ForceDefaultProvider bool `json:"force_default_provider"`
	// ChannelShowTeammates is the effective value (default on).
	ChannelShowTeammates bool `json:"channel_show_teammates"`
	// ChannelHideInterim is the effective value (default on).
	ChannelHideInterim bool `json:"channel_hide_interim"`
	// StopAfterTeamTask is the effective value (default on).
	StopAfterTeamTask bool                   `json:"stop_after_team_task"`
	SuggestedPrompts  []team.SuggestedPrompt `json:"suggested_prompts"`
	// ManageAgents is the effective "Manage other agents" permission
	// (on for the Captain unless switched off); CaptainCan is what the
	// Captain may do to this agent. See team.ManagesAgents.
	ManageAgents bool            `json:"manage_agents"`
	CaptainCan   team.CaptainCan `json:"captain_can"`
	// CaptainPolicy is the Captain's auto-approve rule (read on the
	// Captain only). See team.CaptainPolicy.
	CaptainPolicy team.CaptainPolicy `json:"captain_policy"`
	// AdminAccess is off, admin or full_host (team.AdminAccessOff…):
	// what the agent may do on the host when a wick admin asks.
	AdminAccess   string     `json:"admin_access"`
	MainSessionID string     `json:"main_session_id"`
	LastActive    *time.Time `json:"last_active"`
	// LastAnyActive is the newest LastActive of all the agent's chats with
	// the owner, main and side chats alike: the roster's dozing reads it,
	// so work in a side chat keeps the agent awake. LastActive (order,
	// time, preview) stays the main chat's.
	LastAnyActive *time.Time `json:"last_any_active,omitempty"`
	LastPreview   string     `json:"last_preview"`
	// LastSilent is true when LastPreview is a [silent] reply, shown
	// dimmed; the marker itself is stripped.
	LastSilent bool   `json:"last_silent,omitempty"`
	Status     string `json:"status"`
	// Unread is true when the main session moved after the owner last
	// opened the chat (POST /api/team/agents/{id}/read).
	Unread bool `json:"unread"`
	// UnreadCount is how many replies Unread stands for; a reply to
	// another agent that was handed back to it is not one (see
	// team.UnreadCount).
	UnreadCount int `json:"unread_count,omitempty"`
	// NeedsAttention is true while the main session waits on the owner:
	// an ask_user question or a tool approval.
	NeedsAttention bool `json:"needs_attention"`
	// CurrentAction names the tool the main session's running turn is
	// waiting on ("Bash", "query_range"); "" when idle, thinking or
	// writing.
	CurrentAction string `json:"current_action"`
	// ToolError is true while the running turn's newest tool failed and
	// no other has started: the avatar's short error pose.
	ToolError bool `json:"tool_error,omitempty"`
	// AttentionPreview is the short line of what NeedsAttention waits on
	// ("Butuh input: …", "Bash — butuh approval"); also LastPreview then.
	AttentionPreview string `json:"attention_preview,omitempty"`
	// SubagentsWorking holds the handles of the background sub-agents any
	// of the viewer's chats with the agent (main or side) delegated to
	// that are still queued or running, so the
	// card can show work carrying on after the agent's own turn ended.
	// Status is left alone: it stays the agent's own turn state.
	SubagentsWorking []string `json:"subagents_working,omitempty"`
	// SubagentsSession is the side chat those sub-agents run from, so the
	// card opens it rather than the main chat; the most recently active
	// one when several do. Empty when the main chat has sub-agents working.
	SubagentsSession string `json:"subagents_session,omitempty"`
	// SubagentsActive is that chat's last activity, the time its row shows.
	SubagentsActive *time.Time `json:"subagents_active,omitempty"`
	// TeamWaiting holds the handles of the teammates the main chat's open
	// Team tasks (team_message / @mention) wait on: "waiting on N
	// teammates". Status is left alone, as with SubagentsWorking.
	TeamWaiting []string `json:"team_waiting,omitempty"`
	// ReplyingTo names who the agent works on a Team task for ("replying
	// to Captain"), in any of its chats; "" when it works on none.
	ReplyingTo string `json:"replying_to,omitempty"`
	// ReplyingSession is the chat that Team task runs in ("" = its main
	// chat or unknown): a click on a "replying to …" row opens it.
	ReplyingSession string `json:"replying_session,omitempty"`
	// WorkingSessions are the agent's other chats (not its main chat) that
	// run a turn now — a Team task Captain sent, a chat the person opened
	// — oldest turn first; nil when none. LastSession is the newest of
	// them that finished within the hour ("Last: …").
	WorkingSessions []TeamWorkingSession `json:"working_sessions,omitempty"`
	LastSession     *TeamWorkingSession  `json:"last_session,omitempty"`
	// TeamAsks is the question an open Team task of the agent waits on its
	// sender for ("Asks Captain: …"); nil when there is none.
	TeamAsks *TeamAsk `json:"team_asks,omitempty"`
	// SharedWith counts everything else on the same project — other
	// agents of any owner and non-agent web/channel conversations — so
	// the editor can warn that a persona edit changes them too.
	SharedWith int `json:"shared_with"`
	// ShareCount is how many people the owner shared this agent with by
	// hand (team.Store.ShareCounts): the header's "Shared with N". 0 on a
	// recipient's row.
	ShareCount int `json:"share_count,omitempty"`
	// Role is "" for the caller's own agent and RoleViewer for one another
	// owner shared with them (chat only); SharedBy/SharedByID name that
	// owner then.
	Role       string `json:"role,omitempty"`
	SharedBy   string `json:"shared_by,omitempty"`
	SharedByID string `json:"shared_by_id,omitempty"`
}

// TeamAgentSessionItem is one conversation of an agent.
type TeamAgentSessionItem struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	LastActive *time.Time `json:"last_active"`
	AgentMain  bool       `json:"agent_main"`
	Status     string     `json:"status"`
	// Lifecycle is the pool's state of the chat's process ("working",
	// "idle", …), "" when none is alive — the badge the project list shows.
	Lifecycle string `json:"lifecycle"`
	// Participants counts the people who have spoken in the chat
	// (session.Meta.PeopleCount); >1 draws the shared-people marker.
	Participants int `json:"participants,omitempty"`
	// OwnerUserID/OwnerName are the person the chat belongs to; Mine is
	// true when that is the caller.
	OwnerUserID string `json:"owner_user_id"`
	OwnerName   string `json:"owner_name"`
	Mine        bool   `json:"mine"`
	// TicketID/TicketProjectID/TicketProjectName name the ticket the chat
	// works on (a Captain chat started from Team › Tickets), "" when none:
	// the drawer's 🎫 / 📁 chip.
	TicketID          string `json:"ticket_id,omitempty"`
	TicketProjectID   string `json:"ticket_project_id,omitempty"`
	TicketProjectName string `json:"ticket_project_name,omitempty"`
}

// teamAgentSessionsAll is GET /api/team/agents/{id}/sessions?scope=all:
// Shared says whether the drawer offers You | All (the agent is shared —
// owner side: with anyone, recipient side: always).
type teamAgentSessionsAll struct {
	Shared   bool                   `json:"shared"`
	Sessions []TeamAgentSessionItem `json:"sessions"`
}

// teamAgentConnectorItem is one row of the access checklist. Names and op
// declarations only — never a config value.
type teamAgentConnectorItem struct {
	ID          string                 `json:"id"`
	Key         string                 `json:"key"`
	Label       string                 `json:"label"`
	Description string                 `json:"description"`
	Accounts    []teamAgentAccountItem `json:"accounts"`
	Ops         []teamAgentConnectorOp `json:"ops"`
	// Tier is the Access list the entry belongs to: "platform", "system"
	// or "" (Connectors). See team.TierOf.
	Tier string `json:"tier"`
	// Tool marks a wick MCP tool entry (id "tool:<name>"): on/off only.
	Tool bool `json:"tool,omitempty"`
}

type teamAgentAccountItem struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type teamAgentConnectorOp struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Destructive bool   `json:"destructive"`
}

// teamAgentWriteReq is the POST body and, with every field optional, the
// PATCH body. Pointers tell "absent" apart from "set to empty".
type teamAgentWriteReq struct {
	Handle       *string `json:"handle"`
	Name         *string `json:"name"`
	Icon         *string `json:"icon"`
	Tagline      *string `json:"tagline"`
	Description  *string `json:"description"`
	SystemPrompt *string `json:"system_prompt"`
	Provider     *string `json:"provider"`
	Model        *string `json:"model"`
	// Effort is the default reasoning effort on the agent's provider +
	// model; nil keeps it while the pair stays and drops it when it changes.
	Effort *string `json:"effort"`
	// Preset is read on create only, for the new project's defaults (a
	// duplicated agent keeps its original's preset).
	Preset               *string                 `json:"preset"`
	ProjectID            *string                 `json:"project_id"`
	Avatar               *team.Avatar            `json:"avatar"`
	Features             *team.Features          `json:"features"`
	AllowedConnectors    *[]team.ConnectorGrant  `json:"allowed_connectors"`
	IncludeNewConnectors *bool                   `json:"include_new_connectors"`
	AccessMode           *string                 `json:"access_mode"`
	AllowedNativeTools   *[]string               `json:"allowed_native_tools"`
	BashRules            *[]team.BashRule        `json:"bash_rules"`
	SuggestedPrompts     *[]team.SuggestedPrompt `json:"suggested_prompts"`
	DisabledSkills       *[]string               `json:"disabled_skills"`
	RunAs                *string                 `json:"run_as"`
	Disabled             *bool                   `json:"disabled"`
	AllowProviderSwitch  *bool                   `json:"allow_provider_switch"`
	ForceDefaultProvider *bool                   `json:"force_default_provider"`
	ChannelShowTeammates *bool                   `json:"channel_show_teammates"`
	ChannelHideInterim   *bool                   `json:"channel_hide_interim"`
	StopAfterTeamTask    *bool                   `json:"stop_after_team_task"`
	IsCaptain            *bool                   `json:"is_captain"`
	UseGlobalPrompt      *bool                   `json:"use_global_prompt"`
	MentionFrom          *string                 `json:"mention_from"`
	MentionAllow         *[]string               `json:"mention_allow"`
	ReachAllow           *[]string               `json:"reach_allow"`
	MaxHops              *int                    `json:"max_hops"`
	ManageAgents         *bool                   `json:"manage_agents"`
	CaptainCan           *team.CaptainCan        `json:"captain_can"`
	CaptainPolicy        *team.CaptainPolicy     `json:"captain_policy"`
	// AdminAccess is off, admin or full_host; only a wick admin, acting
	// as a person (not from an agent session), may change it.
	AdminAccess *string `json:"admin_access"`
	// ShowInProjects keeps the agent's own project in the sidebar's
	// Projects list as well (project.VisibleTag). Nil leaves it as is;
	// on create, nil means hidden.
	ShowInProjects *bool `json:"show_in_projects"`
	// Convert (create only, with ProjectID) turns an ordinary project
	// into this agent's own: the project gets the Team tag, so it leaves
	// the sidebar and lives on in the Team app. See checkConvertProject.
	Convert bool `json:"convert"`
}

// defaultAgentSystemAddon is saved for a new agent created with an empty
// system prompt, so its persona is never blank.
const defaultAgentSystemAddon = "Help the user with tasks in your area. Be concise and say when something is outside your access."

/* ── helpers ─────────────────────────────────────────────────────────────── */

func teamReady(c *tool.Ctx) bool {
	if notReady(c) {
		return false
	}
	if globalTeam == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "agents app is not enabled"})
		return false
	}
	if actorID(c) == "" {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "sign in to use agents"})
		return false
	}
	return true
}

// loadOwnTeamAgent fetches {id} and confirms the caller owns it. Someone
// else's agent answers 404, not 403, so ids are not probeable; an agent
// shared with the caller answers 403, since they know it exists and may
// only chat with it (loadChatTeamAgent).
func loadOwnTeamAgent(c *tool.Ctx) (entity.AgentPersona, bool) {
	p, err := globalTeam.Get(c.Context(), c.PathValue("id"))
	if err != nil || p.OwnerUserID != actorID(c) {
		if err != nil && !errors.Is(err, team.ErrNotFound) {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return p, false
		}
		if err == nil {
			if _, ok := sharedWithCaller(c, p); ok {
				c.JSON(http.StatusForbidden, map[string]string{"error": "this agent is shared with you to chat only; its owner manages it"})
				return p, false
			}
		}
		c.JSON(http.StatusNotFound, map[string]string{"error": "agent not found"})
		return p, false
	}
	return p, true
}

func decodeTeamAgentReq(c *tool.Ctx) (teamAgentWriteReq, bool) {
	var req teamAgentWriteReq
	if err := json.NewDecoder(io.LimitReader(c.R.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return req, false
	}
	return req, true
}

// ownerCatalog is the caller's own connector reach — the same set wick_list
// shows them — with any agent scope stripped from ctx, since the checklist
// is what an agent is narrowed FROM. Every route here acts on the caller's
// own agents, so the caller is the owner.
//
// Read once per request: a PATCH validates grants, migrates switches and
// labels the access diff off the same catalog, and each read is a handful
// of queries to the database.
func ownerCatalog(c *tool.Ctx) ([]connectors.CatalogEntry, error) {
	if m, ok := c.Context().Value(ownerCatalogKey{}).(*ownerCatalogMemo); ok {
		return m.cat, m.err
	}
	u := login.GetUser(c.Context())
	isAdmin := u != nil && u.IsAdmin()
	ctx := connectors.WithoutAgentScope(c.Context())
	m := &ownerCatalogMemo{}
	m.cat, m.err = readAgentCatalog(ctx, actorID(c), login.GetUserTagIDs(c.Context()), isAdmin)
	c.R = c.R.WithContext(context.WithValue(c.Context(), ownerCatalogKey{}, m))
	return m.cat, m.err
}

// readAgentCatalog is the catalog read behind ownerCatalog; tests swap it
// to count reads or serve a fixed catalog.
var readAgentCatalog = func(ctx context.Context, userID string, tagIDs []string, isAdmin bool) ([]connectors.CatalogEntry, error) {
	if globalConnectors == nil {
		return nil, nil
	}
	return globalConnectors.AgentCatalog(ctx, userID, tagIDs, isAdmin)
}

// ownerCatalogKey holds the request's ownerCatalogMemo on its context.
type ownerCatalogKey struct{}

type ownerCatalogMemo struct {
	cat []connectors.CatalogEntry
	err error
}

// ownerReach is ownerCatalog indexed for team.MigrateFeatures; nil when
// the catalog cannot be read, which leaves the old switches as they are.
func ownerReach(c *tool.Ctx) team.Reach {
	cat, err := ownerCatalog(c)
	if err != nil {
		return nil
	}
	return team.ReachOf(cat)
}

// migrateTeamAccess rewrites p's old Notes/Tickets/Source/Sub-agents/
// Schedule switches into off grants (team.MigrateFeatures). Reports
// whether p changed; the caller saves.
func migrateTeamAccess(p *entity.AgentPersona, reach team.Reach) bool {
	f, gs, changed := team.MigrateFeatures(team.DecodeFeatures(p.Features), team.DecodeGrants(p.AllowedConnectors), reach)
	if changed {
		p.Features = team.EncodeFeatures(f)
		p.AllowedConnectors = team.EncodeGrants(gs)
	}
	return changed
}

// teamToolLabels names the PlatformTools entries in the Access tab.
var teamToolLabels = map[string][2]string{
	"wick_schedule_message":  {"Schedule", "Schedule a message into this conversation later."},
	"todo":                   {"Todo list", "Keep a step-by-step plan for the current task."},
	"ask_user":               {"Ask the user", "Pause and ask the person a question."},
	"wick_set_title":         {"Session title", "Rename the conversation."},
	"wick_session_info":      {"Session info", "Read details of this conversation."},
	"wick_context":           {"Context usage", "See how full the context window is."},
	"wick_usage":             {"Usage", "Read token and cost usage."},
	"wick_compact":           {"Compact", "Summarise the conversation to free context."},
	"wick_cli_token":         {"CLI token", "Mint a token for the wick CLI."},
	"wick_session_workspace": {"Session workspace", "Add throwaway connectors for this conversation."},
	"wick_slack_listen":      {"Slack listen", "Listen to a Slack thread and answer replies without a mention, or stop."},
	"wick_session_link":      {"Linked sessions", "See and read the other sessions working on the same matter, and link new ones."},
	"wick_session_model":     {"Session model", "Pin this conversation to a provider and model over the agent's default, or clear the pin."},
	"wick_request_access":    {"Request access", "Ask a person to approve connector actions this agent cannot run on its own; they run with the approver's access."},
}

// validateGrants rejects a checklist the owner could not have ticked: an
// entry this build cannot interpret, or a connector, account or picked op
// outside the owner's catalog. Writes the 400/500 itself; false = stop.
func validateGrants(c *tool.Ctx, gs []team.ConnectorGrant) bool {
	cat, err := ownerCatalog(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return false
	}
	if err := team.CheckGrants(gs, team.CatalogOf(cat)); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

// validRunAs reads req.RunAs: the stored value (unchanged when absent),
// or a 400 for anything but caller / owner. false = stop.
func validRunAs(c *tool.Ctx, v *string, current string) (string, bool) {
	if v == nil {
		return team.NormalizeRunAs(current), true
	}
	switch *v {
	case team.RunAsCaller, team.RunAsOwner:
		return *v, true
	}
	c.JSON(http.StatusBadRequest, map[string]string{"error": "run_as must be caller or owner"})
	return "", false
}

// validAdminAccess reads req.AdminAccess: the stored value (unchanged
// when absent), or the new level. Changing it needs a wick admin acting
// as themselves: a non-admin gets 403, and so does a call carrying an
// agent scope, so no agent can raise its own (or a teammate's) level.
// false = stop.
func validAdminAccess(c *tool.Ctx, v *string, current string) (string, bool) {
	cur := team.NormalizeAdminAccess(current)
	if v == nil {
		return cur, true
	}
	next := strings.TrimSpace(*v)
	if !team.ValidAdminAccess(next) {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "admin_access must be off, admin or full_host"})
		return "", false
	}
	if next == cur {
		return cur, true
	}
	if !canSetAdminAccess(c) {
		c.JSON(http.StatusForbidden, map[string]string{"error": "only a wick admin can change admin access"})
		return "", false
	}
	return next, true
}

// canSetAdminAccess: the caller is a wick admin and the request does not
// come from inside an agent session.
var canSetAdminAccess = func(c *tool.Ctx) bool {
	if connectors.AgentScopeFrom(c.Context()) != nil {
		return false
	}
	u := login.GetUser(c.Context())
	return u != nil && u.IsAdmin()
}

// validAccessMode reads req.AccessMode: the stored value (unchanged when
// absent), or a 400 for anything but choose / owner. false = stop.
func validAccessMode(c *tool.Ctx, v *string, current string) (string, bool) {
	if v == nil {
		return team.NormalizeAccessMode(current), true
	}
	switch *v {
	case team.AccessChoose, team.AccessOwner, team.AccessRoles:
		return *v, true
	}
	c.JSON(http.StatusBadRequest, map[string]string{"error": "access_mode must be choose, owner or roles"})
	return "", false
}

// applyMentionSettings writes the Mention tab fields of req onto p. The
// allow list may only name other agents of p's owner. false = a 400 was
// written.
func applyMentionSettings(c *tool.Ctx, p *entity.AgentPersona, req teamAgentWriteReq) bool {
	if req.MentionFrom != nil {
		v := strings.ToLower(strings.TrimSpace(*req.MentionFrom))
		if !teamlink.ValidMentionFrom(v) {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "mention_from must be all, captain, list or off"})
			return false
		}
		p.MentionFrom = v
	}
	if req.MaxHops != nil {
		if n := *req.MaxHops; n < 1 || n > teamlink.MaxHopsCeiling {
			c.JSON(http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("max_hops must be 1–%d", teamlink.MaxHopsCeiling)})
			return false
		}
		p.MaxHops = *req.MaxHops
	}
	if req.MentionAllow != nil {
		own, err := globalTeam.List(c.Context(), p.OwnerUserID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return false
		}
		ids, err := teamAllowList("mention_allow", *req.MentionAllow, own, p.ID)
		if err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return false
		}
		p.MentionAllow = encodeIDList(ids)
	}
	if req.ReachAllow != nil {
		own, err := globalTeam.List(c.Context(), p.OwnerUserID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return false
		}
		ids, err := teamAllowList("reach_allow", *req.ReachAllow, own, p.ID)
		if err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return false
		}
		p.ReachAllow = encodeIDList(ids)
	}
	return true
}

// teamAllowList dedupes ids and checks each names an agent in own other
// than self.
func teamAllowList(field string, ids []string, own []entity.AgentPersona, self string) ([]string, error) {
	known := make(map[string]bool, len(own))
	for _, a := range own {
		known[a.ID] = true
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		if id == self || !known[id] {
			return nil, fmt.Errorf("%s: %q is not another agent of yours", field, id)
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, nil
}

// nonNilIDs keeps a JSON list a list.
func nonNilIDs(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

// validTagline trims a tagline from the request; nil keeps current.
// Writes the 400; false = stop.
func validTagline(c *tool.Ctx, v *string, current string) (string, bool) {
	if v == nil {
		return current, true
	}
	t, err := team.NormalizeTagline(*v)
	if err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return "", false
	}
	return t, true
}

// teamAgentSaveStatus maps a row-level error to an HTTP status.
func teamAgentSaveStatus(err error) int {
	switch {
	case errors.Is(err, team.ErrHandleTaken):
		return http.StatusConflict
	case errors.Is(err, team.ErrNotFound):
		return http.StatusNotFound
	case strings.HasPrefix(err.Error(), "handle "):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// agentSessions returns the owner's sessions of one agent, newest first.
func agentSessions(ownerID, agentID string) []session.Session {
	var out []session.Session
	for _, s := range globalMgr.Registry().Sessions() {
		// A group's backing session answers for the group, not as one of
		// the agent's own chats.
		if s.Meta.AgentID == agentID && s.Meta.UserID == ownerID && s.Meta.GroupSessionID == "" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Meta.LastActive.After(out[j].Meta.LastActive) })
	return out
}

// agentChatIndex groups every agent chat by viewKey(agent, person) in one
// pass over the registry, each list ordered as agentSessions orders it.
func agentChatIndex() map[string][]session.Session {
	if globalMgr == nil {
		return nil
	}
	idx := map[string][]session.Session{}
	for _, s := range globalMgr.Registry().Sessions() {
		if s.Meta.AgentID == "" || s.Meta.GroupSessionID != "" {
			continue
		}
		k := viewKey(s.Meta.AgentID, s.Meta.UserID)
		idx[k] = append(idx[k], s)
	}
	for _, list := range idx {
		sort.Slice(list, func(i, j int) bool { return list[i].Meta.LastActive.After(list[j].Meta.LastActive) })
	}
	return idx
}

// sessionsOf is agentSessions answered from the response's index.
func (l teamLive) sessionsOf(ownerID, agentID string) []session.Session {
	if l.chats == nil {
		return agentSessions(ownerID, agentID)
	}
	return l.chats[viewKey(agentID, ownerID)]
}

// mainSessionOf returns the agent's main conversation, if it has one.
func mainSessionOf(ownerID, agentID string) (session.Session, bool) {
	return mainSessionIn(agentSessions(ownerID, agentID))
}

// mainSessionIn picks the main conversation out of one agent's sessions.
func mainSessionIn(sessions []session.Session) (session.Session, bool) {
	for _, s := range sessions {
		if s.Meta.AgentMain {
			return s, true
		}
	}
	return session.Session{}, false
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// teamLive is the in-memory turn state of every session, read once per
// response so a roster of N agents costs one pool snapshot rather than N.
type teamLive struct {
	actions    map[string]string   // session id → CurrentAction
	failed     map[string]bool     // session id → team.ToolFailed
	lifecycles map[string]string   // session id → pool lifecycle
	approvals  map[string]string   // session id → tool of a pending approval
	subagents  map[string][]string // parent session id → live background sub-agent handles
	// Open Team tasks (team_message / @mention): the teammates each
	// session waits on, and per teammate and viewer (viewKey) who it is
	// replying to or what it asks its sender (addTeamTasks). Keyed by the
	// person whose chat sent the task, so a shared agent's recipient
	// never reads its owner's tasks, and "you" is always the viewer.
	teamWaiting map[string][]string
	replyingTo  map[string]string
	// replyingChat is the teammate chat that replyingTo's task runs in
	// (same key), so the row opens it even before its turn is seen
	// running (queued, starting, between two turns of the task).
	replyingChat map[string]string
	teamAsks     map[string]TeamAsk
	// teamSettled is each teammate's newest answered or declined Team
	// task per viewer, sender already named ("Replied to Captain: …").
	teamSettled map[string]teamSettled
	// taskChats names, per teammate chat a working Team task runs in, who
	// sent it ("Captain", "you"); since is when each running session's
	// turn was first seen (noteTurns).
	taskChats map[string]string
	since     map[string]time.Time
	// chats is every agent chat grouped by viewKey(agent, person), newest
	// first, built in one registry pass per response. Without it each row
	// of the roster scanned every session again, which on a host with many
	// sessions made the Team sidebar one of the busiest things on the CPU.
	// nil (tests, a zero teamLive) falls back to agentSessions.
	chats map[string][]session.Session
}

// viewKey keys the teammate-side Team task state: the teammate and the
// person whose chat sent the task.
func viewKey(agentID, userID string) string { return agentID + "\x00" + userID }

// teamTaskNames resolves what the roster says about a Team task's
// sender: the sending agent's name (read once per agent) and the person
// whose chat sent it (the viewer).
type teamTaskNames struct {
	name   func(agentID string) string
	viewer func(sessionID string) string
	names  map[string]string
}

// sender names who a task came from to its viewer: "you" for their own
// @mention, else the sending agent ("a teammate" when it cannot be read).
func (n *teamTaskNames) sender(origin, fromAgentID string) string {
	if origin == teamlink.OriginUser {
		return "you"
	}
	if n.names == nil {
		n.names = map[string]string{}
	}
	name, ok := n.names[fromAgentID]
	if !ok {
		name = n.name(fromAgentID)
		n.names[fromAgentID] = name
	}
	if name == "" {
		return "a teammate"
	}
	return name
}

// teamSettled is a finished Team task as the teammate's row tells it.
type teamSettled struct {
	to       string
	declined bool
	summary  string
	chat     string
	at       time.Time
}

// settledGrace is how long after a task settled its own last write to
// the teammate's main chat (the reply) may land without counting as the
// chat moving on.
const settledGrace = 2 * time.Second

// newerThan reports whether t is still what main last did: settled after
// the main chat's last activity — within settledGrace when the task ran
// in that chat, whose reply is that activity.
func (t teamSettled) newerThan(main session.Session) bool {
	if t.chat == main.ID {
		return !main.Meta.LastActive.After(t.at.Add(settledGrace))
	}
	return t.at.After(main.Meta.LastActive)
}

// preview is the row line: "Replied to Captain: …" or "Declined
// Captain's task — …".
func (t teamSettled) preview() string {
	if t.declined {
		owner := t.to + "'s"
		if t.to == "you" {
			owner = "your"
		}
		if t.summary == "" {
			return "Declined " + owner + " task"
		}
		return "Declined " + owner + " task — " + t.summary
	}
	// The person's own task: they have the reply in their chat already.
	if t.summary == "" || t.to == "you" {
		return "Replied to " + t.to
	}
	return "Replied to " + t.to + ": " + t.summary
}

// TeamAsk is the question a teammate's open Team task puts to the agent
// (or person) that sent it.
type TeamAsk struct {
	To       string `json:"to"`
	Question string `json:"question"`
}

func teamLiveNow() teamLive {
	l := teamTurnsNow()
	l.chats = agentChatIndex()
	// One query for every live background delegation, not one per agent.
	if globalDelegation != nil && globalDelegation.Repo != nil {
		if subs, err := globalDelegation.LiveBackgroundByParent(context.Background()); err != nil {
			log.Warn().Err(err).Msg("team: live sub-agents")
		} else {
			l.subagents = subs
		}
	}
	// Team tasks (team_message / @mention) still open: the sender's row
	// reads waiting on its teammates, as the Sub-agents tray does, and the
	// teammate's reads replying to (or asking) its sender.
	if globalTeamHub != nil {
		if h := globalTeamHub(); h != nil {
			names := &teamTaskNames{name: teamAgentName, viewer: sessionUserOf}
			l.addTeamTasks(h.LiveTasks(), names)
			l.addSettled(h.LastSettled(), names)
		}
	}
	return l
}

// teamAgentName is the roster name of agentID, "" when it cannot be read.
func teamAgentName(agentID string) string {
	if globalTeam == nil || agentID == "" {
		return ""
	}
	p, err := globalTeam.Get(context.Background(), agentID)
	if err != nil {
		return ""
	}
	return globalTeam.MemberOf(p).Name
}

// addTeamTasks folds the open Team tasks into l: each teammate's handle
// joins its sender session's waiting list (once), and the teammate is
// noted, for the person whose chat sent the task, replying to the sender
// — or, while it waits on an answer, asking it. A task whose sending
// chat has no known person is told to nobody.
func (l *teamLive) addTeamTasks(tasks []teamlink.LiveTask, n *teamTaskNames) {
	l.teamWaiting, l.replyingTo, l.teamAsks, l.taskChats = map[string][]string{}, map[string]string{}, map[string]TeamAsk{}, map[string]string{}
	l.replyingChat = map[string]string{}
	for _, t := range tasks {
		if t.ToHandle != "" && !slices.Contains(l.teamWaiting[t.FromSession], t.ToHandle) {
			l.teamWaiting[t.FromSession] = append(l.teamWaiting[t.FromSession], t.ToHandle)
		}
		viewer := n.viewer(t.FromSession)
		if t.ToID == "" || viewer == "" {
			continue
		}
		key := viewKey(t.ToID, viewer)
		if t.Working {
			if _, seen := l.replyingTo[key]; !seen {
				l.replyingTo[key] = n.sender(t.Origin, t.FromAgentID)
				l.replyingChat[key] = t.Chat
			}
			if _, seen := l.taskChats[t.Chat]; t.Chat != "" && !seen {
				l.taskChats[t.Chat] = n.sender(t.Origin, t.FromAgentID)
			}
		} else if _, seen := l.teamAsks[key]; !seen {
			l.teamAsks[key] = TeamAsk{To: n.sender(t.Origin, t.FromAgentID), Question: t.Question}
		}
	}
}

// addSettled notes each teammate's newest finished Team task per person
// whose chat sent it (tasks come newest first), sender named as
// addTeamTasks names it.
func (l *teamLive) addSettled(tasks []teamlink.SettledTask, n *teamTaskNames) {
	l.teamSettled = map[string]teamSettled{}
	for _, t := range tasks {
		viewer := n.viewer(t.FromSession)
		if t.ToID == "" || viewer == "" {
			continue
		}
		key := viewKey(t.ToID, viewer)
		if old, seen := l.teamSettled[key]; seen && !t.At.After(old.at) {
			continue
		}
		l.teamSettled[key] = teamSettled{to: n.sender(t.Origin, t.FromAgentID), declined: t.Declined, summary: t.Summary, chat: t.Chat, at: t.At}
	}
}

// teamWaitingOf returns the handles of the teammates sessionID's open
// Team tasks wait on, or nil when there are none.
func (l teamLive) teamWaitingOf(sessionID string) []string {
	if len(l.teamWaiting[sessionID]) == 0 {
		return nil
	}
	return slices.Clone(l.teamWaiting[sessionID])
}

// teamTurnsNow is teamLiveNow without the sub-agent query: the in-memory
// pool and approval state only, for a caller that just needs a lifecycle.
func teamTurnsNow() teamLive {
	l := teamLive{actions: map[string]string{}, failed: map[string]bool{}, lifecycles: map[string]string{}, approvals: map[string]string{}, subagents: map[string][]string{}}
	firstEvent := map[string]time.Time{}
	if globalPool != nil {
		for _, e := range globalPool.ActiveSnapshot() {
			l.lifecycles[e.SessionID] = e.Lifecycle
			if len(e.InFlightEvents) > 0 {
				firstEvent[e.SessionID] = e.InFlightEvents[0].At
			}
			if a := team.CurrentAction(e.InFlightEvents); a != "" {
				l.actions[e.SessionID] = a
			}
			if team.ToolFailed(e.InFlightEvents) {
				l.failed[e.SessionID] = true
			}
		}
	}
	l.since = noteTurns(l.lifecycles, firstEvent, time.Now())
	if globalApprovals != nil {
		for _, r := range globalApprovals.PendingFor("") {
			if _, seen := l.approvals[r.SessionID]; !seen {
				l.approvals[r.SessionID] = r.Tool
			}
		}
	}
	return l
}

// subagentsOf returns the handles of sessionID's background sub-agents
// still working, or nil when there are none.
func (l teamLive) subagentsOf(sessionID string) []string {
	if len(l.subagents[sessionID]) == 0 {
		return nil
	}
	return slices.Clone(l.subagents[sessionID])
}

// subagentsIn is subagentsOf over every one of the agent's chats in
// sessions, main chat first then in sessions' order, each handle once:
// a sub-agent delegated from a side chat animates the avatar too.
func (l teamLive) subagentsIn(sessions []session.Session, mainID string) []string {
	out := l.subagentsOf(mainID)
	for _, s := range sessions {
		if s.ID == mainID {
			continue
		}
		for _, h := range l.subagents[s.ID] {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// subagentsSession is the chat in sessions, other than mainID, whose
// sub-agents are working — the most recently active when several are —
// with its last activity, or "" when the main chat has some or no other
// chat does.
func (l teamLive) subagentsSession(sessions []session.Session, mainID string) (string, *time.Time) {
	if len(l.subagents[mainID]) > 0 {
		return "", nil
	}
	var best *session.Session
	for i, s := range sessions {
		if s.ID == mainID || len(l.subagents[s.ID]) == 0 {
			continue
		}
		if best == nil || s.Meta.LastActive.After(best.Meta.LastActive) {
			best = &sessions[i]
		}
	}
	if best == nil {
		return "", nil
	}
	return best.ID, timePtr(best.Meta.LastActive)
}

// attention returns the roster preview of what sessionID waits on a
// person for — an ask_user question first, then a tool approval — or ""
// when it waits on nobody.
func (l teamLive) attention(sessionID string) string {
	if globalAskUsers != nil {
		if asks := globalAskUsers.PendingFor(sessionID); len(asks) > 0 {
			return team.AskPreview(asks[0].Question)
		}
	}
	if tool, ok := l.approvals[sessionID]; ok {
		return team.ApprovalPreview(tool)
	}
	return ""
}

// teamPreviewCache keeps the last roster preview per conversation file,
// keyed by its size and mtime, so an unchanged chat costs one stat per
// roster load instead of a read.
var teamPreviewCache = struct {
	sync.Mutex
	m map[string]teamPreviewEntry
}{m: map[string]teamPreviewEntry{}}

type teamPreviewEntry struct {
	size   int64
	mod    time.Time
	text   string
	silent bool
}

// teamUnreadCache keeps the last unread count per conversation file and
// last-read time, like teamPreviewCache; a count still waiting on a
// teammate's task is not kept.
var teamUnreadCache = struct {
	sync.Mutex
	m map[string]teamUnreadEntry
}{m: map[string]teamUnreadEntry{}}

type teamUnreadEntry struct {
	size     int64
	mod      time.Time
	lastRead time.Time
	n        int
}

// unreadCount is team.UnreadCount of sessionID's conversation.
func unreadCount(sessionID string, lastRead *time.Time) int {
	path := globalLayout.SessionConversation(sessionID)
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	var read time.Time
	if lastRead != nil {
		read = *lastRead
	}
	teamUnreadCache.Lock()
	e, ok := teamUnreadCache.m[path]
	teamUnreadCache.Unlock()
	if ok && e.size == st.Size() && e.mod.Equal(st.ModTime()) && e.lastRead.Equal(read) {
		return e.n
	}
	n, settled := team.UnreadCount(path, lastRead, time.Now())
	if settled {
		teamUnreadCache.Lock()
		teamUnreadCache.m[path] = teamUnreadEntry{size: st.Size(), mod: st.ModTime(), lastRead: read, n: n}
		teamUnreadCache.Unlock()
	}
	return n
}

// lastPreview returns the one-line preview of sessionID's newest message
// and whether it is a [silent] reply (see team.TailPreview).
func lastPreview(sessionID string) (string, bool) {
	path := globalLayout.SessionConversation(sessionID)
	st, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	teamPreviewCache.Lock()
	e, ok := teamPreviewCache.m[path]
	teamPreviewCache.Unlock()
	if ok && e.size == st.Size() && e.mod.Equal(st.ModTime()) {
		return e.text, e.silent
	}
	text, silent := team.TailPreview(path)
	teamPreviewCache.Lock()
	teamPreviewCache.m[path] = teamPreviewEntry{size: st.Size(), mod: st.ModTime(), text: text, silent: silent}
	teamPreviewCache.Unlock()
	return text, silent
}

// teamProjectUsers counts, per project, who else a persona edit reaches:
// every agent on it (any owner) and every non-agent conversation (web,
// channel) run in it. Built once per response.
type teamProjectUsers struct {
	agents   map[string]int // project id → agents on it
	sessions map[string]int // project id → non-agent top-level sessions
	shares   map[string]int // agent id → people it is shared with by hand
}

func teamProjectUsersFor(ctx context.Context, rows []entity.AgentPersona) teamProjectUsers {
	u := teamProjectUsers{agents: map[string]int{}, sessions: map[string]int{}}
	agentIDs := make([]string, 0, len(rows))
	for _, r := range rows {
		agentIDs = append(agentIDs, r.ID)
	}
	if globalTeam != nil {
		if n, err := globalTeam.ShareCounts(ctx, agentIDs); err == nil {
			u.shares = n
		}
	}
	want := map[string]bool{}
	var ids []string
	for _, r := range rows {
		if r.ProjectID != "" && !want[r.ProjectID] {
			want[r.ProjectID] = true
			ids = append(ids, r.ProjectID)
		}
	}
	if len(ids) == 0 {
		return u
	}
	if all, err := globalTeam.ListByProjects(ctx, ids); err == nil {
		for _, a := range all {
			u.agents[a.ProjectID]++
		}
	}
	for _, s := range globalMgr.Registry().Sessions() {
		m := s.Meta
		// Sub-agent sessions belong to their parent's count; agent
		// sessions are already counted as their agent.
		if want[m.ProjectID] && m.AgentID == "" && m.ParentSessionID == "" {
			u.sessions[m.ProjectID]++
		}
	}
	return u
}

// others is how many agents and conversations besides agent p use its
// project.
func (u teamProjectUsers) others(p entity.AgentPersona) int {
	if p.ProjectID == "" {
		return 0
	}
	n := u.agents[p.ProjectID] - 1 // p itself
	if n < 0 {
		n = 0
	}
	return n + u.sessions[p.ProjectID]
}

// teamItemFeatures is the agent's features resolved against reach, or
// the catalog-free roster set when reach is nil.
func teamItemFeatures(p entity.AgentPersona, reach team.Reach) team.Features {
	if reach == nil {
		return team.RosterFeatures(p)
	}
	return team.EffectiveFeatures(p, reach)
}

// teamAgentToItem renders one row. users feeds SharedWith; the zero
// value counts nothing. reach (the owner's catalog) turns Features into
// what the agent can actually use, so the chat rail hides a tab whose
// Access row is Off; nil is the roster, which never reads the catalog
// (team.RosterFeatures).
func teamAgentToItem(p entity.AgentPersona, users teamProjectUsers, live teamLive, reach team.Reach) TeamAgentItem {
	it := TeamAgentItem{
		ID: p.ID, Handle: p.Handle, IsCaptain: p.IsCaptain, ProjectID: p.ProjectID,
		Kind:                 p.Kind,
		Remote:               remoteInfoFor(p),
		SlackRemote:          slackRemoteInfoFor(p),
		Name:                 p.Handle,
		Tagline:              p.Tagline,
		Features:             teamItemFeatures(p, reach),
		Avatar:               team.WithImageSrc(team.DecodeAvatar(p.Avatar), agentsToolBase, p.ID),
		AllowedConnectors:    team.DecodeGrants(p.AllowedConnectors),
		IncludeNewConnectors: p.IncludeNewConnectors,
		AccessMode:           team.NormalizeAccessMode(p.AccessMode),
		AllowedNativeTools:   team.DecodeNativeTools(p.AllowedNativeTools),
		BashRules:            team.DecodeBashRules(p.BashRules),
		DisabledSkills:       team.DecodeSkillNames(p.DisabledSkills),
		RunAs:                team.NormalizeRunAs(p.RunAs),
		Disabled:             p.Disabled,
		MentionFrom:          teamlink.NormalizeMentionFrom(p.MentionFrom),
		MentionAllow:         nonNilIDs(decodeIDList(p.MentionAllow)),
		ReachAllow:           nonNilIDs(decodeIDList(p.ReachAllow)),
		MaxHops:              teamlink.EffectiveHops(p.MaxHops),
		UseGlobalPrompt:      p.UseGlobalPrompt,
		AllowProviderSwitch:  !team.LocksProvider(p.AllowProviderSwitch, p.IsCaptain, p.SessionPolicy),
		ForceDefaultProvider: team.LocksProvider(p.AllowProviderSwitch, p.IsCaptain, p.SessionPolicy),
		ChannelShowTeammates: team.ShowsTeammatesInChannels(p.ChannelShowTeammates),
		ChannelHideInterim:   team.HidesInterimInChannels(p.ChannelHideInterim),
		StopAfterTeamTask:    team.StopsAfterTeamTask(p.StopAfterTeamTask),
		SuggestedPrompts:     team.DecodeSuggestedPrompts(p.SuggestedPrompts),
		ManageAgents:         team.ManagesAgents(p),
		CaptainCan:           team.DecodeCaptainCan(p.CaptainCan),
		CaptainPolicy:        team.DecodeCaptainPolicy(p.CaptainPolicy),
		AdminAccess:          team.NormalizeAdminAccess(p.AdminAccess),
		Status:               string(session.StatusIdle),
	}
	if p.ProjectID != "" {
		if proj, ok := globalMgr.Registry().Project(p.ProjectID); ok {
			m := proj.Meta
			if m.Name != "" {
				it.Name = m.Name
			}
			it.Icon, it.Description = m.Icon, m.Description
			it.SystemPrompt = m.Defaults.SystemAddon
			it.Provider, it.Model, it.Preset = m.Defaults.Provider, m.Defaults.Model, m.Defaults.Preset
			it.Effort = m.Defaults.Effort
			it.OwnProject = project.IsAgentProject(m)
			it.ShowInProjects = project.ShowsInProjects(m)
		}
	}
	it.NativeToolsEnforced = team.NativeToolsEnforced(providerTypeOf(it.Provider))
	fillChatState(&it, p.OwnerUserID, p.ID, p.LastReadAt, live)
	it.SharedWith = users.others(p)
	it.ShareCount = users.shares[p.ID]
	return it
}

// applyProjectFields writes the persona half of req into project meta.
// Returns whether anything changed so an untouched project is not
// rewritten (and its UpdatedAt not bumped) by an access-only PATCH.
// requireTeamProviderChange gates the provider a team-agent write would
// put on m: only a CHANGED provider is the caller's choice, so re-saving
// the one already there never locks an editor out of the persona.
func requireTeamProviderChange(c *tool.Ctx, m project.Meta, req teamAgentWriteReq) bool {
	if !requireTeamEffort(c, m, req) {
		return false
	}
	if req.Provider == nil {
		return true
	}
	prov := strings.TrimSpace(*req.Provider)
	return prov == m.Defaults.Provider || requireProviderKeyAccess(c, prov)
}

// requireTeamEffort refuses an effort the agent's provider + model (as the
// same write leaves them) does not offer.
func requireTeamEffort(c *tool.Ctx, m project.Meta, req teamAgentWriteReq) bool {
	if req.Effort == nil {
		return true
	}
	next := m
	applyProjectFields(&next, req)
	if _, err := nextDefaultEffort(c.Context(), next.Defaults, "", req.Effort); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

func applyProjectFields(m *project.Meta, req teamAgentWriteReq) bool {
	changed := false
	set := func(dst *string, v *string, trim bool) {
		if v == nil {
			return
		}
		nv := *v
		if trim {
			nv = strings.TrimSpace(nv)
		}
		if *dst != nv {
			*dst = nv
			changed = true
		}
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		set(&m.Name, req.Name, true)
	}
	if req.Icon != nil && strings.TrimSpace(*req.Icon) != "" {
		set(&m.Icon, req.Icon, true)
	}
	set(&m.Description, req.Description, false)
	set(&m.Defaults.SystemAddon, req.SystemPrompt, false)
	pairBefore := m.Defaults.Provider + "\x00" + m.Defaults.Model
	if req.Provider != nil {
		set(&m.Defaults.Provider, req.Provider, true)
		// A model id is scoped to one instance; switching the provider
		// without naming a model drops the old pin.
		if req.Model == nil && m.Defaults.Model != "" {
			m.Defaults.Model = ""
			changed = true
		}
	}
	if req.Model != nil {
		nv := modelWithProvider(m.Defaults.Provider, *req.Model)
		if m.Defaults.Model != nv {
			m.Defaults.Model = nv
			changed = true
		}
	}
	// The effort belongs to the provider + model pair: a new pair without a
	// new effort drops it. Validated by requireTeamEffort before this runs.
	if req.Effort != nil {
		nv := strings.TrimSpace(*req.Effort)
		if nv == provider.EffortDefault {
			nv = ""
		}
		if m.Defaults.Effort != nv {
			m.Defaults.Effort = nv
			changed = true
		}
	} else if m.Defaults.Effort != "" && pairBefore != m.Defaults.Provider+"\x00"+m.Defaults.Model {
		m.Defaults.Effort = ""
		changed = true
	}
	// Only the agent's own project can be hidden, so only it takes the flag.
	if req.ShowInProjects != nil && project.IsAgentProject(*m) && project.SetShowInProjects(m, *req.ShowInProjects) {
		changed = true
	}
	return changed
}

// requireAgentProjectAccess re-checks that the caller (the agent's owner)
// still reaches the project the agent is linked to. Access can be revoked
// after the link was made, and the link alone must not keep the project
// open to them. A project that no longer exists passes: the agent then
// runs unscoped (see createTeamAgentSession). Writes the 403; false = stop.
func requireAgentProjectAccess(c *tool.Ctx, p entity.AgentPersona) bool {
	if p.ProjectID == "" {
		return true
	}
	if _, ok := globalMgr.Registry().Project(p.ProjectID); !ok {
		return true
	}
	if callerProjectAccess(c).allowProject(p.ProjectID) {
		return true
	}
	c.JSON(http.StatusForbidden, map[string]string{"error": "you no longer have access to this agent's project; link it to another project first"})
	return false
}

// requireUsableProject checks a project_id the caller named: it must exist
// and be one the caller may already open.
func requireUsableProject(c *tool.Ctx, id string) bool {
	if _, ok := globalMgr.Registry().Project(id); !ok {
		c.JSON(http.StatusNotFound, map[string]string{"error": "project not found"})
		return false
	}
	if !callerProjectAccess(c).allowProject(id) {
		c.JSON(http.StatusForbidden, map[string]string{"error": "no access to that project"})
		return false
	}
	return true
}

// checkConvertProject guards "Make this an agent…": only the project's
// owner may convert it, never a protected (default/personal) project, and
// never one that already is an agent's or that another agent points at.
// Writes the error; false = stop.
func checkConvertProject(c *tool.Ctx, pid string) bool {
	proj, _ := globalMgr.Registry().Project(pid)
	refuse := func(code int, msg string) bool {
		c.JSON(code, map[string]string{"error": msg})
		return false
	}
	switch {
	case proj.Meta.OwnerUserID == "" || proj.Meta.OwnerUserID != actorID(c):
		return refuse(http.StatusForbidden, "only the project's owner can make it an agent")
	case project.IsProtected(proj.Meta):
		return refuse(http.StatusBadRequest, "a default or personal project cannot become an agent")
	case project.IsAgentProject(proj.Meta):
		return refuse(http.StatusConflict, "this project is already an agent")
	}
	if rows, err := globalTeam.ListByProjects(c.Context(), []string{pid}); err != nil || len(rows) > 0 {
		return refuse(http.StatusConflict, "an agent already uses this project")
	}
	return true
}

// boolOr is *v, or def when v is nil.
func boolOr(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

// stampProjectSessions makes every top-level session of a converted
// project the agent's: channel threads, schedule fires and web chats
// alike. Their bindings (channel → project, schedule → project) are
// untouched, so they keep running; from now on they run as the agent.
// Sessions created later get the same stamp from session.ProjectAgent.
// Returns how many sessions were stamped.
func stampProjectSessions(c *tool.Ctx, pid, agentID string) int {
	n := 0
	for _, sid := range globalMgr.ProjectSessionIDs(pid) {
		sess, ok := globalMgr.Registry().Session(sid)
		if !ok || sess.Meta.ParentSessionID != "" || sess.Meta.AgentID != "" {
			continue
		}
		sess.Meta.AgentID = agentID
		if err := session.SaveMeta(globalLayout, sid, sess.Meta); err != nil {
			log.Ctx(c.Context()).Warn().Err(err).Str("session", sid).Msg("team convert: stamp session")
			continue
		}
		_ = globalMgr.RefreshSession(sid)
		n++
	}
	return n
}

// createTeamAgentProject makes the project a new agent's persona lives in.
func createTeamAgentProject(c *tool.Ctx, name, icon, description, systemPrompt, provider, model, preset string) (string, error) {
	return createAgentProjectFor(c.Context(), actorID(c), name, icon, description, systemPrompt, provider, model, preset)
}

// createAgentProjectFor is createTeamAgentProject for an owner named
// outright — the Captain's agents.create has no HTTP request.
func createAgentProjectFor(ctx context.Context, owner, name, icon, description, systemPrompt, provider, model, preset string) (string, error) {
	opt := project.CreateOptions{
		ID:          uuid.New().String(),
		Name:        name,
		Icon:        strings.TrimSpace(icon),
		Description: description,
		OwnerUserID: owner,
		Tags:        []string{project.AgentTag},
		Defaults: project.Defaults{
			Provider:    strings.TrimSpace(provider),
			Model:       modelWithProvider(provider, model),
			Preset:      strings.TrimSpace(preset),
			SystemAddon: systemPrompt,
		},
	}
	if _, err := globalMgr.CreateProject(ctx, opt); err != nil {
		return "", err
	}
	if globalTagsSvc != nil {
		_ = globalTagsSvc.CreateResourceOwnerTag(ctx, opt.ID, owner)
	}
	return opt.ID, nil
}

// discardTeamAgentProject removes a project createTeamAgentProject just
// made for an agent row that was then not saved. Best effort: a failure
// only leaves an empty project behind, which is what used to happen.
func discardTeamAgentProject(c *tool.Ctx, pid string) {
	if err := globalMgr.DeleteProject(c.Context(), pid); err != nil {
		log.Ctx(c.Context()).Warn().Err(err).Str("project", pid).Msg("team: discard orphan agent project")
		return
	}
	if globalTagsSvc != nil {
		_ = globalTagsSvc.DeleteResourceOwnerTag(c.Context(), pid)
	}
}

/* ── handlers ────────────────────────────────────────────────────────────── */

// apiTeamAgentList handles GET /api/team/agents.
func apiTeamAgentList(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	// Read-only: no Captain is made here. An empty roster stays empty
	// (the Team app shows its empty state) and the first agent created
	// becomes the Captain (apiTeamAgentCreate). ?ensure=0, which the
	// Overview card still sends, has nothing left to switch off.
	rows, err := globalTeam.List(c.Context(), actorID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	items := make([]TeamAgentItem, 0, len(rows))
	captainID := ""
	live, users := teamLiveNow(), teamProjectUsersFor(c.Context(), rows)
	// No connector catalog here: reading it is most of a roster load, and
	// the roster only needs the stored switches. The catalog-backed
	// features and the access migration come with the Settings drawer
	// (apiTeamAgentGet) and every save.
	for _, r := range rows {
		items = append(items, teamAgentToItem(r, users, live, nil))
		if r.IsCaptain {
			captainID = r.ID
		}
	}
	// Agents other owners shared with the caller come after their own.
	items = append(items, sharedRosterItems(c, live)...)
	c.JSON(http.StatusOK, map[string]any{"agents": items, "captain_id": captainID})
}

// apiTeamAgentGet handles GET /api/team/agents/{id}: one of the caller's
// agents as the Settings drawer edits it — Features resolved against the
// owner's connector catalog, and old Notes/Tickets/Source/Sub-agents/
// Schedule switches migrated into grants and saved (migrateTeamAccess).
func apiTeamAgentGet(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, ok := loadOwnTeamAgent(c)
	if !ok {
		return
	}
	reach := ownerReach(c)
	if migrateTeamAccess(&p, reach) {
		// Best effort: the next open retries a failed save.
		_ = globalTeam.Update(c.Context(), &p)
	}
	users := teamProjectUsersFor(c.Context(), []entity.AgentPersona{p})
	c.JSON(http.StatusOK, teamAgentToItem(p, users, teamLiveNow(), reach))
}

// apiTeamAgentCreate handles POST /api/team/agents.
func apiTeamAgentCreate(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	req, ok := decodeTeamAgentReq(c)
	if !ok {
		return
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	handle := team.NormalizeHandle(str(req.Handle))
	if err := validateTeamHandle(c.Context(), handle); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(str(req.Name))
	if name == "" {
		name = handle
	}
	// Everything that can refuse the request is checked before a project
	// is made, so a 400 does not leave an orphan project behind.
	runAs, ok := validRunAs(c, req.RunAs, "")
	if !ok {
		return
	}
	accessMode, ok := validAccessMode(c, req.AccessMode, "")
	if !ok {
		return
	}
	tagline, ok := validTagline(c, req.Tagline, "")
	if !ok {
		return
	}
	grants := "[]"
	if req.AllowedConnectors != nil {
		if !validateGrants(c, *req.AllowedConnectors) {
			return
		}
		grants = team.EncodeGrants(*req.AllowedConnectors)
	}
	pid := strings.TrimSpace(str(req.ProjectID))
	existing := pid != ""
	if req.Convert && !existing {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "convert needs a project_id"})
		return
	}
	if existing {
		if !requireUsableProject(c, pid) {
			return
		}
		// Checked before the agent row exists: a refused provider must
		// not leave a half-made agent behind.
		if proj, ok := globalMgr.Registry().Project(pid); ok && !requireTeamProviderChange(c, proj.Meta, req) {
			return
		}
		if req.Convert && !checkConvertProject(c, pid) {
			return
		}
	} else {
		// Handle clash checked before a project is made, so a refused
		// create does not leave an orphan project behind.
		if _, err := globalTeam.GetByHandle(c.Context(), actorID(c), handle); err == nil {
			c.JSON(http.StatusConflict, map[string]string{"error": team.ErrHandleTaken.Error()})
			return
		}
		if !requireProviderKeyAccess(c, str(req.Provider)) {
			return
		}
		var err error
		sys := str(req.SystemPrompt)
		if strings.TrimSpace(sys) == "" {
			sys = defaultAgentSystemAddon
		}
		pid, err = createTeamAgentProject(c, name, str(req.Icon), str(req.Description), sys, str(req.Provider), str(req.Model), str(req.Preset))
		if err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		// A new agent created with an effort (a duplicate, the wizard):
		// stored on its fresh project once the pair is known to offer it.
		if req.Effort != nil && strings.TrimSpace(*req.Effort) != "" {
			if proj, ok := globalMgr.Registry().Project(pid); ok {
				meta := proj.Meta
				if eff, err := nextDefaultEffort(c.Context(), meta.Defaults, "", req.Effort); err == nil && eff != meta.Defaults.Effort {
					meta.Defaults.Effort = eff
					if _, err := globalMgr.UpdateProject(c.Context(), pid, meta); err != nil {
						log.Ctx(c.Context()).Warn().Err(err).Str("project", pid).Msg("team create: store default effort")
					}
				}
			}
		}
	}
	// The owner's first Wick agent becomes their Captain, whatever its
	// name: the role, not a fixed "captain" agent, runs the Team. A
	// remote agent never does (it is made elsewhere), so an owner who
	// started with one gets the Captain on their first Wick agent.
	hasCaptain, err := globalTeam.HasCaptain(c.Context(), actorID(c))
	if err != nil {
		if !existing {
			discardTeamAgentProject(c, pid)
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	feats := team.DefaultFeatures()
	if req.Features != nil {
		feats = *req.Features
	}
	av := team.DefaultAvatarFor(handle)
	if req.Avatar != nil {
		// A new agent has no stored picture yet: the wizard uploads it
		// after the create and saves the image avatar then.
		av = team.AvatarForCreate(*req.Avatar)
	}
	p := &entity.AgentPersona{
		OwnerUserID: actorID(c), Handle: handle, ProjectID: pid, Tagline: tagline,
		// A converted project keeps its operator prompt unless told not to.
		UseGlobalPrompt:      boolOr(req.UseGlobalPrompt, req.Convert),
		AllowedConnectors:    grants,
		IncludeNewConnectors: req.IncludeNewConnectors != nil && *req.IncludeNewConnectors,
		RunAs:                runAs,
		AccessMode:           accessMode,
		Features:             team.EncodeFeatures(feats),
		Avatar:               team.EncodeAvatar(av),
		IsCaptain:            !hasCaptain,
	}
	// The wizard's Mentions section: who may hand the new agent a turn.
	// A refusal here drops the project made for it, like the checks above.
	if !applyToolSettings(c, p, req) || !applyMentionSettings(c, p, req) {
		if !existing {
			discardTeamAgentProject(c, pid)
		}
		return
	}
	if err := globalTeam.Create(c.Context(), p); err != nil {
		c.JSON(teamAgentSaveStatus(err), map[string]string{"error": err.Error()})
		return
	}
	if proj, ok := globalMgr.Registry().Project(pid); ok {
		meta := proj.Meta
		changed := false
		// Tagged first, so applyProjectFields sees an agent project and
		// takes ShowInProjects.
		if req.Convert && !project.IsAgentProject(meta) {
			meta.Tags = append(slices.Clone(meta.Tags), project.AgentTag)
			changed = true
		}
		if existing {
			// "Pakai project yang ada": the wizard shows that project's persona
			// and sends back what is in the form, so a name typed there is the
			// agent's name rather than being dropped for the project's.
			changed = applyProjectFields(&meta, req) || changed
		} else if req.ShowInProjects != nil && project.SetShowInProjects(&meta, *req.ShowInProjects) {
			changed = true
		}
		if changed {
			if _, err := globalMgr.UpdateProject(c.Context(), pid, meta); err != nil {
				c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
	}
	if existing && req.Convert {
		stampProjectSessions(c, pid, p.ID)
	}
	how := "wizard"
	if req.Convert {
		how = "convert"
	}
	announceAgentCreated(c, *p, name, how)
	users := teamProjectUsersFor(c.Context(), []entity.AgentPersona{*p})
	c.JSON(http.StatusOK, teamAgentToItem(*p, users, teamLiveNow(), ownerReach(c)))
}

// apiTeamAgentUpdate handles PATCH /api/team/agents/{id}.
func apiTeamAgentUpdate(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, ok := loadOwnTeamAgent(c)
	if !ok {
		return
	}
	req, ok := decodeTeamAgentReq(c)
	if !ok {
		return
	}
	if req.ProjectID != nil {
		pid := strings.TrimSpace(*req.ProjectID)
		if pid == "" {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "project_id cannot be empty"})
			return
		}
		if pid != p.ProjectID && !requireUsableProject(c, pid) {
			return
		}
		p.ProjectID = pid
	}
	// Moving the agent to a project the caller reaches is the way out;
	// anything else on a project they lost is refused.
	if !requireAgentProjectAccess(c, p) {
		return
	}
	// The provider is checked here, against the project the agent will
	// point at, before anything below touches the persona or the project:
	// a refused provider must leave the agent exactly as it was.
	if p.ProjectID != "" {
		if proj, ok := globalMgr.Registry().Project(p.ProjectID); ok && !requireTeamProviderChange(c, proj.Meta, req) {
			return
		}
	}
	if req.Handle != nil {
		p.Handle = team.NormalizeHandle(*req.Handle)
		if err := validateTeamHandle(c.Context(), p.Handle); err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	accessBefore := p
	if req.AllowedConnectors != nil {
		if !validateGrants(c, *req.AllowedConnectors) {
			return
		}
		p.AllowedConnectors = team.EncodeGrants(*req.AllowedConnectors)
	}
	if req.IncludeNewConnectors != nil {
		p.IncludeNewConnectors = *req.IncludeNewConnectors
	}
	if p.AccessMode, ok = validAccessMode(c, req.AccessMode, p.AccessMode); !ok {
		return
	}
	if !applyToolSettings(c, &p, req) {
		return
	}
	if p.RunAs, ok = validRunAs(c, req.RunAs, p.RunAs); !ok {
		return
	}
	if p.Tagline, ok = validTagline(c, req.Tagline, p.Tagline); !ok {
		return
	}
	if req.Disabled != nil {
		p.Disabled = *req.Disabled
	}
	if !applyMentionSettings(c, &p, req) {
		return
	}
	if req.UseGlobalPrompt != nil {
		p.UseGlobalPrompt = *req.UseGlobalPrompt
	}
	// allow_provider_switch and force_default_provider are the two faces
	// of one setting (team.LocksProvider); force wins when both come.
	// Becoming locked sweeps the agent's chats once, after the save.
	forceOn := false
	if req.AllowProviderSwitch != nil || req.ForceDefaultProvider != nil {
		lock := req.AllowProviderSwitch != nil && !*req.AllowProviderSwitch
		if req.ForceDefaultProvider != nil {
			lock = *req.ForceDefaultProvider
		}
		forceOn = lock && !team.LocksProvider(p.AllowProviderSwitch, p.IsCaptain, p.SessionPolicy)
		setProviderLock(&p, lock)
	}
	if req.ChannelShowTeammates != nil {
		v := *req.ChannelShowTeammates
		p.ChannelShowTeammates = &v
	}
	if req.ChannelHideInterim != nil {
		v := *req.ChannelHideInterim
		p.ChannelHideInterim = &v
	}
	if req.StopAfterTeamTask != nil {
		v := *req.StopAfterTeamTask
		p.StopAfterTeamTask = &v
	}
	if req.Features != nil {
		p.Features = team.EncodeFeatures(*req.Features)
	}
	if req.Avatar != nil {
		bindAvatarImage(c, p.ID, req.Avatar)
		p.Avatar = team.EncodeAvatar(*req.Avatar)
	}
	if req.ManageAgents != nil {
		v := *req.ManageAgents
		p.ManageAgents = &v
	}
	if req.CaptainCan != nil {
		p.CaptainCan = team.EncodeCaptainCan(*req.CaptainCan)
	}
	if req.CaptainPolicy != nil {
		p.CaptainPolicy = team.EncodeCaptainPolicy(*req.CaptainPolicy)
	}
	if p.AdminAccess, ok = validAdminAccess(c, req.AdminAccess, p.AdminAccess); !ok {
		return
	}
	// Captaincy moves by promoting another agent; un-ticking the current
	// one would leave the owner with none. Promoting goes through the same
	// checks and transfer as "Make Captain", after the rest is saved.
	promote := false
	if req.IsCaptain != nil {
		if !*req.IsCaptain && p.IsCaptain {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "make another agent Captain instead"})
			return
		}
		if *req.IsCaptain && !p.IsCaptain {
			if !checkCaptainCandidate(c, p) {
				return
			}
			promote = true
		}
	}

	// Persona text goes to the project (after any project switch above,
	// so it lands in the project the agent now points at).
	oldProv, followDefault := "", false
	if p.ProjectID != "" {
		if proj, ok := globalMgr.Registry().Project(p.ProjectID); ok {
			meta := proj.Meta
			oldProv, followDefault = meta.Defaults.Provider, req.Provider != nil || req.Model != nil || forceOn
			if applyProjectFields(&meta, req) {
				if _, err := globalMgr.UpdateProject(c.Context(), p.ProjectID, meta); err != nil {
					c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
					return
				}
			}
		}
	}
	reach := ownerReach(c)
	migrateTeamAccess(&p, reach)
	if err := globalTeam.Update(c.Context(), &p); err != nil {
		c.JSON(teamAgentSaveStatus(err), map[string]string{"error": err.Error()})
		return
	}
	// After the save, so the agent's allow_provider_switch is the one
	// just stored: its existing chats follow a changed default.
	if followDefault {
		followAgentDefault(c.Context(), p, oldProv)
	}
	if promote {
		if _, err := globalTeam.MakeCaptain(c.Context(), p.OwnerUserID, p.ID); err != nil {
			c.JSON(teamAgentSaveStatus(err), map[string]string{"error": err.Error()})
			return
		}
		if fresh, err := globalTeam.Get(c.Context(), p.ID); err == nil {
			p = fresh
		}
	}
	announceAccessChanged(c, accessBefore, p)
	// Disabling holds the agent's schedules, enabling releases them.
	syncAgentSchedules(c.Context(), accessBefore, p)
	// Disabling takes the agent's Slack and Telegram bots offline, enabling
	// brings them back.
	syncAgentSlack(context.Background(), p)
	syncAgentTelegram(context.Background(), p)
	users := teamProjectUsersFor(c.Context(), []entity.AgentPersona{p})
	if req.ChannelShowTeammates != nil {
		// Saved: the threads this agent waits in repaint with the new look.
		teamVisibilityChanged(p.ID)
	}
	if req.ChannelHideInterim != nil {
		// Saved: the channels read the new value on their next turn.
		forgetHideInterim()
	}
	c.JSON(http.StatusOK, teamAgentToItem(p, users, teamLiveNow(), reach))
}

// apiTeamAgentDelete handles DELETE /api/team/agents/{id}?chats=delete|keep.
//
// chats=delete removes the agent's own project with it — conversations,
// managed folder and the provider memory of it (purgeProject). Anything
// else keeps them: the project loses its Team tag so it shows in the
// sidebar as an ordinary project instead of going invisible. A project the
// agent was merely pointed at (no Team tag) or that another agent still
// uses is never deleted.
func apiTeamAgentDelete(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, ok := loadOwnTeamAgent(c)
	if !ok {
		return
	}
	rows, err := globalTeam.List(c.Context(), actorID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if p.IsCaptain && len(rows) > 1 {
		c.JSON(http.StatusConflict, map[string]string{"error": "make another agent Captain before deleting this one"})
		return
	}
	if err := globalTeam.Delete(c.Context(), p.ID); err != nil {
		c.JSON(teamAgentSaveStatus(err), map[string]string{"error": err.Error()})
		return
	}
	if err := afterTeamAgentDelete(c.Context(), p, rows, c.Query("chats") == "delete"); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// afterTeamAgentDelete removes what a deleted agent leaves behind: its
// channel links, remote, schedules and project (purged with its chats, or
// untagged). rows is the owner's roster as it was before the delete. Used
// by the Settings delete and the Captain's agents.delete alike.
func afterTeamAgentDelete(ctx context.Context, p entity.AgentPersona, rows []entity.AgentPersona, purge bool) error {
	removeAgentSlack(p.ID)
	removeAgentSlackInstant(p.ID)
	removeAgentRemote(p)
	removeAgentREST(p.ID)
	removeAgentTelegram(p.ID)
	// Before the project goes: the scope is read from the live sessions.
	deleteAgentSchedules(ctx, p)
	if err := releaseTeamAgentProject(ctx, p, rows, purge); err != nil {
		log.Ctx(ctx).Error().Err(err).Str("project", p.ProjectID).Msg("team: release agent project")
		return fmt.Errorf("agent deleted, but its project was not: %w", err)
	}
	return nil
}

// releaseTeamAgentProject settles the project of a deleted agent: purge it
// or untag it (see apiTeamAgentDelete). rows is the owner's roster as it was
// before the delete.
func releaseTeamAgentProject(ctx context.Context, agent entity.AgentPersona, rows []entity.AgentPersona, purge bool) error {
	pr, ok := globalMgr.Registry().Project(agent.ProjectID)
	if agent.ProjectID == "" || !ok || !slices.Contains(pr.Meta.Tags, project.AgentTag) {
		return nil
	}
	for _, r := range rows {
		if r.ID != agent.ID && r.ProjectID == agent.ProjectID {
			return nil
		}
	}
	// Purged only when the agent's owner owns the project too: a delete is
	// the project owner's call (project.CanManage), so a project someone
	// else owns is untagged and kept instead.
	if purge && project.CanManage(pr.Meta, agent.OwnerUserID, false) {
		return purgeProject(ctx, pr, "user")
	}
	meta := pr.Meta
	meta.Tags = slices.DeleteFunc(slices.Clone(meta.Tags), func(t string) bool {
		return t == project.AgentTag || t == project.VisibleTag
	})
	_, err := globalMgr.UpdateProject(ctx, pr.Meta.ID, meta)
	return err
}

// apiTeamAgentConnectors handles GET /api/team/agents/connectors: the checklist
// source, i.e. what the OWNER reaches — exactly the connectors, accounts and
// live ops wick_list shows them (see ownerCatalog).
func apiTeamAgentConnectors(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	cat, err := ownerCatalog(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := make([]teamAgentConnectorItem, 0, len(cat))
	for _, e := range cat {
		row, mod := e.Row, e.Module
		it := teamAgentConnectorItem{
			ID: row.ID, Key: row.Key, Label: row.Label,
			Description: strings.TrimSpace(row.Description),
			Accounts:    []teamAgentAccountItem{},
			Ops:         []teamAgentConnectorOp{},
			Tier:        team.TierOf(mod.Meta.DefaultTags),
		}
		if it.Description == "" {
			it.Description = mod.Meta.Description
		}
		if mod.OAuth != nil {
			// The instance's own identity is one more pickable account —
			// wick_list's connector entry for the row.
			it.Accounts = append(it.Accounts, teamAgentAccountItem{ID: "", DisplayName: "Bot / instance"})
			for _, a := range e.Accounts {
				it.Accounts = append(it.Accounts, teamAgentAccountItem{ID: a.ID, DisplayName: a.DisplayName})
			}
		}
		for _, op := range e.Ops {
			it.Ops = append(it.Ops, teamAgentConnectorOp{Key: op.Key, Name: op.Name, Destructive: op.Destructive})
		}
		out = append(out, it)
	}
	for _, name := range team.PlatformTools {
		l := teamToolLabels[name]
		if l[0] == "" {
			l = [2]string{name, ""}
		}
		out = append(out, teamAgentConnectorItem{
			ID: team.ToolPrefix + name, Key: name, Label: l[0], Description: l[1],
			Accounts: []teamAgentAccountItem{}, Ops: []teamAgentConnectorOp{},
			Tier: team.TierPlatform, Tool: true,
		})
	}
	c.JSON(http.StatusOK, out)
}

// apiTeamAgentChat handles POST /api/team/agents/{id}/chat: returns the agent's
// main conversation (creating it on first use) or, with new=true, a fresh
// side conversation.
func apiTeamAgentChat(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, shared, ok := loadChatTeamAgent(c)
	if !ok {
		return
	}
	var body struct {
		New bool `json:"new"`
	}
	if err := json.NewDecoder(io.LimitReader(c.R.Body, 1<<16)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	// A recipient chats in the owner's agent project without access to
	// it; their conversations are theirs alone (ownsSession).
	if !shared && !requireAgentProjectAccess(c, p) {
		return
	}
	if !body.New {
		// Serialised with a Team task opening the same chat
		// (openMainChatFor), so the two open one main chat.
		unlock := lockMainChat(actorID(c), p.ID)
		defer unlock()
		if s, ok := mainSessionOf(actorID(c), p.ID); ok {
			c.JSON(http.StatusOK, map[string]string{"session_id": s.ID})
			return
		}
	}
	id, err := createTeamAgentSession(c, p, !body.New)
	if err != nil {
		log.Ctx(c.Context()).Error().Err(err).Str("agent", p.ID).Msg("team agent chat: create session")
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"session_id": id})
}

// createTeamAgentSession mirrors startNewSession minus the first message:
// the Agents app opens the chat empty and the user types into it.
func createTeamAgentSession(c *tool.Ctx, p entity.AgentPersona, main bool) (string, error) {
	return createTeamAgentSessionID(c, p, main, uuid.New().String(), session.OriginUI)
}

// createTeamAgentSessionID is createTeamAgentSession under a chosen id and
// origin — a Slack thread a schedule answers into is keyed by its thread.
func createTeamAgentSessionID(c *tool.Ctx, p entity.AgentPersona, main bool, id string, origin session.Origin) (string, error) {
	return createAgentChat(c.Context(), actorID(c), p, main, id, origin, agentChatSetup{
		target: func(projectID string) (string, string) { return resolveSessionTarget(c, "", "", projectID) },
		created: func(id, label string) {
			extras := agentCreatedExtras(p, label, actorName(c), "", connectorLabeler(c), "chat")
			emitSystemEvent(id, store.KindAgentCreated, agentCreatedText(label, extras["created_by"], "", extras["grants_summary"]), extras)
		},
	})
}

// agentChatSetup is what creating an agent chat reads off whoever asked
// for it: the provider with neither the project nor the owner naming one,
// and the agent_created chip of an owner's new main chat (nil: none).
type agentChatSetup struct {
	target  func(projectID string) (prov, modelID string)
	created func(id, label string)
}

// createAgentChat is createTeamAgentSessionID for actor without a request:
// a Team task opens a recipient's main chat through it too.
func createAgentChat(ctx context.Context, actor string, p entity.AgentPersona, main bool, id string, origin session.Origin, setup agentChatSetup) (string, error) {
	projectID := p.ProjectID
	if projectID != "" {
		if _, ok := globalMgr.Registry().Project(projectID); !ok {
			// The project was deleted under the agent: chat unscoped
			// rather than refuse — the persona text is gone either way.
			projectID = ""
		}
	}
	prov, modelID := setup.target(projectID)
	// A share recipient's chat runs on the owner's choice, never on the
	// recipient's own provider list (which the provider gate may narrow):
	// with no project default, it follows the owner's main chat.
	if actor != "" && actor != p.OwnerUserID && !projectHasProvider(projectID) {
		if prov2, model2, ok := mainChatProvider(p.OwnerUserID, p.ID); ok {
			prov, modelID = prov2, model2
		}
	}
	if key, ok := remoteProviderKey(p); ok {
		prov, modelID = key, ""
	}
	presetName := "default"
	label := agentChatLabel(projectID, p.Handle)
	if projectID != "" {
		if proj, ok := globalMgr.Registry().Project(projectID); ok && proj.Meta.Defaults.Preset != "" {
			presetName = proj.Meta.Defaults.Preset
		}
	}
	if _, err := globalMgr.CreateSession(ctx, session.CreateOptions{
		ID:        id,
		ProjectID: projectID,
		Origin:    origin,
		Preset:    presetName,
		UserID:    actor,
		AgentID:   p.ID,
		AgentMain: main,
	}); err != nil {
		return "", err
	}
	if err := globalMgr.AddAgent(id, "main", prov); err != nil {
		return "", err
	}
	if modelID != "" {
		if err := session.SetModelID(globalLayout, id, "main", modelID); err != nil {
			log.Ctx(ctx).Warn().Msgf("team agent chat set model id: %s", err.Error())
		}
	}
	// A new main chat opens on the agent's arrival, so its first turn is
	// the agent_created chip — the owner's only: it names the agent's
	// access, which a share recipient does not see.
	if main && p.OwnerUserID == actor && setup.created != nil {
		setup.created(id, label)
	}
	// Titled after the agent so its conversations read as the agent's in
	// the ordinary session list too. Best-effort: an untitled session is
	// still a working one.
	if sess, ok := globalMgr.Registry().Session(id); ok {
		sess.Meta.Label = label
		sess.Meta.TitleCustom = true
		if err := session.SaveMeta(globalLayout, id, sess.Meta); err == nil {
			_ = globalMgr.RefreshSession(id)
		}
	}
	return id, nil
}

// agentChatLabel is the title an agent's chat opens with: its project's
// name, else its handle. Never another chat's title, which the agent may
// have retitled after the case it was working on.
func agentChatLabel(projectID, handle string) string {
	if projectID != "" {
		if proj, ok := globalMgr.Registry().Project(projectID); ok && proj.Meta.Name != "" {
			return proj.Meta.Name
		}
	}
	return handle
}

// projectHasProvider reports whether projectID names a default provider.
func projectHasProvider(projectID string) bool {
	if projectID == "" {
		return false
	}
	p, err := project.Load(globalLayout, projectID)
	return err == nil && strings.TrimSpace(p.Meta.Defaults.Provider) != ""
}

// mainChatProvider is the provider and model of ownerID's main chat with
// agentID, false when they have none.
func mainChatProvider(ownerID, agentID string) (string, string, bool) {
	s, ok := mainSessionOf(ownerID, agentID)
	if !ok {
		return "", "", false
	}
	for _, a := range s.Agents {
		if a.Name == "main" && a.Provider != "" {
			return a.Provider, a.ModelID, true
		}
	}
	return "", "", false
}

// apiTeamAgentRead handles POST /api/team/agents/{id}/read: the owner opened
// the agent's chat, so what it has said so far is read.
func apiTeamAgentRead(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, shared, ok := loadChatTeamAgent(c)
	if !ok {
		return
	}
	now := time.Now().UTC()
	mark := func() error { return globalTeam.MarkRead(c.Context(), p.ID, now) }
	if shared {
		mark = func() error { return globalTeam.MarkShareRead(c.Context(), p.ID, actorID(c), now) }
	}
	if err := mark(); err != nil {
		c.JSON(teamAgentSaveStatus(err), map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"status": "ok", "last_read_at": now})
}

// apiTeamAgentSessions handles GET /api/team/agents/{id}/sessions: the
// caller's own chats with the agent, newest first. With scope=all it
// answers teamAgentSessionsAll instead — every chat of the agent that
// belongs to someone it is shared with right now (its owner and each
// recipient) — open to the owner and to current recipients only; anyone
// else gets 403.
func apiTeamAgentSessions(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	uid := actorID(c)
	if c.Query("scope") != "all" {
		p, _, ok := loadChatTeamAgent(c)
		if !ok {
			return
		}
		live := teamTurnsNow()
		names := shareUserNames([]string{uid})
		out := make([]TeamAgentSessionItem, 0)
		for _, s := range agentSessions(uid, p.ID) {
			out = append(out, teamAgentSessionItem(s, uid, names, live))
		}
		c.JSON(http.StatusOK, out)
		return
	}
	p, err := globalTeam.Get(c.Context(), c.PathValue("id"))
	if errors.Is(err, team.ErrNotFound) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "agent not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	_, recipient := sharedWithCaller(c, p)
	if uid == "" || (uid != p.OwnerUserID && !recipient) {
		c.JSON(http.StatusForbidden, map[string]string{"error": "this agent's chats are not shared with you"})
		return
	}
	shared := recipient
	// A recipient with chat history off sees their own chats only, with
	// no tabs: nobody else's chat is listed, not even its title.
	if recipient && !chatHistoryOpen(c.Context(), p, uid) {
		shared = false
	}
	if !recipient && shareBlockOf(p) == "" && !p.Disabled {
		if shared, err = globalTeam.IsShared(c.Context(), p.ID); err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	// Whose chats count: the caller's own always; anyone else's only
	// while the agent is shared and they are one of its people.
	member := map[string]bool{uid: true}
	var chats []session.Session
	for _, s := range globalMgr.Registry().Sessions() {
		if s.Meta.AgentID != p.ID || s.Meta.GroupSessionID != "" || s.Meta.UserID == "" {
			continue
		}
		// Someone else's chat is listed only when it is a web chat, the
		// kind ownsSession opens through the share (uiAgentChat); their
		// Slack or channel chats are neither openable nor listed.
		if s.Meta.UserID != uid && s.Meta.Origin != session.OriginUI {
			continue
		}
		if s.Meta.UserID != uid && shareCrossesProject(s, p) {
			// Decided per chat: a ticket chat in a project the caller
			// cannot open stays out, without hiding the person's others.
			if shared && agentChatViewer(c.Context(), uid, s, p) {
				member[s.Meta.UserID] = true
				chats = append(chats, s)
			}
			continue
		}
		m, seen := member[s.Meta.UserID]
		if !seen {
			m = shared && agentChatViewer(c.Context(), uid, s, p)
			member[s.Meta.UserID] = m
		}
		if m {
			chats = append(chats, s)
		}
	}
	sort.Slice(chats, func(i, j int) bool { return chats[i].Meta.LastActive.After(chats[j].Meta.LastActive) })
	ids := make([]string, 0, len(member))
	for id, m := range member {
		if m {
			ids = append(ids, id)
		}
	}
	names := shareUserNames(ids)
	live := teamTurnsNow()
	out := teamAgentSessionsAll{Shared: shared, Sessions: make([]TeamAgentSessionItem, 0, len(chats))}
	for _, s := range chats {
		out.Sessions = append(out.Sessions, teamAgentSessionItem(s, uid, names, live))
	}
	c.JSON(http.StatusOK, out)
}

// teamAgentSessionItem is one row of the Chats drawer.
func teamAgentSessionItem(s session.Session, viewer string, names map[string]string, live teamLive) TeamAgentSessionItem {
	name := names[s.Meta.UserID]
	if name == "" {
		name = s.Meta.UserID
	}
	it := TeamAgentSessionItem{
		ID: s.ID, Label: s.Meta.Label, LastActive: timePtr(s.Meta.LastActive),
		AgentMain: s.Meta.AgentMain, Status: string(s.Meta.Status),
		Lifecycle: live.lifecycles[s.ID], Participants: s.Meta.PeopleCount(),
		OwnerUserID: s.Meta.UserID, OwnerName: name, Mine: s.Meta.UserID == viewer,
	}
	if s.Meta.TicketID != "" && s.Meta.ProjectID != "" {
		it.TicketID, it.TicketProjectID, it.TicketProjectName = s.Meta.TicketID, s.Meta.ProjectID, s.Meta.ProjectID
		if globalMgr != nil {
			if p, ok := globalMgr.Registry().Project(s.Meta.ProjectID); ok && p.Meta.Name != "" {
				it.TicketProjectName = p.Meta.Name
			}
		}
	}
	return it
}

// ownCaptain is uid's own Captain when they have one that can run: a
// ticket chat started in Team › Tickets answers as it.
func ownCaptain(ctx context.Context, uid string) (entity.AgentPersona, bool) {
	if globalTeam == nil || uid == "" {
		return entity.AgentPersona{}, false
	}
	rows, err := globalTeam.List(ctx, uid)
	if err != nil {
		return entity.AgentPersona{}, false
	}
	return captainIn(rows)
}

// ticketResponder is who answers a chat started from Team › Tickets: the
// caller's own enabled agent whose project the ticket is in, else their
// Captain. A ticket in an agent's project then gets that agent, not a
// Captain working out of someone else's folder.
func ticketResponder(ctx context.Context, uid, projectID string) (entity.AgentPersona, bool) {
	if globalTeam == nil || uid == "" {
		return entity.AgentPersona{}, false
	}
	rows, err := globalTeam.List(ctx, uid)
	if err != nil {
		return entity.AgentPersona{}, false
	}
	if projectID != "" {
		for _, p := range rows {
			if p.ProjectID == projectID && !p.Disabled {
				return p, true
			}
		}
	}
	return captainIn(rows)
}

// captainIn is the enabled Captain among rows, if any.
func captainIn(rows []entity.AgentPersona) (entity.AgentPersona, bool) {
	for _, p := range rows {
		if p.IsCaptain && !p.Disabled {
			return p, true
		}
	}
	return entity.AgentPersona{}, false
}

// teamMainMu serialises main-chat moves, so an agent never ends up with
// two main chats.
var teamMainMu sync.Mutex

// apiTeamAgentSetMain handles POST /api/team/agents/{id}/main
// {session_id}: one of the caller's chats with the agent becomes its main
// chat — where @mentions, schedules to "Main chat" and opening the agent
// land. The old main chat stays as an ordinary chat.
func apiTeamAgentSetMain(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, shared, ok := loadChatTeamAgent(c)
	if !ok {
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(io.LimitReader(c.R.Body, 1<<16)).Decode(&body); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	if !shared && !requireAgentProjectAccess(c, p) {
		return
	}
	teamMainMu.Lock()
	defer teamMainMu.Unlock()
	// Only the caller's own chats with this agent: a recipient's chats
	// are not the owner's, and the other way round.
	chats := agentSessions(actorID(c), p.ID)
	found := false
	for _, s := range chats {
		found = found || s.ID == body.SessionID
	}
	if !found {
		c.JSON(http.StatusNotFound, map[string]string{"error": "chat not found"})
		return
	}
	// The old main is cleared before the new one is set: a failure in
	// between leaves no main chat (the next open makes one), never two.
	for _, want := range []bool{false, true} {
		for _, s := range chats {
			if (s.ID == body.SessionID) != want || s.Meta.AgentMain == want {
				continue
			}
			s.Meta.AgentMain = want
			if err := session.SaveMeta(globalLayout, s.ID, s.Meta); err != nil {
				log.Ctx(c.Context()).Error().Err(err).Str("agent", p.ID).Msg("team agent set main chat")
				c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			_ = globalMgr.RefreshSession(s.ID)
		}
	}
	c.JSON(http.StatusOK, map[string]string{"session_id": body.SessionID})
}

// validateTeamHandle is team.ValidateHandle plus one rule the team package
// cannot see: a handle may not equal a sub-agent role key, or "@handle"
// would mean two different things to the mention router.
func validateTeamHandle(ctx context.Context, handle string) error {
	if err := team.ValidateHandle(handle); err != nil {
		return err
	}
	if globalDelegation != nil && globalDelegation.Repo != nil {
		if p, err := globalDelegation.Repo.GetProfile(ctx, handle); err == nil && p != nil {
			return fmt.Errorf("handle %q is already a sub-agent role; pick another", handle)
		}
	}
	return nil
}

// teamAccessHistoryItem is one row of Settings › Access › History.
type teamAccessHistoryItem struct {
	ID        string    `json:"id"`
	Actor     string    `json:"actor"`
	Status    string    `json:"status"`
	Diff      []string  `json:"diff"`
	DecidedBy string    `json:"decided_by,omitempty"`
	At        time.Time `json:"at"`
}

// apiTeamAgentAccessHistory handles GET /api/team/agents/{id}/access-history:
// the agent's latest access changes, newest first.
func apiTeamAgentAccessHistory(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, ok := loadOwnTeamAgent(c)
	if !ok {
		return
	}
	rows, err := globalTeam.AccessHistory(c.Context(), p.ID, team.HistoryLimit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := make([]teamAccessHistoryItem, 0, len(rows))
	for _, r := range rows {
		var ch team.AccessChange
		_ = json.Unmarshal([]byte(r.Change), &ch)
		if ch.Diff == nil {
			ch.Diff = []string{}
		}
		out = append(out, teamAccessHistoryItem{ID: r.ID, Actor: r.Actor, Status: r.Status, Diff: ch.Diff, DecidedBy: r.DecidedBy, At: r.At})
	}
	c.JSON(http.StatusOK, map[string]any{"items": out})
}

// applyToolSettings copies the Tools & features and Skills fields of req
// onto p, answering 400 (and false) for an unknown tool or a Bash rule
// that could chain a second command.
func applyToolSettings(c *tool.Ctx, p *entity.AgentPersona, req teamAgentWriteReq) bool {
	if req.SuggestedPrompts != nil {
		prompts, err := team.NormalizeSuggestedPrompts(*req.SuggestedPrompts)
		if err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return false
		}
		p.SuggestedPrompts = team.EncodeSuggestedPrompts(prompts)
	}
	if req.AllowedNativeTools != nil {
		if err := team.ValidateNativeTools(*req.AllowedNativeTools); err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return false
		}
		p.AllowedNativeTools = team.EncodeNativeTools(*req.AllowedNativeTools)
	}
	if req.BashRules != nil {
		rules := make([]team.BashRule, 0, len(*req.BashRules))
		for i, r := range *req.BashRules {
			if err := team.ValidateBashRule(r); err != nil {
				c.JSON(http.StatusBadRequest, map[string]any{"error": err.Error(), "index": i})
				return false
			}
			rules = append(rules, team.BashRule{Pattern: strings.TrimSpace(r.Pattern), Scope: strings.TrimSpace(r.Scope)})
		}
		p.BashRules = team.EncodeBashRules(rules)
	}
	if req.DisabledSkills != nil {
		names := slices.DeleteFunc(slices.Clone(*req.DisabledSkills), skillsync.IsRequiredSkill)
		p.DisabledSkills = team.EncodeSkillNames(names)
	}
	return true
}

// apiTeamAgentSkills handles GET /api/team/agents/{id}/skills: the skills
// the agent's spawns see — its project's own, the global and the built-in
// ones — each with whether the agent has it switched off and its uses.
func apiTeamAgentSkills(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, ok := loadOwnTeamAgent(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, agentSkillsView(c.Context(), p))
}

// setProviderLock stores agent p's "Provider in chats" setting
// (team.LocksProvider) in both of its fields, so they never disagree.
func setProviderLock(p *entity.AgentPersona, lock bool) {
	allow := !lock
	p.AllowProviderSwitch = &allow
	pol := team.DecodeSessionPolicy(p.SessionPolicy)
	pol.ForceDefaultProvider = lock
	p.SessionPolicy = team.EncodeSessionPolicy(pol)
}
