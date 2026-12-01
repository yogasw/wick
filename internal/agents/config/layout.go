// Package config holds the runtime-editable Agents config (General /
// Slack / Storage structs reflected into the configs DB table) plus
// the on-disk Layout — the single source of truth for path math under
// the platform default data directory (~/.<app>/agents). Every other
// agents subpackage receives a Layout, never hand-rolls paths.
package config

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/yogasw/wick/internal/appname"
)

// Layout describes the on-disk folder layout rooted at BaseDir.
//
// Tests construct a Layout pointing at `t.TempDir()`; production code
// builds one from StorageConfig.BaseDir (or the platform default).
type Layout struct {
	BaseDir string
}

func NewLayout(baseDir string) Layout { return Layout{BaseDir: baseDir} }

func (l Layout) PresetsDir() string    { return filepath.Join(l.BaseDir, "presets") }
func (l Layout) WorkspacesDir() string { return filepath.Join(l.BaseDir, "workspaces") }
func (l Layout) ProjectsDir() string   { return filepath.Join(l.BaseDir, "projects") }
func (l Layout) SessionsDir() string   { return filepath.Join(l.BaseDir, "sessions") }
func (l Layout) WorkflowsDir() string  { return filepath.Join(l.BaseDir, "workflows") }

// TeamTasksDir holds the Team tasks agents sent each other (teamlink
// Persist), one JSON file per task.
func (l Layout) TeamTasksDir() string { return filepath.Join(l.BaseDir, "team-tasks") }

// WorkflowDir is the folder for one workflow (`workflows/<id>/`).
func (l Layout) WorkflowDir(id string) string {
	return filepath.Join(l.WorkflowsDir(), id)
}
func (l Layout) WorkflowFile(id string) string {
	return filepath.Join(l.WorkflowDir(id), "workflow.json")
}

// WorkflowDraftFile is the in-progress copy edited by the canvas. Save
// from the UI always writes here, never to workflow.json. Publish
// promotes this file to workflow.json and deletes the draft.
func (l Layout) WorkflowDraftFile(id string) string {
	return filepath.Join(l.WorkflowDir(id), "workflow.draft.json")
}

// SchedulesDir holds per-schedule data (`schedules/<id>/`), beside
// workflows/: today the run history of every schedule, watch and message.
func (l Layout) SchedulesDir() string { return filepath.Join(l.BaseDir, "schedules") }

// ScheduleDir is the folder for one schedule (`schedules/<id>/`).
func (l Layout) ScheduleDir(id string) string { return filepath.Join(l.SchedulesDir(), id) }

// ScheduleRunsDir holds one JSON file per run (`schedules/<id>/runs/`).
func (l Layout) ScheduleRunsDir(id string) string { return filepath.Join(l.ScheduleDir(id), "runs") }

func (l Layout) WorkflowRunsDir(id string) string {
	return filepath.Join(l.WorkflowDir(id), "runs")
}
func (l Layout) WorkflowRunDir(id, runID string) string {
	return filepath.Join(l.WorkflowRunsDir(id), runID)
}
func (l Layout) WorkflowRunState(id, runID string) string {
	return filepath.Join(l.WorkflowRunDir(id, runID), "state.json")
}
func (l Layout) WorkflowRunEvents(id, runID string) string {
	return filepath.Join(l.WorkflowRunDir(id, runID), "events.jsonl")
}

// WorkflowIndexDir holds the sharded run-summary index files
// (YYYY-MM-DD-NN.jsonl, max 100 lines each) — sibling to runs/.
// Lets the Runs panel paginate cheaply without scanning every
// per-run subdir.
func (l Layout) WorkflowIndexDir(id string) string {
	return filepath.Join(l.WorkflowRunsDir(id), "index")
}
func (l Layout) WorkflowEnvFile(id string) string {
	return filepath.Join(l.WorkflowDir(id), "env.json")
}
func (l Layout) WorkflowStateFile(id string) string {
	return filepath.Join(l.WorkflowDir(id), "state.json")
}
func (l Layout) WorkflowNodesDir(id string) string {
	return filepath.Join(l.WorkflowDir(id), "nodes")
}
func (l Layout) WorkflowTestsDir(id string) string {
	return filepath.Join(l.WorkflowDir(id), "__tests__")
}

func (l Layout) PresetDir(name string) string  { return filepath.Join(l.PresetsDir(), name) }
func (l Layout) PresetFile(name string) string { return filepath.Join(l.PresetDir(name), "agent.md") }

// WorkspaceDir is the metadata folder for one workspace
// (`workspaces/<name>/`). For managed workspaces this also contains
// the `files/` subfolder used as the agent cwd; custom workspaces
// store no files here, only meta.json.
func (l Layout) WorkspaceDir(name string) string {
	return filepath.Join(l.WorkspacesDir(), name)
}
func (l Layout) WorkspaceMeta(name string) string {
	return filepath.Join(l.WorkspaceDir(name), "meta.json")
}

// WorkspaceManagedPath is the cwd folder for a managed workspace
// (`workspaces/<name>/files/`). Use workspace.ResolvePath() instead
// of calling this directly — it transparently handles the custom
// path case.
func (l Layout) WorkspaceManagedPath(name string) string {
	return filepath.Join(l.WorkspaceDir(name), "files")
}

// ProjectDir is the metadata folder for one project
// (`projects/<id>/`). For managed projects this also contains the
// `files/` subfolder used as the agent cwd; custom projects store no
// files here, only meta.json.
func (l Layout) ProjectDir(id string) string {
	return filepath.Join(l.ProjectsDir(), id)
}
func (l Layout) ProjectMeta(id string) string {
	return filepath.Join(l.ProjectDir(id), "meta.json")
}

// ProjectManagedPath is the cwd folder for a managed project
// (`projects/<id>/files/`). Use project.ResolvePath() instead of
// calling this directly — it transparently handles the custom path
// case.
func (l Layout) ProjectManagedPath(id string) string {
	return filepath.Join(l.ProjectDir(id), "files")
}

// ProjectTicketsDir holds a project's tickets
// (`projects/<id>/tickets/`). Tickets are their own entities, not a
// field on a session: one ticket can hold many sessions.
func (l Layout) ProjectTicketsDir(projectID string) string {
	return filepath.Join(l.ProjectDir(projectID), "tickets")
}

// TicketDir is one ticket's folder (`projects/<id>/tickets/<ticketID>/`).
func (l Layout) TicketDir(projectID, ticketID string) string {
	return filepath.Join(l.ProjectTicketsDir(projectID), ticketID)
}

// TicketFile is a ticket's own metadata.
func (l Layout) TicketFile(projectID, ticketID string) string {
	return filepath.Join(l.TicketDir(projectID, ticketID), "ticket.json")
}

// TicketNotesDir holds a ticket's notes, one JSON file per note. A
// directory rather than an array inside ticket.json: notes are edited
// concurrently by agents, and per-note files mean two writers touching
// different notes cannot clobber each other.
func (l Layout) TicketNotesDir(projectID, ticketID string) string {
	return filepath.Join(l.TicketDir(projectID, ticketID), "notes")
}

// SessionNotesDir holds the notes of a session that belongs to no
// ticket (`sessions/<id>/notes/`). A session inside a ticket resolves to
// the ticket's notes instead — see notes.Resolve.
func (l Layout) SessionNotesDir(sessionID string) string {
	return filepath.Join(l.SessionDir(sessionID), "notes")
}

// SubSessionSep separates a parent session ID from a sub-agent child's
// own segment. A child's ID carries its whole ancestry, which is what
// lets SessionDir stay a pure function of the ID — no database lookup,
// no index file, no boot walk that could fall out of sync with the tree
// on disk.
//
// The separator is not "-" or "." because session IDs already contain
// single dashes (UUIDs, channel-derived IDs) and a bare dot reads as a
// file extension when browsing the folder by hand. "--sub-" cannot occur
// in any ID wick generates.
const SubSessionSep = "--sub-"

// SubSessionID builds the ID of a sub-agent session under parentID.
//
// seed should be short and derived from something stable (delegation
// dispatch uses the first 12 hex of the delegation UUID) so a retried
// delegation resolves to the same folder. Short matters: nesting plus
// full UUIDs would push a deep session's `thinking/<turn>/<event>.json`
// past the Windows path limit.
func SubSessionID(parentID, seed string) string {
	return parentID + SubSessionSep + seed
}

// ParentOfSubSession returns the ID of id's immediate parent, or "" when
// id is not a sub-agent session.
func ParentOfSubSession(id string) string {
	i := strings.LastIndex(id, SubSessionSep)
	if i < 0 {
		return ""
	}
	return id[:i]
}

// SessionDir resolves a session ID to its folder.
//
// A plain ID maps straight to `sessions/<id>/`. A sub-agent ID maps to a
// folder nested inside its parent's, one `subagents/<seg>` level per
// ancestor, so deleting a conversation takes its whole delegation tree
// with it and a human browsing the data dir finds a session's children
// where they belong.
//
// Sessions created before sub-agent nesting have IDs like `sub-<uuid>`,
// which carry no separator and therefore keep resolving to their
// existing flat path. That is why this change needs no migration.
func (l Layout) SessionDir(id string) string {
	segs := strings.Split(id, SubSessionSep)
	dir := filepath.Join(l.SessionsDir(), segs[0])
	for _, seg := range segs[1:] {
		dir = filepath.Join(dir, "subagents", seg)
	}
	return dir
}

func (l Layout) SessionMeta(id string) string { return filepath.Join(l.SessionDir(id), "meta.json") }

// SessionSubagentsDir holds the sessions of the sub-agents this session
// delegated to (`<session dir>/subagents/<seg>/`). The folder is created
// lazily by the first child and is absent for sessions that never
// delegated.
func (l Layout) SessionSubagentsDir(id string) string {
	return filepath.Join(l.SessionDir(id), "subagents")
}
func (l Layout) SessionAgents(id string) string {
	return filepath.Join(l.SessionDir(id), "agents.json")
}
func (l Layout) SessionAgentMD(id string) string {
	return filepath.Join(l.SessionDir(id), "agent.md")
}
func (l Layout) SessionConversation(id string) string {
	return filepath.Join(l.SessionDir(id), "conversation.jsonl")
}
func (l Layout) SessionCommands(id string) string {
	return filepath.Join(l.SessionDir(id), "commands.jsonl")
}
func (l Layout) SessionRaw(id string) string {
	return filepath.Join(l.SessionDir(id), "raw.jsonl")
}

// SessionWorkspace holds the per-session workspace: ephemeral connector
// instances cloned from a base module (the wick_session_workspace MCP
// tool + the session Config tab write here). Each instance carries its
// own config map (secret values stored as wick_cenc_ master tokens,
// system-decryptable only). The file dies with the session dir — the
// instances are by design throwaway, scoped to one agent session.
func (l Layout) SessionWorkspace(id string) string {
	return filepath.Join(l.SessionDir(id), "workspace.json")
}

// SessionInflight is an append-only JSONL of every event in the
// currently in-progress assistant turn: text_delta chunks, tool_use,
// tool_result, thinking. The store appends as events arrive and
// deletes the file the moment the turn flushes to conversation.jsonl,
// so the presence of inflight.jsonl on boot means "a turn was killed
// or the server crashed mid-stream; replay these for the operator".
// Provider-agnostic — claude, codex, gemini, future CLIs all write
// the same shape via store.Apply.
// SessionUsage is the session's token ledger — one file, rewritten per
// turn, keyed by provider. See store/usage.go for why it is not a field
// on every message.
func (l Layout) SessionUsage(id string) string { return filepath.Join(l.SessionDir(id), "usage.json") }

// SessionSkills is the session's skill-use ledger — one file, rewritten
// when the agent loads a skill. See store/skills.go.
func (l Layout) SessionSkills(id string) string {
	return filepath.Join(l.SessionDir(id), "skills.json")
}

// SessionDeliveries records, per assistant turn, whether its reply reached
// the channel it was posted to (Slack today). See store/delivery.go.
func (l Layout) SessionDeliveries(id string) string {
	return filepath.Join(l.SessionDir(id), "deliveries.json")
}

func (l Layout) SessionInflight(id string) string {
	return filepath.Join(l.SessionDir(id), "inflight.jsonl")
}

// SessionThinkingDir is the root folder for all turn trace dirs.
func (l Layout) SessionThinkingDir(id string) string {
	return filepath.Join(l.SessionDir(id), "thinking")
}

// SessionThinkingTurnDir is the folder for one turn's trace:
// thinking/<turn_id>/
func (l Layout) SessionThinkingTurnDir(sessionID, turnID string) string {
	return filepath.Join(l.SessionThinkingDir(sessionID), turnID)
}

// SessionThinking returns the index file for one turn's trace:
// thinking/<turn_id>/index.json
func (l Layout) SessionThinking(sessionID, turnID string) string {
	return filepath.Join(l.SessionThinkingTurnDir(sessionID, turnID), "index.json")
}

// SessionThinkingEvent returns the payload file for one large event:
// thinking/<turn_id>/<event_id>.json
func (l Layout) SessionThinkingEvent(sessionID, turnID, eventID string) string {
	return filepath.Join(l.SessionThinkingTurnDir(sessionID, turnID), eventID+".json")
}

// SessionThinkingBlob returns the binary payload file of one trace event
// (an image/pdf/… a tool returned): thinking/<turn_id>/<blob_ref>.bin.
// blobRef is the event id, or "<event_id>-p<n>" for the n-th part.
func (l Layout) SessionThinkingBlob(sessionID, turnID, blobRef string) string {
	return filepath.Join(l.SessionThinkingTurnDir(sessionID, turnID), blobRef+".bin")
}

// EnsureLayout creates the three top-level folders if they don't exist.
// Idempotent — safe to call on every boot.
func (l Layout) EnsureLayout() error {
	for _, d := range []string{l.PresetsDir(), l.WorkspacesDir(), l.ProjectsDir(), l.SessionsDir(), l.WorkflowsDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// ResolveBaseDir returns the platform default base directory (~/.wick/agents).
// The cfg parameter is kept for call-site compatibility.
func ResolveBaseDir(_ StorageConfig) string {
	return defaultBaseDir()
}

// defaultBaseDir returns the agents tree under the resolved data dir
// (`~/.<app>/agents` by default, or `$WICK_DATA_DIR/agents` when the
// operator relocated the tree). Sharing appname.AgentsDir() with the
// sockets, the gate dir, and the DB keeps every artefact in one tree
// no matter which of them is asked first.
func defaultBaseDir() string {
	return appname.AgentsDir()
}
