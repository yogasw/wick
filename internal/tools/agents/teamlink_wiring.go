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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/yogasw/wick/internal/agents/a2aremote"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/delegation"
	"github.com/yogasw/wick/internal/agents/event"
	"github.com/yogasw/wick/internal/agents/remote"
	"github.com/yogasw/wick/internal/agents/remote/slackremote"
	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/sessionlink"
	"github.com/yogasw/wick/internal/agents/storage"
	"github.com/yogasw/wick/internal/agents/store"
	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/agents/teamlink"
	"github.com/yogasw/wick/internal/agents/ticket"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/upgrade"
	"github.com/yogasw/wick/pkg/tool"
)

// Wiring of the Team A2A link (internal/agents/teamlink) onto the pool.

// sourceTeam marks a turn wick posted on a teammate's behalf, so the
// front-end badges it instead of showing it as the person typing.
const sourceTeam = team.SourceTeam

// NewTeamLinkHub builds the Hub over the Team service and the pool.
// deliver wakes a session with a late reply (the sub-agent delivery path).
func NewTeamLinkHub(svc *team.Service, deliver func(ctx context.Context, sessionID, text string) error) *teamlink.Hub {
	hub := teamlink.NewHub(teamDirectory{svc: svc}, poolTurns{}, teamNotifier{deliver: deliver})
	// A question no turn of the sending chat is handling waits for the
	// user: the thread shows it as "Needs you".
	hub.CallerBusy = poolSessionBusy
	// The tasks waiting for their turn in a chat show on both sides: the
	// sender's card ("#2 in line") and the chat's "Queued (n)" strip.
	hub.GateLine = teamTurnGate.Waiting
	// A working task's teammate being restarted after an idle kill, or
	// waiting for a free slot, reads "Restarting · retry 1/2" / "Queued ·
	// #2" on its card instead of a silent spinner.
	hub.WaitOf = poolTargetWait
	// A task's every change reaches the sending chat's open viewers, so
	// "Needs you" shows at once instead of on the next poll. The Team
	// roster refetches too, but only when the task's state moved
	// (rosterTaskMoved): the sender and the teammate read working while
	// the task is open. Off the Hub's path: the audience reads the store.
	hub.OnTaskChange = func(sessionID string, v teamlink.TaskView) {
		publishTeamTask(globalBcast, sessionID, v)
		if moved, first := rosterTaskMovedFirst(v); moved {
			go TeamTaskChanged(sessionID, v.ToID)
			// The sender's channels and sidebar row follow the teammates
			// it waits on (working tasks).
			if f := onTeamTaskMoved.Load(); f != nil {
				go (*f)(sessionID, v, first)
			}
			go publishTeamWaiting(globalBcast, hub.LiveTasks, sessionID)
		}
	}
	// A session whose agent hides teammates in channels gets prompts that
	// ask for an answer naming none.
	hub.HideTeammates = func(sessionID string) bool { return !teamShowsTeammatesCached(sessionID) }
	// "Needs you" also turns on when the chat goes idle without its agent
	// answering: once its turn ended (and the pool settled), the chat's
	// waiting questions go out again.
	// Fan-in (team_batch_results): the replies of the tasks one turn sent
	// reach the sender once. Read live, so the switch needs no restart.
	hub.BatchResults = TeamBatchResultsEnabled
	hub.SoftTimeout = teamBatchSoftTimeout
	if globalBcast != nil {
		// Every turn end reaches SealTurn, so a batch waits for the turn
		// that sent it before it delivers.
		hub.TurnSeals = true
		globalBcast.OnTurnEnd(func(sessionID string) {
			// The tasks of the turn that ended form one batch; the next
			// turn's open a new one unless they name its group.
			hub.SealTurn(sessionID)
			time.AfterFunc(needsYouSettle, func() { hub.RefreshNeedsYou(sessionID) })
			// What the agent says on its own after a task reaches its asker.
			teamFollowUpOnTurnEnd(hub, sessionID)
		})
		// A teammate's turn on a task feeds the task's live progress line
		// (the sentence before each tool call, or the tool's name).
		// Only the turn a task owns at the gate counts for it.
		hub.TurnOwner = func(sessionID string) a2a.TaskID { return teamTurnGate.Owner(sessionID) }
		globalBcast.OnTurnActivity(func(sessionID string, ev event.AgentEvent) {
			noteTeamTaskTurn(sessionID)
			teamTurnActivity(hub, sessionID, ev)
		})
	}
	// A task a restart left working is settled as interrupted, unless the
	// draining previous process may still be running its turn.
	// The base dir is read once: the orphan watcher calls this from its
	// own goroutine, which must not read the global as it changes.
	hub.SelfDraining = upgrade.Draining
	baseDir := globalLayout.BaseDir
	hub.PredecessorBusy = func(chat string) bool {
		if chat == "" {
			_, draining := upgrade.ReadDrainState(baseDir)
			return draining
		}
		return upgrade.PredecessorHolds(baseDir, chat)
	}
	// Tasks are kept on disk, so get_task, list_tasks and late replies
	// survive a restart.
	if globalLayout.BaseDir != "" {
		if err := hub.Persist(globalLayout.TeamTasksDir()); err != nil {
			log.Warn().Err(err).Msg("team: task store")
		}
		// Tasks adopted from disk were sent before the restart: their next
		// change is not a "first" (no second start ping in the thread).
		seedRosterTasks(hub.LiveTasks())
	}
	// A remote agent's late reply goes to the agent that asked it too. The
	// reply to a timed-out turn is found from the conversation, so it still
	// arrives after a restart; it is sent once (settleLateReply).
	remote.OnFollowUp = func(sessionID, text, note string) {
		if note == remote.NoteLate {
			if _, err := settleLateReply(context.Background(), sessionID, text, ""); err != nil {
				log.Warn().Err(err).Str("session", sessionID).Msg("team: late reply")
			}
			return
		}
		hub.FollowUp(context.Background(), sessionID, text)
	}
	return hub
}

// rosterTaskState is the state each task last signalled the roster with
// (rosterSeen). A task dropped unfinished never settles, so entries older
// than rosterTaskKeep are swept.
var rosterTaskState sync.Map

// rosterTaskKeep is how long an open task's entry outlives its last
// change: the Hub drops an unfinished task after 2×TaskTTL.
const rosterTaskKeep = 2 * teamlink.TaskTTL

type rosterSeen struct {
	state string
	at    time.Time
}

// rosterTaskMoved reports whether v's state differs from the one last
// signalled for it, and records it. A "Needs you" refresh repeats the
// state and moves no roster row. Settling always signals (the teammate's
// "Replied to …") and forgets the task.
func rosterTaskMoved(v teamlink.TaskView) bool {
	moved, _ := rosterTaskMovedFirst(v)
	return moved
}

// rosterTaskMovedFirst is rosterTaskMoved plus first: the task had not
// signalled before (it was just sent).
func rosterTaskMovedFirst(v teamlink.TaskView) (moved, first bool) {
	now := time.Now()
	rosterTaskState.Range(func(k, val any) bool {
		if now.Sub(val.(rosterSeen).at) > rosterTaskKeep {
			rosterTaskState.Delete(k)
		}
		return true
	})
	switch v.State {
	case "working", "input_required":
		prev, loaded := rosterTaskState.Swap(v.TaskID, rosterSeen{state: v.State, at: now})
		return !loaded || prev.(rosterSeen).state != v.State, !loaded
	}
	_, loaded := rosterTaskState.LoadAndDelete(v.TaskID)
	return true, !loaded
}

// seedRosterTasks records the open tasks a restart adopted as already
// signalled, in their current state, so rosterTaskMovedFirst reads a
// change of theirs as a move, never as a just-sent task.
func seedRosterTasks(live []teamlink.LiveTask) {
	now := time.Now()
	for _, t := range live {
		state := "input_required"
		if t.Working {
			state = "working"
		}
		rosterTaskState.LoadOrStore(t.TaskID, rosterSeen{state: state, at: now})
	}
}

// onTeamTaskMoved is told when a task's state moved (rosterTaskMovedFirst):
// first = the task was just sent. Set by the server (SetOnTeamTaskMoved)
// for the channels' background set; unset = nobody. Atomic: the Hub may
// fire before the server finished wiring.
var onTeamTaskMoved atomic.Pointer[func(sessionID string, v teamlink.TaskView, first bool)]

// SetOnTeamTaskMoved installs the OnTeamTaskMoved hook.
func SetOnTeamTaskMoved(f func(sessionID string, v teamlink.TaskView, first bool)) {
	onTeamTaskMoved.Store(&f)
}

// onTeamVisibilityChanged is told an agent's "Show teammates in channels"
// changed, so the channels it waits in repaint at once. Set by the server.
var onTeamVisibilityChanged atomic.Pointer[func(agentID string)]

// SetOnTeamVisibilityChanged installs the hook.
func SetOnTeamVisibilityChanged(f func(agentID string)) {
	onTeamVisibilityChanged.Store(&f)
}

// teamVisibilityChanged drops the cached reads and tells the server.
func teamVisibilityChanged(agentID string) {
	forgetShowTeammates()
	forgetHideInterim()
	if f := onTeamVisibilityChanged.Load(); f != nil {
		go (*f)(agentID)
	}
}

// TeamShowsTeammates reports whether the Team agent of sessionID shows
// teammates in its channels (channel_show_teammates). A session of no
// Team agent has nothing to hide: true.
func TeamShowsTeammates(ctx context.Context, sessionID string) bool {
	if globalTeam == nil {
		return true
	}
	p := globalTeam.AgentFor(ctx, sessionID)
	if p == nil {
		return true
	}
	return team.ShowsTeammatesInChannels(p.ChannelShowTeammates)
}

// showTeammatesTTL bounds how long a read of the setting is reused: the
// Hub asks under its lock, which must not wait on the database.
const showTeammatesTTL = 30 * time.Second

type showTeammatesSeen struct {
	show bool
	at   time.Time
}

// showTeammatesCache holds the last read per session.
var showTeammatesCache sync.Map

// teamShowsTeammatesCached is TeamShowsTeammates read at most once per
// showTeammatesTTL per session.
func teamShowsTeammatesCached(sessionID string) bool {
	if v, ok := showTeammatesCache.Load(sessionID); ok && time.Since(v.(showTeammatesSeen).at) < showTeammatesTTL {
		return v.(showTeammatesSeen).show
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	show := TeamShowsTeammates(ctx, sessionID)
	storeSwitchSeen(&showTeammatesCache, sessionID, show)
	return show
}

// storeSwitchSeen records a read and drops the entries past
// showTeammatesTTL, so a cache keyed by session never outgrows the
// sessions read in the last TTL. A miss is at most once per TTL per
// session, so the sweep stays cheap.
func storeSwitchSeen(m *sync.Map, sessionID string, v bool) {
	now := time.Now()
	m.Range(func(k, e any) bool {
		if now.Sub(e.(showTeammatesSeen).at) >= showTeammatesTTL {
			m.Delete(k)
		}
		return true
	})
	m.Store(sessionID, showTeammatesSeen{show: v, at: now})
}

// forgetShowTeammates drops the cached reads, after the setting changed.
func forgetShowTeammates() { showTeammatesCache.Clear() }

// TeamHidesInterim reports whether the Team agent of sessionID keeps its
// in-between text out of channels (channel_hide_interim). The agent is
// the one the session speaks as on the Team paths (teamAgentOfSession),
// as team_message there is. A session of no Team agent never delegates
// through team_message: false.
func TeamHidesInterim(ctx context.Context, sessionID string) bool {
	if globalTeam == nil {
		return false
	}
	id := teamAgentOfSession(ctx, sessionID)
	if id == "" {
		return false
	}
	p, err := globalTeam.Get(ctx, id)
	if err != nil {
		return false
	}
	return team.HidesInterimInChannels(p.ChannelHideInterim)
}

// hideInterimCache holds the last read of TeamHidesInterim per session,
// reused for showTeammatesTTL: a channel asks on every team_message call.
var hideInterimCache sync.Map

// TeamHidesInterimCached is TeamHidesInterim read at most once per
// showTeammatesTTL per session, for the channels.
func TeamHidesInterimCached(sessionID string) bool {
	if v, ok := hideInterimCache.Load(sessionID); ok && time.Since(v.(showTeammatesSeen).at) < showTeammatesTTL {
		return v.(showTeammatesSeen).show
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hide := TeamHidesInterim(ctx, sessionID)
	storeSwitchSeen(&hideInterimCache, sessionID, hide)
	return hide
}

// forgetHideInterim drops the cached reads, after the setting changed.
func forgetHideInterim() { hideInterimCache.Clear() }

// TeamTasksActive reports whether any of the tasks is still open in the
// Hub (working, or asking its sender a question). No Hub: false, so the
// channel posts the text.
func TeamTasksActive(taskIDs []string) bool {
	if globalTeamHub == nil {
		return false
	}
	h := globalTeamHub()
	if h == nil {
		return false
	}
	for _, lt := range h.LiveTasks() {
		if slices.Contains(taskIDs, lt.TaskID) {
			return true
		}
	}
	return false
}

// TeamWakePending reports whether the Hub handed sessionID a teammate's
// reply no turn has taken yet. No Hub: false.
func TeamWakePending(sessionID string) bool {
	if globalTeamHub == nil {
		return false
	}
	h := globalTeamHub()
	return h != nil && h.HasWake(sessionID)
}

// TeamHidesTeammates is the server's hidden probe for the background set.
func TeamHidesTeammates(sessionID string) bool { return !teamShowsTeammatesCached(sessionID) }

// TeamAgentOf returns the Team agent a session belongs to, "" for none.
func TeamAgentOf(ctx context.Context, sessionID string) string {
	if p := globalTeam.AgentFor(ctx, sessionID); p != nil {
		return p.ID
	}
	return ""
}

// TeamCallerOf is the Team agent sessionID speaks as on the Team paths
// (the team connector's caller, team_* tools): teamAgentOfSession.
func TeamCallerOf(ctx context.Context, sessionID string) string {
	return teamAgentOfSession(ctx, sessionID)
}

// teamAgentOfSession is the Team agent sessionID belongs to for Team
// messaging only: TeamAgentOf, else — for a top-level session of a
// project exactly one enabled agent points at (a Slack thread session
// there, which the project's missing Team tag left unstamped) — that
// agent, when the session is its owner's or is in one of the project's
// tickets. Anyone else's session there, group backing sessions and
// ticket rooms never get one this way. Only the Team paths read it: the
// session's scope, spawn identity and agent (AgentFor) stay what they
// are.
func teamAgentOfSession(ctx context.Context, sessionID string) string {
	if id := TeamAgentOf(ctx, sessionID); id != "" {
		return id
	}
	if globalTeam == nil || globalLayout.BaseDir == "" || storage.ValidateSessionID(sessionID) != nil {
		return ""
	}
	s, err := session.Load(globalLayout, sessionID)
	if err != nil {
		return ""
	}
	m := s.Meta
	if m.ProjectID == "" || m.ParentSessionID != "" || m.GroupSessionID != "" || m.TicketRoom != nil || m.AgentGroup != nil {
		return ""
	}
	rows, err := globalTeam.ListByProjects(ctx, []string{m.ProjectID})
	if err != nil {
		return ""
	}
	// ListByProjects reads ids only: the owner and switch come from Get.
	var agent *entity.AgentPersona
	for _, r := range rows {
		p, err := globalTeam.Get(ctx, r.ID)
		if err != nil || p.Disabled {
			continue
		}
		if agent != nil {
			return ""
		}
		agent = &p
	}
	if agent == nil {
		return ""
	}
	if m.UserID != agent.OwnerUserID {
		if _, ok := ticket.FindBySession(globalLayout, m.ProjectID, sessionID); !ok {
			return ""
		}
	}
	return agent.ID
}

// globalTeamHub is the server's late-bound Hub, set by SetTeamHub; nil
// until wiring runs (and on installs without Team).
var globalTeamHub func() *teamlink.Hub

// SetTeamHub hands the Hub accessor to the HTTP handlers.
func SetTeamHub(f func() *teamlink.Hub) { globalTeamHub = f }

// sessionTeamTasks handles GET /api/sessions/{id}/team-tasks: the
// team_message / @mention tasks this session sent, for the Sub-agents
// panel's Team section. Read-only; the session must be the caller's.
func sessionTeamTasks(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	var tasks []teamlink.TaskView
	if globalTeamHub != nil {
		if h := globalTeamHub(); h != nil {
			tasks = h.SentFrom(id)
		}
	}
	if tasks == nil {
		tasks = []teamlink.TaskView{}
	}
	// show_teammates: the session's agent names teammates in its channels;
	// off = its sent replies carry "teammates hidden in …" (any view).
	c.JSON(http.StatusOK, map[string]any{"tasks": tasks, "show_teammates": TeamShowsTeammates(c.Context(), id)})
}

// sessionTeamQueue handles GET /api/sessions/{id}/team-queue: the team
// tasks waiting for their turn in this chat (TurnGate), next first, for
// the "Queued (n)" strip over its composer. Read-only; the session must
// be the caller's.
func sessionTeamQueue(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	queue := []teamlink.QueuedTask{}
	if globalTeamHub != nil {
		if h := globalTeamHub(); h != nil {
			if q := h.QueueAt(c.Context(), id); q != nil {
				queue = q
			}
		}
	}
	c.JSON(http.StatusOK, map[string]any{"queue": queue})
}

// sessionTeamTaskThread handles GET /api/sessions/{id}/team-tasks/{task}/thread:
// the messages of one task this session sent (brief, replies, answers),
// oldest first, as the Hub logged them. Read-only; the session must be
// the caller's, and a task of another session reads as unknown (404).
func sessionTeamTaskThread(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	log, err := h.TaskThread(id, c.PathValue("task"))
	if err != nil {
		teamTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"messages": log})
}

// teamTaskHub resolves the session and the Hub for a write on one of its
// team tasks (or a read of one); false when it already answered (404/503).
func teamTaskHub(c *tool.Ctx) (string, *teamlink.Hub, bool) {
	if notReady(c) {
		return "", nil, false
	}
	id := c.PathValue("id")
	sess, ok := globalMgr.Registry().Session(id)
	if !ok || !ownsSession(c, sess) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "session not found"})
		return "", nil, false
	}
	var h *teamlink.Hub
	if globalTeamHub != nil {
		h = globalTeamHub()
	}
	if h == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "team messaging is not available"})
		return "", nil, false
	}
	return id, h, true
}

// teamTaskError maps a Hub error on a user's task action to a status.
func teamTaskError(c *tool.Ctx, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, teamlink.ErrUnknownTask):
		status = http.StatusNotFound
	case errors.Is(err, teamlink.ErrUnknownTeammate):
		status = http.StatusNotFound
	case errors.Is(err, teamlink.ErrAlreadyAnswered), errors.Is(err, teamlink.ErrTaskNotWaiting), errors.Is(err, teamlink.ErrTaskSettled), errors.Is(err, teamlink.ErrNoTaskChat), errors.Is(err, teamlink.ErrTaskMoved),
		errors.Is(err, teamlink.ErrTaskNotRetryable), errors.Is(err, teamlink.ErrTaskNotReassignable), errors.Is(err, teamlink.ErrAlreadyReplaced),
		errors.Is(err, teamlink.ErrTeammateGone), errors.Is(err, teamlink.ErrTeammateChanged):
		status = http.StatusConflict
	}
	c.JSON(status, map[string]string{"error": err.Error()})
}

// sessionTeamTaskAnswer handles POST /api/sessions/{id}/team-tasks/{task}/answer
// {text}: the person answers a teammate's question in a task this chat
// sent, straight to that task. The first answer wins (409 after).
func sessionTeamTaskAnswer(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(c.R.Body, 1<<20)).Decode(&body); err != nil || strings.TrimSpace(body.Text) == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "text is required"})
		return
	}
	res, err := h.AnswerFromUser(c.Context(), id, c.PathValue("task"), body.Text)
	if err != nil {
		teamTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"task": res})
}

// sessionTeamTaskMessage handles POST /api/sessions/{id}/team-tasks/{task}/message
// {text}: the person writes on a task this chat sent, from its thread
// (Reply in thread). A waiting question takes it as the answer; any other
// task logs it and hands it to the teammate's chat, keeping its state.
func sessionTeamTaskMessage(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(c.R.Body, 1<<20)).Decode(&body); err != nil || strings.TrimSpace(body.Text) == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "text is required"})
		return
	}
	if utf8.RuneCountInString(strings.TrimSpace(body.Text)) > teamlink.MaxUserMessage {
		c.JSON(http.StatusBadRequest, map[string]string{"error": teamlink.ErrMessageTooLong.Error()})
		return
	}
	res, err := h.MessageFromUser(c.Context(), id, c.PathValue("task"), body.Text)
	if err != nil {
		teamTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"task": res})
}

// sessionTeamTaskCancel handles POST /api/sessions/{id}/team-tasks/{task}/cancel:
// the person cancels a task this chat sent (cancel_task on its behalf).
func sessionTeamTaskCancel(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	res, err := h.CancelFromUser(c.Context(), id, c.PathValue("task"))
	if err != nil {
		teamTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"task": res})
}

// sessionTeamTasksCancelWorking handles POST
// /api/sessions/{id}/team-tasks/cancel-working: Stop on a conversation
// waiting on teammates, when the person also stops them. Every task the
// session sent that is still working is canceled as the person (a
// question back to the session is left alone); failed lists the ids that
// could not be.
func sessionTeamTasksCancelWorking(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	n, failed := cancelWorkingTeamTasks(c.Context(), h, id)
	c.JSON(http.StatusOK, map[string]any{"canceled": n, "failed": failed})
}

// cancelWorkingTeamTasks cancels sessionID's working tasks.
func cancelWorkingTeamTasks(ctx context.Context, h *teamlink.Hub, sessionID string) (int, []string) {
	n, failed := 0, []string{}
	for _, t := range h.SentFrom(sessionID) {
		if t.State != "working" {
			continue
		}
		if _, err := h.CancelFromUser(ctx, sessionID, t.TaskID); err != nil {
			failed = append(failed, t.TaskID)
			continue
		}
		n++
	}
	return n, failed
}

// sessionTeamTasksSummarize handles POST /api/sessions/{id}/team-tasks/summarize
// ("Summarize now"): the replies the session's open batches hold (or the
// one batch ?group= names) go to its agent now, without waiting for the teammates still working (they
// are not canceled; their replies come as an update).
func sessionTeamTasksSummarize(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	// ?group= scopes it to one Delegated block's batch.
	if g := strings.TrimSpace(c.Query("group")); g != "" {
		c.JSON(http.StatusOK, map[string]any{"delivered": h.FlushGroup(c.Context(), id, g)})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"delivered": h.FlushSession(c.Context(), id)})
}

// TeamBatchResultsEnabled reports the team_batch_results switch. Absent
// row = ON (DefaultGeneralConfig); off = every teammate reply wakes the
// sender on its own, as before batches.
func TeamBatchResultsEnabled() bool {
	if globalConfigs == nil {
		return true
	}
	v := globalConfigs.GetOwned("agents", "team_batch_results")
	return v == "" || v == "true"
}

// teamBatchSoftTimeout is the optional soft timeout of a batch
// (team_batch_soft_timeout_minutes); 0 = none, the default.
func teamBatchSoftTimeout() time.Duration {
	if globalConfigs == nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(globalConfigs.GetOwned("agents", "team_batch_soft_timeout_minutes")))
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Minute
}

// sessionTeamTaskRetry handles POST /api/sessions/{id}/team-tasks/{task}/retry:
// the person sends a failed task this chat sent again, as a new task to
// the same teammate (409 for any other state, or once already sent again).
func sessionTeamTaskRetry(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	res, err := h.RetryFromUser(c.Context(), id, c.PathValue("task"))
	if err != nil {
		teamTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"task": res})
}

// sessionTeamTaskReassign handles POST /api/sessions/{id}/team-tasks/{task}/reassign
// {to}: the person sends a declined or failed task this chat sent to
// another teammate this chat reaches (400 without one or for the same
// teammate, 404 for a handle it does not reach).
func sessionTeamTaskReassign(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	var body struct {
		To string `json:"to"`
	}
	if err := json.NewDecoder(io.LimitReader(c.R.Body, 1<<20)).Decode(&body); err != nil || teamlink.NormalizeHandle(body.To) == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "to is required"})
		return
	}
	res, err := h.ReassignFromUser(c.Context(), id, c.PathValue("task"), body.To)
	if err != nil {
		teamTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"task": res})
}

// sessionTeamTaskReassignTargets handles GET /api/sessions/{id}/team-tasks/{task}/reassign-targets:
// the teammates the Reassign menu offers for one task this chat sent —
// the same roster the reassign route checks, the task's own teammate left
// out, each marked when its mention policy refuses the sending agent.
func sessionTeamTaskReassignTargets(c *tool.Ctx) {
	id, h, ok := teamTaskHub(c)
	if !ok {
		return
	}
	targets, err := h.ReassignTargets(c.Context(), id, c.PathValue("task"))
	if err != nil {
		teamTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"targets": targets})
}

type teamDirectory struct{ svc *team.Service }

func (d teamDirectory) peer(p entity.AgentPersona) teamlink.Peer {
	m := d.svc.MemberOf(p)
	return teamlink.Peer{
		ID: p.ID, OwnerID: p.OwnerUserID, Handle: p.Handle,
		Name: m.Name, Tagline: m.Tagline, Description: m.Description,
		IsCaptain: p.IsCaptain, Disabled: p.Disabled,
		MentionFrom: teamlink.NormalizeMentionFrom(p.MentionFrom), MentionAllow: decodeIDList(p.MentionAllow),
		ReachAllow: decodeIDList(p.ReachAllow),
		MaxHops:    p.MaxHops,
		Remote:     IsRemoteAgent(p), RemoteOwnerOnly: remoteOwnerOnly(p),
		StopAfterTask: team.StopsAfterTeamTask(p.StopAfterTeamTask),
	}
}

// remoteOwnerOnly reports whether p is a remote agent its owner keeps to
// themselves by the old usage setting, not yet carried into its mention
// policy (migrateRemoteUsage). Missing or unreadable settings count as
// owner-only. Once carried over, MentionFrom alone decides.
func remoteOwnerOnly(p entity.AgentPersona) bool {
	if !IsRemoteAgent(p) {
		return false
	}
	usage, ok := remoteUsage(p)
	return !ok || usage != remoteUsageByMention
}

func (d teamDirectory) Peers(ctx context.Context, ownerID string) ([]teamlink.Peer, error) {
	all, err := d.svc.List(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	out := make([]teamlink.Peer, 0, len(all))
	for _, p := range all {
		out = append(out, d.peer(p))
	}
	return out, nil
}

// SharedPeers is the agents other owners share with userID that may still
// be shared (teamlink.SharedDirectory).
func (d teamDirectory) SharedPeers(ctx context.Context, userID string) ([]teamlink.Peer, error) {
	rows, _, err := sharedAgentsFor(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]teamlink.Peer, 0, len(rows))
	for _, p := range rows {
		peer := d.peer(p)
		peer.ChatUser = userID
		out = append(out, peer)
	}
	return out, nil
}

func (d teamDirectory) Get(ctx context.Context, agentID string) (teamlink.Peer, error) {
	p, err := d.svc.Get(ctx, agentID)
	if err != nil {
		return teamlink.Peer{}, err
	}
	return d.peer(p), nil
}

// poolTurns runs a turn in the agent's main conversation: queued behind
// whatever it is doing, spawned as the agent (persona, scope and run_as
// are applied by the ordinary spawn path, which keys off the session).
type poolTurns struct{}

func (t poolTurns) Run(ctx context.Context, agent teamlink.Peer, text string) (string, string, error) {
	s, err := mainChatOf(ctx, agent)
	if err != nil {
		return "", "", err
	}
	return t.RunIn(ctx, agent, s.ID, text)
}

// mainChatOf is the agent's main chat, or the error a turn reports
// when it has none yet. A person the agent is shared with who never
// opened it gets their main chat opened here (openMainChatFor).
func mainChatOf(ctx context.Context, agent teamlink.Peer) (session.Session, error) {
	s, err := mainChatOfRaw(ctx, agent)
	if err != nil {
		return s, err
	}
	return healChatProject(ctx, agent.ID, s), nil
}

// agentProjectOf is the project an agent's chats belong to: its
// persona's, when that project is on disk; "" for an unscoped agent.
func agentProjectOf(ctx context.Context, agentID string) string {
	if globalTeam == nil || globalMgr == nil {
		return ""
	}
	p, err := globalTeam.Get(ctx, agentID)
	if err != nil || p.ProjectID == "" {
		return ""
	}
	if _, ok := globalMgr.Registry().Project(p.ProjectID); !ok {
		return ""
	}
	return p.ProjectID
}

// healChatProject puts a chat of agentID that was opened without the
// agent's project back into it. A chat opened while its project was
// missing from the registry (created by the other process during a
// zero-downtime reload) was made unscoped, so it spawned in
// sessions/<id>/cwd and never saw the project's CLAUDE.md or knowledge;
// every new chat copied that from the main one.
func healChatProject(ctx context.Context, agentID string, s session.Session) session.Session {
	if s.Meta.ProjectID != "" || globalMgr == nil {
		return s
	}
	pid := agentProjectOf(ctx, agentID)
	if pid == "" {
		return s
	}
	if err := globalMgr.MoveSession(ctx, s.ID, pid); err != nil {
		log.Ctx(ctx).Warn().Err(err).Str("session", s.ID).Str("project", pid).Msg("team: put chat back into its agent's project")
		return s
	}
	log.Ctx(ctx).Info().Str("session", s.ID).Str("project", pid).Msg("team: chat was opened without its agent's project; moved back")
	if healed, ok := globalMgr.Registry().Session(s.ID); ok {
		return healed
	}
	return s
}

func mainChatOfRaw(ctx context.Context, agent teamlink.Peer) (session.Session, error) {
	s, ok := mainSessionOf(chatUserOf(agent), agent.ID)
	if !ok {
		if agent.ChatUser != "" {
			return openMainChatFor(ctx, agent)
		}
		if globalTeam == nil {
			return s, fmt.Errorf("@%s has no main chat yet — its owner has to open it once in the Agents app", agent.Handle)
		}
		p, err := globalTeam.Get(ctx, agent.ID)
		if err != nil {
			return s, fmt.Errorf("@%s has no main chat yet — its owner has to open it once in the Agents app", agent.Handle)
		}
		return openOwnerMainChat(ctx, p)
	}
	return s, nil
}

// openOwnerMainChat opens the owner's main chat with p, as opening it
// once from the Agents app does, for a Team task, a schedule or a
// delegation that reaches an agent nobody has opened yet (an agent the
// Captain created has none). Without it every such call was refused
// until the owner clicked the agent once.
func openOwnerMainChat(ctx context.Context, p entity.AgentPersona) (session.Session, error) {
	noChat := fmt.Errorf("@%s has no main chat yet — its owner has to open it once in the Agents app", p.Handle)
	if globalMgr == nil || p.OwnerUserID == "" || accountInactive(ctx, p.OwnerUserID) {
		return session.Session{}, noChat
	}
	defer lockMainChat(p.OwnerUserID, p.ID)()
	// Another task may have opened it while this one waited.
	if s, ok := mainSessionOf(p.OwnerUserID, p.ID); ok {
		return s, nil
	}
	id, err := createAgentChat(ctx, p.OwnerUserID, p, true, uuid.New().String(), session.OriginUI, agentChatSetup{
		target: func(projectID string) (string, string) { return userSessionTarget(ctx, p.OwnerUserID, projectID) },
	})
	if err != nil {
		return session.Session{}, fmt.Errorf("@%s: open its main chat: %w", p.Handle, err)
	}
	s, ok := globalMgr.Registry().Session(id)
	if !ok {
		return session.Session{}, noChat
	}
	log.Ctx(ctx).Info().Str("agent", p.ID).Str("session", id).Msg("team: opened the owner's main chat on first use")
	return s, nil
}

// mainChatLocks serialises opening a person's main chat with an agent
// (key mainChatKey), so tasks arriving together open one chat.
var mainChatLocks sync.Map

func mainChatKey(userID, agentID string) string { return userID + "\x00" + agentID }

// lockMainChat takes userID's lock for opening their main chat with
// agentID and returns its unlock.
func lockMainChat(userID, agentID string) func() {
	mu, _ := mainChatLocks.LoadOrStore(mainChatKey(userID, agentID), &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// accountInactive reports whether uid's account is gone or not approved.
// With no auth service wired there is no account to read: not inactive.
func accountInactive(ctx context.Context, uid string) bool {
	u, err := lookupWorkflowOwner(ctx, uid)
	if err != nil {
		return globalAuth != nil
	}
	return u == nil || !u.Approved
}

// openMainChatFor opens agent.ChatUser's main chat with agent as opening
// it from the Team roster does (createAgentChat), for a person who may
// chat with it (agentChatMember) and never has: a Team task to it needs a
// chat to run in. Anyone else gets the error they always got.
func openMainChatFor(ctx context.Context, agent teamlink.Peer) (session.Session, error) {
	noChat := fmt.Errorf("@%s has no chat with you yet — open it once from your Team roster", agent.Handle)
	if globalTeam == nil || globalMgr == nil {
		return session.Session{}, noChat
	}
	p, err := globalTeam.Get(ctx, agent.ID)
	if err == nil && agent.ChatUser == p.OwnerUserID {
		return openOwnerMainChat(ctx, p)
	}
	if err != nil || !agentChatMember(ctx, p, agent.ChatUser) || accountInactive(ctx, agent.ChatUser) {
		return session.Session{}, noChat
	}
	defer lockMainChat(agent.ChatUser, agent.ID)()
	// Another task may have opened it while this one waited.
	if s, ok := mainSessionOf(agent.ChatUser, agent.ID); ok {
		return s, nil
	}
	id, err := createAgentChat(ctx, agent.ChatUser, p, true, uuid.New().String(), session.OriginUI, agentChatSetup{
		target: func(projectID string) (string, string) { return userSessionTarget(ctx, agent.ChatUser, projectID) },
	})
	if err != nil {
		return session.Session{}, fmt.Errorf("@%s: open your chat with it: %w", agent.Handle, err)
	}
	s, ok := globalMgr.Registry().Session(id)
	if !ok {
		return session.Session{}, noChat
	}
	return s, nil
}

// needsYouSettle is how long after a turn's Done the pool is read for
// "Needs you": the next queued message, if any, has started by then.
const needsYouSettle = 1500 * time.Millisecond

// teamTurnGate lines up the team tasks each session answers, so a turn
// is known to be a task's and cancel_task stops only that one.
var teamTurnGate = teamlink.NewTurnGate(poolSessionBusy)

// poolSessionBusy reports whether sessionID runs a turn, is being spawned,
// holds messages for its next turn or waits for a pool slot: anything a
// team task's message would land behind.
func poolSessionBusy(sessionID string) bool {
	if globalPool == nil {
		return false
	}
	for _, e := range globalPool.ActiveSnapshot() {
		if e.SessionID == sessionID && (e.Lifecycle == "working" || e.Lifecycle == "spawning" || e.Queued > 0) {
			return true
		}
	}
	for _, q := range globalPool.QueueSnapshot() {
		if q.SessionID == sessionID {
			return true
		}
	}
	return false
}

// poolTargetWait is teamlink.Hub.WaitOf over the pool: what the
// teammate's chat ("" = its main chat) waits on.
func poolTargetWait(to teamlink.Peer, chat string) teamlink.TargetWait {
	if globalPool == nil {
		return teamlink.TargetWait{}
	}
	if chat == "" {
		chat = poolTurns{}.MainSession(context.Background(), to)
	}
	if chat == "" {
		return teamlink.TargetWait{}
	}
	w := globalPool.WaitOf(chat)
	return teamlink.TargetWait{RestartAttempt: w.RestartAttempt, RestartMax: w.RestartMax, QueuePos: w.QueuePos}
}

// RunIn is Run in sessionID (teamlink.ChatOpener). A team task's turn
// waits until the session runs nothing else, so the turn it starts is
// its own (teamTurnGate).
func (poolTurns) RunIn(ctx context.Context, agent teamlink.Peer, sessionID, text string) (string, string, error) {
	// globalPool.Send creates any session it does not find: a chat that
	// is gone (deleted after CanTarget, or never existed) must fail, not
	// come back as a new empty one.
	if !globalPool.SessionExists(sessionID) {
		return sessionID, "", errChatNotFound(sessionID)
	}
	if s, ok := globalMgr.Registry().Session(sessionID); ok && s.Meta.AgentID == agent.ID {
		healChatProject(ctx, agent.ID, s)
	}
	release, err := teamTurnGate.Acquire(ctx, sessionID, teamlink.TaskIDFrom(ctx))
	if err != nil {
		return sessionID, "", err
	}
	defer release()
	// The task owns the turn now: what it was revised with meanwhile is
	// read with the brief, later revisions go into the turn.
	text = teamlink.TurnText(ctx, text)
	// Subscribe BEFORE sending, or a fast turn ends unseen.
	ch, unsub := NewDelegationStream(globalBcast).SubscribeSession(sessionID)
	defer unsub()
	start := time.Now()
	// WithoutCancel: the turn must outlive the call that carried it.
	if err := globalPool.Send(context.WithoutCancel(ctx), sessionID, "", sourceTeam, "user", text); err != nil {
		return sessionID, "", err
	}
	text, failed := collectTurnErr(ctx, ch, agent.Remote)
	// The task's turn is over: let go of the session now, not after the
	// reply is read, so a cancel arriving later never takes the next turn
	// (someone else's) for the task's.
	release()
	// A remote that timed out is not an empty answer: the asker learns the
	// reply will follow (settleLateReply forwards it when it does).
	if waited, ok := remote.IsTimeout(failed); ok && strings.TrimSpace(text) == "" {
		text = remote.PendingNotice(agent.Handle, waited)
	}
	if agent.Remote {
		if end := remoteTurnEnd(a2aremote.LoadState(globalLayout.SessionDir(sessionID)), start, text, failed); end != nil {
			return sessionID, "", end
		}
	} else if agent.StopAfterTask && !asksBack(text) {
		go releaseAfterTask(sessionID)
	}
	return sessionID, text, nil
}

// asksBack reports whether a teammate's reply asks the asker something
// ([input-required]): its answer comes into the same chat soon, so the
// process stays warm for it.
func asksBack(reply string) bool {
	reply, _ = teamlink.StripSilent(reply)
	return strings.HasPrefix(strings.TrimSpace(reply), teamlink.InputRequiredToken)
}

// releaseAfterTask stops the process of a chat that just answered a team
// task (Peer.StopAfterTask), instead of letting it idle out the idle
// timeout while it holds a pool slot and its memory. The turn's Done can
// reach the task a moment before the process is between turns, so it
// retries briefly; a process that took more work, or launched a
// background task, is left running (Pool.ReleaseDone). Swapped in tests.
var releaseAfterTask = func(sessionID string) {
	for range 40 {
		if globalPool == nil || !poolHasSession(sessionID) {
			return
		}
		if globalPool.ReleaseDone(sessionID, "team task answered") > 0 {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// remoteTurnEnd is how a remote agent's turn ends a team task when that
// is not plainly completed. An A2A remote that asks a question keeps its
// task open: the asker sees input_required and answers with the same
// task_id. One whose task this turn ended failed, rejected, canceled or
// auth_required ends the team task in that state with the remote's
// message; any other error of the turn ends it failed. A timeout is not
// an end: its reply follows (settleLateReply).
func remoteTurnEnd(st a2aremote.State, start time.Time, text, failed string) *teamlink.TurnEnd {
	if _, timedOut := remote.IsTimeout(failed); timedOut {
		failed = ""
	}
	// The state is the session's: only one this turn saved speaks for it,
	// or an earlier turn's question or end would come back.
	fresh := !st.UpdatedAt.Before(start)
	if fresh && st.InputRequired {
		return &teamlink.TurnEnd{State: a2a.TaskStateInputRequired, Text: text}
	}
	failed = a2aremote.CleanReason(failed)
	if state, ok := st.EndedState(); ok && fresh {
		reason := st.Reason
		if reason == "" {
			reason = failed
		}
		return &teamlink.TurnEnd{State: state, Text: reason}
	}
	if failed != "" {
		return &teamlink.TurnEnd{State: a2a.TaskStateFailed, Text: failed}
	}
	return nil
}

// StopTask cancels task id in sessionID (teamlink.TaskStopper): the
// session's turn is stopped only when it is that task's; a task still
// waiting for its turn just leaves the line.
//
// The pool stops a session, not a turn: when a message a person sent
// reached the session while the task's turn ran the turn is left running
// (TaskStopShared) rather than cutting that message off with it. The gate
// sees every message (NoteSessionMessage, the pool's OnSend) and knows a
// person's by its ctx (teamlink.WithPersonMessage, set where one enters).
// The gate alone decides, the same for every provider: an appending one
// (claude) writes the message straight into the running turn, a queuing
// one (codex, omp, opencode: RespawnQueue) holds it, and either way only a
// person's message spares the turn. A queued message nobody typed (a
// sub-agent's result, a teammate's reply) is stopped with the turn, as on
// claude. The kill runs with the session's new messages held back by the
// gate.
func (poolTurns) StopTask(_ context.Context, _ teamlink.Peer, sessionID string, id a2a.TaskID, by string) (teamlink.TaskStop, error) {
	return teamTurnGate.StopWith(sessionID, id, func() (teamlink.TaskStop, error) {
		if globalPool == nil {
			return teamlink.TaskStopRunning, nil
		}
		return teamlink.TaskStopRunning, globalPool.KillBy(sessionID, "", by, "team task canceled")
	})
}

// NoteSessionMessage is the pool's OnSend: it tells the team task gate a
// message is on its way into sessionID, so a cancel never stops the turn
// a person's message reached (TurnGate.NoteMessage). It blocks while a
// task's turn is being stopped in that session.
func NoteSessionMessage(ctx context.Context, sessionID, role string) (func(delivered bool), error) {
	// A person writing in the chat opens the fan-in barrier: what the
	// session's teammates replied so far is delivered now.
	if role == "user" && teamlink.IsPersonMessage(ctx) && globalTeamHub != nil {
		if h := globalTeamHub(); h != nil {
			go h.FlushSession(context.Background(), sessionID)
		}
	}
	return teamTurnGate.NoteMessage(ctx, sessionID, role)
}

// NewChat opens a chat of agent beside its main one, set up like it —
// same owner, project, preset, provider and model — but not main
// (teamlink.ChatOpener). A remote agent's chat keeps its own remote
// state, so a Slack remote starts a new thread there.
func (poolTurns) NewChat(ctx context.Context, agent teamlink.Peer) (string, error) {
	main, err := mainChatOf(ctx, agent)
	if err != nil {
		return "", err
	}
	id := uuid.New().String()
	projectID := main.Meta.ProjectID
	if pid := agentProjectOf(ctx, agent.ID); pid != "" {
		projectID = pid
	}
	if _, err := globalMgr.CreateSession(ctx, session.CreateOptions{
		ID:        id,
		ProjectID: projectID,
		Origin:    session.OriginUI,
		Preset:    main.Meta.Preset,
		UserID:    main.Meta.UserID,
		AgentID:   agent.ID,
	}); err != nil {
		return "", err
	}
	for _, a := range main.Agents {
		if a.Name != "main" {
			continue
		}
		if err := globalMgr.AddAgent(id, "main", a.Provider); err != nil {
			return "", err
		}
		if a.ModelID != "" {
			if err := session.SetModelID(globalLayout, id, "main", a.ModelID); err != nil {
				log.Ctx(ctx).Warn().Msgf("team new chat set model id: %s", err.Error())
			}
		}
	}
	// Titled like a fresh main chat, so it reads as the agent's in every
	// list — not with the main chat's current title, which the agent may
	// have set after a case and would make the new chat look like that one.
	if sess, ok := globalMgr.Registry().Session(id); ok {
		sess.Meta.Label = agentChatLabel(projectID, agent.Handle)
		sess.Meta.TitleCustom = true
		if err := session.SaveMeta(globalLayout, id, sess.Meta); err == nil {
			_ = globalMgr.RefreshSession(id)
		}
	}
	return id, nil
}

// LinkedChat is the chat of agent paired with callerSession
// (teamlink.ChatLinker): one of agent's chats for its chat user whose
// LinkedFromSession is callerSession, else the chat callerSession was
// itself opened for when that is one of agent's — a reply back to the
// asker lands in the conversation that asked.
func (poolTurns) LinkedChat(_ context.Context, agent teamlink.Peer, callerSession string) string {
	if callerSession == "" {
		return ""
	}
	chats := agentSessions(chatUserOf(agent), agent.ID)
	for _, s := range chats {
		if s.Meta.LinkedFromSession == callerSession {
			return s.ID
		}
	}
	if caller, ok := globalMgr.Registry().Session(callerSession); ok && caller.Meta.LinkedFromSession != "" {
		for _, s := range chats {
			if s.ID == caller.Meta.LinkedFromSession {
				return s.ID
			}
		}
	}
	return ""
}

// Link pairs chat with callerSession on chat's meta, so it survives a
// restart, after unpairing any other chat of agent paired with it
// (teamlink.ChatLinker).
func (poolTurns) Link(_ context.Context, agent teamlink.Peer, chat, callerSession string) error {
	for _, s := range agentSessions(chatUserOf(agent), agent.ID) {
		want := s.ID == chat
		if want == (s.Meta.LinkedFromSession == callerSession) {
			continue
		}
		// Re-read from disk: the registry copy can lag a write the chat's
		// own turn just made (title, pending input), which a save of it
		// would undo.
		fresh, err := session.Load(globalLayout, s.ID)
		if err != nil {
			return err
		}
		if want {
			fresh.Meta.LinkedFromSession = callerSession
		} else {
			fresh.Meta.LinkedFromSession = ""
		}
		if err := session.SaveMeta(globalLayout, s.ID, fresh.Meta); err != nil {
			return err
		}
		_ = globalMgr.RefreshSession(s.ID)
		if want {
			// Both sides of a Team pairing know the other (sessionlink):
			// the asker sees the chat it messaged, not only the reverse.
			if err := sessionlink.LinkTeam(globalLayout, callerSession, s.ID); err == nil {
				_ = globalMgr.RefreshSession(s.ID)
				_ = globalMgr.RefreshSession(callerSession)
			}
		}
	}
	return nil
}

// errChatNotFound is CanTarget's answer for a chat= that names no
// session: a message never opens one.
func errChatNotFound(id string) error {
	return fmt.Errorf("session %s not found — pass a session_id that exists", id)
}

// errNotTicketOwner refuses a chat= naming a Slack thread session of the
// asking chat's ticket that is not the ticket's owner_session: a Team turn
// there is posted in that thread, which may be the one the client reads.
func errNotTicketOwner(chat, ticketID string) error {
	return fmt.Errorf("%w: session %s is a Slack thread of ticket %s but not its %s — through a ticket only the owner session can be messaged", teamlink.ErrUnknownChat, chat, ticketID, ticket.OwnerSessionField)
}

// CanTarget admits chat — a session that is not one of agent's own chats
// — as a message's chat= (teamlink.SessionTargeter): it must exist, be a
// top-level session that is no group backing or ticket room, belong to
// agent (teamAgentOfSession), and be agent's chat user's, or in the same
// ticket of chat's project as callerSession (ticket = true). Through the
// ticket a Slack thread session is admitted only as the ticket's
// owner_session, never by falling back to the chat user path. An agent
// on agent's ReachAllow list, asking from its own session, reaches any
// such session, whoever it runs as.
func (poolTurns) CanTarget(ctx context.Context, agent teamlink.Peer, callerSession, chat string) (bool, error) {
	if storage.ValidateSessionID(chat) != nil {
		return false, errChatNotFound(chat)
	}
	s, err := session.Load(globalLayout, chat)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, errChatNotFound(chat)
		}
		return false, teamlink.ErrUnknownChat
	}
	m := s.Meta
	if m.ParentSessionID != "" || m.GroupSessionID != "" || m.TicketRoom != nil || m.AgentGroup != nil || teamAgentOfSession(ctx, chat) != agent.ID {
		return false, teamlink.ErrUnknownChat
	}
	if callerSession != "" && slices.Contains(agent.ReachAllow, teamAgentOfSession(ctx, callerSession)) {
		return false, nil
	}
	if callerSession != "" && m.ProjectID != "" {
		if tk, ok := ticket.FindBySession(globalLayout, m.ProjectID, chat); ok {
			if mine, ok := ticket.FindBySession(globalLayout, m.ProjectID, callerSession); ok && mine.ID == tk.ID {
				if isSlackThreadSession(m) && strings.TrimSpace(tk.Fields[ticket.OwnerSessionField]) != chat {
					return false, errNotTicketOwner(chat, tk.ID)
				}
				return true, nil
			}
		}
	}
	if m.UserID != "" && m.UserID == chatUserOf(agent) {
		return false, nil
	}
	return false, teamlink.ErrUnknownChat
}

// AskedBy reports whether chat sent callerSession a team message, from
// the sessions' pairing (teamlink.AskerChecker).
func (poolTurns) AskedBy(callerSession, chat string) bool {
	self, err := session.Load(globalLayout, callerSession)
	if err != nil {
		return false
	}
	peer, err := session.Load(globalLayout, chat)
	if err != nil {
		return false
	}
	return sessionlink.AskedBy(self, peer)
}

// isSlackThreadSession is whether a turn in the session m describes is
// posted in a Slack thread.
func isSlackThreadSession(m session.Meta) bool {
	return m.Origin == session.OriginSlack || (m.ChannelRef != nil && m.ChannelRef.Channel == "slack")
}

// SessionLabel names sessionID to an agent a message from it reaches
// (teamlink.SessionLabeler): its id, plus its Slack thread when the
// session answers in one.
func (poolTurns) SessionLabel(_ context.Context, sessionID string) string {
	label := "session " + sessionID
	if globalMgr == nil {
		return label
	}
	if s, ok := globalMgr.Registry().Session(sessionID); ok {
		if r := s.Meta.ChannelRef; r != nil && r.Channel == "slack" {
			if link := slackThreadLink(slackremote.State{Channel: r.ChatID, ThreadTS: r.ThreadID}); link != "" {
				label += ", Slack thread " + link
			}
		}
	}
	return label
}

// Chats is agent's chats for its chat user, newest first
// (teamlink.ChatLister): only that user's own sessions, so another
// person's chat with a shared agent never shows, whatever the share's
// history toggle says. A Slack remote's chat carries its thread link.
func (poolTurns) Chats(_ context.Context, agent teamlink.Peer) []teamlink.ChatInfo {
	user := chatUserOf(agent)
	var out []teamlink.ChatInfo
	for _, s := range agentSessions(user, agent.ID) {
		c := teamlink.ChatInfo{
			SessionID: s.ID, Title: s.Meta.Label, LastActive: s.Meta.LastActive, Main: s.Meta.AgentMain,
			UserID: s.Meta.UserID, LinkedFrom: s.Meta.LinkedFromSession,
		}
		if agent.Remote {
			c.SlackThread = slackThreadLink(slackremote.LoadState(globalLayout.SessionDir(s.ID)))
		}
		out = append(out, c)
	}
	return out
}

// PairedWith is every Team chat paired with callerSession, in one pass
// over the registry (teamlink.PairedLister): a spawn's "This session"
// block and list_agents cost one scan, not one per teammate.
func (poolTurns) PairedWith(_ context.Context, callerSession string) []teamlink.ChatInfo {
	if callerSession == "" {
		return nil
	}
	var out []teamlink.ChatInfo
	for _, s := range globalMgr.Registry().Sessions() {
		if s.Meta.LinkedFromSession != callerSession || s.Meta.AgentID == "" || s.Meta.GroupSessionID != "" {
			continue
		}
		out = append(out, teamlink.ChatInfo{
			SessionID: s.ID, Title: s.Meta.Label, LastActive: s.Meta.LastActive, Main: s.Meta.AgentMain,
			UserID: s.Meta.UserID, LinkedFrom: s.Meta.LinkedFromSession, AgentID: s.Meta.AgentID,
			// Only paired chats get here, so the state read stays rare; a
			// chat that is not a Slack remote has no state file.
			SlackThread: slackThreadLink(slackremote.LoadState(globalLayout.SessionDir(s.ID))),
		})
	}
	return out
}

// slackThreadLink is a link to st's Slack thread, "" for none. The
// slack.com/archives form redirects to the workspace, so no API call.
func slackThreadLink(st slackremote.State) string {
	if st.Channel == "" || st.ThreadTS == "" {
		return ""
	}
	return "https://slack.com/archives/" + st.Channel + "/p" + strings.ReplaceAll(st.ThreadTS, ".", "")
}

// TeamLinkedChats is, for the Team agent session sessionID belongs to, the
// chat paired with it at each teammate the session's person can reach
// (teamlink.Hub.LinkedChats); nil outside the Team or with none.
func TeamLinkedChats(ctx context.Context, sessionID string) []teamlink.TeamChat {
	if globalTeamHub == nil || globalTeam == nil || sessionID == "" {
		return nil
	}
	h := globalTeamHub()
	id := teamAgentOfSession(ctx, sessionID)
	if h == nil || id == "" {
		return nil
	}
	out, _ := h.LinkedChats(ctx, id, sessionID, sessionUserOf(sessionID))
	return out
}

// TeamLinkedChatsPrompt is TeamLinkedChats as "This session" lines, ""
// for none.
func TeamLinkedChatsPrompt(sessionID string) string {
	return teamlink.FormatLinkedChats(TeamLinkedChats(context.Background(), sessionID))
}

// SessionUserOf is the wick user of sessionID, "" when unknown.
func SessionUserOf(sessionID string) string { return sessionUserOf(sessionID) }

// MainSession is the session a turn of agent runs in (SessionLocator).
func (poolTurns) MainSession(_ context.Context, agent teamlink.Peer) string {
	if s, ok := mainSessionOf(chatUserOf(agent), agent.ID); ok {
		return s.ID
	}
	return ""
}

// Held reports whether a person took sessionID over (teamlink.HoldChecker):
// its Meta.TeamHold, from the registry, else from disk.
func (poolTurns) Held(_ context.Context, sessionID string) bool {
	if globalMgr != nil {
		if s, ok := globalMgr.Registry().Session(sessionID); ok {
			return s.Meta.TeamHold
		}
	}
	if globalLayout.BaseDir == "" || storage.ValidateSessionID(sessionID) != nil {
		return false
	}
	s, err := session.Load(globalLayout, sessionID)
	return err == nil && s.Meta.TeamHold
}

// SetTeamHold switches sessionID's take over (Meta.TeamHold) on or off,
// for the team connector's takeover op. Re-read from disk so the save
// does not undo a write the session's own turn just made.
func SetTeamHold(_ context.Context, sessionID string, on bool) error {
	if globalLayout.BaseDir == "" {
		return errors.New("sessions are not configured on this server")
	}
	if storage.ValidateSessionID(sessionID) != nil {
		return errChatNotFound(sessionID)
	}
	fresh, err := session.Load(globalLayout, sessionID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errChatNotFound(sessionID)
		}
		return err
	}
	if fresh.Meta.TeamHold == on {
		return nil
	}
	fresh.Meta.TeamHold = on
	if err := session.SaveMeta(globalLayout, sessionID, fresh.Meta); err != nil {
		return err
	}
	if globalMgr != nil {
		_ = globalMgr.RefreshSession(sessionID)
	}
	return nil
}

// chatUserOf is whose main chat with agent a turn runs in: a share
// recipient's own, else the owner's.
func chatUserOf(agent teamlink.Peer) string {
	if agent.ChatUser != "" {
		return agent.ChatUser
	}
	return agent.OwnerID
}

// collectTurn joins the text of one turn, up to its Done.
func collectTurn(ctx context.Context, ch <-chan delegation.StreamEvent) string {
	text, _ := collectTurnErr(ctx, ch, false)
	return text
}

// collectTurnErr is collectTurn plus the turn's error. With remoteTurn
// (any remote agent: A2A, Slack, plugin) the first error ends the turn,
// since the remote runner sends nothing after it; a remote timeout does
// so in any session. Any other error is returned with the text at Done.
//
// The text is the turn's answer: what was written after its last tool
// call, like a provider's own final result. Narration between tool calls
// ("querying…", "adjusting…") stays in the agent's own chat. A tool call
// with no text after it (a closing todo update) keeps the text before it.
func collectTurnErr(ctx context.Context, ch <-chan delegation.StreamEvent, remoteTurn bool) (string, string) {
	var b strings.Builder
	afterTool := false
	failed := ""
	for {
		select {
		case <-ctx.Done():
			return b.String(), failed
		case ev, ok := <-ch:
			if !ok {
				return b.String(), failed
			}
			switch ev.Type {
			case event.Error:
				if _, timedOut := remote.IsTimeout(ev.Text); timedOut || remoteTurn {
					return b.String(), ev.Text
				}
				failed = ev.Text
			case event.ToolUse:
				afterTool = true
			case event.TextDelta:
				// The CLI's own notice (its limit line) is not the reply,
				// whichever side of a failover Warning it arrives on.
				if ev.Synthetic {
					continue
				}
				if afterTool && strings.TrimSpace(ev.Text) != "" {
					b.Reset()
					afterTool = false
				}
				b.WriteString(ev.Text)
			case event.TextReplace:
				b.Reset()
				b.WriteString(ev.Text)
			case event.Warning:
				// A failover took the turn: what came so far is the
				// failed provider's (its limit line), not the reply.
				if ev.FailedOver {
					b.Reset()
				}
			case event.Done:
				// The process died and is being restarted with the turn
				// (a crash restart, an idle-kill retry): its answer is
				// still coming on this stream.
				if exited, restarting := delegation.ParseExitDone(ev.Raw); exited && restarting {
					b.Reset()
					continue
				}
				// Its retries are spent: the task fails with the reason.
				if why := delegation.ExitDoneReason(ev.Raw); why != "" {
					return b.String(), "Agent " + why
				}
				return b.String(), failed
			}
		}
	}
}

type teamNotifier struct {
	deliver func(ctx context.Context, sessionID, text string) error
}

func (n teamNotifier) Deliver(ctx context.Context, sessionID, text string) error {
	if n.deliver == nil {
		return nil
	}
	return n.deliver(ctx, sessionID, text)
}

// SessionGone reports whether sessionID no longer exists
// (teamlink.SessionChecker): the Hub does not wake a deleted session,
// which the pool would create again, empty; the task store keeps the
// result.
func (teamNotifier) SessionGone(sessionID string) bool {
	if globalMgr == nil {
		return false
	}
	_, ok := globalMgr.Registry().Session(sessionID)
	return !ok
}

// Audit logs one mention_handoff per side, records it in that thread as
// a kind:"mention_handoff" system turn and pushes the same turn to open
// viewers as a mention_handoff SSE event, so the row shows without a
// reload. A task is audited twice (working, then its final state); the
// front-end folds the turns of one task_id into one row.
func (teamNotifier) Audit(_ context.Context, sessionID string, h teamlink.Handoff) {
	log.Info().Str("event", "mention_handoff").Str("session", sessionID).
		Str("from", h.From).Str("to", h.To).Str("context_id", h.ContextID).
		Str("task_id", h.TaskID).Str("state", string(h.State)).Msg("team: handoff")
	recordSystemTurn(globalLayout, globalBcast, sessionID, handoffTurn(h, time.Now()))
}

// Refused records a message the Hub would not send in the caller's
// thread: hop_limit when the exchange's budget ran out, mention_refused
// when an @mention named nobody who takes one.
func (teamNotifier) Refused(_ context.Context, r teamlink.Refusal) {
	recordSystemTurn(globalLayout, globalBcast, r.Session, refusalTurn(r, time.Now()))
}

// refusalTurn is r as a conversation system turn.
func refusalTurn(r teamlink.Refusal, now time.Time) store.ConversationTurn {
	extras := map[string]string{"from": r.From, "to": r.To}
	if r.Err != nil {
		extras["reason"] = r.Err.Error()
	}
	if r.HopLimit {
		extras["context_id"] = r.ContextID
		limit := r.MaxTurns
		if limit <= 0 {
			limit = teamlink.MaxContextTurns
		}
		return hopLimitTurn(extras, limit, now)
	}
	if errors.Is(r.Err, teamlink.ErrRemoteOwnerOnly) {
		return systemTurn(store.KindMentionRefused, fmt.Sprintf("@%s takes messages from its owner only — switch its Settings › Mention to \"Any of my agents\" to let agents reach it", r.To), extras, now)
	}
	return systemTurn(store.KindMentionRefused, fmt.Sprintf("@%s doesn't take mentions", r.To), extras, now)
}

// hopLimitTurn is the hop_limit event for a budget of limit turns.
func hopLimitTurn(extras map[string]string, limit int, now time.Time) store.ConversationTurn {
	extras["max_turns"] = fmt.Sprintf("%d", limit)
	return systemTurn(store.KindHopLimit, fmt.Sprintf("Agent-to-agent limit of %d turns reached — reply to continue", limit), extras, now)
}

// decodeIDList reads a JSON array of ids; a malformed value reads as none.
func decodeIDList(raw string) []string {
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

// encodeIDList is ids as a JSON array, "[]" for none.
func encodeIDList(ids []string) string {
	if len(ids) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

// handoffTurn is h as a conversation system turn.
func handoffTurn(h teamlink.Handoff, now time.Time) store.ConversationTurn {
	extras := map[string]string{
		"from": h.From, "to": h.To, "to_agent_id": h.ToID, "state": string(h.State),
		"task_id": h.TaskID, "context_id": h.ContextID,
	}
	// Where to hand a late reply, read back after a restart (lateCaller).
	if h.FromSession != "" {
		extras["from_session"] = h.FromSession
	}
	// A person's own task: its late reply is never forwarded into the
	// asking chat as a prompt (lateCaller).
	if h.Origin != "" {
		extras["origin"] = h.Origin
	}
	return systemTurn(store.KindMentionHandoff, fmt.Sprintf("@%s → @%s · %s", h.From, h.To, h.State), extras, now)
}

// turnProgress is the part of the Hub a turn's activity feeds.
type turnProgress interface {
	TurnText(sessionID, delta string)
	TurnTool(sessionID, tool string)
}

// teamTurnActivity folds one streamed event of sessionID into the live
// progress of the task its turn answers, if any (teamlink progress.go).
func teamTurnActivity(hub turnProgress, sessionID string, ev event.AgentEvent) {
	switch ev.Type {
	case event.TextDelta:
		hub.TurnText(sessionID, ev.Text)
	case event.ToolUse:
		hub.TurnTool(sessionID, team.ActionLabel(ev.ToolName, ev.ToolInput))
	}
}

// evTeamTask is the SSE event carrying one team task this session sent,
// as GET /api/sessions/{id}/team-tasks lists it, after it changed.
const evTeamTask = "team_task"

// publishTeamTask pushes v to sessionID's live viewers as a team_task
// event.
func publishTeamTask(b *Broadcaster, sessionID string, v teamlink.TaskView) {
	if b == nil || sessionID == "" {
		return
	}
	body, err := json.Marshal(v)
	if err != nil {
		return
	}
	b.PublishRaw(sessionID, "", evTeamTask, string(body))
}

// publishHandoff pushes turn to sessionID's live viewers.
func publishHandoff(b *Broadcaster, sessionID string, turn store.ConversationTurn) {
	publishSystemTurnEvent(b, sessionID, turn)
}

// appendHandoff writes turn into sessionID's conversation.
func appendHandoff(layout agentconfig.Layout, sessionID string, turn store.ConversationTurn) error {
	if layout.BaseDir == "" || sessionID == "" {
		return nil
	}
	return storage.AppendJSONL(layout.SessionConversation(sessionID), "wick-conv-v1", sessionID, turn)
}

// TeamMentionRouter adapts the Hub to delegation.TeamRouter: an @handle
// line naming a teammate is sent over the same client team_message uses,
// without waiting.
type TeamMentionRouter struct{ Hub func() *teamlink.Hub }

// TeamHandles is every handle a mention in sessionID may reach: the
// agent's teammates and those shared with its owner, or — in a chat
// with an agent shared with the session's user — that user's own agents
// and those shared with them (teamlink.Hub.MentionTargets).
func (r TeamMentionRouter) TeamHandles(ctx context.Context, sessionID string) []string {
	return r.TeamHandlesFor(ctx, sessionID, true)
}

// teamMentionCaller is the agent a mention line in sessionID speaks as:
// an agent's own line speaks as the agent it messages as (team_message,
// teamAgentOfSession); a person's line only in a session that is the
// agent's (TeamAgentOf) — in an unstamped Slack thread of the agent's
// project, anyone typing @handle must not set the owner's agents to work.
func teamMentionCaller(ctx context.Context, sessionID string, human bool) string {
	if human {
		return TeamAgentOf(ctx, sessionID)
	}
	return teamAgentOfSession(ctx, sessionID)
}

// NotifyHeldReply records a Slack reply held at its Done (KindReplyHeld)
// and tells the held_reply_notify handle, when set, so a person or an
// agent decides whether it goes out. Best effort: the record stays even
// when the message cannot be sent.
func NotifyHeldReply(sessionID, text string) {
	EmitSystemEvent(sessionID, store.KindReplyHeld, text, nil)
	notifyHeldReplyHandle(sessionID, "A Slack reply was held, not posted: the turn was not started by a person in the thread and ended with [silent] after this text.\n"+
		"session_id: "+sessionID+"\n\n"+text)
}

// NotifyEmptyReply tells the held_reply_notify handle, when set, that a
// person's Slack turn closed on [silent], got its one follow-up and still
// answered nothing, so the thread only got the empty-reply line.
func NotifyEmptyReply(sessionID, why string) {
	notifyHeldReplyHandle(sessionID, "A person mentioned an agent in a Slack thread and got no answer: the turn closed on [silent], "+
		"was asked once more to answer, and stayed empty ("+why+"). The thread got the empty-reply line; someone should follow up.\n"+
		"session_id: "+sessionID)
}

// notifyHeldReplyHandle sends body to the held_reply_notify handle, best
// effort.
func notifyHeldReplyHandle(sessionID, body string) {
	if globalConfigs == nil || globalTeamHub == nil || InTicketRoom(sessionID) {
		return
	}
	to := strings.TrimSpace(globalConfigs.GetOwned("agents", "held_reply_notify"))
	h := globalTeamHub()
	if to == "" || h == nil {
		return
	}
	if !strings.HasPrefix(to, "@") {
		to = "@" + to
	}
	ctx := context.Background()
	if _, err := h.Send(ctx, teamlink.SendInput{
		CallerSession: sessionID, CallerAgentID: teamAgentOfSession(ctx, sessionID),
		SessionUser: sessionUserOf(sessionID),
		To:          to, Text: body, Wait: -1, Group: teamlink.GroupNone,
	}); err != nil {
		log.Warn().Err(err).Str("session", sessionID).Str("to", to).Msg("held/empty reply: notify failed")
	}
}

// TeamHandlesFor is TeamHandles for a person's line (human) or the
// agent's own (delegation.TeamHumanRouter).
func (r TeamMentionRouter) TeamHandlesFor(ctx context.Context, sessionID string, human bool) []string {
	if InTicketRoom(sessionID) {
		return nil
	}
	h, id := r.Hub(), teamMentionCaller(ctx, sessionID, human)
	if h == nil || id == "" {
		return nil
	}
	peers, err := h.MentionTargets(ctx, id, sessionUserOf(sessionID))
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(peers))
	for _, p := range peers {
		out = append(out, p.Handle)
	}
	return out
}

func (r TeamMentionRouter) SendTeam(ctx context.Context, sessionID, handle, body string, human bool) error {
	if InTicketRoom(sessionID) {
		return team.ErrInTicketRoom
	}
	h := r.Hub()
	if h == nil {
		return nil
	}
	_, err := h.Send(context.WithoutCancel(ctx), teamlink.SendInput{
		CallerSession: sessionID, CallerAgentID: teamMentionCaller(ctx, sessionID, human),
		SessionUser: sessionUserOf(sessionID),
		To:          handle, Text: body, Wait: -1, Mention: true, Human: human,
	})
	return err
}

// InTicketRoom reports whether sessionID answers in a ticket room, the
// room itself included (team.InTicketRoom): the guard for every path that
// would set another agent to work on that session's behalf.
func InTicketRoom(sessionID string) bool {
	return globalLayout.BaseDir != "" && team.InTicketRoom(globalLayout, sessionID)
}

// sessionUserOf is the wick user of sessionID, "" when unknown.
func sessionUserOf(sessionID string) string {
	if globalMgr == nil {
		return ""
	}
	if sess, ok := globalMgr.Registry().Session(sessionID); ok {
		return sess.Meta.UserID
	}
	return ""
}
