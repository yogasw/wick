// Package agents backs /tools/agents — the Agents UI Manager. It lets
// users manage AI agent sessions, workspaces, and presets from the
// browser and streams real-time agent output via Server-Sent Events.
package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/agents/askuser"
	agentchannels "github.com/yogasw/wick/internal/agents/channels"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/event"
	"github.com/yogasw/wick/internal/agents/gate"
	"github.com/yogasw/wick/internal/agents/pool"
	"github.com/yogasw/wick/internal/agents/preset"
	"github.com/yogasw/wick/internal/agents/project"
	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/provider/sessionoverride"
	wick "github.com/yogasw/wick/internal/agents/provider/wick"
	"github.com/yogasw/wick/internal/agents/providersync"
	"github.com/yogasw/wick/internal/agents/registry"
	"github.com/yogasw/wick/internal/agents/remote/slackremote"
	"github.com/yogasw/wick/internal/agents/schedule"
	"github.com/yogasw/wick/internal/agents/scm"
	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/sessionworkspace"
	"github.com/yogasw/wick/internal/agents/skills"
	"github.com/yogasw/wick/internal/agents/skillsync"
	"github.com/yogasw/wick/internal/agents/storage"
	"github.com/yogasw/wick/internal/agents/store"
	agentstore "github.com/yogasw/wick/internal/agents/store"
	systemprompt "github.com/yogasw/wick/internal/agents/system-prompt"
	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/agents/teamlink"
	"github.com/yogasw/wick/internal/agents/ticket"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/manager"
	"github.com/yogasw/wick/internal/pkg/adminscope"
	"github.com/yogasw/wick/internal/pkg/ui"
	"github.com/yogasw/wick/internal/processctl"
	"github.com/yogasw/wick/internal/tags"
	"github.com/yogasw/wick/internal/tools/agents/view"
	"github.com/yogasw/wick/pkg/tool"
)

// Package-level singletons wired at boot from server.go via SetX funcs.
// Handlers return 503 when these are nil rather than panicking.
var (
	globalMgr        *registry.Manager
	globalPool       *pool.Pool
	globalBcast      *Broadcaster
	globalLayout     agentconfig.Layout
	globalSpawnLog   *provider.SpawnLogger
	globalApprovals  *gate.ApprovalManager
	globalAskUsers   *askuser.Manager
	globalGateStatus GateStatus
	globalConfigs    *configs.Service
	globalAuth       *login.Service
	globalDB         *gorm.DB
	globalChannels   *agentchannels.Registry
	globalSyncMgr    *providersync.Manager
	globalSkillStore *skills.Store
	globalTagsSvc    *tags.Service
	globalConnectors *connectors.Service
	globalSchedule   *schedule.Store
)

// GateStatus is the boot-time snapshot of the command gate. Populated
// once during server.go startup and read by the Providers page so
// operators can tell at a glance whether the gate sidecar is wired up.
//
// Enabled=false means ResolveGateBinary returned an error — every
// command will hit fail-safe block at the matcher / no-socket path,
// except whitelist matches. Reason carries the error message so
// the UI can show actionable guidance (run `wick build`).
type GateStatus struct {
	Enabled bool
	Binary  string // absolute path
	Source  string // gate.Source* constant
	Reason  string // populated when Enabled=false
}

// SetManager wires in the agents registry manager.
func SetManager(m *registry.Manager) {
	globalMgr = m
	ui.SetAgentsAvailable(func() bool { return globalMgr != nil })
}

// SetPool wires in the agent subprocess pool.
func SetPool(p *pool.Pool) {
	globalPool = p
	if p != nil {
		startProviderIdleCompactor()
		startFailoverRecovery()
		startUsageRecorder()
		startProjectTrashSweeper()
	}
}

// SetBroadcaster wires in the SSE event broadcaster.
func SetBroadcaster(b *Broadcaster) {
	globalBcast = b
	sessionworkspace.SetOnChange(publishWorkspaceChanged)
}

// SetLayout wires in the on-disk layout used for direct file reads.
//
// It also enables persistence for per-session provider overrides (the composer's
// /thinking popover): the store needs a session-ID → dir resolver to find its
// overrides.json sidecar, and this is the one place the layout is known. Without
// it the store stays memory-only and a toggle dies with the engine goroutine.
func SetLayout(l agentconfig.Layout) {
	globalLayout = l
	// A session may link a repo from a sibling project (see scm.LinkedRepoTarget).
	scm.SetLinkRoot(l.ProjectsDir())
	sessionoverride.SetSessionDirResolver(func(sessionID string) string {
		if sessionID == "" || l == (agentconfig.Layout{}) {
			return ""
		}
		if err := storage.ValidateSessionID(sessionID); err != nil {
			return "" // never let a crafted id escape the sessions dir
		}
		return l.SessionDir(sessionID)
	})
	// Connector ops that return a file write it to <session cwd>/artifacts/.
	connectors.SetArtifactDirResolver(func(sessionID string) (string, error) {
		if err := storage.ValidateSessionID(sessionID); err != nil {
			return "", err
		}
		sess, err := session.Load(l, sessionID)
		if err != nil {
			return "", err
		}
		return resolveSessionCwd(sess)
	})
}

// SetSpawnLogger wires in the per-spawn jsonl writer/reader. The
// Providers page reads from it via List + Read; the pool factory
// already writes through it.
func SetSpawnLogger(s *provider.SpawnLogger) { globalSpawnLog = s }

// SetApprovals wires in the gate ApprovalManager. nil = gate
// disabled (handler endpoints fall back to 503).
func SetApprovals(m *gate.ApprovalManager) { globalApprovals = m }

// SetAskUsers wires in the ask_user Manager. nil = ask_user MCP
// tool returns errors and the answer endpoint 503s.
func SetAskUsers(m *askuser.Manager) { globalAskUsers = m }

// SetGateStatus records the boot-time gate-resolution result. Read
// by the Providers page. Call exactly once during server boot.
func SetGateStatus(s GateStatus) { globalGateStatus = s }

// SetConfigs wires the shared configs service so the Providers page
// can toggle agents.gate_enabled inline. Without this, the toggle
// endpoint 503s.
//
// It also hands the wick provider a secret decryptor so its in-process
// engine can decrypt per-model API keys (wick_cenc_ tokens) at spawn
// time without the wick package importing configs (avoids a cycle).
func SetConfigs(c *configs.Service) {
	globalConfigs = c
	if c != nil {
		wick.SetSecretDecryptor(func(token string) string {
			plain, err := c.DecryptSecret(token)
			if err != nil {
				return token
			}
			return plain
		})
	}
}

// SetAuth wires the login service so per-user preferences (pinned
// project) can be read/written from the agents tool.
func SetAuth(a *login.Service) { globalAuth = a }

// actorID returns the logged-in user's id for authorship stamping, or
// "" when no user is in context (internal / MCP callers).
func actorID(c *tool.Ctx) string {
	if u := login.GetUser(c.Context()); u != nil {
		return u.ID
	}
	return ""
}

// SetDB wires the shared GORM DB so channel handlers can read/write
// agent_channels rows. Without this, channel config endpoints 503.
//
// Workflow data is DB-primary. Folders left on disk from before the
// DB migration are not imported automatically — use the SPA or MCP
// to recreate them, then remove the old folders.
func SetDB(db *gorm.DB) {
	globalDB = db
	if db != nil {
		globalSchedule = schedule.NewStore(db)
		slackremote.Shared.SetTargets(slackremote.NewStore(db).List)
	}
}

// SetChannelRegistry wires the live channel registry so picker fields
// can issue lookup queries against each channel's upstream (Slack API,
// etc.). Without this, /channels/{slug}/lookup returns 503.
func SetChannelRegistry(r *agentchannels.Registry) { globalChannels = r }

// SetSyncManager wires the provider storage sync manager.
func SetSyncManager(m *providersync.Manager) { globalSyncMgr = m }

// SetSkillStore wires the skills ownership store so delete/upload/sync
// handlers can enforce owner-or-admin access control.
func SetSkillStore(s *skills.Store) { globalSkillStore = s }

// SetTagsService wires the tags service for skill ownership checks.
func SetTagsService(svc *tags.Service) { globalTagsSvc = svc }

// SetConnectors wires the connectors service so the session Config tab
// can read a connector's field schema (to render the form) and resolve
// which connectors opted into per-session overrides.
func SetConnectors(c *connectors.Service) { globalConnectors = c }

// GetGateStatus is the read side. Returns a zero value when boot
// hasn't reached SetGateStatus yet.
func GetGateStatus() GateStatus { return globalGateStatus }

// Register mounts all Agents routes under /tools/agents.
func Register(r tool.Router) {
	// Refresh the skills that ship inside the binary. Done at boot so an
	// upgraded binary replaces the previous version's copies before anything
	// reads them. They share a dir with the user's own skills, so the refresh
	// is content-addressed rather than a wipe — see skillsync.SyncBuiltin.
	// Failure is logged, not fatal: stale shipped docs must not stop the app
	// from starting.
	l := log.With().Str("component", "agents/skills").Logger()
	if res, err := skillsync.SyncBuiltin(); err != nil {
		l.Warn().Err(err).Msg("builtin skills not refreshed")
	} else if len(res.Errors) > 0 {
		l.Warn().Strs("errors", res.Errors).Msg("builtin skills partially refreshed")
	} else if res.SkillsCopied > 0 {
		l.Debug().Int("skills", res.SkillsCopied).Str("dir", skillsync.BuiltinDir()).
			Msg("builtin skills refreshed")
	}

	// Svelte SPA shell + assets for the workflow editor.
	registerSPA(r)
	registerSPAWorkflows(r)
	registerSPAWorkflowShares(r)
	registerSPAWorkflowHistory(r)
	registerSPAPanels(r)
	registerSPAWorkflowRunIdentity(r)
	registerSPAPalette(r)

	// Access gates for every per-resource subtree. Registered once here so
	// each {id} route — and any added later — is checked before its handler
	// runs, instead of repeating ownsSession/allowProject in every handler.
	r.Use("/sessions/{id}", sessionAccessMW)
	r.Use("/api/sessions/{id}", sessionAccessMW)
	// Another person's chat of a shared Team agent opens read-only.
	r.Use("/sessions/{id}", sharedChatReadOnlyMW)
	r.Use("/api/sessions/{id}", sharedChatReadOnlyMW)
	r.Use("/projects/{id}", projectAccessMW)
	r.Use("/api/projects/{id}", projectAccessMW)
	// A shared agent's chat is chat only: its rail is the owner's project.
	registerSharedChatRailGuard(r)

	r.GET("/", newSessionCompose)
	r.POST("/", startNewSession)
	r.GET("/overview", overviewPage)
	r.GET("/resources", resourcesPage)
	r.GET("/connectors", connectorsPage)

	r.GET("/sessions", sessionsPage)
	r.POST("/sessions", createSession)
	r.POST("/sessions/quick", createSessionQuick)
	r.GET("/sessions/{id}", sessionDetail)
	r.POST("/sessions/{id}/send", sendMessage)
	r.POST("/sessions/{id}/provider", switchProvider)
	r.GET("/sessions/{id}/effort", getSessionEffort)
	r.POST("/sessions/{id}/effort", setSessionEffort)
	r.POST("/sessions/{id}/project", moveSessionToProject)
	r.POST("/sessions/{id}/kill", killAgent)
	r.POST("/sessions/{id}/runs/{runID}/cancel", cancelSessionRun)
	r.POST("/sessions/{id}/dequeue", dequeueAgent)
	r.GET("/sessions/{id}/subscription", sessionSubscriptionStatus)
	r.POST("/sessions/{id}/subscribe", sessionSubscribe)
	r.POST("/sessions/{id}/unsubscribe", sessionUnsubscribe)
	r.DELETE("/sessions/{id}", deleteSession)

	r.GET("/sessions/{id}/uploads/{name}", sessionUploadServe)
	r.GET("/sessions/{id}/turns/{turn_id}", sessionTurnTrace)
	r.GET("/sessions/{id}/turns/{turn_id}/events/{event_id}", sessionTurnEvent)
	r.GET("/sessions/{id}/turns/{turn_id}/blobs/{blob_ref}", sessionTurnBlob)

	r.GET("/sessions/{id}/files", sessionContextList)
	r.GET("/sessions/{id}/files/search", sessionContextSearch)
	r.GET("/sessions/{id}/files/mentions", sessionContextMentions)
	r.GET("/sessions/{id}/processes", sessionProcesses)
	r.GET("/sessions/{id}/wait", sessionWait)
	r.GET("/sessions/{id}/files/read", sessionContextRead)
	r.GET("/sessions/{id}/files/download", sessionContextDownload)
	r.GET("/sessions/{id}/files/raw", sessionContextRaw)
	r.GET("/sessions/{id}/files/stat", sessionContextStat)
	r.POST("/sessions/{id}/files/save", sessionContextSave)
	r.POST("/sessions/{id}/files/create", sessionContextCreate)
	r.DELETE("/sessions/{id}/files", sessionContextDelete)

	// JSON API — overview SPA endpoint.
	r.GET("/api/overview", apiOverview)

	// JSON API — conversation SPA endpoints.
	r.GET("/api/sessions", apiSessionList)
	r.GET("/api/sessions/{id}/conversation", apiSessionConversation)
	r.GET("/api/sessions/{id}/meta", apiSessionMeta)

	// JSON API — Sub-agents rail panel. Registered alongside the other
	// /api/sessions routes so sessionAccessMW covers them too.
	r.GET("/api/sessions/{id}/subagents", sessionSubAgents)
	r.GET("/api/sessions/{id}/team-tasks", sessionTeamTasks)
	r.GET("/api/sessions/{id}/team-queue", sessionTeamQueue)
	r.POST("/api/sessions/{id}/team-tasks/summarize", sessionTeamTasksSummarize)
	r.POST("/api/sessions/{id}/team-tasks/cancel-working", sessionTeamTasksCancelWorking)
	r.GET("/api/sessions/{id}/team-tasks/{task}/thread", sessionTeamTaskThread)
	r.POST("/api/sessions/{id}/team-tasks/{task}/answer", sessionTeamTaskAnswer)
	r.POST("/api/sessions/{id}/team-tasks/{task}/cancel", sessionTeamTaskCancel)
	r.POST("/api/sessions/{id}/team-tasks/{task}/message", sessionTeamTaskMessage)
	r.POST("/api/sessions/{id}/team-tasks/{task}/retry", sessionTeamTaskRetry)
	r.POST("/api/sessions/{id}/team-tasks/{task}/reassign", sessionTeamTaskReassign)
	r.GET("/api/sessions/{id}/team-tasks/{task}/reassign-targets", sessionTeamTaskReassignTargets)
	// Interactive messages: an actioncard click, and a decision on an
	// approval_request card.
	r.POST("/api/sessions/{id}/postback", sessionPostback)
	r.POST("/api/sessions/{id}/approvals/{approvalID}", sessionApprovalDecision)
	r.POST("/api/sessions/{id}/subagents/interrupt-all", interruptAllSubAgents)
	// Agent-to-agent thread + the human-only hop refill.
	r.GET("/api/sessions/{id}/messages", sessionMessages)
	// The session's checklists — the live one and the ones before it. The
	// trace carries the same calls, but not which list is current.
	r.GET("/api/sessions/{id}/todos", apiSessionTodos)
	// Context meter for the composer ring + its panel.
	r.GET("/api/sessions/{id}/context", apiSessionContext)
	r.GET("/api/sessions/{id}/listen", apiSessionListen)
	r.POST("/api/sessions/{id}/listen", apiSessionListen)
	r.POST("/api/sessions/{id}/hops/reset", resetSessionHops)
	r.POST("/api/delegations/{delegationID}/interrupt", interruptSubAgent)
	r.POST("/api/delegations/{delegationID}/continue", continueSubAgent)
	r.POST("/api/delegations/{delegationID}/message", takeOverSubAgent)

	// JSON API — fleet monitor (read-only; stopping lives on the
	// delegation endpoints above).
	r.GET("/api/monitor/snapshot", apiMonitorSnapshot)

	// JSON API — task boards + Kanban.
	r.GET("/api/boards", apiBoardList)
	r.POST("/api/boards", apiBoardSave)
	r.DELETE("/api/boards/{id}", apiBoardDelete)
	r.GET("/api/boards/{key}/tasks", apiBoardTasks)
	r.POST("/api/boards/{key}/tasks", apiTaskCreate)
	r.POST("/api/tasks/{id}/move", apiTaskMove)
	r.DELETE("/api/tasks/{id}", apiTaskDelete)

	// JSON API — squads (fixed leader + member line-ups).
	r.GET("/api/squads", apiSquadList)
	r.POST("/api/squads", apiSquadSave)
	r.DELETE("/api/squads/{id}", apiSquadDelete)

	// JSON API — composer `/` command menu (built-in actions + skills).
	r.GET("/api/composer/commands", apiComposerCommands)
	// `/usage` — this session's provider account, read from the same
	// paced cache the Providers page uses (see api_composer_usage.go).
	r.GET("/api/composer/usage", apiComposerUsage)
	r.POST("/api/composer/usage/refresh", apiComposerUsageRefresh)

	// JSON API — skills SPA endpoints (mirrors templ skills handlers).
	r.GET("/api/skills", apiSkillsList)
	r.GET("/api/skills/{name}", apiSkillDetail)
	r.GET("/api/skills/{folder}/files/{file...}", apiSkillFolderFileDetail)
	r.GET("/api/skills/{provider}/{path...}", apiSkillProviderPath)

	// JSON API — presets SPA endpoints.
	// JSON API — sub-agent profiles (roles). List is readable by anyone
	// (filtered to what they may use); mutations are admin-only.
	r.GET("/api/agent-profiles", apiAgentProfileList)
	r.POST("/api/agent-profiles", apiAgentProfileSave)
	r.DELETE("/api/agent-profiles/{id}", apiAgentProfileDelete)

	// JSON API — Agents app (/team). Every route is scoped to the caller's
	// own agents; see api_team.go.
	r.GET("/api/team/agents", apiTeamAgentList)
	r.POST("/api/team/agents", apiTeamAgentCreate)
	r.GET("/api/team/agents/connectors", apiTeamAgentConnectors)
	r.GET("/api/team/agents/{id}", apiTeamAgentGet)
	r.PATCH("/api/team/agents/{id}", apiTeamAgentUpdate)
	r.DELETE("/api/team/agents/{id}", apiTeamAgentDelete)
	r.POST("/api/team/agents/{id}/captain", apiTeamAgentMakeCaptain)
	r.GET("/api/team/agents/{id}/avatar/image", apiTeamAgentAvatarImage)
	r.POST("/api/team/agents/{id}/avatar/image", apiTeamAgentAvatarImageUpload)
	r.POST("/api/team/agents/{id}/chat", apiTeamAgentChat)
	r.GET("/api/team/agents/{id}/sessions", apiTeamAgentSessions)
	r.POST("/api/team/agents/{id}/read", apiTeamAgentRead)
	r.POST("/api/team/agents/{id}/main", apiTeamAgentSetMain)
	r.GET("/api/team/agents/{id}/shares", apiTeamAgentShares)
	r.POST("/api/team/agents/{id}/shares", apiTeamAgentShareAdd)
	r.DELETE("/api/team/agents/{id}/shares/{uid}", apiTeamAgentShareRemove)
	r.PATCH("/api/team/agents/{id}/shares/{uid}", apiTeamAgentShareUpdate)
	r.GET("/api/team/share-users", apiTeamShareUsers)
	r.GET("/api/team/role-tags", apiTeamRoleTags)
	r.GET("/api/team/agents/{id}/access-history", apiTeamAgentAccessHistory)
	r.GET("/api/team/agents/{id}/access/effective", apiTeamAgentAccessEffective)
	r.GET("/api/team/agents/{id}/access/trail", apiTeamAgentAccessTrail)
	r.GET("/api/team/agents/{id}/rbac", apiTeamAgentRBAC)
	r.PUT("/api/team/agents/{id}/rbac", apiTeamAgentRBACPut)
	r.GET("/api/team/agents/{id}/skills", apiTeamAgentSkills)
	r.POST("/api/team/agents/{id}/skills/move", apiTeamAgentSkillMove)
	r.GET("/api/team/agents/{id}/slack/manifest", apiTeamAgentSlackManifest)
	r.GET("/api/team/agents/{id}/slack", apiTeamAgentSlackGet)
	r.PUT("/api/team/agents/{id}/slack", apiTeamAgentSlackConnect)
	r.PATCH("/api/team/agents/{id}/slack", apiTeamAgentSlackOptions)
	r.DELETE("/api/team/agents/{id}/slack", apiTeamAgentSlackDisconnect)
	r.POST("/api/team/agents/{id}/slack/convert", apiTeamAgentSlackConvert)
	r.GET("/api/team/agents/{id}/slack/health", apiTeamAgentSlackHealth)
	r.GET("/api/team/agents/{id}/slack/settings", apiTeamAgentSlackSettingsGet)
	r.PATCH("/api/team/agents/{id}/slack/settings", apiTeamAgentSlackSettingsPatch)
	r.GET("/api/team/agents/{id}/slack/lookup", apiTeamAgentSlackLookup)
	r.GET("/api/team/slack/instant/apps", apiTeamSlackInstantApps)
	r.GET("/api/team/agents/{id}/slack/instant", apiTeamAgentSlackInstantGet)
	r.PUT("/api/team/agents/{id}/slack/instant", apiTeamAgentSlackInstantPut)
	r.DELETE("/api/team/agents/{id}/slack/instant", apiTeamAgentSlackInstantDelete)
	r.POST("/api/team/agents/{id}/slack/instant/rotate-avatar", apiTeamAgentSlackInstantRotate)
	r.GET("/api/team/agents/{id}/a2a", apiTeamAgentA2AGet)
	r.PUT("/api/team/agents/{id}/a2a", apiTeamAgentA2APut)
	r.POST("/api/team/agents/{id}/a2a/rotate", apiTeamAgentA2ARotate)
	r.POST("/api/team/agents/{id}/a2a/revoke", apiTeamAgentA2ARevoke)
	r.POST("/api/team/agents/{id}/a2a/test", apiTeamAgentA2ATest)
	r.GET("/api/team/agents/{id}/rest", apiTeamAgentRESTGet)
	r.PUT("/api/team/agents/{id}/rest", apiTeamAgentRESTPut)
	r.POST("/api/team/agents/{id}/rest/test", apiTeamAgentRESTTest)
	r.GET("/api/team/agents/{id}/telegram", apiTeamAgentTelegramGet)
	r.PUT("/api/team/agents/{id}/telegram", apiTeamAgentTelegramConnect)
	r.DELETE("/api/team/agents/{id}/telegram", apiTeamAgentTelegramDisconnect)
	r.POST("/api/team/agents/{id}/telegram/test", apiTeamAgentTelegramTest)
	r.POST("/api/team/a2a-remote/resolve", apiTeamRemoteResolve)
	r.POST("/api/team/a2a-remote/test", apiTeamRemoteTest)
	r.POST("/api/team/a2a-remote", apiTeamRemoteCreate)
	r.GET("/api/team/agents/{id}/a2a-remote", apiTeamRemoteGet)
	r.PATCH("/api/team/agents/{id}/a2a-remote", apiTeamRemoteUpdate)
	r.POST("/api/team/agents/{id}/a2a-remote/refresh-card", apiTeamRemoteRefresh)
	r.POST("/api/team/slack-remote/test", apiTeamSlackRemoteTest)
	r.GET("/api/team/slack-remote/identities", apiTeamSlackRemoteIdentities)
	r.GET("/api/team/slack-remote/directory", apiTeamSlackRemoteDirectory)
	r.POST("/api/team/slack-remote", apiTeamSlackRemoteCreate)
	r.GET("/api/team/plugin-sources", apiTeamPluginSources)
	r.POST("/api/team/plugin-remote", apiTeamPluginRemoteCreate)
	r.GET("/api/team/agents/{id}/plugin-remote", apiTeamPluginRemoteGet)
	r.PATCH("/api/team/agents/{id}/plugin-remote", apiTeamPluginRemoteUpdate)
	r.GET("/api/team/agents/{id}/plugin-remote/session-options", apiTeamPluginSessionOptionsGet)
	r.PUT("/api/team/agents/{id}/plugin-remote/session-options", apiTeamPluginSessionOptionsPut)
	r.GET("/api/team/agents/{id}/slack-remote", apiTeamSlackRemoteGet)
	r.PATCH("/api/team/agents/{id}/slack-remote", apiTeamSlackRemoteUpdate)
	r.POST("/api/team/agents/{id}/remote/recheck", apiTeamRemoteRecheck)
	r.POST("/api/team/agents/{id}/remote/queue/{queue_id}/cancel", apiTeamRemoteQueueCancel)
	r.POST("/api/team/agents/{id}/slack-remote/recheck", apiTeamRemoteRecheck) // older clients
	r.GET("/api/team/agents/{id}/scheduled", apiTeamAgentScheduledList)
	r.POST("/api/team/agents/{id}/scheduled", apiTeamAgentScheduledCreate)
	r.PATCH("/api/team/agents/{id}/scheduled/{sid}", apiTeamAgentScheduledMutate("edit"))
	r.DELETE("/api/team/agents/{id}/scheduled/{sid}", apiTeamAgentScheduledDelete)
	r.POST("/api/team/agents/{id}/scheduled/{sid}/pause", apiTeamAgentScheduledMutate("pause"))
	r.POST("/api/team/agents/{id}/scheduled/{sid}/resume", apiTeamAgentScheduledMutate("resume"))
	r.POST("/api/team/agents/{id}/scheduled/{sid}/run", apiTeamAgentScheduledMutate("run_now"))
	r.GET("/api/team/agents/{id}/scheduled/{sid}/runs", apiTeamAgentScheduledRuns)
	r.GET("/api/team/agents/{id}/session", apiTeamAgentSessionGet)
	r.PATCH("/api/team/agents/{id}/session", apiTeamAgentSessionSave)
	r.POST("/api/team/agents/{id}/compact", apiTeamAgentCompact)
	r.GET("/api/team/groups", apiTeamGroupList)
	r.POST("/api/team/groups", apiTeamGroupCreate)
	r.PATCH("/api/team/groups/{id}", apiTeamGroupUpdate)
	r.DELETE("/api/team/groups/{id}", apiTeamGroupDelete)
	r.POST("/api/team/groups/{id}/read", apiTeamGroupRead)
	// The caller's own Team settings (Team instructions, landing choice).
	r.GET("/api/team/settings", apiTeamSettingsGet)
	r.PUT("/api/team/settings", apiTeamSettingsSave)
	// The caller's own Team-sidebar folders ("groups" are group chats).
	r.GET("/api/team/folders", apiTeamFoldersGet)
	r.PUT("/api/team/folders", apiTeamFoldersSave)

	r.GET("/api/presets", apiPresetList)
	r.GET("/api/presets/{name}", apiPresetDetail)

	// JSON API — project-settings SPA endpoints.
	// GET stays member-readable: a Team agent's settings read its project's
	// persona through it. Every write below is the owner's alone.
	r.GET("/api/projects/{id}", apiProjectDetail)
	r.GET("/api/projects/{id}/files/mentions", projectFileMentions)
	r.POST("/api/projects/{id}", projectOwnerMW(apiProjectUpdate))

	// JSON API — tickets. A ticket is its own entity holding many
	// sessions, so the board and creation sit under a project (covered by
	// projectAccessMW) while a single ticket is addressed by its own id;
	// those handlers resolve the owning project through the caller's
	// visible projects, which enforces access on the way.
	r.GET("/api/projects/{id}/tickets", apiProjectTickets)
	// Who a ticket may be put on, by name — the assignee picker's options.
	r.GET("/api/projects/{id}/assignees", apiProjectAssignees)
	r.POST("/api/projects/{id}/tickets", apiTicketCreate)
	r.PUT("/api/projects/{id}/ticket-config", projectOwnerMW(apiProjectTicketConfig))
	r.GET("/api/tickets/{ticketID}", apiTicketDetail)
	r.PATCH("/api/tickets/{ticketID}", apiTicketUpdate)
	r.DELETE("/api/tickets/{ticketID}", apiTicketDelete)
	r.PUT("/api/tickets/{ticketID}/sessions/{sid}", apiTicketAttachSession)
	r.DELETE("/api/tickets/{ticketID}/sessions/{sid}", apiTicketDetachSession)
	// The ticket's room (ticket_room.go).
	r.GET("/api/tickets/{ticketID}/room", apiTicketRoomGet)
	r.POST("/api/tickets/{ticketID}/room", apiTicketRoomCreate)
	r.PATCH("/api/tickets/{ticketID}/room", apiTicketRoomUpdate)
	r.POST("/api/tickets/{ticketID}/room/members", apiTicketRoomAddMembers)
	r.DELETE("/api/tickets/{ticketID}/room/members/{agentID}", apiTicketRoomRemoveMember)
	// A custom ticket button was clicked — POST the ticket to that button's
	// URL and report the outcome to the clicker.
	r.POST("/api/tickets/{ticketID}/actions/{buttonID}", apiTicketAction)
	// The same, one level up: a custom button in the ticket LIST's toolbar.
	// It POSTs the list's filter (and the tickets it selects) rather than a
	// single ticket, so it hangs off the project, not a ticket id.
	r.POST("/api/projects/{id}/board-actions/{buttonID}", apiBoardAction)
	// …and a way to follow the run it started, for a receiver that answered
	// immediately and kept working. Only its OWN origin may be polled.
	r.POST("/api/projects/{id}/board-actions/{buttonID}/poll", apiBoardActionPoll)

	// The CLI channel: a shell speaking into the session that minted its
	// token. No session id in any of these paths — the token IS the
	// session, so there is nothing to substitute. See api_cli.go.
	r.POST("/api/cli/send", apiCLISend)
	r.POST("/api/cli/todo", apiCLITodo)
	r.GET("/api/cli/whoami", apiCLIWhoami)
	r.POST("/api/cli/secret", apiCLISecret)
	// A Code Mode script run as the token's session (api_cli_codemode.go).
	r.POST("/api/cli/codemode/run", apiCLICodemodeRun)

	// JSON API — ticket integrations. The event catalogue is served from the
	// code so the settings UI and the docs cannot drift from what actually
	// fires; the webhook rows themselves are saved through ticket-config.
	r.GET("/api/ticket-events", apiTicketEvents)
	r.GET("/api/projects/{id}/ticket-webhooks/{webhookID}/deliveries", projectOwnerMW(apiTicketWebhookDeliveries))
	r.POST("/api/projects/{id}/ticket-webhooks/{webhookID}/test", projectOwnerMW(apiTicketWebhookTest))

	// JSON API — notes. Scoped by ?ticket_id= or ?session_id=; a session
	// that belongs to a ticket resolves to the ticket's notes.
	r.GET("/api/notes", apiNotesList)
	r.POST("/api/notes", apiNotesAdd)
	r.PATCH("/api/notes/{noteID}", apiNotesUpdate)
	r.DELETE("/api/notes/{noteID}", apiNotesDelete)

	r.GET("/api/me/ticket-filters/{projectID}", apiTicketFilterGet)
	r.PUT("/api/me/ticket-filters/{projectID}", apiTicketFilterSave)

	// Conversation rail layout — which side tabs are visible, in what
	// order, and how many before "More".
	r.GET("/api/me/rail", apiRailPrefsGet)
	r.PUT("/api/me/rail", apiRailPrefsSave)

	// Dragged sidebar width, per space (team / agents), saved on the account.
	r.PUT("/api/me/sidebar", apiSidebarWidthSave)

	// Standing answers to ticket prompts ("don't ask again").
	r.GET("/api/me/ticket-prefs", apiTicketPrefsGet)
	r.PUT("/api/me/ticket-prefs", apiTicketPrefsSave)

	// JSON API — providers SPA endpoints (mirrors templ providers handlers).
	r.GET("/api/providers", apiProvidersList)
	r.GET("/api/managed-binaries", apiManagedBinariesList)
	r.GET("/api/managed-binaries/{type}/releases", apiManagedBinaryReleases)
	r.POST("/api/managed-binaries/{type}/check", apiManagedBinaryCheck)
	r.POST("/api/managed-binaries/{type}/install", apiManagedBinaryInstall)
	r.POST("/api/managed-binaries/{type}/download", apiManagedBinaryDownload)
	r.POST("/api/managed-binaries/{type}/activate", apiManagedBinaryActivate)
	r.POST("/api/managed-binaries/{type}/remove", apiManagedBinaryRemove)
	r.POST("/api/managed-binaries/{type}/verify", apiManagedBinaryVerify)
	r.POST("/api/managed-binaries/{type}/auto-update", apiManagedBinaryAutoUpdate)
	r.GET("/api/providers/storage", apiProvidersStorage)
	// Token ledger: fleet-wide report, and one provider's slice of it.
	r.GET("/api/providers/usage", apiUsageReport)
	// Account + usage for every instance in one request, so the list can
	// badge each card. Registered before the {type} pattern so the
	// literal path wins.
	r.GET("/api/providers/connections", apiProviderConnections)
	r.GET("/api/providers/{type}/{name}", apiProviderDetail)

	// Reconnect (login TTY): run the CLI's interactive login inside a
	// wick PTY, streamed to the browser terminal over ws. TTL-bound.
	r.GET("/api/providers/{type}/{name}/usage", apiProviderUsage)
	r.GET("/api/providers/{type}/{name}/logintty", apiProviderLoginTTYStatus)
	r.GET("/api/providers/{type}/{name}/logintty/usage", apiProviderLoginTTYUsage)
	r.GET("/api/providers/{type}/{name}/cli-models", apiProviderCLIModels)
	r.POST("/api/providers/{type}/{name}/cli-models/recheck", apiProviderCLIModelRecheck)
	r.POST("/api/providers/{type}/{name}/logintty/usage/refresh", apiProviderLoginTTYUsageRefresh)
	r.POST("/api/providers/{type}/{name}/logintty/start", sensitiveProviderTerminal(apiProviderLoginTTYStart))
	r.POST("/api/providers/{type}/{name}/logintty/extend", sensitiveProviderTerminal(apiProviderLoginTTYExtend))
	r.POST("/api/providers/{type}/{name}/logintty/kill", sensitiveProviderTerminal(apiProviderLoginTTYKill))
	r.POST("/api/providers/{type}/{name}/logintty/logout", sensitiveProviderTerminal(apiProviderLoginTTYLogout))
	r.POST("/api/providers/{type}/{name}/logintty/recheck", apiProviderLoginTTYRecheck)
	r.POST("/api/providers/{type}/{name}/logintty/apikey", sensitiveProviderTerminal(apiProviderAPIKeySet))
	r.GET("/api/providers/{type}/{name}/logintty/ws", sensitiveProviderTerminal(apiProviderLoginTTYWS))

	// Web terminal (gotty): one allowlisted command under the instance
	// env, 127.0.0.1 only, reached through wick's proxy. Admin-only.
	r.GET("/api/providers/{type}/{name}/terminal", apiProviderTerminalStatus)
	r.POST("/api/providers/{type}/{name}/terminal", sensitiveProviderTerminal(apiProviderTerminalStart))
	r.POST("/api/providers/{type}/{name}/terminal/{id}/close", sensitiveProviderTerminal(apiProviderTerminalClose))
	r.GET("/api/providers/{type}/{name}/terminal/{id}/{path...}", sensitiveProviderTerminal(apiProviderTerminalProxy))

	// Git source control (session cwd, multi-repo).
	registerSCM(r)

	// Gate approval (Stage 5). Modal in the UI POSTs the user's
	// decision here; revoke removes a previously-approved match key.
	r.POST("/sessions/{id}/approve", approveCommand)
	registerAccessRoutes(r)
	r.GET("/sessions/{id}/approvals", approvalsSnapshot)
	r.DELETE("/sessions/{id}/approve/{matchKey}", revokeApproval)

	// ask_user (Stage 6). MCP tool blocks; the card in the UI
	// POSTs the answer here; rehydrate runs on page load.
	r.POST("/sessions/{id}/answer", answerAsk)
	r.GET("/sessions/{id}/asks", asksSnapshot)
	// Session workspace (the Config tab) — user-initiated, ephemeral
	// connector instances scoped to this session, no agent involvement.
	r.GET("/sessions/{id}/workspace", sessionWorkspaceListUI)
	r.POST("/sessions/{id}/workspace", sessionWorkspaceAddUI)
	r.GET("/sessions/{id}/workspace/{cid}", sessionWorkspaceInstanceUI)
	r.POST("/sessions/{id}/workspace/{cid}", sessionWorkspaceSetUI)
	r.POST("/sessions/{id}/workspace/{cid}/duplicate", sessionWorkspaceDuplicateUI)
	r.POST("/sessions/{id}/workspace/{cid}/rename", sessionWorkspaceRenameUI)
	r.POST("/sessions/{id}/workspace/{cid}/expiry", sessionWorkspaceExpiryUI)
	r.POST("/sessions/{id}/workspace/{cid}/test", sessionWorkspaceTestUI)
	r.DELETE("/sessions/{id}/workspace/{cid}", sessionWorkspaceRemoveUI)

	// Scheduled messages (the Scheduled tab) — future message injections
	// into this session. Owner/admin gated; the runner delivers them.
	r.GET("/sessions/{id}/schedules", sessionSchedulesListUI)
	r.POST("/sessions/{id}/schedules", sessionSchedulesCreateUI)
	r.POST("/sessions/{id}/schedules/watch-test", sessionSchedulesWatchTestUI)
	r.DELETE("/sessions/{id}/schedules/{sid}", sessionSchedulesCancelUI)
	r.POST("/sessions/{id}/schedules/{sid}/pause", func(c *tool.Ctx) { sessionSchedulesMutateUI(c, "pause") })
	r.POST("/sessions/{id}/schedules/{sid}/resume", func(c *tool.Ctx) { sessionSchedulesMutateUI(c, "resume") })
	r.POST("/sessions/{id}/schedules/{sid}/reschedule", func(c *tool.Ctx) { sessionSchedulesMutateUI(c, "reschedule") })
	r.POST("/sessions/{id}/schedules/{sid}/run-now", func(c *tool.Ctx) { sessionSchedulesMutateUI(c, "run_now") })

	// Global cross-session scheduler monitor (the "Scheduled" sidebar page).
	r.GET("/scheduled", scheduledPage)
	r.GET("/scheduled/all", schedulesAllUI)
	// Admin-only: who a schedule may be pointed at ("Run as" picker).
	r.GET("/scheduled/run-as-users", scheduleRunAsUsersUI)
	r.POST("/scheduled/{sid}/cancel", func(c *tool.Ctx) { scheduleByIDMutateUI(c, "cancel") })
	r.POST("/scheduled/{sid}/pause", func(c *tool.Ctx) { scheduleByIDMutateUI(c, "pause") })
	r.POST("/scheduled/{sid}/resume", func(c *tool.Ctx) { scheduleByIDMutateUI(c, "resume") })
	r.POST("/scheduled/{sid}/reschedule", func(c *tool.Ctx) { scheduleByIDMutateUI(c, "reschedule") })
	r.POST("/scheduled/{sid}/run-now", func(c *tool.Ctx) { scheduleByIDMutateUI(c, "run_now") })
	// Run history of any schedule (files under <agents>/schedules/<id>/runs/).
	r.GET("/scheduled/{sid}/runs", scheduleWatchRunsUI)
	r.GET("/scheduled/{sid}/runs/{rid}", scheduleWatchRunUI)
	r.POST("/scheduled/{sid}/test", scheduleWatchTestUI)
	r.POST("/scheduled/{sid}/delete", func(c *tool.Ctx) { scheduleByIDMutateUI(c, "delete") })
	r.POST("/scheduled/{sid}/steps", scheduleWatchStepsUI)

	// No standalone /projects list page — the sidebar Projects section is
	// the canonical project nav. "+ New" → /projects/new (create page),
	// project rows → /sessions?project=<id> (scoped landing), and
	// /projects/{id} is the per-project settings page.
	r.GET("/projects", projectsRedirect) // legacy entry → all chats
	r.GET("/projects/options", projectOptionsJSON)
	r.GET("/providers/options", providerOptionsJSON)
	r.GET("/providers/effort", getProviderEffort)
	r.GET("/providers/options/{type}/{name}/models", providerOptionModelsJSON)
	r.GET("/presets/options", presetOptionsJSON)
	r.GET("/projects/{id}", projectSettingsPage) // owner-only inside, rendered as a page
	r.POST("/projects", createProject)
	r.POST("/projects/{id}", projectOwnerMW(updateProject))
	r.POST("/projects/{id}/pin", toggleProjectPin)
	r.GET("/projects/{id}/delete-preview", projectOwnerMW(projectDeletePreviewJSON))
	r.DELETE("/projects/{id}", projectOwnerMW(deleteProject))
	// Deleted projects: owners see their own, admins see all (checked
	// inside, per entry). No purge route: only the retention sweep
	// removes an entry for good.
	r.GET("/projects-trash", projectTrashJSON)
	r.POST("/projects-trash/{key}/restore", projectTrashRestore)

	r.GET("/agent-profiles", agentProfilesPage)
	// Agents app: one shell for every client route under /team, which the
	// SPA's own router resolves (roster, /team/<handle>, ?panel=…).
	r.GET("/team", agentsAppPage)
	r.GET("/team/{rest...}", agentsAppPage)
	r.GET("/presets", presetsPage)
	r.GET("/presets/{name}", presetDetail)
	r.POST("/presets", createPreset)
	r.POST("/presets/{name}", updatePreset)
	r.DELETE("/presets/{name}", deletePreset)

	// Memory diagnostics: what agents actually use, so a limit is chosen
	// from measurement rather than guessed.
	r.GET("/api/memory", memoryReportHandler)
	r.GET("/api/memory/series", memorySeriesHandler)
	r.GET("/api/processes", processesHandler)
	r.POST("/api/processes/kill", killProcessHandler)
	r.GET("/api/processes/props", processPropsHandler)
	r.POST("/api/memory/apply-suggested", applySuggestedMemoryHandler)
	r.GET("/api/wrapper/status", wrapperStatusHandler)
	r.POST("/api/wrapper/install", wrapperInstallHandler)
	r.POST("/api/wrapper/uninstall", wrapperUninstallHandler)

	r.GET("/providers", providersPage)
	r.GET("/providers/detail/{type}/{name}", providerDetailPage)
	r.POST("/providers/detail/{type}/{name}/save", saveProviderDetail)
	r.POST("/providers/detail/{type}/{name}/airouter", saveProviderAIRouter)
	r.POST("/providers/detail/{type}/{name}/owner-perms", saveProviderOwnerPerms)
	r.GET("/providers/detail/{type}/{name}/failover", providerFailover)
	r.POST("/providers/detail/{type}/{name}/failover", saveProviderFailover)
	r.POST("/providers/detail/{type}/{name}/failover/reset-health", resetProviderHealth)
	r.POST("/providers/detail/{type}/{name}/{key}", saveProviderConfigKey)
	r.POST("/providers/idle-compact-probe/{type}/{name}", probeIdleCompact)
	r.GET("/providers/airouter/slots/{type}", providerAIRouterSlots)
	r.GET("/providers/{type}/{name}", providerDetailPage)
	r.POST("/providers", saveProviderInstance)
	r.POST("/providers/rename/{type}/{name}", renameProviderInstance)
	r.GET("/providers/catalog/{type}", providerCatalogJSON)

	// Built-in wick provider: model CRUD, instance settings, live model
	// discovery. The wick instance is single (wick/wick).
	r.GET("/providers/wick/config", getWickConfig)
	r.GET("/providers/wick/interactions/{session}", getWickInteractions)
	r.GET("/providers/wick/interactions/{session}/{seq}/curl", getWickInteractionCurl)
	r.GET("/providers/wick/interactions/{session}/live/curl", getWickLiveCurl)
	r.POST("/providers/wick/interactions/{session}/cancel-call", cancelWickModelCall)
	r.GET("/providers/wick/sessions/{session}/overrides", getWickSessionOverrides)
	r.POST("/providers/wick/sessions/{session}/overrides", setWickSessionOverride)
	r.GET("/providers/wick/models/{id}/key", getWickModelKey)
	r.POST("/providers/wick/models", saveWickModel)
	r.DELETE("/providers/wick/models/{id}", deleteWickModel)
	r.POST("/providers/wick/models/{id}/default", setWickDefaultModel)
	r.POST("/providers/wick/models/{id}/default-vendor", setWickDefaultVendorModel)
	r.POST("/providers/wick/models/{id}/disabled", setWickModelDisabled)
	r.POST("/providers/wick/models/{id}/duplicate", duplicateWickModel)
	r.POST("/providers/wick/models/{id}/test", testWickModel)
	r.POST("/providers/wick/settings", saveWickSettings)
	r.POST("/providers/wick/models/discover", discoverWickModels)

	r.DELETE("/providers/{type}/{name}", deleteProviderInstance)
	r.GET("/providers/spawns/{file}/reveal", providerSpawnReveal)
	r.GET("/api/providers/spawns", apiSpawnsList)
	r.GET("/api/providers/spawns/{file}", apiSpawnDetail)
	r.POST("/api/providers/spawns/{file}/repro", apiSpawnRepro)
	r.GET("/api/providers/sessions", apiSessionsList)
	r.GET("/api/providers/sessions/{id}", apiSessionSpawns)
	// Session detail + log viewer are sub-views of the providers SPA; the
	// shell route boots the SPA on direct load/refresh (client router picks
	// the view). The /api/providers/logs endpoints back the log viewer.
	r.GET("/providers/session/{id}", providerDetailPage)
	r.GET("/providers/logs", providerDetailPage)
	r.GET("/api/providers/logs/{file}", apiLogTail)
	r.GET("/api/providers/logs/{file}/download", apiLogDownload)
	r.POST("/providers/gate/toggle", toggleGate)
	r.POST("/providers/gate/modes", saveGateModes)
	r.POST("/providers/rescan", rescanAllProviders)
	r.POST("/providers/rescan/{type}/{name}", rescanOneProvider)
	r.POST("/providers/probe-gate/{type}/{name}", probeProviderGate)
	r.POST("/providers/{type}/{name}/hooks/{event}/check", checkProviderHook)
	r.POST("/providers/{type}/{name}/hooks/{event}/enable", enableProviderHook)
	r.POST("/providers/{type}/{name}/hooks/{event}/disable", disableProviderHook)
	r.POST("/providers/auto-rescan/toggle", toggleAutoRescan)

	r.POST("/providers/mcp/{clientID}/install", mcpInstallClient)
	r.POST("/providers/mcp/{clientID}/uninstall", mcpUninstallClient)

	r.GET("/skills", skillsPage)
	r.POST("/skills/sync", skillsSync)
	r.POST("/skills/upload", skillsUpload)
	r.GET("/skills/{name}", skillDetail)
	r.GET("/skills/{name}/download", skillDownload)
	r.POST("/skills/{name}/delete", skillDelete)
	r.POST("/skills/{name}/delete-from/{dirLabel}", skillDeleteFromDir)
	r.GET("/skills/{folder}/files/{file}", skillFolderFileDetail)
	r.GET("/skills/{folder}/files/{file}/download", skillFolderFileDownload)
	r.POST("/skills/{folder}/files/{file}/delete", skillFolderFileDelete)
	// provider-scoped views — {path...} matches arbitrary depth
	r.GET("/skills/{provider}/{path...}", skillProviderPath)
	r.POST("/skills-sync/{provider}/{path...}", skillProviderSync)
	r.POST("/skills/{name}/sync", skillEntrySync)

	// AI Router — embedded router dashboards (9router, OmniRoute, …) managed
	// inside the Agents shell. The registry + per-router control endpoints live
	// in the airouter package; RegisterAirouter wires the control routes + the
	// SPA page and backs the config store with the app config service.
	RegisterAirouter(r)

	r.POST("/providers/storage/sync/{type}/{name}", syncProviderStorage)
	r.GET("/providers/storage", storagePage)
	r.POST("/providers/storage/restore", storageRestoreSelected)
	r.POST("/providers/storage/upload", storageUpload)
	r.GET("/providers/storage/{id}/preview", storagePreview)
	r.POST("/providers/storage/{id}/retention", storageSetRetention)
	r.DELETE("/providers/storage/{id}", storageDelete)

	r.GET("/channels", channelsPage)
	r.GET("/channels/slack", slackChannelPage)
	r.POST("/channels/slack/{key}", makeChannelSaveHandler("slack"))
	r.GET("/channels/telegram", telegramChannelPage)
	r.POST("/channels/telegram/{key}", makeChannelSaveHandler("telegram"))
	r.GET("/channels/rest", restChannelPage)
	r.POST("/channels/rest/{key}", makeChannelSaveHandler("rest"))
	r.GET("/channels/{slug}/lookup", channelLookupHandler)
	r.POST("/channels/test/{slug}", channelHealthHandler)
	r.GET("/channels/{slug}/status", channelStatusHandler)

	r.GET("/settings", settingsPage)

	// Workflows tab — Svelte v2 editor. `/workflows` lists; the editor
	// page mounts the Svelte SPA via the templ shell.
	r.GET("/workflows", workflowsPage)
	r.POST("/workflows", createWorkflow)
	r.POST("/workflows/import", importWorkflow)
	r.GET("/workflows/edit/{id}/download", downloadWorkflowYAML)
	r.GET("/workflows/edit/{id}", workflowEditor)
	r.POST("/workflows/edit/{id}/rename", renameWorkflow)
	r.GET("/workflows/edit/{id}/runs/{runID}/state", workflowRunStateAPI)
	r.POST("/workflows/edit/{id}/delete", deleteWorkflow)
	r.GET("/workflows/api/registry", workflowRegistryAPI)
	r.GET("/workflows/api/lookup", workflowLookupAPI)

	r.GET("/stream", streamSSE)
	r.GET("/stream/multi", streamMultiSSE)
	r.GET("/stream/sessions", sessionsLifecycleSSE)
	r.GET("/stream/snapshot", streamSnapshot)

	// Data Tables tab — n8n-style standalone shared key/value store.
	// Schema + rows live in-memory (Postgres backend deferred); shared
	// with the workflow engine so datatable_* nodes see the same data.
	r.GET("/data-tables", dataTablesPage)
	r.GET("/api/data-tables", listDataTablesJSON)
	r.GET("/api/data-tables/{slug}/columns", listDataTableColumnsJSON)
	// JSON row CRUD — powers the artifact widget bridge (window.wickDataTable.*)
	// and programmatic clients. Access-guarded per table, same as the UI.
	r.GET("/api/data-tables/{slug}/rows", listDataTableRowsJSON)
	r.POST("/api/data-tables/{slug}/rows", insertDataTableRowJSON)
	r.PATCH("/api/data-tables/{slug}/rows/{id}", updateDataTableRowJSON)
	r.DELETE("/api/data-tables/{slug}/rows/{id}", deleteDataTableRowJSON)
	r.POST("/data-tables", createDataTable)
	r.POST("/data-tables/import-csv", importDataTableCSV)
	r.GET("/data-tables/{slug}", dataTableDetail)
	r.POST("/data-tables/{slug}/delete", dropDataTable)
	r.POST("/data-tables/{slug}/rows", insertDataTableRow)
	r.POST("/data-tables/{slug}/rows/bulk-delete", bulkDeleteDataTableRows)
	r.POST("/data-tables/{slug}/rows/{pk}/delete", deleteDataTableRow)
	r.POST("/data-tables/{slug}/columns", addDataTableColumn)
	r.POST("/data-tables/{slug}/columns/{col}/rename", renameDataTableColumn)
	r.POST("/data-tables/{slug}/columns/{col}/delete", dropDataTableColumn)
	r.GET("/data-tables/{slug}/export.csv", exportDataTableCSV)
}

func requireAdmin(c *tool.Ctx) bool {
	if u := login.GetUser(c.Context()); u == nil || !u.IsAdmin() {
		c.Error(http.StatusForbidden, "admins only")
		return false
	}
	return true
}

func settingsPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	if u := login.GetUser(c.Context()); u == nil || !u.IsAdmin() {
		c.Error(http.StatusForbidden, "admins only")
		return
	}
	rows := globalConfigs.ListOwned("agents")
	// Split system_prompt_append out — rendered in its own panel with a
	// Reset button. The rest fall through to the generic ConfigsTable.
	// Skip Hidden rows — those belong to dedicated pages (Channels,
	// Providers, Workspaces) and must not leak onto generic Settings.
	// default_provider is a dropdown whose options are the live provider
	// instances (type or type/name), not a hardcoded list. The seed tag is
	// a bare `dropdown` (options "true"), so inject the real options here —
	// this page reads configs straight from the DB and does NOT run the
	// manager's config decorator, so without this the dropdown would show
	// the literal "true". Empty when no instances load → just "— select —".
	providerOpts := provider.DropdownOptions()
	current := ""
	rest := rows[:0:len(rows)]
	for _, r := range rows {
		if r.Hidden {
			continue
		}
		if r.Key == "system_prompt" {
			current = r.Value
			continue
		}
		if r.Key == "default_provider" {
			r.Options = providerOpts
		}
		rest = append(rest, r)
	}
	c.HTML(view.SettingsPage(view.SettingsVM{
		Layout:              sidebarVM(c, "settings", ""),
		Base:                c.Base(),
		Rows:                rest,
		SystemPromptCurrent: current,
		SystemPromptDefault: systemprompt.DefaultSystemPrompt(),
	}))
}

// sidebarVM builds AgentsLayoutVM for the sidebar session list.
// activeSessionID is set on session detail pages to highlight the current row.
func sidebarVM(c *tool.Ctx, activePage, activeSessionID string) view.AgentsLayoutVM {
	return sidebarVMScoped(c, activePage, activeSessionID, "")
}

// projectAccess captures a caller's session/project visibility for one
// request. seeAll is true for admins/owners (no filtering). Otherwise only
// resources whose ID is in `projects` are visible. userID is the caller's
// own ID, used to keep unscoped sessions visible to their creator.
type projectAccess struct {
	seeAll   bool
	userID   string
	projects map[string]struct{}
}

// allowProject reports whether the caller may see the project with projectID.
func (a projectAccess) allowProject(projectID string) bool {
	if a.seeAll {
		return true
	}
	_, ok := a.projects[projectID]
	return ok
}

// allowSession reports whether the caller may see a session with the given
// project + owner. Project-bound sessions follow project access. Unscoped
// sessions (no ProjectID) aren't covered by any project tag, so a non-admin
// may only see their OWN unscoped sessions — ownerless ones (UserID == "")
// are admin-only, never shown to other users.
//
// participants widens "own" to everyone who has spoken in the session, so a
// Slack thread stays openable by every person in it and not just whoever
// happened to send its first message. Callers pass session.Meta.Participants
// raw — nil on sessions predating the field, where userID alone is the
// answer — so this check stays allocation-free over a long session list.
func (a projectAccess) allowSession(projectID, userID string, participants []string) bool {
	if a.seeAll {
		return true
	}
	if projectID == "" {
		// Unscoped session: visible only to the people in it. Ownerless
		// unscoped sessions (UserID == "") are hidden from everyone while
		// AdminSeeAll is off — no one is scoped to "see all".
		if userID != "" && userID == a.userID {
			return true
		}
		for _, id := range participants {
			if id != "" && id == a.userID {
				return true
			}
		}
		return false
	}
	_, ok := a.projects[projectID]
	return ok
}

// allowDataTable reports whether the caller may see/mutate the data table
// with the given slug + owner. Access is tag-driven — the "owner:<slug>" tag
// created for the owner and grantable to others by an admin — mirroring the
// resource-owner model workflows and skills use (the slug is the resource id,
// already unioned into `projects` via AccessibleResourceIDs). A direct-owner
// fallback keeps the creator's access even when the tags service is unwired.
func (a projectAccess) allowDataTable(slug, ownerUserID string) bool {
	if a.seeAll {
		return true
	}
	if _, ok := a.projects[slug]; ok {
		return true
	}
	return ownerUserID != "" && ownerUserID == a.userID
}

// adminSeeAll reports whether the admin_see_all_sessions knob is on. When
// true, admins regain the legacy unrestricted view of every project and
// session. Default (and on missing config) is false: admins are scoped like
// regular users. Connectors are a separate knob — see
// adminscope.AdminSeeAllConnectors.
func adminSeeAll() bool {
	if globalConfigs == nil {
		return false
	}
	return adminscope.AdminSeeAllSessions(globalConfigs)
}

// grantCacheTTL bounds how stale a user's DB-derived grants may be.
// callerProjectAccess runs on every dashboard request, and the tag +
// shared-resource resolution behind it costs 1 + O(projects + data tables)
// DB queries — a user who lives in the dashboard pays that on every click.
// Only the DB-backed grants ride the cache; ownership is re-read from the
// in-memory registry on every call, so a project you just created appears
// immediately. The cost of the cache is that a granted or revoked tag takes
// at most this long to show.
const grantCacheTTL = 15 * time.Second

type grantCacheEntry struct {
	set    map[string]struct{}
	expiry time.Time
}

// grantCache holds each user's cached DB-derived grant set, keyed by user
// id. Entries are replaced whole, never mutated — readers share them.
var grantCache sync.Map

// cachedGrantSet resolves the DB-backed part of the caller's access — tag
// grants, tag-shared projects, tag-shared data tables — through a short
// per-user cache. The returned map is SHARED: callers must copy before
// adding to it.
func cachedGrantSet(ctx context.Context, u *entity.User) map[string]struct{} {
	if e, ok := grantCache.Load(u.ID); ok {
		if ent := e.(grantCacheEntry); time.Now().Before(ent.expiry) {
			return ent.set
		}
	}
	set := make(map[string]struct{})
	if globalTagsSvc != nil {
		got, err := globalTagsSvc.AccessibleResourceIDs(ctx, u.ID)
		if err != nil {
			log.Ctx(ctx).Warn().Err(err).Msg("resolve accessible projects")
		} else {
			set = got
		}
	}
	isAdmin := u.IsAdmin()
	for pid, p := range globalMgr.Registry().Projects() {
		// Owned / ownerless-for-admin projects need no DB lookup here — the
		// caller unions ownership in fresh. Skipping them keeps the cache
		// fill to the projects that actually need a tag check.
		if p.Meta.OwnerUserID == u.ID || (p.Meta.OwnerUserID == "" && isAdmin) {
			continue
		}
		// Tag-filter grant: an admin shares a project on /admin/projects, which
		// writes tool_tags on path "/projects/<id>". A user who carries any of
		// the project's filter tags is admitted — the same tag-share mechanism
		// tools use, but via CanAccessSharedResource, NOT CanAccessTool: an
		// untagged project stays private to its owner instead of leaking to
		// every authenticated user.
		if globalAuth != nil &&
			globalAuth.CanAccessSharedResource(ctx, u, "/projects/"+pid) {
			set[pid] = struct{}{}
		}
	}
	// Data tables are taggable the same way: /admin/data-tables writes tool_tags
	// on path "/data-tables/<slug>". Union any slug the caller may reach by
	// filter tag into the same set — allowDataTable reads `set[slug]`, so a
	// tag-shared table becomes visible in the list and mutable via the widget,
	// not just tables owned outright or granted an owner:<slug> tag. Same
	// untagged-stays-private rule as projects (CanAccessSharedResource).
	if globalAuth != nil && globalDataTables != nil {
		for _, slug := range globalDataTables.ListTables() {
			if _, ok := set[slug]; ok {
				continue
			}
			if globalAuth.CanAccessSharedResource(ctx, u, "/data-tables/"+slug) {
				set[slug] = struct{}{}
			}
		}
	}
	// Cache only when the backing services exist: with them unwired (tests,
	// minimal boots) the build above is free, and caching would let one
	// test world leak grants into the next.
	if globalTagsSvc != nil || globalAuth != nil {
		grantCache.Store(u.ID, grantCacheEntry{set: set, expiry: time.Now().Add(grantCacheTTL)})
	}
	return set
}

// callerProjectAccess resolves the caller's project visibility once per
// request: DB-derived grants through a short per-user cache, ownership
// fresh from the in-memory registry. Unauthenticated and admin/owner
// callers see everything.
func callerProjectAccess(c *tool.Ctx) projectAccess {
	u := login.GetUser(c.Context())
	// No user in context = internal / MCP caller: unrestricted.
	if u == nil {
		return projectAccess{seeAll: true}
	}
	return projectAccessForUser(c, u)
}

// projectAccessForUser resolves which projects a SPECIFIC user reaches.
//
// Split out of callerProjectAccess because the workflow editor asks it about
// somebody else: a workflow's runs borrow its owner's identity, so "will this
// actually work?" is a question about the OWNER's access, not the viewer's.
// A nil user reaches nothing — unlike the caller path, where nil means an
// internal call with no human to scope to.
func projectAccessForUser(c *tool.Ctx, u *entity.User) projectAccess {
	return projectAccessForUserCtx(c.Context(), u)
}

// projectAccessForUserCtx is projectAccessForUser off a bare context, for
// callers that ask about someone other than the request's user with no
// request at hand (the share checks).
func projectAccessForUserCtx(ctx context.Context, u *entity.User) projectAccess {
	if u == nil {
		return projectAccess{}
	}
	// Admins see everything only when AdminSeeAll is on (legacy behaviour).
	// With it off (default) an admin is scoped like a regular user, falling
	// through to the tag-based path below — keeps the admin's own session
	// list and conversation history clean and private.
	if u.IsAdmin() && adminSeeAll() {
		return projectAccess{seeAll: true}
	}
	return scopedProjectAccess(ctx, u)
}

// scopedProjectAccess is the projects u reaches with no see-all bypass:
// owned, tag-granted, or (for an admin) ownerless. Anything made to run
// IN a project for u — not merely shown to them — is held to it.
func scopedProjectAccess(ctx context.Context, u *entity.User) projectAccess {
	grants := cachedGrantSet(ctx, u)
	// Copied before the ownership union below: the cached map is shared
	// across requests and must never be written to.
	set := make(map[string]struct{}, len(grants)+8)
	for k := range grants {
		set[k] = struct{}{}
	}
	// Union tag grants with project ownership, re-read fresh every call. Some
	// legacy projects can predate owner tags (or lose their tag rows), but
	// their metadata still records the creator — a scoped admin/user must
	// keep access to projects they own even when AdminSeeAll is off.
	//
	// Ownerless projects (OwnerUserID == "") are NOT a public escape hatch:
	// they are admin-only by default. A non-admin reaches one only via an
	// explicit tag grant (already unioned in from the cached set above),
	// never just because it lacks an owner. Without this guard every
	// authenticated user could see (and open) every ownerless project + its
	// sessions in Recent.
	isAdmin := u.IsAdmin()
	for pid, p := range globalMgr.Registry().Projects() {
		if p.Meta.OwnerUserID == u.ID || (p.Meta.OwnerUserID == "" && isAdmin) {
			set[pid] = struct{}{}
		}
	}
	return projectAccess{userID: u.ID, projects: set}
}

// sidebarOwnerScope resolves the sidebar's Your/All choice. The ?sb= query
// wins and is persisted to a cookie so the choice survives navigation; the
// cookie carries it between pages; the default is "me" — the sidebar is
// your recent work unless you deliberately widen it.
func sidebarOwnerScope(c *tool.Ctx) string {
	const cookieName = "wick_sidebar_owner"
	switch v := strings.TrimSpace(c.Query("sb")); v {
	case "me", "all":
		http.SetCookie(c.W, &http.Cookie{
			Name: cookieName, Value: v, Path: "/",
			MaxAge: 365 * 24 * 3600, SameSite: http.SameSiteLaxMode,
		})
		return v
	}
	if ck, err := c.R.Cookie(cookieName); err == nil && ck.Value == "all" {
		return "all"
	}
	return "me"
}

// sidebarOwnerHref rebuilds the CURRENT page URL with ?sb= set — the toggle
// is a plain link, so it works on every page the sidebar renders on without
// any script.
func sidebarOwnerHref(c *tool.Ctx, v string) string {
	u := *c.R.URL
	q := u.Query()
	q.Set("sb", v)
	u.RawQuery = q.Encode()
	return u.RequestURI()
}

// sidebarVMScoped builds the sidebar VM, optionally scoped to a project.
// When scopedProjectID is set, the Recent list is filtered to that
// project's sessions and the scoped breadcrumb renders.
func sidebarVMScoped(c *tool.Ctx, activePage, activeSessionID, scopedProjectID string) view.AgentsLayoutVM {
	const sidebarCap = 10
	access := callerProjectAccess(c)
	allSessions := globalMgr.Registry().Sessions()
	// Same filter the JSON list uses, so the templ sidebar and /api/sessions
	// never disagree about what a conversation is — sub-agent sessions are
	// dropped here too, since they belong to their parent's rail panel.
	ids := accessibleSessionIDs(globalMgr.Registry().SessionIDs(), allSessions, access, scopedProjectID)
	// The sidebar defaults to YOUR recent work (plus ticket-assigned
	// sessions under ticket mode); the Yours/All toggle widens it to
	// everything you may see. Same helper the JSON list uses, so the two
	// never disagree about what "yours" means.
	sidebarOwner := sidebarOwnerScope(c)
	if sidebarOwner == "me" {
		ids = ownedSessionIDs(c, ids, allSessions, scopedProjectID)
	}
	lc := sidebarLifecycles()
	// Running first, then last use — and only then the cap, so a busy
	// session never falls off the list for being touched eleventh.
	ids = orderSidebarIDs(ids, allSessions, lc)
	if len(ids) > sidebarCap {
		ids = ids[:sidebarCap]
	}
	// Read labels concurrently — buffered channel = no goroutine leak.
	type result struct{ id, label string }
	ch := make(chan result, len(ids)) // buffered: goroutines never block
	for _, id := range ids {
		id := id
		go func() { ch <- result{id, loadFirstUserMessage(globalLayout, id, 40)} }()
	}
	labels := make(map[string]string, len(ids))
	for range ids {
		r := <-ch
		labels[r.id] = r.label
	}
	close(ch)
	allProjects := globalMgr.Registry().Projects()
	allProjectIDs := globalMgr.Registry().ProjectIDs()
	if !access.seeAll {
		filtered := allProjectIDs[:0:0]
		for _, pid := range allProjectIDs {
			if _, ok := allProjects[pid]; ok && access.allowProject(pid) {
				filtered = append(filtered, pid)
			}
		}
		allProjectIDs = filtered
		filteredMap := make(map[string]project.Project, len(filtered))
		for _, pid := range filtered {
			filteredMap[pid] = allProjects[pid]
		}
		allProjects = filteredMap
	}
	allProjectIDs = withoutAgentProjects(allProjectIDs, allProjects, scopedProjectID)
	return view.AgentsLayoutVM{
		Base:                c.Base(),
		ActivePage:          activePage,
		SidebarIDs:          ids,
		SidebarSessions:     globalMgr.Registry().Sessions(),
		SidebarLifecycle:    lc,
		SidebarLabels:       labels,
		ActiveSessionID:     activeSessionID,
		IdleTimeoutMs:       globalPool.IdleTimeout().Milliseconds(),
		Projects:            allProjects,
		ProjectList:         allProjectIDs,
		SidebarOwner:        sidebarOwner,
		SidebarOwnerMeHref:  sidebarOwnerHref(c, "me"),
		SidebarOwnerAllHref: sidebarOwnerHref(c, "all"),
		ScopedProjectID:     scopedProjectID,
		PinnedProjectID:     pinnedProjectID(c),
		SharedOwners:        sharedProjectOwners(c, allProjects, allProjectIDs),
		ShellAssetURL:       spaAssetURL("shell"),
		AirouterVisible:     AirouterVisible(c.Context()),
		ProvidersVisible:    HasManageableProvider(c),
	}
}

// sharedProjectOwners maps each of ids that has an owner other than the
// caller to that owner's display name ("another user" when it cannot be
// resolved). A project without an owner (protected/legacy) is nobody's
// and never shows as shared.
func sharedProjectOwners(c *tool.Ctx, projects map[string]project.Project, ids []string) map[string]string {
	me := actorID(c)
	owners := map[string]string{}
	need := map[string]bool{}
	for _, id := range ids {
		if p, ok := projects[id]; ok && p.Meta.OwnerUserID != "" && p.Meta.OwnerUserID != me {
			owners[id] = p.Meta.OwnerUserID
			need[p.Meta.OwnerUserID] = true
		}
	}
	if len(owners) == 0 {
		return nil
	}
	names := userNames(c, need)
	for id, uid := range owners {
		if n := names[uid]; n != "" {
			owners[id] = n
		} else {
			owners[id] = "another user"
		}
	}
	return owners
}

func isShared(owners map[string]string, id string) bool {
	_, ok := owners[id]
	return ok
}

// withoutAgentProjects drops the Team app's agent projects from the
// sidebar's Projects list, unless one was set to show there too
// (project.VisibleTag). They stay in the projects map, so a session in
// one still shows its project name, and the one being viewed (reached by
// URL or from the agent) is kept so the open page has its row.
func withoutAgentProjects(ids []string, projects map[string]project.Project, keep string) []string {
	out := make([]string, 0, len(ids))
	for _, pid := range ids {
		if p, ok := projects[pid]; ok && !project.ShowsInProjects(p.Meta) && pid != keep {
			continue
		}
		out = append(out, pid)
	}
	return out
}

// projectChoices builds the picker rows for the compose form / move menu
// from the registry projects, ordered by display name. Non-admin users only
// see their own personal project.
// createSessionQuick creates a session with defaults (no form) and redirects.
func createSessionQuick(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	prov := "claude"
	// Use first healthy provider if available
	if ps := providerChoicesFor(c); len(ps) > 0 {
		prov = ps[0].Type
	}
	id := uuid.New().String()
	_, err := globalMgr.CreateSession(c.Context(), session.CreateOptions{
		ID:     id,
		Origin: session.OriginUI,
		Preset: "default",
		UserID: actorID(c),
	})
	if err != nil {
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	if err := globalMgr.AddAgent(id, "main", prov); err != nil {
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	c.Redirect(c.Base()+"/sessions/"+id, http.StatusSeeOther)
}

// ── guards ────────────────────────────────────────────────────────────

func notReady(c *tool.Ctx) bool {
	if globalMgr == nil || globalPool == nil {
		c.Error(http.StatusServiceUnavailable, "agents not initialised — check server boot logs")
		return true
	}
	return false
}

// idleTimeoutMs returns the configured agents idle timeout in milliseconds.
// Falls back to 120 000 ms when globalConfigs is unavailable or the key is unset.
func idleTimeoutMs() int {
	if globalConfigs != nil {
		if n, err := strconv.Atoi(globalConfigs.GetOwned("agents", "idle_timeout_sec")); err == nil && n > 0 {
			return n * 1000
		}
	}
	return 120 * 1000
}

// ownsSession reports whether the caller may access sess. App owners (and
// admins while AdminSeeAll is on) see all sessions; everyone else may only
// access sessions they own OR sessions belonging to a project they can reach
// (via project tag grants / project ownership). This mirrors the sidebar's
// allowSession path so a session shown in the list is also openable. Ownerless
// UNSCOPED sessions (ProjectID=="" && UserID=="") are reachable only by the
// owner / see-all caller — they are not a public escape hatch.
func ownsSession(c *tool.Ctx, sess session.Session) bool {
	u := login.GetUser(c.Context())
	if u == nil {
		return true
	}
	if u.CanSeeAllSessions() {
		return true
	}
	if u.IsAdmin() && adminSeeAll() {
		return true
	}
	// A group or ticket room member's backing session holds its person's
	// side of the thread and its tool output: theirs alone, never the
	// project's or the room's.
	if sess.Meta.GroupSessionID != "" {
		return u.ID == sess.Meta.UserID
	}
	if p, ok := uiAgentChat(c.Context(), sess); ok {
		// A shared agent's chats are open to everyone it belongs to right
		// now — its owner and each recipient (the Chats drawer's All tab).
		if agentChatViewer(c.Context(), u.ID, sess, p) {
			return true
		}
		// Otherwise a recipient's chat is its recipient's alone, and only
		// while the agent is still shared with them.
		if team.IsSharedChat(sess.Meta, &p) {
			return sharedChatAllowed(c.Context(), u.ID, sess, p)
		}
		// A recipient who spoke in the owner's chat is a participant of
		// it; that opens nothing once the share is gone.
		if u.ID != sess.Meta.UserID && u.ID != p.OwnerUserID {
			return callerProjectAccess(c).allowSession(sess.Meta.ProjectID, sess.Meta.UserID, nil)
		}
	}
	// Owner or any other person who has spoken in it: a Slack thread is
	// shared work, so replying into one must not leave it unopenable.
	if sess.Meta.IsParticipant(u.ID) {
		return true
	}
	// Project-scoped sessions are reachable by anyone with access to the
	// project (tag grant, ownership, or ownerless/system project) — same rule
	// the sidebar uses, keeping list visibility and detail access consistent.
	return callerProjectAccess(c).allowSession(sess.Meta.ProjectID, sess.Meta.UserID, sess.Meta.Participants)
}

// sessionAccessMW gates every route under /sessions/{id} and /api/sessions/{id}:
// the caller must be allowed to access the session named by the {id} path value
// (ownsSession — owner, project grant, or admin/see-all). Registered once via
// r.Use, so any current OR future subroute (conversation, files, approvals,
// asks, workspace, …) is covered without each handler repeating the check.
// 404 on no access — don't confirm a session exists to a caller who can't see
// it. notReady is left to the handlers (the mux only mounts these when up).
func sessionAccessMW(next tool.HandlerFunc) tool.HandlerFunc {
	return func(c *tool.Ctx) {
		if globalMgr == nil {
			next(c)
			return
		}
		sess, ok := globalMgr.Registry().Session(c.PathValue("id"))
		if !ok || !ownsSession(c, sess) {
			c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
			return
		}
		if sess.Meta.TicketRoom != nil && !roomRouteAllowed(c, sess) {
			return
		}
		next(c)
	}
}

// roomRouteAllowed keeps a ticket room to what a room is: read it, send to
// it (sendRoomMessage), stop or follow it (roomPostAllowed). Moving it to another project, switching its
// provider, scheduling into it, its workspace and files — none applies to
// a thread that never runs a provider itself, and several would detach it
// from its ticket. Deleting it is for its creator, once its ticket is gone
// (deleting the ticket removes its room). Answers the refusal itself.
func roomRouteAllowed(c *tool.Ctx, sess session.Session) bool {
	switch c.R.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	path := strings.TrimRight(c.R.URL.Path, "/")
	if c.R.Method == http.MethodPost && roomPostAllowed(path, sess.ID) {
		return true
	}
	if c.R.Method == http.MethodDelete && strings.HasSuffix(path, "/sessions/"+sess.ID) {
		if actorID(c) == sess.Meta.UserID && !ticket.Exists(globalLayout, sess.Meta.ProjectID, sess.Meta.TicketRoom.TicketID) {
			return true
		}
		c.JSON(http.StatusBadRequest, map[string]string{"error": "a ticket room goes with its ticket — delete the ticket instead"})
		return false
	}
	c.JSON(http.StatusBadRequest, map[string]string{"error": errRoomSession})
	return false
}

// roomPostAllowed is the POST allowlist of a ticket room: sending, and the
// controls any member needs — stopping a stuck run (kill, cancel a
// connector run, drop the queue) and following the room's notifications.
// Anything else (provider, project move, files, …) stays refused.
func roomPostAllowed(path, sid string) bool {
	i := strings.LastIndex(path, "/sessions/"+sid+"/")
	if i < 0 {
		return false
	}
	switch rest := path[i+len("/sessions/"+sid+"/"):]; rest {
	case "send", "kill", "dequeue", "subscribe", "unsubscribe":
		return true
	default:
		parts := strings.Split(rest, "/")
		return len(parts) == 3 && parts[0] == "runs" && parts[1] != "" && parts[2] == "cancel"
	}
}

// projectAccessMW gates every route under /projects/{id} and /api/projects/{id}
// by project access (allowProject — owner, tag grant, or ownerless-if-admin).
// "/projects/{id}/pin", settings, update, delete all inherit it; siblings
// without an {id} segment (/projects, /projects/options) are not covered. The
// special "new" id (create form / draft) is allowed through — there's no
// project to gate yet. 404 on no access so existence isn't leaked.
func projectAccessMW(next tool.HandlerFunc) tool.HandlerFunc {
	return func(c *tool.Ctx) {
		id := c.PathValue("id")
		if id == "new" || globalMgr == nil {
			next(c)
			return
		}
		// Honest errors: "does not exist" and "you may not see it" are
		// different problems with different fixes, so they answer with
		// different statuses AND get logged — a caller debugging an
		// integration must not have to guess which one they hit.
		uid := ""
		if u := login.GetUser(c.Context()); u != nil {
			uid = u.ID
		}
		deny := func(status int, msg, reason string) {
			ev := log.Ctx(c.Context()).Debug()
			if bearerToken(c.R) != "" {
				// A bearer caller is a machine integration someone is
				// actively debugging — warn, not debug.
				ev = log.Ctx(c.Context()).Warn()
			}
			ev.Str("project", id).Str("user", uid).Str("reason", reason).
				Msg("project access denied")
			c.JSON(status, map[string]string{"error": msg})
		}
		if _, known := globalMgr.Registry().Project(id); !known {
			deny(http.StatusNotFound, "project not found", "project not in registry")
			return
		}
		if !callerProjectAccess(c).allowProject(id) {
			deny(http.StatusForbidden, "you don't have access to this project",
				"caller lacks access (not owner, no tag grant, adminSeeAll off)")
			return
		}
		next(c)
	}
}

// projectOwnerMW narrows projectAccessMW to the project's owner for the
// routes that reconfigure or delete a project: the settings page and its
// API, ticket config and integrations, delete. A tag grant lets a member
// work in the project every day (board, tickets, sessions, pin) — those
// routes stay on projectAccessMW alone — but not change or remove it,
// since a delete takes every session and ticket with it. Ownerless
// projects stay admin-only (project.CanManage). It wraps single handlers
// rather than a prefix, so it runs after projectAccessMW has answered 404
// for an unknown id; no user in context is an internal caller and passes.
func projectOwnerMW(next tool.HandlerFunc) tool.HandlerFunc {
	return func(c *tool.Ctx) {
		id := c.PathValue("id")
		u := login.GetUser(c.Context())
		if id == "new" || globalMgr == nil || u == nil {
			next(c)
			return
		}
		p, ok := globalMgr.Registry().Project(id)
		if !ok {
			c.JSON(http.StatusNotFound, map[string]string{"error": "project not found"})
			return
		}
		if !callerCanManageProject(c, p.Meta) {
			logNotProjectOwner(c, id)
			c.JSON(http.StatusForbidden, map[string]string{"error": team.ErrNotProjectOwner.Error()})
			return
		}
		next(c)
	}
}

// callerCanManageProject is projectOwnerMW's rule for a handler that
// answers the refusal itself. No user in context is an internal caller.
func callerCanManageProject(c *tool.Ctx, meta project.Meta) bool {
	u := login.GetUser(c.Context())
	return u == nil || project.CanManage(meta, u.ID, u.IsAdmin())
}

// logNotProjectOwner records an owner-gate refusal the way projectAccessMW
// records its own: debug for a browser, warn for a bearer integration.
func logNotProjectOwner(c *tool.Ctx, id string) {
	uid := ""
	if u := login.GetUser(c.Context()); u != nil {
		uid = u.ID
	}
	ev := log.Ctx(c.Context()).Debug()
	if bearerToken(c.R) != "" {
		ev = log.Ctx(c.Context()).Warn()
	}
	ev.Str("project", id).Str("user", uid).Str("reason", "caller is not the project owner").
		Msg("project access denied")
}

// ensurePersonalProjectForUser auto-creates a personal project for a non-admin
// user on their first agents access, then pins it so pinnedProjectID() returns
// it on subsequent visits. Best-effort: errors are logged and do not block access.
func ensurePersonalProjectForUser(c *tool.Ctx) {
	if globalMgr == nil || globalAuth == nil {
		return
	}
	u := login.GetUser(c.Context())
	if u == nil || u.IsAdmin() {
		return
	}
	pid, err := project.FindPersonalProject(globalLayout, u.ID)
	if err != nil {
		log.Ctx(c.Context()).Warn().Err(err).Str("user", u.ID).Msg("findPersonalProject failed")
		return
	}
	if pid == "" {
		opt := project.PersonalProjectOptions(uuid.New().String(), u.ID, u.Name)
		p, cerr := globalMgr.CreateProject(c.Context(), opt)
		if cerr != nil {
			log.Ctx(c.Context()).Warn().Err(cerr).Str("user", u.ID).Msg("createPersonalProject failed")
			return
		}
		pid = p.Meta.ID
		if globalTagsSvc != nil {
			_ = globalTagsSvc.CreateResourceOwnerTag(c.Context(), pid, u.ID)
		}
	}
	if u.Metadata.PinnedAgentProjectID == pid {
		return
	}
	if err := globalAuth.SetPinnedAgentProject(c.Context(), u.ID, pid); err != nil {
		log.Ctx(c.Context()).Warn().Err(err).Str("user", u.ID).Msg("pin personal project failed")
	}
}

// newSessionCompose renders the Svelte compose SPA shell. No session is
// persisted here — that only happens in startNewSession when the SPA POSTs
// back with a non-empty message.
func newSessionCompose(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	// "Open Team when I open Agents" (Team settings): the bare landing
	// becomes the Team app. Checked before the pinned-project redirect,
	// which would otherwise add a query and hide the landing from it.
	if teamLandingRedirect(c) {
		c.Redirect(c.Base()+"/team", http.StatusFound)
		return
	}
	ensurePersonalProjectForUser(c)
	access := callerProjectAccess(c)
	scoped := c.Query("project")
	if scoped != "" {
		if _, ok := globalMgr.Registry().Project(scoped); !ok || !access.allowProject(scoped) {
			scoped = ""
		}
	}
	// No explicit project in the URL: fall back to the user's pinned project
	// (their personal default) and redirect so the URL carries ?project=. The
	// new-session SPA reads ?project= to prefill the composer — without the
	// redirect it has no way to know the active project.
	if scoped == "" && c.Query("project") == "" {
		if pinned := pinnedProjectID(c); pinned != "" && access.allowProject(pinned) {
			c.Redirect(c.Base()+"/?project="+pinned, http.StatusSeeOther)
			return
		}
	}
	layout := sidebarVMScoped(c, "new", "", scoped)
	layout.FullBleed = true
	c.HTML(view.NewSessionSPA(view.NewSessionSPAVM{
		Layout:   layout,
		Base:     c.Base(),
		AssetURL: spaAssetURL("new-session"),
	}))
}

// resolveSessionProvider decides which provider a new session's agent
// spawns with, in priority order:
//
//  1. the explicit form value (composer dropdown), when non-empty;
//  2. the project's Defaults.Provider, when the session is scoped to a
//     project that has one set;
//  3. the first healthy instance reported by the cache;
//  4. the canonical "claude" type as a last resort.
//
// The result is normalized to the "type/name" form the spawn path
// expects (bare "claude" → "claude/claude"). Without this, a custom
// instance set as a project default never reached agents.json — the
// session always span with the base provider. See the provider switch
// path in pool.go which splits "type/name" back apart on spawn.
// splitProviderModel separates a compose provider value that may encode a
// pinned model as "type/name::modelID" (multi-model providers like wick)
// into (providerValue, modelID). No "::" → modelID is "".
func splitProviderModel(v string) (provider, modelID string) {
	if i := strings.Index(v, "::"); i >= 0 {
		return v[:i], v[i+2:]
	}
	return v, ""
}

// resolveSessionTarget resolves the provider AND model a new session runs
// on, as one unit.
//
// formModel is the model the composer packed alongside its provider value;
// it is only meaningful when formValue named a provider, because a model id
// resolves against one instance's registry. When the form named no
// provider and the project supplies one, the project's model comes with it
// — dropping it (as resolving provider alone used to) is what made a
// project unable to pin anything finer than an instance.
//
// Priority: the form's pair → the project's pair → the first healthy
// instance (no model) → canonical "claude" (no model).
func resolveSessionTarget(c *tool.Ctx, formValue, formModel, projectID string) (providerKey, modelID string) {
	if prov := strings.TrimSpace(formValue); prov != "" {
		return normalizeProviderKey(prov), strings.TrimSpace(formModel)
	}
	if projectID != "" {
		if p, perr := project.Load(globalLayout, projectID); perr == nil {
			if prov := strings.TrimSpace(p.Meta.Defaults.Provider); prov != "" {
				return normalizeProviderKey(prov), strings.TrimSpace(p.Meta.Defaults.Model)
			}
		}
	}
	// Neither level named a provider, so no level named a model either: an
	// instance picked here is one nobody chose a model on.
	if ps := providerChoicesFor(c); len(ps) > 0 {
		return normalizeProviderKey(ps[0].Type + "/" + ps[0].Name), ""
	}
	return normalizeProviderKey("claude"), ""
}

// userSessionTarget is resolveSessionTarget with no form, for uid rather
// than the request's caller: the project's default, else the first
// provider uid may use, else claude.
func userSessionTarget(ctx context.Context, uid, projectID string) (providerKey, modelID string) {
	if projectID != "" {
		if p, perr := project.Load(globalLayout, projectID); perr == nil {
			if prov := strings.TrimSpace(p.Meta.Defaults.Provider); prov != "" {
				return normalizeProviderKey(prov), strings.TrimSpace(p.Meta.Defaults.Model)
			}
		}
	}
	if u, err := lookupWorkflowOwner(ctx, uid); err == nil && u != nil {
		for _, ps := range providerChoicesCached(ctx) {
			if userCanAccessProvider(ctx, u, provider.Type(ps.Type), ps.Name) {
				return normalizeProviderKey(ps.Type + "/" + ps.Name), ""
			}
		}
	}
	return normalizeProviderKey("claude"), ""
}

// modelWithProvider returns the model only when a provider accompanies it.
//
// A model id is scoped to one provider instance's registry, so a stored
// pin with no provider beside it is an orphan: whichever instance the
// project later resolves to would inherit a pin chosen for a different
// one. Keeping the rule in a helper means every project write path applies
// it identically.
func modelWithProvider(providerKey, modelID string) string {
	if strings.TrimSpace(providerKey) == "" {
		return ""
	}
	return strings.TrimSpace(modelID)
}

// normalizeProviderKey returns the "type/name" form the spawn path
// expects. A bare "type" (no slash) becomes "type/type" — the canonical
// default instance for that type. Mirrors the same-named helper in the
// provider package's switch path so both routes agree on the key shape.
func normalizeProviderKey(key string) string {
	if strings.Contains(key, "/") {
		return key
	}
	return key + "/" + key
}

// startNewSession is the compose form's POST target. It creates the
// session, attaches the agent with the chosen provider, and queues the
// first message in one go — matching ChatGPT/Claude's "session exists
// only after first send" UX.
func startNewSession(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	// Compose form may be multipart (when files are attached) or
	// urlencoded. ParseMultipartForm short-circuits to ParseForm for
	// urlencoded bodies so calling it once is safe either way.
	if strings.HasPrefix(c.R.Header.Get("Content-Type"), "multipart/") {
		if err := c.R.ParseMultipartForm(maxMultipartTotal); err != nil {
			renderCompose(c, "", "parse form: "+err.Error())
			return
		}
	}
	text := trimFormText(c.Form("message"))
	hasFiles := c.R.MultipartForm != nil && len(c.R.MultipartForm.File["files"]) > 0
	if text == "" && !hasFiles {
		renderCompose(c, "", "Type a message or attach a file to start the session.")
		return
	}
	projectID := c.Form("project_id")
	provForm, formModel := splitProviderModel(c.Form("provider"))
	if !providerKeyAllowed(c, provForm) {
		c.Error(http.StatusForbidden, errNoProviderAccess(provForm))
		return
	}
	prov, modelID := resolveSessionTarget(c, provForm, formModel, projectID)
	// Team › Tickets starts a ticket's chat as the caller's own agent of
	// that project, else their Captain (team_captain=1). Resolved here,
	// never taken from the form, so a request cannot start a session as
	// anyone else's agent; neither leaves an ordinary session of the project.
	agentID := ""
	if c.Form("team_captain") == "1" {
		if p, ok := ticketResponder(c.Context(), actorID(c), projectID); ok {
			agentID = p.ID
			if key, ok := remoteProviderKey(p); ok {
				prov, modelID = key, ""
			}
		}
	}
	presetName := c.Form("preset")
	if presetName == "" {
		presetName = "default"
		if projectID != "" {
			if p, perr := project.Load(globalLayout, projectID); perr == nil && p.Meta.Defaults.Preset != "" {
				presetName = p.Meta.Defaults.Preset
			}
		}
	}
	id := uuid.New().String()
	if _, err := globalMgr.CreateSession(c.Context(), session.CreateOptions{
		ID:        id,
		ProjectID: projectID,
		Origin:    session.OriginUI,
		Preset:    presetName,
		UserID:    actorID(c),
		AgentID:   agentID,
	}); err != nil {
		log.Ctx(c.Context()).Error().Msgf("compose create session: %s", err.Error())
		renderCompose(c, text, err.Error())
		return
	}
	if err := globalMgr.AddAgent(id, "main", prov); err != nil {
		log.Ctx(c.Context()).Error().Msgf("compose add agent: %s", err.Error())
		renderCompose(c, text, err.Error())
		return
	}
	// Pin the chosen model (multi-model providers like wick) so the first
	// spawn uses it — same effect as an in-session /provider model pick.
	if modelID != "" {
		if err := session.SetModelID(globalLayout, id, "main", modelID); err != nil {
			log.Ctx(c.Context()).Warn().Msgf("compose set model id: %s", err.Error())
		}
	}
	// The effort picked on the new-session composer, for the provider +
	// model this session actually landed on: kept when that pair offers it
	// or has a nearest level to run it at (a Team responder may have moved
	// the session elsewhere).
	// "default" is kept too: picked on purpose, it stops a project default
	// from applying.
	if eff := strings.TrimSpace(c.Form("effort")); eff != "" {
		if info := provider.EffortInfoFor(c.Context(), prov, modelID, "", ""); provider.KeepableEffortPick(info, eff) {
			if err := session.SetEffort(globalLayout, id, "main", eff); err != nil {
				log.Ctx(c.Context()).Warn().Msgf("compose set effort: %s", err.Error())
			}
		}
	}
	// Pre-subscribe: the new-session composer carries a bell with a
	// hidden "subscribe" input that flips to "1" when toggled on. If
	// set, opt the calling user in to lifecycle pushes for this brand-
	// new session right after creation. Best-effort — registry failures
	// here would be confusing to surface inline because the session is
	// already live; log and continue.
	if c.Form("subscribe") == "1" {
		if u := login.GetUser(c.Context()); u != nil {
			if _, err := globalMgr.SubscribeUser(id, u.ID); err != nil {
				log.Ctx(c.Context()).Warn().Err(err).Str("session", id).Msg("compose pre-subscribe failed")
			}
		}
	}
	atts, err := saveUploadsFromMultipart(c, id, c.Base())
	if err != nil {
		log.Ctx(c.Context()).Error().Msgf("compose save uploads: %s", err.Error())
		renderCompose(c, text, err.Error())
		return
	}
	// Detach from HTTP ctx (see sendMessage note) — keep request_id for logs.
	bgCtx := withComposerSender(c, log.Ctx(c.Context()).WithContext(context.Background()), id)
	bgCtx = teamlink.WithPersonMessage(bgCtx)
	if err := globalPool.SendWithAttachments(bgCtx, id, "main", "ui", "user", text, "", atts); err != nil {
		log.Ctx(c.Context()).Error().Msgf("compose send: %s", err.Error())
		renderCompose(c, text, err.Error())
		return
	}
	c.Redirect(c.Base()+"/sessions/"+id, http.StatusSeeOther)
}

// renderCompose reports a failed startNewSession submit. The composer posts
// with fetch and navigates to res.url on any 2xx, so re-rendering the
// new-session shell here (what this used to do) read as success: the page
// reloaded to an empty "New session" and the error was gone. A plain-text
// 422 instead lands in the composer's catch, which toasts the body
// (fe/agents/new-session createSession). The composer keeps its own text,
// so message is unused.
func renderCompose(c *tool.Ctx, _, errMsg string) {
	if errMsg == "" {
		errMsg = "Failed to create session."
	}
	c.Error(http.StatusUnprocessableEntity, errMsg)
}

// ── Overview ──────────────────────────────────────────────────────────

func overviewPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	c.HTML(view.OverviewSPA(view.OverviewSPAVM{
		Layout:   sidebarVM(c, "overview", ""),
		Base:     c.Base(),
		AssetURL: spaAssetURL("overview"),
	}))
}

// ── Resources ─────────────────────────────────────────────────────────

// resourcesPage hosts the resource-usage SPA: what each agent is actually
// using now, and how that has moved over the retained window. It is the
// page an operator reads BEFORE choosing a memory limit, so it works with
// the guard switched off.
func resourcesPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	c.HTML(view.ResourcesSPA(view.ResourcesSPAVM{
		Layout:   sidebarVM(c, "resources", ""),
		Base:     c.Base(),
		AssetURL: spaAssetURL("resources"),
	}))
}

// connectorsPage hosts the manager SPA inside the Agents shell. It renders
// the SAME Vite bundle the /manager pages serve (asset URL + client-route
// base from manager.SPAMount), just wrapped in the Agents sidebar layout
// instead of the manager navbar. The SPA's API calls and internal links
// keep their /manager base, so no connector code moves — this is purely a
// host-shell swap. Auth is the standard agents gate; /manager/* routes run
// their own per-row checks.
func connectorsPage(c *tool.Ctx) {
	layout := sidebarVM(c, "connectors", "")
	layout.FullBleed = true
	assetURL, base := manager.SPAMount()
	c.HTML(view.ConnectorsPage(view.ConnectorsSPAVM{
		Layout:   layout,
		Base:     base,
		AssetURL: assetURL,
		// Deep is the client-route path forwarded by manager's connectors
		// redirect (?deep=/connectors/<key>/<id>...) so a reload of a manager
		// connectors URL reopens the same view here instead of the index.
		Deep: c.Query("deep"),
	}))
}

// ── Sessions ──────────────────────────────────────────────────────────

func sessionsPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	scoped := c.Query("project")
	if scoped != "" {
		if _, ok := globalMgr.Registry().Project(scoped); !ok {
			scoped = ""
		}
	}
	layout := sidebarVMScoped(c, "sessions", "", scoped)
	// FullBleed: the SPA owns its height (#app is h-full) so each panel —
	// session list, board columns, untracked rail, chat thread — scrolls
	// inside itself instead of the page scrolling as one. The default
	// wrapper div has no height, which collapsed that chain into a single
	// global scroll.
	layout.FullBleed = true
	c.HTML(view.Conversation(view.ConversationVM{
		Layout:        layout,
		Base:          c.Base(),
		AssetURL:      spaAssetURL("conversation"),
		ScmAsset:      spaAssetURL("scm"),
		IdleTimeoutMs: idleTimeoutMs(),
		RailPrefs:     railPrefsJSON(c),
		ViewerID:      viewerID(c),
		ViewerName:    viewerName(c),
	}))
}

// agentsAppPage hosts the full-screen Agents app.
func agentsAppPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	vm := view.AgentsAppVM{
		Base:          c.Base(),
		AssetURL:      spaAssetURL("conversation"),
		ScmAsset:      spaAssetURL("scm"),
		IdleTimeoutMs: idleTimeoutMs(),
		RailPrefs:     railPrefsJSON(c),
		ViewerID:      viewerID(c),
		ViewerName:    viewerName(c),
	}
	if u := login.GetUser(c.Context()); u != nil {
		vm.ThemeMode = "light"
		if ui.ThemeByID(ui.EffectiveTheme(u.Metadata.Theme)).IsDark {
			vm.ThemeMode = "dark"
		}
		vm.ThemeLight = ui.EffectiveLightTheme(u.Metadata.LightTheme)
		vm.ThemeDark = ui.EffectiveDarkTheme(u.Metadata.DarkTheme)
	}
	c.HTML(view.AgentsApp(vm))
}

// railPrefsJSON is the caller's saved rail layout, inlined into the SPA shell
// so the strip is right on the first paint rather than snapping into place
// once a fetch returns. Same record the API serves — this only gets it there
// sooner. An empty string means "no opinion", and the SPA fetches as before.
func railPrefsJSON(c *tool.Ctx) string {
	u := login.GetUser(c.Context())
	if u == nil {
		return ""
	}
	b, err := json.Marshal(u.Metadata.Rail)
	if err != nil {
		return ""
	}
	return string(b)
}

func createSession(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	projectID := c.Form("project_id")
	provForm, formModel := splitProviderModel(c.Form("provider"))
	if !providerKeyAllowed(c, provForm) {
		c.Error(http.StatusForbidden, errNoProviderAccess(provForm))
		return
	}
	prov, modelID := resolveSessionTarget(c, provForm, formModel, projectID)
	id := uuid.New().String()
	presetName := "default"
	if projectID != "" {
		if p, perr := project.Load(globalLayout, projectID); perr == nil && p.Meta.Defaults.Preset != "" {
			presetName = p.Meta.Defaults.Preset
		}
	}
	_, err := globalMgr.CreateSession(c.Context(), session.CreateOptions{
		ID:        id,
		ProjectID: projectID,
		Origin:    session.OriginUI,
		Preset:    presetName,
		UserID:    actorID(c),
	})
	if err != nil {
		log.Ctx(c.Context()).Error().Msgf("create session: %s", err.Error())
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	if err := globalMgr.AddAgent(id, "main", prov); err != nil {
		log.Ctx(c.Context()).Error().Msgf("add agent: %s", err.Error())
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	if modelID != "" {
		if err := session.SetModelID(globalLayout, id, "main", modelID); err != nil {
			log.Ctx(c.Context()).Warn().Msgf("create session set model id: %s", err.Error())
		}
	}
	c.Redirect(c.Base()+"/sessions/"+id, http.StatusSeeOther)
}

func sessionDetail(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.NotFound()
		return
	}
	// A sub-agent's own URL still has to resolve — someone may have
	// bookmarked or shared it — but it has no page of its own. Send it to
	// the parent conversation with the Sub-agents panel already open on
	// that child, which is where its transcript actually renders.
	if parent := sess.Meta.ParentSessionID; parent != "" {
		c.Redirect(c.Base()+"/sessions/"+parent+"?rail=subagents&sub="+id, http.StatusSeeOther)
		return
	}
	layout := sidebarVMScoped(c, "sessions", id, sess.Meta.ProjectID)
	// FullBleed for the same reason as sessionsPage — and it must match:
	// the SPA client-routes between list and detail without a reload, so
	// the two shells have to agree on who owns the scroll.
	layout.FullBleed = true
	c.HTML(view.Conversation(view.ConversationVM{
		Layout:         layout,
		Base:           c.Base(),
		AssetURL:       spaAssetURL("conversation"),
		ScmAsset:       spaAssetURL("scm"),
		InitialSession: id,
		IdleTimeoutMs:  idleTimeoutMs(),
		RailPrefs:      railPrefsJSON(c),
		ViewerID:       viewerID(c),
		ViewerName:     viewerName(c),
	}))
}

// errProviderSetByAgent answers a provider switch in the chat of a Team
// agent whose allow_provider_switch is off.
const errProviderSetByAgent = "provider is set by the agent — change it in agent Settings"

type switchProviderReq struct {
	Provider string `json:"provider"`
	// ModelID optionally pins a model id on the target provider instance
	// (currently meaningful for wick only). Empty = that provider's own
	// default-model resolution.
	ModelID string `json:"model_id,omitempty"`
}

// switchProvider changes the active provider on the current session
// in-place — the same path a "#codex" chat message takes: persist to
// agents.json, record a system turn, kill the running subprocess so the
// next message respawns with the new provider. The session id is
// unchanged; the caller just refreshes its state.
func switchProvider(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	var req switchProviderReq
	if err := c.BindJSON(&req); err != nil || req.Provider == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "provider required"})
		return
	}
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	// A Team agent's chat switches only while the agent allows it; a
	// started chat may switch too (the new provider starts fresh when it
	// cannot resume), so nothing here looks at the turn count.
	if agentForbidsSwitch(c.Context(), sess) {
		c.JSON(http.StatusForbidden, map[string]string{"error": errProviderSetByAgent})
		return
	}
	if !requireProviderKeyAccess(c, req.Provider) {
		return
	}
	agentName := sess.Meta.ActiveAgent
	if agentName == "" && len(sess.Agents) > 0 {
		agentName = sess.Agents[0].Name
	}
	if agentName == "" {
		c.JSON(http.StatusUnprocessableEntity, map[string]string{"error": "no agent in session"})
		return
	}
	bcast := globalBcast
	// UI passes no Reply: the single system turn (published via Notify) carries
	// the switch pill + note, so we don't want a duplicate assistant bubble.
	if err := provider.Switch(globalLayout, globalPool, id, agentName, req.Provider, provider.SwitchOptions{
		Source:  "ui",
		ModelID: req.ModelID,
		Notify: func(tag string, steps []string) {
			if bcast != nil {
				bcast.PublishSystemTurn(id, agentName, provider.SwitchChipText(tag, req.ModelID), steps)
			}
		},
	}); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := globalMgr.RefreshSession(id); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": "refresh session: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "switched", "provider": req.Provider})
}

type moveSessionReq struct {
	ProjectID string `json:"project_id"`
}

// moveSessionToProject moves the session to a different project in-place
// and kills any running subprocess so it respawns in the new folder on
// the next message. Empty project_id unscopes the session.
func moveSessionToProject(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	var req moveSessionReq
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "project_id required"})
		return
	}
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	if err := globalMgr.MoveSession(c.Context(), id, req.ProjectID); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// An open tab's git watcher is still on the old folder; re-point it.
	if moved, found := globalMgr.Registry().Session(id); found {
		RebindGitWatch(moved)
	}
	// Kill running subprocess so next Send respawns in the new folder.
	agentName := sess.Meta.ActiveAgent
	if agentName == "" && len(sess.Agents) > 0 {
		agentName = sess.Agents[0].Name
	}
	if agentName != "" {
		_ = globalPool.KillBy(id, agentName, "wick",
			"the session was moved to another project, so its process was restarted in the new folder")
	}
	c.JSON(http.StatusOK, map[string]string{"status": "moved", "project_id": req.ProjectID})
}

type sendReq struct {
	Text string `json:"text"`
	// ReplyTo is the turn id of the bubble the person clicked "Reply" on.
	// Only the id is taken from the client; see resolveReplyTo.
	ReplyTo string `json:"reply_to,omitempty"`
}

// viewerID is the wick user reading the page, inlined into the SPA shell so
// the conversation can tell this person's own messages from everyone else's
// on the first paint. Empty when there is no login session.
func viewerID(c *tool.Ctx) string {
	if u := login.GetUser(c.Context()); u != nil {
		return u.ID
	}
	return ""
}

// viewerName is the logged-in user's display name, falling back to the
// email when no name is set. The Agents roster shows it in its footer.
func viewerName(c *tool.Ctx) string {
	if u := login.GetUser(c.Context()); u != nil {
		if u.Name != "" {
			return u.Name
		}
		return u.Email
	}
	return ""
}

// withComposerSender stamps the logged-in user onto a detached send context
// as the message's sender.
//
// A composer send cannot just let the pool read the login session, because
// the send context is deliberately built from context.Background(): the pool
// spawns with exec.CommandContext, so inheriting the request context would
// SIGKILL the subprocess the moment the HTTP response returns. That detach
// drops the login session with everything else, which is why the sender has
// to be copied across explicitly here — the same thing a channel does with
// its own resolved sender.
//
// Without this a dashboard message is stored with no sender at all, so a
// thread mixing web and Slack turns can attribute the Slack ones and not its
// own — and the web turns come back anonymous on replay.
// withComposerSender attaches the signed-in human to a detached context so
// the pool can attribute the turn, and — since it is already the one place
// the web path resolves that person — records them on the session too.
//
// The ownership write is deliberately here rather than in each handler: both
// composer paths funnel through this helper, so one call covers them without
// a second mechanism to keep in step.
//
// EnsureSessionOwner is first-writer-wins, so this can only fill a session
// that has nobody attached; it never moves an existing owner. What it does
// for an already-owned session is add the sender to Participants, which is
// what keeps a shared conversation openable by the people actually in it.
func withComposerSender(c *tool.Ctx, bg context.Context, sessionID string) context.Context {
	u := login.GetUser(c.Context())
	if u == nil {
		return bg
	}
	if globalPool != nil && sessionID != "" {
		globalPool.EnsureSessionOwner(bg, sessionID, u.ID)
	}
	name := u.Name
	if name == "" {
		name = u.Email
	}
	// The pool reads the caller from ctx to decide whose MCP credential a
	// spawn gets. bg is detached from the request, so login.GetUser finds
	// nobody there: without this every web turn looked callerless, the spawn
	// fell back to the session OWNER's access, and RespawnOnCallerChange
	// never fired — a teammate typing into an admin's session ran as admin.
	bg = agentchannels.WithCallerUserID(bg, u.ID)
	return agentchannels.WithSender(bg, &store.Sender{
		ID:         u.ID,
		Name:       name,
		Channel:    "ui",
		WickUserID: u.ID,
	})
}

func sendMessage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	var req sendReq
	var atts []agentstore.Attachment
	// A reply is checked before anything acts on the message (an upload or
	// a provider switch included), so a refused reply_to changes nothing.
	var reply *store.ReplyTo

	// Accept multipart/form-data when files are attached; fall back to
	// the JSON shape so text-only sends from older clients still work.
	if strings.HasPrefix(c.R.Header.Get("Content-Type"), "multipart/") {
		if err := c.R.ParseMultipartForm(maxMultipartTotal); err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "parse form: " + err.Error()})
			return
		}
		req.Text = trimFormText(c.Form("text"))
		// The reply is checked before the uploads touch the disk, so a
		// refused reply_to leaves nothing behind.
		r, ok := validateReply(c, id, c.Form("reply_to"), req.Text)
		if !ok {
			return
		}
		reply = r
		// Nor may files go with a message an ordinary ticket session hands
		// to the sender's own agent: refused before they touch the disk.
		if c.R.MultipartForm != nil && len(c.R.MultipartForm.File) > 0 && ticketSessionRefusesFiles(c, id, req.Text) {
			c.JSON(http.StatusBadRequest, map[string]string{"error": errTicketSessionFiles})
			return
		}
		saved, err := saveUploadsFromMultipart(c, id, c.Base())
		if err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		atts = saved
	} else {
		if err := c.BindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		req.Text = strings.TrimSpace(req.Text)
		r, ok := validateReply(c, id, req.ReplyTo, req.Text)
		if !ok {
			return
		}
		reply = r
	}
	if req.Text == "" && len(atts) == 0 {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "text or file required"})
		return
	}
	// A group chat never spawns: its members answer in their own sessions.
	if sess, ok := globalMgr.Registry().Session(id); ok && sess.Meta.AgentGroup != nil {
		sendGroupMessage(c, sess, req.Text)
		return
	}
	// Nor does a ticket room: the sender's agents answer in theirs.
	if sess, ok := globalMgr.Registry().Session(id); ok && sess.Meta.TicketRoom != nil {
		sendRoomMessage(c, sess, req.Text)
		return
	}
	// An ordinary ticket session's home agent answers only its owner: a
	// mention, or anyone else's message, goes to the sender's own agent.
	if sess, ok := globalMgr.Registry().Session(id); ok && sendTicketSessionMessage(c, sess, req.Text, len(atts) > 0) {
		return
	}

	// #<provider> prefix → switch provider before sending.
	if r := agentchannels.ParseProviderTag(req.Text); r.HasTag {
		sess, ok := globalMgr.Registry().Session(id)
		if !ok || !ownsSession(c, sess) {
			c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
			return
		}
		agentName := sess.Meta.ActiveAgent
		if agentName == "" && len(sess.Agents) > 0 {
			agentName = sess.Agents[0].Name
		}
		if agentName == "" {
			c.JSON(http.StatusUnprocessableEntity, map[string]string{"error": "no agent in session"})
			return
		}
		bcast := globalBcast
		// The tag is a switch the endpoint would refuse (the agent keeps its
		// provider, or the caller may not pick it): the directive is
		// dropped with a notice, the words still go to the current provider.
		if refusal := uiSwitchRefusal(c, sess, r.Tag); refusal != "" {
			if bcast != nil {
				bcast.PublishSystemTurn(id, agentName, "Provider switch ignored: "+refusal, nil)
			}
			if r.Rest == "" {
				c.JSON(http.StatusOK, map[string]string{"status": "switch_ignored", "error": refusal})
				return
			}
			req.Text = r.Rest
		} else {
			// No Reply on the UI path — the system turn (via Notify) is the only
			// bubble the switch should produce.
			if err := provider.Switch(globalLayout, globalPool, id, agentName, r.Tag, provider.SwitchOptions{
				Source:   "ui",
				UserText: req.Text,
				Notify: func(tag string, steps []string) {
					if bcast != nil {
						bcast.PublishRaw(id, agentName, "user_message", req.Text)
						bcast.PublishSystemTurn(id, agentName, provider.SwitchChipText(tag, ""), steps)
					}
				},
			}); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := globalMgr.RefreshSession(id); err != nil {
				c.JSON(http.StatusInternalServerError, map[string]string{"error": "refresh session: " + err.Error()})
				return
			}
			if r.Rest == "" {
				c.JSON(http.StatusOK, map[string]string{"status": "switched", "provider": r.Tag})
				return
			}
			req.Text = r.Rest
		}
	}

	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	agentName := sess.Meta.ActiveAgent
	if agentName == "" && len(sess.Agents) > 0 {
		agentName = sess.Agents[0].Name
	}
	if agentName == "" {
		c.JSON(http.StatusUnprocessableEntity, map[string]string{"error": "no agent in session"})
		return
	}
	// Detach from HTTP ctx — pool.spawn calls exec.CommandContext, so
	// inheriting c.Context() would SIGKILL claude.exe the moment the
	// response returns. Copy request_id over so logs still correlate.
	bgCtx := withComposerSender(c, log.Ctx(c.Context()).WithContext(context.Background()), id)
	// The reply and the turn id ride only on the send to this chat's own
	// agent — never on bgCtx, which routeHumanMentions hands on to other
	// sessions (sub-agents, teammates). They are also bound to this
	// session id, so a ctx that does travel carries neither.
	turnID := strconv.FormatInt(time.Now().UnixNano(), 10)
	sendCtx := teamlink.WithPersonMessage(store.WithUserTurnID(bgCtx, id, turnID))
	if reply != nil {
		sendCtx = store.WithReplyTo(sendCtx, id, reply)
	}
	// The person's words are never rewritten, but the leader is told, in
	// the same message and before it reads them, which mentions wick is
	// dispatching itself. Routing runs detached below, so without this
	// marker the leader sees a bare "@investigator ..." with no sign that
	// anything started and delegates it a second time — the work then runs
	// twice, which is the one thing the router exists to prevent.
	text := req.Text
	if note := humanMentionNote(bgCtx, sess, id, req.Text); note != "" {
		text = req.Text + "\n\n" + note
	}
	// What teammates answered the person's earlier @mentions in this chat
	// reaches the agent here, ahead of the new message: it was never woken
	// for them (teamlink.Hub.TakeUserReplies).
	if globalTeamHub != nil {
		if h := globalTeamHub(); h != nil {
			if held := h.TakeUserReplies(id); held != "" {
				text = held + "\n\n---\n\n" + text
			}
		}
	}
	if err := globalPool.SendWithAttachments(sendCtx, id, agentName, "ui", "user", text, "", atts); err != nil {
		log.Ctx(c.Context()).Error().Msgf("pool send %s: %s", id, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// A person speaking is what refills the agent-to-agent hop budget.
	// Deliberately not something an agent can do for itself: a leader deep
	// in a loop is exactly the one most convinced it needs more hops.
	resetHopsForSession(c, id)
	// Act on any @mentions the person wrote. The text still reached the
	// agent above, unedited — routing is a side channel, not a filter, so
	// the leader always sees what was said even when a mention took work
	// straight to someone else.
	routeHumanMentions(bgCtx, sess, id, req.Text)
	c.JSON(http.StatusOK, map[string]string{"status": "queued", "turn_id": turnID})
}

// validateReply checks the reply_to a person sent with a message (see
// resolveReplyTo). Empty = not a reply. On refusal it answers the request
// and returns ok=false: 404 for a chat the caller cannot open, 400 for a
// group chat or an id that names no turn of this chat, 500 when the
// history cannot be read. A bare slash command is sent without its reply:
// it is a command, not an answer to anything.
func validateReply(c *tool.Ctx, id, raw, text string) (*store.ReplyTo, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, true
	}
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return nil, false
	}
	if sess.Meta.AgentGroup != nil || sess.Meta.TicketRoom != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "reply_to: not supported in group chats"})
		return nil, false
	}
	r, err := resolveReplyTo(id, raw, sessionSpeaker(c, id))
	if errors.Is(err, errReplyTo) {
		c.JSON(http.StatusBadRequest, map[string]string{"error": errReplyTo.Error()})
		return nil, false
	}
	if err != nil {
		log.Ctx(c.Context()).Error().Msgf("reply_to %s: %s", id, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": "reply_to: could not read this chat"})
		return nil, false
	}
	if store.IsBareSlashCommand(text) {
		return nil, true
	}
	return r, true
}

// trimFormText reads a multipart text field the way the person typed it.
//
// HTML form encoding normalises every newline in a textarea to CRLF, so a
// message sent WITH an attachment (multipart) arrives with "\r\n" while the
// same message sent without one (JSON) arrives with "\n". That difference is
// invisible in the bubble and breaks anything that compares the two: the web
// composer renders its own message optimistically and reconciles it with the
// persisted copy by text, so a multi-line message with a file attached was
// drawn twice until the page was reloaded.
func trimFormText(v string) string {
	return strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
}

func dequeueAgent(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	// A ticket room queues nothing itself: the caller's own members queue
	// in their backing sessions, so that is what gets dropped. In an
	// ordinary ticket session the same goes for anyone but its owner,
	// whose own queue is the session's.
	if sess.Meta.TicketRoom != nil || isTicketSession(sess) {
		removed := cancelRoomRuns(id, actorID(c), true)
		for _, b := range roomOwnBackings(c, id) {
			removed += dequeueSession(b)
		}
		if isTicketSession(sess) && ticketSessionHomeReachable(c, sess) {
			removed += dequeueSession(sess)
		}
		c.JSON(http.StatusOK, map[string]any{"status": "dequeued", "removed": removed})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"status": "dequeued", "removed": dequeueSession(sess)})
}

// dequeueSession removes every queued entry for sess (any agent) and
// clears its buffered input so it won't execute, preserving the rest of
// its meta. Returns how many queue entries went.
func dequeueSession(sess session.Session) int {
	removed := globalPool.DequeueSession(sess.ID)
	meta := sess.Meta
	meta.Status = session.StatusIdle
	meta.PendingInput = nil
	meta.LastActive = time.Now().UTC()
	_ = session.SaveMeta(globalLayout, sess.ID, meta)
	globalMgr.Register(sessionWithMeta(sess, meta))
	return removed
}

// roomOwnBackings is the caller's own backing sessions in ticket room
// roomID — where that person's members actually run. Another member's
// backing is never in it: every member passes ownsSession on the room,
// and stopping the room must not reach into someone else's work.
func roomOwnBackings(c *tool.Ctx, roomID string) []session.Session {
	caller := actorID(c)
	if caller == "" {
		return nil
	}
	var out []session.Session
	for _, s := range globalMgr.Registry().Sessions() {
		if s.Meta.GroupSessionID == roomID && s.Meta.UserID == caller {
			out = append(out, s)
		}
	}
	return out
}

// sessionWithMeta returns a copy of sess with replaced meta, for
// refreshing the registry cache after a meta-only mutation.
func sessionWithMeta(sess session.Session, meta session.Meta) session.Session {
	sess.Meta = meta
	return sess
}

// sessionSubscriptionStatus reports whether the calling user is on the
// session's lifecycle-push subscriber list. Used by the bell UI to
// decide its on/off rendering — anyone can open any session, so the
// bell state has to come from the server, not the browser.
func sessionSubscriptionStatus(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	u := login.GetUser(c.Context())
	if u == nil {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "not authenticated"})
		return
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	c.JSON(http.StatusOK, map[string]any{
		"subscribed": sess.Meta.IsSubscribed(u.ID),
	})
}

// sessionSubscribe adds the calling user to the session's lifecycle-
// push subscriber list. Idempotent: subscribing twice is a no-op.
// Sessions are shared (anyone can open them) but pushes target only
// the IDs in meta.Subscribers, so a user "watching" a session
// explicitly opts in via this endpoint.
func sessionSubscribe(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	u := login.GetUser(c.Context())
	if u == nil {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "not authenticated"})
		return
	}
	id := c.PathValue("id")
	if sess, ok := globalMgr.Registry().Session(id); !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	if _, err := globalMgr.SubscribeUser(id, u.ID); err != nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"subscribed": true})
}

// sessionUnsubscribe drops the calling user from the subscriber list.
// Idempotent: unsubscribing when not subscribed is a no-op.
func sessionUnsubscribe(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	u := login.GetUser(c.Context())
	if u == nil {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "not authenticated"})
		return
	}
	id := c.PathValue("id")
	if sess, ok := globalMgr.Registry().Session(id); !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	if _, err := globalMgr.UnsubscribeUser(id, u.ID); err != nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"subscribed": false})
}

// sessionProcesses returns active pool entries for the given session as JSON.
func sessionProcesses(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	if sess, ok := globalMgr.Registry().Session(id); !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	type procEntry struct {
		SessionID string `json:"session_id"`
		AgentName string `json:"agent_name"`
		Provider  string `json:"provider"` // "type/name" e.g. codex/codex
		PID       int    `json:"pid"`
		Queued    int    `json:"queued"` // messages waiting after current turn
		Lifecycle string `json:"lifecycle"`
		Substate  string `json:"substate"`
		Alive     bool   `json:"alive"` // OS-verified: PID exists AND is our process
		// Kind distinguishes a real running/queued process from the idle
		// fallback below. "process" = a live slot (active snapshot or FIFO
		// queue). "idle" = no process at all; the row exists only to carry
		// the session's provider/agent name (from agents.json) so the
		// composer toolbar can render it. The UI counts and shows cards for
		// "process" rows only — an "idle" row must not inflate the process
		// count nor render a (misleading) "dead" card.
		Kind string `json:"kind"`
	}
	var out []procEntry
	if globalPool != nil {
		// Opening the panel is a natural reconcile trigger: drop any
		// active entry whose subprocess is actually dead (crashed /
		// externally killed without the reader seeing EOF). Releases the
		// slot + drains the queue so a zombie idle entry can't wedge it.
		globalPool.ReconcileDead()
		// Per-session view: this slide-over belongs to one session, so list
		// only that session's spawns. The global picture lives on the admin
		// Providers page; here the operator wants just their own session.
		for _, e := range globalPool.ActiveSnapshot() {
			if e.SessionID != id {
				continue
			}
			// Alive reflects the real OS state: PID exists AND is our process
			// (a recycled PID owned by someone else reads as not-alive).
			// 0 = test fake / pre-PID spawn — can't probe, treat as alive.
			//
			// We do NOT special-case respawn-mode (codex) here. The old
			// assumption was that codex has no live process between turns, so a
			// dead PID was "healthy" and it was blanket-marked alive — but the
			// codex CLI can stay resident (idle-alive) after a turn's stdout
			// closes, and blanket alive=true then lied about a process that was
			// really still running (couldn't be killed, status wrong). Probing
			// the PID tells the truth: a resident codex reads alive (and is
			// killable via its tracked PID); one that actually exited reads dead.
			alive := e.PID == 0 || processctl.ProcessAlive(e.PID)
			// This endpoint lists ACTIVE processes. An entry whose OS process
			// has actually exited (alive=false) is not a running process — it's
			// a slot the pool hasn't reaped yet. Don't surface it: both the
			// process card and the "Process N" rail badge read this list, so a
			// dead entry here shows a stale "dead" card and keeps the badge
			// count too high. Skipping it makes both drop the moment the process
			// dies (the SSE lifecycle refresh re-fetches this list), without
			// waiting for the pool's reconcile to release the slot. A working or
			// still-resident process reads alive=true and is kept.
			if !alive {
				continue
			}
			prov := e.ProviderType
			if e.ProviderName != "" && e.ProviderName != e.ProviderType {
				prov = e.ProviderType + "/" + e.ProviderName
			}
			out = append(out, procEntry{
				SessionID: e.SessionID,
				AgentName: e.AgentName,
				Provider:  prov,
				PID:       e.PID,
				Queued:    e.Queued,
				Lifecycle: e.Lifecycle,
				Substate:  e.Substate,
				Alive:     alive,
				Kind:      "process",
			})
		}
		// Same session filter, applied to the FIFO queue: a request still
		// waiting for a slot has no PID yet, so it never appears in the
		// active snapshot. Surface it as a "queued" row (pid 0 → "—") so the
		// operator sees their request is accepted but not yet running.
		for _, q := range globalPool.QueueSnapshot() {
			if q.SessionID != id {
				continue
			}
			out = append(out, procEntry{
				SessionID: q.SessionID,
				AgentName: q.AgentName,
				PID:       0,
				Lifecycle: "queued",
				// Pending, not a dead zombie: there's no process yet, so the
				// "alive" probe doesn't apply. Mark alive so the UI renders
				// the "queued" status instead of flipping it to "dead".
				Alive: true,
				// A queued request is a real pending process — it counts and
				// shows a card. Only the idle fallback below is "idle".
				Kind: "process",
			})
		}
	}
	// Fallback: when no active/queued process exists (session idle),
	// surface agents from agents.json so the UI can still show
	// provider/agent name in the composer toolbar. Kind "idle" marks
	// these as NOT processes — the UI reads the provider/name for the
	// toolbar but must not count them or render a process card, so a
	// killed/exited session drops its card + "Process N" badge the moment
	// the pool goes empty instead of lingering as a stale "dead" row.
	if len(out) == 0 {
		if sess, ok := globalMgr.Registry().Session(id); ok {
			for _, a := range sess.Agents {
				prov := a.Provider
				out = append(out, procEntry{
					SessionID: id,
					AgentName: a.Name,
					Provider:  prov,
					PID:       0,
					Lifecycle: string(a.Status),
					Alive:     false,
					Kind:      "idle",
				})
			}
		}
	}
	if out == nil {
		out = []procEntry{}
	}
	c.JSON(http.StatusOK, out)
}

// stoppedByNote names the person behind a Stop, for the interrupted turn to
// carry. A session can be open to several people (a Slack thread is shared
// work), so "someone stopped it" is not enough — the next reader wants to
// know whether it was them, a colleague, or nobody at all.
func stoppedByNote(c *tool.Ctx) string {
	if u := login.GetUser(c.Context()); u != nil && strings.TrimSpace(u.Name) != "" {
		return strings.TrimSpace(u.Name) + " stopped this agent from the conversation view"
	}
	return "someone stopped this agent from the conversation view"
}

func killAgent(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	// A ticket room never runs a provider: the caller's own members run in
	// their backing sessions, so stopping the room stops those — and only
	// those, never another member's.
	// An ordinary ticket session stops the caller's backing runs too, and
	// its own run for anyone who may talk to it.
	if sess.Meta.TicketRoom != nil || isTicketSession(sess) {
		// Runs of the caller's still waiting behind the room's lock have
		// no backing turn yet to stop: cancel them first.
		cancelled := cancelRoomRuns(id, actorID(c), false)
		stopped := []string{}
		if isTicketSession(sess) && ticketSessionHomeReachable(c, sess) {
			if code, body := stopSessionRun(c, sess); code != http.StatusOK {
				c.JSON(code, body)
				return
			}
			stopped = append(stopped, sess.ID)
		}
		for _, b := range roomOwnBackings(c, id) {
			if code, body := stopSessionRun(c, b); code != http.StatusOK {
				c.JSON(code, body)
				return
			}
			stopped = append(stopped, b.ID)
		}
		if len(stopped) == 0 && cancelled == 0 {
			// Say so rather than "killed": nothing of the caller's runs here.
			c.JSON(http.StatusConflict, map[string]any{"error": "nothing of yours is running in this session", "sessions": stopped})
			return
		}
		c.JSON(http.StatusOK, map[string]any{"status": "killed", "sessions": stopped})
		return
	}
	code, body := stopSessionRun(c, sess)
	c.JSON(code, body)
}

// stopSessionRun stops sess's leader and its sub-agents, returning what
// killAgent answers. A var so tests can watch which sessions get stopped
// without real processes behind them.
var stopSessionRun = killSessionRun

func killSessionRun(c *tool.Ctx, sess session.Session) (int, any) {
	id := sess.ID
	agentName := sess.Meta.ActiveAgent
	if agentName == "" && len(sess.Agents) > 0 {
		agentName = sess.Agents[0].Name
	}
	// Stop this session's sub-agents first (deepest-first inside), then
	// the leader. Without the cascade, killing a conversation orphans
	// every sub-agent it spawned: nothing is waiting on their results
	// any more, but the processes keep running and spending tokens.
	cascadeInterruptChildren(c, id)
	// Ask the pool first, but only it knows the agents IT started. A binary
	// swap leaves the previous wick running the turns it had in flight while
	// the new one serves this request, and KillBy over an empty map returns
	// success — the button reported "killed" while the process carried on.
	// So decide before killing whether this pool has anything at all, and
	// fall back to the pids the spawn log recorded when it does not.
	owned := poolHasSession(id)
	// Remember what the pool claims is running BEFORE the stop, so we can
	// check afterwards that it really went away. An adopted entry has no
	// exec handle behind it and Stop cannot signal through one it never
	// held.
	pids := sessionPIDs(id)
	if err := globalPool.KillBy(id, agentName, "user", stoppedByNote(c)); err != nil {
		log.Ctx(c.Context()).Error().Msgf("kill agent %s/%s: %s", id, agentName, err.Error())
		return http.StatusInternalServerError, map[string]string{"error": err.Error()}
	}
	if !owned {
		if killed := killOrphanSpawns(id); len(killed) > 0 {
			log.Ctx(c.Context()).Info().
				Ints("pids", killed).
				Str("session", id).
				Msg("kill agent: ended orphaned spawns this pool did not own")
			return http.StatusOK, map[string]any{"status": "killed", "orphans": killed}
		}
	}
	if survivors := enforceStop(pids); len(survivors) > 0 {
		log.Ctx(c.Context()).Warn().
			Ints("pids", survivors).
			Str("session", id).
			Msg("kill agent: agent.Stop left the process running — signalled it directly")
		return http.StatusOK, map[string]any{"status": "killed", "forced": survivors}
	}
	return http.StatusOK, map[string]string{"status": "killed"}
}

// cancelSessionRun aborts one in-flight connector run belonging to this session
// — the per-tool-call Cancel button in the conversation trace. Gated to the
// session's owner, and the run is verified to belong to THIS session so a caller
// can't cancel another session's runs. Cancelling unblocks the op so it
// finalizes as "cancelled"; the agent then sees an explicit cancelled result.
func cancelSessionRun(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	if globalConnectors == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "connectors unavailable"})
		return
	}
	runID := c.PathValue("runID")
	run, err := globalConnectors.GetRun(c.Context(), runID)
	if err != nil || run == nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": "run not found"})
		return
	}
	ownRun := run.SessionID == id && (!isTicketSession(sess) || ticketSessionHomeReachable(c, sess))
	if !ownRun && !runInOwnRoomBacking(c, sess, run.SessionID) {
		c.JSON(http.StatusForbidden, map[string]string{"error": "run does not belong to this session"})
		return
	}
	if !globalConnectors.CancelRun(runID) {
		// Not registered as live though the row may still say "running" — reclaim it
		// so the UI doesn't wedge.
		_ = globalConnectors.FinalizeStaleRun(c.Context(), runID)
	}
	c.JSON(http.StatusOK, map[string]string{"status": "cancelled"})
}

// runInOwnRoomBacking reports whether runSession is one of the caller's
// own backing sessions in ticket room sess, or in an ordinary ticket
// session — their runs live there.
func runInOwnRoomBacking(c *tool.Ctx, sess session.Session, runSession string) bool {
	if (sess.Meta.TicketRoom == nil && !isTicketSession(sess)) || runSession == "" {
		return false
	}
	for _, b := range roomOwnBackings(c, sess.ID) {
		if b.ID == runSession {
			return true
		}
	}
	return false
}

func deleteSession(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	// An ordinary ticket session's backing sessions — other people's
	// agents answering in it — and their sub-agents go with it.
	// Snapshot first, the session itself second: a failed delete leaves
	// its backing sessions in place.
	ticketed := isTicketSession(sess)
	all := globalMgr.Registry().Sessions()
	if err := globalMgr.DeleteSession(c.Context(), id); err != nil {
		log.Ctx(c.Context()).Error().Msgf("delete session %s: %s", id, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if ticketed {
		deleteBackings(c.Context(), all, id, "its ticket session was deleted")
		for k := range roomOwnersOf(all, id) {
			cancelRoomRuns(id, k, false)
		}
		forgetRoom(id)
	}
	c.JSON(http.StatusOK, map[string]string{"status": "deleted"})
}

// sessionTurnEvent serves the payload for one large trace event.
// File lives at thinking/<turn_id>/<event_id>.json.
func sessionTurnEvent(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	if sess, ok := globalMgr.Registry().Session(id); !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "no payload"})
		return
	}
	turnID := c.PathValue("turn_id")
	eventID := c.PathValue("event_id")
	data, err := os.ReadFile(globalLayout.SessionThinkingEvent(id, turnID, eventID))
	if errors.Is(err, os.ErrNotExist) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "no payload"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.W.Header().Set("Content-Type", "application/json")
	_, _ = c.W.Write(data)
}

// traceBlobRefRe matches what the store names a blob: the event id, or
// "<event_id>-p<n>" for one part of a mixed result. turnIDRe is the
// nanosecond turn id. Both keep the path a single plain segment.
var (
	traceBlobRefRe = regexp.MustCompile(`^e\d+(-p\d+)?$`)
	traceTurnIDRe  = regexp.MustCompile(`^[0-9A-Za-z_-]+$`)
)

// sessionTurnBlob serves the binary payload of one trace event (an image,
// pdf, audio or video a tool returned), stored whole at
// thinking/<turn_id>/<blob_ref>.bin — Display.BlobRef names it. Same
// ownership rule as the trace itself: 404 for a session the caller cannot
// see. The type comes from the bytes' magic, and the response is
// sandboxed so a hostile payload cannot run as a page on this origin.
func sessionTurnBlob(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	if sess, ok := globalMgr.Registry().Session(id); !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "no blob"})
		return
	}
	turnID, ref := c.PathValue("turn_id"), c.PathValue("blob_ref")
	if !traceTurnIDRe.MatchString(turnID) || !traceBlobRefRe.MatchString(ref) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "no blob"})
		return
	}
	data, err := os.ReadFile(globalLayout.SessionThinkingBlob(id, turnID, ref))
	if errors.Is(err, os.ErrNotExist) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "no blob"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	h := c.W.Header()
	h.Set("Content-Type", event.SniffMime(data))
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "private, max-age=86400")
	_, _ = c.W.Write(data)
}

// sessionTurnTrace serves the trace payload for one assistant turn.
// The file lives at thinking/<turn_id>.json inside the session dir.
// Returns 404 when the turn has no trace (user turns, old turns).
func sessionTurnTrace(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	if sess, ok := globalMgr.Registry().Session(id); !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "no trace"})
		return
	}
	turnID := c.PathValue("turn_id")
	tracePath := globalLayout.SessionThinking(id, turnID)
	data, err := os.ReadFile(tracePath)
	if errors.Is(err, os.ErrNotExist) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "no trace"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// The turn's hand-offs to teammates, from the Hub (team_trace.go).
	if globalTeamHub != nil {
		if h := globalTeamHub(); h != nil {
			data = mergeTeamTrace(data, h.SentFrom(id), func(task string) []teamlink.ThreadEntry {
				entries, _ := h.TaskThread(id, task)
				return entries
			})
		}
	}
	c.W.Header().Set("Content-Type", "application/json")
	_, _ = c.W.Write(data)
}

// ── Projects ──────────────────────────────────────────────────────────

// projectsRedirect keeps the legacy /projects URL alive — projects are
// managed from the sidebar now, so it just lands on All chats.
func projectsRedirect(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	c.Redirect(c.Base()+"/sessions", http.StatusSeeOther)
}

// pinnedProjectID returns the current user's pinned project id, or "" if
// none / unset / the user isn't logged in. Validates the project still
// exists so a deleted-but-still-pinned project doesn't break the landing.
func pinnedProjectID(c *tool.Ctx) string {
	u := login.GetUser(c.Context())
	if u == nil {
		return ""
	}
	pid := u.Metadata.PinnedAgentProjectID
	if pid == "" {
		return ""
	}
	if _, ok := globalMgr.Registry().Project(pid); !ok {
		return ""
	}
	return pid
}

// toggleProjectPin sets the current user's pinned project to {id}, or
// clears it when {id} is already pinned. One pin per user; it becomes
// their personal default project (auto-scoped on open). Stored in
// UserMetadata.
func toggleProjectPin(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	if globalAuth == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "auth service not wired"})
		return
	}
	u := login.GetUser(c.Context())
	if u == nil {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "not logged in"})
		return
	}
	id := c.PathValue("id")
	if _, ok := globalMgr.Registry().Project(id); !ok {
		c.JSON(http.StatusNotFound, map[string]string{"error": "project not found"})
		return
	}
	pinned := id
	if u.Metadata.PinnedAgentProjectID == id {
		pinned = "" // toggle off
	}
	if err := globalAuth.SetPinnedAgentProject(c.Context(), u.ID, pinned); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"status": "ok", "pinned": pinned != "", "project_id": pinned})
}

// projectSettingsPage renders the project-settings SPA shell for an existing
// project or the create form when id == "new". Data is served via the JSON
// API endpoint GET /api/projects/{id}.
func projectSettingsPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	if id != "new" {
		p, ok := globalMgr.Registry().Project(id)
		if !ok {
			c.NotFound()
			return
		}
		// The page is owner-only like the routes it calls (projectOwnerMW),
		// but a member following a link gets a page, not a JSON body.
		if !callerCanManageProject(c, p.Meta) {
			logNotProjectOwner(c, id)
			c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
			c.W.WriteHeader(http.StatusForbidden)
			c.HTML(view.ProjectSettingsForbidden(sidebarVM(c, "projects", ""), c.Base(), id,
				team.ErrNotProjectOwner.Error()))
			return
		}
	}
	c.HTML(view.ProjectSettingsSPA(view.ProjectSettingsSPAVM{
		Layout:    sidebarVM(c, "projects", ""),
		Base:      c.Base(),
		ProjectID: id,
		AssetURL:  spaAssetURL("project-settings"),
	}))
}

// projectOptionsJSON returns [{id, name, path}] for the projects the caller
// is actually in — owned, or reached through a tag grant or sharing —
// for every project picker in the SPAs. It is a picker list, not an admin
// inventory: the admin see-all knob never widens it, so an admin is offered
// their own projects rather than everyone's. A Team agent project is listed
// only for the agent's owner. path is sent only where the caller owns the
// project (or is an admin): it is a host filesystem path.
func projectOptionsJSON(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	type option struct {
		ID              string `json:"id"`
		Name            string `json:"name"`
		Path            string `json:"path"`
		Managed         bool   `json:"managed"`
		Pinned          bool   `json:"pinned"`
		DefaultProvider string `json:"default_provider"`
		// DefaultModel is the model pinned on DefaultProvider. Sent with it
		// so the composer applies the pair together — a model id belongs to
		// one instance's registry and is meaningless beside another.
		DefaultModel  string `json:"default_model"`
		DefaultPreset string `json:"default_preset"`
		// DefaultEffort is the reasoning effort on that pair ("" = model
		// default): chats on the pair inherit it.
		DefaultEffort string `json:"default_effort,omitempty"`
		// TicketEnabled lets the UI offer ticket affordances (the board jump
		// in a chat's menu) only where a board exists. Without it the client
		// would have to fetch each project's ticket config to find out.
		TicketEnabled bool `json:"ticket_enabled"`
		// NoAccess marks a project returned only because the caller asked
		// for it by id (see `include`). It is visible so a saved selection
		// can still be shown; it is flagged so the UI never presents it as
		// something this person may pick.
		NoAccess bool `json:"no_access,omitempty"`
		// Shared marks a project someone else owns that the caller sees
		// through a tag or sharing; OwnerName names that owner.
		Shared    bool   `json:"shared,omitempty"`
		OwnerName string `json:"owner_name,omitempty"`
		// CanManage says whether the caller may open the project's settings
		// and delete it (project.CanManage) — the owner, or an admin on an
		// ownerless project. The UI hides "Project settings" when false.
		CanManage bool `json:"can_manage"`
	}
	// No user = internal / MCP caller: unrestricted, as everywhere else.
	// A person gets the scoped set with no see-all bypass.
	u := login.GetUser(c.Context())
	access := projectAccess{seeAll: true}
	if u != nil {
		access = scopedProjectAccess(c.Context(), u)
	}
	// full is what the caller may actually OPEN (see-all and tag grants
	// included). The scoped set above only decides what is LISTED as a
	// pick; a project asked for by id is flagged no_access against this,
	// so a project page reached through see-all or a tag still resolves.
	full := callerProjectAccess(c)
	me := actorID(c)
	// include=<id,...> names projects that must come back even when the
	// caller cannot reach them. A workflow's saved workspace is the case:
	// dropping it from the options left the picker showing "(use run
	// workspace)" for a workflow that is in fact pinned to a project — one
	// person's saved choice silently misread by the next.
	forced := map[string]struct{}{}
	if v := strings.TrimSpace(c.Query("include")); v != "" {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				forced[part] = struct{}{}
			}
		}
	}
	// hide_team=1 drops the Team app's agent projects (the agent wizard
	// and Settings pickers); the agent's own project comes back via include.
	hideTeam := c.Query("hide_team") == "1"
	projects := globalMgr.Registry().Projects()
	// Filter first, so owner names are resolved for the rows sent and not
	// for every project on the host.
	ids := make([]string, 0, len(projects))
	for id, p := range projects {
		_, wanted := forced[id]
		if wanted {
			ids = append(ids, id)
			continue
		}
		if !access.allowProject(id) {
			continue
		}
		if project.IsAgentProject(p.Meta) && (hideTeam || (u != nil && p.Meta.OwnerUserID != me)) {
			// An agent's persona project belongs to the agent's owner; a
			// tag that happens to reach it does not make it a pick for
			// anyone else.
			continue
		}
		ids = append(ids, id)
	}
	pinned := pinnedProjectID(c)
	shared := sharedProjectOwners(c, projects, ids)
	opts := make([]option, 0, len(ids))
	for _, id := range ids {
		p := projects[id]
		managed := p.Meta.CustomPath == ""
		path := ""
		if canSeeProjectPath(c, p.Meta.OwnerUserID) {
			path = p.Meta.CustomPath
			if path == "" {
				path = globalLayout.ProjectManagedPath(id)
			}
		}
		opts = append(opts, option{
			ID:              id,
			Name:            p.Meta.Name,
			Path:            path,
			NoAccess:        !full.allowProject(id),
			Managed:         managed,
			Pinned:          id == pinned,
			DefaultProvider: p.Meta.Defaults.Provider,
			DefaultModel:    p.Meta.Defaults.Model,
			DefaultEffort:   p.Meta.Defaults.Effort,
			DefaultPreset:   p.Meta.Defaults.Preset,
			TicketEnabled:   p.Meta.Ticket.Enabled,
			Shared:          isShared(shared, id),
			OwnerName:       shared[id],
			CanManage:       callerCanManageProject(c, p.Meta),
		})
	}
	c.JSON(http.StatusOK, opts)
}

// canSeeProjectPath reports whether the caller may see a project's host
// folder: an internal caller, an admin, or the project's owner. Everyone
// else who reaches the project (a tag, a share) works in it without
// learning where it lives on disk. The session view's working directory is
// the same folder and is shown to anyone who opens that session, on purpose:
// it is the chat's own context, not a list of projects.
func canSeeProjectPath(c *tool.Ctx, ownerUserID string) bool {
	u := login.GetUser(c.Context())
	if u == nil || u.IsAdmin() {
		return true
	}
	return ownerUserID != "" && ownerUserID == u.ID
}

// projectPathFor is customPath when the caller may see it, "" otherwise.
func projectPathFor(c *tool.Ctx, ownerUserID, customPath string) string {
	if canSeeProjectPath(c, ownerUserID) {
		return customPath
	}
	return ""
}

// providerOptionsJSON returns [{type, name, version}] for every healthy
// provider — consumed by the composer's provider selector in the SPA.
func providerOptionsJSON(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	type model struct {
		ID      string          `json:"id"`
		Label   string          `json:"label"`
		Default bool            `json:"default"`
		Desc    string          `json:"desc,omitempty"`
		Live    bool            `json:"live,omitempty"`
		Caps    json.RawMessage `json:"caps,omitempty"`
	}
	type option struct {
		Type         string  `json:"type"`
		Name         string  `json:"name"`
		Version      string  `json:"version"`
		Ready        bool    `json:"ready"`
		UsesAIRouter bool    `json:"uses_airouter"`
		Models       []model `json:"models,omitempty"`
		// Capability-chip settings — wick-scoped, so they ride on the wick
		// option row. The composer SPAs read them here (the same fetch they
		// already make) to decide whether/how to render chips. omitempty keeps
		// non-wick rows clean. ShowCaps is a pointer so "false" round-trips.
		ShowCaps *bool  `json:"show_capabilities,omitempty"`
		CapsMode string `json:"capability_display_mode,omitempty"`
		// The live list's stamp, same meaning as on the drill-in endpoint.
		FetchedAt  string `json:"models_fetched_at,omitempty"`
		Source     string `json:"models_source,omitempty"`
		CanRefresh bool   `json:"models_can_refresh,omitempty"`
	}
	// Access-tag filtered: this endpoint feeds every provider picker in
	// the product, so one filter here covers the composer, the project
	// defaults, channels, workflow nodes and agent profiles.
	ps := providerChoicesFor(c)
	opts := make([]option, 0, len(ps))
	for _, p := range ps {
		var models []model
		for _, m := range p.Models {
			models = append(models, model{ID: m.ID, Label: m.Label, Default: m.Default, Desc: m.Desc, Live: m.Live, Caps: m.Caps})
		}
		o := option{Type: p.Type, Name: p.Name, Version: p.Version, Ready: p.Ready, UsesAIRouter: p.UsesAIRouter, Models: models}
		if !p.ModelsAt.IsZero() {
			o.FetchedAt, o.Source = p.ModelsAt.UTC().Format(time.RFC3339), p.ModelsSource
			o.CanRefresh = canManageProvider(c, provider.Type(p.Type), p.Name)
		}
		if p.Type == string(provider.TypeWick) {
			show, mode := wickCapabilityPrefs()
			o.ShowCaps = &show
			o.CapsMode = mode
		}
		opts = append(opts, o)
	}
	c.JSON(http.StatusOK, opts)
}

// providerOptionModelsJSON returns the model list for one already-configured
// provider instance, resolved by {type}/{name}. This is the user-facing
// drill-in used by the composer picker: the user just wants the current list;
// the key / base URL / vendor filter all live server-side.
//
// Two levels:
//   - default: the instance's model choices. For wick this includes any LIVE
//     SET as a single expandable row (marked `live`), NOT flattened.
//   - `?entry=<id>`: expand ONE live set by its entry id — the vendor filter
//     lives server-side and is applied there (the 4th picker level).
//
// Discovery errors are non-fatal: the level-3 list falls back to the curated
// choices; a failing level-4 expansion returns an empty list.
func providerOptionModelsJSON(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	type modelDTO struct {
		ID      string          `json:"id"`
		Label   string          `json:"label"`
		Default bool            `json:"default"`
		Desc    string          `json:"desc,omitempty"`
		Live    bool            `json:"live,omitempty"`
		Caps    json.RawMessage `json:"caps,omitempty"`
		// Unavailable: listed, but this account was refused the model.
		Unavailable bool `json:"unavailable,omitempty"`
	}
	typ := provider.Type(strings.TrimSpace(c.PathValue("type")))
	name := strings.TrimSpace(c.PathValue("name"))
	ins, err := provider.Find(typ, name)
	if err != nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": "provider not found"})
		return
	}

	toDTO := func(ms []view.ModelChoiceVM) []modelDTO {
		out := make([]modelDTO, 0, len(ms))
		for _, m := range ms {
			out = append(out, modelDTO{ID: m.ID, Label: m.Label, Default: m.Default, Desc: m.Desc, Live: m.Live, Caps: m.Caps})
		}
		return out
	}

	fromChoices := func(ms []provider.ModelChoice) []modelDTO {
		out := make([]modelDTO, 0, len(ms))
		for _, m := range ms {
			out = append(out, modelDTO{ID: m.ID, Label: m.Label, Default: m.Default, Desc: m.Desc, Live: m.Live, Caps: m.Caps, Unavailable: m.Unavailable})
		}
		return out
	}

	// Grouped levels come from the type's registered ModelSets (wick: live
	// set → vendor model; omp/opencode: provider → [account] → model).
	// `?entry=` is an escaped path ("openai-codex/2") of any depth; the
	// response shape is the same at every level. Errors are non-fatal: an
	// empty level, the picker shows its empty state.
	entry := strings.TrimSpace(c.Query("entry"))
	sets, grouped := provider.ModelSetsFor(ins.Type)
	// `?refresh=1`: the picker's Refresh — the one path that runs the CLI
	// for an omp/opencode list (guarded, serialized, killed after; see
	// provider.CachedCLIModels). Provider managers only.
	if provider.LiveModelsEnabled(ins) && c.Query("refresh") == "1" {
		if !requireProviderManage(c, ins.Type, ins.Name) {
			return
		}
		ctx, cancel := context.WithTimeout(c.Context(), 90*time.Second)
		_, _, _ = provider.CachedCLIModels(ctx, ins, true)
		cancel()
	}
	// "last updated" for the picker / provider page (zero when nothing is
	// cached yet: the UI says "click Refresh").
	stamp := map[string]any{}
	if provider.LiveModelsEnabled(ins) && canManageProvider(c, ins.Type, ins.Name) {
		stamp["can_refresh"] = true
	}
	if provider.LiveModelsEnabled(ins) {
		if at, src := provider.CLIModelsInfo(ins); !at.IsZero() {
			stamp["fetched_at"], stamp["source"] = at.UTC().Format(time.RFC3339), src
		}
	}
	withStamp := func(m map[string]any) map[string]any {
		for k, v := range stamp {
			m[k] = v
		}
		return m
	}
	if grouped && c.Query("all") == "1" {
		// `?all=1`: every model row of every level, flattened in picker
		// order — the provider page's live list reads the picker's own
		// pipeline (filter, chosen Default, refusals) instead of a second
		// one. Accounts collapse onto Auto (provider.FlattenModelSets).
		ctx, cancel := context.WithTimeout(c.Context(), 45*time.Second)
		defer cancel()
		rows, err := provider.FlattenModelSets(ctx, sets, ins)
		resp := map[string]any{"models": fromChoices(rows)}
		if err != nil {
			resp["error"] = err.Error()
		}
		// Stamp read after the walk: a cold list was filled by it.
		if at, src := provider.CLIModelsInfo(ins); !at.IsZero() {
			stamp["fetched_at"], stamp["source"] = at.UTC().Format(time.RFC3339), src
		}
		c.JSON(http.StatusOK, withStamp(resp))
		return
	}
	if grouped && entry != "" {
		ctx, cancel := context.WithTimeout(c.Context(), 45*time.Second)
		defer cancel()
		rows, err := sets.Expand(ctx, ins, provider.DecodePath(entry))
		if err != nil {
			log.Ctx(c.Context()).Debug().Err(err).Str("entry", entry).Msg("model set expand failed")
		}
		c.JSON(http.StatusOK, withStamp(map[string]any{"models": fromChoices(rows)}))
		return
	}
	if grouped && ins.Type != provider.TypeWick {
		ctx, cancel := context.WithTimeout(c.Context(), 45*time.Second)
		defer cancel()
		if rows, err := sets.Sets(ctx, ins); err == nil && len(rows) > 0 {
			if at, src := provider.CLIModelsInfo(ins); !at.IsZero() {
				stamp["fetched_at"], stamp["source"] = at.UTC().Format(time.RFC3339), src
			}
			c.JSON(http.StatusOK, withStamp(map[string]any{"models": fromChoices(rows)}))
			return
		}
		// No grouping for this instance (live models off, not logged in):
		// the flat list below still applies.
	}

	// Level 3: the instance's model choices (live sets stay as expandable rows).
	// A cold omp/opencode live list is filled first from the CLI's files or
	// a running server — never by starting the CLI (that is Refresh only).
	if provider.LiveModelsEnabled(ins) && ins.ModelSelect {
		ctx, cancel := context.WithTimeout(c.Context(), 20*time.Second)
		_, _, _ = provider.CachedCLIModels(ctx, ins, false)
		cancel()
	}
	out := toDTO(modelChoicesFor(ins))
	if out == nil {
		out = []modelDTO{}
	}
	// Stamped like the grouped levels: an EMPTY live list lands here, and
	// without can_refresh the picker hides Refresh and its reload only
	// re-reads the cache, so the list could never be filled from it.
	if provider.LiveModelsEnabled(ins) {
		if at, src := provider.CLIModelsInfo(ins); !at.IsZero() {
			stamp["fetched_at"], stamp["source"] = at.UTC().Format(time.RFC3339), src
		}
	}
	c.JSON(http.StatusOK, withStamp(map[string]any{"models": out}))
}

// presetOptionsJSON returns [{name}] for every configured preset —
// consumed by the new-session compose SPA's preset selector.
func presetOptionsJSON(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	type option struct {
		Name string `json:"name"`
	}
	names := globalMgr.Registry().PresetNames()
	opts := make([]option, 0, len(names))
	for _, n := range names {
		opts = append(opts, option{Name: n})
	}
	c.JSON(http.StatusOK, opts)
}

// createProject materializes a new project from the settings form.
func createProject(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	name := strings.TrimSpace(c.Form("name"))
	if name == "" {
		c.Error(http.StatusBadRequest, "project name required")
		return
	}
	if !providerKeyAllowed(c, c.Form("provider")) {
		c.Error(http.StatusForbidden, errNoProviderAccess(c.Form("provider")))
		return
	}
	// Folder mode radio: "managed" forces an empty custom path regardless
	// of any stale value in the path input.
	customPath := strings.TrimSpace(c.Form("custom_path"))
	if c.Form("folder_mode") == "managed" {
		customPath = ""
	}
	opt := project.CreateOptions{
		ID:          uuid.New().String(),
		Name:        name,
		Icon:        strings.TrimSpace(c.Form("icon")),
		Description: c.Form("description"),
		CustomPath:  customPath,
		OwnerUserID: actorID(c),
		Defaults: project.Defaults{
			Preset:   c.Form("preset"),
			Provider: strings.TrimSpace(c.Form("provider")),
			// Only kept alongside a provider: a model id resolves against one
			// instance's registry, so it cannot stand on its own.
			Model:       modelWithProvider(c.Form("provider"), c.Form("model")),
			SystemAddon: c.Form("system_addon"),
		},
	}
	if v := strings.TrimSpace(c.Form("effort")); v != "" {
		eff, err := nextDefaultEffort(c.Context(), opt.Defaults, "", &v)
		if err != nil {
			c.Error(http.StatusBadRequest, err.Error())
			return
		}
		opt.Defaults.Effort = eff
	}
	if _, err := globalMgr.CreateProject(c.Context(), opt); err != nil {
		log.Ctx(c.Context()).Error().Msgf("create project %s: %s", name, err.Error())
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	if globalTagsSvc != nil {
		_ = globalTagsSvc.CreateResourceOwnerTag(c.Context(), opt.ID, actorID(c))
	}
	// Land on the new project's page (sidebar-driven nav — no list page).
	c.Redirect(c.Base()+"/sessions?project="+opt.ID, http.StatusSeeOther)
}

// updateProject patches an existing project's editable fields
// (name / icon / description / defaults / custom_path / pinned).
func updateProject(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	// Access is enforced by projectAccessMW (r.Use "/projects/{id}"); here we
	// only need the project row for its current meta.
	id := c.PathValue("id")
	p, ok := globalMgr.Registry().Project(id)
	if !ok {
		c.Error(http.StatusNotFound, "project not found")
		return
	}
	meta := p.Meta
	// Unpin path: a lightweight POST carrying only `unpin=<sid>` removes
	// one pinned session without touching other fields.
	if sid := c.Form("unpin"); sid != "" {
		kept := meta.PinnedSessions[:0:0]
		for _, pin := range meta.PinnedSessions {
			if pin != sid {
				kept = append(kept, pin)
			}
		}
		meta.PinnedSessions = kept
		if _, err := globalMgr.UpdateProject(c.Context(), id, meta); err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, map[string]string{"status": "unpinned"})
		return
	}
	if v := strings.TrimSpace(c.Form("name")); v != "" {
		meta.Name = v
	}
	if v := c.Form("icon"); v != "" {
		meta.Icon = strings.TrimSpace(v)
	}
	meta.Description = c.Form("description")
	if v := c.Form("preset"); v != "" {
		meta.Defaults.Preset = v
	}
	// Only a CHANGED provider is a choice the caller makes; re-saving the
	// one already there (set by someone else) must not lock them out of
	// renaming the project.
	if prov := strings.TrimSpace(c.Form("provider")); prov != meta.Defaults.Provider && !providerKeyAllowed(c, prov) {
		c.Error(http.StatusForbidden, errNoProviderAccess(prov))
		return
	}
	formPair := meta.Defaults.Provider + "\x00" + meta.Defaults.Model
	meta.Defaults.Provider = strings.TrimSpace(c.Form("provider"))
	meta.Defaults.Model = modelWithProvider(c.Form("provider"), c.Form("model"))
	meta.Defaults.SystemAddon = c.Form("system_addon")
	// This form has no effort field: keep the effort while the pair stays.
	meta.Defaults.Effort, _ = nextDefaultEffort(c.Context(), meta.Defaults, formPair, nil)
	// Folder mode radio: "managed" forces empty custom path; "custom"
	// keeps the path input. Managed files/ left in place on switch (§4.2).
	customPath := strings.TrimSpace(c.Form("custom_path"))
	if c.Form("folder_mode") == "managed" {
		customPath = ""
	}
	meta.CustomPath = customPath
	if _, err := globalMgr.UpdateProject(c.Context(), id, meta); err != nil {
		log.Ctx(c.Context()).Error().Msgf("update project %s: %s", id, err.Error())
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	c.Redirect(c.Base()+"/sessions?project="+id, http.StatusSeeOther)
}

func deleteProject(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	// Access is enforced by projectAccessMW (r.Use "/projects/{id}").
	id := c.PathValue("id")
	p, ok := globalMgr.Registry().Project(id)
	if !ok {
		c.Error(http.StatusNotFound, "project not found")
		return
	}
	if project.IsProtected(p.Meta) {
		c.JSON(http.StatusForbidden, map[string]string{"error": errProtectedProject.Error()})
		return
	}
	if err := purgeProject(c.Context(), p, "user"); err != nil {
		log.Ctx(c.Context()).Error().Msgf("delete project %s: %s", id, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "deleted"})
}

// ── Presets ───────────────────────────────────────────────────────────

// agentProfilesPage renders the global sub-agent roles SPA. Readable by
// anyone (the list filters itself to what the caller may use); the page
// hides its own write controls when the caller is not an admin, and the
// API refuses the write regardless.
func agentProfilesPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	c.HTML(view.AgentProfilesSPA(view.AgentProfilesSPAVM{
		Layout:   sidebarVM(c, "agent-profiles", ""),
		Base:     c.Base(),
		AssetURL: spaAssetURL("agent-profiles"),
	}))
}

func presetsPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	c.HTML(view.PresetsSPA(view.PresetsSPAVM{
		Layout:   sidebarVM(c, "presets", ""),
		Base:     c.Base(),
		AssetURL: spaAssetURL("presets"),
	}))
}

func presetDetail(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	c.HTML(view.PresetsSPA(view.PresetsSPAVM{
		Layout:   sidebarVM(c, "presets", ""),
		Base:     c.Base(),
		AssetURL: spaAssetURL("presets"),
	}))
}

func createPreset(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	name := strings.TrimSpace(c.Form("name"))
	body := c.Form("body")
	if name == "" {
		c.Error(http.StatusBadRequest, "preset name required")
		return
	}
	if err := globalMgr.CreatePreset(name, body); err != nil {
		log.Ctx(c.Context()).Error().Msgf("create preset %s: %s", name, err.Error())
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	c.Redirect(c.Base()+"/presets/"+name, http.StatusSeeOther)
}

func updatePreset(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	name := c.PathValue("name")
	body := c.Form("body")
	if err := globalMgr.UpdatePreset(name, body); err != nil {
		log.Ctx(c.Context()).Error().Msgf("update preset %s: %s", name, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "saved"})
}

func deletePreset(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	name := c.PathValue("name")
	if name == preset.DefaultName {
		c.JSON(http.StatusForbidden, map[string]string{"error": "preset \"default\" is built-in and cannot be deleted"})
		return
	}
	if err := globalMgr.DeletePreset(name); err != nil {
		log.Ctx(c.Context()).Error().Msgf("delete preset %s: %s", name, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "deleted"})
}

// poolStatsEvent builds a pool_stats SSE Event JSON string for the
// current pool state. Returns "" when no pool is available.
func poolStatsEvent() string {
	if globalPool == nil {
		return ""
	}
	entries := globalPool.ActiveSnapshot()
	procs := make([]LiveProcessEntry, 0, len(entries))
	for _, e := range entries {
		prov := e.ProviderType
		if e.ProviderName != "" && e.ProviderName != e.ProviderType {
			prov = e.ProviderType + "/" + e.ProviderName
		}
		procs = append(procs, LiveProcessEntry{
			SessionID: e.SessionID,
			AgentName: e.AgentName,
			Provider:  prov,
			PID:       e.PID,
			Queued:    e.Queued,
			Alive:     e.Respawns || e.PID == 0 || processctl.ProcessAlive(e.PID),
			Lifecycle: e.Lifecycle,
			Substate:  e.Substate,
		})
	}
	ev := Event{
		Type: "pool_stats",
	}
	payload, _ := json.Marshal(PoolStatsPayload{
		Active:        globalPool.Active(),
		Max:           globalPool.MaxConcurrent(),
		QueueLen:      globalPool.QueueLen(),
		LiveProcesses: procs,
	})
	ev.Data = string(payload)
	return ev.JSON()
}

// ── SSE ───────────────────────────────────────────────────────────────

func streamSSE(c *tool.Ctx) {
	if globalBcast == nil {
		c.Error(http.StatusServiceUnavailable, "broadcaster not ready")
		return
	}
	sessionID := c.Query("session")
	// Access guard. A session-scoped stream replays that session's lifecycle +
	// partial assistant text and subscribes to its live turn events, so the
	// caller must be allowed to open the session. A global stream (no session)
	// carries pool_stats listing every active session across all users — that's
	// the admin Providers view, so restrict it to see-all callers.
	if sessionID != "" {
		sess, ok := globalMgr.Registry().Session(sessionID)
		if !ok || !ownsSession(c, sess) {
			c.Error(http.StatusNotFound, "session not found")
			return
		}
	} else if u := login.GetUser(c.Context()); u != nil && !u.IsAdmin() {
		// Global stream = admin Providers view (same gate as providersPage).
		// u == nil is an internal/MCP caller and stays unrestricted.
		c.Error(http.StatusForbidden, "admins only")
		return
	}
	w := c.W
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	// Clear the server's default 60 s write timeout so the SSE connection
	// stays alive indefinitely until the client disconnects.
	_ = rc.SetWriteDeadline(time.Time{})
	ch, unsub := globalBcast.Subscribe(sessionID)
	defer unsub()
	startWaitPublisher()

	// Start a git fs-watcher for session-scoped subscribers so the SCM
	// rail badge gets live git_status events. Ref-counted: stops when the
	// last subscriber for this session disconnects.
	if sessionID != "" && globalMgr != nil {
		if sess, found := globalMgr.Registry().Session(sessionID); found {
			if cwd, cerr := resolveSessionCwd(sess); cerr == nil {
				defer globalGitWatch.acquire(sessionID, cwd).release()
			}
		}
	}

	ctx := c.R.Context()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	var handoff <-chan struct{}
	if sessionID != "" {
		handoff = streamHandoff(ctx, sessionID)
	} else {
		handoff = streamHandoff(ctx)
	}

	flush := func() { _ = rc.Flush() }

	// Immediately confirm the connection is alive so the browser doesn't
	// wait up to 15 s for the first keepalive tick.
	fmt.Fprintf(w, ": connected\n\n")
	flush()

	// Snapshot: emit the current lifecycle + substate for every active
	// agent in this session so the UI recovers state immediately on
	// refresh without waiting for the next real event.
	if sessionID != "" && globalPool != nil {
		for _, ev := range snapshotEvents(sessionID) {
			fmt.Fprintf(w, "event: agent\ndata: %s\n\n", ev.JSON())
		}
		flush()
	}
	// Global subscriber: emit current pool_stats immediately on connect
	// so the Process panel shows live data without waiting for next lifecycle event.
	if sessionID == "" && globalPool != nil {
		if ps := poolStatsEvent(); ps != "" {
			fmt.Fprintf(w, "event: agent\ndata: %s\n\n", ps)
			flush()
		}
	}

	for {
		select {
		case ev, open := <-ch:
			if !open {
				return
			}
			fmt.Fprintf(w, "event: agent\ndata: %s\n\n", ev.JSON())
			flush()
		case <-keepalive.C:
			fmt.Fprintf(w, ": keepalive\n\n")
			flush()
		case <-handoff:
			// Draining with nothing of this session left here: the
			// client reconnects to the successor.
			return
		case <-ctx.Done():
			return
		}
	}
}

// streamMultiSSE serves every requested session's agent events over ONE SSE
// connection: GET /stream/multi?sessions=a,b,c.
//
// It exists because of arithmetic, not elegance. A browser allows only ~6
// concurrent HTTP/1.1 connections per origin, and an SSE stream holds its
// slot for as long as the page lives. With one connection per session, four
// conversation tabs plus the lifecycle and dev-reload streams hit that
// ceiling exactly — and every request issued afterwards (an icon, an API
// call, a navigation) sat unsent in the browser's queue, indistinguishable
// from a hung server. The SharedWorker multiplexes every tab's subscriptions
// onto this single stream instead, so the per-origin cost of N open sessions
// is one connection, constant.
//
// Events need no envelope: Event already carries SessionID, which is how the
// worker routes each one to its subscribers.
//
// A session the caller may not open is SKIPPED rather than failing the whole
// stream — one revoked/deleted session must not black out every other tab.
// The skip is indistinguishable from a silent session by design: this is the
// same information a per-session subscribe would leak via its 404, minus the
// channel to observe it.
func streamMultiSSE(c *tool.Ctx) {
	if globalBcast == nil {
		c.Error(http.StatusServiceUnavailable, "broadcaster not ready")
		return
	}
	var ids []string
	seen := map[string]bool{}
	for _, raw := range strings.Split(c.Query("sessions"), ",") {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		// Same access guard as the single-session stream. Unauthorized or
		// unknown sessions are dropped, not fatal.
		sess, ok := globalMgr.Registry().Session(id)
		if !ok || !ownsSession(c, sess) {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		c.Error(http.StatusNotFound, "no accessible sessions")
		return
	}

	w := c.W
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	ctx := c.R.Context()

	// Fan-in: one forwarder per session into a shared channel. Buffered and
	// non-blocking on the forward so one stalled reader can never wedge the
	// others — same contract as the Broadcaster itself.
	merged := make(chan Event, 256)
	startWaitPublisher()
	for _, id := range ids {
		ch, unsub := globalBcast.Subscribe(id)
		defer unsub()
		// Per-session git watcher, ref-counted exactly like the
		// single-session stream, so the SCM badge stays live.
		if globalMgr != nil {
			if sess, found := globalMgr.Registry().Session(id); found {
				if cwd, cerr := resolveSessionCwd(sess); cerr == nil {
					defer globalGitWatch.acquire(id, cwd).release()
				}
			}
		}
		go func() {
			for ev := range ch {
				select {
				case merged <- ev:
				case <-ctx.Done():
					return
				default:
					// Full merged buffer: drop rather than block the
					// broadcaster's fan-out path.
				}
			}
		}()
	}

	keepalive := time.NewTicker(15 * time.Second)
	handoff := streamHandoff(ctx, ids...)
	defer keepalive.Stop()
	flush := func() { _ = rc.Flush() }

	fmt.Fprintf(w, ": connected\n\n")
	flush()

	// Per-session snapshots so every subscribed tab paints its current
	// state immediately, exactly as the single-session stream would.
	if globalPool != nil {
		for _, id := range ids {
			for _, ev := range snapshotEvents(id) {
				fmt.Fprintf(w, "event: agent\ndata: %s\n\n", ev.JSON())
			}
		}
		flush()
	}

	for {
		select {
		case ev := <-merged:
			fmt.Fprintf(w, "event: agent\ndata: %s\n\n", ev.JSON())
			flush()
		case <-keepalive.C:
			fmt.Fprintf(w, ": keepalive\n\n")
			flush()
		case <-handoff:
			// Draining with no turn of these sessions left here.
			return
		case <-ctx.Done():
			return
		}
	}
}

// snapshotEvents builds the lifecycle + in-flight event list for sessionID
// from the current pool state. Used by both streamSSE (SSE replay on fresh
// connect) and streamSnapshot (JSON endpoint for SharedWorker reuse path).
//
// Two sources, in order of preference:
//  1. Live pool entry — turn is currently in flight, replay from RAM.
//  2. On-disk inflight.jsonl — turn was mid-stream when the process died
//     (server crash, agent killed before Done). Read the file and emit
//     the same event sequence so the FE shows what was already streamed
//     plus a stale "killed" lifecycle pill the operator can act on.
func snapshotEvents(sessionID string) []Event {
	var out []Event
	matched := false
	// git_status first: it is session STATE, not turn history, so it must be
	// replayed whether or not an agent is live. The SharedWorker calls this
	// on every page load (the stream itself is not re-opened), and the Source
	// rail badge has no REST fallback — without this a reload showed no
	// counter until the next filesystem event.
	if globalBcast != nil {
		if payload, ok := globalBcast.LastGitStatus(sessionID); ok {
			out = append(out, Event{
				SessionID: sessionID,
				Type:      "git_status",
				Data:      payload,
			})
		}
	}
	if globalPool == nil {
		return out
	}
	// What the session waits on (queue, slots, host), so a page opened
	// on a stuck turn says why at once instead of "thinking…"; the
	// publisher (started by the streams) keeps it current from there.
	if agent, ok := waitingSessions()[sessionID]; ok {
		out = append(out, waitStateEvent(sessionID, agent))
	}
	for _, e := range globalPool.ActiveSnapshot() {
		if e.SessionID != sessionID {
			continue
		}
		matched = true
		// At = actual LastActive (when lifecycle last transitioned) so
		// the FE can paint the right amount of idle-countdown burn on
		// refresh instead of restarting from zero.
		var lastActiveMs int64
		if !e.LastActive.IsZero() {
			lastActiveMs = e.LastActive.UnixMilli()
		}
		out = append(out, Event{
			SessionID: e.SessionID,
			AgentName: e.AgentName,
			Type:      "lifecycle",
			Lifecycle: e.Lifecycle,
			Data:      e.Substate,
			PID:       e.PID,
			At:        lastActiveMs,
		})
		// Replay the partial assistant text accumulated since the last
		// flushed turn — needed for mid-stream refresh so the bubble
		// repaints instead of going blank until Done arrives. This is a
		// full cumulative snapshot, not an increment, so it uses its own
		// event type: text_delta means "append", and every SharedWorker
		// resubscribe (every page load while the stream is alive, not
		// just after a real gap) calls this same snapshot path, so
		// sending it as text_delta double(or more)-appended the same
		// text on each resubscribe. The FE replaces live.text for
		// text_snapshot instead of appending.
		if e.PartialText != "" {
			out = append(out, Event{
				SessionID: e.SessionID,
				AgentName: e.AgentName,
				Type:      "text_snapshot",
				Data:      e.PartialText,
			})
		}
		// The in-flight trace below is the WHOLE turn so far, sent again on
		// every resubscribe (a tab back from the background, a page load
		// while the stream is open). trace_reset tells the FE to drop the
		// trace it already holds first: tool calls dedup by id, thinking
		// blocks cannot, and were glued on once more per replay.
		if len(e.InFlightEvents) > 0 {
			out = append(out, Event{SessionID: e.SessionID, AgentName: e.AgentName, Type: "trace_reset"})
		}
		for _, te := range e.InFlightEvents {
			ev := Event{
				SessionID: e.SessionID,
				AgentName: e.AgentName,
			}
			switch te.Type {
			case "thinking":
				ev.Type = "thinking"
				ev.Data = te.Text
				ev.At = te.At.UnixMilli()
			case "tool_use":
				ev.Type = "tool_use"
				ev.ToolName = te.ToolName
				ev.ToolInput = te.ToolInput
				ev.ToolUseID = te.ToolUseID
				ev.At = te.At.UnixMilli()
				ev.EndAt = te.EndAt.UnixMilli()
			case "tool_result":
				ev.Type = "tool_result"
				ev.ToolUseID = te.ToolUseID
				ev.IsError = te.IsError
				ev.Data = te.Text
				ev.At = te.At.UnixMilli()
			default:
				continue
			}
			out = append(out, ev)
		}
	}
	if matched {
		return out
	}
	// Pool has no live entry — fall back to inflight.jsonl on disk for
	// the case where a turn was mid-stream when the process died. Emit
	// the cached deltas + trace cards so the operator at least sees how
	// far the agent got before the kill.
	if globalLayout == (agentconfig.Layout{}) {
		return out
	}
	entries, err := agentstore.LoadInflight(globalLayout, sessionID)
	if err != nil || len(entries) == 0 {
		return out
	}
	// Assistant text is accumulated into ONE cumulative text_snapshot, never
	// replayed as a series of text_delta.
	//
	// text_delta means "append". This path runs on every snapshot request —
	// and the SharedWorker asks for a snapshot on every page load, not only
	// after a real gap — so replaying deltas appended the same text again on
	// each ask: the bubble showed the message twice, three times, once per
	// reload. The pool path above already learned this; the disk fallback had
	// not, and it is the path taken whenever the process serving the page is
	// not the one running the agent.
	out = append(out, Event{SessionID: sessionID, Type: "trace_reset"})
	replayFrom := len(out)
	var textSoFar strings.Builder
	for _, e := range entries {
		ev := Event{
			SessionID: sessionID,
		}
		switch e.Type {
		case "text_delta":
			textSoFar.WriteString(e.Text)
			continue
		case "thinking":
			ev.Type = "thinking"
			ev.Data = e.Text
			if !e.At.IsZero() {
				ev.At = e.At.UnixMilli()
			}
		case "tool_use":
			ev.Type = "tool_use"
			ev.ToolName = e.ToolName
			ev.ToolInput = e.ToolInput
			ev.ToolUseID = e.ToolUseID
			if !e.At.IsZero() {
				ev.At = e.At.UnixMilli()
			}
		case "tool_result":
			ev.Type = "tool_result"
			ev.ToolUseID = e.ToolUseID
			ev.IsError = e.IsError
			ev.Data = e.Text
			if !e.At.IsZero() {
				ev.At = e.At.UnixMilli()
			}
		default:
			continue
		}
		out = append(out, ev)
	}
	if t := textSoFar.String(); t != "" {
		out = append(out, Event{
			SessionID: sessionID,
			Type:      "text_snapshot",
			Data:      t,
		})
	}
	// No pool entry means no process: close the replayed turn with the
	// "killed" pill promised above. Without it the FE took the replay for a
	// running turn and showed "thinking…" with no edge left to clear it.
	if len(out) == replayFrom {
		out = out[:replayFrom-1] // nothing replayed: no reset either
	}
	if len(out) > replayFrom {
		out = append(out, Event{
			SessionID: sessionID,
			Type:      "lifecycle",
			Lifecycle: "killed",
		})
	}
	return out
}

// streamSnapshot returns the current lifecycle + in-flight events for a
// session as JSON. Called by the SharedWorker whenever a new page subscribes
// (even when the EventSource is already open) so the UI can replay trace
// cards without waiting for the next real event.
func streamSnapshot(c *tool.Ctx) {
	// No early return on a nil pool: the snapshot also carries git_status,
	// which is session state and has nothing to do with a live agent.
	sessionID := c.Query("session")
	if sessionID == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "session required"})
		return
	}
	out := snapshotEvents(sessionID)
	if out == nil {
		out = []Event{}
	}
	c.JSON(http.StatusOK, out)
}

func sensitiveProviderTerminal(next tool.HandlerFunc) tool.HandlerFunc {
	return func(c *tool.Ctx) {
		if !login.SensitiveGateChecked(c.Context(), "provider-terminal") {
			c.JSON(http.StatusForbidden, map[string]string{"error": "Browser sensitive gate required"})
			return
		}
		next(c)
	}
}
