<script lang="ts">
  /* Settings drawer for one agent. Every change saves itself: toggles,
     selects and checklists at once, text fields ~800ms after the last
     keystroke or on blur. Only the fields that differ from the last saved
     state are PATCHed (the persona half lands in the project's meta.json
     server-side, and a no-op save must not rewrite it). One PATCH is in
     flight per agent; edits made meanwhile go out in the next one. A
     rejected PATCH keeps the local value and shows the error inline. */
  import { onMount, untrack } from "svelte";
  import { AIGenerateButton, Button, EffortField, Modal, ProjectAccessRequests, ProviderPicker, Toggle, buildProviderOptions } from "@wick-fe/common-ui";
  import { toastOk } from "@wick-fe/common-stores";
  import AvatarEventsTable from "./AvatarEventsTable.svelte";
  import DrawerHeader from "./DrawerHeader.svelte";
  import { AgentAvatar, BlobAvatarPicker, AVATAR_SHAPES, AVATAR_COLORS, AVATAR_STATES, AVATAR_STATE_LABELS, IMAGE_POSES, colorInputValue, isBlobKind, isImageKind, switchAvatarKind, avatarImageUrl, type AvatarSpec } from "@wick-fe/common-avatar";
  const pendingImage = (a: AvatarSpec) => isImageKind(a.kind) && !a.image?.v;
  import AvatarImageEditor from "./AvatarImageEditor.svelte";
  import { DEFAULT_CROP, fileData, imageAvatar, pickError } from "../avatarImage.js";
  import { getProviderOptions, getProviderOptionModels, getProjectOptions, getProviderEffort } from "../api/options.js";
  import {
    getAgent, updateAgent, deleteAgent, uploadAvatarImage, getProjectPersona, listAgentConnectors, listAgentShares, runApi,
    type AgentItem, type AgentWrite, type SuggestedPrompt, type ConnectorGrant, type AgentConnector,
  } from "../api/team.js";
  import type { AgentFeatures } from "../agentMode.js";
  import ConnectorChecklist from "./ConnectorChecklist.svelte";
  import { normalizeAccessMode, type AccessMode } from "../accessList.js";
  import { HANDLE_RE, splitPick, joinPick, grantsOf, pruneGrants, parseGrantErrors, projectOptionLabel, type GrantErrors, type PickerProject, TAGLINE_MAX } from "../agentForm.js";
  import { navigate, type SettingsTab } from "../agentsRouter.js";
  import { deleteAlert, canDeleteAgent, type AgentProjectPreview } from "../agentDelete.js";
  import { PERSONA_KIND, PERSONA_UPDATE_FIELDS, improveInput, type PersonaDraft, type PersonaUpdateField } from "../personaGen.js";
  import { MENTION_FROM_OPTIONS, MAX_HOPS_MIN, MAX_HOPS_MAX, clampHops, hopsNote, mentionFromOf } from "../mentionSettings.js";
  import type { MentionFrom, CaptainCan, CaptainPolicy, AdminAccess } from "../api/team.js";
  import { ADMIN_ACCESS_OPTIONS, ADMIN_ACCESS_NOTE, adminAccessOf } from "../adminAccess.js";
  import { CAPTAIN_CAN_OPTIONS, CAPTAIN_ACCESS_NOTE, MANAGE_AGENTS_NOTE, AUTO_APPROVE_OPTIONS, AUTO_APPROVE_NOTE, FOLDERS_NOTE, captainCanOf, captainPolicyOf, captainBlock } from "../captainSettings.js";
  import { OWNER_ACCESS_HINT, accessToday, makeCaptainWithAccess } from "../captainAccess.js";
  import AccessHistory from "./AccessHistory.svelte";
  import RolesViewer from "./RolesViewer.svelte";
  import NativeToolsSection from "./NativeToolsSection.svelte";
  import AgentSkillsTab from "./AgentSkillsTab.svelte";
  import AgentSessionTab from "./AgentSessionTab.svelte";
  import { nativeToolsOf } from "../nativeTools.js";
  import { AUTOSAVE_DELAY_MS, TEXT_DELAY_MS, SLOW_SAVE_MS, patchKey, sameValue } from "../settingsAutosave.js";
  import { MAX_PROMPTS, promptsToSave } from "../suggestedPrompts.js";
  import type { BashRule } from "../api/team.js";
  import RemoteAgentPanel from "./team/RemoteAgentPanel.svelte";
  import AgentSharingTab from "./AgentSharingTab.svelte";
  import SlackRemotePanel from "./team/SlackRemotePanel.svelte";
  import PluginRemotePanel from "./team/PluginRemotePanel.svelte";
  import { isRemoteAgent, isSlackRemote, remoteSettingsTab, remoteSettingsTabs, PLUGIN_REMOTE_KIND } from "../remoteAgent.js";

  type Props = {
    base: string;
    agent: AgentItem;
    agents: AgentItem[];
    tab: SettingsTab;
    onTab: (t: SettingsTab) => void;
    onClose: () => void;
    onSaved: (a: AgentItem) => void;
    onDeleted: () => void;
  };
  let { base, agent, agents, tab, onTab, onClose, onSaved, onDeleted }: Props = $props();

  type Draft = {
    handle: string; name: string; tagline: string; description: string; system_prompt: string;
    pick: string; effort: string; features: AgentFeatures; avatar: AvatarSpec;
    project_id: string; grants: ConnectorGrant[]; include_new_connectors: boolean; access_mode: AccessMode; run_as: "caller" | "owner";
    disabled: boolean; allow_provider_switch: boolean; force_default_provider: boolean; channel_show_teammates: boolean; channel_hide_interim: boolean; stop_after_team_task: boolean; use_global_prompt: boolean; show_in_projects: boolean;
    mention_from: MentionFrom; mention_allow: string[]; max_hops: number; reach_allow: string[];
    manage_agents: boolean; captain_can: CaptainCan; captain_policy: CaptainPolicy; admin_access: AdminAccess;
    native_tools: string[]; bash_rules: BashRule[]; disabled_skills: string[];
    suggested_prompts: SuggestedPrompt[];
  };
  function draftOf(a: AgentItem): Draft {
    return {
      handle: a.handle, name: a.name, tagline: a.tagline ?? "", description: a.description,
      system_prompt: a.system_prompt, pick: joinPick(a.provider, a.model), effort: a.effort ?? "",
      features: { ...a.features }, avatar: { ...a.avatar }, project_id: a.project_id,
      grants: grantsOf($state.snapshot(a.allowed_connectors) as ConnectorGrant[] | null),
      include_new_connectors: a.include_new_connectors, access_mode: normalizeAccessMode(a.access_mode), run_as: a.run_as ?? "caller",
      disabled: a.disabled, allow_provider_switch: !!a.allow_provider_switch, force_default_provider: !!a.force_default_provider, channel_show_teammates: a.channel_show_teammates !== false, channel_hide_interim: a.channel_hide_interim !== false, stop_after_team_task: a.stop_after_team_task !== false, use_global_prompt: !!a.use_global_prompt,
      show_in_projects: a.show_in_projects ?? !a.own_project,
      mention_from: mentionFromOf(a.mention_from), mention_allow: [...(a.mention_allow ?? [])], max_hops: clampHops(a.max_hops), reach_allow: [...(a.reach_allow ?? [])],
      manage_agents: a.manage_agents ?? a.is_captain, captain_can: captainCanOf(a.captain_can), captain_policy: captainPolicyOf(a.captain_policy), admin_access: adminAccessOf(a.admin_access),
      native_tools: nativeToolsOf(a.allowed_native_tools), bash_rules: (a.bash_rules ?? []).map((r) => ({ ...r })),
      disabled_skills: [...(a.disabled_skills ?? [])],
      suggested_prompts: (a.suggested_prompts ?? []).map((p) => ({ ...p })),
    };
  }
  let draft = $state<Draft>(untrack(() => draftOf(agent)));
  // saved is what the server last confirmed; patch diffs the draft
  // against it, not against the roster's copy, so a slow roster poll
  // never re-sends an edit.
  let saved = $state<AgentItem>(untrack(() => agent));
  // Reset only when a different agent is opened, not on every roster poll.
  let loadedId = untrack(() => agent.id);
  $effect(() => {
    if (agent.id !== loadedId) {
      loadedId = agent.id;
      draft = draftOf(agent);
      saved = agent;
      failedKey = "";
      untrack(() => loadAgent(agent.id));
    }
  });

  /* The roster never reads the connector catalog, so its features are
     the stored switches and its access may still be in the old format.
     The drawer loads the agent as the server resolves it and takes every
     field not edited meanwhile; the roster row gets the same copy, so the
     chat rail hides exactly the tabs Access turns off. */
  let agentLoading = $state(true);
  function loadAgent(id: string) {
    agentLoading = true;
    runApi(getAgent(base, id))
      .then((a) => {
        if (!a || agent.id !== id) return;
        const before = draftOf(saved);
        const next = draftOf(a);
        for (const k of Object.keys(next) as (keyof Draft)[]) {
          if (sameValue(draft[k], before[k])) (draft as Record<keyof Draft, unknown>)[k] = next[k];
        }
        saved = a;
        onSaved(a);
      })
      .catch(() => {})
      .finally(() => { if (agent.id === id) agentLoading = false; });
  }

  let providers = $state<{ type: string; name: string; models?: { id: string; label: string; default: boolean }[] }[]>([]);
  // Same lazy loader the chat's picker uses: omp/opencode keep their models
  // in live lists the provider options do not carry.
  function loadProviderModels(optionValue: string, opts?: { entry?: string; refresh?: boolean }) {
    const slash = optionValue.indexOf("/");
    const type = slash < 0 ? optionValue : optionValue.slice(0, slash);
    const name = slash < 0 ? optionValue : optionValue.slice(slash + 1);
    return runApi(getProviderOptionModels(base, type, name, opts));
  }
  let catalog = $state<AgentConnector[]>([]);
  let catalogError = $state("");
  let catalogLoading = $state(true);
  let projects = $state<PickerProject[]>([]);
  // The agent's own project is often hidden from the picker list; keep it
  // selectable so the select never shows a blank value.
  const projectChoices = $derived.by(() => {
    const own = agent.project_id;
    if (!own || projects.some((p) => p.id === own)) return projects;
    return [{ id: own, name: `${agent.name} (this agent's project)` }, ...projects];
  });
  let pruned = $state(0);
  let grantErrors = $state<GrantErrors | null>(null);
  let saving = $state(false);
  let error = $state("");
  let status = $state<"" | "saving" | "saved" | "error">("");
  let slow = $state(false);
  // failedKey is the patch the server last refused: it is not re-sent on
  // its own (that would loop), only after another edit or Retry.
  let failedKey = $state("");
  let confirmDelete = $state(false);

  /* Settings › Captain: "Make Captain" moves the role here in one server
     transaction. The current Captain shows a read-only line instead of a
     switch, so the Team is never left without one. A shared agent is
     refused until its shares are gone, so they are counted first. */
  const currentCaptain = $derived(agents.find((a) => a.is_captain && a.id !== agent.id));
  let captainShares = $state<number | null>(null);
  let confirmCaptain = $state(false);
  let captainSaving = $state(false);
  let captainError = $state("");
  // "Give @x your access": ticked each time the confirm opens.
  let captainGiveAccess = $state(true);
  $effect(() => {
    if (view !== "captain" || agent.is_captain || remote) return;
    const id = agent.id;
    captainShares = null;
    runApi(listAgentShares(base, id))
      .then((r) => { if (agent.id === id) captainShares = r.shares?.length ?? 0; })
      .catch(() => { if (agent.id === id) captainShares = 0; });
  });
  const captainReason = $derived(captainBlock(agent, captainShares ?? 0));
  async function doMakeCaptain() {
    captainSaving = true;
    captainError = "";
    try {
      const { agent: a, accessFailed } = await makeCaptainWithAccess(base, agent.id, captainGiveAccess);
      saved = a;
      draft.manage_agents = a.manage_agents ?? a.is_captain;
      // Only a given access overrides the Access draft; unticked (or a
      // failed update) keeps the user's unsaved edits.
      if (captainGiveAccess && !accessFailed) {
        draft.run_as = a.run_as ?? "caller";
        draft.access_mode = normalizeAccessMode(a.access_mode);
      }
      onSaved(a);
      confirmCaptain = false;
      if (!accessFailed) toastOk(`@${a.handle} is now your Team's Captain`);
    } catch (err) {
      captainError = err instanceof Error ? err.message : String(err);
    } finally {
      captainSaving = false;
    }
  }
  // "Also delete its project" starts ticked; unticked keeps the chats as
  // a normal project. Ticked needs the agent's name typed.
  let alsoDeleteProject = $state(true);
  let typedName = $state("");
  let projectPreview = $state<AgentProjectPreview | null>(null);
  const agentLabel = $derived(agent.name || agent.handle);
  function openDelete() {
    // A remote agent's project is only its transcript: kept by default.
    alsoDeleteProject = !remote;
    typedName = "";
    projectPreview = null;
    confirmDelete = true;
    if (!agent.project_id) return;
    fetch(`${base}/projects/${encodeURIComponent(agent.project_id)}/delete-preview`, { credentials: "same-origin" })
      .then(async (r) => { if (r.ok) projectPreview = (await r.json()) as AgentProjectPreview; })
      .catch(() => {});
  }

  onMount(() => {
    loadAgent(agent.id);
    runApi(getProviderOptions(base)).then((p) => { providers = p; }).catch(() => {});
    runApi(getProjectOptions(base, { hideTeam: true, include: [agent.project_id] })).then((p) => { projects = p ?? []; }).catch(() => {});
    runApi(listAgentConnectors(base))
      .then((c) => {
        catalog = c ?? [];
        // The server rejects a list naming access the owner lost; drop it
        // from the draft up front and say so, rather than failing the save.
        const p = pruneGrants(draft.grants, catalog);
        if (p.dropped > 0) {
          draft.grants = p.grants;
          pruned = p.dropped;
        }
      })
      .catch((e) => { catalogError = e instanceof Error ? e.message : String(e); })
      .finally(() => { catalogLoading = false; });
  });

  /* Switching the project reloads the persona fields from it at once
     (before Save), so the form shows what the agent will become. Back to
     the agent's own project restores what it has now. Whatever is in the
     fields at Save is written to the newly picked project. */
  let projectLoading = $state(false);
  async function switchProject(id: string) {
    draft.project_id = id;
    if (!id || id === agent.project_id) {
      Object.assign(draft, {
        name: agent.name, description: agent.description, system_prompt: agent.system_prompt,
        pick: joinPick(agent.provider, agent.model), effort: agent.effort ?? "",
      });
      return;
    }
    projectLoading = true;
    error = "";
    try {
      const p = await runApi(getProjectPersona(base, id));
      if (draft.project_id !== id) return;
      Object.assign(draft, {
        name: p.name || draft.handle, description: p.description, system_prompt: p.system_prompt,
        pick: joinPick(p.provider, p.model), effort: "",
      });
    } catch (e) {
      error = e instanceof Error ? e.message : String(e);
    } finally {
      projectLoading = false;
    }
  }
  const projectSwitched = $derived(!!draft.project_id && draft.project_id !== agent.project_id);

  /* The server counts every user of the project (other owners' agents,
     web/channel chats); the local roster is the fallback for an older one. */
  const sharedWith = $derived(
    agent.shared_with ??
      (agent.project_id ? agents.filter((a) => a.id !== agent.id && a.project_id === agent.project_id).length : 0),
  );

  /* One ✨ panel: what to change, and which fields it may rewrite. It reads
     the form as it is now; the draft only lands on Use, and only in the
     ticked fields (then autosaves like typing). Name is off by default so
     an improve does not rename the agent unasked. */
  let improveText = $state("");
  let improveFields = $state<Record<PersonaUpdateField, boolean>>({ name: false, tagline: true, description: true, system_prompt: true });
  /* A remote agent runs elsewhere, so its system prompt slot holds its
     agent description instead: what it does and when to call it, read by
     the Captain and never sent to the remote. */
  const personaFields = $derived(
    remote ? PERSONA_UPDATE_FIELDS.map((f) => (f.key === "system_prompt" ? { ...f, label: "Agent description" } : f)) : PERSONA_UPDATE_FIELDS,
  );
  const improvePicked = $derived(personaFields.filter((f) => improveFields[f.key]).map((f) => f.key));
  const genInput = () =>
    improveInput(improveText, {
      name: draft.name, tagline: draft.tagline, description: draft.description, system_prompt: draft.system_prompt,
    }, improvePicked, catalog);
  const genRefuse = () => {
    if (improvePicked.length === 0) return "Pick at least one field to update.";
    return improveText.trim() || draft.name.trim() || draft.description.trim() || draft.system_prompt.trim()
      ? "" : "Say what the agent should do, or write a name, description or system prompt first.";
  };
  const currentPicked = $derived(improvePicked.map((k) => draft[k]).filter((v) => v.trim()).join(" — "));
  function useImprove(d: PersonaDraft) {
    for (const k of improvePicked) if (d[k]?.trim()) draft[k] = k === "tagline" ? d[k].slice(0, TAGLINE_MAX) : d[k];
  }

  /* ── save ──────────────────────────────────────────────────────── */
  const patch = $derived.by((): AgentWrite => {
    const p: AgentWrite = {};
    const d = draft;
    if (d.handle !== saved.handle) p.handle = d.handle;
    // "" would be a 400: an agent always has a project.
    if (d.project_id && d.project_id !== saved.project_id) p.project_id = d.project_id;
    if (d.name !== saved.name) p.name = d.name;
    if (d.tagline !== (saved.tagline ?? "")) p.tagline = d.tagline;
    if (d.description !== saved.description) p.description = d.description;
    if (d.system_prompt !== saved.system_prompt) p.system_prompt = d.system_prompt;
    if (d.pick !== joinPick(saved.provider, saved.model)) {
      const { provider, model } = splitPick(d.pick);
      p.provider = provider;
      p.model = model;
    }
    // The effort belongs to the pick: sent when it changed, and the server
    // drops it on a new pick that comes without one.
    if (d.effort !== (saved.effort ?? "")) p.effort = d.effort;
    if (!sameValue(d.features, saved.features)) p.features = { ...d.features };
    // Image with no picture yet is a local, pending state (Style shows
    // Image, the editor "No image yet"): the style is not saved until an
    // upload lands (the server would turn it into Classic and the draft
    // would differ again forever), but the rest of the avatar — color,
    // shape, Reacts to — is, under the style saved before.
    {
      const av = avatarToSave(d.avatar);
      if (!sameValue(av, avatarCmp(saved.avatar))) p.avatar = av;
    }
    if (!sameValue(d.grants, grantsOf(saved.allowed_connectors))) {
      p.allowed_connectors = $state.snapshot(d.grants) as ConnectorGrant[];
    }
    if (d.include_new_connectors !== saved.include_new_connectors) p.include_new_connectors = d.include_new_connectors;
    if (d.access_mode !== normalizeAccessMode(saved.access_mode)) p.access_mode = d.access_mode;
    if (d.run_as !== (saved.run_as ?? "caller")) p.run_as = d.run_as;
    if (d.disabled !== saved.disabled) p.disabled = d.disabled;
    if (d.allow_provider_switch !== !!saved.allow_provider_switch) p.allow_provider_switch = d.allow_provider_switch;
    if (d.force_default_provider !== !!saved.force_default_provider) p.force_default_provider = d.force_default_provider;
    if (d.channel_show_teammates !== (saved.channel_show_teammates !== false)) p.channel_show_teammates = d.channel_show_teammates;
    if (d.channel_hide_interim !== (saved.channel_hide_interim !== false)) p.channel_hide_interim = d.channel_hide_interim;
    if (d.stop_after_team_task !== (saved.stop_after_team_task !== false)) p.stop_after_team_task = d.stop_after_team_task;
    if (d.use_global_prompt !== !!saved.use_global_prompt) p.use_global_prompt = d.use_global_prompt;
    if (d.show_in_projects !== (saved.show_in_projects ?? !saved.own_project)) p.show_in_projects = d.show_in_projects;
    if (d.mention_from !== mentionFromOf(saved.mention_from)) p.mention_from = d.mention_from;
    if (!sameValue(d.mention_allow, saved.mention_allow ?? [])) p.mention_allow = [...d.mention_allow];
    if (!sameValue(d.reach_allow, saved.reach_allow ?? [])) p.reach_allow = [...d.reach_allow];
    if (clampHops(d.max_hops) !== clampHops(saved.max_hops)) p.max_hops = clampHops(d.max_hops);
    if (d.manage_agents !== (saved.manage_agents ?? saved.is_captain)) p.manage_agents = d.manage_agents;
    if (!sameValue(d.captain_can, captainCanOf(saved.captain_can))) p.captain_can = { ...d.captain_can };
    if (!sameValue(d.captain_policy, captainPolicyOf(saved.captain_policy))) p.captain_policy = { ...d.captain_policy };
    if (d.admin_access !== adminAccessOf(saved.admin_access)) p.admin_access = d.admin_access;
    if (!sameValue(d.native_tools, nativeToolsOf(saved.allowed_native_tools))) p.allowed_native_tools = [...d.native_tools];
    if (!sameValue(d.bash_rules, saved.bash_rules ?? [])) p.bash_rules = d.bash_rules.map((r) => ({ ...r }));
    if (!sameValue(d.disabled_skills, saved.disabled_skills ?? [])) p.disabled_skills = [...d.disabled_skills];
    {
      const prompts = promptsToSave(d.suggested_prompts);
      if (!sameValue(prompts, saved.suggested_prompts ?? [])) p.suggested_prompts = prompts;
    }
    return p;
  });
  const dirty = $derived(Object.keys(patch).length > 0);
  const handleOk = $derived(HANDLE_RE.test(draft.handle));

  const TEXT_KEYS = ["handle", "name", "tagline", "description", "system_prompt"];
  let timer: ReturnType<typeof setTimeout> | undefined;
  $effect(() => {
    const key = patchKey(patch);
    if (!dirty || !handleOk || key === failedKey) return;
    clearTimeout(timer);
    // A burst of clicks becomes one PATCH carrying the last state; a PATCH
    // already in flight is followed by one more once it settles.
    const typing = Object.keys(patch).some((k) => TEXT_KEYS.includes(k));
    timer = setTimeout(() => void save(), typing ? TEXT_DELAY_MS : AUTOSAVE_DELAY_MS);
    return () => clearTimeout(timer);
  });
  /** flush sends a pending text edit now (field blur). */
  function flush() {
    if (!dirty || !handleOk) return;
    clearTimeout(timer);
    void save();
  }
  function retry() {
    failedKey = "";
    flush();
  }

  /* Style Image: the picture uploads at once (the server checks and
     re-encodes it); the avatar switches to it through the normal save. */
  let imgBusy = $state(false);
  let imgError = $state("");
  const avatarImage = $derived(
    isImageKind(draft.avatar.kind) && draft.avatar.image?.v
      ? { ...draft.avatar.image, src: avatarImageUrl(base, agent.id, draft.avatar.image.v) }
      : null,
  );
  async function uploadImage(f: File) {
    imgError = pickError(f);
    if (imgError) return;
    imgBusy = true;
    try {
      const r = await runApi(uploadAvatarImage(base, agent.id, await fileData(f)));
      // A new picture starts centred but keeps the chosen crop shape.
      draft.avatar = imageAvatar(draft.avatar, r.v, r.aspect, { ...DEFAULT_CROP, crop: draft.avatar.image?.crop ?? DEFAULT_CROP.crop });
    } catch (err) {
      imgError = err instanceof Error ? err.message : String(err);
    } finally {
      imgBusy = false;
    }
  }

  /** avatarCmp drops the picture's src: the API adds it on the way out
      and never stores it, so it must not make the draft look changed. */
  function avatarCmp(a: AvatarSpec): AvatarSpec {
    if (!a.image?.src) return { ...a };
    const { src: _src, ...image } = a.image;
    return { ...a, image };
  }

  /** avatarToSave is what the avatar part of a PATCH carries: the draft,
      or while Image is pending, the draft under the saved style + picture. */
  function avatarToSave(a: AvatarSpec): AvatarSpec {
    if (!pendingImage(a)) return avatarCmp(a);
    const { kind: _k, image: _i, ...rest } = a;
    const s = saved.avatar;
    return avatarCmp({ ...rest, ...(s?.kind ? { kind: s.kind } : {}), ...(s?.image ? { image: s.image } : {}) });
  }

  async function save() {
    if (!dirty || !handleOk) return;
    if (saving) return; // the effect re-fires once the in-flight PATCH settles
    const sent = $state.snapshot(patch) as AgentWrite;
    const key = patchKey(sent);
    saving = true;
    status = "saving";
    slow = false;
    const slowTimer = setTimeout(() => (slow = true), SLOW_SAVE_MS);
    error = "";
    try {
      const next = await runApi(updateAgent(base, agent.id, sent));
      onSaved(next);
      saved = next;
      // The server owns the picture's v/aspect (another tab may have
      // uploaded a new one) and normalises the rest: when the avatar was
      // not edited while this PATCH was in flight, take its answer, or the
      // draft would differ from saved forever and PATCH again and again.
      if (sent.avatar && next.avatar && sameValue(avatarToSave(draft.avatar), sent.avatar) && !pendingImage(draft.avatar)) {
        draft.avatar = avatarCmp(next.avatar);
      }
      failedKey = "";
      pruned = 0;
      grantErrors = null;
      status = "saved";
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      failedKey = key;
      status = "error";
      const ge = parseGrantErrors(msg, catalog);
      if (ge.general) {
        grantErrors = null;
        error = msg;
      } else {
        // Item-level rejections are drawn on their rows in Access.
        grantErrors = ge;
        error = view === "access" ? "" : "The server rejected some access — see the Access tab.";
      }
    } finally {
      clearTimeout(slowTimer);
      saving = false;
      slow = false;
    }
  }

  async function remove() {
    saving = true;
    error = "";
    try {
      await runApi(deleteAgent(base, agent.id, alsoDeleteProject ? "delete" : "keep"));
      onDeleted();
    } catch (e) {
      error = e instanceof Error ? e.message : String(e);
      confirmDelete = false;
    } finally {
      saving = false;
    }
  }

  const TABS: { id: SettingsTab; label: string }[] = [
    { id: "persona", label: "Persona" },
    { id: "access", label: "Access" },
    { id: "tools", label: "Tools & features" },
    { id: "skills", label: "Skills" },
    { id: "mention", label: "Mention" },
    { id: "captain", label: "Captain" },
    { id: "session", label: "Session" },
    { id: "avatar", label: "Avatar" },
    { id: "advanced", label: "Advanced" },
  ];
  /* A remote agent (A2A or Slack) has its own tab set (Remote first); a
     tab it lacks — Persona, Access, … from a menu or bookmark — opens
     Remote. */
  const remote = $derived(isRemoteAgent(agent));
  const slack = $derived(isSlackRemote(agent));
  // Sharing comes last on every agent; the Captain's tab says why it can't.
  const tabs = $derived([...(remote ? remoteSettingsTabs(agent) : TABS), { id: "sharing" as SettingsTab, label: "Sharing" }]);
  const view = $derived<SettingsTab>(tab === "sharing" ? "sharing" : remote ? remoteSettingsTab(tab) : tab === "remote" ? "persona" : tab);

  /* The Avatar tab's "hatching" sample: a hatch plays once when an agent
     is created, so the preview replays it on a loop to have something to
     show. The avatar itself skips it under prefers-reduced-motion. */
  const HATCH_REPLAY_MS = 2400;
  let hatchRun = $state(0);
  $effect(() => {
    if (view !== "avatar") return;
    const id = setInterval(() => (hatchRun += 1), HATCH_REPLAY_MS);
    return () => clearInterval(id);
  });
  const input =
    "w-full rounded-lg border border-white-300 bg-white-100 px-3 py-2 text-sm text-black-900 focus:border-green-500 focus:outline-none dark:border-navy-600 dark:bg-navy-800 dark:text-white-100";
  // "Provider in chats": one setting, stored as allow_provider_switch and
  // force_default_provider (the server keeps them in step).
  const PROVIDER_LOCK_OPTIONS = [
    { value: "locked", allow: false, label: "Locked to default", hint: "Every chat uses the provider above, chats that picked another one included, now and whenever the default changes. A chat running on a failover target stays there until failover brings it back." },
    { value: "pick", allow: true, label: "Chat may pick", hint: "A chat can pick another provider before its first message, and another model of the same provider any time. The pick stays; it never changes the agent's default." },
  ];
  const label = "mb-1 block text-xs font-medium text-black-800 dark:text-black-600";
</script>

<DrawerHeader
  title="Settings"
  subtitle={`${agent.name}${agent.tagline ? ` · ${agent.tagline}` : ""} · @${agent.handle} — chat stays behind`}
  avatar={draft.avatar}
  bordered={false}
  {onClose}
/>

<div class="flex shrink-0 gap-1 overflow-x-auto border-b border-white-300 px-6 pb-3 dark:border-navy-600" role="tablist">
  {#each tabs as t (t.id)}
    <button
      type="button"
      role="tab"
      aria-selected={view === t.id}
      class="whitespace-nowrap rounded-full px-3 py-1.5 text-xs font-medium {view === t.id
        ? 'bg-black-900 text-white-100 dark:bg-white-200 dark:text-navy-700'
        : 'text-black-800 hover:bg-white-200 dark:text-black-600 dark:hover:bg-navy-600'}"
      onclick={() => onTab(t.id)}
    >{t.label}</button>
  {/each}
</div>

<div class="min-h-0 flex-1 space-y-4 overflow-y-auto px-6 py-4" onfocusout={flush}>
  {#if view === "sharing"}
    <AgentSharingTab {base} {agent} />
  {:else if view === "persona"}
    <div>
      <p class="text-sm font-semibold text-black-900 dark:text-white-100">Persona</p>
      {#if remote}
        <p class="mt-1 text-xs text-black-800 dark:text-black-600" data-testid="as-remote-persona-note">
          It runs elsewhere, so nothing here is sent to it. Its tagline and descriptions tell the Captain and other agents when to call it.
        </p>
      {:else}
      <p class="mt-1 text-xs text-black-800 dark:text-black-600">
        Saved to the agent's project (hidden){#if sharedWith > 0} · also used by {sharedWith} agent{sharedWith === 1 ? "" : "s"}{/if}
      </p>
      {/if}
      {#if projectSwitched}
        <p class="mt-1 text-xs text-black-800 dark:text-black-600">
          {projectLoading ? "Loading persona from the new project…" : "Loaded from the new project (Advanced tab) — saved changes apply to that project."}
        </p>
      {/if}
    </div>
    <div class="rounded-xl border border-white-300 p-3 dark:border-navy-600" data-testid="as-improve">
      <label class={label} for="as-improve-text">✨ Improve with AI</label>
      <textarea
        id="as-improve-text"
        class="{input} min-h-16"
        rows="2"
        bind:value={improveText}
        placeholder="What should change? e.g. Make it more formal, always cite the source, and add a rule to never guess numbers"
      ></textarea>
      <div class="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1" role="group" aria-label="Fields to update">
        <span class="text-xs text-black-800 dark:text-black-600">Update:</span>
        {#each personaFields as f (f.key)}
          <label class="inline-flex items-center gap-1.5 text-xs text-black-900 dark:text-white-100">
            <input type="checkbox" bind:checked={improveFields[f.key]} data-testid="as-improve-{f.key}" />
            {f.label}
          </label>
        {/each}
      </div>
      <div class="mt-2">
        <AIGenerateButton
          kind={PERSONA_KIND}
          testid="as-gen"
          label={improveText.trim() ? "✨ Apply" : "✨ Improve"}
          validate={genRefuse}
          input={genInput}
          current={currentPicked}
          onUse={useImprove}
        >
          {#snippet preview(d: PersonaDraft)}
            {#each personaFields.filter((f) => improveFields[f.key]) as f (f.key)}
              <p class="mt-1 text-[11px] font-medium text-black-700 dark:text-black-600">{f.label}</p>
              <pre class="max-h-48 overflow-auto whitespace-pre-wrap font-sans text-xs text-black-900 dark:text-white-100">{d[f.key]}</pre>
            {/each}
          {/snippet}
        </AIGenerateButton>
      </div>
    </div>
    <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
      <div>
        <label class={label} for="as-name">Name</label>
        <input id="as-name" class={input} bind:value={draft.name} />
        <label class="{label} mt-3" for="as-tagline">Tagline</label>
        <input id="as-tagline" class={input} bind:value={draft.tagline} maxlength={TAGLINE_MAX} placeholder="e.g. The Critic" />
      </div>
      <div>
        <label class={label} for="as-handle">Handle</label>
        <div class="flex items-center rounded-lg border border-white-300 bg-white-100 focus-within:border-green-500 dark:border-navy-600 dark:bg-navy-800">
          <span class="pl-3 font-mono text-sm text-black-800 dark:text-black-600">@</span>
          <input
            id="as-handle"
            class="w-full min-w-0 bg-transparent py-2 pl-1 pr-3 font-mono text-sm text-black-900 focus:outline-none dark:text-white-100"
            bind:value={draft.handle}
          />
        </div>
        {#if handleOk}
          <p class="mt-1 text-xs text-black-800 dark:text-black-600">used for @mentions</p>
        {:else}
          <p class="mt-1 text-xs text-neg-400">Lowercase letters, digits and "-", 2–31 characters.</p>
        {/if}
      </div>
    </div>
    <div>
      <label class={label} for="as-desc">{remote ? "When to call it" : "Short description"}</label>
      <input
        id="as-desc"
        class={input}
        bind:value={draft.description}
        placeholder={remote ? "e.g. Answers WhatsApp Business API questions: Meta error codes, template rejections, OBA" : ""}
      />
    </div>
    <div>
      <label class={label} for="as-sys">{remote ? "Agent description" : "System prompt (persona)"}</label>
      <textarea
        id="as-sys"
        class={input}
        rows="8"
        bind:value={draft.system_prompt}
        placeholder={remote ? "What it does, what it knows, what to send it and what it cannot do" : ""}
      ></textarea>
      <div class="mt-1 flex flex-wrap items-start justify-between gap-2">
        <p class="text-xs text-black-800 dark:text-black-600">{remote ? "read by the Captain when picking who to call; not sent to the bot" : "appended after the base preset"}</p>
      </div>
    </div>
    {#if !remote}
    <div data-testid="suggested-prompts">
      <span class={label}>Suggested prompts</span>
      <p class="mb-2 text-xs text-black-800 dark:text-black-600">Up to {MAX_PROMPTS} chips shown when someone opens the agent in Slack. Title is the chip, message is what it sends.</p>
      <div class="space-y-2">
        {#each draft.suggested_prompts as p, i (i)}
          <div class="flex items-start gap-2">
            <input class="{input} w-1/3" aria-label="Prompt {i + 1} title" placeholder="Title" maxlength="75" bind:value={p.title} />
            <input class={input} aria-label="Prompt {i + 1} message" placeholder="Message it sends" bind:value={p.message} />
            <button
              type="button"
              class="mt-1.5 rounded px-2 text-sm text-black-800 hover:text-neg-400 dark:text-black-600"
              aria-label="Remove prompt {i + 1}"
              onclick={() => (draft.suggested_prompts = draft.suggested_prompts.filter((_, j) => j !== i))}
            >✕</button>
          </div>
        {/each}
      </div>
      {#if draft.suggested_prompts.length < MAX_PROMPTS}
        <button
          type="button"
          class="mt-2 text-xs font-medium text-green-600 hover:underline"
          onclick={() => (draft.suggested_prompts = [...draft.suggested_prompts, { title: "", message: "" }])}
        >+ Add prompt</button>
      {/if}
    </div>
    {/if}
  {:else if view === "access"}
    <p class="text-xs text-black-800 dark:text-black-600">
      What people can use when they chat with this agent. Each person works with their own
      access; lend single connectors of yours below.
    </p>
    {#if pruned > 0}
      <p class="text-xs text-black-800 dark:text-black-600">
        {pruned} old grant{pruned === 1 ? "" : "s"} you can no longer use {pruned === 1 ? "was" : "were"} removed from the list.
      </p>
    {/if}
    {#if agentLoading}
      <div class="space-y-2" aria-busy="true" data-testid="access-skeleton">
        {#each [0, 1, 2] as i (i)}
          <div class="h-12 animate-pulse rounded-lg bg-white-200 dark:bg-navy-600"></div>
        {/each}
      </div>
    {:else}
      <ConnectorChecklist
        {catalog}
        loading={catalogLoading}
        loadError={catalogError}
        bind:grants={draft.grants}
        bind:includeNew={draft.include_new_connectors}
        bind:runAs={draft.run_as}
        bind:accessMode={draft.access_mode}
        errors={grantErrors}
        isCaptain={agent.is_captain}
        confirmMode
      />
    {/if}
    {#key agent.id}
      {#if draft.access_mode === "roles"}
        <RolesViewer {base} agentId={agent.id} {catalog} grants={draft.grants} captainHandle={agents.find((a) => a.is_captain)?.handle ?? "captain"} />
      {/if}
      <h3 class="mb-1.5 mt-5 text-sm font-semibold text-black-900 dark:text-white-100">Admin access</h3>
      <p class="mb-2 text-xs text-black-800 dark:text-black-600">{ADMIN_ACCESS_NOTE}</p>
      <div class="space-y-2" role="radiogroup" aria-label="Admin access" data-testid="admin-access">
        {#each ADMIN_ACCESS_OPTIONS as o (o.value)}
          <label class="flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2 {draft.admin_access === o.value ? 'border-green-500 bg-green-50 dark:bg-navy-700' : 'border-white-300 dark:border-navy-600'}">
            <input type="radio" name="admin-access" class="mt-1" value={o.value} checked={draft.admin_access === o.value} onchange={() => (draft.admin_access = o.value)} />
            <span>
              <span class="block text-sm font-medium text-black-900 dark:text-white-100">{o.label}</span>
              <span class="block text-xs text-black-800 dark:text-black-600">{o.hint}</span>
            </span>
          </label>
        {/each}
      </div>
      <AccessHistory {base} agentId={agent.id} />
      {#if agent.project_id}
        <h3 class="mb-1.5 mt-5 text-sm font-semibold text-black-900 dark:text-white-100">Access requests</h3>
        <ProjectAccessRequests {base} projectId={agent.project_id} />
      {/if}
    {/key}
  {:else if view === "tools"}
    <div>
      <p class="text-sm font-semibold text-black-900 dark:text-white-100">Tools &amp; features</p>
      <p class="mt-1 text-xs text-black-800 dark:text-black-600">Panels of the agent's chat. Files shows while Read, Edit or Write is on and Process while Bash is on; Notes, Tickets, Source, Scheduled and Sub-agents follow Access › Platform, and the Browser tab follows the Playwright connector in Access › Connectors.</p>
    </div>
    <NativeToolsSection
      tools={draft.native_tools}
      rules={draft.bash_rules}
      enforced={agent.native_tools_enforced}
      provider={splitPick(draft.pick).provider || agent.provider}
      onTools={(t) => (draft.native_tools = t)}
      onRules={(r) => (draft.bash_rules = r)}
    />
  {:else if view === "skills"}
    {#key agent.id}
      <AgentSkillsTab {base} agentId={agent.id} mainSessionId={agent.main_session_id} disabled={draft.disabled_skills} onChange={(d) => (draft.disabled_skills = d)} />
    {/key}
  {:else if view === "session"}
    {#key agent.id}
      <AgentSessionTab {base} agentId={agent.id} onOpenConnections={() => navigate({ handle: agent.handle, session: null, panel: { kind: "connections" } })} />
    {/key}
  {:else if view === "avatar"}
    <div class="flex items-center gap-4">
      <AgentAvatar kind={draft.avatar.kind} shape={draft.avatar.shape} expression={draft.avatar.expression} color={draft.avatar.color} image={avatarImage} size={72} live />
      <AgentAvatar kind={draft.avatar.kind} shape={draft.avatar.shape} expression={draft.avatar.expression} color={draft.avatar.color} image={avatarImage} size={72} working live events={draft.avatar.events} />
      <span class="text-xs text-black-800 dark:text-black-600">idle · working</span>
    </div>
    <div>
      <span class={label}>Style</span>
      <div class="inline-flex rounded-lg border border-white-300 p-0.5 dark:border-navy-600" role="group" aria-label="Avatar kind">
        {#each [["", "Classic"], ["blob", "Blob"], ["image", "Image"]] as [k, lbl] (k)}
          <button
            type="button"
            class="rounded-md px-3 py-1 text-xs {(draft.avatar.kind ?? "") === k ? 'bg-green-500 text-white-100' : 'text-black-800 dark:text-black-600'}"
            aria-pressed={(draft.avatar.kind ?? "") === k}
            data-testid="avatar-kind-{k || 'classic'}"
            onclick={() => (draft.avatar = switchAvatarKind(draft.avatar, k))}
          >{lbl}</button>
        {/each}
      </div>
    </div>
    {#if isImageKind(draft.avatar.kind)}
      <AvatarImageEditor
        src={avatarImage?.src ?? ""}
        aspect={draft.avatar.image?.aspect ?? 1}
        crop={draft.avatar.image ?? DEFAULT_CROP}
        busy={imgBusy}
        error={imgError}
        labelClass={label}
        onFile={uploadImage}
        onReset={() => {
          // Local only, as in the mockup: the stored picture stays until a
          // new upload replaces it (or the agent is deleted).
          imgError = "";
          const { image: _img, ...rest } = draft.avatar;
          draft.avatar = rest;
        }}
        onCrop={(c) => {
          if (draft.avatar.image) draft.avatar = { ...draft.avatar, image: { ...draft.avatar.image, ...c } };
        }}
      />
      {#if pendingImage(draft.avatar)}
        <p class="text-xs text-amber-600 dark:text-amber-400" data-testid="avatar-image-pending">Not saved yet: upload a picture to use Image. Other avatar changes are saved with the current style.</p>
      {/if}
    {:else if isBlobKind(draft.avatar.kind)}
      <BlobAvatarPicker
        shape={draft.avatar.shape}
        expression={draft.avatar.expression}
        color={draft.avatar.color}
        labelClass={label}
        onChange={(l) => (draft.avatar = { kind: "blob", ...l, ...(draft.avatar.events ? { events: draft.avatar.events } : {}) })}
      />
    {:else}
    <div>
      <span class={label}>Shape</span>
      <div class="flex gap-2">
        {#each AVATAR_SHAPES as s (s)}
          <button
            type="button"
            class="rounded-xl border-2 p-1 {draft.avatar.shape === s ? 'border-green-500' : 'border-white-300 dark:border-navy-600'}"
            aria-label={s}
            aria-pressed={draft.avatar.shape === s}
            onclick={() => (draft.avatar.shape = s)}
          ><AgentAvatar shape={s} color={draft.avatar.color} size={40} /></button>
        {/each}
      </div>
    </div>
    <div>
      <span class={label}>Color</span>
      <div class="flex flex-wrap gap-2">
        {#each AVATAR_COLORS as col (col)}
          <button
            type="button"
            class="h-8 w-8 rounded-full border-2 {draft.avatar.color.toLowerCase() === col ? 'border-green-500' : 'border-transparent'}"
            style:background-color={col}
            aria-label={col}
            aria-pressed={draft.avatar.color.toLowerCase() === col}
            onclick={() => (draft.avatar.color = col)}
          ></button>
        {/each}
        <!-- Any color, not only the swatches: the server takes free hex. -->
        <input
          type="color"
          class="h-8 w-10 cursor-pointer rounded-lg border border-white-300 dark:border-navy-600 bg-transparent p-0.5"
          aria-label="Other color"
          title="Other color"
          value={colorInputValue(draft.avatar.color)}
          oninput={(e) => (draft.avatar.color = e.currentTarget.value)}
        />
      </div>
    </div>
    {/if}
    <div>
      <span class={label}>State</span>
      <div class="grid grid-cols-3 gap-3 sm:grid-cols-7">
        {#each AVATAR_STATES as st (st)}
          <div class="flex flex-col items-center gap-1.5 text-center">
            <!-- live, as in the roster and the chat header: each sample
                 moves the way that state does there. -->
            {#if st === "egg"}
              {#key hatchRun}
                <AgentAvatar kind={draft.avatar.kind} shape={draft.avatar.shape} expression={draft.avatar.expression} color={draft.avatar.color} image={avatarImage} size={40} pose={st} hatching live />
              {/key}
            {:else}
              <AgentAvatar kind={draft.avatar.kind} shape={draft.avatar.shape} expression={draft.avatar.expression} color={draft.avatar.color} image={avatarImage} size={40} pose={st} live />
            {/if}
            <span class="text-[11px] text-black-800 dark:text-black-600">{AVATAR_STATE_LABELS[st]}</span>
          </div>
        {/each}
      </div>
    </div>
    {#if isImageKind(draft.avatar.kind)}
      <!-- The image avatar's own poses (the mockup's Poses grid): each one
           moves its own way; the table below picks them per event. -->
      <div data-testid="avatar-poses">
        <p class="text-sm font-semibold text-black-900 dark:text-white-100">Poses</p>
        <p class="mt-1 text-xs text-black-800 dark:text-black-600">Every pose has its own motion. Pick them in the table below.</p>
        <div class="mt-3 grid grid-cols-3 gap-3 sm:grid-cols-7">
          {#each IMAGE_POSES as p (p)}
            <div class="flex flex-col items-center gap-1.5 text-center" data-testid="avatar-pose-{p}">
              <AgentAvatar kind={draft.avatar.kind} shape={draft.avatar.shape} color={draft.avatar.color} image={avatarImage} size={40} pose={p} live />
              <span class="text-[11px] text-black-800 dark:text-black-600">{p}</span>
            </div>
          {/each}
        </div>
      </div>
    {/if}
    <AvatarEventsTable
      kind={draft.avatar.kind}
      image={avatarImage}
      shape={draft.avatar.shape}
      color={draft.avatar.color}
      expression={draft.avatar.expression}
      events={draft.avatar.events}
      onChange={(ev) => {
        const { events: _old, ...rest } = draft.avatar;
        draft.avatar = ev ? { ...rest, events: ev } : rest;
      }}
    />
  {:else if view === "mention"}
    <div>
      <p class="text-sm font-semibold text-black-900 dark:text-white-100">Mention between agents</p>
      <p class="mt-1 text-xs text-black-800 dark:text-black-600">Who in your Team can hand @{agent.handle} a turn with an @mention. You can always mention it yourself.</p>
      {#if remote}
        <p class="mt-2 rounded-lg border border-white-300 bg-white-200 px-3 py-2 text-xs text-black-800 dark:border-navy-600 dark:bg-navy-700 dark:text-black-600" data-testid="mention-remote-note">
          This agent runs outside wick (Slack/A2A) as you. Agents that may mention it send only the mention text. "Nobody" keeps it to you alone.
        </p>
      {/if}
    </div>
    <div class="space-y-2" role="radiogroup" aria-label="Who can mention this agent" data-testid="mention-from">
      {#each MENTION_FROM_OPTIONS as o (o.value)}
        <label class="flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2 {draft.mention_from === o.value ? 'border-green-500 bg-green-50 dark:bg-navy-700' : 'border-white-300 dark:border-navy-600'}">
          <input type="radio" name="mention-from" class="mt-1" value={o.value} checked={draft.mention_from === o.value} onchange={() => (draft.mention_from = o.value)} />
          <span>
            <span class="block text-sm font-medium text-black-900 dark:text-white-100">{o.label}</span>
            <span class="block text-xs text-black-800 dark:text-black-600">{o.hint}</span>
          </span>
        </label>
      {/each}
    </div>
    {#if draft.mention_from === "list"}
      <div data-testid="mention-allow">
        <span class={label}>Agents that can mention @{agent.handle}</span>
        {#each agents.filter((a) => a.id !== agent.id) as a (a.id)}
          <label class="flex items-center gap-2 py-1 text-sm text-black-900 dark:text-white-100">
            <input
              type="checkbox"
              checked={draft.mention_allow.includes(a.id)}
              onchange={(e) => {
                const on = (e.currentTarget as HTMLInputElement).checked;
                draft.mention_allow = on ? [...draft.mention_allow, a.id] : draft.mention_allow.filter((id) => id !== a.id);
              }}
            />
            <AgentAvatar kind={a.avatar?.kind} image={a.avatar?.image} shape={a.avatar?.shape} expression={a.avatar?.expression} color={a.avatar?.color} size={20} />
            <span>{a.name}</span>
            <span class="text-xs text-black-800 dark:text-black-600">@{a.handle}</span>
          </label>
        {:else}
          <p class="text-xs text-black-800 dark:text-black-600">No other agents yet.</p>
        {/each}
      </div>
    {/if}
    <div data-testid="reach-allow">
      <span class={label}>Agents that can message any session of @{agent.handle}</span>
      <p class="mb-1 text-xs text-black-800 dark:text-black-600">Lets a checker agent send a correction straight into @{agent.handle}'s Slack thread sessions, even ones started by someone else. Leave empty to keep the usual rules.</p>
      {#each agents.filter((a) => a.id !== agent.id) as a (a.id)}
        <label class="flex items-center gap-2 py-1 text-sm text-black-900 dark:text-white-100">
          <input
            type="checkbox"
            checked={draft.reach_allow.includes(a.id)}
            onchange={(e) => {
              const on = (e.currentTarget as HTMLInputElement).checked;
              draft.reach_allow = on ? [...draft.reach_allow, a.id] : draft.reach_allow.filter((id) => id !== a.id);
            }}
          />
          <AgentAvatar kind={a.avatar?.kind} image={a.avatar?.image} shape={a.avatar?.shape} expression={a.avatar?.expression} color={a.avatar?.color} size={20} />
          <span>{a.name}</span>
          <span class="text-xs text-black-800 dark:text-black-600">@{a.handle}</span>
        </label>
      {:else}
        <p class="text-xs text-black-800 dark:text-black-600">No other agents yet.</p>
      {/each}
    </div>
    <div>
      <label class={label} for="as-max-hops">Max agent-to-agent turns in a row</label>
      <input
        id="as-max-hops"
        type="number"
        min={MAX_HOPS_MIN}
        max={MAX_HOPS_MAX}
        class="w-24 rounded-lg border border-white-300 bg-white-100 px-3 py-2 text-sm text-black-900 focus:border-green-500 focus:outline-none dark:border-navy-600 dark:bg-navy-800 dark:text-white-100"
        data-testid="max-hops"
        value={draft.max_hops}
        onchange={(e) => (draft.max_hops = clampHops(Number((e.currentTarget as HTMLInputElement).value)))}
      />
      <p class="mt-1 text-xs text-black-800 dark:text-black-600">{hopsNote(draft.max_hops)}</p>
    </div>
  {:else if view === "captain"}
    {#if agent.is_captain}
      <div class="rounded-lg border border-green-500/40 bg-green-500/10 px-3 py-2 text-sm" data-testid="captain-status">
        <p class="font-semibold text-black-900 dark:text-white-100">🧭 This agent is your Team's Captain.</p>
        <p class="mt-0.5 text-xs text-black-800 dark:text-black-600">To move the role, open another agent's Settings → Captain → Make Captain.</p>
      </div>
    {:else}
      <div class="flex items-start justify-between gap-3 rounded-lg border border-white-300 px-3 py-2 dark:border-navy-600" data-testid="captain-make">
        <span>
          <span class="block text-sm font-medium text-black-900 dark:text-white-100">Captain role</span>
          <span class="block text-xs text-black-800 dark:text-black-600">
            {#if captainReason}{captainReason}{:else if currentCaptain}@{currentCaptain.handle} is your Captain now. Make @{agent.handle} the Captain instead — name, persona, chats and memory stay as they are.{:else}Your Team has no Captain. Make @{agent.handle} the Captain.{/if}
          </span>
        </span>
        <span class="shrink-0 whitespace-nowrap">
          <Button variant="secondary" disabled={captainShares === null || !!captainReason || captainSaving} onclick={() => { captainError = ""; captainGiveAccess = true; confirmCaptain = true; }}>Make Captain</Button>
        </span>
      </div>
    {/if}
    {#if agent.is_captain}
      <div class="space-y-2" data-testid="captain-manage">
        <p class="text-sm font-semibold text-black-900 dark:text-white-100">Manage other agents</p>
        <div class="flex items-start justify-between gap-3 rounded-lg border border-white-300 px-3 py-2 dark:border-navy-600">
          <span>
            <span class="block text-sm font-medium text-black-900 dark:text-white-100">Manage other agents</span>
            <span class="block text-xs text-black-800 dark:text-black-600">{MANAGE_AGENTS_NOTE}</span>
          </span>
          <Toggle checked={draft.manage_agents} onChange={(v) => (draft.manage_agents = v)} label="Manage other agents" />
        </div>
        {#if draft.manage_agents}
          <p class="pt-2 text-sm font-semibold text-black-900 dark:text-white-100">Access proposals</p>
          <div class="space-y-2" role="radiogroup" aria-label="Auto-approve the Captain's access proposals" data-testid="captain-auto-approve">
            {#each AUTO_APPROVE_OPTIONS as o (o.value)}
              <label class="flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2 {draft.captain_policy.auto_approve === o.value ? 'border-green-500 bg-green-50 dark:bg-navy-700' : 'border-white-300 dark:border-navy-600'}">
                <input type="radio" name="captain-auto-approve" class="mt-1" value={o.value} checked={draft.captain_policy.auto_approve === o.value} onchange={() => (draft.captain_policy = { ...draft.captain_policy, auto_approve: o.value })} />
                <span>
                  <span class="block text-sm font-medium text-black-900 dark:text-white-100">{o.label}</span>
                  <span class="block text-xs text-black-800 dark:text-black-600">{o.hint}</span>
                </span>
              </label>
            {/each}
          </div>
          <p class="text-xs text-black-800 dark:text-black-600">{AUTO_APPROVE_NOTE}</p>
          <div class="flex items-start justify-between gap-3 rounded-lg border border-white-300 px-3 py-2 dark:border-navy-600" data-testid="captain-folders">
            <span>
              <span class="block text-sm font-medium text-black-900 dark:text-white-100">Organize folders</span>
              <span class="block text-xs text-black-800 dark:text-black-600">{FOLDERS_NOTE}</span>
            </span>
            <Toggle checked={!draft.captain_policy.no_folders} onChange={(v) => (draft.captain_policy = { ...draft.captain_policy, no_folders: !v })} label="Organize folders" />
          </div>
        {/if}
      </div>
    {:else}
      <div class="space-y-2" data-testid="captain-can">
        <p class="text-sm font-semibold text-black-900 dark:text-white-100">Captain can</p>
        <p class="text-xs text-black-800 dark:text-black-600">What your Captain may do to @{agent.handle}.</p>
        {#each CAPTAIN_CAN_OPTIONS as o (o.key)}
          <div class="flex items-start justify-between gap-3 rounded-lg border border-white-300 px-3 py-2 dark:border-navy-600" data-testid={`captain-can-${o.key}`}>
            <span>
              <span class="block text-sm font-medium text-black-900 dark:text-white-100">{o.label}</span>
              <span class="block text-xs text-black-800 dark:text-black-600">{o.hint}</span>
            </span>
            <Toggle checked={draft.captain_can[o.key]} onChange={(v) => (draft.captain_can = { ...draft.captain_can, [o.key]: v })} label={o.label} />
          </div>
        {/each}
        <p class="text-xs text-black-800 dark:text-black-600">{CAPTAIN_ACCESS_NOTE}</p>
      </div>
    {/if}
  {:else if view === "remote" && slack}
    <SlackRemotePanel {base} {agent} section="remote" onChanged={(r) => onSaved({ ...saved, slack_remote: r })} />
  {:else if view === "advanced" && slack}
    <SlackRemotePanel {base} {agent} section="advanced" onChanged={(r) => onSaved({ ...saved, slack_remote: r })} />
    {@render dangerZone()}
  {:else if view === "remote" && agent.kind === PLUGIN_REMOTE_KIND}
    <PluginRemotePanel {base} {agent} />
  {:else if view === "remote"}
    <RemoteAgentPanel {base} {agent} section="remote" onChanged={(r) => onSaved({ ...saved, remote: r })} />
  {:else if view === "advanced" && remote}
    <RemoteAgentPanel {base} {agent} section="advanced" onChanged={(r) => onSaved({ ...saved, remote: r })} />
    {@render dangerZone()}
  {:else if view === "advanced"}
    <div>
      <p class="text-sm font-semibold text-black-900 dark:text-white-100">Advanced</p>
      <p class="mt-1 text-xs text-black-800 dark:text-black-600">The project behind this agent — usually best left alone.</p>
    </div>
    <div>
      <label class={label} for="as-project">Project</label>
      <select id="as-project" class={input} value={draft.project_id} onchange={(e) => switchProject((e.currentTarget as HTMLSelectElement).value)}>
        {#each projectChoices as p (p.id)}
          <option value={p.id}>{projectOptionLabel(p)}</option>
        {/each}
      </select>
      <p class="mt-1 text-xs text-black-800 dark:text-black-600">
        Switching projects reloads the persona from that project at once, and saved persona changes apply to it; old chats stay in the old project.
      </p>
    </div>
    {#if saved.own_project && draft.project_id === saved.project_id}
      <div data-testid="as-show-in-projects">
        <div class="flex items-start justify-between gap-3 rounded-lg border border-white-300 px-3 py-2 dark:border-navy-600">
          <span>
            <span class="block text-sm font-medium text-black-900 dark:text-white-100">Keep the project in Agents → Projects</span>
            <span class="block text-xs text-black-800 dark:text-black-600">On: the project is listed in Agents → Projects as well as in Team. Off: only in Team (still reachable from this agent).</span>
          </span>
          <Toggle checked={draft.show_in_projects} onChange={(v) => (draft.show_in_projects = v)} label="Keep the project in Agents → Projects" />
        </div>
      </div>
    {/if}
    <div>
      <span class={label}>Provider / model</span>
      <ProviderPicker
        options={buildProviderOptions(providers, draft.pick)}
        value={draft.pick}
        onChange={(v) => { if (v !== draft.pick) draft.effort = ""; draft.pick = v; }}
        placeholder="Default project"
        loadModels={loadProviderModels}
      />
      {#if splitPick(draft.pick).provider}
        <div class="mt-2">
          <EffortField
            provider={splitPick(draft.pick).provider}
            model={splitPick(draft.pick).model}
            value={draft.effort}
            onChange={(v) => (draft.effort = v)}
            load={(prov, model) => runApi(getProviderEffort(base, prov, model))}
          />
        </div>
      {/if}
    </div>
    <div class="space-y-2" role="radiogroup" aria-label="Provider in chats" data-testid="as-provider-lock">
      <span class={label}>Provider in chats</span>
      {#each PROVIDER_LOCK_OPTIONS as o (o.value)}
        <label class="flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2 {draft.allow_provider_switch === o.allow ? 'border-green-500 bg-green-50 dark:bg-navy-700' : 'border-white-300 dark:border-navy-600'}">
          <input type="radio" name="provider-lock" class="mt-1" value={o.value} checked={draft.allow_provider_switch === o.allow} onchange={() => { draft.allow_provider_switch = o.allow; draft.force_default_provider = !o.allow; }} />
          <span>
            <span class="block text-sm font-medium text-black-900 dark:text-white-100">{o.label}</span>
            <span class="block text-xs text-black-800 dark:text-black-600">{o.hint}</span>
          </span>
        </label>
      {/each}
    </div>
    <div data-testid="as-show-teammates">
      <div class="flex items-start justify-between gap-3 rounded-lg border border-white-300 px-3 py-2 dark:border-navy-600">
        <span>
          <span class="block text-sm font-medium text-black-900 dark:text-white-100">Show teammates in channels</span>
          <span class="block text-xs text-black-800 dark:text-black-600">When off, channels see one agent working; teammates and their names stay in the web view only.</span>
        </span>
        <Toggle checked={draft.channel_show_teammates} onChange={(v) => (draft.channel_show_teammates = v)} label="Show teammates in channels" />
      </div>
    </div>
    <div data-testid="as-hide-interim">
      <div class="flex items-start justify-between gap-3 rounded-lg border border-white-300 px-3 py-2 dark:border-navy-600">
        <span>
          <span class="block text-sm font-medium text-black-900 dark:text-white-100">Hide in-between messages in channels</span>
          <span class="block text-xs text-black-800 dark:text-black-600">Status lines the lead writes while teammates work stay out of Slack and Telegram; the final answer always posts.</span>
        </span>
        <Toggle checked={draft.channel_hide_interim} onChange={(v) => (draft.channel_hide_interim = v)} label="Hide in-between messages in channels" />
      </div>
    </div>
    <div data-testid="as-stop-after-team-task">
      <div class="flex items-start justify-between gap-3 rounded-lg border border-white-300 px-3 py-2 dark:border-navy-600">
        <span>
          <span class="block text-sm font-medium text-black-900 dark:text-white-100">Stop after answering a teammate</span>
          <span class="block text-xs text-black-800 dark:text-black-600">Once this agent answered a task another agent sent it, its process stops right away instead of idling until the idle timeout, so team exchanges do not pile up running agents. The chat resumes where it left off on its next message.</span>
        </span>
        <Toggle checked={draft.stop_after_team_task} onChange={(v) => (draft.stop_after_team_task = v)} label="Stop after answering a teammate" />
      </div>
    </div>
    {@render dangerZone()}
  {/if}
  {#if error}<p class="text-sm text-neg-400">{error}</p>{/if}
</div>

<div class="flex items-center justify-end gap-2 border-t border-white-300 px-6 py-4 dark:border-navy-600">
  <span class="mr-auto flex items-center gap-2 text-xs" aria-live="polite" data-testid="autosave-status">
    {#if status === "saving" || (dirty && handleOk && patchKey(patch) !== failedKey)}
      <span class="text-black-800 dark:text-black-600">{slow ? "Still saving…" : "Saving…"}</span>
    {:else if status === "error"}
      <span class="text-neg-400">Couldn't save</span><span aria-hidden="true" class="text-black-700">·</span>
      <button type="button" class="font-medium text-green-600 hover:underline" onclick={retry}>Retry</button>
    {:else if !handleOk}
      <span class="text-neg-400">Not saved — fix the handle</span>
    {:else if status === "saved"}
      <span class="text-black-800 dark:text-black-600">Saved ✓</span>
    {:else}
      <span class="text-black-700 dark:text-black-700">All changes saved</span>
    {/if}
  </span>
  <button type="button" class="rounded-lg px-4 py-2 text-sm text-black-800 hover:bg-white-200 dark:text-black-600 dark:hover:bg-navy-600" onclick={onClose}>Close</button>
</div>

{#snippet dangerZone()}
    <div class="space-y-3 border-t border-white-300 pt-4 dark:border-navy-600">
      <p class="text-sm font-semibold text-neg-400">Danger zone</p>
      <div class="divide-y divide-white-300 rounded-lg border border-neg-300 dark:divide-navy-600" data-testid="danger-zone">
        <label class="flex cursor-pointer items-start gap-3 px-3 py-3">
          <input type="checkbox" class="mt-1" checked={draft.disabled} onchange={(e) => (draft.disabled = e.currentTarget.checked)} aria-describedby="agent-disable-hint" />
          <span>
            <span class="block text-sm font-medium text-black-900 dark:text-white-100">Disable agent</span>
            <span id="agent-disable-hint" class="block text-xs text-black-800 dark:text-black-600">
              It stops taking @mentions, Team messages and Slack, leaves the Team roster, and its scheduled messages are held until you enable it again. Its chats and memory stay.
            </span>
          </span>
        </label>
        <div class="flex items-start justify-between gap-3 px-3 py-3">
          <div>
            <p class="text-sm font-medium text-black-900 dark:text-white-100">Delete agent</p>
            <p class="text-xs text-black-800 dark:text-black-600">
              You choose what happens to its chats and memory.
              {#if agent.is_captain}The Captain cannot be deleted while other agents exist.{/if}
            </p>
          </div>
          <button type="button" class="shrink-0 rounded-lg border border-neg-300 px-3 py-1 text-sm text-neg-400 hover:bg-neg-100 dark:hover:bg-navy-600" onclick={openDelete}>Delete agent…</button>
        </div>
      </div>
    </div>
{/snippet}

<Modal open={confirmDelete} title={`Delete agent ${agent.name || agent.handle}?`} onClose={() => (confirmDelete = false)} size="sm">
  <div class="space-y-3" data-testid="agent-delete-modes">
    <label class="flex items-start gap-2 text-sm text-black-900 dark:text-white-100">
      <input type="checkbox" bind:checked={alsoDeleteProject} class="mt-1" />
      <span>{remote ? "Also delete its chats (the transcript wick kept)" : "Also delete its project (chats, history, files, memory)"}</span>
    </label>
    {#if alsoDeleteProject}
      <p class="rounded-lg border border-neg-400/40 bg-neg-400/10 px-3 py-2 text-xs leading-relaxed text-neg-400" role="alert" data-testid="agent-delete-alert">
        {deleteAlert(projectPreview)}
      </p>
      <label class="block text-xs text-black-800 dark:text-black-600">
        Type <span class="font-semibold text-black-900 dark:text-white-100">{agentLabel}</span> to confirm
        <input class="mt-1 w-full rounded-lg border border-white-300 bg-white-100 px-3 py-2 text-sm text-black-900 focus:border-neg-400 focus:outline-none dark:border-navy-600 dark:bg-navy-800 dark:text-white-100" bind:value={typedName} aria-label="Agent name" />
      </label>
    {:else}
      <p class="text-xs text-black-700 dark:text-black-600">Its chats stay as a normal project in the sidebar.</p>
    {/if}
  </div>
  {#snippet footer()}
    <Button variant="secondary" onclick={() => (confirmDelete = false)}>Cancel</Button>
    <Button variant="danger" disabled={saving || !canDeleteAgent(alsoDeleteProject, typedName, agentLabel)} onclick={remove}>{alsoDeleteProject ? "Delete agent and project" : "Delete agent"}</Button>
  {/snippet}
</Modal>

<Modal open={confirmCaptain} title={`Make @${agent.handle} the Captain?`} onClose={() => (confirmCaptain = false)} size="sm">
  <div class="space-y-2 text-sm text-black-900 dark:text-white-100" data-testid="captain-confirm">
    <p>
      {#if currentCaptain}<b>@{currentCaptain.handle}</b> stops being the Captain;{" "}{/if}<b>@{agent.handle}</b> takes over coordinating your Team.
    </p>
    <p class="text-xs text-black-800 dark:text-black-600">Only the role moves: names, personas, chats and memory stay as they are. Mentions set to "Captain only" now come from @{agent.handle}.</p>
    <label class="flex items-start gap-2 text-sm text-black-900 dark:text-white-100" data-testid="captain-give-access">
      <input type="checkbox" class="mt-1" bind:checked={captainGiveAccess} />
      <span>Give @{agent.handle} your access<br /><span class="text-xs text-black-800 dark:text-black-600">{OWNER_ACCESS_HINT} Today: {accessToday(saved)}. Untick to keep that.</span></span>
    </label>
    {#if captainError}<p class="text-xs text-neg-400" role="alert">{captainError}</p>{/if}
  </div>
  {#snippet footer()}
    <Button variant="secondary" onclick={() => (confirmCaptain = false)}>Cancel</Button>
    <Button disabled={captainSaving} onclick={doMakeCaptain}>Make Captain</Button>
  {/snippet}
</Modal>
