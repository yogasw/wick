<script lang="ts">
  import { onMount, onDestroy, tick, untrack } from "svelte";
  import type { ReplyTarget } from "../replyTo.js";
  import { attachThreadScroll, type ThreadScroll } from "../threadStick.js";
  import { createTurnJump, type BackTarget, type TurnWindow } from "../turnJump.js";
  import { railRefreshTargets, type RefreshableRailTab } from "../railRefresh.js";
  import { get } from "svelte/store";
  import { Effect, Either } from "effect";
  import { WickClientLayer, listAgentProfiles } from "@wick-fe/common-api";
  import { toastError, toastOk, toastWarn, pushToast, dismissToast } from "@wick-fe/common-stores";
  import { Button, ConfirmDialog, Composer, Modal, effortClampMessage, effortPickerConfig, type EffortInfo } from "@wick-fe/common-ui";
  import { seedUsage, glanceFromWire, projectRunOut, runOutLookback, type UsageGlance } from "@wick-fe/common-ui/usage";
  import { NOTIFY_KEY } from "../notify-pref.js";

  import { createThreadStore, isLocalTurnId, TURN_SETTLE_MS } from "../stores/thread.js";
  import { remoteProgress } from "../remoteAgent.js";
  import { noAccessError } from "../agentSharing.js";
  import type { ThreadMeta, LifecycleState } from "../stores/thread.js";
  import { connectSession } from "../stores/sse.js";
  import type { SSEStatus } from "../types/agents.js";
  import { currentAsk, showAsk, hideAsk } from "../stores/asks.js";
  import { currentDetail, showDetail, hideDetail } from "../stores/detail.js";
  import DetailModal from "./DetailModal.svelte";
  import { currentApproval, showApproval, hideApproval, isExpiredApprovalError } from "../stores/approvals.js";
  import { notify } from "../notify.js";
  import { push } from "../router.js";
  import { composerPlaceholder, hiddenTabNote, providerSwitchBody, providerSwitchWarns, type AgentMode, type RailTab } from "../agentMode.js";
  import { bareToolName } from "../todoGroups.js";
  import { readScmWidth, writeScmWidth, clampScmWidth, RAIL_GUTTER_PX } from "../scmWidth.js";
  import { isValidFileName } from "../fileName.js";

  import { getConversation, getSessionMeta, deleteSession, getTurnTrace, getTurnEvent, getTurnBlob, cancelRun, sendPostback, decideApprovalCard } from "../api/sessions.js";
  import { lockCard } from "../actionCard.js";
  import { APIError } from "@wick-fe/common-api";
  import { getProviderOptions, getProviderOptionModels, getProjectOptions, switchProvider, moveProject, getSessionEffort, setSessionEffort } from "../api/options.js";
  import { getAsks, answerAsk } from "../api/asks.js";
  import { getTodos, type TodoList } from "../api/todos.js";
  import { getApprovals, sendApprovalDecision, revokeApproval } from "../api/approvals.js";
  import { sendMessage } from "../api/messages.js";
  import { listFiles, searchTree, searchMentionPaths, readFile, saveFile, createFile, deleteFile, downloadURL, makeTraceFiles } from "../api/files.js";
  import { listComposerCommands, type ComposerApiCommand } from "../api/composer.js";
  import {
    getComposerUsage, normalizeComposerUsage, refreshComposerUsage, normalizeUsageRefresh,
    type ComposerUsage,
  } from "../api/usage.js";
  import { parseWaitState, waitNote, type WaitState } from "../waitState.js";
  import { getProcesses, killProcess, dequeueProcess, liveProcesses as filterLiveProcesses } from "../api/processes.js";
  import {
    getSubAgentPanel,
    interruptSubAgent,
    interruptAllSubAgents,
    continueSubAgent,
    liveSubAgents,
    getMessages,
    bumpHops,
  } from "../api/subagents.js";
  import { isSubAgentWorking } from "../lifecycleCls.js";
  import SubAgentPanel from "./SubAgentPanel.svelte";
  import TaskTray from "./team/TaskTray.svelte";
  import TasksPanel from "./team/TasksPanel.svelte";
  import { viewerName } from "../viewer.js";
  import RailTasksIcon from "./team/RailTasksIcon.svelte";
  import RailTasksTip from "./team/RailTasksTip.svelte";
  import { setTeamTasksCtx } from "../teamTasksContext.js";
  import { tasksByTurn, liveTurnTasks, heldForLiveTurn, taskRailBadge } from "../delegations.js";
  import { isReconnect, parseTeamTaskEvent, patchTeamTask, teamTaskPollMs } from "../teamTaskLive.js";
  import { workingTeammates, waitingTrayLine, stopDialog, threadTyping } from "../teammatesBusy.js";
  import TeamQueueStrip from "./TeamQueueStrip.svelte";
  import { answerTeamTask, cancelTeamTask, cancelWorkingTeamTasks, summarizeTeamTasks, getTeamTasksView, getReassignTargets, getTeamTaskThread, messageTeamTask, reassignTeamTask, retryTeamTask } from "../api/subagents.js";
  import SubAgentModal from "./SubAgentModal.svelte";
  import type { AgentMessageItem, IncidentSummary, SubAgentItem, TeamTaskItem } from "../types/agents.js";
  import {
    listWorkspace, addWorkspace, saveWorkspaceConfig, testWorkspace,
    duplicateWorkspace, renameWorkspace, removeWorkspace, setWorkspaceExpiry,
  } from "../api/workspace.js";
  import { listSchedules, createSchedule, cancelSchedule, pauseSchedule, resumeSchedule, rescheduleSchedule, runScheduleNow, testWatchSteps } from "../api/schedules.js";
  import { listNotes } from "../api/tickets.js";
  import type { NotesResponse } from "../types/agents.js";
  import TicketPanel from "./TicketPanel.svelte";
  import { ticketJumpFor } from "../teamTicketLinks.js";
  import NotesRail from "./NotesRail.svelte";
  import RailMore from "./RailMore.svelte";
  import { getRailPrefs, saveRailPrefs } from "../api/tickets.js";
  import {
    emptyRailPrefs,
    moveInOrder,
    orderTabs,
    parseRailPrefs,
    railPrefsFromPage,
    railTabName,
    reorderTo,
    resolveHidden,
    toggleHidden,
    splitRail,
    fitStrip,
    RAIL_FILL,
    RAIL_TAB_FALLBACK_H,
    RAIL_ICON_TAB_FALLBACK_H,
    RAIL_TIP_CLASS,
    type RailPrefs,
  } from "../railPrefs.js";
  import BrowserPanel from "./BrowserPanel.svelte";
  import { listInstances as listBrowserInstances } from "../api/browser.js";

  import ConversationHeader from "./ConversationHeader.svelte";
  import ConversationThread from "./ConversationThread.svelte";
  import { bareSlashCommand } from "../slashCommand.js";
  import { JsonTree } from "@wick-fe/common-ui";
  import { FileBrowser } from "@wick-fe/common-ui";
  import FileViewerModal from "./FileViewerModal.svelte";
  import SwitchModal from "./SwitchModal.svelte";
  import OverridePopover from "./OverridePopover.svelte";
  import UsagePopover from "./UsagePopover.svelte";
  import ContextPopover from "./ContextPopover.svelte";
  import { fetchSessionContext, type SessionContext } from "../api/context.js";
  import { getSessionOverrides, setSessionOverride } from "../api/overrides.js";
  import type { ConfigField, ComposerMentionAgent } from "@wick-fe/common-ui";
  import { AgentAvatar } from "@wick-fe/common-avatar";
  import { cancelRemoteQueued, getSessionOptions, listAgentRoster, recheckRemote, runApi, type SessionOptions } from "../api/team.js";
  import SessionFieldChips from "./SessionFieldChips.svelte";
  import ListenModeButton from "./ListenModeButton.svelte";
  import { recheckToast } from "../remoteRecheck.js";
  import { teamMentionAgents, type TeamPeer } from "../teamMention.js";
  import { readRosterCache, teamAgentsByHandle as teamAgentsOf } from "../rosterCache.js";
  import { sessionAgents } from "../ticketSession.js";
  import SessionPanel from "./SessionPanel.svelte";
  import GroupPickerDialog from "./GroupPickerDialog.svelte";
  import { navigate as navigateAgents } from "../agentsRouter.js";
  import { setFileContext, setWidgetPolicy } from "../richRender.js";
  import ProcessPanel from "./ProcessPanel.svelte";
  import WorkspacePanel from "./WorkspacePanel.svelte";
  import SchedulePanel from "./SchedulePanel.svelte";
  import TodoPanel from "./TodoPanel.svelte";
  import AskUserModal from "./AskUserModal.svelte";
  import ApprovalsModal from "./ApprovalsModal.svelte";
  import ApprovedPanel from "./ApprovedPanel.svelte";
  import type { ActiveView } from "./ConversationHeader.svelte";

  import type {
    ConversationTurn, LiveTurn, TypingState,
    SessionFileEntry, AskAnswer, ApprovalDecision,
    ApprovedItem, ComposerCommand,
    WsInstance, WsBase, WsTombstone, ProcessInfo, FileContent,
    ProviderOption, ProjectOption, Schedule,
  } from "../types/agents.js";

  type Props = {
    base: string;
    sessionId: string;
    /* Set when the Agents app hosts this view (/team). Unset = the normal
       /sessions page, whose behaviour this must not change. */
    agentMode?: AgentMode;
    /* Host-owned rail button (Team header): each increment toggles the
       rail, reopening the last tab or else the first one shown. */
    railToggle?: number;
    /* Told whenever the rail opens or closes, so the host button can
       show its pressed state. */
    onRailChange?: (open: boolean) => void;
  };

  /* Another person's chat of a shared agent (meta.read_only): the
     server refuses changes, so the composer is off too. Per chat: both
     hosts key this view on the session id, so a new chat starts at false. */
  let readOnly = $state(false);
  let { base, sessionId, agentMode, railToggle = 0, onRailChange }: Props = $props();
  // Trace chips stat the files a tool call named; cached per session.
  const traceFiles = $derived(makeTraceFiles(base, sessionId));

  /* ── thread store ──────────────────────────────────────────────── */
  const thread = createThreadStore();
  let turns = $state<ConversationTurn[]>([]);
  let live = $state<LiveTurn | null>(null);
  let typing = $state<TypingState>({ active: false });
  let agentLifecycle = $state<LifecycleState>({ state: "", pid: 0, substate: "", at: 0 });
  let threadMeta = $state<ThreadMeta>({});

  let cards = $state<Record<string, import("../types/agents.js").CardState>>({});
  const unsubTurns = thread.turns.subscribe((v) => { turns = v; });
  const unsubCards = thread.cards.subscribe((v) => { cards = v; });
  const unsubLive = thread.live.subscribe((v) => { live = v; });
  const unsubTyping = thread.typing.subscribe((v) => { typing = v; });
  /* Report turn start/end to an agent-mode host, edges only. Starts at
     false so mounting an idle chat reports nothing. */
  let turnActive = false;
  $effect(() => {
    const active = typing.active;
    if (active === turnActive) return;
    turnActive = active;
    untrack(() => agentMode?.onTurnChange?.(active));
  });
  /* And how many teammates it waits on, for the host's own header. */
  $effect(() => {
    const n = busyTeammateCount;
    untrack(() => agentMode?.onTeammatesBusy?.(n));
  });
  /* And the tool it is on, on every change: thinking ↔ tool. */
  let toolSent: string | undefined;
  $effect(() => {
    const t = typing.active ? typing.toolName || undefined : undefined;
    if (t === toolSent) return;
    toolSent = t;
    untrack(() => agentMode?.onActivity?.(t));
  });
  /* A remote agent's progress label ("lagi pakai code read…") for the
     thinking bubble, and the host's header told of every change. */
  const progressLabel = $derived(agentMode?.remoteProgress && typing.active ? remoteProgress(live) : undefined);
  let progressSent: string | undefined;
  $effect(() => {
    const p = progressLabel;
    if (p === progressSent) return;
    progressSent = p;
    untrack(() => agentMode?.onProgress?.(p));
  });
  /* What the running turn waits on (queue, slots, host; the stream's
     wait_state) and when the stream last said anything, so the working
     bubble stops saying "thinking…" over a turn that is queued or stuck.
     After a reload the silence counts from the page open. */
  let waitState = $state<WaitState | null>(null);
  let lastStreamAt = $state(Date.now());
  let waitClock = $state(Date.now());
  let wasTyping = false;
  $effect(() => {
    const active = typing.active;
    if (active && !wasTyping) lastStreamAt = Date.now();
    wasTyping = active;
    if (!active) return;
    const id = setInterval(() => { waitClock = Date.now(); }, 1000);
    return () => clearInterval(id);
  });
  const STREAM_OUTPUT = new Set(["text_delta", "text_snapshot", "thinking", "tool_use", "tool_result"]);
  const turnWait = $derived(typing.active ? waitNote(waitState, waitClock - lastStreamAt) : null);
  const unsubLifecycle = thread.lifecycle.subscribe((v) => { agentLifecycle = v; });
  /* When the running turn started, for the context panel's live line. A
     turn can go minutes without saying anything, and every other figure
     in that panel is written only once the turn ENDS. */
  let turnStartedAt = $state(0);
  const unsubTurnClock = thread.turnStartedAt.subscribe((v) => { turnStartedAt = v; });
  /* The newest window reading off the stream. The ledger behind
     contextData is written when a turn ENDS, so this is the only thing
     that moves while one is running. */
  let liveContextUsed = $state(0);
  const unsubContextUsed = thread.contextUsed.subscribe((v) => { liveContextUsed = v; });
  const unsubMeta = thread.meta.subscribe((v) => { threadMeta = v; });

  /* ── raw trace view ────────────────────────────────────────────── */
  let traceMap = $state<Record<string, unknown>>({});

  const rawData = $derived(
    turns.map((t) => {
      if (t.has_trace !== true) return t;
      const tr = traceMap[t.turn_id];
      return { ...t, trace: tr === undefined ? "(loading…)" : tr };
    }),
  );
  const rawJson = $derived(JSON.stringify(rawData, null, 2));

  async function loadRawTraces() {
    const pending = turns.filter((t) => t.has_trace === true && t.turn_id && traceMap[t.turn_id] === undefined);
    if (pending.length === 0) return;
    await Promise.all(
      pending.map(async (t) => {
        try {
          const tr = await Effect.runPromise(getTurnTrace(base, sessionId, t.turn_id).pipe(Effect.provide(WickClientLayer)));
          traceMap = { ...traceMap, [t.turn_id]: tr };
        } catch {
          traceMap = { ...traceMap, [t.turn_id]: { error: "failed to load trace" } };
        }
      }),
    );
  }

  $effect(() => {
    if (activeView !== "raw") return;
    void turns.length;
    void loadRawTraces();
  });

  async function copyRaw() {
    try {
      await navigator.clipboard.writeText(rawJson);
      toastOk("Raw trace copied");
    } catch {
      toastError("Copy failed", "Clipboard unavailable in this browser.");
    }
  }

  /* ── session title + meta ──────────────────────────────────────── */
  let title = $state("");
  let agentLabel = $state("");

  /* Reflect the live session title in the browser tab; restore on leave. */
  $effect(() => {
    if (typeof document === "undefined") return;
    const shown = (threadMeta.title || title).trim();
    if (!shown) return;
    const prev = document.title;
    document.title = `${shown} · Agents`;
    return () => { document.title = prev; };
  });

  /* ── SSE ───────────────────────────────────────────────────────── */
  let closeSSE: (() => void) | null = null;
  let sseStream: ReturnType<typeof connectSession> | null = null;
  let sseStatus = $state<SSEStatus>("connecting");

  /* ── vertical rail tabs ────────────────────────────────────────── */
  let railTab = $state<RailTab | null>(null);
  // The browser panel's window: docked in the side panel, floating, or
  // fullscreen. While it is detached the side panel is hidden (not closed:
  // closing it would unmount the panel and end the live view).
  let browserView = $state<"docked" | "float" | "max">("docked");
  const browserDetached = $derived(railTab === "browser" && browserView !== "docked");
  $effect(() => {
    if (railTab !== "browser" && browserView !== "docked") browserView = "docked";
  });
  // Auto-open paths (todos, ?rail=subagents) must not reveal a tab the
  // agent's features hide.
  $effect(() => {
    if (railTab && agentMode?.hideTabs?.includes(railTab)) railTab = null;
  });

  /* ── thread scroll ref ─────────────────────────────────────────── */
  let threadEl: HTMLElement | undefined = $state();

  /* ── reply to a bubble ──
     The chip above the composer. Only the turn id goes to the server, which
     checks it and builds the stored quote; author/excerpt here are display.
     Cleared after a successful send and whenever the chat changes. */
  let replyTarget = $state<ReplyTarget | null>(null);
  let composerWrapEl: HTMLElement | undefined = $state();
  $effect(() => {
    void sessionId;
    replyTarget = null;
  });
  // A chat that turns read-only takes no reply: drop the chip, not just hide it.
  $effect(() => {
    if (readOnly) untrack(() => (replyTarget = null));
  });
  function startReply(target: ReplyTarget) {
    if (readOnly) return;
    replyTarget = target;
    requestAnimationFrame(() => composerWrapEl?.querySelector<HTMLElement>("textarea, [contenteditable='true']")?.focus());
  }
  // Composer's bare Esc (no menu of its own open) cancels the reply.
  function cancelReplyOnEscape(): boolean {
    if (!replyTarget) return false;
    replyTarget = null;
    return true;
  }
  /* Scroll to the quoted turn and flash it. Not on screen: ONE `around`
     request swaps the thread for the window around it — "detached" mode,
     where the thread shows that window instead of the latest one, pages
     both ways, and live events only bump the Jump to latest badge. The
     lookup itself (single in-flight, slow toast, Back to reply) lives in
     turnJump.ts. */
  function findTurnEl(turnId: string): HTMLElement | null {
    return threadEl?.querySelector<HTMLElement>(`[data-turn-id="${CSS.escape(turnId)}"]`) ?? null;
  }
  /* Flash: an outline with an offset, so it clears the text of a turn that
     has no bubble padding and needs no offset colour (a ring offset paints
     a white band in dark mode). Inline because the compiled app.css carries
     no outline-width/offset utilities; #27B199 is green-500 at 60%. */
  function revealTurn(el: HTMLElement, instant: boolean) {
    el.scrollIntoView({ block: "center", behavior: instant ? "auto" : "smooth" });
    el.style.outline = "2px solid #27b19999";
    el.style.outlineOffset = "4px";
    setTimeout(() => { el.style.outline = ""; el.style.outlineOffset = ""; }, 1600);
  }
  let detached = $state(false);
  let detachedTurns = $state<ConversationTurn[]>([]);
  let detachedHasMore = $state(false);
  let detachedHasMoreAfter = $state(false);
  // Turn ids already on the latest window when the view detached: anything
  // the live stream adds past them is what the Jump to latest badge counts.
  let detachedSeen = new Set<string>();
  // A reply still streaming counts too: it is news the reader is missing.
  const detachedBadge = $derived(
    detached
      ? turns.filter((t) => t.turn_id && !isLocalTurnId(t.turn_id) && !detachedSeen.has(t.turn_id)).length + (live ? 1 : 0)
      : 0,
  );
  // Bumped whenever the shown window changes (detach, re-attach, Jump to
  // latest): a page or lookup answer from an older generation is dropped.
  let windowGen = 0;
  const shownTurns = $derived(detached ? detachedTurns : turns);
  let backTarget = $state<BackTarget | null>(null);
  // The reply bubble has left the viewport since the jump; seeing it again
  // means the reader went back by hand, so the chip has done its job.
  let backLeft = false;
  let jumpPendingId = $state<string | null>(null);

  async function showDetachedWindow(win: TurnWindow) {
    windowGen++;
    if (!detached) detachedSeen = new Set(turns.map((t) => t.turn_id));
    detachedTurns = win.turns;
    detachedHasMore = win.hasMore;
    detachedHasMoreAfter = win.hasMoreAfter;
    detached = true;
    scrollCtl?.hold(true);
    // A window that already reaches the latest turn has no gap to close.
    if (!win.hasMoreAfter) attachLatest();
    await tick();
  }
  /* The detached window reached the latest turn: it becomes the thread
     again, and live events append to it as usual. */
  function attachLatest() {
    const first = detachedTurns[0]?.turn_id;
    // setHistory keeps loaded turns older than the window; only when none
    // are kept does the window's own has_more describe the thread.
    if (!first || turns.findIndex((t) => t.turn_id === first) <= 0) hasMoreHistory = detachedHasMore;
    thread.setHistory(detachedTurns);
    leaveDetached();
    scrollCtl?.hold(false);
    // A turn persisted after the last page was read would otherwise sit
    // out until the next reload.
    void loadConversation();
  }
  /* Drop the window. detachedHasMore/After and detachedSeen are left as
     they are: unused while attached, and reset by the next detach. */
  function leaveDetached() {
    windowGen++;
    detached = false;
    detachedTurns = [];
  }

  const turnJump = createTurnJump({
    findEl: findTurnEl,
    fetchAround: async (turnId) => {
      const res = await Effect.runPromise(
        Effect.either(getConversation(base, sessionId, { around: turnId }).pipe(Effect.provide(WickClientLayer))),
      );
      if (Either.isRight(res)) return res.right;
      if (res.left instanceof APIError && res.left.status === 404 && /turn not found/i.test(res.left.message)) return null;
      throw res.left;
    },
    showWindow: showDetachedWindow,
    reveal: revealTurn,
    setPending: (id) => { jumpPendingId = id; },
    setBack: (b) => { backTarget = b; backLeft = false; },
    toastPending: (title) => pushToast({ state: "info", title, ttlMs: 0 }),
    dismissToast,
    toastWarn: (title) => { toastWarn(title); },
    toastError: (title, body) => { toastError(title, body); },
  });
  function jumpToTurn(turnId: string, fromTurnId?: string) {
    void turnJump.jump(turnId, fromTurnId);
  }
  function backToReply() {
    if (backTarget) void turnJump.back(backTarget);
  }

  /* ── context panel state ──────────────────────────────────────── */
  let cwdVal = $state("");
  /* What a row's "Copy path" offers. The rail lists the session cwd, so the
     absolute form is the cwd plus the listed path — and it is first because
     that is the one you paste into a terminal or hand to another agent. */
  const fileCopyVariants = (e: { path: string; name: string }) => [
    ...(cwdVal ? [{ label: "Full path", value: `${cwdVal}/${e.path}` }] : []),
    { label: "Session path", value: e.path },
    { label: "Name", value: e.name },
  ];
  let filesVal = $state<SessionFileEntry[]>([]);
  let filesLoading = $state(false);
  let filesLoadError = $state("");
  /* Which directories have had their children fetched. The tree is loaded
     one level at a time, so this is what separates "empty folder" from
     "not opened yet" — and it is what a refresh has to forget. */
  let loadedDirs = $state<Record<string, boolean>>({});
  let loadingDirs = $state<Record<string, boolean>>({});
  let findTruncated = $state(false);

  /* Composer autocomplete data. `@` searches the session's files via the
     backend (whole tree, ranked, fresh per keystroke); `/` lists commands from
     GET /api/composer/commands (built-in actions + skills). */
  function searchMentionFiles(query: string): Promise<string[]> {
    if (agentMode?.chatOnly) return Promise.resolve([]);
    return run(searchMentionPaths(base, sessionId, query).pipe(Effect.provide(WickClientLayer)))
      .catch(() => [] as string[]);
  }
  // The `/` command list comes from the backend (GET /api/composer/commands) so
  // it's extensible without an FE rebuild. Built-in commands carry an `action`
  // id that this map resolves to a local handler (UI actions must live in the
  // FE); skills carry `insert` and drop in `/name` as text. A new backend
  // command reusing an existing action id needs no FE change.
  let projectPickerOpen = $state(false);
  // /thinking (and any future per-session override) opens this popover instead
  // of sending a message. schema + values come from the provider's override
  // endpoint; each edit auto-saves via the same endpoint (no chat turn).
  let overridePopoverOpen = $state(false);
  let overrideSchema = $state<ConfigField[]>([]);
  let overrideValues = $state<Record<string, string>>({});
  // Imperative handle to the composer so `/provider` opens ITS provider drill
  // (4-level, live-set aware) — the same picker as the toolbar chip, not a
  // separate flat modal.
  let composerRef = $state<{ openProvider: () => void } | undefined>();
  const ACTION_HANDLERS: Record<string, () => void> = {
    "switch:provider": () => { composerRef?.openProvider(); },
    "switch:project": () => { projectPickerOpen = true; },
    "panel:process": () => toggleRail("process"),
    "panel:workspace": () => toggleRail("workspace"),
    "panel:source": () => toggleRail("source"),
    "panel:files": () => toggleRail("files"),
    "panel:subagents": () => toggleRail("subagents"),
    "panel:thinking": () => openOverridePopover(),
    "panel:usage": () => openUsagePopover(),
    "panel:context": () => openContextPopover(),
    "view:commands": () => handleTabChange("commands"),
    "view:approvals": () => handleTabChange("approvals"),
    "view:raw": () => handleTabChange("raw"),
  };

  // Load the session's override schema + current values, then open the popover.
  /* /usage — the session provider's remaining quota, read-only. The
     server answers from its shared paced cache, so opening this costs no
     upstream request; an unsupported provider type comes back with
     supported=false and the popover prints why. */
  /* A plugin remote agent's session fields (e.g. repository and branch),
     shown read-only above the composer: the values the chat started with,
     or the plugin's defaults for a chat that has not sent yet. */
  let sessionFields = $state<SessionOptions | null>(null);
  $effect(() => {
    const agentId = agentMode?.sessionFieldsAgentId;
    const sid = sessionId;
    sessionFields = null;
    if (!agentId) return;
    let live = true;
    runApi(getSessionOptions(base, agentId, sid))
      .then((o) => {
        if (live) sessionFields = o;
      })
      .catch(() => {
        // Nothing to show when the plugin cannot be asked.
      });
    return () => {
      live = false;
    };
  });
  let usagePopoverOpen = $state(false);
  let usageData = $state<ComposerUsage | null>(null);
  let usageLoading = $state(false);
  let usageError = $state("");
  let usageRechecking = $state(false);
  let usageRecheckWait = $state(0);
  let usageWaitTimer: ReturnType<typeof setTimeout> | null = null;

  /* Re-check asks the SERVER's cache for a fresh reading — it does not
     bypass anything. A refusal comes back as a wait, which the popover
     prints beside the button. */
  function recheckUsage() {
    if (!activeProvider) return;
    usageRechecking = true;
    usageRecheckWait = 0;
    run(refreshComposerUsage(base, activeProvider).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        const r = normalizeUsageRefresh(res);
        if (!r.accepted) {
          usageRecheckWait = r.waitS;
          // The wait is a moment in time, not a state: clear it once it
          // has passed so the button reads as ready again.
          if (usageWaitTimer !== null) clearTimeout(usageWaitTimer);
          usageWaitTimer = setTimeout(() => { usageRecheckWait = 0; usageWaitTimer = null; }, Math.max(1, r.waitS) * 1000);
        }
      })
      .catch(() => { usageError = "Could not re-check usage."; })
      .finally(() => {
        usageRechecking = false;
        // The probe runs server-side; give the poll a budget to catch it
        // landing instead of leaving "Checking usage…" on screen.
        usagePollsLeft = 20;
        loadUsage();
      });
  }

  /* While a probe is in flight the popover used to sit on "Checking
     usage…" until you closed and reopened it — the result landed on the
     server and nothing asked for it. So a landed probe is picked up by
     a short poll, which stops the moment it is no longer checking (or
     after a bounded number of tries, so a stuck probe cannot leave a
     timer running behind a closed popover). */
  let usagePollTimer: ReturnType<typeof setTimeout> | null = null;
  let usagePollsLeft = 0;

  function stopUsagePoll() {
    if (usagePollTimer !== null) { clearTimeout(usagePollTimer); usagePollTimer = null; }
    usagePollsLeft = 0;
  }

  function scheduleUsagePoll() {
    if (usagePollTimer !== null || usagePollsLeft <= 0) return;
    usagePollTimer = setTimeout(() => {
      usagePollTimer = null;
      usagePollsLeft -= 1;
      if (usagePopoverOpen || contextPopoverOpen) loadUsage(true);
    }, 1500);
  }

  function loadUsage(silent = false, opened = false) {
    if (!activeProvider) return;
    if (!silent) usageLoading = true;
    run(getComposerUsage(base, activeProvider, activeModelID, opened).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        usageData = normalizeComposerUsage(res);
        // Same reading feeds the picker rings via the shared store.
        if (activeProvider && !usageData.pending) seedUsage(normKey(activeProvider), glanceFromWire(res));
        if (usageData.checking || usageData.pending) {
          scheduleUsagePoll();
        } else {
          stopUsagePoll();
        }
      })
      .catch(() => { usageError = "Could not read usage for this provider."; })
      .finally(() => { usageLoading = false; });
  }

  /* The composer's meter shield: 5h / 7d rings + ✦N from the same reading
     the popover shows, re-read (from the server's cached file, no probe)
     whenever the provider changes or the agent's lifecycle moves — so the
     rings follow every usage update without a timer. */
  let usageFocus = $state("");
  let usageReadAt = "";
  $effect(() => {
    const k = `${activeProvider ?? ""}|${agentLifecycle.state}`;
    if (!activeProvider || k === usageReadAt) return;
    usageReadAt = k;
    loadUsage(true);
  });
  const limitGlance = $derived<UsageGlance | null>(
    usageData && usageData.supported && usageData.windows.length > 0
      ? {
          supported: true,
          checked: true,
          windows: usageData.windows.map((w) => ({ key: w.key, utilization: w.utilization, resetsAt: w.resetsAt })),
          savedResets: usageData.savedResets ?? null,
          error: usageData.error,
          fetchedAt: usageData.fetchedAt,
        }
      : null,
  );
  // pulse when the recent pace runs a window out before it resets
  const limitAlert = $derived(
    (usageData?.series ?? []).some((s) => {
      const w = usageData?.windows.find((x) => x.key === s.key);
      return !!projectRunOut(s.points, w?.resetsAt || s.resetsAt, Date.now(), runOutLookback(s.key)).runsOutAt;
    }),
  );
  function openUsageAt(key: string) {
    if (usagePopoverOpen && usageFocus === key) {
      usagePopoverOpen = false;
      stopUsagePoll();
      return;
    }
    contextPopoverOpen = false;
    openUsagePopover(key);
  }

  function openUsagePopover(focus = "") {
    usageFocus = focus;
    usagePopoverOpen = true;
    usageError = "";
    usageRecheckWait = 0;
    usagePollsLeft = 20;
    if (!activeProvider) {
      usageError = "No provider selected for this session.";
      return;
    }
    loadUsage(false, true);
  }

  /* Context window — read from the session's token ledger, so it costs
     nothing to keep current: no CLI call, no model call. Refreshed when
     the agent's lifecycle moves (a finished turn is what changes the
     number) and when the panel opens. */
  let contextPopoverOpen = $state(false);
  let contextData = $state<SessionContext | null>(null);
  let contextLoading = $state(false);
  let contextError = $state("");
  let compacting = $state(false);

  /* Whether a compaction is actually running. The button's own flag only
     covers the moment the send is in the air; after that the evidence is
     the thread itself — the last thing sent was a bare /compact and the
     agent is still working. Deriving it this way also covers the command
     typed into the composer, which never touches the button. */
  const compactInFlight = $derived.by(() => {
    if (compacting) return true;
    if (!typing.active) return false;
    for (let i = turns.length - 1; i >= 0; i--) {
      if (turns[i].role !== "user") continue;
      return bareSlashCommand(turns[i].text) === "compact";
    }
    return false;
  });

  /* `busy` is for the Refresh button only. A background reload keeps the
     numbers that are already on screen and says nothing: the panel is
     open THROUGHOUT a turn now, and flipping the button to "…" on every
     reload made it strobe while the agent was working. */
  async function loadContext(busy = false) {
    if (busy) contextLoading = true;
    try {
      contextData = await fetchSessionContext(base, sessionId);
      contextError = "";
    } catch (e) {
      contextError = e instanceof Error ? e.message : String(e);
    } finally {
      if (busy) contextLoading = false;
    }
  }

  /* Re-read the meter whenever the agent's lifecycle moves — a finished
     turn is the only moment the level changes. An effect rather than a
     callback on the subscription: the subscription fires during init,
     before this state exists, and reading it there is a temporal-dead-
     zone crash rather than an early refresh. */
  /* The last lifecycle state this panel was read for. A plain variable,
     not $state: it is a guard, and making it reactive would re-run the
     effect it guards.

     null, not "": an idle session's lifecycle IS "" until something
     happens, so seeding this with "" made the very first run look like a
     repeat and skip it. The meter then stayed blank until the agent
     moved — on a quiet session, until someone sent a message. */
  let contextReadAt: string | null = null;
  $effect(() => {
    // The store hands out a NEW object on every lifecycle event, and a
    // working agent emits them constantly (each substate change is one).
    // Only a real transition changes what the ledger holds, so only a
    // transition is worth a request — the rest was a fetch per frame.
    const state = agentLifecycle.state;
    if (state === contextReadAt) return;
    contextReadAt = state;
    void loadContext();
  });

  /* The running turn, as the context panel wants it. Built from wick's
     own event stream rather than from anything provider-specific, so it
     reads the same on claude, codex and wick's own provider. */
  const contextLive = $derived({
    active: typing.active,
    startedAt: turnStartedAt,
    steps: live?.blocks.length ?? 0,
    substate: typing.substate,
    toolName: typing.toolName,
    used: liveContextUsed,
  });

  /* What the meter should show. The stream's reading wins when it is
     newer than the ledger's: they are the same number from the same
     source (the last request's level), so the only way they differ is
     that one of them has not caught up. */
  const meterUsed = $derived(Math.max(liveContextUsed, contextData?.used ?? 0));
  const meterWindow = $derived(contextData?.window ?? 0);
  const meterPct = $derived(
    meterWindow > 0 ? Math.min(100, (meterUsed / meterWindow) * 100) : (contextData?.pct ?? 0),
  );

  function openContextPopover() {
    contextPopoverOpen = true;
    void loadContext();
    // The one-line account quota in the context panel: the usage file,
    // plus one paced probe only when the account has no file yet.
    if (activeProvider) {
      usagePollsLeft = 20;
      loadUsage(true, true);
    }
  }

  /* Context panel → /usage: the line there is a summary; Details opens
     the per-account panel in its place. */
  function openUsageFromContext() {
    contextPopoverOpen = false;
    openUsagePopover();
  }

  /* Compact is a normal message send — the pool strips the sender line
     from a bare slash command so the CLI actually runs it. Never
     automatic: the user pressed a button that said what it would do. */
  async function handleCompact() {
    compacting = true;
    contextPopoverOpen = false;
    try {
      await handleSend({ text: "/compact", files: [] });
    } finally {
      compacting = false;
      void loadContext();
    }
  }

  function openOverridePopover() {
    const providerType = activeProvider ? activeProvider.split("/")[0] : "";
    run(getSessionOverrides(base, sessionId, providerType).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        overrideSchema = res.schema ?? [];
        overrideValues = res.values ?? {};
        overridePopoverOpen = true;
      })
      .catch(() => { /* toast handled by run() */ });
  }

  // Save one override field (auto-save on change); refresh values from the
  // server so visible_when-gated fields react to the new state.
  function saveOverride(key: string, value: string) {
    overrideValues = { ...overrideValues, [key]: value }; // optimistic
    const providerType = activeProvider ? activeProvider.split("/")[0] : "";
    run(setSessionOverride(base, sessionId, key, value, providerType).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { if (res?.values) overrideValues = res.values; })
      .catch(() => { /* toast handled by run() */ });
  }
  function toComposerCommand(c: ComposerApiCommand): ComposerCommand {
    if (c.action) {
      // "send:<text>" actions (e.g. /compact) submit <text> as a message —
      // the provider engine interprets it (wick runs compaction in-process;
      // CLI providers pass their own /compact through). Generic so new
      // send-commands need no per-command FE handler.
      let run = ACTION_HANDLERS[c.action];
      if (!run && c.action.startsWith("send:")) {
        const text = c.action.slice("send:".length);
        run = () => void handleSend({ text, files: [] });
      }
      return { key: c.id, value: c.id, label: c.label, hint: c.hint, category: c.category, run };
    }
    // insert-type (skills): value is placed after `/`. `key` carries the id
    // because `value` (the skill's frontmatter name) is not unique.
    return { key: c.id, value: c.insert ?? c.id, label: c.label, hint: c.hint, category: c.category };
  }
  let composerCommands = $state<ComposerCommand[]>([]);

  // Items for the /provider and /project picker modals. Provider key mirrors
  // ComposerToolbar: a named instance is "type/name", a default collapses to
  // the bare type.
  function normKey(k: string): string { return k.includes("/") ? k : `${k}/${k}`; }
  const projectItems = $derived([
    { id: null as string | null, label: "— no project —", current: activeProjectId == null },
    ...projectOptions.map((p) => ({ id: p.id as string | null, label: p.name, current: p.id === activeProjectId })),
  ]);

  // Live model loader for the composer's model drill-in. `optionValue` is a
  // "type/name" key; split it and ask the server for that instance's current
  // vendor models. Errors bubble up to the composer, which keeps the static
  // list — so this never blocks selection.
  function loadProviderModels(optionValue: string, opts?: { entry?: string; refresh?: boolean }) {
    const slash = optionValue.indexOf("/");
    const type = slash < 0 ? optionValue : optionValue.slice(0, slash);
    const name = slash < 0 ? optionValue : optionValue.slice(slash + 1);
    return Effect.runPromise(getProviderOptionModels(base, type, name, opts).pipe(Effect.provide(WickClientLayer)));
  }

  // Capability-chip prefs (wick-scoped global) ride on the wick option row.
  const capsPrefs = $derived.by(() => {
    const wick = providerOptions.find((p) => p.type === "wick");
    const m = wick?.capability_display_mode;
    return {
      show: wick?.show_capabilities ?? true,
      mode: (m === "name" ? "name" : m === "icon" ? "icon" : "list") as "list" | "name" | "icon",
    };
  });
  // Toolbar dropdowns for the shared Composer (same look as the new-session page).
  const providerSelect = $derived({
    // Only providers that can run here (binary found); the one this session
    // already uses stays listed even when it is not.
    options: providerOptions.filter((p) => p.ready !== false || (activeProvider && normKey(activeProvider) === `${p.type}/${p.name}`)).map((p) => ({
      label: p.name && p.name !== p.type ? `${p.type} · ${p.name}` : p.type,
      value: `${p.type}/${p.name}`,
      badge: p.usesAIRouter ? "AI Router" : undefined,
      models: p.models,
    })),
    value: activeProvider
      ? normKey(activeProvider) + (activeModelID ? `::${activeModelID}` : "")
      : "",
    onChange: (v: string) => handleProviderChange(v),
    loadModels: loadProviderModels,
    usageBase: base,
    showCapabilities: capsPrefs.show,
    capabilityMode: capsPrefs.mode,
  });
  /* Agent mode: the provider chip follows the agent's switch setting.
     On, the picker works, and another provider in a chat that has turns
     asks first (pendingProvider holds the pick); off, the chip only
     explains where to change it. */
  let providerNotice = $state<"locked" | null>(null);
  let pendingProvider = $state<string | null>(null);
  const agentProviderSelect = $derived({
    ...providerSelect,
    onChange: (v: string) => {
      if (providerSwitchWarns(turns.length > 0, activeProvider ?? "", v)) pendingProvider = v;
      else void handleProviderChange(v);
    },
  });
  const effectiveProvider = $derived(
    (activeProvider ? activeProvider : "wick default") + (activeModelID ? ` / ${activeModelID}` : ""),
  );
  const agentProviderChip = $derived({
    value: activeProvider ? normKey(activeProvider) : "",
    title: effectiveProvider,
    onClick: () => (providerNotice = "locked"),
  });
  const projectSelect = $derived({
    options: [
      { label: "— no project —", value: "" },
      ...projectOptions.map((p) => ({ label: `📁 ${p.name}`, value: p.id })),
    ],
    value: activeProjectId ?? "",
    onChange: (v: string) => handleProjectChange(v || null),
  });
  let fileSearch = $state("");
  let openDirs = $state<Record<string, boolean>>({});
  let viewerFile = $state<FileContent | null>(null);
  let viewerDirty = $state(false);

  /* ── process panel state ──────────────────────────────────────── */
  let processes = $state<ProcessInfo[]>([]);
  // note carries the reason the dialog was opened from a running tool card,
  // so the confirm can explain why a "cancel" turned into "stop the agent".
  // subAgents: busy sub-agents the composer's Stop will interrupt too.
  // quick: a composer Stop — confirms with a small "Stopped" toast.
  let confirmKill = $state<{ sid: string; queued: boolean; note?: string; subAgents?: number; teammates?: number; quick?: boolean } | null>(null);
  // Guard against overlapping /processes requests: a burst of SSE `lifecycle`
  // events would otherwise stack into a pile of pending fetches. Skip while
  // one is already in flight.
  let processesInFlight = false;
  // Set when a refresh is requested while one is already in flight, so the
  // load re-runs once on completion (see loadProcesses).
  let processReloadPending = false;

  /* ── sub-agents panel state ───────────────────────────────────── */
  let subAgents = $state<SubAgentItem[]>([]);
  // The tree's investigation record, when it has one. null for an
  // ordinary conversation, which is most of them.
  let incident = $state<IncidentSummary | null>(null);
  // Which child's transcript the inspector modal is showing. null = closed.
  let selectedSubAgent = $state<string | null>(null);
  let subAgentsInFlight = false;
  let subAgentReloadPending = false;

  // The selected row itself, which the modal needs (status, task, turn
  // budget) rather than just the session id. Resolves to undefined while a
  // `?sub=` deep link waits for the roster to load, and the modal stays shut
  // until it does.
  const selectedSubAgentRow = $derived(
    selectedSubAgent === null
      ? undefined
      : subAgents.find((s) => s.child_session_id === selectedSubAgent),
  );

  /* ── workspace panel state ────────────────────────────────────── */
  let wsInstances = $state<WsInstance[]>([]);
  let wsBases = $state<WsBase[]>([]);
  let wsDeleted = $state<WsTombstone[]>([]);
  let wsOpenCards = $state<Record<string, boolean>>({});

  /* ── scheduled-messages panel state ───────────────────────────── */
  let schedules = $state<Schedule[]>([]);

  /* ── provider / project options ──────────────────────────────── */
  let providerOptions = $state<ProviderOption[]>([]);
  let projectOptions = $state<ProjectOption[]>([]);
  let activeProvider = $state<string | null>(null);
  // Pinned wick model id on the active agent, if any — "" = that
  // provider instance's own default model applies.
  let activeModelID = $state("");
  let activeProjectId = $state<string | null>(null);
  // Reasoning effort of the active agent on its current provider + model,
  // re-read whenever either changes (each model offers its own stops).
  let effortInfo = $state<EffortInfo | null>(null);
  let effortSeq = 0;
  // Session + provider + model of the last effort read: a model switch in
  // the same session whose pick runs at another level says so, once.
  let effortPair = "";
  async function loadEffort() {
    const seq = ++effortSeq;
    const pair = `${sessionId}|${activeProvider ?? ""}|${activeModelID}`;
    try {
      const info = await Effect.runPromise(getSessionEffort(base, sessionId).pipe(Effect.provide(WickClientLayer)));
      if (seq !== effortSeq) return;
      const prev = effortPair;
      effortPair = pair;
      effortInfo = info;
      const switched = prev !== "" && prev !== pair && prev.startsWith(`${sessionId}|`);
      const msg = switched ? effortClampMessage(info) : "";
      if (msg) toastWarn(msg);
    } catch {
      if (seq === effortSeq) effortInfo = null; // no picker rather than a wrong one
    }
  }
  $effect(() => {
    void sessionId;
    void activeProvider;
    void activeModelID;
    untrack(() => void loadEffort());
  });
  async function handleEffortChange(effort: string) {
    try {
      effortInfo = await run(setSessionEffort(base, sessionId, effort).pipe(Effect.provide(WickClientLayer)));
    } catch (e: unknown) {
      toastError(`Effort: ${e instanceof Error ? e.message : String(e)}`);
      void loadEffort();
    }
  }
  const effortConfig = $derived(effortPickerConfig(effortInfo, (v) => void handleEffortChange(v), { showUnavailable: true }));
  // Sub-agent roles are edited where they are scoped: the project's
  // Sub-agents tab, or the global roles page for a chat with no project.
  const rolesHref = $derived(
    activeProjectId ? `${base}/projects/${encodeURIComponent(activeProjectId)}?tab=subagents` : `${base}/agent-profiles`,
  );

  /* ── approval error state ─────────────────────────────────────── */
  let approvalError = $state("");

  /* ── idle timeout ─────────────────────────────────────────────── */
  const idleTimeoutMs = parseInt(document.getElementById("app")?.dataset.idleTimeoutMs ?? "", 10) || 120_000;

  /* ── SCM dock ─────────────────────────────────────────────────── */
  const scmAssetUrl =
    document.getElementById("app")?.dataset.scmAsset ??
    document.querySelector<HTMLElement>("[data-scm-asset]")?.dataset.scmAsset ??
    "";
  // Per-repo change counts from the last git_status snapshot, plus which
  // repo the SCM panel has open. A session can hold dozens of repos, so
  // the session-wide total pinned the badge at "99+" and said nothing
  // about the repo actually being worked on — the badge follows the
  // selected repo and only falls back to the total when none is picked.
  let scmChangedByRepo = $state<Record<string, number>>({});
  // Which repo the snapshot says this session works in. Resolved
  // server-side from session meta, so the badge counts the same repo the
  // Source panel shows and the agent is told about — deriving it from
  // this bundle's own storage had the badge and the panel disagreeing.
  let scmSnapshotRepo = $state("");
  // Set for a couple of seconds when the active repo moves on its own —
  // wick follows whichever repo is being edited, and a badge that
  // silently starts counting a different repo is a number the user has
  // no reason to trust. The pulse is the "this changed, and here is
  // where" cue; the tooltip names the repo.
  let scmRepoPulse = $state(false);
  let scmPulseTimer: ReturnType<typeof setTimeout> | null = null;

  function flashScmRepo() {
    scmRepoPulse = true;
    if (scmPulseTimer !== null) clearTimeout(scmPulseTimer);
    scmPulseTimer = setTimeout(() => (scmRepoPulse = false), 2500);
  }
  let scmRepoOrder = $state<string[]>([]);
  let scmActiveRepo = $state(readScmActiveRepo());
  const scmChangeCount = $derived.by(() => {
    // scmActiveRepo is the panel's live pick, which lands before the next
    // snapshot does; the snapshot is the durable answer; the first repo
    // is the fallback the server itself applies.
    const repo =
      scmActiveRepo && scmActiveRepo in scmChangedByRepo
        ? scmActiveRepo
        : scmSnapshotRepo && scmSnapshotRepo in scmChangedByRepo
          ? scmSnapshotRepo
          : scmRepoOrder[0];
    return repo ? (scmChangedByRepo[repo] ?? 0) : 0;
  });

  let scmCleanup: (() => void) | null = null;

  function readScmActiveRepo(): string {
    try {
      return localStorage.getItem(`wick.scm.activeRepo.${sessionId}`) ?? "";
    } catch {
      return "";
    }
  }
  let scmHostEl: HTMLElement | undefined = $state(undefined);
  let scmHostMobileEl: HTMLElement | undefined = $state(undefined);
  let scmMounted = false;

  /* ── SCM sidebar resizable width (desktop only, persisted) ────── */
  let scmWidth = $state(readScmWidth());
  /* The rail floats over the panel, so the panel has to end where the rail
     begins. Its width is content-driven (icon + rotated label + padding), and
     a hardcoded guess left a visible band of dead space to the right of every
     panel. So it is measured: bound below, read after mount, and re-read when
     the window resizes in case a font or zoom change moves it. */
  let railEl: HTMLElement | undefined = $state(undefined);
  let railWidth = $state(0);
  /* How tall the strip is allowed to get. The rail is centred on the right
     edge, so a strip taller than the window loses its ends off screen — and
     those ends are buttons. Tracked here alongside the width because the same
     resize moves both. */
  let railViewH = $state(typeof window === "undefined" ? 0 : window.innerHeight);
  $effect(() => {
    if (!railEl) return;
    const measure = () => {
      railWidth = railEl?.getBoundingClientRect().width ?? 0;
      railViewH = window.innerHeight;
    };
    measure();
    /* A window resize is the only thing that moves this in practice (zoom, or
       a font swap reflowing the rotated labels). Watching the element itself
       would need a ResizeObserver, which is more machinery than one number
       is worth — and is absent in jsdom. */
    window.addEventListener("resize", measure);
    return () => window.removeEventListener("resize", measure);
  });
  let scmSideEl: HTMLElement | undefined = $state(undefined);

  function startScmResize(e: PointerEvent) {
    e.preventDefault();
    const handle = e.currentTarget as HTMLElement;
    handle.setPointerCapture?.(e.pointerId);
    document.body.style.userSelect = "none";

    function onMove(ev: PointerEvent) {
      if (!scmSideEl) return;
      const right = scmSideEl.getBoundingClientRect().right;
      scmWidth = clampScmWidth(right - ev.clientX);
    }
    function onUp(ev: PointerEvent) {
      handle.releasePointerCapture?.(ev.pointerId);
      document.body.style.userSelect = "";
      scmWidth = writeScmWidth(scmWidth);
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onUp);
    }
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
  }

  /* ── header tab view ──────────────────────────────────────────── */
  let activeView = $state<ActiveView>("conversation");

  /* ── approvals tab state ──────────────────────────────────────── */
  let approvalsTabPending = $state<import("../types/agents.js").ApprovalRequest[]>([]);
  let approvalsTabSession = $state<ApprovedItem[]>([]);
  let approvalsTabAlways = $state<ApprovedItem[]>([]);

  function loadApprovalsTab(showPending = false) {
    run(getApprovals(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        approvalsTabPending = res.pending;
        approvalsTabSession = res.session_approved;
        approvalsTabAlways = res.always_approved;
        // On a fresh page the approval_request event has already come and
        // gone, but the daemon is still holding the prompt open — so the
        // agent sits there with no visible way to answer. Reopen the modal
        // from server state rather than relying on an event we missed.
        if (showPending && res.pending.length > 0 && !get(currentApproval)) {
          showApproval(res.pending[0]);
        }
      })
      .catch((e: unknown) => toastError(`Approvals: ${e instanceof Error ? e.message : String(e)}`));
  }

  // Rehydrate whenever the session changes, including first render.
  $effect(() => {
    void sessionId;
    loadApprovalsTab(true);
  });

  async function handleRevokeApproval(matchKey: string, scope: "session" | "always") {
    try {
      await run(revokeApproval(base, sessionId, matchKey, scope).pipe(Effect.provide(WickClientLayer)));
      loadApprovalsTab();
    } catch (e: unknown) {
      toastError(`Revoke: ${e instanceof Error ? e.message : String(e)}`);
    }
  }

  function handleTabChange(view: ActiveView) {
    // No header in agent mode means no way back from another view.
    if (agentMode?.hideHeader && view !== "conversation") return;
    activeView = view;
    if (view === "approvals") loadApprovalsTab();
  }

  /* ── Effect runner ────────────────────────────────────────────── */
  function run<T>(eff: Effect.Effect<T, unknown, never>): Promise<T> {
    return Effect.runPromise(eff);
  }

  /* ── data loaders ─────────────────────────────────────────────── */
  function parentOf(path: string): string {
    const i = path.lastIndexOf("/");
    return i === -1 ? "" : path.slice(0, i);
  }

  /* Merge one level (or a search result) into the flat entry list the panel
     builds its tree from. Keyed by path so a re-fetch replaces a row instead
     of doubling it.

     With dirScope set, the response is treated as the COMPLETE contents of
     that directory: anything still listed under it that the server no longer
     returns is dropped, along with its subtree. Without that, a file deleted
     on disk would sit in the panel until a full refresh. */
  function mergeFiles(incoming: SessionFileEntry[], dirScope?: string) {
    const byPath = new Map(filesVal.map((f) => [f.path, f]));
    if (dirScope !== undefined) {
      const keep = new Set(incoming.map((f) => f.path));
      for (const p of [...byPath.keys()]) {
        if (parentOf(p) !== dirScope || keep.has(p)) continue;
        byPath.delete(p);
        const prefix = `${p}/`;
        for (const q of [...byPath.keys()]) if (q.startsWith(prefix)) byPath.delete(q);
      }
    }
    for (const f of incoming) byPath.set(f.path, f);
    filesVal = [...byPath.values()];
  }

  function loadFiles() {
    if (agentMode?.chatOnly) return;
    filesLoading = true;
    filesLoadError = "";
    run(listFiles(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        cwdVal = res.cwd;
        // A full reload starts the tree over: anything previously expanded
        // is re-fetched when it is opened again, so a stale child list can
        // never outlive the parent it belonged to.
        filesVal = res.files;
        loadedDirs = { "": true };
        filesLoading = false;
      })
      .catch((e: unknown) => {
        filesLoading = false;
        const msg = e instanceof Error ? e.message : String(e);
        filesLoadError = msg;
        toastError(`Files: ${msg}`);
      });
  }

  /* Fetch a folder's children the first time it is opened. Re-entrancy is
     guarded because a double-click on the chevron fires two toggles before
     the first response lands. */
  function loadDirChildren(path: string) {
    if (loadedDirs[path] || loadingDirs[path]) return;
    loadingDirs = { ...loadingDirs, [path]: true };
    run(listFiles(base, sessionId, path).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        mergeFiles(res.files, path);
        loadedDirs = { ...loadedDirs, [path]: true };
        const { [path]: _drop, ...rest } = loadingDirs;
        loadingDirs = rest;
      })
      .catch((e: unknown) => {
        const { [path]: _drop, ...rest } = loadingDirs;
        loadingDirs = rest;
        toastError(`Open ${path}: ${e instanceof Error ? e.message : String(e)}`);
      });
  }

  function toggleDir(path: string) {
    const opening = !openDirs[path];
    openDirs = { ...openDirs, [path]: opening };
    if (opening) loadDirChildren(path);
  }

  /* Deleting used to re-fetch the whole tree, which collapsed every open
     folder and threw the scroll position away — so removing one file meant
     finding your place again. The row is dropped locally instead: the
     server is the only thing that needs telling, and it has already been
     told. DELETE_ANIM_MS matches the CSS collapse so the row finishes
     shrinking before its neighbours close the gap. */
  const DELETE_ANIM_MS = 160;
  let deletingPaths = $state<Record<string, boolean>>({});

  function dropFromTree(path: string) {
    const prefix = `${path}/`;
    filesVal = filesVal.filter((f) => f.path !== path && !f.path.startsWith(prefix));
    const nextOpen = { ...openDirs };
    const nextLoaded = { ...loadedDirs };
    for (const key of Object.keys(nextOpen)) {
      if (key === path || key.startsWith(prefix)) delete nextOpen[key];
    }
    for (const key of Object.keys(nextLoaded)) {
      if (key === path || key.startsWith(prefix)) delete nextLoaded[key];
    }
    openDirs = nextOpen;
    loadedDirs = nextLoaded;
  }

  function removeEntry(path: string) {
    if (deletingPaths[path]) return;
    // Start the collapse immediately — the click should look like it landed,
    // not wait on a round trip.
    deletingPaths = { ...deletingPaths, [path]: true };
    const settled = run(deleteFile(base, sessionId, path).pipe(Effect.provide(WickClientLayer)));
    const animated = new Promise((r) => setTimeout(r, DELETE_ANIM_MS));
    Promise.all([settled, animated])
      .then(() => {
        dropFromTree(path);
        const { [path]: _gone, ...rest } = deletingPaths;
        deletingPaths = rest;
      })
      .catch((e: unknown) => {
        // The file is still there, so the row has to come back.
        const { [path]: _gone, ...rest } = deletingPaths;
        deletingPaths = rest;
        toastError(`Delete: ${e instanceof Error ? e.message : String(e)}`);
      });
  }

  /* "Subfolders" search runs on the server: the client only holds the levels
     someone has opened, so filtering in the browser could never find a folder
     nobody had expanded — which is exactly the search people reach for. */
  let findTimer: ReturnType<typeof setTimeout> | null = null;
  function runDeepFind(q: string) {
    if (findTimer !== null) clearTimeout(findTimer);
    const term = q.trim();
    if (term === "") { findTruncated = false; return; }
    // The browser debounces the term before it ever gets here, so this
    // timer only exists to drop a call that a newer term has already
    // replaced in the same tick.
    findTimer = setTimeout(() => {
      run(searchTree(base, sessionId, term).pipe(Effect.provide(WickClientLayer)))
        .then((res) => {
          mergeFiles(res.files);
          findTruncated = res.truncated;
          // Open the branch down to each hit so the match is visible rather
          // than hidden behind a collapsed ancestor.
          const next = { ...openDirs };
          for (const f of res.files) {
            const parts = f.path.split("/");
            for (let i = 1; i < parts.length; i++) next[parts.slice(0, i).join("/")] = true;
          }
          openDirs = next;
        })
        .catch(() => { /* a failed search leaves the tree as it was */ });
    }, 0);
  }

  // Go to file, for the Files rail: the whole session tree, ranked by the
  // browser. A failure is an empty list — a quick-open that pops a toast
  // while someone is typing is worse than one that finds nothing.
  function quickFindFiles(q: string): Promise<SessionFileEntry[]> {
    return run(searchTree(base, sessionId, q).pipe(Effect.provide(WickClientLayer)))
      .then((res) => res.files)
      .catch(() => []);
  }

  // Populate the composer's `/` menu from the backend registry (built-in
  // actions + skills). Re-runs when the active provider changes so the skill
  // list matches that provider. Best-effort: on failure the menu is empty.
  $effect(() => {
    const providerType = activeProvider ? activeProvider.split("/")[0] : "";
    run(listComposerCommands(base, undefined, providerType).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { composerCommands = (res.commands ?? []).map(toComposerCommand); })
      .catch(() => { /* commands are optional */ });
  });

  /* Workspace files change as the agent works (it writes artifacts into the
     session cwd). Reload the tree — silently + debounced — whenever the agent
     reports activity over SSE, so generated files appear without a manual
     refresh. Only fetch while the file tree is actually visible: `filesVal`
     feeds the context panel (the `@` mention now uses the backend search), so
     reloading on every idle SSE heartbeat while the panel is closed just
     hammered GET /files for nothing. */
  let fileReloadTimer: ReturnType<typeof setTimeout> | null = null;
  /* Refresh only what is on screen: the top level plus every folder the user
     has opened. Re-walking the whole tree is what this panel stopped doing,
     and an SSE heartbeat is no reason to start again.

     Strictly ONE request at a time. Firing a level per open folder in
     parallel turned an ordinary heartbeat into a burst of a dozen
     simultaneous GETs, which is what produced the intermittent
     "Transport error (GET …/files)" — the requests were competing with
     each other, not failing on their own merits. A burst arriving mid-flight
     re-arms the pass instead of starting a second one. */
  let filesRefreshing = false;
  let filesRefreshAgain = false;
  async function reloadFilesSilently() {
    if (railTab !== "files") return;
    if (filesRefreshing) { filesRefreshAgain = true; return; }
    filesRefreshing = true;
    try {
      do {
        filesRefreshAgain = false;
        const dirs = ["", ...Object.keys(openDirs).filter((p) => openDirs[p] && loadedDirs[p])];
        for (const dir of dirs) {
          // A folder deleted (or closed) while the pass was walking is no
          // longer worth a request.
          if (dir !== "" && !openDirs[dir]) continue;
          try {
            const res = await run(listFiles(base, sessionId, dir).pipe(Effect.provide(WickClientLayer)));
            if (dir === "") cwdVal = res.cwd;
            mergeFiles(res.files, dir);
            loadedDirs = { ...loadedDirs, [dir]: true };
          } catch {
            /* keep the current tree on a transient failure */
          }
        }
      } while (filesRefreshAgain);
    } finally {
      filesRefreshing = false;
    }
  }
  function scheduleFileReload() {
    if (railTab !== "files") return; // nothing renders the tree — skip the fetch
    if (fileReloadTimer !== null) clearTimeout(fileReloadTimer);
    fileReloadTimer = setTimeout(reloadFilesSilently, 400);
  }

  function loadProcesses() {
    if (agentMode?.chatOnly) return;
    // In-flight guard: if a fetch is already running, don't fire a second one
    // — but remember that a refresh was asked for, so we run once more when
    // the current one lands. Without the re-arm, a lifecycle event arriving
    // mid-flight would be dropped and the panel could settle on a stale state.
    if (processesInFlight) {
      processReloadPending = true;
      return;
    }
    processesInFlight = true;
    run(getProcesses(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        processes = res;
        // Derive active provider from processes when meta.active_agent is unset
        if (!activeProvider && res && res.length > 0) {
          activeProvider = res[0].provider || null;
          agentLabel = res[0].provider || "";
        }
      })
      .catch((e: unknown) => toastError(`Processes: ${e instanceof Error ? e.message : String(e)}`))
      .finally(() => {
        processesInFlight = false;
        if (processReloadPending) {
          processReloadPending = false;
          loadProcesses();
        }
      });
  }

  /* /processes is driven by SSE `lifecycle` events, not a timer. A single
     turn fires several transitions in quick succession (spawning → working →
     idle), and re-fetching on each one is the request burst seen in the
     network panel. Coalesce them: one fetch ~200ms after the last transition
     in a burst. The mount + post-kill loads stay immediate so the panel is
     populated the instant it opens. */
  let processReloadTimer: ReturnType<typeof setTimeout> | null = null;
  function scheduleProcessReload() {
    if (processReloadTimer !== null) clearTimeout(processReloadTimer);
    processReloadTimer = setTimeout(() => {
      processReloadTimer = null;
      loadProcesses();
    }, 200);
  }

  /* Team (A2A) tasks this chat sent: only an agent's chat can send any. */
  let teamTasks = $state<TeamTaskItem[]>([]);
  /* Refetches overlap (new turn, poll, reconnect, an action): only the
     newest one applies, and only to the chat it was made for. A team_task
     patch bumps it too, so a list fetched before that event cannot put the
     task back to what it was. */
  let teamTasksSeq = 0;
  /* Read for every chat, not only a Team agent's: an agent's project or
     channel session sends tasks too, and its agent's "Show teammates in
     channels" decides the hidden note on its sent replies. */
  let teammatesShown = $state(true);
  function loadTeamTasks() {
    const seq = ++teamTasksSeq;
    const sid = sessionId;
    run(getTeamTasksView(base, sid).pipe(Effect.provide(WickClientLayer)))
      .then((v) => {
        if (seq === teamTasksSeq && sid === sessionId) {
          teamTasks = v.tasks;
          teammatesShown = v.showTeammates;
        }
      })
      .catch(() => {});
  }

  /* The thread's delegation blocks, the tray and the Tasks rail read the
     tasks through this context. An answer or cancel refetches at once. */
  /* The running turn's tasks show in its own block (ConversationThread),
     so they stay out of the committed turns until it commits — the
     commit swaps live for the turn in one update, and the block moves
     with it instead of showing twice. Keyed by a string: live changes on
     every streamed token, and only a change of the ids may reach
     turnTasks (and every turn's block).
     An agent's task that starts during the running turn is held too,
     before its team_message result names it (heldForLiveTurn): the
     team_task event can come first, and the block would show on the
     previous turn for a moment. Keyed on live being there, not on live. */
  const liveTaskKey = $derived(liveTurnTasks(live?.blocks, teamTasks).map((t) => t.task_id).join(" "));
  const liveOn = $derived(live !== null);
  const heldTaskKey = $derived(liveOn ? heldForLiveTurn(turns, teamTasks).join(" ") : "");
  const turnTasks = $derived.by(() => {
    const ids = new Set(`${liveTaskKey} ${heldTaskKey}`.split(" ").filter(Boolean));
    return tasksByTurn(turns, ids.size ? teamTasks.filter((t) => !ids.has(t.task_id)) : teamTasks);
  });
  const tasksBadge = $derived(taskRailBadge(teamTasks));
  async function answerTask(taskId: string, text: string) {
    try {
      await run(answerTeamTask(base, sessionId, taskId, text).pipe(Effect.provide(WickClientLayer)));
    } finally {
      loadTeamTasks();
    }
  }
  async function messageTask(taskId: string, text: string) {
    try {
      await run(messageTeamTask(base, sessionId, taskId, text).pipe(Effect.provide(WickClientLayer)));
    } finally {
      loadTeamTasks();
    }
  }
  async function cancelTask(taskId: string) {
    try {
      await run(cancelTeamTask(base, sessionId, taskId).pipe(Effect.provide(WickClientLayer)));
    } finally {
      loadTeamTasks();
    }
  }
  async function summarizeTasks(group?: string) {
    try {
      await run(summarizeTeamTasks(base, sessionId, group).pipe(Effect.provide(WickClientLayer)));
    } finally {
      loadTeamTasks();
    }
  }
  async function retryTask(taskId: string) {
    try {
      await run(retryTeamTask(base, sessionId, taskId).pipe(Effect.provide(WickClientLayer)));
    } finally {
      loadTeamTasks();
    }
  }
  // Who a declined task can go to instead, as the server will accept it.
  function loadReassignTargets(taskId: string) {
    return run(getReassignTargets(base, sessionId, taskId).pipe(Effect.provide(WickClientLayer)));
  }
  async function reassignTask(taskId: string, to: string) {
    try {
      await run(reassignTeamTask(base, sessionId, taskId, to).pipe(Effect.provide(WickClientLayer)));
    } finally {
      loadTeamTasks();
    }
  }
  // A task's thread, read when it is opened; the open thread reads it
  // again when the task's team_task event changes it.
  function loadTaskThread(taskId: string) {
    return run(getTeamTaskThread(base, sessionId, taskId).pipe(Effect.provide(WickClientLayer)));
  }
  function openTaskChat(t: TeamTaskItem) {
    navigateAgents({ handle: t.to_handle, session: t.chat_id || null, panel: null });
  }
  function jumpToTask(t: TeamTaskItem) {
    document.querySelector(`[data-task-ids~="${CSS.escape(t.task_id)}"]`)?.scrollIntoView({ block: "center", behavior: "smooth" });
  }
  setTeamTasksCtx({
    forTurn: (id) => turnTasks.get(id) ?? [],
    tasks: () => teamTasks,
    agents: () => teamAgentsByHandle,
    captainName: () => agentMode?.agent?.name ?? "Captain",
    // A read-only chat shows its tasks without the actions the server
    // refuses there.
    get answer() { return readOnly ? undefined : answerTask; },
    get cancel() { return readOnly ? undefined : cancelTask; },
    get message() { return readOnly ? undefined : messageTask; },
    get summarize() { return readOnly ? undefined : summarizeTasks; },
    openChat: openTaskChat,
    get loadThread() { return readOnly ? undefined : loadTaskThread; },
  });
  /* Every change of a task this chat sent arrives as a `team_task` event
     on the stream (patched in, see startSSE). A new turn still refetches
     (coalesced): a team_message call is a turn's tool, and "Needs you"
     depends on whether a turn here is running. The stream being down is
     the only time a poll runs; a reconnect or the tab coming back does
     one refetch. */
  const liveIdle = $derived(live === null);
  $effect(() => {
    void turns.length;
    void liveIdle;
    void sessionId;
    // Every chat, not only a Team agent's: a project or channel session of
    // an agent sends tasks too (and reads its "Show teammates" setting).
    // The cleanup drops a pending refetch when the chat changes, the
    // next turn re-arms it, or the view is destroyed.
    const timer = setTimeout(loadTeamTasks, 400);
    return () => clearTimeout(timer);
  });
  $effect(() => {
    const every = teamTaskPollMs(sseStatus, !!agentMode?.agent);
    if (every === null) return;
    const timer = setInterval(loadTeamTasks, every);
    return () => clearInterval(timer);
  });

  function loadSubAgents() {
    if (agentMode?.chatOnly) return;
    // Same in-flight guard + re-arm as loadProcesses: a delegation burst
    // fires many lifecycle events, and a refresh requested mid-flight must
    // not be dropped or the panel settles on a stale state.
    if (subAgentsInFlight) {
      subAgentReloadPending = true;
      return;
    }
    subAgentsInFlight = true;
    run(getSubAgentPanel(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { subAgents = res.subAgents; incident = res.incident; })
      .then(() => loadTeamTasks())
      .catch((e: unknown) => toastError(`Sub-agents: ${e instanceof Error ? e.message : String(e)}`))
      .finally(() => {
        subAgentsInFlight = false;
        if (subAgentReloadPending) {
          subAgentReloadPending = false;
          loadSubAgents();
        }
      });
  }

  // Agent-to-agent thread, loaded alongside the sub-agent list so the
  // panel never shows a roster without the conversation that goes with it.
  let agentMessages = $state<AgentMessageItem[]>([]);
  let hopsLeft = $state(0);

  function loadAgentMessages() {
    run(getMessages(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { agentMessages = res.messages; hopsLeft = res.hopsLeft; })
      // Quiet on failure: the thread is secondary to the sub-agent list,
      // and a toast per poll would bury the panel it decorates.
      .catch(() => {});
  }

  // Roles this conversation may delegate to, for the composer's @ menu.
  // Loaded once: the roster changes when someone edits a profile, not
  // during a conversation.
  let agentRoles = $state<{ key: string; name: string; description: string }[]>([]);

  function loadAgentRoles() {
    // Scoped to this session's project so the menu offers the same roles
    // delegate would actually resolve — a project role shadows a global
    // one, and offering the shadowed name would be a lie.
    listAgentProfiles(base, activeProjectId || undefined)
      .then((res) => {
        agentRoles = res.profiles.map((p) => ({
          key: p.key,
          name: p.name,
          description: p.description,
        }));
      })
      // Silent: the @ menu still lists files, and a toast on every load
      // would nag on installs where sub-agents are switched off.
      .catch(() => {});
  }

  /* Team agents the `@` menu offers in an agent's chat: the owner's roster
     minus the agent itself and the disabled ones. Read once per agent; a
     plain /sessions chat has no agentMode.agent and never asks. */
  /* Seeded from the roster the sidebar cached, so a teammate's picture
     chip draws its versioned src (already in the browser cache) at once
     instead of a placeholder until the read below returns. */
  let teamPeers = $state<TeamPeer[]>(readRosterCache()?.agents ?? []);
  $effect(() => {
    // A ticket session lists the viewer's own agents too (T12b).
    const selfId = agentMode?.agent?.id || (notesInfo?.ticket ? "ticket" : "");
    if (!selfId) { teamPeers = []; return; }
    let stale = false;
    runApi(listAgentRoster(base))
      .then((res) => { if (!stale) teamPeers = res.agents ?? []; })
      // Silent like loadAgentRoles: the menu still lists the rest.
      .catch(() => {});
    return () => { stale = true; };
  });

  const teamAgentsByHandle = $derived(teamAgentsOf(teamPeers));
  /* Ticket session header (T12b): agents other than the home one that
     answered here; identity is (agent, owner). */
  /* The home agent answers its owner only: anyone else sees whose it is. */
  const homeOwnerLabel = $derived(
    notesInfo?.session_owner && notesInfo.session_owner !== notesInfo.me
      ? notesInfo.session_owner_handle
        ? `@${notesInfo.session_owner_handle}`
        : (notesInfo.users?.[notesInfo.session_owner] ?? "")
      : "",
  );
  /* The Session tab's agents other than the home one (its badge counts
     them) and the Ticket tab's "In this session" line. */
  // The server's whole-history count, topped up by the turns loaded since.
  const repliers = $derived(sessionAgents(turns, (id, handle) => teamAgentsByHandle[handle]?.id === id, notesInfo?.session_agents ?? []));
  const homeName = $derived(agentMode?.agent?.name || "Project agent");
  let groupPickerOpen = $state(false);
  function openTeamAgent(handle: string) {
    navigateAgents({ handle, session: null, panel: null });
  }

  // An agent whose Sub-agents access is off gets no Sub-agents section —
  // the same switch that hides the rail tab.
  const subAgentsAllowed = $derived(!(agentMode?.hideTabs ?? []).includes("subagents"));

  // Team first, then live instances, then roles. Mentioning a running agent
  // talks to the one that already has context; mentioning a role starts a
  // new one, so the cheaper, better-informed target is offered first.
  const mentionableAgents = $derived.by(() => {
    // In someone else's ticket session a mention reaches the sender's own
    // agents only; the owner's goes through the Team hand-off, which takes
    // agents shared with them, as in any chat.
    const ownOnly = !!notesInfo?.ticket && !!notesInfo.session_owner && notesInfo.session_owner !== notesInfo.me;
    const out: ComposerMentionAgent[] = teamMentionAgents(teamPeers, agentMode?.agent?.id ?? "", ownOnly);
    if (!subAgentsAllowed) return out;
    const seen = new Set<string>(out.map((a) => a.handle));
    for (const s of subAgents) {
      if (!s.handle || seen.has(s.handle)) continue;
      seen.add(s.handle);
      out.push({ handle: s.handle, label: s.handle, hint: `${s.profile_key} · running here`, group: "subagent" });
    }
    for (const r of agentRoles) {
      if (seen.has(r.key)) continue;
      seen.add(r.key);
      out.push({ handle: r.key, label: r.key, hint: r.description || r.name, group: "subagent" });
    }
    return out;
  });

  function bumpAgentHops() {
    run(bumpHops(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then(() => loadAgentMessages())
      .catch((e: unknown) => toastError(`Allow more hops: ${e instanceof Error ? e.message : String(e)}`));
  }

  // Coalesced refetch, mirroring scheduleProcessReload: one fetch ~200ms
  // after the last transition in a burst, reusing the existing /stream SSE
  // rather than opening a second event source.
  let subAgentReloadTimer: ReturnType<typeof setTimeout> | null = null;
  function scheduleSubAgentReload() {
    if (subAgentReloadTimer !== null) clearTimeout(subAgentReloadTimer);
    subAgentReloadTimer = setTimeout(() => {
      subAgentReloadTimer = null;
      loadSubAgents();
      loadAgentMessages();
    }, 200);
  }

  /* Tools whose call means this session's sub-agent roster just changed.
     Matched on the BARE name so an MCP-namespaced call
     (mcp__wick__wick_delegate) counts too. */
  const DELEGATION_TOOLS = new Set(["wick_delegate", "wick_delegate_collect"]);
  function isDelegationTool(name?: string): boolean {
    return !!name && DELEGATION_TOOLS.has(bareToolName(name));
  }

  /* A sub-agent publishes its lifecycle on the CHILD's session id, which
     this stream is not subscribed to — so the server re-addresses a small
     `sub_agent` signal {child_session_id, state} to this conversation
     whenever a child starts, stops or finishes a turn (stream_subagent.go),
     and the panel refetches on it. Polling is only the fallback while that
     stream is down and a sub-agent is live: slow, and stopped the moment
     the stream is back or none are live. */
  const SUB_AGENT_POLL_MS = 60_000;
  let subAgentPollTimer: ReturnType<typeof setInterval> | null = null;

  $effect(() => {
    const needPoll = liveSubAgents(subAgents).length > 0 && sseStatus !== "connected";
    if (!needPoll) {
      if (subAgentPollTimer !== null) {
        clearInterval(subAgentPollTimer);
        subAgentPollTimer = null;
      }
      return;
    }
    if (subAgentPollTimer !== null) return;
    subAgentPollTimer = setInterval(loadSubAgents, SUB_AGENT_POLL_MS);
    return () => {
      if (subAgentPollTimer !== null) {
        clearInterval(subAgentPollTimer);
        subAgentPollTimer = null;
      }
    };
  });

  function stopSubAgent(delegationId: string) {
    run(interruptSubAgent(base, delegationId).pipe(Effect.provide(WickClientLayer)))
      // A 409 is mapped to outcome "already_done" by the API layer, so it
      // lands here as a normal result: refresh and show the real outcome
      // instead of an error toast for a race the user cannot avoid.
      .then(() => loadSubAgents())
      .catch((e: unknown) => toastError(`Stop sub-agent: ${e instanceof Error ? e.message : String(e)}`));
  }

  // Opens the rail on a delegation's child. The thread card knows the
  // delegation id; the panel selects by child session, so resolve through
  // the already-loaded rows and fall back to just opening the panel when
  // the list has not caught up yet.
  function openSubAgent(delegationId: string) {
    railTab = "subagents";
    const row = subAgents.find((s) => s.delegation_id === delegationId);
    if (row) selectedSubAgent = row.child_session_id;
    loadSubAgents();
  }

  // Sends a finished sub-agent back to work in its own session.
  //
  // `resumed: false` is surfaced as a warning rather than swallowed: the
  // sub-agent woke inside its old session but WITHOUT its transcript, so
  // the instruction just sent has to stand on its own. A plain success
  // toast there would tell the user their follow-up landed on an agent
  // that remembers the work, when it does not.
  function continueSubAgentRow(delegationId: string, task: string) {
    run(continueSubAgent(base, delegationId, task).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        if (res.resumed) toastOk("Sub-agent continued");
        else toastWarn("Continued, but it could not resume its earlier work — it is starting fresh");
        loadSubAgents();
      })
      .catch((e: unknown) =>
        toastError(`Continue sub-agent: ${e instanceof Error ? e.message : String(e)}`),
      );
  }

  // Stop → also stop teammates: cancels the tasks this chat sent that are
  // still working, then rereads them.
  function stopWorkingTeammates() {
    run(cancelWorkingTeamTasks(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then(() => loadTeamTasks())
      .catch((e: unknown) => toastError(`Stop teammates: ${e instanceof Error ? e.message : String(e)}`));
  }

  function stopAllSubAgents() {
    run(interruptAllSubAgents(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then(() => loadSubAgents())
      .catch((e: unknown) => toastError(`Stop all: ${e instanceof Error ? e.message : String(e)}`));
  }

  function loadWorkspace() {
    if (agentMode?.chatOnly) return;
    run(listWorkspace(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { wsInstances = res.instances; wsBases = res.bases; wsDeleted = res.deleted; })
      .catch((e: unknown) => toastError(`Workspace: ${e instanceof Error ? e.message : String(e)}`));
  }

  /* Coalesce: one save can touch the workspace file more than once (config,
     then lock seals), and each write publishes its own event. */
  let workspaceReloadTimer: ReturnType<typeof setTimeout> | null = null;
  function scheduleWorkspaceReload() {
    if (workspaceReloadTimer) clearTimeout(workspaceReloadTimer);
    workspaceReloadTimer = setTimeout(() => { workspaceReloadTimer = null; loadWorkspace(); }, 300);
  }

  function loadSchedules() {
    if (agentMode?.chatOnly) return;
    run(listSchedules(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { schedules = res; })
      .catch((e: unknown) => toastError(`Schedules: ${e instanceof Error ? e.message : String(e)}`));
  }

  /* Notes rail data. A session that belongs to a ticket resolves to the
     TICKET's notes server-side, so this one call answers both "which
     ticket is this?" and "what has been learned". A failed load (older
     server) just leaves the tab hidden. */
  let notesInfo = $state<NotesResponse | null>(null);
  function loadTicket() {
    if (agentMode?.chatOnly) return;
    run(listNotes(base, { sessionId }).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { notesInfo = res; })
      .catch(() => { notesInfo = null; });
  }

  /* Todo rail data. The todo tool writes its list to the session, so
     the panel shows the SAME list the agent works from — not a reconstruction
     of the tool calls in the trace, which scroll away and give no answer to
     "which of these five is the current one?". */
  let todosActive = $state<TodoList | null>(null);
  let todosHistory = $state<TodoList[]>([]);
  let todosLoading = $state(false);
  let todosError = $state<string | null>(null);
  /* started_at of the list already on screen. A CHANGE here means the agent
     started a new checklist, which is the only moment worth opening the rail
     for; every other update is the same list moving forward. */
  let todosSeen = $state<string | null>(null);
  /* True while the rail is open on Todo because the PANEL opened it,
     not the user. Only that is undone when the list finishes: closing a
     panel somebody opened themselves is the same rudeness as stealing focus,
     just in the other direction. */
  let todosAutoOpened = $state(false);

  function loadTodos() {
    if (agentMode?.chatOnly) return;
    todosLoading = true;
    run(getTodos(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        todosActive = res.active;
        todosHistory = res.history;
        todosError = null;
        const start = res.active?.started_at ?? null;
        if (start && start !== todosSeen) {
          todosSeen = start;
          // Open the rail on a NEW list, and only when nothing else is
          // open: a panel that yanks you off the one you were reading is
          // worse than one you have to click.
          if (railTab === null) {
            railTab = "todos";
            todosAutoOpened = true;
          }
        }
        // Finished list → put the rail back the way it was. Symmetric with
        // the open above, and only for an auto-open: a panel the user chose
        // stays until they choose otherwise.
        if (res.active?.done && todosAutoOpened && railTab === "todos") {
          railTab = null;
          todosAutoOpened = false;
        }
      })
      .catch(() => {
        // An older server has no endpoint; treat it as "no checklists" so
        // the tab stays hidden rather than showing a broken panel.
        todosError = null;
        todosActive = null;
        todosHistory = [];
      })
      .finally(() => { todosLoading = false; });
  }

  /* Coalesce: a turn writes its checklist repeatedly, and each write would
     otherwise cost a fetch. */
  let todoReloadTimer: ReturnType<typeof setTimeout> | null = null;
  function scheduleTodoReload() {
    if (todoReloadTimer) clearTimeout(todoReloadTimer);
    todoReloadTimer = setTimeout(() => { todoReloadTimer = null; loadTodos(); }, 400);
  }

  /* Jump from this chat to its ticket — offered only where a board exists.
     A chat already ON a ticket opens that ticket; one that is not opens the
     board, which is where it would be put on one. The ticket rail can do
     both too, but only once opened: this lives in the header menu so the
     board is reachable without hunting for the right rail tab first. */
  const ticketModeOn = $derived(
    activeProjectId !== null &&
      projectOptions.some((p) => p.id === activeProjectId && p.ticketEnabled),
  );
  /* In the Team app the jump stays in Team (Team › Tickets); elsewhere it
     opens the project's board in Agents › Projects. */
  const ticketJump = $derived.by(() => {
    if (!ticketModeOn || activeProjectId === null) return undefined;
    return ticketJumpFor(base, activeProjectId, notesInfo?.ticket?.id, agentMode);
  });
  const openTicketPage = (id: string) => ticketJumpFor(base, activeProjectId ?? "", id, agentMode).onJump();

  /* Rehydrate a question that arrived while the tab was closed; never
   * clobber an ask already shown by a live SSE event. */
  function loadPendingAsk() {
    run(getAsks(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        const pending = res.pending[0];
        if (pending && !get(currentAsk)) showAsk(pending);
      })
      .catch(() => { /* non-fatal — live SSE still delivers new asks */ });
  }

  function loadProviderOptions() {
    run(getProviderOptions(base).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { providerOptions = res; })
      .catch(() => { providerOptions = []; });
  }

  /* The pickers' list is the caller's own projects; the chat's project is
     asked for by id on top, so a chat in a project reached through see-all
     or a tag still knows its board (ticketEnabled) and shows it as the
     current one. A project the caller cannot open stays out. */
  function loadProjectOptions(include: string | null) {
    run(getProjectOptions(base, include ? { include: [include] } : undefined).pipe(Effect.provide(WickClientLayer)))
      .then((res) => { projectOptions = res.filter((p) => !p.no_access); })
      .catch(() => { projectOptions = []; });
  }

  async function handleProviderChange(providerValue: string) {
    // Composer encodes a 3rd-level model pick as "type/name::modelID" (see
    // Composer.svelte's splitModelPin) — split it back out before sending.
    const sepIdx = providerValue.indexOf("::");
    const provider = sepIdx < 0 ? providerValue : providerValue.slice(0, sepIdx);
    const modelId = sepIdx < 0 ? undefined : providerValue.slice(sepIdx + 2);
    try {
      // In-place switch (same path as a "#codex" chat message): persists to
      // agents.json + kills the subprocess so the next message respawns with
      // the new provider. Session id is unchanged — no navigation. A single
      // system turn arrives over SSE (no assistant bubble).
      await run(
        switchProvider(base, sessionId, provider, modelId).pipe(Effect.provide(WickClientLayer)),
      );
      // Reflect the switch in both the composer selector and the header pill.
      activeProvider = provider;
      activeModelID = modelId ?? "";
      agentLabel = provider;
      // Refetch the authoritative history: the backend collapses back-to-back
      // switches on disk, so this replaces any stale switch bubbles still shown
      // from earlier live SSE turns with the pruned, canonical transcript.
      void loadConversation();
    } catch (e: unknown) {
      toastError(`Provider: ${e instanceof Error ? e.message : String(e)}`);
    }
  }

  async function handleProjectChange(projectId: string | null) {
    try {
      await run(
        moveProject(base, sessionId, projectId).pipe(Effect.provide(WickClientLayer)),
      );
      activeProjectId = projectId;
    } catch (e: unknown) {
      toastError(`Project: ${e instanceof Error ? e.message : String(e)}`);
    }
  }

  /* ── auto-scroll thread to bottom ─────────────────────────────── */
  /* Pin-to-bottom: while the reader is at the bottom, growth is followed;
     a gesture up releases it. The rules (and why a clamp or an iframe's
     scrollIntoView must not release it) live in threadStick.ts. */
  let showJumpBtn = $state(false);
  let scrollCtl: ThreadScroll | null = null;

  // Send, Jump to latest, Ctrl+↓, ask_user: glide down (instant under
  // prefers-reduced-motion). The open / view-switch landing is instant.
  function scrollToBottom() {
    if (detached || turnJump.busy()) return jumpToLatest();
    scrollCtl?.scrollToBottom({ smooth: true });
  }
  /* Jump to latest. Detached, that means leaving the jumped-to window:
     reload the latest one and land at its bottom. Either way the Back to
     reply chip is done. */
  function jumpToLatest() {
    // A lookup still out would re-detach the view the reader just left.
    turnJump.cancel();
    backTarget = null;
    if (!detached) {
      windowGen++;
      scrollCtl?.scrollToBottom({ smooth: true });
      return;
    }
    leaveDetached();
    void loadConversation();
    void tick().then(() => scrollCtl?.scrollToBottom());
  }

  $effect(() => {
    const el = threadEl;
    if (!el) return;
    function onScroll() {
      if (!backTarget || !el) return;
      const b = findTurnEl(backTarget.turnId);
      const r = b?.getBoundingClientRect();
      const v = el.getBoundingClientRect();
      const inView = !!r && r.bottom > v.top && r.top < v.bottom;
      if (!inView) backLeft = true;
      else if (backLeft) backTarget = null;
    }
    el.addEventListener("scroll", onScroll, { passive: true });
    return () => el.removeEventListener("scroll", onScroll);
  });

  $effect(() => {
    function onKeydown(e: KeyboardEvent) {
      if (e.ctrlKey && e.key === "ArrowDown") {
        e.preventDefault();
        scrollToBottom();
      } else if ((e.ctrlKey || e.metaKey) && (e.key === "b" || e.key === "B")) {
        e.preventDefault();
        toggleRail("files");
      }
    }
    window.addEventListener("keydown", onKeydown);
    return () => window.removeEventListener("keydown", onKeydown);
  });

  // Generic detail chips (rendered by richRender) bubble a `wick-detail-open`
  // event to the window; open the shared modal with its title + body. One
  // listener serves every chip in the thread — reusable by any feature that
  // emits a `detail` fence, not just compaction.
  $effect(() => {
    function onDetailOpen(e: Event) {
      const d = (e as CustomEvent).detail as { title?: string; body?: string } | undefined;
      if (d) showDetail({ title: d.title ?? "Details", body: d.body ?? "" });
    }
    window.addEventListener("wick-detail-open", onDetailOpen);
    return () => window.removeEventListener("wick-detail-open", onDetailOpen);
  });

  $effect(() => {
    if (!threadEl) return;
    const ctl = attachThreadScroll(threadEl, {
      onJump: (show) => { showJumpBtn = show; },
      onNearTop: () => loadOlderHistory(),
      onNearBottom: () => loadNewerHistory(),
    });
    scrollCtl = ctl;
    // The scroller is recreated whenever the conversation view is shown again
    // (switching tabs), so land at the bottom of the new one right away —
    // unless it shows a detached window, whose bottom is not the latest.
    if (untrack(() => detached)) ctl.hold(true);
    else ctl.scrollToBottom();
    return () => {
      ctl.destroy();
      if (scrollCtl === ctl) scrollCtl = null;
    };
  });

  $effect(() => {
    const _dep1 = turns.length;
    const _dep2 = live?.text?.length;
    const _dep3 = live?.blocks?.length;
    scrollCtl?.followIfStuck();
  });

  /* ── SCM island mount when source tab opens ───────────────────── */
  type WickSCMApi = {
    WickSCM?: {
      mount: (h: HTMLElement, o: { sessionID: string; mode: "sidebar"; onClose?: () => void }) => void;
      unmount: (h: HTMLElement) => void;
    };
  };

  function mountScmHost(host: HTMLElement) {
    const w = window as unknown as WickSCMApi;
    const capturedHost = host;
    const capturedSessionId = sessionId;
    let active = true;

    const doMount = async () => {
      try {
        if (scmAssetUrl && !w.WickSCM) {
          await new Promise<void>((resolve, reject) => {
            const s = document.createElement("script");
            s.type = "module";
            s.src = scmAssetUrl;
            s.onload = () => {
              if (w.WickSCM) resolve();
              else reject(new Error("WickSCM not installed"));
            };
            s.onerror = () => reject(new Error("failed to load scm bundle"));
            document.head.appendChild(s);
          });
        }
        if (active) {
          w.WickSCM?.mount(capturedHost, {
            sessionID: capturedSessionId,
            mode: "sidebar",
            onClose: () => { railTab = null; },
          });
          scmMounted = true;
        }
      } catch (_) { /* bundle load failure — island stays blank */ }
    };

    doMount();

    return () => {
      active = false;
      w.WickSCM?.unmount(capturedHost);
      scmMounted = false;
    };
  }

  $effect(() => {
    if (railTab !== "source" || !scmHostEl || !sessionId) return;
    return mountScmHost(scmHostEl);
  });

  $effect(() => {
    if (railTab !== "source" || !scmHostMobileEl || !sessionId) return;
    return mountScmHost(scmHostMobileEl);
  });

  /* ── file viewer ──────────────────────────────────────────────── */
  function openFileByPath(path: string) {
    if (!path) return;
    run(readFile(base, sessionId, path).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        viewerFile = res;
        viewerDirty = false;
      })
      .catch((e: unknown) => toastError(`Read: ${e instanceof Error ? e.message : String(e)}`));
  }

  function openFile(f: SessionFileEntry) {
    if (f.isDir) return;
    openFileByPath(f.path);
  }

  function handleViewerSave(content: string) {
    if (!viewerFile) return;
    const path = viewerFile.path;
    run(saveFile(base, sessionId, path, content).pipe(Effect.provide(WickClientLayer)))
      .then(() => {
        if (viewerFile) viewerFile = { ...viewerFile, content };
        viewerDirty = false;
      })
      .catch((e: unknown) => toastError(`Save: ${e instanceof Error ? e.message : String(e)}`));
  }

  /* Prompt for a name, validate it, create the entry, and expand the
   * parent dir on success (mirrors legacy context.js createEntry). */
  function createEntry(isDir: boolean, parentDir?: string) {
    const raw = prompt(isDir ? "Directory name:" : "File name:");
    if (raw === null) return;
    const name = raw.trim();
    if (!isValidFileName(name)) {
      toastError("Invalid name", "No slashes or '..'. Open the folder first to nest.");
      return;
    }
    const path = parentDir ? `${parentDir}/${name}` : name;
    run(createFile(base, sessionId, path, isDir).pipe(Effect.provide(WickClientLayer)))
      .then(() => {
        // Refresh only the level it landed in. A full reload would collapse
        // every open folder and lose the scroll position, which is a lot of
        // disruption for one new file.
        const dir = parentDir ?? "";
        if (parentDir) openDirs = { ...openDirs, [parentDir]: true };
        run(listFiles(base, sessionId, dir).pipe(Effect.provide(WickClientLayer)))
          .then((res) => {
            mergeFiles(res.files, dir);
            loadedDirs = { ...loadedDirs, [dir]: true };
          })
          .catch(() => loadFiles());
      })
      .catch((e: unknown) => toastError(`Create: ${e instanceof Error ? e.message : String(e)}`));
  }

  /* ── history pagination ───────────────────────────────────────── */
  // First load ships only the latest window; scrolling to the top pulls
  // older pages in. Keeps huge sessions from rendering thousands of turns.
  const HISTORY_PAGE = 20;
  let hasMoreHistory = $state(false);
  let loadingOlder = $state(false);
  /* The first history read is still out: the thread shows a loading state
     instead of the agent's "no messages yet" card. */
  let historyLoaded = $state(false);

  /* Refetch the persisted conversation so a just-completed turn picks up
     server-derived artifacts — the live SSE turn is built client-side and
     carries none. Fetches only the latest window; setHistory keeps any
     older pages already scrolled in. showError surfaces a toast only on
     the initial load. */
  function loadConversation(showError = false) {
    return run(getConversation(base, sessionId, { limit: HISTORY_PAGE }).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        // res.hasMore is relative to the WINDOW start, so it only describes
        // the thread when no older pages were scrolled in — i.e. when the
        // oldest loaded turn is the window's first turn (or nothing loaded).
        const oldestLoaded = turns[0]?.turn_id;
        thread.setHistory(res.turns);
        thread.cards.set(res.cards ?? {});
        if (!oldestLoaded || oldestLoaded === res.turns[0]?.turn_id) {
          hasMoreHistory = res.hasMore;
        }
      })
      .catch((e: unknown) => {
        // A chat the caller may not open (e.g. a shared agent's chat with
        // history off) is an expected state: the empty chat shows, no alert.
        if (showError && !noAccessError(e)) toastError(`History: ${e instanceof Error ? e.message : String(e)}`);
      })
      .finally(() => { historyLoaded = true; });
  }

  /* "Check again" on a remote turn. A reply the server kept in place of
     the timed-out turn says so in a toast, and the thread reloads to show
     it where the timeout was. */
  /* Cancel a message still queued behind the remote's running turn; the
     thread reloads to show it as cancelled. */
  async function remoteQueueCancel(queueId: string) {
    await runApi(cancelRemoteQueued(base, agentMode!.recheckAgentId!, sessionId, queueId));
    void loadConversation();
  }

  async function remoteRecheck() {
    const r = await runApi(recheckRemote(base, agentMode!.recheckAgentId!, sessionId));
    const msg = recheckToast(r);
    if (msg) {
      toastOk(msg);
      void loadConversation();
    }
    return r;
  }

  /* Pull one older page and keep the viewport anchored on the turn the
     user was looking at (prepending grows scrollHeight above it). */
  let olderInFlight: Promise<void> | null = null;
  let olderGen = 0;
  function loadOlderHistory(): Promise<void> {
    // A page already on its way is awaited, not skipped: the reply jump
    // waits on it instead of counting it as "nothing older".
    // A page for an older window (see windowGen) is neither awaited nor a
    // reason to wait: its answer is dropped.
    const gen = windowGen;
    if (olderInFlight && olderGen === gen) return olderInFlight;
    // Detached: page back from the jumped-to window, not the latest one.
    const inWindow = detached;
    if ((loadingOlder && olderGen === gen) || !(inWindow ? detachedHasMore : hasMoreHistory)) return Promise.resolve();
    // Old sessions can hold turns persisted before turn_id existed — skip
    // id-less turns (they can't anchor a `before` cursor) and local ones.
    const before = (inWindow ? detachedTurns : turns).find((t) => t.turn_id && !isLocalTurnId(t.turn_id))?.turn_id;
    if (!before) return Promise.resolve();
    loadingOlder = true;
    olderGen = gen;
    const el = threadEl;
    const prevHeight = el?.scrollHeight ?? 0;
    const prevTop = el?.scrollTop ?? 0;
    const p: Promise<void> = run(getConversation(base, sessionId, { limit: HISTORY_PAGE, before }).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        if (gen !== windowGen) return;
        if (inWindow) {
          detachedHasMore = res.hasMore;
          const have = new Set(detachedTurns.map((t) => t.turn_id).filter(Boolean));
          detachedTurns = [...res.turns.filter((t) => !t.turn_id || !have.has(t.turn_id)), ...detachedTurns];
        } else {
          hasMoreHistory = res.hasMore;
          thread.prependHistory(res.turns);
        }
        requestAnimationFrame(() => {
          if (el) {
            scrollCtl?.setTop(prevTop + (el.scrollHeight - prevHeight));
          }
        });
      })
      .catch((e: unknown) => {
        // Same as the first load: a chat the caller may no longer open is
        // an expected state, not an alert.
        if (gen === windowGen && !noAccessError(e)) toastError(`History: ${e instanceof Error ? e.message : String(e)}`);
      })
      .finally(() => {
        if (olderInFlight === p) { loadingOlder = false; olderInFlight = null; }
      });
    return (olderInFlight = p);
  }

  /* Detached only: pull the next page toward the latest turn (`after`).
     Appending below the viewport needs no anchoring. The page that
     reaches the latest turn closes the gap and re-attaches the thread. */
  let loadingNewer = $state(false);
  let newerInFlight: Promise<void> | null = null;
  let newerGen = 0;
  function loadNewerHistory(): Promise<void> {
    const gen = windowGen;
    if (newerInFlight && newerGen === gen) return newerInFlight;
    if (!detached || (loadingNewer && newerGen === gen) || !detachedHasMoreAfter) return Promise.resolve();
    const after = [...detachedTurns].reverse().find((t) => t.turn_id && !isLocalTurnId(t.turn_id))?.turn_id;
    if (!after) return Promise.resolve();
    loadingNewer = true;
    newerGen = gen;
    const p: Promise<void> = run(getConversation(base, sessionId, { limit: HISTORY_PAGE, after }).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        if (gen !== windowGen) return;
        const have = new Set(detachedTurns.map((t) => t.turn_id).filter(Boolean));
        detachedTurns = [...detachedTurns, ...res.turns.filter((t) => !t.turn_id || !have.has(t.turn_id))];
        detachedHasMoreAfter = res.hasMoreAfter;
        if (!res.hasMoreAfter) attachLatest();
      })
      .catch((e: unknown) => {
        if (gen === windowGen && !noAccessError(e)) toastError(`History: ${e instanceof Error ? e.message : String(e)}`);
      })
      .finally(() => {
        if (newerInFlight === p) { loadingNewer = false; newerInFlight = null; }
      });
    return (newerInFlight = p);
  }

  /* History re-read for a turn that ended without its `done` (see the
     lifecycle branch below). A `done`/`error` cancels it: that path reloads. */
  let settleReloadTimer: ReturnType<typeof setTimeout> | null = null;
  function cancelSettleReload() {
    if (settleReloadTimer !== null) { clearTimeout(settleReloadTimer); settleReloadTimer = null; }
  }
  function scheduleSettleReload() {
    cancelSettleReload();
    settleReloadTimer = setTimeout(() => {
      settleReloadTimer = null;
      void loadConversation();
    }, TURN_SETTLE_MS + 300);
  }

  /* ── SSE fan-out ──────────────────────────────────────────────── */
  function startSSE() {
    const stream = connectSession(base, sessionId);
    sseStream = stream;
    closeSSE = () => { sseStream = null; stream.close(); };

    stream.status.subscribe((s) => {
      // Back after a drop: sub_agent signals sent meanwhile are gone, so
      // re-read the rows once.
      if (isReconnect(sseStatus, s)) {
        scheduleSubAgentReload();
        loadTeamTasks();
        scheduleWorkspaceReload();
      }
      sseStatus = s;
    });

    stream.onEvent((ev) => {
      thread.handleEvent(ev);
      if (ev.type === "wait_state") waitState = parseWaitState(ev.data);
      else if (STREAM_OUTPUT.has(ev.type)) lastStreamAt = waitClock = Date.now();
      else if (ev.type === "lifecycle" && (ev.lifecycle === "idle" || ev.lifecycle === "killed")) waitState = null;

      if (ev.type === "ask_user") {
        try {
          showAsk(JSON.parse(ev.data ?? "{}"));
          // Detached, a live event only bumps the Jump to latest badge.
          setTimeout(() => { if (!detached) scrollToBottom(); }, 50);
        } catch (_) { /* skip */ }
      } else if (ev.type === "ask_user_resolved") {
        try { hideAsk(JSON.parse(ev.data ?? "{}")); } catch (_) { /* skip */ }
      } else if (ev.type === "approval_request") {
        try {
          const req = JSON.parse(ev.data ?? "{}");
          approvalError = "";
          showApproval(req);
          if (!approvalsTabPending.some((p) => p.id === req.id)) {
            approvalsTabPending = [...approvalsTabPending, req];
          }
          notify("Approval needed", req.cmd ?? "");
        } catch (_) { /* skip */ }
      } else if (ev.type === "approval_resolved") {
        try {
          const payload = JSON.parse(ev.data ?? "{}");
          hideApproval(payload);
          // Drop the row too, so the tab does not keep offering buttons
          // for a request the daemon has already decided.
          if (payload?.id) {
            approvalsTabPending = approvalsTabPending.filter((p) => p.id !== payload.id);
          }
        } catch (_) { /* skip */ }
      } else if (ev.type === "remote_queue") {
        // A message to a busy remote agent was queued, sent, forwarded or
        // cancelled; the mark is a stored turn, so reload to show it.
        void loadConversation();
      } else if (ev.type === "delivery") {
        // A reply's trip to Slack settled (sending → sent / failed). The
        // status is stamped on the turn server-side, so reload to show it.
        void loadConversation();
      } else if (ev.type === "group_turn") {
        // A ticket session's mention or another person's message is
        // answered by their own agent off this session's run (T12b): the
        // turn is stored, so reload to show it.
        void loadConversation();
      } else if (ev.type === "done" || ev.type === "error") {
        cancelSettleReload();
        void loadConversation();
        // A sub-agent's own lifecycle events are published on the CHILD's
        // session id, which this stream is not subscribed to. The leader's
        // end-of-turn is the reliable moment its delegations changed state,
        // so refresh the panel here as well as on lifecycle.
        scheduleSubAgentReload();
      } else if (ev.type === "tool_use" || ev.type === "tool_result") {
        // A delegation is made MID-TURN, and the leader emits no lifecycle
        // event while it keeps working — so without this the rail tab and
        // its badge did not appear until the turn ended or the page was
        // reloaded, which is precisely when you most want to see that
        // sub-agents are running.
        if (isDelegationTool(ev.tool_name)) scheduleSubAgentReload();
        // A checklist is written mid-turn. Without this the panel only
        // caught up when the turn ended — which is exactly the stretch
        // during which somebody wants to see what is being worked on.
        if (bareToolName(ev.tool_name ?? "") === "todo") scheduleTodoReload();
      } else if (ev.type === "todo") {
        // A checklist written from OUTSIDE the agent — a build script
        // reporting through the CLI channel. There is no tool call to notice
        // there, so without its own event the panel would sit on a stale
        // list until something unrelated triggered a fetch.
        scheduleTodoReload();
      } else if (ev.type === "workspace") {
        // A session connector was added, filled in, renamed or removed —
        // by the agent, another tab, or the idle sweeper.
        scheduleWorkspaceReload();
      } else if (ev.type === "team_task") {
        // A task this chat sent changed state (Needs you, a reply, …).
        const t = parseTeamTaskEvent(ev.data);
        if (t) {
          teamTasksSeq++;
          teamTasks = patchTeamTask(teamTasks, t);
        }
      } else if (ev.type === "sub_agent") {
        // A sub-agent started, stopped or finished a turn.
        scheduleSubAgentReload();
      } else if (ev.type === "lifecycle") {
        // The turn ended server-side. If its `done` never shows up, the
        // store closes the turn itself after TURN_SETTLE_MS; re-read history
        // then so the reply it committed is swapped for the persisted one.
        // A kill commits at once; an idle edge only matters while a turn is
        // still open here (the usual done-then-idle order leaves none).
        if (ev.lifecycle === "killed" || (ev.lifecycle === "idle" && (live !== null || typing.active))) scheduleSettleReload();
        else if (ev.lifecycle === "spawning" || ev.lifecycle === "working") cancelSettleReload();
        // A chat opened from a draft shows before its first message is
        // saved: once the turn is queued or spawning, that message exists.
        if ((ev.lifecycle === "spawning" || ev.lifecycle === "queued") && turns.length === 0) void loadConversation();
        scheduleProcessReload();
        scheduleSubAgentReload();
        scheduleFileReload();
      } else if (ev.type === "git_status") {
        try {
          const d = JSON.parse(ev.data ?? "{}") as {
            repos?: { rel: string; changed: number }[];
            active?: string;
          };
          if (Array.isArray(d.repos)) {
            scmChangedByRepo = Object.fromEntries(
              d.repos.map((r) => [r.rel, r.changed ?? 0]),
            );
            scmRepoOrder = d.repos.map((r) => r.rel);
          }
          if (typeof d.active === "string" && d.active !== scmSnapshotRepo) {
            // Not on the first snapshot: that one is the session opening,
            // not the repo moving under the user.
            if (scmSnapshotRepo) flashScmRepo();
            scmSnapshotRepo = d.active;
          }
        } catch (_) { /* skip */ }
        scheduleFileReload();
      }
    });
  }

  /* ── header actions ───────────────────────────────────────────── */
  function handleKill() {
    // Sub-agents keep their own cascade (server side); only working
    // teammates are offered here, since nothing else would stop them.
    confirmKill = { sid: sessionId, queued: false, teammates: busyTeammateCount };
  }

  // Cancel one in-flight connector run behind a running tool call (the ✕ on a
  // wick_execute card). The run finalizes "cancelled" server-side and the agent
  // gets an explicit cancelled tool result; the connector_run(finished) SSE
  // event clears the button.
  function handleCancelRun(runId: string) {
    run(cancelRun(base, sessionId, runId).pipe(Effect.provide(WickClientLayer)))
      .then(() => toastOk("Operation cancelled"))
      .catch((e: unknown) => toastError("Cancel failed", e instanceof Error ? e.message : String(e)));
  }

  // The ✕ on a tool running inside the provider CLI. wick has no handle on
  // that process — it lives inside claude/codex — so the honest options are
  // to stop the agent or to wait. Route it through the same confirm as the
  // header's Stop, with a line saying why the ✕ escalated.
  function handleStopFromTool() {
    confirmKill = {
      sid: sessionId,
      queued: false,
      note: "This tool is running inside the provider CLI, so wick cannot cancel it on its own — stopping the agent is what ends it.",
    };
  }

  /* The composer's Stop/Cancel. No confirm: it is there to cut off an
     agent that is wandering, and a dialog in the way defeats that — the
     chat history survives a stop and the next message resumes it. Busy
     sub-agents are the exception: stopping them too is a bigger call, so
     that one goes through the dialog. */
  const composerQueued = $derived(
    agentLifecycle.state === "queued" ||
      liveProcesses.some((p) => p.session_id === sessionId && p.lifecycle === "queued"),
  );
  /* Where a queued turn stands, for the composer's spinner: its place in
     the queue and how full the pool is. */
  const composerQueueLabel = $derived.by(() => {
    const w = waitState;
    if (!composerQueued || !w) return "";
    const parts: string[] = [];
    if (w.queue_pos > 0) parts.push(w.queue_len > 0 ? `#${w.queue_pos} of ${w.queue_len}` : `#${w.queue_pos}`);
    if (w.global_max > 0) parts.push(`${w.global_used}/${w.global_max} running`);
    else if (w.provider && w.max > 0) parts.push(`${w.used}/${w.max} running`);
    if (w.hold) parts.push("host busy");
    return parts.join(" · ");
  });
  const composerRunning = $derived(
    !composerQueued &&
      (typing.active || live !== null || agentLifecycle.state === "working" || agentLifecycle.state === "spawning"),
  );
  function handleStopFromComposer() {
    if (composerQueued) {
      confirmKill = { sid: sessionId, queued: true, quick: true };
      doKill();
      return;
    }
    if (busySubAgentCount > 0 || busyTeammateCount > 0) {
      confirmKill = { sid: sessionId, queued: false, subAgents: busySubAgentCount, teammates: busyTeammateCount, quick: true };
      return;
    }
    confirmKill = { sid: sessionId, queued: false, quick: true };
    doKill();
  }

  function doKill() {
    const target = confirmKill;
    confirmKill = null;
    if (!target) return;
    if (target.subAgents) stopAllSubAgents();
    if (target.teammates) stopWorkingTeammates();
    const action = target.queued
      ? dequeueProcess(base, target.sid)
      : killProcess(base, target.sid);
    run(action.pipe(Effect.provide(WickClientLayer)))
      .then(() => {
        // Kill succeeded server-side, but the lifecycle:idle/killed SSE
        // event that would normally clear "thinking…" can be lost — the
        // process may have already died silently before this click (an
        // idle-timeout race), or the SSE stream itself can drop the
        // message. Clear the panel's live/typing state directly so Kill
        // always has a visible effect instead of looking like a no-op.
        if (target.sid === sessionId && !target.queued) {
          thread.handleKilledLocally();
        }
        if (target.quick) toastOk(target.queued ? "Cancelled" : "Stopped");
        return loadProcesses();
      })
      .catch((e: unknown) => toastError(`Kill: ${e instanceof Error ? e.message : String(e)}`));
  }

  async function handleDelete() {
    try {
      await run(deleteSession(base, sessionId).pipe(Effect.provide(WickClientLayer)));
      // push("/") is the /sessions list — outside the Agents app.
      if (agentMode) agentMode.onDeleted?.();
      else push("/");
    } catch (e: unknown) {
      toastError(`Delete: ${e instanceof Error ? e.message : String(e)}`);
    }
  }

  /* ── actioncard postback ──────────────────────────────────────── */
  /* A click on an agent's actioncard. The server records it as a user turn
     and pushes a `postback` event that locks the card in every tab; a 409
     means another click or a final version got there first, so the card
     state is refreshed instead of shouting. */
  async function handleCardAction(cardId: string, value: string, label: string) {
    const res = await Effect.runPromise(
      Effect.either(sendPostback(base, sessionId, { card_id: cardId, value }).pipe(Effect.provide(WickClientLayer))),
    );
    if (Either.isRight(res)) {
      thread.cards.update((c) => lockCard(c, res.right.postback ?? { card_id: cardId, value, label }));
      return;
    }
    const err = res.left;
    if (err instanceof APIError && err.status === 409) {
      toastWarn("That card was already answered — refreshed.");
      void loadConversation();
      return;
    }
    toastError(`Card: ${err instanceof Error ? err.message : String(err)}`);
  }

  /* An approval_request card's button. Same gate as the modal: a 410 means
     it was already decided (here, in the modal or another tab) or expired. */
  async function handleApprovalCard(approvalId: string, decision: "accept" | "accept_for_session" | "decline") {
    const res = await Effect.runPromise(
      Effect.either(decideApprovalCard(base, sessionId, approvalId, { decision }).pipe(Effect.provide(WickClientLayer))),
    );
    if (Either.isRight(res)) {
      hideApproval({ id: approvalId });
      approvalsTabPending = approvalsTabPending.filter((p) => p.id !== approvalId);
      return;
    }
    const err = res.left;
    if (err instanceof APIError && err.status === 410) {
      toastWarn("That approval is no longer pending.");
      void loadConversation();
      return;
    }
    toastError(`Approval: ${err instanceof Error ? err.message : String(err)}`);
  }

  /* ── ask / approval handlers ──────────────────────────────────── */
  async function handleAskSubmit(answer: AskAnswer) {
    hideAsk();
    try {
      await run(answerAsk(base, sessionId, answer).pipe(Effect.provide(WickClientLayer)));
    } catch (e: unknown) {
      toastError(`Answer: ${e instanceof Error ? e.message : String(e)}`);
    }
  }

  // Which pending row (if any) has its note field open, and the text in
  // it. Keyed by request id so a note typed for one row can't be sent
  // against another.
  let tabNoteFor = $state("");
  let tabNote = $state("");

  function sendTabGuide(req: import("../types/agents.js").ApprovalRequest) {
    const trimmed = tabNote.trim();
    if (!trimmed) return;
    tabNoteFor = "";
    tabNote = "";
    void handleApprovalDecide("guide", trimmed, req);
  }

  // reason carries a "guide" decision's correction back to the agent.
  // req is explicit so the Approvals tab can decide a row that is not the
  // one in the modal; it defaults to the modal's own request.
  async function handleApprovalDecide(
    decision: ApprovalDecision,
    reason?: string,
    req?: import("../types/agents.js").ApprovalRequest,
  ) {
    const approval = req ?? get(currentApproval);
    if (!approval) return;
    approvalError = "";
    hideApproval({ id: approval.id });
    try {
      await run(
        sendApprovalDecision(base, sessionId, {
          id: approval.id,
          decision,
          match_key: approval.match_key,
          ...(reason ? { reason } : {}),
        }).pipe(Effect.provide(WickClientLayer))
      );
      approvalsTabPending = approvalsTabPending.filter((p) => p.id !== approval.id);
    } catch (e: unknown) {
      const msg = e instanceof Error ? e.message : String(e);
      // Expired requests stay closed. Reopening one would leave a modal
      // whose every button re-POSTs a dead id for another 410, escapable
      // only by reloading the page.
      if (isExpiredApprovalError(e)) {
        approvalsTabPending = approvalsTabPending.filter((p) => p.id !== approval.id);
        toastWarn("Approval expired — the command was blocked. Ask the agent to retry it.");
        return;
      }
      approvalError = msg;
      // Only the modal reopens on a retryable failure; a tab row keeps
      // its own buttons and needs no modal.
      if (!req) showApproval(approval);
      else toastError(`Approval: ${msg}`);
    }
  }

  /* ── send message ─────────────────────────────────────────────── */
  /* opts.reply: only the composer's own Send answers the chip. Continue,
     Compact and `send:` commands go out as plain messages and leave the
     chip in place for what the person is typing. */
  async function handleSend(msg: { text: string; files: File[] }, opts: { reply?: boolean } = {}) {
    // A /compact the provider cannot act on never becomes a message.
    // The server refuses it too, but only the composer can stop the
    // user watching a command they typed sit there doing nothing — so
    // open the panel, which says why in full.
    if (
      msg.files.length === 0 &&
      bareSlashCommand(msg.text) === "compact" &&
      contextData?.can_compact === false
    ) {
      openContextPopover();
      return;
    }
    const optimisticAttachments = msg.files.map((f) => ({
      name: f.name,
      stored_name: f.name,
      url: URL.createObjectURL(f),
      mime: f.type || "application/octet-stream",
      size: f.size,
    }));
    const reply = opts.reply ? replyTarget : null;
    const localId = thread.appendUserTurn(
      msg.text,
      optimisticAttachments,
      reply ? { turn_id: reply.turnId, author: reply.author, excerpt: reply.excerpt } : undefined,
    );
    scrollToBottom();
    try {
      const res = await run(sendMessage(base, sessionId, reply ? { ...msg, reply_to: reply.turnId } : msg).pipe(Effect.provide(WickClientLayer)));
      // The bubble takes the id the server stored it under, so it can be
      // replied to straight away.
      if (localId && res?.turn_id) thread.renameTurn(localId, res.turn_id);
      // Only the reply that went out is cleared: one picked meanwhile stays.
      if (reply && replyTarget === reply) replyTarget = null;
    } catch (e: unknown) {
      toastError(`Send: ${e instanceof Error ? e.message : String(e)}`);
    }
  }

  /* ── fresh data on open and close ──
     Every change of the open panel re-fetches the panel(s) it touched —
     whatever changed it: a strip click, the close button, Escape, or a panel
     opening itself. Watching railTab rather than each button is what makes
     that "whatever". The loaders are called untracked so this effect depends
     on railTab alone, and none of them writes railTab, so it cannot loop. */
  const railRefresh: Record<RefreshableRailTab, () => void> = {
    subagents: () => loadSubAgents(),
    ticket: () => loadTicket(),
    notes: () => loadTicket(),
    process: () => loadProcesses(),
    scheduled: () => loadSchedules(),
  };
  let railTabPrev: RailTab | null = null;
  $effect(() => {
    const next = railTab;
    untrack(() => {
      const prev = railTabPrev;
      railTabPrev = next;
      const targets = railRefreshTargets(prev, next);
      // Ticket and Notes share one loader: switching between them is one call.
      const ran = new Set<() => void>();
      for (const t of targets) {
        const fn = railRefresh[t];
        if (t === "notes" && targets.includes("ticket")) continue;
        if (!ran.has(fn)) { ran.add(fn); fn(); }
      }
    });
  });

  /* ── rail toggle ──────────────────────────────────────────────── */
  function toggleRail(tab: RailTab) {
    // The Browser button docks a floating/fullscreen browser back into the
    // panel instead of closing it.
    if (tab === "browser" && browserDetached) {
      browserView = "docked";
      return;
    }
    railTab = railTab === tab ? null : tab;
    // Opening Config always re-reads it: a base connector edited in the
    // admin pages publishes nothing to this session.
    if (railTab === "workspace") loadWorkspace();
    // Any deliberate click hands the rail back to the user, so a finishing
    // checklist no longer closes it under them.
    todosAutoOpened = false;
  }

  // The host's rail button. The count it starts at is not a press: the
  // view is re-mounted per conversation with the host's running count.
  let railTogglesSeen = untrack(() => railToggle);
  let railLastTab: RailTab | null = null;
  $effect(() => {
    if (railTab !== null) railLastTab = railTab;
  });
  $effect(() => {
    const n = railToggle;
    if (n === railTogglesSeen) return;
    railTogglesSeen = n;
    untrack(() => {
      if (railTab !== null) { railTab = null; return; }
      const shown = railTabs.map((t) => t.id);
      const next = railLastTab && shown.includes(railLastTab) ? railLastTab : shown[0];
      if (next) toggleRail(next);
    });
  });
  $effect(() => {
    const open = railTab !== null;
    untrack(() => onRailChange?.(open));
  });

  // When a panel opens (via a `/` command or a tab click), move focus into it so
  // it's immediately keyboard-navigable and Esc feels natural.
  $effect(() => {
    if (railTab === null) return;
    queueMicrotask(() => scmSideEl?.focus());
  });

  // Refresh the file tree when the context panel opens — SSE-driven reloads are
  // skipped while it's closed, so pick up any files written meanwhile.
  $effect(() => {
    if (railTab === "files") reloadFilesSilently();
  });

  // Esc closes the open side panel — "sat set". Guarded on defaultPrevented so
  // an Esc already consumed by a higher overlay (command menu, picker, file
  // viewer) doesn't also close the panel.
  $effect(() => {
    function onKey(e: KeyboardEvent) {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      if (railTab !== null) { e.preventDefault(); railTab = null; }
    }
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  /* ── mount/unmount ────────────────────────────────────────────── */
  onMount(() => {
    // htmlfile fences in the transcript resolve their path against this base +
    // session; set it before the first enrich pass runs (loadConversation).
    setFileContext(base, sessionId);
    loadConversation(true);

    // The SCM panel lives in its own bundle; it announces a repo switch
    // on the window (and via localStorage for other tabs).
    const onScmRepo = (e: Event) => {
      scmActiveRepo = String((e as CustomEvent).detail ?? "");
    };
    const onScmStorage = (e: StorageEvent) => {
      if (e.key === `wick.scm.activeRepo.${sessionId}`) scmActiveRepo = e.newValue ?? "";
    };
    window.addEventListener("wick:scm-active-repo", onScmRepo);
    window.addEventListener("storage", onScmStorage);
    scmCleanup = () => {
      window.removeEventListener("wick:scm-active-repo", onScmRepo);
      window.removeEventListener("storage", onScmStorage);
    };

    run(getSessionMeta(base, sessionId).pipe(Effect.provide(WickClientLayer)))
      .then((res) => {
        title = res.label || res.id;
        agentLabel = res.active_agent || "";
        activeProvider = res.provider || res.active_agent || null;
        activeModelID = res.model_id || "";
        activeProjectId = res.project_id || null;
        readOnly = !!res.read_only;
        loadProjectOptions(activeProjectId);
        // The widget CSP arrives with meta, which can land AFTER the first
        // artifacts have mounted under the blocked fallback. Artifacts
        // subscribe to this policy and rebuild their srcdoc when it changes,
        // so the transcript still renders immediately and widgets pick up the
        // real policy as soon as it is known.
        setWidgetPolicy(res.widget);
      })
      .catch(() => {
        title = sessionId;
        // No meta, no read-only claim: the composer stays on and the
        // server's 403 refuses a send to someone else's chat. Failing
        // closed would lock the caller's OWN chat on a passing error.
        readOnly = false;
        loadProjectOptions(null);
      });

    // A bookmarked sub-agent URL redirects here as
    // ?rail=subagents&sub=<childSessionId>. Honour it so the link lands on
    // that child's row rather than a plain conversation view.
    try {
      const q = new URLSearchParams(window.location.search);
      if (q.get("rail") === "subagents") {
        railTab = "subagents";
        selectedSubAgent = q.get("sub");
      }
    } catch (_) { /* no query string — nothing to restore */ }

    startSSE();
    loadFiles();
    loadProcesses();
    loadSubAgents();
    loadAgentMessages();
    loadAgentRoles();
    loadWorkspace();
    loadSchedules();
    loadTicket();
    loadTodos();
    loadProviderOptions();
    // loadProjectOptions runs once meta names the chat's project.
    loadPendingAsk();
    // The Browser rail tab only appears if there's an enabled playwright_browser
    // instance to drive. Best-effort: on any error, leave it hidden.
    run(listBrowserInstances().pipe(Effect.provide(WickClientLayer)))
      .then((rows) => { hasBrowserInstance = rows.some((r) => !r.disabled); })
      .catch(() => { hasBrowserInstance = false; });
    // No interval polling for /processes: the SSE `lifecycle` event already
    // fires whenever a process starts/stops, and triggers a (debounced)
    // loadProcesses(). Polling on top of that just stacked redundant fetches.

    // A backgrounded tab (or a downed/restarted server) can leave the stream
    // stalled. On return-to-foreground or network-restore, nudge it to
    // reconnect + replay, and re-pull the authoritative conversation so the
    // panel un-sticks without a manual reload.
    document.addEventListener("visibilitychange", handleResync);
    window.addEventListener("online", handleResync);
  });

  function handleResync() {
    if (document.visibilityState !== "visible") return;
    sseStream?.resync();
    void loadConversation();
    scheduleProcessReload();
    scheduleSubAgentReload();
    loadTeamTasks();
  }

  onDestroy(() => turnJump.dispose());
  onDestroy(() => {
    cancelSettleReload();
    scmCleanup?.();
    if (scmPulseTimer !== null) clearTimeout(scmPulseTimer);
    if (fileReloadTimer !== null) clearTimeout(fileReloadTimer);
    if (processReloadTimer !== null) clearTimeout(processReloadTimer);
    document.removeEventListener("visibilitychange", handleResync);
    window.removeEventListener("online", handleResync);
    closeSSE?.();
    unsubTurns();
    unsubCards();
    unsubLive();
    unsubTyping();
    unsubLifecycle();
    unsubTurnClock();
    unsubContextUsed();
    unsubMeta();
  });

  // True once we confirm an enabled playwright_browser instance exists; gates
  // the Browser rail tab (hidden when there's nothing to drive).
  let hasBrowserInstance = $state(false);

  const railTabsAll: { id: RailTab; label: string; icon: string }[] = [
    {
      // The Team tasks this chat sent (team_message), apart from the
      // Sub-agents tab: these are teammates' turns, answerable from here.
      id: "tasks",
      label: "Tasks",
      icon: '<rect x="2.5" y="2.5" width="11" height="11" rx="2" stroke-linejoin="round"></rect><path d="M5 8l2 2 4-4.5" stroke-linecap="round" stroke-linejoin="round"></path>',
    },
    {
      id: "subagents",
      label: "Sub-agents",
      icon: '<circle cx="8" cy="4" r="2.5"></circle><circle cx="3.5" cy="12" r="2"></circle><circle cx="12.5" cy="12" r="2"></circle><path d="M8 6.5v2M8 8.5H4.5a1 1 0 00-1 1v.5M8 8.5h3.5a1 1 0 011 1v.5" stroke-linecap="round" stroke-linejoin="round"></path>',
    },
    {
      // Every session: where it lives, which agents answer, who wrote.
      id: "session",
      label: "Session",
      icon: '<circle cx="6" cy="5.5" r="2.25"></circle><path d="M2 13c0-2.2 1.8-3.75 4-3.75S10 10.8 10 13" stroke-linecap="round"></path><circle cx="11.25" cy="6" r="1.75"></circle><path d="M11 9.4c1.7.1 3 1.4 3 3.1" stroke-linecap="round"></path>',
    },
    {
      id: "ticket",
      label: "Ticket",
      icon: '<path d="M2 6a1 1 0 011-1h10a1 1 0 011 1v1.5a1.5 1.5 0 000 3V12a1 1 0 01-1 1H3a1 1 0 01-1-1v-1.5a1.5 1.5 0 000-3V6z" stroke-linejoin="round"></path><path d="M9.5 5v1.2M9.5 7.7v1.2M9.5 10.4V12" stroke-linecap="round"></path>',
    },
    {
      // Notes are their OWN rail, not part of the ticket one: they work on a
      // chat with no ticket at all. A ticket only decides whose notes these
      // are, which the Notes panel states in a line.
      id: "notes",
      label: "Notes",
      icon: '<path d="M4 2.5h8v11H4z" stroke-linejoin="round"></path><path d="M6 5.5h4M6 8h4M6 10.5h2.5" stroke-linecap="round"></path>',
    },
    {
      // Todos live in their own tab rather than inside Context: they are the
      // one thing in this rail that changes minute to minute. Named after the
      // tool and the endpoint — todo / /todos — so the thing on screen and
      // the thing in the API are obviously the same thing.
      id: "todos",
      label: "Todo",
      icon: '<path d="M5.5 4.5h7M5.5 8h7M5.5 11.5h4" stroke-linecap="round"></path><path d="M2.5 4.5l1 1 1.5-2M2.5 8l1 1 1.5-2" stroke-linecap="round" stroke-linejoin="round"></path>',
    },
    {
      // Labelled "Files" even though the id stays `context`: what it shows is
      // the session folder — a file tree with counts — and "Context" is now
      // spoken for by the model's context window, which is a different thing
      // entirely. The id is load-bearing (persisted last-open tab), so it
      // outlives the label.
      id: "files",
      label: "Files",
      icon: '<path d="M2 4a1 1 0 011-1h3l2 2h5a1 1 0 011 1v6a1 1 0 01-1 1H3a1 1 0 01-1-1V4z" stroke-linejoin="round"></path>',
    },
    {
      id: "process",
      label: "Process",
      icon: '<rect x="2" y="2" width="12" height="12" rx="1.5" stroke-linejoin="round"/><path d="M5 8h6M5 5.5h4M5 10.5h3" stroke-linecap="round"/>',
    },
    {
      id: "workspace",
      label: "Workspace",
      icon: '<circle cx="8" cy="8" r="2"></circle><path d="M8 1.5v2M8 12.5v2M1.5 8h2M12.5 8h2M3.4 3.4l1.4 1.4M11.2 11.2l1.4 1.4M12.6 3.4l-1.4 1.4M4.8 11.2l-1.4 1.4" stroke-linecap="round"></path>',
    },
    {
      id: "scheduled",
      label: "Scheduled",
      icon: '<circle cx="8" cy="9" r="5.5"></circle><path d="M8 6v3l2 1.5M8 1.5h0M3 2.5L1.5 4M13 2.5L14.5 4" stroke-linecap="round" stroke-linejoin="round"></path>',
    },
    {
      id: "browser",
      label: "Browser",
      icon: '<circle cx="8" cy="8" r="6.5"></circle><path d="M1.5 8h13M8 1.5c1.8 1.7 2.8 4 2.8 6.5S9.8 12.8 8 14.5C6.2 12.8 5.2 10.5 5.2 8S6.2 3.2 8 1.5z" stroke-linecap="round" stroke-linejoin="round"></path>',
    },
    {
      id: "source",
      label: "Source",
      icon: '<circle cx="4" cy="4" r="1.5"></circle><circle cx="4" cy="12" r="1.5"></circle><circle cx="12" cy="5" r="1.5"></circle><path d="M4 5.5v5M5.5 4H9a2 2 0 012 2v0" stroke-linecap="round"></path>',
    },
  ];

  // Drop the Browser tab until an enabled playwright_browser instance is known,
  // and the Sub-agents tab until this session has actually delegated. The
  // Sub-agents filter uses the TOTAL count, not the live one, so finished
  // results stay reachable after every sub-agent has returned.
  /* Whether the Ticket tab is in the strip at all. It is also what decides
     the Notes tab's fate: when tickets are on, the Ticket panel already
     shows the description AND the notes, so a second tab holding the same
     notes was two doors into one room — you opened Ticket to read the ask,
     then Notes to read the answer, both of which were already on the first
     one. With tickets off there is no Ticket tab and Notes stands alone,
     which is the case it was built for. */
  const ticketTabShown = $derived(
    notesInfo !== null &&
      activeProjectId !== null &&
      (notesInfo.ticket_enabled !== false || notesInfo.ticket != null),
  );

  /* The Team app's rail footer: says the missing tabs were withheld from
     the agent, so their absence does not read as a fault. */
  const railHiddenNote = $derived(agentMode ? (agentMode.railNote ?? hiddenTabNote(agentMode.hideTabs)) : "");

  const railTabs = $derived(
    railTabsAll.filter(
      (t) =>
        // An agent whose feature is off loses the tab outright.
        !(agentMode?.hideTabs ?? []).includes(t.id) &&
        (t.id !== "browser" || hasBrowserInstance) &&
        // Hidden until there is something to show, then it appears on its
        // own — the badge promotes it into the strip from there.
        (t.id !== "todos" || todosActive !== null || todosHistory.length > 0) &&
        (t.id !== "subagents" || subAgents.length > 0 || teamTasks.length > 0) &&
        (t.id !== "tasks" || teamTasks.length > 0) &&
        // Notes need nothing but a reachable scope — and no Ticket tab to
        // have absorbed them.
        (t.id !== "notes" || (notesInfo !== null && !ticketTabShown)) &&
        // The Ticket tab also needs the project to actually run tickets.
        // Offering to file one on a board nobody turned on produces a ticket
        // no board will ever show. A session already ON a ticket keeps the
        // tab whatever the setting says — tickets can be switched off after
        // the fact, and that must not strand the ones already filed.
        (t.id !== "ticket" || ticketTabShown) &&
        // The Session tab reads the session's info off the notes reply.
        (t.id !== "session" || notesInfo !== null),
    ),
  );

  /* ── rail layout: order, how many in the strip, the rest under More ──
     The rail has outgrown a fixed strip, so the arrangement is the user's
     and is saved to their profile. Loaded once; saved (debounced) on every
     change so reordering does not fire a request per click. */
  /* The saved layout comes with the page, so the strip is right on the first
     frame instead of painting the default and collapsing once a fetch lands.
     One record, one owner — the profile: the shell inlines it, writes go
     through the API, and a shell that did not carry it falls back to asking. */
  const inlinedRailPrefs = railPrefsFromPage(document.getElementById("app"));
  let railPrefs = $state<RailPrefs>(inlinedRailPrefs ?? emptyRailPrefs);
  $effect(() => {
    if (inlinedRailPrefs !== null) return;
    run(getRailPrefs(base).pipe(Effect.provide(WickClientLayer)))
      .then((p) => { railPrefs = parseRailPrefs(p); })
      .catch(() => { /* defaults are fine — an older server has no endpoint */ });
  });

  let railSaveTimer: ReturnType<typeof setTimeout> | undefined;
  function persistRail() {
    clearTimeout(railSaveTimer);
    railSaveTimer = setTimeout(() => {
      run(saveRailPrefs(base, { order: railPrefs.order, hidden: railPrefs.hidden })
        .pipe(Effect.provide(WickClientLayer)))
        .catch(() => { /* a layout preference is not worth interrupting for */ });
    }, 500);
  }

  function moveRailTab(id: string, delta: number) {
    railPrefs = { ...railPrefs, order: moveInOrder(railOrderBase(), id, delta) };
    persistRail();
  }

  /* A drag lands at an absolute position rather than swapping its way there.
     Order only — whether a tab is folded is its own choice now, so dragging
     one past another no longer hides it as a side effect. */
  function reorderRailTab(id: string, to: number) {
    railPrefs = { ...railPrefs, order: reorderTo(railOrderBase(), id, to) };
    persistRail();
  }

  /* Reordering acts on the full list, so a first-time drag has something to
     reorder: seed the saved order from what is on screen. */
  function railOrderBase(): string[] {
    return railPrefs.order.length > 0 ? railPrefs.order : railOrdered.map((t) => t.id);
  }

  /* Dragging in the strip itself, so rearranging the rail does not require
     finding the arrange panel first. A tab dropped on another takes that
     one's place in the FULL order — the strip shows a promoted subset, so
     acting on strip indices would move tabs somewhere they were not aimed. */
  let railDragId = $state<string | null>(null);
  function startRailDrag(e: DragEvent, id: string) {
    railDragId = id;
    e.dataTransfer?.setData("text/plain", "railtab:" + id);
    if (e.dataTransfer) e.dataTransfer.effectAllowed = "move";
  }
  /* A tab dropped on a strip tab takes that one's place. When it came from
     "More" the same drop also unfolds it: the gesture said "put it here",
     and leaving it hidden would make the drop look like it failed. */
  function dropRailOn(targetId: string) {
    const id = railDragId;
    railDragId = null;
    if (id === null || id === targetId) return;
    const order = railOrderBase();
    const to = order.indexOf(targetId);
    if (to < 0) return;
    setRailHidden(id, false);
    reorderRailTab(id, to);
  }

  /* Folding is per tab: hiding Browser says nothing about how many tabs you
     want, and a count moved whichever tab happened to sit at that position.

     The first edit writes out the resolved default, turning "never arranged"
     into an explicit list — otherwise toggling one tab would also re-fold
     whatever the default happened to cover, which is not what was clicked. */
  function toggleRailHidden(id: string) {
    railPrefs = { ...railPrefs, hidden: toggleHidden(railHidden, id) };
    persistRail();
  }

  function setRailHidden(id: string, hidden: boolean) {
    if (railHidden.includes(id) === hidden) return;
    toggleRailHidden(id);
  }

  const railOrdered = $derived(orderTabs(railTabs, railPrefs.order));
  /* An unarranged rail folds everything past the first few, so it arrives
     short instead of running the height of the window and asking to be
     tidied. Resolved against the tabs present now, not stored, so a tab
     added since the last visit folds rather than appearing unbidden. */
  const railHidden = $derived(resolveHidden(railPrefs, railOrdered));

  /* "Loud" = carries a badge or is working. Those are promoted into the
     strip: a count nobody can see is worse than a shifted position. */
  const railSplit = $derived(
    splitRail(
      railOrdered,
      railHidden,
      (id) => railCount(id as RailTab) > 0 || railBusy(id as RailTab),
      railTab,
    ),
  );

  /* Measured tab heights, kept per id and NOT cleared when a tab folds away.
     A dropped tab whose height went unknown again would be re-added on the
     next pass, measured, dropped — the strip would flicker. Remembering it
     makes the fit decide the same thing every time. */
  let railTabH = $state<Record<string, number>>({});
  function measureRailTab(node: HTMLElement, id: string) {
    const read = () => {
      const h = node.offsetHeight;
      if (h > 0 && railTabH[id] !== h) railTabH = { ...railTabH, [id]: h };
    };
    read();
    return { update: read };
  }
  /* The "More" button sits below the tabs and is never folded, so its height
     comes out of the budget before anything is fitted. Shorter in icons
     mode, where no "More" runs under the dots. */
  /* Icons only is the default: only an explicit true prints the labels. */
  const railLabels = $derived(railPrefs.labels === true);
  const RAIL_MORE_H = $derived(railLabels ? 44 : 37);
  const railBudget = $derived(railViewH > 0 ? railViewH * RAIL_FILL - RAIL_MORE_H : 0);
  /* What the window can hold, on top of what the user chose to fold. This is
     a display override like badge promotion: nothing is saved, so the tabs
     return on their own once there is room. */
  const railFit = $derived(
    fitStrip(
      railOrdered,
      railSplit,
      (id) => railTabH[id] ?? (railLabels ? RAIL_TAB_FALLBACK_H : RAIL_ICON_TAB_FALLBACK_H),
      railBudget,
      railTab,
    ),
  );
  const hiddenCount = $derived(
    railFit.overflow.reduce((sum, t) => sum + railCount(t.id as RailTab), 0),
  );
  const hiddenBusy = $derived(railFit.overflow.some((t) => railBusy(t.id as RailTab)));
  // Close the Notes panel if notes stop being reachable.
  $effect(() => {
    if ((railTab === "ticket" || railTab === "notes") && notesInfo === null) railTab = null;
  });
  // Notes was the last-open tab and this project runs tickets: the notes did
  // not go anywhere, they are on the Ticket panel. Land there rather than on
  // a closed rail, which would read as the tab having been taken away.
  $effect(() => {
    if (railTab === "notes" && ticketTabShown) railTab = "ticket";
  });
  // If the Browser panel is open but its tab just disappeared, close the panel.
  $effect(() => {
    if (railTab === "browser" && !hasBrowserInstance) railTab = null;
  });
  // Same for Sub-agents: without this the panel is orphaned when the last
  // sub-agent row goes away.
  $effect(() => {
    if (railTab === "subagents" && subAgents.length === 0 && teamTasks.length === 0) railTab = null;
    if (railTab === "tasks" && teamTasks.length === 0) railTab = null;
  });

  const sideOpen = $derived(railTab !== null);

  const filesCount = $derived(filesVal.filter((f) => !f.isDir).length);
  // Idle-fallback rows (kind === "idle") carry only the provider/agent name
  // for the composer toolbar — they are not real processes, so exclude them
  // from the process panel and the "Process N" rail badge. A session whose
  // subprocess was killed/exited falls back to an idle row, which drops both
  // the card and the count instead of lingering as a stale "dead" entry.
  const liveProcesses = $derived(filterLiveProcesses(processes));
  const processCount = $derived(liveProcesses.length);
  const workspaceCount = $derived(wsInstances.length);
  const scheduledCount = $derived(schedules.filter((s) => (s.status === "pending" || s.status === "active") && !s.paused).length);
  // Badge counts LIVE sub-agents only. Using the total would leave the
  // badge stuck at "3" after everything finished; the tab itself stays
  // visible on the total so results remain readable.
  const subAgentCount = $derived(liveSubAgents(subAgents).length);
  /* Notes the agent can actually see. Hidden ones are excluded: the badge
     answers "how much is on this chat's record", and a note deliberately
     kept from the agent is not part of that answer — nor should hiding one
     leave the count unchanged, which would make the control look inert. */
  const noteCount = $derived((notesInfo?.notes ?? []).filter((n) => !n.hidden).length);

  /* Whether a rail has work running behind a closed panel.

     The badge alone cannot say this: "2" reads the same whether both
     sub-agents are grinding away or both are queued behind a slot. A
     spinning ring on the tab is the only thing that tells you something
     is happening on a rail you are not looking at. */
  // How many are actually producing output, not merely unfinished. Drives
  // both the rail's spinning ring and the header badge, so the two can
  // never disagree about whether anything is running.
  const busySubAgentCount = $derived(
    subAgents.filter((s) => isSubAgentWorking(s.status, s.lifecycle)).length,
  );
  const subAgentsBusy = $derived(busySubAgentCount > 0);
  // Teammates this chat waits on (per handle): header chip, tray, Stop.
  const busyTeammateCount = $derived(workingTeammates(teamTasks).length);
  const stopPrompt = $derived(confirmKill && !confirmKill.queued ? stopDialog(confirmKill.subAgents ?? 0, confirmKill.teammates ?? 0) : null);
  /* The tab's accessible name, and its only tooltip: the custom one in
     icons mode, the native title in labels mode. Source carries its repo
     here rather than in a title of its own, which stacked a second tooltip
     on top of this one. */
  function railName(tab: { id: RailTab; label: string }): string {
    if (tab.id === "tasks") return railTabName(tab.label, tasksBadge.count, tasksBadge.needsInput);
    if (tab.id === "source") return railTabName(tab.label, 0, 0, [scmSnapshotRepo]);
    if (railBusy(tab.id)) return railTabName(tab.label, 0, 0, ["working"]);
    return tab.label;
  }

  function railBusy(id: RailTab): boolean {
    if (id === "tasks") return tasksBadge.working;
    return id === "subagents" && subAgentsBusy;
  }

  const openTodoCount = $derived(
    todosActive ? Math.max(0, todosActive.total - todosActive.completed) : 0,
  );
  function railCount(id: RailTab): number {
    if (id === "todos") return openTodoCount;
    if (id === "notes") return noteCount;
    // The Ticket tab wears the note badge once it holds the notes: the count
    // is the reason anyone opens it, and dropping the badge with the Notes
    // tab would hide that anything had been written.
    if (id === "ticket" && ticketTabShown) return noteCount;
    if (id === "files") return filesCount;
    if (id === "process") return processCount;
    if (id === "workspace") return workspaceCount;
    if (id === "scheduled") return scheduledCount;
    if (id === "subagents") return subAgentCount;
    if (id === "tasks") return tasksBadge.count;
    if (id === "session") return repliers.length;
    return 0;
  }
</script>

{#snippet lockedSessionFields()}
  {#if sessionFields}<SessionFieldChips fields={sessionFields.fields} values={sessionFields.values} locked />{/if}
{/snippet}

<!-- The Slack reply-mode button (hidden for any session that is no Slack
     channel thread), then the session's locked fields. -->
{#snippet composerToolbarExtra()}
  <ListenModeButton {base} {sessionId} />
  {#if sessionFields && sessionFields.fields.length > 0}{@render lockedSessionFields()}{/if}
{/snippet}

{#snippet sessionPanel()}
  <SessionPanel
    info={notesInfo}
    {homeName}
    homeOwner={homeOwnerLabel}
    agents={repliers}
    onOpenTicket={openTicketPage}
    onDiscuss={notesInfo?.ticket ? () => (groupPickerOpen = true) : undefined}
  />
{/snippet}

{#snippet inThisSession()}
  <!-- Ticket tab: who answers here, in one line; the full list is the
       Session tab. -->
  <div class="rounded-lg border border-white-300 bg-white-100 p-3 text-xs dark:border-navy-600 dark:bg-navy-700">
    <div class="mb-1.5 text-[11px] font-semibold uppercase tracking-wide text-black-700 dark:text-black-600">In this session</div>
    <div class="flex items-center gap-2">
      <span class="flex shrink-0" aria-hidden="true">
        {#each [homeName, ...repliers.map((r) => r.name)].slice(0, 3) as n, i (i)}
          <span class="flex h-5 w-5 items-center justify-center rounded-full border border-white-100 text-[10px] font-semibold text-white-100 dark:border-navy-700 {i === 0 ? 'bg-green-500' : 'bg-navy-400 -ml-1.5'}">{(n.replace(/^@/, "")[0] ?? "?").toUpperCase()}</span>
        {/each}
      </span>
      <div class="min-w-0">
        <div class="truncate text-black-900 dark:text-white-100" data-testid="in-this-session-line">
          <span class="font-semibold">{homeName}</span>{#if homeOwnerLabel}<span class="text-black-700 dark:text-black-600"> · {homeOwnerLabel}</span>{/if}{#if repliers.length}<span class="text-black-700 dark:text-black-600"> +{repliers.length} replied</span>{/if}
        </div>
        <button type="button" class="text-green-600 hover:underline dark:text-green-400" data-testid="open-session-info" onclick={() => (railTab = "session")}>Open session info →</button>
      </div>
    </div>
    <button type="button" class="mt-2 w-full rounded-lg border border-white-300 px-3 py-1 font-medium text-black-900 hover:bg-white-200 dark:border-navy-600 dark:text-white-100 dark:hover:bg-navy-800" data-testid="session-discuss-in-group" onclick={() => (groupPickerOpen = true)}>👥 Discuss in a group</button>
  </div>
{/snippet}

{#snippet mentionAvatar(a: { kind?: string; shape?: string; color?: string; expression?: string; image?: import("@wick-fe/common-avatar").AvatarImageView | null })}
  <AgentAvatar kind={a.kind} image={a.image} shape={a.shape} expression={a.expression} color={a.color} size={18} />
{/snippet}

<!-- Full-height flex row: main area + vertical rail -->
<div class="flex h-full min-w-0 overflow-hidden">

  <!-- Centre column: header + thread + ask + composer -->
  <div class="relative flex flex-col flex-1 min-w-0" data-session-id={sessionId}>

    <!-- Zone 1: header bar (the Agents app draws its own) -->
    {#if !agentMode?.hideHeader}
    <ConversationHeader
      title={threadMeta.title || title}
      {agentLabel}
      {sseStatus}
      lifecycle={agentLifecycle}
      {idleTimeoutMs}
      subAgentsBusy={busySubAgentCount}
      teammatesBusy={busyTeammateCount}
      {activeView}
      {ticketJump}
      {base}
      {sessionId}
      onKill={handleKill}
      onDelete={handleDelete}
      onTabChange={handleTabChange}
    />
    {/if}

    {#if groupPickerOpen && notesInfo?.ticket}
      <GroupPickerDialog {base} ticketId={notesInfo.ticket.id} projectId={activeProjectId ?? undefined} onClose={() => (groupPickerOpen = false)} onAttached={() => { groupPickerOpen = false; toastOk("Ticket attached to the group chat"); }} />
    {/if}

    <!-- Zone 2: main content area — switches by activeView -->
    {#if activeView === "conversation"}
      <div
        class="flex-1 min-h-0 overflow-y-auto bg-white-200 dark:bg-navy-800"
        style="overflow-anchor: none"
        bind:this={threadEl}
        data-chat-panel
      >
        <div class="page-col px-6 {agentMode?.hideHeader ? 'pt-4' : 'pt-14'} pb-6 md:pt-6">
          {#if loadingOlder}
            <div class="flex items-center justify-center gap-2 py-3 text-[11px] text-black-600 dark:text-black-700">
              <svg viewBox="0 0 16 16" class="h-3.5 w-3.5 animate-spin" fill="none" stroke="currentColor" stroke-width="1.75"><path d="M8 2a6 6 0 106 6" stroke-linecap="round"/></svg>
              <span>Loading older messages…</span>
            </div>
          {:else if detached ? detachedHasMore : hasMoreHistory}
            <div class="py-1.5 text-center">
              <button
                type="button"
                onclick={loadOlderHistory}
                class="rounded-full px-3 py-1 text-[11px] text-black-600 dark:text-black-700 hover:bg-white-300 dark:hover:bg-navy-700 hover:text-black-800 dark:hover:text-black-600 transition-colors"
              >Load older messages</button>
            </div>
          {/if}
          <ConversationThread turns={shownTurns} live={detached ? null : live} typing={detached ? { active: false } : threadTyping(typing, busyTeammateCount)} {progressLabel} waitNote={detached ? null : turnWait} compacting={compactInFlight} loading={!historyLoaded} loadTrace={(turnId) => Effect.runPromise(getTurnTrace(base, sessionId, turnId).pipe(Effect.provide(WickClientLayer)))} loadTraceEvent={(turnId, eventId) => Effect.runPromise(getTurnEvent(base, sessionId, turnId, eventId).pipe(Effect.provide(WickClientLayer)))} loadTraceBlob={(turnId, ref) => getTurnBlob(base, sessionId, turnId, ref)} {traceFiles} onOpenPath={openFileByPath} onCancelRun={handleCancelRun} onStopTurn={handleStopFromTool} onDismissTool={(toolUseId) => thread.dismissToolBlock(toolUseId)} onOpenSubAgent={openSubAgent} agent={agentMode?.agent} teamAgents={teamAgentsByHandle} onOpenAgent={agentMode?.agent ? openTeamAgent : undefined} teammatesHidden={!teammatesShown || agentMode?.agent?.showTeammates === false} {cards} onCardAction={handleCardAction} onApprovalDecide={handleApprovalCard} onRemoteRecheck={agentMode?.recheckAgentId ? remoteRecheck : undefined} onRemoteQueueCancel={agentMode?.recheckAgentId ? remoteQueueCancel : undefined} onContinue={readOnly || detached ? undefined : () => handleSend({ text: "Continue", files: [] })} onReply={readOnly ? undefined : startReply} onJumpToTurn={jumpToTurn} {jumpPendingId} />
          {#if loadingNewer}
            <div class="flex items-center justify-center gap-2 py-3 text-[11px] text-black-600 dark:text-black-700">
              <svg viewBox="0 0 16 16" class="h-3.5 w-3.5 animate-spin" fill="none" stroke="currentColor" stroke-width="1.75"><path d="M8 2a6 6 0 106 6" stroke-linecap="round"/></svg>
              <span>Loading newer messages…</span>
            </div>
          {:else if detached && detachedHasMoreAfter}
            <div class="py-1.5 text-center">
              <button
                type="button"
                onclick={loadNewerHistory}
                class="rounded-full px-3 py-1 text-[11px] text-black-600 dark:text-black-700 hover:bg-white-300 dark:hover:bg-navy-700 hover:text-black-800 dark:hover:text-black-600 transition-colors"
              >Load newer messages</button>
            </div>
          {/if}
        </div>
      </div>

      <!-- Zone 3: ask inline. Its top edge fades the thread text scrolling
           under it, the way the composer edge does on claude.ai. bottom-full
           (not -top-6) because the shared app.css has no -top-6; without it the
           fade fell back to top:auto and covered the ask card's title row. -->
      <div class="relative shrink-0 px-4 md:px-6 bg-white-200 dark:bg-navy-800">
        <div aria-hidden="true" class="pointer-events-none absolute inset-x-0 bottom-full h-6 bg-gradient-to-t from-white-200 to-transparent dark:from-navy-800"></div>
        <div class="page-col">
          <AskUserModal
            request={$currentAsk}
            onSubmit={handleAskSubmit}
            onDismiss={hideAsk}
          />
        </div>
      </div>

      <!-- Zone 4: composer with leading toolbar actions in one row -->
      <div class="relative shrink-0 px-6 bg-white-200 dark:bg-navy-800">
        {#if showJumpBtn || detached || backTarget}
          <!-- Floating chips over the composer edge: Back to reply returns to
               the bubble a quote jump started from; Jump to latest leaves a
               detached window too. -->
          <div class="absolute left-1/2 -translate-x-1/2 -top-3 z-30 flex items-center gap-2">
            {#if backTarget}
              <button
                type="button"
                data-testid="back-to-reply"
                onclick={backToReply}
                class="inline-flex items-center gap-1.5 rounded-full border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 px-3 py-1 text-[11px] font-medium text-black-700 dark:text-black-600 shadow-sm hover:bg-white-200 dark:hover:bg-navy-800 hover:text-black-900 dark:hover:text-white-100 transition-colors"
                title="Back to the message you jumped from"
              >
                <svg viewBox="0 0 16 16" class="h-3 w-3" fill="none" stroke="currentColor" stroke-width="1.75" aria-hidden="true">
                  <path d="M6 4 3 7l3 3M3 7h6.5a3.5 3.5 0 0 1 0 7H8" stroke-linecap="round" stroke-linejoin="round"></path>
                </svg>
                <span>Back to reply</span>
              </button>
            {/if}
            {#if showJumpBtn || detached}
              <button
                type="button"
                data-testid="jump-latest"
                onclick={jumpToLatest}
                class="inline-flex items-center gap-1.5 rounded-full border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 px-3 py-1 text-[11px] font-medium text-black-700 dark:text-black-600 shadow-sm hover:bg-white-200 dark:hover:bg-navy-800 hover:text-black-900 dark:hover:text-white-100 transition-colors"
                title="Scroll to latest (Ctrl+↓)"
              >
                <svg viewBox="0 0 16 16" class="h-3 w-3" fill="none" stroke="currentColor" stroke-width="1.75">
                  <path d="M8 3v9M4 9l4 4 4-4" stroke-linecap="round" stroke-linejoin="round"></path>
                </svg>
                <span>Jump to latest</span>
                {#if detachedBadge > 0}
                  <span data-testid="jump-latest-badge" class="rounded-full bg-green-600 px-1.5 text-[10px] font-semibold leading-4 text-white-100">{detachedBadge}</span>
                {/if}
                <kbd class="rounded border border-white-400 dark:border-navy-600 bg-white-200 dark:bg-navy-800 px-1 text-[10px] font-mono text-black-600 dark:text-black-700">Ctrl+↓</kbd>
              </button>
            {/if}
          </div>
        {/if}
        <!-- Installed (PWA) with viewport-fit=cover, the composer clears the
             home indicator: its zone's background runs under it. -->
        <div class="page-col relative pb-[max(0.75rem,env(safe-area-inset-bottom))] md:pb-[max(1.5rem,env(safe-area-inset-bottom))]">
          <!-- Team tasks waiting for this chat's turn (B2). -->
          <TeamQueueStrip {base} {sessionId} />
          <!-- /project picker floats above the composer. /provider now opens
               the composer's own provider drill (see composerRef), so no
               separate provider modal. -->
          <SwitchModal
            open={projectPickerOpen}
            title="Switch project"
            items={projectItems}
            onSelect={(id) => handleProjectChange(id)}
            onClose={() => (projectPickerOpen = false)}
          />
          <!-- /thinking (and future per-session knobs) — a popover that SAVES
               to the session override store, never sends a message. -->
          <OverridePopover
            open={overridePopoverOpen}
            title="🧠 Thinking"
            schema={overrideSchema}
            values={overrideValues}
            onChange={saveOverride}
            onClose={() => (overridePopoverOpen = false)}
          />
          <!-- /usage — read-only quota for this session's provider. -->
          <UsagePopover
            open={usagePopoverOpen}
            data={usageData}
            loading={usageLoading}
            error={usageError}
            onRecheck={recheckUsage}
            rechecking={usageRechecking}
            recheckWait={usageRecheckWait}
            onClose={() => { usagePopoverOpen = false; stopUsagePoll(); }}
            focus={usageFocus}
          />
          <!-- /context — the window meter and the manual Compact action. -->
          <ContextPopover
            open={contextPopoverOpen}
            data={contextData}
            live={contextLive}
            loading={contextLoading}
            error={contextError}
            onRefresh={() => void loadContext(true)}
            onCompact={() => void handleCompact()}
            compacting={compactInFlight}
            onClose={() => (contextPopoverOpen = false)}
            usage={usageData}
            onUsageRefresh={recheckUsage}
            usageRefreshing={usageRechecking}
            usageRecheckWait={usageRecheckWait}
            onOpenUsage={openUsageFromContext}
            loadSeries={(q) => fetchSessionContext(base, sessionId, q)}
          />
          {#if readOnly}
            <p class="mb-2 rounded-lg border border-white-300 bg-white-200 px-3 py-2 text-xs text-black-800 dark:border-navy-600 dark:bg-navy-800 dark:text-black-600" data-testid="read-only-chat">
              Read-only — this chat belongs to someone else.
            </p>
          {/if}
          {#if busyTeammateCount > 0 && !readOnly}
            <div data-testid="teammates-tray" class="mb-2 flex items-center gap-2 rounded-xl border border-navy-600 bg-white-200 px-3 py-2 text-xs dark:bg-navy-800">
              <span class="h-2.5 w-2.5 shrink-0 rounded-full border-2 border-navy-400 border-t-transparent animate-spin motion-reduce:animate-none" aria-hidden="true"></span>
              <span class="text-black-800 dark:text-white-300">{waitingTrayLine(agentMode?.agent?.name || agentLabel, busyTeammateCount)}</span>
              <span class="ml-auto text-black-700 dark:text-black-600">Stop also offers to stop them</span>
            </div>
          {/if}
          {#if agentMode?.agent && !readOnly}
            <TaskTray tasks={teamTasks} agents={teamAgentsByHandle} onAnswer={answerTask} onCancel={cancelTask} onJump={jumpToTask} />
          {/if}
          {#if replyTarget && !readOnly}
            <div data-testid="reply-chip" class="mb-2 flex items-start gap-2 rounded-lg border-l-2 border-green-500 bg-white-200 px-3 py-1.5 text-xs dark:bg-navy-800">
              <div class="min-w-0 flex-1">
                <div class="font-medium text-black-900 dark:text-white-100">Replying to {replyTarget.author}</div>
                <div class="truncate text-black-700 dark:text-black-600">{replyTarget.excerpt}</div>
              </div>
              <button
                type="button"
                data-testid="reply-cancel"
                aria-label="Cancel reply"
                title="Cancel reply (Esc)"
                onclick={() => (replyTarget = null)}
                class="shrink-0 rounded p-0.5 text-black-600 hover:text-black-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-green-500 dark:text-black-600 dark:hover:text-white-100"
              >
                <svg viewBox="0 0 16 16" class="h-3.5 w-3.5" fill="none" stroke="currentColor" stroke-width="1.75" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke-linecap="round"></path></svg>
              </button>
            </div>
          {/if}
          <div bind:this={composerWrapEl} class="contents">
          <Composer
            {readOnly}
            bind:this={composerRef}
            onSend={(m) => handleSend(m, { reply: true })}
            onEscape={cancelReplyOnEscape}
            placeholder={agentMode?.agent ? composerPlaceholder(agentMode.agent.name) : "Ask anything…   / commands · @ files"}
            notifyKey={NOTIFY_KEY}
            provider={!agentMode?.hidePickers ? providerSelect : agentMode.providerSwitch ? agentProviderSelect : undefined}
            providerChip={agentMode?.hidePickers && !agentMode.providerSwitch ? agentProviderChip : undefined}
            project={agentMode?.hidePickers ? undefined : projectSelect}
            onSearchFiles={searchMentionFiles}
            mentionAgents={mentionableAgents}
            {mentionAvatar}
            commands={composerCommands}
            contextMeter={meterUsed > 0
              ? {
                  pct: meterPct,
                  used: meterUsed,
                  window: meterWindow,
                  title:
                    meterWindow > 0
                      ? `Context window — ${Math.round(meterPct)}% of ${contextData?.model || contextData?.provider || "model"}`
                      : `Context — ${meterUsed.toLocaleString()} tokens (window size not reported)`,
                  onClick: openContextPopover,
                }
              : undefined}
            limitMeter={limitGlance ? { glance: limitGlance, alert: limitAlert, onClick: openUsageAt } : undefined}
            caption={agentMode?.agent?.caption}
            running={composerRunning}
            queued={composerQueued}
            queueLabel={composerQueueLabel}
            onStop={handleStopFromComposer}
            toolbarExtra={composerToolbarExtra}
            effort={readOnly ? undefined : effortConfig}
          />
          </div>
        </div>
      </div>
    {:else if activeView === "approvals"}
      <div class="flex-1 min-h-0 overflow-y-auto bg-white-200 dark:bg-navy-800">
        <div class="page-col px-4 md:px-6 pt-14 pb-6 md:pt-16 flex flex-col gap-4">
          {#if approvalsTabPending.length > 0}
            <div>
              <h3 class="text-sm font-semibold text-black-900 dark:text-white-100 mb-3">Pending approvals</h3>
              <div class="flex flex-col gap-3">
                {#each approvalsTabPending as req (req.id)}
                  <div class="rounded-xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 shadow-sm px-5 py-4 space-y-3">
                    <dl class="space-y-1.5 text-xs">
                      <div class="flex gap-3">
                        <dt class="w-20 shrink-0 text-black-700 dark:text-black-600">Agent</dt>
                        <dd class="font-mono text-black-900 dark:text-white-100">{req.agent_name || "—"}</dd>
                      </div>
                      <div class="flex gap-3">
                        <dt class="w-20 shrink-0 text-black-700 dark:text-black-600">Tool</dt>
                        <dd class="font-mono text-black-900 dark:text-white-100">{req.tool || "—"}</dd>
                      </div>
                      <div class="flex gap-3">
                        <dt class="w-20 shrink-0 text-black-700 dark:text-black-600">Command</dt>
                        <dd class="font-mono text-black-900 dark:text-white-100 break-all">{req.cmd || "—"}</dd>
                      </div>
                    </dl>
                    <div class="flex flex-col gap-2">
                      <div class="grid grid-cols-1 sm:grid-cols-3 gap-2">
                        <button
                          type="button"
                          class="rounded-lg bg-green-500 px-3 py-2 text-xs font-medium text-white-100 hover:bg-green-600 transition-colors"
                          onclick={() => handleApprovalDecide("approve_once", undefined, req)}
                        >Approve once</button>
                        <button
                          type="button"
                          class="rounded-lg border border-green-500 dark:border-green-600 px-3 py-2 text-xs font-medium text-green-700 dark:text-green-400 hover:bg-green-50 dark:hover:bg-green-900/20 transition-colors"
                          onclick={() => handleApprovalDecide("approve_session", undefined, req)}
                        >Allow session</button>
                        <button
                          type="button"
                          class="rounded-lg border border-green-500 dark:border-green-600 px-3 py-2 text-xs font-medium text-green-700 dark:text-green-400 hover:bg-green-50 dark:hover:bg-green-900/20 transition-colors"
                          onclick={() => handleApprovalDecide("approve_always", undefined, req)}
                        >Always allow</button>
                      </div>
                      {#if tabNoteFor === req.id}
                        <div class="flex flex-col gap-2">
                          <textarea
                            rows="2"
                            bind:value={tabNote}
                            onkeydown={(e) => {
                              if (e.key === "Enter" && !e.shiftKey && !e.ctrlKey && !e.metaKey) {
                                e.preventDefault();
                                sendTabGuide(req);
                              } else if (e.key === "Escape") {
                                e.preventDefault();
                                tabNoteFor = "";
                              }
                            }}
                            placeholder="Why not, and what should it do instead?"
                            class="w-full rounded-lg border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-800 px-3 py-2 text-xs text-black-900 dark:text-white-100 placeholder:text-black-700 dark:placeholder:text-black-600 focus:outline-none focus:border-green-500 resize-none"
                          ></textarea>
                          <div class="grid grid-cols-2 gap-2">
                            <button
                              type="button"
                              class="rounded-lg border border-white-400 dark:border-navy-600 px-3 py-2 text-xs font-medium text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-600 transition-colors"
                              onclick={() => { tabNoteFor = ""; tabNote = ""; }}
                            >Cancel</button>
                            <button
                              type="button"
                              disabled={tabNote.trim() === ""}
                              class="rounded-lg bg-cau-400 px-3 py-2 text-xs font-medium text-white-100 hover:bg-cau-500 transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
                              onclick={() => sendTabGuide(req)}
                            >Send</button>
                          </div>
                        </div>
                      {:else}
                        <div class="grid grid-cols-2 gap-2">
                          <button
                            type="button"
                            class="rounded-lg border border-cau-400 px-3 py-2 text-xs font-medium text-cau-400 hover:bg-cau-50 dark:hover:bg-cau-900/20 transition-colors"
                            onclick={() => { tabNoteFor = req.id; tabNote = ""; }}
                          >Block with note</button>
                          <button
                            type="button"
                            class="rounded-lg bg-red-600 px-3 py-2 text-xs font-medium text-white-100 hover:bg-red-700 transition-colors"
                            onclick={() => handleApprovalDecide("block", undefined, req)}
                          >Block</button>
                        </div>
                      {/if}
                    </div>
                  </div>
                {/each}
              </div>
            </div>
          {:else}
            <div class="text-sm text-black-700 dark:text-black-600 italic">No pending approvals.</div>
          {/if}
          <ApprovedPanel
            sessionApproved={approvalsTabSession}
            alwaysApproved={approvalsTabAlways}
            onRevoke={handleRevokeApproval}
          />
        </div>
      </div>
    {:else if activeView === "commands"}
      <div data-placeholder-view class="flex-1 min-h-0 flex items-center justify-center bg-white-200 dark:bg-navy-800 pt-14">
        <p class="text-sm text-black-600 dark:text-black-700">Commands view — coming soon to the new UI</p>
      </div>
    {:else if activeView === "raw"}
      <div class="flex-1 min-h-0 flex flex-col bg-white-200 dark:bg-navy-800 pt-14">
        <div class="flex items-center justify-between gap-2 px-4 py-2 border-b border-white-300 dark:border-navy-600 shrink-0">
          <span class="text-xs font-medium text-black-700 dark:text-black-600">Raw trace · {turns.length} turn{turns.length === 1 ? "" : "s"}</span>
          <button
            type="button"
            onclick={copyRaw}
            disabled={turns.length === 0}
            class="rounded-lg border border-white-400 dark:border-navy-600 px-2.5 py-1 text-xs font-medium text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-800 transition-colors disabled:opacity-50 disabled:cursor-default"
          >Copy</button>
        </div>
        {#if turns.length === 0}
          <div class="flex-1 flex items-center justify-center">
            <p class="text-sm text-black-600 dark:text-black-700">No trace yet.</p>
          </div>
        {:else}
          <div class="flex-1 min-h-0 overflow-auto px-3 py-3">
            <JsonTree value={rawData} />
          </div>
        {/if}
      </div>
    {/if}
  </div>

  <!-- Side panel: slides in when a rail tab is active -->
  {#if sideOpen}
    <div
      bind:this={scmSideEl}
      tabindex="-1"
      class={"relative hidden lg:flex flex-col outline-none shrink-0 border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 overflow-hidden " +
        (browserDetached ? "invisible border-l-0" : "border-l")}
      style={`width:${browserDetached ? 0 : scmWidth}px; margin-right:${railWidth || RAIL_GUTTER_PX}px`}
    >
      <!-- One handle for the whole panel, whichever tab is in it. A diff and
           a long note both want to be widened, and a width that only the
           source tab could change made the others feel fixed. -->
      <button
        type="button"
        aria-label="Resize side panel"
        title="Drag to resize"
        data-scm-resize
        onpointerdown={startScmResize}
        class="absolute left-0 top-0 z-10 h-full w-1.5 -translate-x-1/2 cursor-col-resize bg-transparent hover:bg-green-500/40 focus-visible:bg-green-500/40 transition-colors"
      ></button>
      {#if railTab === "source"}
        <div class="flex-1 overflow-hidden dark:bg-navy-700" data-scm-host bind:this={scmHostEl}></div>
      {:else if railTab === "ticket" && notesInfo}
        <TicketPanel
          {base}
          {sessionId}
          projectId={activeProjectId ?? undefined}
          ticket={notesInfo?.ticket ?? null}
          statuses={notesInfo?.statuses}
          fields={notesInfo?.ticket_fields}
          buttons={notesInfo?.ticket_buttons}
          noteCount={(notesInfo?.notes ?? []).length}
          notes={notesInfo?.notes}
          users={notesInfo?.users}
          onOpenTicket={openTicketPage}
          openLabel={agentMode ? "Open in Team › Tickets ↗" : undefined}
          onChanged={loadTicket}
          sessionSummary={inThisSession}
        />
      {:else if railTab === "session" && notesInfo}
        {@render sessionPanel()}
      {:else if railTab === "notes" && notesInfo}
        <NotesRail
          {base}
          {sessionId}
          ticket={notesInfo?.ticket ?? null}
          info={notesInfo}
          onChanged={loadTicket}
        />
      {:else if railTab === "files"}
        <FileBrowser
          cwd={cwdVal}
          copyVariants={fileCopyVariants}
          files={filesVal}
          search={fileSearch}
          {openDirs}
          {loadedDirs}
          {loadingDirs}
          {deletingPaths}
          {findTruncated}
          onFind={(fq) => runDeepFind(fq)}
          loading={filesLoading}
          loadError={filesLoadError}
          onSearch={(s) => { fileSearch = s; }}
          onToggleDir={toggleDir}
          onOpen={openFile}
          onRefresh={loadFiles}
          onNewFile={() => createEntry(false)}
          onNewDir={() => createEntry(true)}
          onDownload={(p) => { window.open(downloadURL(base, sessionId, p), "_blank"); }}
          onDelete={removeEntry}
          onNewHere={(dir) => createEntry(false, dir)}
          onNewDirHere={(dir) => createEntry(true, dir)}
          onQuickFind={quickFindFiles}
        />
      {:else if railTab === "todos"}
        <TodoPanel
          active={todosActive}
          history={todosHistory}
          loading={todosLoading}
          error={todosError}
          onRefresh={loadTodos}
        />
      {:else if railTab === "process"}
        <ProcessPanel
          processes={liveProcesses}
          onKill={(sid) => { confirmKill = { sid, queued: false }; }}
          onDequeue={(sid) => { confirmKill = { sid, queued: true }; }}
        />
      {:else if railTab === "tasks"}
        <TasksPanel
          tasks={teamTasks}
          agents={teamAgentsByHandle}
          senderName={agentMode?.agent?.name ?? "Captain"}
          userName={viewerName()}
          onAnswer={readOnly ? undefined : answerTask}
          onCancel={readOnly ? undefined : cancelTask}
          onRetry={readOnly ? undefined : retryTask}
          onReassign={readOnly ? undefined : reassignTask}
          loadTargets={readOnly ? undefined : loadReassignTargets}
          onJump={jumpToTask}
          onOpenChat={agentMode?.agent ? openTaskChat : undefined}
          loadThread={readOnly ? undefined : loadTaskThread}
        />
      {:else if railTab === "subagents"}
        <SubAgentPanel
          {incident}
          {subAgents}
          selectedId={selectedSubAgent}
          onSelect={(cid) => { selectedSubAgent = selectedSubAgent === cid ? null : cid; }}
          onInterrupt={stopSubAgent}
          onInterruptAll={stopAllSubAgents}
          onContinue={continueSubAgentRow}
          messages={agentMessages}
          {hopsLeft}
          onBumpHops={bumpAgentHops}
          {teamTasks}
          teamAgents={teamAgentsByHandle}
          onOpenAgent={agentMode?.agent ? openTeamAgent : undefined}
          {rolesHref}
        />
      {:else if railTab === "workspace"}
        <WorkspacePanel
          {base}
          {sessionId}
          instances={wsInstances}
          bases={wsBases}
          deleted={wsDeleted}
          openCards={wsOpenCards}
          onAdd={(baseKey) => {
            run(addWorkspace(base, sessionId, baseKey).pipe(Effect.provide(WickClientLayer)))
              .then(loadWorkspace)
              .catch((e: unknown) => toastError(`Add: ${e instanceof Error ? e.message : String(e)}`));
          }}
          onSave={(cid, values) => {
            run(saveWorkspaceConfig(base, sessionId, cid, values).pipe(Effect.provide(WickClientLayer)))
              .then(loadWorkspace)
              .catch((e: unknown) => toastError(`Save: ${e instanceof Error ? e.message : String(e)}`));
          }}
          onTest={(cid, config) =>
            run(testWorkspace(base, sessionId, cid, config).pipe(Effect.provide(WickClientLayer)))
              .catch((e: unknown) => {
                toastError(`Test: ${e instanceof Error ? e.message : String(e)}`);
                return null;
              })
          }
          onRename={(cid, label) => {
            run(renameWorkspace(base, sessionId, cid, label).pipe(Effect.provide(WickClientLayer)))
              .then(loadWorkspace)
              .catch((e: unknown) => toastError(`Rename: ${e instanceof Error ? e.message : String(e)}`));
          }}
          onDuplicate={(cid) => {
            run(duplicateWorkspace(base, sessionId, cid).pipe(Effect.provide(WickClientLayer)))
              .then(loadWorkspace)
              .catch((e: unknown) => toastError(`Duplicate: ${e instanceof Error ? e.message : String(e)}`));
          }}
          onDelete={(cid) => {
            run(removeWorkspace(base, sessionId, cid).pipe(Effect.provide(WickClientLayer)))
              .then(loadWorkspace)
              .catch((e: unknown) => toastError(`Remove: ${e instanceof Error ? e.message : String(e)}`));
          }}
          onExpiry={(cid, lifetime) => {
            run(setWorkspaceExpiry(base, sessionId, cid, lifetime).pipe(Effect.provide(WickClientLayer)))
              .then(loadWorkspace)
              .catch((e: unknown) => toastError(`Expiry: ${e instanceof Error ? e.message : String(e)}`));
          }}
        />
      {:else if railTab === "scheduled"}
        <SchedulePanel
          {schedules}
          projects={projectOptions}
          currentProjectId={activeProjectId ?? ""}
          onReschedule={(id, patch) => {
            run(rescheduleSchedule(base, sessionId, id, {
              runAt: patch.run_at, every: patch.every, cron: patch.cron,
              message: patch.message, maxRuns: patch.max_runs,
              projectId: patch.project_id, sessionMode: patch.session_mode,
              sessionTemplate: patch.session_template,
            }).pipe(Effect.provide(WickClientLayer)))
              .then(loadSchedules)
              .catch((e: unknown) => toastError(`Edit: ${e instanceof Error ? e.message : String(e)}`));
          }}
          onRunNow={(id) => {
            run(runScheduleNow(base, sessionId, id).pipe(Effect.provide(WickClientLayer)))
              .then(loadSchedules)
              .catch((e: unknown) => toastError(`Run now: ${e instanceof Error ? e.message : String(e)}`));
          }}
          scheduledHref={`${base}/scheduled`}
          onTestWatch={(steps) => run(testWatchSteps(base, sessionId, steps).pipe(Effect.provide(WickClientLayer)))}
          onCreate={(args) =>
            run(createSchedule(base, sessionId, args).pipe(Effect.provide(WickClientLayer)))
              .then(() => { loadSchedules(); return true; })
              .catch((e: unknown) => {
                // A watch's validation error belongs next to the steps it names.
                if (args.type === "watch") throw e;
                toastError(`Schedule: ${e instanceof Error ? e.message : String(e)}`); return false;
              })
          }
          onCancel={(id) => {
            run(cancelSchedule(base, sessionId, id).pipe(Effect.provide(WickClientLayer)))
              .then(loadSchedules)
              .catch((e: unknown) => toastError(`Cancel: ${e instanceof Error ? e.message : String(e)}`));
          }}
          onPause={(id) => {
            run(pauseSchedule(base, sessionId, id).pipe(Effect.provide(WickClientLayer)))
              .then(loadSchedules)
              .catch((e: unknown) => toastError(`Pause: ${e instanceof Error ? e.message : String(e)}`));
          }}
          onResume={(id) => {
            run(resumeSchedule(base, sessionId, id).pipe(Effect.provide(WickClientLayer)))
              .then(loadSchedules)
              .catch((e: unknown) => toastError(`Resume: ${e instanceof Error ? e.message : String(e)}`));
          }}
        />
      {:else if railTab === "browser"}
        <BrowserPanel onError={(m) => toastError(m)} bind:view={browserView} />
      {/if}
      {#if railHiddenNote}
        <p class="shrink-0 border-t border-white-300 dark:border-navy-600 px-4 py-2.5 text-[11px] text-black-600 dark:text-black-700">{railHiddenNote}</p>
      {/if}
    </div>

    <!-- Mobile slide-over for context/process/workspace (below lg) -->
    <div
      class={"lg:hidden fixed inset-0 z-40 flex" + (browserDetached ? " invisible pointer-events-none" : "")}
    >
      <button
        type="button"
        aria-label="Close panel"
        class="absolute inset-0 bg-black/40 backdrop-blur-sm"
        onclick={() => { railTab = null; }}
      ></button>
      <!-- Same gutter as the docked panel: the rail is fixed on top of this
           too, and without it the close button sits under the tabs. -->
      <div
        class="relative ml-auto flex flex-col w-full sm:w-[420px] bg-white-100 dark:bg-navy-700 border-l border-white-300 dark:border-navy-600 shadow-xl overflow-hidden"
        style={`margin-right:${railWidth || RAIL_GUTTER_PX}px`}
      >
        <div class="flex items-center justify-between px-4 py-3 border-b border-white-300 dark:border-navy-600 shrink-0">
          <h2 class="text-sm font-semibold text-black-900 dark:text-white-100 capitalize">{railTab}</h2>
          {#if railTab === "tasks"}<span data-testid="tasks-sheet-count" class="ml-auto mr-2 text-[11px] text-black-700">this chat · {teamTasks.length}</span>{/if}
          <button
            type="button"
            aria-label="Close"
            onclick={() => { railTab = null; }}
            class="inline-flex h-7 w-7 items-center justify-center rounded-lg text-black-700 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-800 transition-colors"
          >
            <svg viewBox="0 0 16 16" class="h-3.5 w-3.5" fill="none" stroke="currentColor" stroke-width="2">
              <path d="M4 4l8 8M12 4l-8 8" stroke-linecap="round"></path>
            </svg>
          </button>
        </div>
        <div class="flex-1 overflow-hidden flex flex-col">
          {#if railTab === "source"}
            <div class="flex-1 overflow-hidden dark:bg-navy-700" data-scm-host-mobile bind:this={scmHostMobileEl}></div>
          {:else if railTab === "ticket" && notesInfo}
            <TicketPanel
              {base}
              {sessionId}
              projectId={activeProjectId ?? undefined}
              ticket={notesInfo?.ticket ?? null}
              statuses={notesInfo?.statuses}
              fields={notesInfo?.ticket_fields}
              buttons={notesInfo?.ticket_buttons}
              noteCount={(notesInfo?.notes ?? []).length}
              notes={notesInfo?.notes}
              users={notesInfo?.users}
              onOpenTicket={openTicketPage}
              openLabel={agentMode ? "Open in Team › Tickets ↗" : undefined}
              onChanged={loadTicket}
              sessionSummary={inThisSession}
            />
          {:else if railTab === "session" && notesInfo}
            {@render sessionPanel()}
          {:else if railTab === "notes" && notesInfo}
            <NotesRail
              {base}
              {sessionId}
              ticket={notesInfo?.ticket ?? null}
              info={notesInfo}
              onChanged={loadTicket}
            />
          {:else if railTab === "files"}
            <FileBrowser
              cwd={cwdVal}
              copyVariants={fileCopyVariants}
              files={filesVal}
              search={fileSearch}
              {openDirs}
              {loadedDirs}
              {loadingDirs}
              {deletingPaths}
              {findTruncated}
              onFind={(fq) => runDeepFind(fq)}
              loading={filesLoading}
              loadError={filesLoadError}
              onSearch={(s) => { fileSearch = s; }}
              onToggleDir={toggleDir}
              onOpen={openFile}
              onRefresh={loadFiles}
              onNewFile={() => createEntry(false)}
              onNewDir={() => createEntry(true)}
              onDownload={(p) => { window.open(downloadURL(base, sessionId, p), "_blank"); }}
              onDelete={removeEntry}
              onNewHere={(dir) => createEntry(false, dir)}
              onNewDirHere={(dir) => createEntry(true, dir)}
              onQuickFind={quickFindFiles}
            />
          {:else if railTab === "todos"}
            <TodoPanel
              active={todosActive}
              history={todosHistory}
              loading={todosLoading}
              error={todosError}
              onRefresh={loadTodos}
            />
          {:else if railTab === "process"}
            <ProcessPanel
              processes={liveProcesses}
              onKill={(sid) => { confirmKill = { sid, queued: false }; }}
              onDequeue={(sid) => { confirmKill = { sid, queued: true }; }}
            />
          {:else if railTab === "tasks"}
            <TasksPanel
              tasks={teamTasks}
              agents={teamAgentsByHandle}
              senderName={agentMode?.agent?.name ?? "Captain"}
              userName={viewerName()}
              onAnswer={readOnly ? undefined : answerTask}
              onCancel={readOnly ? undefined : cancelTask}
              onRetry={readOnly ? undefined : retryTask}
              onReassign={readOnly ? undefined : reassignTask}
              loadTargets={readOnly ? undefined : loadReassignTargets}
              onJump={jumpToTask}
              onOpenChat={agentMode?.agent ? openTaskChat : undefined}
              loadThread={readOnly ? undefined : loadTaskThread}
              header={false}
            />
          {:else if railTab === "subagents"}
            <SubAgentPanel
              {incident}
              {subAgents}
              selectedId={selectedSubAgent}
              onSelect={(cid) => { selectedSubAgent = selectedSubAgent === cid ? null : cid; }}
              onInterrupt={stopSubAgent}
              onInterruptAll={stopAllSubAgents}
              onContinue={continueSubAgentRow}
              messages={agentMessages}
              {hopsLeft}
              onBumpHops={bumpAgentHops}
              {teamTasks}
              teamAgents={teamAgentsByHandle}
              onOpenAgent={agentMode?.agent ? openTeamAgent : undefined}
              {rolesHref}
            />
          {:else if railTab === "workspace"}
            <WorkspacePanel
              {base}
              {sessionId}
              instances={wsInstances}
              bases={wsBases}
              deleted={wsDeleted}
              openCards={wsOpenCards}
              onAdd={(baseKey) => {
                run(addWorkspace(base, sessionId, baseKey).pipe(Effect.provide(WickClientLayer)))
                  .then(loadWorkspace)
                  .catch((e: unknown) => toastError(`Add: ${e instanceof Error ? e.message : String(e)}`));
              }}
              onSave={(cid, values) => {
                run(saveWorkspaceConfig(base, sessionId, cid, values).pipe(Effect.provide(WickClientLayer)))
                  .then(loadWorkspace)
                  .catch((e: unknown) => toastError(`Save: ${e instanceof Error ? e.message : String(e)}`));
              }}
              onTest={(cid, config) =>
                run(testWorkspace(base, sessionId, cid, config).pipe(Effect.provide(WickClientLayer)))
                  .catch((e: unknown) => {
                    toastError(`Test: ${e instanceof Error ? e.message : String(e)}`);
                    return null;
                  })
              }
              onRename={(cid, label) => {
                run(renameWorkspace(base, sessionId, cid, label).pipe(Effect.provide(WickClientLayer)))
                  .then(loadWorkspace)
                  .catch((e: unknown) => toastError(`Rename: ${e instanceof Error ? e.message : String(e)}`));
              }}
              onDuplicate={(cid) => {
                run(duplicateWorkspace(base, sessionId, cid).pipe(Effect.provide(WickClientLayer)))
                  .then(loadWorkspace)
                  .catch((e: unknown) => toastError(`Duplicate: ${e instanceof Error ? e.message : String(e)}`));
              }}
              onDelete={(cid) => {
                run(removeWorkspace(base, sessionId, cid).pipe(Effect.provide(WickClientLayer)))
                  .then(loadWorkspace)
                  .catch((e: unknown) => toastError(`Remove: ${e instanceof Error ? e.message : String(e)}`));
              }}
              onExpiry={(cid, lifetime) => {
                run(setWorkspaceExpiry(base, sessionId, cid, lifetime).pipe(Effect.provide(WickClientLayer)))
                  .then(loadWorkspace)
                  .catch((e: unknown) => toastError(`Expiry: ${e instanceof Error ? e.message : String(e)}`));
              }}
            />
          {:else if railTab === "scheduled"}
            <SchedulePanel
              {schedules}
              projects={projectOptions}
              currentProjectId={activeProjectId ?? ""}
              onReschedule={(id, patch) => {
                run(rescheduleSchedule(base, sessionId, id, {
                  runAt: patch.run_at, every: patch.every, cron: patch.cron,
                  message: patch.message, maxRuns: patch.max_runs,
                  projectId: patch.project_id, sessionMode: patch.session_mode,
                  sessionTemplate: patch.session_template,
                }).pipe(Effect.provide(WickClientLayer)))
                  .then(loadSchedules)
                  .catch((e: unknown) => toastError(`Edit: ${e instanceof Error ? e.message : String(e)}`));
              }}
              onRunNow={(id) => {
                run(runScheduleNow(base, sessionId, id).pipe(Effect.provide(WickClientLayer)))
                  .then(loadSchedules)
                  .catch((e: unknown) => toastError(`Run now: ${e instanceof Error ? e.message : String(e)}`));
              }}
              scheduledHref={`${base}/scheduled`}
              onTestWatch={(steps) => run(testWatchSteps(base, sessionId, steps).pipe(Effect.provide(WickClientLayer)))}
              onCreate={(args) =>
                run(createSchedule(base, sessionId, args).pipe(Effect.provide(WickClientLayer)))
                  .then(() => { loadSchedules(); return true; })
                  .catch((e: unknown) => {
                    // A watch's validation error belongs next to the steps it names.
                    if (args.type === "watch") throw e;
                    toastError(`Schedule: ${e instanceof Error ? e.message : String(e)}`); return false;
                  })
              }
              onCancel={(id) => {
                run(cancelSchedule(base, sessionId, id).pipe(Effect.provide(WickClientLayer)))
                  .then(loadSchedules)
                  .catch((e: unknown) => toastError(`Cancel: ${e instanceof Error ? e.message : String(e)}`));
              }}
              onPause={(id) => {
                run(pauseSchedule(base, sessionId, id).pipe(Effect.provide(WickClientLayer)))
                  .then(loadSchedules)
                  .catch((e: unknown) => toastError(`Pause: ${e instanceof Error ? e.message : String(e)}`));
              }}
              onResume={(id) => {
                run(resumeSchedule(base, sessionId, id).pipe(Effect.provide(WickClientLayer)))
                  .then(loadSchedules)
                  .catch((e: unknown) => toastError(`Resume: ${e instanceof Error ? e.message : String(e)}`));
              }}
            />
          {:else if railTab === "browser"}
            <BrowserPanel onError={(m) => toastError(m)} bind:view={browserView} />
          {/if}
        </div>
        {#if railHiddenNote}
          <p class="shrink-0 border-t border-white-300 dark:border-navy-600 px-4 py-2.5 text-[11px] text-black-600 dark:text-black-700">{railHiddenNote}</p>
        {/if}
      </div>
    </div>
  {/if}

  <!-- Vertical rail strip — fixed on right edge.
       NOT overflow-hidden: the More panel opens leftward out of this box, and
       clipping it here left the button doing nothing visible. The rounded
       corner is clipped per-child instead (first/last:rounded-l-xl). -->
  <div
    bind:this={railEl}
    class="fixed top-1/2 right-0 z-20 -translate-y-1/2 {railOrdered.length === 0 ? 'hidden' : 'flex'} flex-col rounded-l-xl border border-r-0 border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 shadow-md"
  >
    {#each railFit.shown as tab, i}
      <!-- Icons mode drops the native title: the tooltip below shows on
           hover AND keyboard focus, and a title on top would double it. -->
      <button
        type="button"
        title={railLabels ? railName(tab) : undefined}
        aria-label={railName(tab)}
        draggable="true"
        data-testid={"rail-tab-" + tab.id}
        use:measureRailTab={tab.id}
        onclick={() => toggleRail(tab.id)}
        ondragstart={(e) => startRailDrag(e, tab.id)}
        ondragover={(e) => { if (railDragId !== null) e.preventDefault(); }}
        ondrop={(e) => { e.preventDefault(); dropRailOn(tab.id); }}
        ondragend={() => { railDragId = null; }}
        class={[
          "group relative inline-flex flex-col items-center justify-center gap-1 px-1.5 py-2.5 transition-colors",
          // The strip no longer clips its children, so the top tab carries
          // the rounded corner itself — otherwise its hover fill squares off
          // the rail's edge.
          i === 0 ? "rounded-tl-xl" : "border-t border-white-300 dark:border-navy-600",
          railDragId === tab.id ? "opacity-40" : "",
          railDragId !== null && railDragId !== tab.id ? "hover:ring-2 hover:ring-inset hover:ring-green-500" : "",
          railTab === tab.id
            ? "bg-green-50 dark:bg-green-900/20"
            : "hover:bg-white-200 dark:hover:bg-navy-800",
        ].join(" ")}
      >
        {#if tab.id === "tasks" && tasksBadge.count > 0}
          <!-- Tasks carries its own marks: green count, amber dot while a
               task needs input, the ring while a teammate works. -->
          <RailTasksIcon icon={tab.icon} count={tasksBadge.count} needsInput={tasksBadge.needsInput} working={tasksBadge.working} />
        {:else if railBusy(tab.id)}
          <!-- Ring around the icon rather than a badge replacement: the
               count still matters (how many), the ring adds the part a
               number cannot carry (right now). -->
          <span class="relative inline-flex h-4 w-4 items-center justify-center">
            <span
              class="absolute inset-[-3px] rounded-full border-2 border-green-500 border-t-transparent animate-spin"
              aria-hidden="true"
            ></span>
            <svg
              viewBox="0 0 16 16"
              class="h-4 w-4 text-green-500"
              fill="none"
              stroke="currentColor"
              stroke-width="1.5"
            >
              {@html tab.icon}
            </svg>
            {#if railCount(tab.id) > 0}
              <span
                class="absolute -top-1.5 -right-1.5 inline-flex h-3.5 min-w-3.5 items-center justify-center rounded-full bg-green-500 px-0.5 text-[9px] font-semibold text-white-100"
              >{railCount(tab.id) > 99 ? "99+" : railCount(tab.id)}</span>
            {/if}
          </span>
        {:else if tab.id === "source" && scmChangeCount > 0}
          <span class="relative {scmRepoPulse ? 'animate-pulse' : ''}">
            <svg
              viewBox="0 0 16 16"
              class="h-4 w-4 text-green-500"
              fill="none"
              stroke="currentColor"
              stroke-width="1.5"
            >
              {@html tab.icon}
            </svg>
            <span
              class="absolute -top-1 -right-1 inline-flex h-3.5 min-w-3.5 items-center justify-center rounded-full bg-green-500 px-0.5 text-[9px] font-semibold text-white-100"
            >{scmChangeCount > 99 ? "99+" : scmChangeCount}</span>
          </span>
        {:else if railCount(tab.id) > 0}
          <span class="relative">
            <svg
              viewBox="0 0 16 16"
              class="h-4 w-4 text-green-500"
              fill="none"
              stroke="currentColor"
              stroke-width="1.5"
            >
              {@html tab.icon}
            </svg>
            <span
              data-testid={"rail-badge-" + tab.id}
              class="absolute -top-1 -right-1 inline-flex h-3.5 min-w-3.5 items-center justify-center rounded-full bg-green-500 px-0.5 text-[9px] font-semibold text-white-100"
            >{railCount(tab.id) > 99 ? "99+" : railCount(tab.id)}</span>
          </span>
        {:else}
          <svg
            viewBox="0 0 16 16"
            class="h-4 w-4 text-green-500"
            fill="none"
            stroke="currentColor"
            stroke-width="1.5"
          >
            {@html tab.icon}
          </svg>
        {/if}
        {#if railLabels}
          <span
            class={[
              "text-[9px] font-medium [writing-mode:vertical-rl] [transform:rotate(180deg)] tracking-wide",
              railTab === tab.id
                ? "text-green-600 dark:text-green-400"
                : "text-black-700 dark:text-black-600",
            ].join(" ")}
          >{tab.label}</span>
        {:else}
          <!-- Hidden from assistive tech: aria-label already names the tab.
               Not drawn during a drag, when hover marks the drop target. -->
          <span
            aria-hidden="true"
            data-testid={"rail-tip-" + tab.id}
            class={[RAIL_TIP_CLASS, railDragId !== null ? "hidden" : ""].join(" ")}
          >{#if tab.id === "tasks"}<RailTasksTip label={tab.label} count={tasksBadge.count} needsInput={tasksBadge.needsInput} />{:else}{railName(tab)}{/if}</span>
        {/if}
      </button>
    {/each}

    <!-- Overflow. Rendered whenever anything is hidden, or when there are
         enough tabs to be worth arranging — otherwise the control would be
         unreachable on a short list. -->
    {#if railFit.overflow.length > 0 || railOrdered.length > 2}
      <RailMore
        overflow={railFit.overflow}
        all={railOrdered}
        {hiddenCount}
        {hiddenBusy}
        activeId={railTab}
        countFor={(id) => railCount(id as RailTab)}
        onSelect={(id) => toggleRail(id as RailTab)}
        onMove={moveRailTab}
        onReorder={reorderRailTab}
        onToggleHidden={toggleRailHidden}
        dragging={railDragId !== null}
        labels={railLabels}
        onDropHere={(id) => {
          // Dropped on More: fold that tab, leaving its position alone.
          railDragId = null;
          setRailHidden(id, true);
        }}
        onDragOut={(id) => { railDragId = id; }}
      />
    {/if}
  </div>
</div>

<!-- Full-screen overlays -->
<ApprovalsModal
  request={$currentApproval}
  onDecide={handleApprovalDecide}
  onClose={() => { approvalError = ""; hideApproval(); }}
  error={approvalError}
/>

<DetailModal content={$currentDetail} onClose={hideDetail} />

<!-- Inspector for the sub-agent selected in the rail. Rendered only once the
     row is known: the selection can arrive from the `?sub=` query parameter
     before the roster has loaded. -->
{#if selectedSubAgentRow}
  <SubAgentModal
    {base}
    {sessionId}
    row={selectedSubAgentRow}
    onClose={() => { selectedSubAgent = null; }}
    onChanged={loadSubAgents}
    {rolesHref}
  />
{/if}

<ConfirmDialog
  open={providerNotice !== null}
  title="Provider is set by the agent"
  body={`This agent always uses ${effectiveProvider}. Change it in agent Settings.`}
  confirmLabel="Open Settings"
  cancelLabel="Close"
  onConfirm={() => {
    providerNotice = null;
    agentMode?.onOpenSettings?.();
  }}
  onCancel={() => (providerNotice = null)}
/>

<!-- Another provider in a started chat: switching is allowed, but the
     new provider may start without this conversation, so it asks first. -->
<Modal open={pendingProvider !== null} title="Switch provider?" onClose={() => (pendingProvider = null)} size="sm">
  <p class="text-sm text-black-600 dark:text-black-600">{providerSwitchBody(activeProvider ?? "", pendingProvider ?? "")}</p>
  {#snippet footer()}
    <Button variant="secondary" onclick={() => (pendingProvider = null)}>Cancel</Button>
    {#if agentMode?.onNewChat}
      <Button variant="secondary" onclick={() => { pendingProvider = null; agentMode?.onNewChat?.(); }}>New chat</Button>
    {/if}
    <Button
      variant="primary"
      onclick={() => {
        const v = pendingProvider;
        pendingProvider = null;
        if (v) void handleProviderChange(v);
      }}
    >Switch anyway</Button>
  {/snippet}
</Modal>

<ConfirmDialog
  open={confirmKill !== null}
  title={confirmKill?.queued ? "Cancel queued agent?" : stopPrompt ? stopPrompt.title : "Stop this agent?"}
  body={confirmKill?.queued
    ? "The queued spawn will be dropped."
    : stopPrompt
      ? stopPrompt.body
      : (confirmKill?.note ? confirmKill.note + " The running agent process will be terminated." : "The running agent process will be terminated.")}
  confirmLabel={confirmKill?.queued ? "Cancel spawn" : stopPrompt ? stopPrompt.confirm : "Stop agent"}
  destructive={true}
  onConfirm={doKill}
  onCancel={() => { confirmKill = null; }}
/>

{#if viewerFile !== null}
  <FileViewerModal
    file={viewerFile}
    dirty={viewerDirty}
    onSave={handleViewerSave}
    onClose={() => { viewerFile = null; viewerDirty = false; }}
    downloadHref={downloadURL(base, sessionId, viewerFile.path)}
  />
{/if}
