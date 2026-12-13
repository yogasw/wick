package entity

import "time"

// AgentPersona is one agent in the Agents app: a named, chat-able identity
// owned by one user and backed by a project.
//
// The persona text itself (name, icon, description, system prompt,
// provider) is NOT stored here — it is read from the project the agent
// points at, so switching ProjectID switches the persona and there is no
// copy that can go stale. This row only carries what a project has no
// place for: the handle, the tagline, the Captain flag, and the access the
// owner hands the agent.
//
// Access is a NARROWING list over the owner's own reach. AllowedConnectors
// can never grant a connector, account or operation the owner cannot use
// themselves; the MCP layer intersects it with the owner's visibility on
// every call (see team.Scope).
//
// Each row is one agent in a user's Team (package internal/agents/team).
// The AgentPersona name and the agent_personas table are kept as-is so
// existing data needs no migration.
type AgentPersona struct {
	ID          string `gorm:"primaryKey;type:varchar(64)" json:"id"`
	OwnerUserID string `gorm:"type:varchar(64);not null;index:idx_persona_owner_handle,unique,priority:1" json:"owner_user_id"`
	// Handle is the @mention name, lowercase-kebab, unique per owner.
	Handle    string `gorm:"type:varchar(64);not null;index:idx_persona_owner_handle,unique,priority:2" json:"handle"`
	ProjectID string `gorm:"type:varchar(64);not null;default:''" json:"project_id"`
	// Kind is "" for an agent wick runs itself and "a2a-remote" for an
	// agent of another system reached over A2A (package a2aremote), whose
	// project only holds its transcript.
	Kind string `gorm:"type:varchar(16);not null;default:''" json:"kind"`
	// Tagline is the short label people know the agent by ("The Critic",
	// "Log Hunter"), shown beside its name. "" = none. A project has no
	// field for it, so it lives on the row.
	Tagline string `gorm:"type:varchar(64);not null;default:''" json:"tagline"`
	// IsCaptain marks the owner's main agent. At most one per owner; the
	// store enforces it on save.
	IsCaptain bool `gorm:"not null;default:false" json:"is_captain"`

	// AllowedConnectors is a JSON array of team.ConnectorGrant. Empty
	// array = no connector at all (deny by default).
	AllowedConnectors string `gorm:"type:text;not null;default:'[]'" json:"allowed_connectors"`
	// IncludeNewConnectors grants, with read-only ops, every connector the
	// owner gains later without editing the checklist.
	IncludeNewConnectors bool `gorm:"not null;default:false" json:"include_new_connectors"`
	// AccessMode is team.AccessChoose (the checklist above) or
	// team.AccessOwner ("Same as me": every connector the owner reaches,
	// with write ops). The stored checklist is kept either way.
	AccessMode string `gorm:"type:varchar(16);not null;default:'choose'" json:"access_mode"`
	// Features is a JSON object of team.Features (which conversation
	// rail panels the agent's chat shows).
	Features string `gorm:"type:text;not null;default:'{}'" json:"features"`
	// AllowedNativeTools is a JSON array of the provider-native tools the
	// agent may call (team.NativeTools). "" is a row saved before the
	// column existed and keeps every tool on, so an upgrade changes no
	// running agent; a new agent is stored with team.DefaultNativeTools.
	AllowedNativeTools string `gorm:"type:text;not null;default:''" json:"allowed_native_tools"`
	// BashRules is a JSON array of team.BashRule: the commands Bash may
	// run without asking. Anything else goes to the approval gate.
	BashRules string `gorm:"type:text;not null;default:'[]'" json:"bash_rules"`
	// DisabledSkills is a JSON array of skill names the agent's spawns
	// leave out of the skill catalog.
	DisabledSkills string `gorm:"type:text;not null;default:'[]'" json:"disabled_skills"`
	// Avatar is a JSON object of team.Avatar (shape + color).
	Avatar string `gorm:"type:text;not null;default:'{}'" json:"avatar"`

	// RunAs picks whose connector access the agent's spawns run with:
	// "caller" (the human who triggered the turn, the owner when none did)
	// or "owner" (always the owner). See team.SpawnIdentity.
	RunAs string `gorm:"type:varchar(16);not null;default:'caller'" json:"run_as"`
	// UseGlobalPrompt is no longer read: every Team spawn now carries the
	// shared system_prompt, with system_prompt_team added after it. Kept
	// so stored rows and API clients that still send it keep working.
	UseGlobalPrompt bool `gorm:"not null;default:false" json:"use_global_prompt"`

	// MentionFrom is who may hand this agent a turn over the Team link:
	// "all" (every agent of the owner), "captain", "list" (MentionAllow)
	// or "off". A person's @mention is never filtered by it. "" = all.
	// See teamlink.Peer.AcceptsFrom.
	MentionFrom string `gorm:"type:varchar(16);not null;default:'all'" json:"mention_from"`
	// MentionAllow is a JSON array of agent ids, read when MentionFrom is
	// "list".
	MentionAllow string `gorm:"type:text;not null;default:'[]'" json:"mention_allow"`
	// ReachAllow is a JSON array of agent ids that may message ANY
	// top-level session of this agent with chat=, including a Slack
	// thread session run as another person (a validator correcting the
	// agent's thread). "[]" = only the default chat= rules.
	ReachAllow string `gorm:"type:text;not null;default:'[]'" json:"reach_allow"`
	// MaxHops caps the agent-to-agent turns of an exchange this agent
	// takes part in (1..teamlink.MaxHopsCeiling); the smallest cap of the
	// agents involved wins. 0 = teamlink.DefaultMaxHops.
	MaxHops int `gorm:"not null;default:0" json:"max_hops"`

	// ManageAgents lets the agent run the agents.* ops (list, create,
	// edit persona, propose access) on its owner's other agents. nil =
	// never set: on for the Captain, off for everyone else (see
	// team.ManagesAgents). A sub-agent never inherits it.
	ManageAgents *bool `json:"manage_agents"`
	// CaptainCan is a JSON object of team.CaptainCan: what the Captain
	// may do to THIS agent. "{}" reads as the defaults.
	CaptainCan string `gorm:"type:text;not null;default:'{}'" json:"captain_can"`
	// CaptainPolicy is a JSON object of team.CaptainPolicy, read on the
	// Captain only: whether its access proposals skip the owner's card.
	// "{}" = every proposal waits.
	CaptainPolicy string `gorm:"type:text;not null;default:'{}'" json:"captain_policy"`

	// AdminAccess is how far the agent may act on the host when a wick
	// admin asks: "off" (the default rules), "admin" or "full_host" (see
	// team.AdminAccessOff and friends). Only a wick admin can change it.
	AdminAccess string `gorm:"type:varchar(16);not null;default:'off'" json:"admin_access"`

	Disabled bool `gorm:"not null;default:false" json:"disabled"`
	// SessionPolicy is a JSON object of team.SessionPolicy: how the
	// agent's main chat is compacted. "{}" = provider default.
	SessionPolicy string `gorm:"type:text;not null;default:'{}'" json:"session_policy"`
	// SuggestedPrompts is a JSON array of team.SuggestedPrompt (at most
	// four): the prompt chips of the agent's Slack agent view and of an
	// empty web chat.
	SuggestedPrompts string `gorm:"type:text;not null;default:'[]'" json:"suggested_prompts"`
	// AllowProviderSwitch lets the agent's chat pick another provider or
	// model from the composer. nil = never set: see
	// team.AllowsProviderSwitch for the default.
	AllowProviderSwitch *bool `json:"allow_provider_switch"`
	// ChannelShowTeammates: the agent's channels (Slack, Telegram…) name
	// the teammates it waits on. Off = they see one agent working, and its
	// answers name no teammate. nil = never set: on
	// (team.ShowsTeammatesInChannels).
	ChannelShowTeammates *bool `json:"channel_show_teammates"`
	// ChannelHideInterim: the line the agent writes while its teammates
	// work (after team_message) stays out of its channels; the final
	// answer always posts. nil = never set: on (team.HidesInterimInChannels).
	ChannelHideInterim *bool `json:"channel_hide_interim"`
	// StopAfterTeamTask: once this agent answered a task another agent
	// handed it, its process stops right away instead of idling until the
	// idle timeout, so team exchanges do not pile up processes. nil = never
	// set: on (team.StopsAfterTeamTask).
	StopAfterTeamTask *bool `json:"stop_after_team_task"`
	// LastReadAt is when the owner last opened the agent's chat in the
	// Team app; activity on the main session after it reads as unread.
	// nil = never opened. Only the owner chats an agent from the app, so
	// one column is the per-(user, agent) read mark. Written by
	// Store.MarkRead alone — a settings save never touches it.
	LastReadAt *time.Time `json:"last_read_at"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// TableName pins the table name so a rename of the struct cannot move it.
func (AgentPersona) TableName() string { return "agent_personas" }
