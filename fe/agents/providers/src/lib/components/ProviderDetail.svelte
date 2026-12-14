<script lang="ts">
  import { sendModeNote } from "../sendmode";
  import CollapsibleSection from "$lib/components/CollapsibleSection.svelte";
  import { onMount } from "svelte";
  import { ConfirmDialog, KvList, Breadcrumb, Modal, Select, Button, TextInput, ProviderIcon, EffortField, type BreadcrumbItem } from "@wick-fe/common-ui";
  import { toastOk, toastError } from "@wick-fe/common-stores";
  import {
    apiGetProviderDetail,
    apiSaveProviderDetail,
    apiSaveConfigKey,
    apiHookCheck,
    apiHookEnable,
    apiHookDisable,
    apiDeleteProvider,
    apiRenameProvider,
    apiProbeGate,
    apiGetProviderCatalog,
    apiSaveAIRouter,
    apiSaveOwnerPerms,
    apiProviderEffort,
  } from "$lib/api.js";
  import type { CatalogEntry, ProviderCatalog } from "$lib/api.js";
  import type { ProviderDetailResponse, ConfigFieldDTO, SpawnLogFileDTO } from "$lib/types.js";
  import AIRouterConfig from "$lib/components/AIRouterConfig.svelte";
  import RecentSpawns from "$lib/components/RecentSpawns.svelte";
  import { UsageReport } from "@wick-fe/common-ui";
  import ReconnectPanel from "$lib/components/ReconnectPanel.svelte";
  import ManagedBinaryPanel from "$lib/components/ManagedBinaryPanel.svelte";
  import { MANAGED_BINARY_TYPES } from "$lib/accounts";
  import TerminalPanel from "$lib/components/TerminalPanel.svelte";
  import LiveModelsPanel from "$lib/components/LiveModelsPanel.svelte";
  import IdleCompactCard from "$lib/components/IdleCompactCard.svelte";
  import FailoverCard from "$lib/components/FailoverCard.svelte";


  type Props = {
    base: string;
    type: string;
    name: string;
    onBack: () => void;
    onOpenSession: (sessionID: string) => void;
  };
  let { base, type, name, onBack, onOpenSession }: Props = $props();


  let crumbs = $derived<BreadcrumbItem[]>([
    { label: "Providers", onClick: onBack },
    { label: `${type}/${name}`, truncate: true },
  ]);

  /* A row is keyed by the field's OWN column names (`kvCols`), not always
     key/value: `env` is key|value, `extra_args` is value, `models` is id|desc.
     Anything that hardcoded key/value silently blanked the models editor. */
  type KVRow = Record<string, string>;

  let data = $state<ProviderDetailResponse | null>(null);
  /* readOnly fails CLOSED: until the payload says otherwise (and an old
     server never will), the page renders as a viewer's. Showing an
     editable form to someone whose writes get 403 is worse than showing
     a read-only one to an admin for a moment. */
  let readOnly = $derived(data?.ReadOnly ?? true);
  /* Same fail-closed rule: admin-only parts and each owner permission
     stay hidden until the payload grants them. */
  let isAdmin = $derived(data?.IsAdmin ?? false);
  let can = $derived(data?.Can);
  let loading = $state(true);
  let error = $state<string | null>(null);
  let saving = $state(false);
  let confirmDelete = $state(false);
  let showRename = $state(false);
  let renameValue = $state("");
  let renaming = $state(false);
  let togglingDisabled = $state(false);

  // The name becomes the second half of the "type/name" provider key.
  // Spaces auto-convert to '_' as the user types (matches the create
  // form); anything else outside [A-Za-z0-9_] is rejected inline. '_' is
  // the only allowed separator.
  function onRenameInput() {
    renameValue = renameValue.replace(/\s+/g, "_");
  }
  let renameError = $derived.by(() => {
    const v = renameValue.trim();
    if (v === "") return "Name is required";
    if (!/^[A-Za-z0-9_]+$/.test(v)) return "Use letters, digits or '_' only";
    if (v === name) return "That's already the current name";
    return "";
  });
  let busy = $state<Record<string, boolean>>({});

  /* Every settings section is a CollapsibleSection: closed by default,
     summary in its header, open state remembered per browser. */
  let liveCount = $state<number | null>(null);
  // Types whose binary wick downloads and switches itself.
  // Types whose binary wick downloads from GitHub releases (managedbin).
  let managedType = $derived(MANAGED_BINARY_TYPES.has(type));
  // The backend says whether this type has a web terminal (its terminal
  // registry), so a new type needs no change here.
  let hasTerminal = $derived(data?.HasTerminal ?? false);
  let configSummary = $derived.by(() => {
    const parts: string[] = [];
    const v = (k: string) => fieldValues[k] ?? "";
    if (simpleFields.some((f) => f.Key === "server_mode")) parts.push(`Server mode: ${v("server_mode") === "true" ? "on" : "off"}`);
    if (v("opencode_model").trim()) parts.push(`Model: ${v("opencode_model").trim()}`);
    parts.push(`${simpleFields.length} fields`);
    return parts.join(" · ");
  });
  let modelSummary = $derived.by(() => {
    if (liveMode) return liveCount === null ? "Live models from CLI" : `Live models: ${liveCount}`;
    if (fieldValues["model_select"] !== "true") return "Picker off";
    return `${(editorRows["models"] ?? []).length} models`;
  });


  let fieldValues = $state<Record<string, string>>({});
  let secretTouched = $state<Record<string, boolean>>({});
  /* editorRows holds parsed rows for each kvlist field, keyed by field Key */
  let editorRows = $state<Record<string, KVRow[]>>({});
  /* Editors changed here but not yet saved, and saves still in flight. A
     reload (after Save, a toggle, another card) re-seeds every editor from
     the server: without these it dropped rows typed but not yet saved, or
     fetched before an env save on blur had landed, so the rows vanished. */
  const dirtyEditors = new Set<string>();
  const pendingSaves = new Set<Promise<unknown>>();
  function trackSave<T>(p: Promise<T>): Promise<T> {
    pendingSaves.add(p);
    const done = () => { pendingSaves.delete(p); };
    p.then(done, done);
    return p;
  }
  async function settleSaves() {
    while (pendingSaves.size > 0) await Promise.allSettled([...pendingSaves]);
  }

  /* Curated env/args picker for this provider type (click-to-add known
     vars). Fetched once on mount; empty for unknown types. */
  let catalog = $state<ProviderCatalog>({ env: [], args: [] });

  /* Catalog picker modal state. `pickerField` is the editor field the
     modal adds rows to (env or extra_args); null = closed. */
  let pickerField = $state<ConfigFieldDTO | null>(null);
  let pickerSearch = $state("");
  let pickerSelected = $state<Set<string>>(new Set());

  function openPicker(f: ConfigFieldDTO) {
    pickerField = f;
    pickerSearch = "";
    pickerSelected = new Set();
  }
  function closePicker() {
    pickerField = null;
  }
  function togglePick(key: string) {
    const next = new Set(pickerSelected);
    if (next.has(key)) next.delete(key);
    else next.add(key);
    pickerSelected = next;
  }
  // Entries shown in the modal: the field's catalog filtered by search
  // (matches key or description, case-insensitive).
  let pickerEntries = $derived.by(() => {
    if (!pickerField) return [] as CatalogEntry[];
    const all = catalogFor(pickerField);
    const q = pickerSearch.trim().toLowerCase();
    if (!q) return all;
    return all.filter(
      (e) => e.key.toLowerCase().includes(q) || e.description.toLowerCase().includes(q),
    );
  });
  function addSelectedFromPicker() {
    if (!pickerField) return;
    const f = pickerField;
    const entries = catalogFor(f).filter((e) => pickerSelected.has(e.key));
    for (const e of entries) addFromCatalog(f, e);
    closePicker();
  }
  // Default value preview shown next to an entry in the modal.
  function entryDefault(e: CatalogEntry): string {
    if (e.options && e.options.length > 0) return e.options[0];
    return e.placeholder ?? "";
  }

  // entryAlreadyAdded reports whether an entry is already present in the
  // open picker field's editor — so the modal can mark it and disable its
  // checkbox (no point adding a duplicate env var; for args we match the
  // flag/`-c key=` prefix so the same knob isn't added twice).
  function entryAlreadyAdded(e: CatalogEntry): boolean {
    if (!pickerField) return false;
    const rows = editorRows[pickerField.Key] ?? [];
    if (isKeyValueEditor(pickerField)) {
      return rows.some((r) => r.key === e.key);
    }
    // value-list (args): each row's value is one token. "-c foo=" style
    // matches by prefix; bare flags match exactly.
    return rows.some((r) => {
      const v = r.value ?? "";
      return e.key.endsWith("=") ? v.startsWith(e.key) : v === e.key;
    });
  }

  function setBusy(key: string, val: boolean) {
    busy = { ...busy, [key]: val };
  }

  function kvCols(f: ConfigFieldDTO): string[] {
    if (f.Options === "") {
      return ["value"];
    }
    return f.Options.split("|");
  }

  function isKvlist(f: ConfigFieldDTO): boolean {
    return f.Type === "kvlist";
  }

  function isKeyValueEditor(f: ConfigFieldDTO): boolean {
    return isKvlist(f) && kvCols(f).length >= 2;
  }

  function isValueListEditor(f: ConfigFieldDTO): boolean {
    return isKvlist(f) && kvCols(f).length < 2;
  }

  function isSimpleField(f: ConfigFieldDTO): boolean {
    return !isKvlist(f);
  }

  // pickCols keeps only the field's own columns on a row, defaulting the
  // missing ones to "" — so a row always has exactly the shape the storage
  // format (and KvList) expects for that field.
  function pickCols(f: ConfigFieldDTO, r: Record<string, string>): KVRow {
    const out: KVRow = {};
    for (const c of kvCols(f)) {
      out[c] = r[c] ?? "";
    }
    return out;
  }

  function parseRows(f: ConfigFieldDTO): KVRow[] {
    if (f.Value === "") {
      return [];
    }
    try {
      const parsed = JSON.parse(f.Value) as Record<string, string>[];
      if (!Array.isArray(parsed)) {
        return [];
      }
      return parsed.map((r) => pickCols(f, r));
    } catch {
      return [];
    }
  }

  // serializeRows drops rows whose every column is blank, then emits the
  // field's own columns — [{key,value}] for env, [{value}] for extra_args,
  // [{id,desc}] for models.
  function serializeRows(f: ConfigFieldDTO, rows: KVRow[]): string {
    const cols = kvCols(f);
    const out = rows
      .map((r) => pickCols(f, r))
      .filter((r) => cols.some((c) => r[c].trim() !== ""));
    return JSON.stringify(out);
  }

  // fieldVisible honors the `models` ⇄ `model_select` dependency: the model
  // list only shows when model selection is enabled (mirrors the backend
  // config-tag `visible_when=model_select:true`). The toggle's live value
  // comes from fieldValues so it reacts without a reload.
  const isIdleCompactField = (f: ConfigFieldDTO) => f.Key === "idle_compact" || f.Key.startsWith("idle_compact_");
  let idleCompactFields = $derived(data ? data.ConfigFields.filter(isIdleCompactField) : []);

  function fieldVisible(f: ConfigFieldDTO): boolean {
    if (f.Key === "models") return fieldValues["model_select"] === "true";
    // Idle compact lives in its own card (IdleCompactCard), editable by
    // managers as well as admins.
    if (isIdleCompactField(f)) return false;
    return true;
  }

  // model_select + models render together in their own "Model selection"
  // card, so exclude them from the generic Configuration / value-list
  // sections (else they'd appear twice).
  // live_models / live_model_filter / live_model_default (omp/opencode's
  // "live from CLI" list) render in the same card.
  const MODEL_KEYS = new Set(["model_select", "models", "live_models", "live_model_filter", "live_model_default", "default_model", "default_effort"]);
  const isModelField = (f: ConfigFieldDTO) => MODEL_KEYS.has(f.Key);
  // Shared-CLI-server settings (opencode today, omp next): generic keys, so
  // one label + test id per key covers every provider that has them.
  const FIELD_LABELS: Record<string, string> = {
    server_mode: "Server mode",
    server_idle_minutes: "Server idle (minutes)",
    load_external_skills: "Load Claude/Codex skills",
    auto_retry_model: "Auto-retry with the next model on access error",
    auth_from: "Use login of",
    share_brain: "Share brain",
  };
  const SWITCH_TESTIDS: Record<string, string> = {
    server_mode: "server-mode-toggle",
    load_external_skills: "load-skills-toggle",
    auto_retry_model: "auto-retry-model-toggle",
    share_brain: "share-brain-toggle",
  };

  let simpleFields = $derived(data ? data.ConfigFields.filter((f) => isSimpleField(f) && !isModelField(f) && fieldVisible(f)) : []);
  let valueListFields = $derived(data ? data.ConfigFields.filter((f) => isValueListEditor(f) && !isModelField(f) && fieldVisible(f)) : []);
  // `models` is a 2-column (id|desc) kvlist, so it matches isKeyValueEditor
  // too — exclude it here as well or the Model selection card's list renders
  // a second time under Environment / key-value.
  let keyValueFields = $derived(data ? data.ConfigFields.filter((f) => isKeyValueEditor(f) && !isModelField(f)) : []);

  // The two model-picker fields, for the dedicated card.
  const modelSelectField = $derived(data?.ConfigFields.find((f) => f.Key === "model_select"));
  const modelsField = $derived(data?.ConfigFields.find((f) => f.Key === "models"));
  // Present only for omp/opencode: the CLI can list its own models.
  const liveModelsField = $derived(data?.ConfigFields.find((f) => f.Key === "live_models"));
  const liveMode = $derived(!!liveModelsField && fieldValues["live_models"] === "true");
  // Instance defaults (used when neither the session nor its project picked
  // one) live in the Model selection card, next to the list they draw from.
  const defaultModelField = $derived(data?.ConfigFields.find((f) => f.Key === "default_model"));
  const defaultEffortField = $derived(data?.ConfigFields.find((f) => f.Key === "default_effort"));
  // Suggestions for the default model: the offered list, else the seed list.
  const defaultModelChoices = $derived.by(() => {
    const ids = (modelsField ? (editorRows[modelsField.Key] ?? []) : []).map((r) => (r.id ?? "").trim()).filter(Boolean);
    return ids.length > 0 ? ids : defaultModels.map((m) => m.id);
  });
  const defaultModelOptions = $derived.by(() => {
    const cur = (fieldValues["default_model"] ?? "").trim();
    const ids = [...defaultModelChoices];
    if (cur && !ids.includes(cur)) ids.push(cur);
    return [{ label: "CLI default", value: "" }, ...ids.map((id) => ({ label: id, value: id }))];
  });

  function saveModelKey(key: string, value: string) {
    fieldValues[key] = value;
    void apiSaveConfigKey(base, type, name, key, value).then(() => load(true)).catch((e) => toastError(e instanceof Error ? e.message : String(e)));
  }
  // Per-type seed models (from the backend), shown as the effective default
  // and offered as a one-click starting point when the list is empty.
  const defaultModels = $derived(data?.DefaultModels ?? []);

  // Load the catalog defaults into the editable models list so the operator
  // can tweak from a real starting point instead of typing every name. This
  // REPLACES the current rows (not append) with the id + desc columns.
  function loadDefaultModels() {
    if (!modelsField || defaultModels.length === 0) return;
    const rows = defaultModels.map((m) => ({ id: m.id, desc: m.desc }));
    setRows(modelsField, rows);
    saveEditor(modelsField);
  }

  // AI Router local state, seeded from the loaded detail (data.AIRouter) in load().
  const airouterSupported = $derived(data?.AIRouter.Supported ?? (type === "claude" || type === "codex"));
  let airUse = $state(false);
  let airProvider = $state("");
  let airRouters = $state<{ ID: string; Name: string }[]>([]);
  let airModels = $state<Record<string, string>>({});
  let airKey = $state("");
  let airKeyMasked = $state(false);
  let airRawConfig = $state("");
  let airSaving = $state(false);

  /* Owner permissions (admin-only card): what this instance's owner may
     do to it. Order and wording follow the server's permission keys. */
  const ownerPermList: { key: string; label: string; desc: string }[] = [
    { key: "configure", label: "General settings", desc: "Max concurrent, send mode, enable/disable, server mode and the other general fields." },
    { key: "models", label: "Models", desc: "Model selection, the curated model list and live model options." },
    { key: "env", label: "Env", desc: "Environment variables passed to the CLI." },
    { key: "extra_args", label: "Extra args", desc: "Extra command-line flags passed to the CLI." },
    { key: "binary", label: "Binary path", desc: "Which binary runs on this machine." },
    { key: "extra_mcp_servers", label: "Extra MCP servers", desc: "MCP server commands the CLI starts on this machine." },
    { key: "external_skills", label: "External skills", desc: "Let the CLI load skills from the host's skill folders." },
    { key: "sandbox", label: "Sandbox mode", desc: "The codex sandbox: what a session may do on the host." },
    { key: "airouter", label: "AI Router", desc: "Router, models and API key of the AI Router." },
    { key: "airouter_raw_config", label: "AI Router raw config", desc: "Free-form env/args the AI Router injects at spawn." },
    { key: "borrow_login", label: "Borrow a login", desc: "Use another instance's login, or change the account folder." },
    { key: "rename", label: "Rename", desc: "Rename this instance." },
    { key: "delete", label: "Delete", desc: "Delete this instance." },
    { key: "storage_sync", label: "Storage sync", desc: "Run a storage sync of the login files." },
    { key: "rescan", label: "Rescan", desc: "Rescan the binary." },
    { key: "view_sessions", label: "Recent sessions", desc: "See the Recent Sessions list (time, status and spawn count only)." },
    { key: "failover", label: "Failover", desc: "Edit this instance's failover chain and reset its health status (targets must be ones you can use)." },
  ];
  let ownerPerms = $state<Record<string, boolean>>({});
  let ownerPermsSaving = $state(false);

  async function saveOwnerPerms() {
    ownerPermsSaving = true;
    try {
      ownerPerms = { ...(await apiSaveOwnerPerms(base, type, name, ownerPerms)) };
      toastOk("Owner permissions saved");
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Save failed");
    } finally {
      ownerPermsSaving = false;
    }
  }

  async function load(silent = false) {
    if (!silent) { loading = true; error = null; }
    try {
      await settleSaves();
      data = await apiGetProviderDetail(base, type, name);
      const vals: Record<string, string> = {};
      const rows: Record<string, KVRow[]> = {};
      for (const f of data.ConfigFields) {
        if (isKvlist(f)) {
          // Keep what is still being typed: the server does not have it yet.
          rows[f.Key] = dirtyEditors.has(f.Key) && editorRows[f.Key] ? editorRows[f.Key] : parseRows(f);
        } else {
          vals[f.Key] = f.IsSecret ? "" : f.Value;
        }
      }
      fieldValues = vals;
      editorRows = rows;
      secretTouched = {};
      // Seed AI Router widget state from the loaded detail payload.
      airUse = data.AIRouter.Enabled;
      airProvider = data.AIRouter.Provider;
      airRouters = data.AIRouter.Routers;
      airModels = { ...data.AIRouter.Models };
      airKeyMasked = data.AIRouter.KeySet;
      airKey = ""; // never prefill a secret; blank = keep existing
      airRawConfig = data.AIRouter.RawConfig;
      ownerPerms = { ...(data.OwnerPerms ?? {}) };
    } catch (e) {
      if (!silent) error = e instanceof Error ? e.message : "Failed to load provider detail";
    } finally {
      if (!silent) loading = false;
    }
  }

  function onSecretInput(key: string) {
    secretTouched = { ...secretTouched, [key]: true };
  }

  function buildSavePayload(): Record<string, string> {
    const payload: Record<string, string> = {};
    if (!data) {
      return payload;
    }
    for (const f of simpleFields) {
      if (f.IsSecret) {
        if (secretTouched[f.Key] && fieldValues[f.Key] !== "") {
          payload[f.Key] = fieldValues[f.Key];
        }
      } else {
        payload[f.Key] = fieldValues[f.Key] ?? "";
      }
    }
    return payload;
  }

  /* Configuration saves itself: a pick or a toggle at once, typing after a
     short pause or on blur. One save runs at a time; a change made while it
     runs is saved right after. The page is reloaded only when nothing was
     typed meanwhile, so a reload never overwrites what is being typed. */
  const AUTOSAVE_TYPING_MS = 800;
  let saveTimer: ReturnType<typeof setTimeout> | null = null;
  let saveQueued = false;
  let lastSaved = $state<number>(0);

  function scheduleSave(delay = 0) {
    if (saveTimer) clearTimeout(saveTimer);
    saveTimer = setTimeout(() => { saveTimer = null; void doSave(); }, delay);
  }

  async function doSave() {
    if (saving) { saveQueued = true; return; }
    saving = true;
    let sentPayload = "";
    try {
      await settleSaves();
      const payload = buildSavePayload();
      sentPayload = JSON.stringify(payload);
      await apiSaveProviderDetail(base, type, name, payload);
      lastSaved = Date.now();
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Save failed");
      sentPayload = "";
    } finally {
      saving = false;
    }
    const changed = sentPayload !== "" && JSON.stringify(buildSavePayload()) !== sentPayload;
    if (saveQueued || changed) {
      saveQueued = false;
      if (!saveTimer) void doSave();
      return;
    }
    if (sentPayload !== "" && !saveTimer) await load(true);
  }

  async function saveAIRouter() {
    airSaving = true;
    try {
      await apiSaveAIRouter(base, type, name, {
        use_airouter: airUse,
        provider: airProvider,
        models: airModels,
        api_key: airKey || undefined,
        raw_config: airRawConfig,
      });
      toastOk("AI Router settings saved");
      await load(true);
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Save failed");
    } finally {
      airSaving = false;
    }
  }

  function setRows(f: ConfigFieldDTO, rows: Record<string, string>[]) {
    dirtyEditors.add(f.Key);
    editorRows = {
      ...editorRows,
      [f.Key]: rows.map((r) => pickCols(f, r)),
    };
  }

  // saveEditor persists ONE kvlist field (env / extra_args / …). It does NOT
  // reload the detail afterwards: `editorRows` is already the source of truth
  // for what the user typed, and a reload re-seeds every field + re-fetches
  // `data`, which yanks focus and reorders rows mid-edit (the "page refreshes
  // while I type" bug). Persist quietly; the next real page load reconciles.
  async function saveEditor(f: ConfigFieldDTO) {
    const key = `editor-${f.Key}`;
    setBusy(key, true);
    try {
      const serialized = serializeRows(f, editorRows[f.Key] ?? []);
      await trackSave(apiSaveConfigKey(base, type, name, f.Key, serialized));
      // Still dirty if more was typed while this save was in flight.
      if (serializeRows(f, editorRows[f.Key] ?? []) === serialized) dirtyEditors.delete(f.Key);
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Save failed");
    } finally {
      setBusy(key, false);
    }
  }

  // catalogFor maps an editor field to its picker entries. Only the two
  // catalog-backed fields get a picker: `env` (env-var catalog) and
  // `extra_args` (CLI-flag catalog). Every other kvlist field (e.g.
  // `models`, which is a free list of model names, NOT CLI flags) gets no
  // catalog — the "+ Add from catalog" button is hidden and the user adds
  // rows manually. Without this guard, `models` wrongly showed the CLI-flag
  // catalog (--model, --sandbox, …).
  function catalogFor(f: ConfigFieldDTO): CatalogEntry[] {
    if (f.Key === "env") return catalog.env;
    if (f.Key === "extra_args") return catalog.args;
    return [];
  }

  // envEntryByKey maps an env var name to its catalog entry, so the
  // value cell can offer a dropdown of known options for that var.
  // Only meaningful for the `env` field. Returns undefined for unknown
  // vars (the cell falls back to a plain text input).
  function envEntryByKey(key: string): CatalogEntry | undefined {
    return catalog.env.find((e) => e.key === key);
  }

  // CUSTOM_OPTION is the sentinel a value dropdown selects to switch the
  // cell back to a free-text input (when the desired value isn't one of
  // the known options).
  const CUSTOM_OPTION = "__custom__";
  // Tracks which env rows the user forced into custom (free-text) mode,
  // keyed by row index, so picking "Custom…" sticks even if the value
  // momentarily matches an option again.
  let envCustomRows = $state<Set<number>>(new Set());
  function setEnvCustom(index: number, on: boolean) {
    const next = new Set(envCustomRows);
    if (on) next.add(index);
    else next.delete(index);
    envCustomRows = next;
  }

  // addFromCatalog appends row(s) to the editor for the picked entry,
  // pre-filling the default value (first option for bool/enum), then
  // saves.
  //
  //  - env (key-value editor): one row, entry.key in key, default in value.
  //  - extra_args (value-list editor): each row is one whitespace-split
  //    arg token, so:
  //      * "-c foo=" style (ends with "=")  -> one row "-c foo=<default>"
  //      * "--flag" with a value            -> two rows: "--flag", "<default>"
  //      * bare flag with no value          -> one row "--flag"
  function addFromCatalog(f: ConfigFieldDTO, entry: CatalogEntry) {
    const defaultVal = entry.options && entry.options.length > 0 ? entry.options[0] : (entry.placeholder ?? "");
    const existing = editorRows[f.Key] ?? [];

    if (isKeyValueEditor(f)) {
      if (existing.some((r) => r.key === entry.key)) {
        toastError(`${entry.key} is already set`);
        return;
      }
      editorRows = { ...editorRows, [f.Key]: [...existing, { key: entry.key, value: defaultVal }] };
      saveEditor(f);
      return;
    }

    // value-list editor (args)
    const rows: KVRow[] = [];
    if (entry.key.endsWith("=")) {
      rows.push({ key: "", value: entry.key + defaultVal });
    } else if (defaultVal !== "") {
      rows.push({ key: "", value: entry.key });
      rows.push({ key: "", value: defaultVal });
    } else {
      rows.push({ key: "", value: entry.key });
    }
    editorRows = { ...editorRows, [f.Key]: [...existing, ...rows] };
    saveEditor(f);
  }

  async function toggleDisabled() {
    if (!data) {
      return;
    }
    togglingDisabled = true;
    try {
      await apiSaveConfigKey(base, type, name, "disabled", data.Instance.Disabled ? "false" : "true");
      toastOk(data.Instance.Disabled ? "Provider enabled" : "Provider disabled");
      await load(true);
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Toggle failed");
    } finally {
      togglingDisabled = false;
    }
  }

  async function doHookCheck(event: string) {
    const key = `hook-check-${event}`;
    setBusy(key, true);
    try {
      await apiHookCheck(base, type, name, event);
      toastOk(`Checked ${event} hook`);
      await load(true);
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Hook check failed");
    } finally {
      setBusy(key, false);
    }
  }

  async function doHookEnable(event: string) {
    const key = `hook-enable-${event}`;
    setBusy(key, true);
    try {
      await apiHookEnable(base, type, name, event);
      toastOk(`Enabled ${event} hook`);
      await load(true);
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Enable failed");
    } finally {
      setBusy(key, false);
    }
  }

  async function doHookDisable(event: string) {
    const key = `hook-disable-${event}`;
    setBusy(key, true);
    try {
      await apiHookDisable(base, type, name, event);
      toastOk(`Disabled ${event} hook`);
      await load(true);
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Disable failed");
    } finally {
      setBusy(key, false);
    }
  }

  async function doProbeGate() {
    setBusy("probe-gate", true);
    try {
      await apiProbeGate(type, name);
      toastOk("Gate probe triggered");
      await load(true);
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Probe failed");
    } finally {
      setBusy("probe-gate", false);
    }
  }

  async function doDelete() {
    confirmDelete = false;
    setBusy("delete", true);
    try {
      await apiDeleteProvider(type, name);
      toastOk("Provider deleted");
      onBack();
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Delete failed");
      setBusy("delete", false);
    }
  }

  function openRename() {
    renameValue = name;
    showRename = true;
  }

  async function doRename() {
    if (renameError) return;
    const newName = renameValue.trim();
    renaming = true;
    try {
      const res = await apiRenameProvider(type, name, newName);
      const migrated = res.projects_migrated;
      toastOk(
        migrated > 0
          ? `Renamed to ${type}/${res.name} · ${migrated} project default${migrated === 1 ? "" : "s"} updated`
          : `Renamed to ${type}/${res.name}`,
      );
      showRename = false;
      // The route key (type/name) changed — return to the list so the
      // detail page reloads under the new name instead of 404ing on the
      // stale one.
      onBack();
    } catch (e) {
      toastError(e instanceof Error ? e.message : "Rename failed");
    } finally {
      renaming = false;
    }
  }

  onMount(async () => {
    await load();
    // The catalog feeds the CONFIG EDITOR's pickers, and its endpoint is
    // admin-only. Fetching it for a manager achieved nothing except a
    // 403 in their console, so ask only when there is an editor to fill.
    if (readOnly) return;
    apiGetProviderCatalog(base, type)
      .then((c) => { catalog = c; })
      .catch(() => { /* picker is optional — manual KvList still works */ });
  });

  let hookEvents = $derived(data ? Object.keys(data.Hooks) : []);
</script>

<ConfirmDialog
  open={confirmDelete}
  title={`Delete ${type}/${name}?`}
  body="This removes the provider instance and cannot be undone."
  confirmLabel="Delete"
  destructive={true}
  onConfirm={doDelete}
  onCancel={() => { confirmDelete = false; }}
/>

<Modal open={showRename} title={`Rename ${type}/${name}`} size="md" onClose={() => { showRename = false; }}>
  <div class="space-y-3">
    <div>
      <label for="rename-input" class="block text-xs text-black-700 dark:text-black-600 mb-1">New name</label>
      <div class="flex items-center gap-1.5">
        <span class="font-mono text-sm text-black-700 dark:text-black-600 shrink-0">{type}/</span>
        <input
          id="rename-input"
          type="text"
          bind:value={renameValue}
          oninput={onRenameInput}
          onkeydown={(e) => { if (e.key === "Enter" && !renameError && !renaming) doRename(); }}
          placeholder="abc_a"
          class="w-full rounded-lg border border-white-400 dark:border-navy-600 bg-white-100 dark:bg-navy-800 px-3 py-2 text-sm font-mono text-black-900 dark:text-white-100 outline-none focus:border-green-500 focus:ring-2 focus:ring-green-200 dark:focus:ring-green-800"
        />
      </div>
      {#if renameValue.trim() !== "" && renameError}
        <p class="mt-1.5 text-[11px] text-red-600 dark:text-red-400">{renameError}</p>
      {:else}
        <p class="mt-1.5 text-[11px] text-black-700 dark:text-black-600">Letters, digits and '_' only. Spaces auto-convert to '_' (e.g. abc_a).</p>
      {/if}
    </div>
    <div class="rounded-lg border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-900/20 px-3 py-2.5 text-[11px] leading-relaxed text-amber-800 dark:text-amber-300">
      <p class="font-semibold mb-0.5">Heads up</p>
      <p>Projects whose default provider is this instance are re-pointed automatically.</p>
      <p class="mt-1">Existing sessions keep the old provider and may error on next message — open the session and pick the provider again to fix it.</p>
    </div>
  </div>
  {#snippet footer()}
    <Button variant="secondary" disabled={renaming} onclick={() => { showRename = false; }}>Cancel</Button>
    <Button variant="primary" disabled={renaming || !!renameError} onclick={doRename}>{renaming ? "Renaming…" : "Rename"}</Button>
  {/snippet}
</Modal>

<Modal
  open={pickerField !== null}
  title={pickerField ? `Add to ${pickerField.Key}` : ""}
  size="lg"
  onClose={closePicker}
>
  <div class="space-y-3">
    <TextInput
      value={pickerSearch}
      onChange={(v) => { pickerSearch = v; }}
      type="search"
      placeholder="Search by name or description…"
    />
    <div class="max-h-[55vh] overflow-y-auto space-y-1">
      {#if pickerEntries.length === 0}
        <p class="py-6 text-center text-xs text-black-700 dark:text-black-600">No matches.</p>
      {/if}
      {#each pickerEntries as entry (entry.key)}
        {@const def = entryDefault(entry)}
        {@const added = entryAlreadyAdded(entry)}
        <label
          class="flex items-start gap-3 rounded-lg px-2 py-2 {added ? 'opacity-60 cursor-not-allowed' : 'cursor-pointer hover:bg-white-200 dark:hover:bg-navy-800'}"
        >
          <input
            type="checkbox"
            checked={added || pickerSelected.has(entry.key)}
            disabled={added}
            onchange={() => togglePick(entry.key)}
            class="mt-0.5 h-4 w-4 shrink-0 accent-green-600 disabled:cursor-not-allowed"
          />
          <span class="min-w-0 flex-1">
            <span class="flex items-baseline gap-2 flex-wrap">
              <span class="font-mono text-xs font-semibold text-black-900 dark:text-white-100 break-all">{entry.key}</span>
              {#if added}
                <span class="rounded bg-green-50 dark:bg-green-900 px-1.5 py-0.5 text-[10px] font-semibold text-green-700 dark:text-green-300">already added</span>
              {/if}
              {#if def !== ""}
                <span class="rounded bg-white-300 dark:bg-navy-600 px-1.5 py-0.5 text-[10px] font-mono text-black-700 dark:text-black-600">default: {def}</span>
              {/if}
              {#if entry.options && entry.options.length > 0}
                <span class="text-[10px] text-black-600 dark:text-black-700">{entry.options.join(" / ")}</span>
              {/if}
            </span>
            <span class="mt-0.5 block text-[11px] text-black-700 dark:text-black-600 leading-relaxed">{entry.description}</span>
          </span>
        </label>
      {/each}
    </div>
  </div>
  {#snippet footer()}
    <span class="mr-auto text-xs text-black-700 dark:text-black-600">{pickerSelected.size} selected</span>
    <Button variant="secondary" onclick={closePicker}>Cancel</Button>
    <Button variant="primary" disabled={pickerSelected.size === 0} onclick={addSelectedFromPicker}>
      Add {pickerSelected.size} selected
    </Button>
  {/snippet}
</Modal>

<div class="space-y-4">
  <!-- Header -->
  <Breadcrumb items={crumbs} />
  <div class="flex items-center justify-between gap-3 flex-wrap">
    <div class="flex items-center gap-2 flex-wrap">
      <ProviderIcon value={type} class="w-6 h-6 shrink-0" />
      {#if !can?.Rename}
        <span class="text-lg font-semibold text-black-900 dark:text-white-100">{type}/{name}</span>
      {:else}
      <button
        type="button"
        onclick={openRename}
        ondblclick={openRename}
        title="Rename this provider"
        class="group flex items-center gap-1.5 rounded px-1 -mx-1 hover:bg-white-200 dark:hover:bg-navy-800 transition-colors"
      >
        <span class="text-lg font-semibold text-black-900 dark:text-white-100">{type}/{name}</span>
        <svg
          class="w-4 h-4 text-black-700 dark:text-black-600 opacity-60 group-hover:opacity-100 transition-opacity shrink-0"
          fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24" aria-hidden="true"
        >
          <path stroke-linecap="round" stroke-linejoin="round" d="M11 5H6a2 2 0 00-2 2v11a2 2 0 002 2h11a2 2 0 002-2v-5m-1.414-9.414a2 2 0 112.828 2.828L11.828 15H9v-2.828l8.586-8.586z"/>
        </svg>
      </button>
      {/if}
      {#if data}
        {#if !data.PathFound}
          <span class="rounded bg-red-50 dark:bg-red-900 px-2 py-0.5 text-xs font-medium text-red-700 dark:text-red-300">not found</span>
        {:else}
          <span class="rounded bg-green-50 dark:bg-green-900 px-2 py-0.5 text-xs font-medium text-green-700 dark:text-green-300">{data.Version}</span>
        {/if}
        {#if data.ActiveCount > 0}
          <span class="rounded bg-blue-500/10 dark:bg-blue-500/20 px-2 py-0.5 text-xs font-medium text-blue-600 dark:text-blue-400">{data.ActiveCount} active</span>
        {/if}
      {/if}
    </div>
    {#if data && readOnly}
      <div class="flex items-center gap-2">
      <span
        class={`rounded-lg border px-3 py-1.5 text-xs font-medium ${data.Instance.Disabled
          ? "border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-900 text-amber-800 dark:text-amber-300"
          : "border-green-300 dark:border-green-700 bg-green-50 dark:bg-green-900 text-green-700 dark:text-green-300"}`}
      >{data.Instance.Disabled ? "Disabled" : "Enabled"}</span>
      <!-- Delete is its own owner permission, independent of editing. -->
      {#if can?.Delete}
        <button
          onclick={() => { confirmDelete = true; }}
          disabled={busy["delete"]}
          class="rounded-lg border border-red-300 dark:border-red-700 bg-red-50 dark:bg-red-900 px-4 py-2 text-xs font-semibold text-red-700 dark:text-red-300 hover:bg-red-300/40 dark:hover:bg-red-800 disabled:opacity-50 transition-colors"
        >Delete</button>
      {/if}
      </div>
    {:else if data}
      <div class="flex items-center gap-2">
        {#if data.Instance.Disabled}
          <button
            onclick={toggleDisabled}
            disabled={togglingDisabled}
            title="Click to enable this provider"
            class="flex items-center gap-2 rounded-lg border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-900 px-4 py-2 text-xs font-semibold text-amber-800 dark:text-amber-300 hover:bg-amber-300/40 dark:hover:bg-amber-700 disabled:opacity-50 transition-colors"
          >
            <span class="inline-block w-2 h-2 rounded-full bg-amber-500"></span>
            Disabled — click to enable
          </button>
        {:else}
          <button
            onclick={toggleDisabled}
            disabled={togglingDisabled}
            title="Click to disable this provider"
            class="flex items-center gap-2 rounded-lg border border-green-300 dark:border-green-700 bg-green-50 dark:bg-green-900 px-4 py-2 text-xs font-semibold text-green-700 dark:text-green-300 hover:bg-green-200 dark:hover:bg-green-800 disabled:opacity-50 transition-colors"
          >
            <span class="inline-block w-2 h-2 rounded-full bg-green-500"></span>
            Enabled — click to disable
          </button>
        {/if}
        {#if can?.Delete}
        <button
          onclick={() => { confirmDelete = true; }}
          disabled={busy["delete"]}
          class="rounded-lg border border-red-300 dark:border-red-700 bg-red-50 dark:bg-red-900 px-4 py-2 text-xs font-semibold text-red-700 dark:text-red-300 hover:bg-red-300/40 dark:hover:bg-red-800 disabled:opacity-50 transition-colors"
        >Delete</button>
        {/if}
      </div>
    {/if}
  </div>

  {#if loading}
    <div class="rounded-xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 px-6 py-10 text-center text-sm text-black-700 dark:text-black-600">Loading…</div>
  {:else if error}
    <div class="rounded-xl border border-red-300 dark:border-red-700 bg-red-50 dark:bg-red-900/20 px-4 py-3 text-sm text-red-700 dark:text-red-400">{error}</div>
  {:else if data}
    <!-- Connection first and open: it is what a Detail visit is for. -->
    <div data-testid="detail-connection-first">
      <ReconnectPanel {base} {type} {name} defaultExpanded={true} />
    </div>

    <!-- Binary: one section for every type. The header carries only the
         version (and "managed by wick" for omp/opencode) — the long path
         lives in the body, where it can wrap. Managed types add their
         platform, active/latest and download/switch controls below. -->
    <CollapsibleSection title="Binary" storageKey="detail.binary" testid="section-binary" bodyClass="p-5 space-y-4 text-xs">
      {#snippet summary()}<span class="inline-flex items-center gap-1.5">{#if data?.VersionErr}<span class="text-red-600 dark:text-red-400">error</span>{:else if data?.Version}<span data-testid="binary-version-pill" class="rounded bg-white-300 dark:bg-navy-600 px-1.5 py-0.5 font-mono text-[11px] font-medium text-black-800 dark:text-black-600">v{data.Version.replace(/^v/, "")}</span>{:else if !data?.Path}<span>not found</span>{/if}{#if managedType}<span class="rounded bg-white-300 dark:bg-navy-600 px-1.5 py-0.5 text-[11px] font-medium text-black-800 dark:text-black-600">managed by wick</span>{/if}</span>{/snippet}
      <dl data-testid="binary-info" class="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3 gap-y-1.5">
        <dt class="text-black-700 dark:text-black-600">Resolved path</dt>
        <dd class="min-w-0">
          {#if data.Path}
            <span class="font-mono text-black-900 dark:text-white-100 break-all">{data.Path}</span>
          {:else}
            <span class="text-black-600 dark:text-black-700">—</span>
          {/if}
        </dd>
        <dt class="text-black-700 dark:text-black-600">Version</dt>
        <dd class="min-w-0 font-mono text-black-900 dark:text-white-100">{data.Version || "—"}</dd>
        {#if data.VersionErr}
          <dt class="text-black-700 dark:text-black-600">Error</dt>
          <dd class="min-w-0 font-mono text-red-600 dark:text-red-400 break-all">{data.VersionErr}</dd>
        {/if}
      </dl>
      {#if managedType}
        <ManagedBinaryPanel {base} {type} embedded />
      {/if}
    </CollapsibleSection>

    {#if hasTerminal}
      <!-- A terminal is a shell on the host: admin-only, owner or not. -->
      {#if isAdmin}
        <TerminalPanel {base} {type} {name} />
      {/if}
    {/if}

    <!-- Everything below edits the instance. A non-admin still SEES it —
         that is the point of sharing a provider: you can check how it is
         configured without being able to change it — but the controls are
         inert, and the API refuses the write in any case. The Connection
         panel above stays live, because reconnecting is a manage grant,
         not an edit. -->
    {#if idleCompactFields.length > 0 && (!readOnly || data?.CanManage)}
      <IdleCompactCard {base} {type} {name} fields={idleCompactFields} onSaved={() => load(true)} />
    {/if}

    <!-- Failover reads its own endpoint, open to whoever manages the
         instance; the card itself locks unless the server says can_edit. -->
    {#if data && (!readOnly || data.CanManage)}
      <FailoverCard {base} {type} {name} health={data.Instance.Health ?? null} onChanged={() => load(true)} />
    {/if}

    {#if readOnly}
      <!-- Manager view: what they came for is the Connection panel above.
           The configuration is shown as a plain summary — no inputs, no
           cards that fetch admin-only endpoints on mount (the AI Router
           card did exactly that, and every one of those calls was a 403
           in their console). -->
      <div
        data-testid="provider-config"
        data-readonly="1"
        class="rounded-xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 p-5 space-y-2 text-xs"
      >
        <p class="text-[11px] font-semibold tracking-wide text-black-700 dark:text-black-600">CONFIGURATION</p>
        <div class="flex gap-2">
          <span class="w-32 shrink-0 text-black-700 dark:text-black-600">binary</span>
          <span class="font-mono text-black-900 dark:text-white-100 break-all">{data.Instance.Binary || data.Path || "—"}</span>
        </div>
        <div class="flex gap-2">
          <span class="w-32 shrink-0 text-black-700 dark:text-black-600">version</span>
          <span class="font-mono text-black-900 dark:text-white-100">{data.Version || "—"}</span>
        </div>
        <div class="flex gap-2">
          <span class="w-32 shrink-0 text-black-700 dark:text-black-600">max concurrent</span>
          <span class="text-black-900 dark:text-white-100">{data.Instance.MaxConcurrent || data.GlobalMax} </span>
        </div>
        {#if data.Instance.SendMode}
          <div class="flex gap-2">
            <span class="w-32 shrink-0 text-black-700 dark:text-black-600">send mode</span>
            <span class="text-black-900 dark:text-white-100">{data.Instance.SendMode}</span>
          </div>
        {/if}
        <div class="flex gap-2">
          <span class="w-32 shrink-0 text-black-700 dark:text-black-600">status</span>
          <span class="text-black-900 dark:text-white-100">{data.Instance.Disabled ? "disabled" : "enabled"}</span>
        </div>
        <p class="pt-2 text-[11px] text-black-700 dark:text-black-600">
          An admin has not allowed you to edit this provider's configuration. You can reconnect this account, re-check its usage and tune compact when idle above.
        </p>
      </div>
    {:else}
    <!-- The card stack. This wrapper exists only to group the editable
         sections, but grouping them takes them OUT of the page's
         `space-y-4` — a parent's vertical rhythm only reaches its own
         direct children. Without repeating it here every card below
         sits flush against the next one. -->
    <div data-testid="provider-config" class="space-y-4">

    <!-- Configuration (simple fields, 2-column grid). Collapsed by
         default; the header is the toggle. -->
    {#if simpleFields.length > 0}
      <CollapsibleSection title="Configuration" storageKey="detail.config" bodyClass="" testid="section-config">
        {#snippet summary()}{configSummary}{/snippet}
        <div class="p-5">
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-6 gap-y-5">
            {#each simpleFields as f (f.Key)}
              <div>
                <div class="flex items-center gap-2 mb-1.5">
                  <span class="font-mono text-xs font-semibold text-black-900 dark:text-white-100">{f.Key}</span>
                  {#if FIELD_LABELS[f.Key]}<span data-testid={`field-label-${f.Key}`} class="text-xs text-black-700 dark:text-black-600">{FIELD_LABELS[f.Key]}</span>{/if}
                  {#if f.Required && f.Value === ""}
                    <span class="rounded bg-red-100 dark:bg-red-900 px-1.5 py-0.5 text-[10px] font-semibold text-red-700 dark:text-red-300">missing</span>
                  {:else if f.Required}
                    <span class="text-[10px] font-semibold text-red-500" title="required">*</span>
                  {/if}
                  {#if f.IsSecret && f.Value !== ""}
                    <span class="rounded-full bg-green-100 dark:bg-green-900 px-1.5 py-0.5 text-[10px] font-semibold text-green-700 dark:text-green-300">stored</span>
                  {/if}
                </div>
                {#if f.Key === "auth_from"}
                  <!-- Owners it may take the login from (same type, not
                       sharing themselves); "" = its own login. -->
                  <Select
                    ariaLabel={f.Key}
                    value={fieldValues[f.Key] ?? ""}
                    options={[{ label: "Its own login", value: "" }, ...(f.Options ?? "").split("|").map((o) => o.trim()).filter(Boolean).map((o) => ({ label: o, value: o }))]}
                    onChange={(v) => { fieldValues[f.Key] = v; scheduleSave(); }}
                  />
                {:else if (f.Type === "dropdown" || f.Type === "select") && f.Options}
                  <Select
                    ariaLabel={f.Key}
                    value={fieldValues[f.Key] ?? ""}
                    options={f.Options.split(f.Type === "dropdown" ? "|" : ",").map((o) => o.trim()).filter(Boolean)}
                    onChange={(v) => { fieldValues[f.Key] = v; scheduleSave(); }}
                  />
                {:else if f.IsSecret}
                  <input
                    type="password"
                    placeholder={f.Value !== "" ? "Type new value to replace" : "Enter secret"}
                    autocomplete="new-password"
                    bind:value={fieldValues[f.Key]}
                    oninput={() => onSecretInput(f.Key)}
                    onblur={() => { if (secretTouched[f.Key]) scheduleSave(); }}
                    class="w-full rounded-lg border border-white-400 dark:border-navy-600 bg-white-100 dark:bg-navy-800 px-3 py-2.5 text-sm font-mono text-black-900 dark:text-white-100 placeholder:text-black-700 outline-none focus:border-green-500 focus:ring-2 focus:ring-green-200 dark:focus:ring-green-800 transition-colors"
                  />
                {:else if f.Type === "textarea"}
                  <textarea
                    aria-label={f.Key}
                    bind:value={fieldValues[f.Key]}
                    rows="6"
                    spellcheck="false"
                    oninput={() => scheduleSave(AUTOSAVE_TYPING_MS)}
                    onblur={() => scheduleSave()}
                    class="w-full rounded-lg border border-white-400 dark:border-navy-600 bg-white-100 dark:bg-navy-800 px-3 py-2.5 text-xs font-mono text-black-900 dark:text-white-100 outline-none focus:border-green-500 focus:ring-2 focus:ring-green-200 dark:focus:ring-green-800 transition-colors"
                  ></textarea>
                {:else if f.Type === "number"}
                  <input
                    type="number"
                    bind:value={fieldValues[f.Key]}
                    oninput={() => scheduleSave(AUTOSAVE_TYPING_MS)}
                    onblur={() => scheduleSave()}
                    class="w-full rounded-lg border border-white-400 dark:border-navy-600 bg-white-100 dark:bg-navy-800 px-3 py-2.5 text-sm font-mono text-black-900 dark:text-white-100 placeholder:text-black-700 outline-none focus:border-green-500 focus:ring-2 focus:ring-green-200 dark:focus:ring-green-800 transition-colors"
                  />
                {:else if f.Type === "bool" || f.Type === "checkbox"}
                  <!-- Toggle switch for boolean config (e.g. model_select).
                       Value is stored as the string "true"/"false". -->
                  <button
                    type="button"
                    role="switch"
                    aria-label={f.Key}
                    data-testid={SWITCH_TESTIDS[f.Key] ?? `config-switch-${f.Key}`}
                    aria-checked={fieldValues[f.Key] === "true"}
                    onclick={() => { fieldValues[f.Key] = fieldValues[f.Key] === "true" ? "false" : "true"; scheduleSave(); }}
                    class="relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors {fieldValues[f.Key] === 'true' ? 'bg-green-500' : 'bg-white-400 dark:bg-navy-600'}"
                  >
                    <span class="inline-block h-5 w-5 transform rounded-full bg-white-100 shadow transition-transform {fieldValues[f.Key] === 'true' ? 'translate-x-5' : 'translate-x-0.5'}"></span>
                  </button>
                {:else}
                  <input
                    type="text"
                    bind:value={fieldValues[f.Key]}
                    oninput={() => scheduleSave(AUTOSAVE_TYPING_MS)}
                    onblur={() => scheduleSave()}
                    class="w-full rounded-lg border border-white-400 dark:border-navy-600 bg-white-100 dark:bg-navy-800 px-3 py-2.5 text-sm font-mono text-black-900 dark:text-white-100 placeholder:text-black-700 outline-none focus:border-green-500 focus:ring-2 focus:ring-green-200 dark:focus:ring-green-800 transition-colors"
                  />
                {/if}
                {#if f.Description}
                  <p class="mt-1.5 text-[11px] text-black-700 dark:text-black-600 leading-relaxed whitespace-pre-line">{f.Description}</p>
                {/if}
                {#if f.Key === "opencode_allow_hosted" && fieldValues[f.Key] === "true"}
                  <p data-testid="opencode-hosted-warning" class="mt-1.5 rounded-lg border border-cau-400 bg-cau-100 dark:bg-cau-400/20 px-3 py-2 text-[11px] text-black-900 dark:text-white-100">
                    Hosted opencode models are ON: every prompt, file and tool output of sessions on this instance is sent to opencode's servers.
                  </p>
                {/if}
                {#if f.Key === "auth_from" && type === "opencode" && (fieldValues[f.Key] ?? "") !== ""}
                  <p data-testid="auth-from-race-warning" class="mt-1.5 rounded-lg border border-cau-400 bg-cau-100 dark:bg-cau-400/20 px-3 py-2 text-[11px] text-black-900 dark:text-white-100">
                    opencode has no lock on a shared auth.json: concurrent turns on instances sharing a ChatGPT login may occasionally hit a token-refresh race.
                  </p>
                {/if}
                {#if f.Key === "server_mode" && fieldValues[f.Key] !== "true"}
                  <p data-testid="run-per-turn-note" class="mt-1.5 text-[11px] text-black-700 dark:text-black-600">Server mode is off: every turn starts its own {type === "omp" ? "omp -p" : "opencode run"} process (slower, more memory per turn; messages sent mid-turn queue for the next turn).</p>
                {/if}
                {#if f.Key === "send_mode"}
                  {@const note = sendModeNote(type, fieldValues[f.Key] ?? "", fieldValues["server_mode"] === "true")}
                  <p data-testid="send-mode-support" data-level={note.level} class="mt-1.5 rounded-lg px-3 py-2 text-[11px] {note.level === 'changed' ? 'border border-cau-400 bg-cau-100 dark:bg-cau-400/20 text-black-900 dark:text-white-100' : 'bg-white-200 dark:bg-navy-700 text-black-800 dark:text-white-300'}">{note.text}</p>
                {/if}
                {#if f.Key === "opencode_model" && !(fieldValues[f.Key] ?? "").trim()}
                  <p data-testid="opencode-model-missing" class="mt-1.5 text-[11px] text-neg-400">No model set — spawns on this instance are refused until you pick one (or a session pins one).</p>
                {/if}
              </div>
            {/each}
          </div>
        </div>
        <div class="px-5 py-3 border-t border-white-300 dark:border-navy-600 flex justify-end">
          <span data-testid="config-autosave-status" class="text-xs text-black-700 dark:text-black-600"
          >{saving ? "Saving…" : lastSaved ? "All changes saved" : "Changes save automatically"}</span>
        </div>
      </CollapsibleSection>
    {/if}

    <!-- Model selection — toggle + curated model list in one card. Only for
         CLI providers (the fields are absent for wick). -->
    {#if modelSelectField}
      <CollapsibleSection title="Model selection" storageKey="detail.models" bodyClass="">
        {#snippet summary()}{modelSummary}{/snippet}
        <div class="px-5 pt-4">
          <p class="mt-0.5 text-xs text-black-700 dark:text-black-600">
            Let sessions pick a model for this instance. When on, the composer shows a picker of the models below and passes the choice to the CLI via <code class="font-mono">--model</code>.
          </p>
        </div>
        <div class="p-5 space-y-4">
          <label class="flex items-center gap-3">
            <button
              type="button"
              role="switch"
              aria-label="Allow model selection"
              aria-checked={fieldValues["model_select"] === "true"}
              onclick={() => { fieldValues["model_select"] = fieldValues["model_select"] === "true" ? "false" : "true"; void apiSaveConfigKey(base, type, name, "model_select", fieldValues["model_select"]).then(() => load(true)).catch(() => {}); }}
              class="relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors {fieldValues['model_select'] === 'true' ? 'bg-green-500' : 'bg-white-400 dark:bg-navy-600'}"
            >
              <span class="inline-block h-5 w-5 transform rounded-full bg-white-100 shadow transition-transform {fieldValues['model_select'] === 'true' ? 'translate-x-5' : 'translate-x-0.5'}"></span>
            </button>
            <span class="text-sm text-black-900 dark:text-white-100">
              Allow model selection
              <span class="ml-1 text-[11px] text-black-700 dark:text-black-600">— off uses the CLI's own default model</span>
            </span>
          </label>

          {#if defaultModelField || defaultEffortField}
            <!-- Instance default: same model → effort flow as a failover
                 target. The model list is this instance's own, and the
                 effort stops are what that model offers. -->
            <div class="space-y-2" data-testid="instance-defaults">
              <div class="text-xs font-medium text-black-900 dark:text-white-100">Default when the session and project picked none</div>
              {#if defaultModelField}
                <Select
                  id="default-model"
                  ariaLabel="Default model"
                  searchable
                  value={fieldValues["default_model"] ?? ""}
                  options={defaultModelOptions}
                  onChange={(v) => saveModelKey("default_model", v)}
                />
              {/if}
              {#if defaultEffortField}
                <div data-testid="default-effort">
                  <EffortField
                    provider={`${type}/${name}`}
                    model={fieldValues["default_model"] ?? ""}
                    value={fieldValues["default_effort"] ?? ""}
                    onChange={(v) => saveModelKey("default_effort", v)}
                    load={(prov, model) => apiProviderEffort(base, prov, model)}
                  />
                </div>
              {/if}
            </div>
          {/if}

          <!-- omp/opencode: the list is either what the CLI lists (live,
               filtered) or hand-curated. The live default also drives the
               spawn's --model when a session picked none. -->
          {#if liveModelsField && type !== "agy"}
            <div class="inline-flex rounded-lg border border-white-400 dark:border-navy-600 p-0.5" role="radiogroup" aria-label="Model list source" data-testid="model-source-toggle">
              {#each [{ v: "true", l: "Live from CLI" }, { v: "false", l: "Manual" }] as o (o.v)}
                <button
                  type="button"
                  role="radio"
                  aria-checked={(fieldValues["live_models"] === "true") === (o.v === "true")}
                  data-testid={`model-source-${o.v === "true" ? "live" : "manual"}`}
                  onclick={() => saveModelKey("live_models", o.v)}
                  class="rounded-md px-3 py-1 text-xs font-medium transition-colors {(fieldValues['live_models'] === 'true') === (o.v === 'true') ? 'bg-green-600 text-white-100' : 'text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-800'}"
                >{o.l}</button>
              {/each}
            </div>
          {/if}
          {#if liveMode}
            <LiveModelsPanel
              {base}
              {type}
              {name}
              filter={fieldValues["live_model_filter"] ?? ""}
              pin={fieldValues["live_model_default"] ?? ""}
              onSaveFilter={(v) => saveModelKey("live_model_filter", v)}
              onSavePin={(v) => saveModelKey("live_model_default", v)}
              onCount={(n) => { liveCount = n; }}
            />
          {/if}

          <!-- The models list is part of the same control, not a second
               section: one heading, one description, no `models` key label. -->
          {#if !liveMode && fieldValues["model_select"] === "true" && modelsField}
            {@const f = modelsField}
            {@const empty = (editorRows[f.Key] ?? []).length === 0}
            <div>
              <div class="mb-1.5 flex items-center justify-between gap-2 flex-wrap">
                <span class="text-xs font-medium text-black-900 dark:text-white-100">Models offered</span>
                {#if defaultModels.length > 0}
                  <button
                    type="button"
                    onclick={loadDefaultModels}
                    class="shrink-0 rounded-lg border border-white-400 dark:border-navy-600 px-2.5 py-1 text-[11px] font-medium text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-800"
                  >Load defaults</button>
                {/if}
              </div>
              <KvList
                columns={kvCols(f)}
                rows={editorRows[f.Key] ?? []}
                onChange={(rows: Record<string, string>[]) => setRows(f, rows)}
                onCommit={() => saveEditor(f)}
                placeholders={{ id: "model id (e.g. opus)", desc: "short description" }}
                addLabel="+ Add model"
                emptyText={defaultModels.length > 0
                  ? `Empty — using the built-in defaults: ${defaultModels.map((m) => m.id).join(", ")}`
                  : "No models added yet."}
              />
              {#if !empty}
                <p class="mt-1.5 text-[11px] text-black-700 dark:text-black-600">Leave the list empty to fall back to this provider's built-in defaults.</p>
              {/if}
            </div>
          {/if}
        </div>
      </CollapsibleSection>
    {/if}

    {#if airouterSupported && can?.AIRouter}
      <CollapsibleSection title="AI Router" storageKey="detail.airouter" bodyClass="">
        {#snippet summary()}{airUse ? "on" : "off"}{/snippet}
        <div class="p-5">
          <AIRouterConfig
            {base}
            {type}
            supported={airouterSupported}
            bind:useAirouter={airUse}
            bind:provider={airProvider}
            bind:models={airModels}
            bind:apiKey={airKey}
            apiKeyMasked={airKeyMasked}
            bind:rawConfig={airRawConfig}
            configPreview={data?.AIRouter.Preview ?? ""}
            routers={airRouters}
            rawConfigEditable={can?.AIRouterRawConfig ?? false}
          />
        </div>
        <div class="px-5 py-3 border-t border-white-300 dark:border-navy-600 flex justify-end">
          <button
            onclick={saveAIRouter}
            disabled={airSaving}
            class="rounded-lg bg-green-600 hover:bg-green-700 px-4 py-1.5 text-xs font-medium text-white-100 disabled:opacity-50"
          >{airSaving ? "Saving…" : "Save AI Router"}</button>
        </div>
      </CollapsibleSection>
    {/if}

    {#if isAdmin}
      <CollapsibleSection title="Owner permissions" storageKey="detail.ownerperms" testid="section-owner-perms" bodyClass="">
        {#snippet summary()}{ownerPermList.filter((p) => ownerPerms[p.key]).length} of {ownerPermList.length} allowed{/snippet}
        <div class="px-5 pt-4">
          <p class="text-xs text-black-700 dark:text-black-600">
            What the owner of this instance may do to it. Admins can always do all of it.
          </p>
        </div>
        <div class="p-5 grid gap-1 sm:grid-cols-2">
          {#each ownerPermList as perm (perm.key)}
            <label class="flex items-start gap-3 rounded-lg px-2 py-2 cursor-pointer hover:bg-white-200 dark:hover:bg-navy-800">
              <input
                type="checkbox"
                data-testid={"owner-perm-" + perm.key}
                checked={ownerPerms[perm.key] ?? false}
                onchange={(e) => { ownerPerms = { ...ownerPerms, [perm.key]: (e.currentTarget as HTMLInputElement).checked }; }}
                class="mt-0.5 h-4 w-4 shrink-0 accent-green-600"
              />
              <span class="min-w-0 flex-1">
                <span class="block text-xs font-semibold text-black-900 dark:text-white-100">{perm.label}</span>
                <span class="block text-[11px] text-black-700 dark:text-black-600">{perm.desc}</span>
              </span>
            </label>
          {/each}
        </div>
        <div class="px-5 py-3 border-t border-white-300 dark:border-navy-600 flex justify-end">
          <button
            onclick={saveOwnerPerms}
            disabled={ownerPermsSaving}
            data-testid="owner-perms-save"
            class="rounded-lg bg-green-600 hover:bg-green-700 px-4 py-1.5 text-xs font-medium text-white-100 disabled:opacity-50"
          >{ownerPermsSaving ? "Saving…" : "Save owner permissions"}</button>
        </div>
      </CollapsibleSection>
    {/if}

    <!-- Group separator. The page is one long stack of cards, and
         without a labelled rule the reader cannot tell where the
         provider's SETTINGS end and its raw argument lists begin —
         which is exactly where a mis-set value does the most damage. -->
    {#if valueListFields.length > 0 || keyValueFields.length > 0}
      <div class="flex items-center gap-3 pt-2">
        <span class="text-[11px] font-semibold uppercase tracking-wide text-black-700 dark:text-black-600">Advanced</span>
        <div class="h-px flex-1 bg-white-300 dark:bg-navy-600"></div>
      </div>
    {/if}

    <!-- Value-list editors (single-column kvlist, e.g. extra_args).
         Collapsed by default; header shows the row count. -->
    {#each valueListFields as f (f.Key)}
      {@const entries = catalogFor(f)}
      {@const secKey = "vl:" + f.Key}
      <CollapsibleSection title={f.Key} storageKey={"detail." + secKey} bodyClass="">
        {#snippet summary()}{(editorRows[f.Key] ?? []).length} rows{/snippet}
        {#if entries.length > 0 || f.Description}
        <div class="px-5 pt-4 space-y-2">
          {#if f.Description}
            <p class="text-xs text-black-700 dark:text-black-600 whitespace-pre-line">{f.Description}</p>
          {/if}
            {#if entries.length > 0}
              <button
                type="button"
                onclick={(e) => { openPicker(f); }}
                class="rounded-lg border border-green-400 dark:border-green-700 bg-green-50 dark:bg-green-900 px-3 py-1 text-xs font-medium text-green-700 dark:text-green-300 hover:bg-green-200 dark:hover:bg-green-800 transition-colors"
              >+ Add from catalog</button>
            {/if}
        </div>
        {/if}
        <div class="p-5">
          <KvList
            columns={kvCols(f)}
            rows={editorRows[f.Key] ?? []}
            onChange={(rows: Record<string, string>[]) => setRows(f, rows)}
            onCommit={() => saveEditor(f)}
            placeholders={{ value: "value" }}
            addLabel="+ Add Row"
            emptyText="No rows yet — click + Add Row to start"
          />
        </div>
      </CollapsibleSection>
    {/each}

    <!-- Key-value editors (multi-column kvlist, e.g. env). Collapsed by
         default; header shows the row count. -->
    {#each keyValueFields as f (f.Key)}
      {@const cols = kvCols(f)}
      {@const entries = catalogFor(f)}
      {@const secKey = "kv:" + f.Key}
      <CollapsibleSection title={f.Key} storageKey={"detail." + secKey} bodyClass="">
        {#snippet summary()}{(editorRows[f.Key] ?? []).length} rows{/snippet}
        {#if entries.length > 0 || f.Description}
        <div class="px-5 pt-4 space-y-2">
          {#if f.Description}
            <p class="text-xs text-black-700 dark:text-black-600 whitespace-pre-line">{f.Description}</p>
          {/if}
            {#if entries.length > 0}
              <button
                type="button"
                onclick={(e) => { openPicker(f); }}
                class="rounded-lg border border-green-400 dark:border-green-700 bg-green-50 dark:bg-green-900 px-3 py-1 text-xs font-medium text-green-700 dark:text-green-300 hover:bg-green-200 dark:hover:bg-green-800 transition-colors"
              >+ Add from catalog</button>
            {/if}
        </div>
        {/if}
        <div class="p-5">
          <KvList
            columns={cols}
            rows={editorRows[f.Key] ?? []}
            onChange={(rows: Record<string, string>[]) => setRows(f, rows)}
            onCommit={() => saveEditor(f)}
            placeholders={{ key: "key", value: "value" }}
            addLabel="+ Add Row"
            emptyText="No rows yet — click + Add Row to start"
          >
            {#snippet cell({ row: r, index, col, value, set }: { row: Record<string, string>; index: number; col: string; value: string; set: (v: string) => void })}
              {@const entry = col === "value" && f.Key === "env" ? envEntryByKey(r.key ?? "") : undefined}
              {#if entry && entry.options && entry.options.length > 0 && !envCustomRows.has(index)}
                <Select
                  size="sm"
                  value={entry.options.includes(value) ? value : (value === "" ? entry.options[0] : CUSTOM_OPTION)}
                  options={[...entry.options, { label: "Custom…", value: CUSTOM_OPTION }]}
                  onChange={(v) => {
                    if (v === CUSTOM_OPTION) { setEnvCustom(index, true); return; }
                    set(v);
                    saveEditor(f);
                  }}
                />
              {:else}
                <input
                  type="text"
                  class="w-full rounded-md border border-white-400 dark:border-navy-600 bg-white-100 dark:bg-navy-800 px-2.5 py-1.5 text-xs font-mono text-black-900 dark:text-white-100 outline-none focus:border-green-500 focus:ring-1 focus:ring-green-200 dark:focus:ring-green-800"
                  aria-label={col}
                  placeholder={col === "value" && entry ? (entry.placeholder ?? "value") : col}
                  {value}
                  oninput={(e) => set((e.target as HTMLInputElement).value)}
                  onblur={() => saveEditor(f)}
                />
              {/if}
            {/snippet}
          </KvList>
        </div>
      </CollapsibleSection>
    {/each}

    <!-- Hooks: wired into the global command gate, admin-only. -->
    {#if isAdmin && hookEvents.length > 0}
      <CollapsibleSection title="Hooks" storageKey="detail.hooks" bodyClass="">
        {#snippet summary()}{hookEvents.filter((e) => data?.HookEnabled[e]).length}/{hookEvents.length} enabled{/snippet}
        <div class="divide-y divide-white-300 dark:divide-navy-600">
          {#each hookEvents as event (event)}
            {@const cap = data.Hooks[event]}
            {@const enabled = data.HookEnabled[event] ?? false}
            <div class="px-5 py-4 flex flex-col gap-2 sm:flex-row sm:items-center sm:gap-4">
              <div class="sm:w-40 shrink-0">
                <p class="text-xs font-medium font-mono text-black-900 dark:text-white-100">{event}</p>
                {#if cap.Scope}
                  <p class="text-xs text-black-600 dark:text-black-700">{cap.Scope}</p>
                {/if}
              </div>
              <div class="flex flex-wrap items-center gap-2 flex-1">
                {#if cap.Verified}
                  <span class="rounded bg-green-100 dark:bg-green-900 px-2 py-0.5 text-xs font-medium text-green-700 dark:text-green-300">verified</span>
                {:else if cap.Supported}
                  <span class="rounded bg-amber-100 dark:bg-amber-900 px-2 py-0.5 text-xs font-medium text-amber-700 dark:text-amber-300">supported</span>
                {:else}
                  <span class="rounded bg-white-300 dark:bg-navy-600 px-2 py-0.5 text-xs font-medium text-black-700 dark:text-black-600">unknown</span>
                {/if}
                {#if enabled}
                  <span class="rounded bg-blue-100 dark:bg-blue-900 px-2 py-0.5 text-xs font-medium text-blue-700 dark:text-blue-300">enabled</span>
                {/if}
                {#if cap.Error}
                  <span class="text-xs text-red-600 dark:text-red-400 font-mono truncate max-w-xs" title={cap.Error}>{cap.Error}</span>
                {/if}
                {#if cap.ProbedAt}
                  <span class="text-xs text-black-600 dark:text-black-700">probed {new Date(cap.ProbedAt).toLocaleString()}</span>
                {/if}
              </div>
              <div class="flex gap-2 shrink-0">
                <button
                  onclick={() => doHookCheck(event)}
                  disabled={busy[`hook-check-${event}`]}
                  class="rounded-lg border border-white-400 dark:border-navy-500 px-3 py-1.5 text-xs font-medium text-black-700 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-800 disabled:opacity-50"
                >Check</button>
                {#if enabled}
                  <button
                    onclick={() => doHookDisable(event)}
                    disabled={busy[`hook-disable-${event}`]}
                    class="rounded-lg border border-amber-400 dark:border-amber-700 px-3 py-1.5 text-xs font-medium text-amber-700 dark:text-amber-400 hover:bg-amber-50 dark:hover:bg-amber-900/20 disabled:opacity-50"
                  >Disable</button>
                {:else}
                  <button
                    onclick={() => doHookEnable(event)}
                    disabled={busy[`hook-enable-${event}`]}
                    class="rounded-lg border border-green-400 dark:border-green-700 px-3 py-1.5 text-xs font-medium text-green-700 dark:text-green-400 hover:bg-green-50 dark:hover:bg-green-900/20 disabled:opacity-50"
                  >Enable</button>
                {/if}
              </div>
            </div>
          {/each}
        </div>
      </CollapsibleSection>
    {/if}

    <div class="flex items-center gap-3 pt-2">
      <span class="text-[11px] font-semibold uppercase tracking-wide text-black-700 dark:text-black-600">Activity</span>
      <div class="h-px flex-1 bg-white-300 dark:bg-navy-600"></div>
    </div>

    <!-- Token ledger for THIS provider — same component as the list
         page, scoped by the provider prop. What it cost, and which
         sessions spent it (paginated; the list is unbounded). -->
    <!-- Closed by default like every other section; its body (and so the
         usage fetch) only mounts once opened. -->
    <CollapsibleSection title="Token Usage" storageKey="detail.activity" testid="section-activity" bodyClass="">
      {#snippet summary()}{type}/{name}{/snippet}
      <UsageReport {base} provider={`${type}/${name}`} title="" flush />
    </CollapsibleSection>

    {#if isAdmin}
    <!-- Command Gate -->
    <CollapsibleSection title="Command Gate" storageKey="detail.gate">
      {#snippet summary()}{data.Gate?.Enabled ? "enabled" : "disabled"}{/snippet}
      <div class="flex items-center justify-between">
        <button
          onclick={doProbeGate}
          disabled={busy["probe-gate"]}
          class="rounded-lg border border-white-400 dark:border-navy-500 px-3 py-1.5 text-xs font-medium text-black-700 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-800 disabled:opacity-50"
        >{busy["probe-gate"] ? "Probing…" : "Probe Gate"}</button>
      </div>
      <div class="text-xs space-y-1">
        <div class="flex gap-2">
          <span class="w-24 shrink-0 text-black-700 dark:text-black-600">enabled</span>
          <span class="font-mono text-black-900 dark:text-white-100">{data.Gate.Enabled ? "yes" : "no"}</span>
        </div>
        {#if data.Gate.Binary}
          <div class="flex gap-2">
            <span class="w-24 shrink-0 text-black-700 dark:text-black-600">binary</span>
            <span class="font-mono text-black-900 dark:text-white-100 break-all">{data.Gate.Binary}</span>
          </div>
        {/if}
        {#if data.Gate.Source}
          <div class="flex gap-2">
            <span class="w-24 shrink-0 text-black-700 dark:text-black-600">source</span>
            <span class="font-mono text-black-900 dark:text-white-100">{data.Gate.Source}</span>
          </div>
        {/if}
        {#if data.Gate.PermissionMode}
          <div class="flex gap-2">
            <span class="w-24 shrink-0 text-black-700 dark:text-black-600">mode</span>
            <span class="font-mono text-black-900 dark:text-white-100">{data.Gate.PermissionMode}</span>
          </div>
        {/if}
        {#if data.Gate.Note}
          <div class="flex gap-2">
            <span class="w-24 shrink-0 text-black-700 dark:text-black-600">note</span>
            <span class="text-black-900 dark:text-white-100">{data.Gate.Note}</span>
          </div>
        {/if}
      </div>
    </CollapsibleSection>
    {/if}

    <!-- Active processes -->
    {#if data.ActivePIDs.length > 0}
      <CollapsibleSection title="Active Processes" storageKey="detail.processes" bodyClass="">
        {#snippet summary()}{data.ActivePIDs.length} running{/snippet}
        <table class="w-full text-xs">
          <thead>
            <tr class="border-b border-white-300 dark:border-navy-600 text-black-700 dark:text-black-600">
              <th class="px-5 py-2 text-left font-medium">Session</th>
              <th class="px-5 py-2 text-left font-medium">PID</th>
              <th class="px-5 py-2 text-left font-medium">State</th>
            </tr>
          </thead>
          <tbody>
            {#each data.ActivePIDs as p (p.SessionID)}
              <tr class="border-b border-white-300 dark:border-navy-600 last:border-0 hover:bg-white-200 dark:hover:bg-navy-800">
                <td class="px-5 py-2 font-mono text-black-900 dark:text-white-100">{p.SessionID.slice(0, 8)}</td>
                <td class="px-5 py-2 font-mono text-black-700 dark:text-black-600">{p.PID > 0 ? p.PID : "—"}</td>
                <td class="px-5 py-2 text-black-700 dark:text-black-600">{p.Lifecycle}{p.Substate ? `/${p.Substate}` : ""}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </CollapsibleSection>
    {/if}

    <!-- Recent spawns — shared component (search + pagination + inline detail) -->
    {#if isAdmin || can?.ViewSessions}
      <!-- An owner sees the list only; opening a session stays admin-only. -->
      <RecentSpawns {base} {type} {name} {onOpenSession} collapsible={true} clickable={isAdmin} />
    {/if}
    </div>
    {/if}
  {/if}
</div>
