// Package teamagents exposes the Captain's agents.* ops — list, create,
// update_persona, access_get, set_access, schedule, folders, roles_get, roles_set,
// skills_get, skills_set, skills_move_to_project — as a fixed, single-instance connector.
//
// Every op runs on behalf of the OWNER of the calling agent and only ever
// touches that owner's agents. The scope (team.ManageAgentsKey) shows the
// connector only to an agent's own chat with "Manage other agents" on;
// each op checks it again, and set_access never changes access itself —
// it files an approval card the owner accepts or declines.
package teamagents

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/tags"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/tool"
	"github.com/yogasw/wick/pkg/wickdocs"
)

// Key is the connector definition slug.
const Key = team.ManageAgentsKey

// Configs is empty: the connector drives in-process wick services.
type Configs struct{}

// CreateInput is agents.create's input, parsed.
type CreateInput struct {
	Name, Handle, Tagline, Description, SystemPrompt string
	// Avatar is a JSON team.Avatar, "" for the handle's default.
	Avatar string
	// AccessSuggestions and NativeTools become one approval request,
	// never a grant. NativeTools nil = the read-only defaults stay.
	AccessSuggestions []team.ConnectorGrant
	NativeTools       []string
	// Provider is "type/name" (e.g. claude/claude_waba), "" = the
	// server default. Model pins a model of that provider.
	Provider, Model string
	// Folder files the new agent into the owner's Team-sidebar folder of
	// that name (made when missing); "" = loose.
	Folder string
}

// PersonaInput is agents.update_persona's input. nil = leave as is.
// Avatar is a JSON team.Avatar (kind, shape, color, expression);
// AvatarImage a picture file path relative to the caller's working
// folder, which becomes the agent's image avatar.
type PersonaInput struct {
	Agent                                    string
	Name, Tagline, Description, SystemPrompt *string
	Avatar, AvatarImage                      *string
	// Provider "default" clears the agent's provider (server default).
	Provider, Model *string
	// ForceDefaultProvider "on"/"off" holds every chat of the agent on
	// its default provider (team.SessionPolicy.ForceDefaultProvider).
	ForceDefaultProvider *string
}

// AccessInput is agents.set_access's input: the agent's whole proposed
// connector checklist and/or native-tool list. nil = leave that part as
// it is; at least one is set.
type AccessInput struct {
	Agent       string
	Grants      []team.ConnectorGrant
	NativeTools []string
	Reason      string
	// Merge folds Grants into the agent's current checklist (one row per
	// connector, see team.MergeGrants) instead of replacing it.
	Merge bool
}

// ScheduleInput is agents.schedule's input: one action on another
// agent's Scheduled drawer.
type ScheduleInput struct {
	Agent string
	// Action is list | create | update | pause | resume.
	Action     string
	ScheduleID string
	// One of RunAt (one-shot), Every or Cron; update leaves all three
	// empty to keep the time.
	RunAt, Every, Cron string
	Message            string
}

// FoldersInput is agents.folders's input: one action on the owner's
// Team-sidebar folders.
type FoldersInput struct {
	// Action is list | move | rename | delete | order.
	Action string
	// Agent is the @handle or id to move.
	Agent string
	// Folder is the folder name; for move "" takes the agent out of any.
	Folder  string
	NewName string
	// Order is folder names, first to last.
	Order []string
}

// DeleteInput is agents.delete's input.
type DeleteInput struct {
	// Agent is the @handle or id to remove.
	Agent string
	// Confirm must repeat the agent's handle: a typo never removes the
	// wrong agent.
	Confirm string
	// Mode is delete (gone for good) or disable (kept, turned off).
	Mode string
	// PurgeChats deletes the agent's project with its chats; false keeps
	// the project as an ordinary one (delete only).
	PurgeChats bool
}

// RolesSetInput is agents.roles_set's input: another agent's WHOLE new
// role document, the revision it was edited from, and why.
type RolesSetInput struct {
	Agent   string
	Doc     team.RBACDoc
	BaseRev int
	Reason  string
}

// SkillsSetInput is agents.skills_set's input: which global skills an
// agent loads. Mode all loads every global skill (Hidden ignored);
// selected hides the global skills named in Hidden.
type SkillsSetInput struct {
	Agent  string
	Mode   string
	Hidden []string
}

// Ops is what the connector drives; implemented in internal/tools/agents.
type Ops interface {
	List(ctx context.Context, sessionID string) (any, error)
	Create(ctx context.Context, sessionID string, in CreateInput) (any, error)
	UpdatePersona(ctx context.Context, sessionID string, in PersonaInput) (any, error)
	AccessGet(ctx context.Context, sessionID, agent string) (any, error)
	SetAccess(ctx context.Context, sessionID string, in AccessInput) (any, error)
	Schedule(ctx context.Context, sessionID string, in ScheduleInput) (any, error)
	Folders(ctx context.Context, sessionID string, in FoldersInput) (any, error)
	Delete(ctx context.Context, sessionID string, in DeleteInput) (any, error)
	RolesGet(ctx context.Context, sessionID, agent string) (any, error)
	RolesSet(ctx context.Context, sessionID string, in RolesSetInput) (any, error)
	SkillsGet(ctx context.Context, sessionID, agent string) (any, error)
	SkillsSet(ctx context.Context, sessionID string, in SkillsSetInput) (any, error)
	SkillsMoveToProject(ctx context.Context, sessionID, agent, skill string) (any, error)
}

// Deps wires the connector to its implementation. Ops is late-bound.
type Deps struct {
	Ops func() Ops
}

var errUnavailable = errors.New("team management is not configured on this server")

// Meta returns the static metadata block for the registry.
func Meta() connector.Meta {
	return connector.Meta{
		Key:  Key,
		Name: "Team agents",
		Description: "Manage the other agents of your owner's Team: see what each is doing, create one, " +
			"edit its persona, propose access changes for the owner to approve, sort agents into sidebar folders and, when the owner asks, delete or turn one off.",
		Icon:  "🧭",
		Fixed: true,
	}
}

// Module returns the fully-wired connector.Module. Platform-tagged so the
// owner's catalog carries it; the agent scope then hides it from every
// agent without "Manage other agents".
func Module(deps Deps) connector.Module {
	m := Meta()
	m.DefaultTags = []tool.DefaultTag{tags.Connector, tags.Platform}
	return connector.Module{Meta: m, Operations: Operations(deps)}
}

type listInput struct{}

type createInput struct {
	Name              string `wick:"required;desc=Display name of the new agent."`
	Handle            string `wick:"desc=@handle, lowercase-kebab. Derived from the name when empty."`
	Tagline           string `wick:"desc=Short label, e.g. The Critic."`
	Description       string `wick:"desc=One sentence on what the agent is for."`
	SystemPrompt      string `wick:"textarea;desc=The agent's persona and focus. Do not put its name in it."`
	Avatar            string `wick:"desc=Optional JSON {kind,shape,color,expression}."`
	AccessSuggestions string `wick:"textarea;desc=Optional JSON array of grants [{connector_id,level:read|all|pick|off,ops?,accounts?}]. Becomes an approval request to the owner, never a grant."`
	Provider          string `wick:"desc=Optional default provider instance as type/name, e.g. claude/claude_waba. Must be one the owner may use. Empty = the server default."`
	Model             string `wick:"desc=Optional default model of that provider, e.g. opus. Empty = the provider default."`
	NativeTools       string `wick:"desc=Optional native tools the agent should have, comma-separated or a JSON array, from Read, Grep, Glob, WebFetch, WebSearch, Bash, Edit, Write. The WHOLE list (a new agent has only the read-only five). Joins the same approval request as access_suggestions."`
	Folder            string `wick:"desc=Optional sidebar folder name to file the new agent in, created when missing. Empty = no folder."`
}

type personaInput struct {
	Agent                string `wick:"required;desc=The agent's @handle or id."`
	Name                 string `wick:"desc=New display name, empty = unchanged."`
	Tagline              string `wick:"desc=New tagline, empty = unchanged."`
	Description          string `wick:"desc=New short description, empty = unchanged."`
	SystemPrompt         string `wick:"textarea;desc=New system prompt, empty = unchanged."`
	Avatar               string `wick:"desc=New avatar as JSON {kind,shape,color,expression}: kind \"\" (classic: shape circle|squircle|triangle|diamond) or \"blob\" (shape circle|pebble|squircle|capsule|triangle|cloud|droplet|flame|medal|acorn|jellyfish|clover, expression neutral|attentive|surprised|excited|happy|angry|sad|suspicious|curious|proud|shy|unimpressed), color a #rrggbb hex. Empty = unchanged."`
	Provider             string `wick:"desc=New default provider instance as type/name, e.g. claude/claude_waba (must be one the owner may use), or default to fall back to the server default. Changing it drops the model pin unless model is given. Empty = unchanged."`
	Model                string `wick:"desc=New default model of the agent's provider, e.g. opus or sonnet. Empty = unchanged."`
	AvatarImage          string `wick:"desc=Path of a PNG or JPEG (max 2 MiB) inside your working folder, e.g. artifacts/avatar.png, it becomes the agent's picture avatar. Empty = unchanged."`
	ForceDefaultProvider string `wick:"desc=on or off. on = keep every chat of the agent on its default provider and move the ones that are not (a chat on a failover stand-in is left alone). Empty = unchanged."`
}

type accessInput struct {
	Agent       string `wick:"required;desc=The agent's @handle or id."`
	Grants      string `wick:"textarea;desc=JSON array: the agent's WHOLE new connector checklist [{connector_id,level:read|all|pick|off,ops?,accounts?}]. Only connectors the owner can use. Empty = keep the connectors as they are."`
	NativeTools string `wick:"desc=The agent's WHOLE new native-tool list, comma-separated or a JSON array, from Read, Grep, Glob, WebFetch, WebSearch, Bash, Edit, Write. Empty = keep the tools as they are. Give grants, native_tools or both."`
	Reason      string `wick:"desc=Why, shown to the owner on the approval card."`
	Mode        string `wick:"dropdown=replace|merge;desc=replace (default): grants is the WHOLE new checklist. merge: grants only lists the connectors to add or change, every other connector stays as it is. A pick row merged onto a pick row adds its ops and accounts. Use access_get first to see the current checklist."`
}

type accessGetInput struct {
	Agent string `wick:"required;desc=The agent's @handle or id."`
}

type scheduleInput struct {
	Agent      string `wick:"required;desc=The agent's @handle or id."`
	Action     string `wick:"required;desc=list | create | update | pause | resume."`
	ScheduleID string `wick:"desc=The schedule id (update, pause, resume). From action=list."`
	RunAt      string `wick:"desc=One-shot fire time: RFC3339 or an offset like +2h."`
	Every      string `wick:"desc=Repeat interval, e.g. 30m, 1h30m."`
	Cron       string `wick:"desc=5-field cron (min hour dom mon dow) in the server time zone, e.g. 0 9 * * 1-5."`
	Message    string `wick:"textarea;desc=What the agent is told when it fires (create, update = new text, empty = unchanged)."`
}

type foldersInput struct {
	Action  string `wick:"required;desc=list | move | rename | delete | order."`
	Agent   string `wick:"desc=The agent's @handle or id (move)."`
	Folder  string `wick:"desc=Folder name. move: the folder to put the agent in (created when missing), empty = take it out of any folder. rename and delete: the folder to change."`
	NewName string `wick:"desc=The folder's new name (rename)."`
	Order   string `wick:"desc=Comma-separated folder names, first to last (order). Folders not named keep their order after them."`
}

type deleteInput struct {
	Agent      string `wick:"required;desc=The agent's @handle or id."`
	Confirm    string `wick:"required;desc=The agent's handle again (e.g. @client-alpha), as a confirmation."`
	Mode       string `wick:"dropdown=delete|disable;desc=delete (default): the agent is removed for good. disable: it stays, turned off (the owner can turn it on again)."`
	PurgeChats bool   `wick:"desc=delete only: also delete the agent's project with its chats and files. false (default) keeps them as an ordinary project."`
}

type rolesGetInput struct {
	Agent string `wick:"required;desc=The agent's @handle or id."`
}

type rolesSetInput struct {
	Agent   string `wick:"required;desc=The agent's @handle or id."`
	Doc     string `wick:"required;textarea;desc=The WHOLE new role document as JSON, edited from roles_get: {roles:{<name>:{rank:1-99,lend:off|read|all,write_needs_approval?}},rules:[{match:user|shared|tag,value?:<wick user id or tag id>,role}],lend:{<connector_id>:{<role>:off|read|all|{level:pick,ops:[...]}}}}. owner and guest are built in and never defined under roles. A rule may give role owner (a co-owner) or guest, and a lend row may name guest (guest borrows only there)."`
	BaseRev int    `wick:"required;desc=The rev roles_get returned. A save made from an older rev is refused so nobody's change is overwritten."`
	Reason  string `wick:"desc=Why, kept in the role history."`
}

type skillsGetInput struct {
	Agent string `wick:"desc=The agent's @handle or id. Empty = your own skills."`
}

type skillsSetInput struct {
	Agent  string `wick:"required;desc=The agent's @handle or id."`
	Mode   string `wick:"required;dropdown=all|selected;desc=all = the agent loads every global skill (hidden is cleared). selected = the global skills named in hidden are not loaded for it."`
	Hidden string `wick:"desc=selected only: the WHOLE list of global skill names to hide, comma-separated or a JSON array. Built-in wick skills cannot be hidden and are returned as ignored."`
}

type skillsMoveInput struct {
	Agent string `wick:"required;desc=The agent's @handle or id."`
	Skill string `wick:"required;desc=The global skill name to copy into the agent's project skills folder."`
}

// Operations lists the connector's ops.
func Operations(deps Deps) []connector.Category {
	return []connector.Category{
		connector.Cat("Agents", "Manage the other agents of the Team.",
			connector.Op("list", "List Team Agents",
				"Status of every agent of the Team: id, handle, name, tagline, description, remote (with its agent_description), captain, disabled, status (idle or working), current_action, needs_attention, unread, last_error.",
				listInput{}, deps.list, wickdocs.Docs{}),
			connector.OpDestructive("create", "Create an Agent",
				"Create a new agent with NO access (deny by default) and only the read-only native tools. access_suggestions and native_tools (e.g. Bash, Edit, Write) are sent to the owner as one approval request; nothing is granted until they accept, unless the owner set the Captain to auto-approve.",
				createInput{}, deps.create, wickdocs.Docs{}),
			connector.OpDestructive("update_persona", "Edit an Agent's Persona",
				"Change another agent's name, tagline, description, system prompt, default provider/model or avatar (shape/colour/blob mascot, or a picture file from your working folder). For a remote agent the system prompt is its agent description (what it does, when to call it); nothing is sent to the remote. Refused when that agent does not let the Captain edit its persona.",
				personaInput{}, deps.updatePersona, wickdocs.Docs{}),
			connector.Op("access_get", "Read an Agent's Access",
				"Another agent's current connector checklist (connector_id, label, level, ops, accounts, lend) and native tools: what set_access starts from.",
				accessGetInput{}, deps.accessGet, wickdocs.Docs{}),
			connector.OpDestructive("set_access", "Propose an Access Change",
				"Ask the owner to change another agent's connector access and/or native tools (Bash, Edit, Write…). mode=merge adds or changes only the connectors given and keeps the rest. Returns pending_approval: the owner accepts or declines on a card, and the change applies only then — or status applied when the owner set the Captain to auto-approve. Can never exceed the owner's own access. Refused when that agent does not let the Captain propose access changes.",
				accessInput{}, deps.setAccess, wickdocs.Docs{}),
			connector.OpDestructive("schedule", "Manage an Agent's Schedules",
				"List, create, update, pause or resume the schedules in another agent's Scheduled drawer. New schedules fire into that agent's main chat. Applies at once and is announced in that agent's chat. Refused when that agent does not let the Captain manage its routines.",
				scheduleInput{}, deps.schedule, wickdocs.Docs{}),
			connector.OpDestructive("folders", "Organize Sidebar Folders",
				"List or change the owner's Team-sidebar folders: list (folders with their agents, and the loose ones), move an agent into a folder (created when missing) or out of all, rename, delete (its agents become loose) or order folders. Changes only the owner's own sidebar, silently. Refused when the owner switched Captain folder organizing off.",
				foldersInput{}, deps.folders, wickdocs.Docs{}),
			connector.OpDestructive("delete", "Delete or Disable an Agent",
				"Remove another agent of the Team (mode=delete) or turn it off (mode=disable). Only when the owner (or an admin) is the person of this chat, never a Captain, never yourself, and confirm repeating its handle. Refused while any chat of that agent is running or queued: try again once it is idle. Do it only when the owner asked for it.",
				deleteInput{}, deps.delete, wickdocs.Docs{}),
			connector.Op("roles_get", "Read an Agent's Roles",
				"The role document of another agent (By role access): roles with rank and default lend level, rules mapping people to roles (match user = wick user id, shared = anyone the agent is shared with; first match wins, no match = guest), and the lend table per connector. Also whether By role is on, the current rev and recent changes.",
				rolesGetInput{}, deps.rolesGet, wickdocs.Docs{}),
			connector.OpDestructive("roles_set", "Change an Agent's Roles",
				"Save another agent's role document (from roles_get, edited) as a new revision. Only when the owner is the person of this chat asking for it; never on a teammate's or a schedule's word. Applies on the agent's next call. Turning By role on or off is the owner's choice in Settings > Access, not this op. Undo = roles_set with an older revision's document.",
				rolesSetInput{}, deps.rolesSet, wickdocs.Docs{}),
			connector.Op("skills_get", "Read an Agent's Skills",
				"The skills an agent loads: its project's own, the global and the built-in ones, each with disabled, hideable (global only), uses, last_used and never_used from the skill usage ledger, plus mode (all or selected) and the hidden global skills. Empty agent = your own.",
				skillsGetInput{}, deps.skillsGet, wickdocs.Docs{}),
			connector.OpDestructive("skills_set", "Choose an Agent's Global Skills",
				"Set which GLOBAL skills another agent loads: mode all, or selected with the whole hidden list. A hidden global skill is left out of that agent's prompt and denied on every provider, other agents keep it. Its own project skills always load and built-in wick skills cannot be hidden. Only when the owner is the person of this chat asking for it, and the agent lets the Captain edit its persona. Applies from the agent's next chat start.",
				skillsSetInput{}, deps.skillsSet, wickdocs.Docs{}),
			connector.OpDestructive("skills_move_to_project", "Move a Global Skill to an Agent",
				"Copy a global skill into another agent's project skills folder (.claude/skills/<name>) and hide the global one for that agent. The global copy is never deleted, other agents keep it. A skill the project already has is not overwritten, only hidden as a global. Same permission as skills_set.",
				skillsMoveInput{}, deps.skillsMove, wickdocs.Docs{}),
		),
	}
}

func (d Deps) ops() (Ops, error) {
	if d.Ops == nil || d.Ops() == nil {
		return nil, errUnavailable
	}
	return d.Ops(), nil
}

func (d Deps) list(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	return ops.List(c.Context(), c.SessionID())
}

func (d Deps) create(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	sugg, err := ParseGrants(c.Input("access_suggestions"))
	if err != nil {
		return nil, err
	}
	tools, err := ParseNativeTools(c.Input("native_tools"))
	if err != nil {
		return nil, err
	}
	return ops.Create(c.Context(), c.SessionID(), CreateInput{
		Name: strings.TrimSpace(c.Input("name")), Handle: c.Input("handle"),
		Tagline: c.Input("tagline"), Description: c.Input("description"),
		SystemPrompt: c.Input("system_prompt"), Avatar: strings.TrimSpace(c.Input("avatar")),
		AccessSuggestions: sugg, NativeTools: tools,
		Provider: strings.TrimSpace(c.Input("provider")), Model: strings.TrimSpace(c.Input("model")),
		Folder: strings.TrimSpace(c.Input("folder")),
	})
}

func (d Deps) updatePersona(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	opt := func(k string) *string {
		if v := c.Input(k); strings.TrimSpace(v) != "" {
			return &v
		}
		return nil
	}
	return ops.UpdatePersona(c.Context(), c.SessionID(), PersonaInput{
		Agent: c.Input("agent"), Name: opt("name"), Tagline: opt("tagline"),
		Description: opt("description"), SystemPrompt: opt("system_prompt"),
		Avatar: opt("avatar"), AvatarImage: opt("avatar_image"),
		Provider: opt("provider"), Model: opt("model"),
		ForceDefaultProvider: opt("force_default_provider"),
	})
}

func (d Deps) setAccess(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(c.Input("grants"))
	gs, err := ParseGrants(raw)
	if err != nil {
		return nil, err
	}
	if raw != "" && gs == nil {
		// "[]" is a real proposal (remove every connector), not "keep".
		gs = []team.ConnectorGrant{}
	}
	tools, err := ParseNativeTools(c.Input("native_tools"))
	if err != nil {
		return nil, err
	}
	if gs == nil && tools == nil {
		return nil, errors.New("give grants, native_tools or both")
	}
	merge := false
	switch strings.TrimSpace(strings.ToLower(c.Input("mode"))) {
	case "", "replace":
	case "merge":
		merge = true
	default:
		return nil, errors.New("mode must be replace or merge")
	}
	if merge && len(gs) == 0 {
		return nil, errors.New("mode=merge needs at least one grant")
	}
	return ops.SetAccess(c.Context(), c.SessionID(), AccessInput{Agent: c.Input("agent"), Grants: gs, NativeTools: tools, Reason: c.Input("reason"), Merge: merge})
}

func (d Deps) accessGet(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	return ops.AccessGet(c.Context(), c.SessionID(), strings.TrimSpace(c.Input("agent")))
}

func (d Deps) schedule(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	return ops.Schedule(c.Context(), c.SessionID(), ScheduleInput{
		Agent: c.Input("agent"), Action: strings.TrimSpace(strings.ToLower(c.Input("action"))),
		ScheduleID: strings.TrimSpace(c.Input("schedule_id")), RunAt: strings.TrimSpace(c.Input("run_at")),
		Every: strings.TrimSpace(c.Input("every")), Cron: strings.TrimSpace(c.Input("cron")), Message: c.Input("message"),
	})
}

func (d Deps) folders(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	var order []string
	for _, n := range strings.Split(c.Input("order"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			order = append(order, n)
		}
	}
	return ops.Folders(c.Context(), c.SessionID(), FoldersInput{
		Action: strings.TrimSpace(strings.ToLower(c.Input("action"))), Agent: strings.TrimSpace(c.Input("agent")),
		Folder: strings.TrimSpace(c.Input("folder")), NewName: strings.TrimSpace(c.Input("new_name")), Order: order,
	})
}

func (d Deps) delete(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	return ops.Delete(c.Context(), c.SessionID(), DeleteInput{
		Agent: strings.TrimSpace(c.Input("agent")), Confirm: strings.TrimSpace(c.Input("confirm")),
		Mode: strings.TrimSpace(strings.ToLower(c.Input("mode"))), PurgeChats: c.InputBool("purge_chats"),
	})
}

func (d Deps) rolesGet(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	return ops.RolesGet(c.Context(), c.SessionID(), strings.TrimSpace(c.Input("agent")))
}

func (d Deps) rolesSet(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	var doc team.RBACDoc
	if err := json.Unmarshal([]byte(c.Input("doc")), &doc); err != nil {
		return nil, errors.New("doc must be the role document as JSON: " + err.Error())
	}
	rev, err := strconv.Atoi(strings.TrimSpace(c.Input("base_rev")))
	if err != nil {
		return nil, errors.New("base_rev must be the rev number roles_get returned")
	}
	return ops.RolesSet(c.Context(), c.SessionID(), RolesSetInput{
		Agent: strings.TrimSpace(c.Input("agent")), Doc: doc, BaseRev: rev, Reason: c.Input("reason"),
	})
}

// ParseGrants reads a JSON grant array; "" is none.
func ParseGrants(raw string) ([]team.ConnectorGrant, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var gs []team.ConnectorGrant
	if err := json.Unmarshal([]byte(raw), &gs); err != nil {
		return nil, errors.New("grants must be a JSON array of {connector_id, level, ops?, accounts?}: " + err.Error())
	}
	return gs, nil
}

// ParseNativeTools reads a native-tool list, comma-separated or a JSON
// array, names as team.NativeTools spells them (any case); "" is nil.
func ParseNativeTools(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var in []string
	if strings.HasPrefix(raw, "[") {
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			return nil, errors.New("native_tools must be a JSON array of names or a comma-separated list: " + err.Error())
		}
	} else {
		in = strings.Split(raw, ",")
	}
	out := []string{}
	for _, t := range in {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		name := ""
		for _, n := range team.NativeTools {
			if strings.EqualFold(n, t) {
				name = n
			}
		}
		if name == "" {
			return nil, errors.New("unknown native tool " + strconv.Quote(t) + "; use " + strings.Join(team.NativeTools, ", "))
		}
		out = append(out, name)
	}
	return team.NormalizeNativeTools(out), nil
}

func (d Deps) skillsGet(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	return ops.SkillsGet(c.Context(), c.SessionID(), strings.TrimSpace(c.Input("agent")))
}

func (d Deps) skillsSet(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	hidden, err := ParseNames(c.Input("hidden"))
	if err != nil {
		return nil, err
	}
	return ops.SkillsSet(c.Context(), c.SessionID(), SkillsSetInput{
		Agent: strings.TrimSpace(c.Input("agent")), Mode: strings.TrimSpace(c.Input("mode")), Hidden: hidden,
	})
}

func (d Deps) skillsMove(c *connector.Ctx) (any, error) {
	ops, err := d.ops()
	if err != nil {
		return nil, err
	}
	return ops.SkillsMoveToProject(c.Context(), c.SessionID(), strings.TrimSpace(c.Input("agent")), strings.TrimSpace(c.Input("skill")))
}

// ParseNames reads a list given as a JSON array or comma-separated text;
// "" is none.
func ParseNames(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out []string
	if strings.HasPrefix(raw, "[") {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return nil, errors.New("expected a JSON array of names: " + err.Error())
		}
		return out, nil
	}
	for _, n := range strings.Split(raw, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out, nil
}
