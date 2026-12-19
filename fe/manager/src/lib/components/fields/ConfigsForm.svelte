<script lang="ts">
  /* Reusable connector config block: a simple-fields grid + kvlist blocks,
     with visible_when toggling, a missing-required badge, a stored-secret
     badge, env-override badges, and per-key auto-save.

     Auto-save mirrors the legacy configs.templ: immediate controls (select,
     checkbox, color, date, datetime) and kvlist removals save on change, while
     free-text fields debounce ~800ms. Each POST hits the per-key endpoint via
     setConnectorConfig; success/failure surface as a per-field status + toast,
     and the server's error text is also shown under the input.

     A stored secret on a connector can be emptied with "↺ Reset" (inline
     confirm → clearConnectorConfig), since a blank submit keeps the stored
     value. Required fields keep the button disabled: replace, don't empty. */
  import { untrack } from "svelte";
  import type { ConfigField } from "$lib/types.js";
  import { clearConnectorConfig, setConnectorConfig } from "$lib/api.js";
  import { toastError } from "@wick-fe/common-stores";
  import { isFieldVisible, groupFields } from "./options.js";
  import FieldWidget from "./FieldWidget.svelte";
  import KvListField from "./KvListField.svelte";

  type SaveState = "" | "saving" | "saved" | "cleared" | "error";
  type Props = {
    connectorKey?: string;
    connectorId?: string;
    fields: ConfigField[];
    canConfigure: boolean;
    save?: (key: string, value: string) => Promise<void>;
  };
  let { connectorKey = "", connectorId = "", fields, canConfigure, save }: Props = $props();

  /* Default persist hits the per-key connector config endpoint; job/tool
     detail pages inject their own save targeting /manager/api/{jobs,tools}. */
  function persistFn(key: string, value: string): Promise<void> {
    return save ? save(key, value) : setConnectorConfig(connectorKey, connectorId, key, value);
  }

  const DEBOUNCE_MS = 800;
  const IMMEDIATE = new Set(["dropdown", "checkbox", "bool", "boolean", "color", "date", "datetime", "html"]);

  let values = $state<Record<string, string>>(untrack(() => initValues(fields)));
  let savedHasValue = $state<Record<string, boolean>>(untrack(() => initHasValue(fields)));
  let saveStatus = $state<Record<string, SaveState>>({});
  let saveError = $state<Record<string, string>>({});
  let confirmReset = $state<Record<string, boolean>>({});
  const timers: Record<string, ReturnType<typeof setTimeout>> = {};

  function initValues(list: ConfigField[]): Record<string, string> {
    const out: Record<string, string> = {};
    for (const f of list) {
      out[f.key] = f.is_secret ? "" : f.value;
    }
    return out;
  }

  function initHasValue(list: ConfigField[]): Record<string, boolean> {
    const out: Record<string, boolean> = {};
    for (const f of list) {
      out[f.key] = f.has_value;
    }
    return out;
  }

  let groups = $derived(groupFields(fields));
  let fieldsByKey = $derived(new Map(fields.map((f) => [f.key, f])));

  function visible(field: ConfigField): boolean {
    return isFieldVisible(field, fieldsByKey, values);
  }

  function missing(field: ConfigField): boolean {
    return field.required && (savedHasValue[field.key] ? false : (values[field.key] ?? "").trim() === "");
  }

  async function persist(key: string, value: string) {
    saveStatus = { ...saveStatus, [key]: "saving" };
    try {
      await persistFn(key, value);
      saveStatus = { ...saveStatus, [key]: "saved" };
      saveError = { ...saveError, [key]: "" };
      if (value.trim() !== "") savedHasValue = { ...savedHasValue, [key]: true };
      setTimeout(() => {
        if (saveStatus[key] === "saved") saveStatus = { ...saveStatus, [key]: "" };
      }, 2000);
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      saveStatus = { ...saveStatus, [key]: "error" };
      saveError = { ...saveError, [key]: msg };
      toastError("Save failed", `${key}: ${msg}`);
    }
  }

  /* Reset is connector-only (job/tool pages inject `save` and have no clear
     endpoint) and only for a stored secret the user may edit. */
  function canReset(field: ConfigField): boolean {
    return !save && field.is_secret && savedHasValue[field.key] && canConfigure && field.env_override === "";
  }

  async function clearSecret(key: string) {
    if (timers[key]) clearTimeout(timers[key]);
    saveStatus = { ...saveStatus, [key]: "saving" };
    try {
      await clearConnectorConfig(connectorKey, connectorId, key);
      confirmReset = { ...confirmReset, [key]: false };
      savedHasValue = { ...savedHasValue, [key]: false };
      values = { ...values, [key]: "" };
      saveError = { ...saveError, [key]: "" };
      saveStatus = { ...saveStatus, [key]: "cleared" };
      setTimeout(() => {
        if (saveStatus[key] === "cleared") saveStatus = { ...saveStatus, [key]: "" };
      }, 2000);
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      saveStatus = { ...saveStatus, [key]: "error" };
      saveError = { ...saveError, [key]: msg };
      toastError("Reset failed", `${key}: ${msg}`);
    }
  }

  function onFieldChange(field: ConfigField, value: string) {
    values = { ...values, [field.key]: value };
    if (timers[field.key]) clearTimeout(timers[field.key]);
    if (IMMEDIATE.has(field.type)) {
      persist(field.key, value);
    } else {
      timers[field.key] = setTimeout(() => persist(field.key, value), DEBOUNCE_MS);
    }
  }

  /* Set MANY fields at once — used by an html widget whose op returns
     { fields: { key: value } } (e.g. "paste a cURL → fill token_v2 + headers").
     Each key is written into local state and persisted. Unknown keys (not part
     of this connector's schema) are ignored so a connector can't write arbitrary
     config.

     Persists run SEQUENTIALLY (await each), not in parallel. The per-key config
     endpoint is read-modify-write on the whole config map (LoadConfigs → set one
     → Update all), so N concurrent POSTs read the same stale snapshot and the
     last writer clobbers the rest — only one key would survive a refresh. Awaiting
     each write means the next read sees the previous commit. */
  async function setFields(map: Record<string, string>) {
    for (const [key, value] of Object.entries(map)) {
      if (!fieldsByKey.has(key)) continue;
      values = { ...values, [key]: value };
      if (timers[key]) clearTimeout(timers[key]);
      await persist(key, value);
    }
  }

  function onKvChange(field: ConfigField, json: string) {
    values = { ...values, [field.key]: json };
    if (timers[field.key]) clearTimeout(timers[field.key]);
    timers[field.key] = setTimeout(() => persist(field.key, json), DEBOUNCE_MS);
  }

  function onKvCommit(field: ConfigField) {
    if (timers[field.key]) clearTimeout(timers[field.key]);
    persist(field.key, values[field.key] ?? "");
  }

  function statusText(s: SaveState): string {
    return s === "saving"
      ? "saving…"
      : s === "saved"
        ? "✓ saved"
        : s === "cleared"
          ? "✓ cleared"
          : s === "error"
            ? "✗ failed"
            : "";
  }
  function statusClass(s: SaveState): string {
    return s === "saved" || s === "cleared"
      ? "text-pos-400"
      : s === "error"
        ? "text-neg-400"
        : "text-black-700 dark:text-black-600";
  }
</script>

{#if fields.length === 0}
  <p class="mt-4 text-sm text-black-700 dark:text-black-600">No configuration fields.</p>
{:else}
  {#snippet simpleFieldBlock(field: ConfigField)}
    <!-- A textarea and an html widget both need the full row. A textarea because a
         half-width one is unusable for multi-line text; an html widget because the
         connector renders a whole panel there — the git connector's policy editor is
         a list-and-detail layout, and squeezed into one grid column it wrapped into a
         single cramped strip with the other half of the row left empty. -->
    <div class={field.type === "textarea" || field.type === "html" ? "col-span-full" : ""}>
      <div class="flex items-center gap-2 mb-1.5">
        <span class="font-mono text-xs font-semibold text-black-900 dark:text-white-100">{field.key}</span>
        {#if missing(field)}
          <span class="rounded bg-neg-100 px-1.5 py-0.5 text-[10px] font-semibold text-neg-400">missing</span>
        {:else if field.required}
          <span class="text-[10px] font-semibold text-neg-400">*</span>
        {/if}
        {#if field.is_secret && savedHasValue[field.key] && !field.secret_preview}
          <span class="rounded-full bg-pos-100 px-1.5 py-0.5 text-[10px] font-semibold text-pos-400">stored</span>
        {/if}
        {#if canReset(field)}
          <button
            type="button"
            class="inline-flex items-center gap-0.5 rounded px-1 py-px text-[11px] transition-colors disabled:cursor-not-allowed disabled:opacity-40 {confirmReset[field.key]
              ? 'bg-neg-100 text-neg-400 dark:bg-neg-400/15'
              : 'text-black-700 dark:text-black-600 enabled:hover:bg-neg-100 enabled:hover:text-neg-400'}"
            disabled={field.required}
            title={field.required ? "Required field — replace the value; it cannot be emptied" : "Remove the stored value"}
            onclick={() => (confirmReset = { ...confirmReset, [field.key]: true })}
          >↺ Reset</button>
        {/if}
        {#if field.env_override}
          <span class="rounded-full bg-prog-100 px-1.5 py-0.5 text-[10px] font-semibold text-prog-400" title="Overridden by environment variable">env: {field.env_override}</span>
        {/if}
        <span class="ml-auto text-[10px] transition-all {statusClass(saveStatus[field.key] ?? '')}">{statusText(saveStatus[field.key] ?? "")}</span>
      </div>
      <!-- has_value follows savedHasValue so a reset secret goes back to the
           "Enter secret" placeholder without reloading the page. -->
      <FieldWidget
        field={field.is_secret ? { ...field, has_value: savedHasValue[field.key] ?? false } : field}
        {connectorKey}
        {connectorId}
        value={values[field.key] ?? ""}
        disabled={!canConfigure || field.env_override !== "" || !!confirmReset[field.key]}
        onChange={(v) => onFieldChange(field, v)}
        onSetFields={setFields}
      />
      {#if canConfigure && field.is_secret && field.secret_preview}
        <p class="mt-1 break-all text-xs text-black-800 dark:text-black-600">
          {field.secret_preview.status}
          {#if field.secret_preview.mask} · <span class="font-mono">{field.secret_preview.mask}</span>{/if}
        </p>
      {/if}
      {#if confirmReset[field.key] && canReset(field)}
        <div class="mt-2 flex items-center gap-2 rounded-md border border-neg-400 bg-neg-100 px-2.5 py-2 text-xs text-black-900 dark:border-neg-400/60 dark:bg-neg-400/10 dark:text-white-100">
          <span class="flex-1">Remove the stored <b class="font-mono">{field.key}</b>? Operations that use it will fail until it is set again.</span>
          <button
            type="button"
            class="rounded border border-white-400 bg-white-100 px-2.5 py-0.5 text-xs font-semibold text-black-900 hover:bg-white-300 dark:border-navy-600 dark:bg-navy-700 dark:text-white-100 dark:hover:bg-navy-600"
            onclick={() => (confirmReset = { ...confirmReset, [field.key]: false })}
          >Cancel</button>
          <button
            type="button"
            class="rounded border border-neg-400 bg-neg-400 px-2.5 py-0.5 text-xs font-semibold text-white-100 disabled:opacity-50"
            disabled={saveStatus[field.key] === "saving"}
            onclick={() => clearSecret(field.key)}
          >Remove</button>
        </div>
      {/if}
      {#if saveError[field.key] && saveStatus[field.key] === "error"}
        <p class="mt-1.5 text-[11px] text-neg-400 leading-relaxed">{saveError[field.key]}</p>
      {/if}
      {#if field.env_override}
        <p class="mt-1.5 text-[11px] text-prog-400 leading-relaxed">Overridden by <span class="font-mono">{field.env_override}</span> environment variable. Unset it and restart to edit from here.</p>
      {:else if field.description}
        <p class="mt-1.5 text-[11px] text-black-700 dark:text-black-600 leading-relaxed whitespace-pre-line">{field.description}</p>
      {/if}
    </div>
  {/snippet}

  {#snippet kvSubBlock(field: ConfigField)}
    <div class="rounded-lg border border-white-300 dark:border-navy-600 overflow-hidden">
      <div class="px-4 py-2.5 border-b border-white-300 dark:border-navy-600 bg-white-200 dark:bg-navy-800">
        <div class="flex items-center gap-2">
          <span class="font-mono text-sm font-semibold text-black-900 dark:text-white-100">{field.key}</span>
          {#if missing(field)}
            <span class="rounded bg-neg-100 px-1.5 py-0.5 text-[10px] font-semibold text-neg-400">missing</span>
          {/if}
          <span class="ml-auto text-[10px] transition-all {statusClass(saveStatus[field.key] ?? '')}">{statusText(saveStatus[field.key] ?? "")}</span>
        </div>
        {#if field.description}
          <p class="mt-0.5 text-xs text-black-700 dark:text-black-600 whitespace-pre-line">{field.description}</p>
        {/if}
      </div>
      <div class="p-4">
        <KvListField {field} onSave={(json) => onKvChange(field, json)} onCommit={() => onKvCommit(field)} />
      </div>
    </div>
  {/snippet}

  <div class="mt-4 flex flex-col gap-3">
    {#each groups as group (group.title)}
      <!-- native <details> gives collapse/expand with no JS; group.collapsed
           (group=Title|Desc|collapsed) starts the card closed. -->
      <details
        class="group/card rounded-xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 shadow-sm"
        open={!group.collapsed}
      >
        <!-- summary rounds all corners when collapsed and only the top when
             open; the bottom border shows only when open so a collapsed card
             has no dangling divider line. -->
        <summary
          class="cursor-pointer list-none rounded-xl group-open/card:rounded-b-none group-open/card:border-b border-white-300 dark:border-navy-600 px-5 py-3 bg-white-200 dark:bg-navy-800 flex items-start gap-2 select-none"
        >
          <svg
            class="mt-0.5 h-4 w-4 shrink-0 text-black-700 dark:text-black-600 transition-transform group-open/card:rotate-90"
            viewBox="0 0 20 20"
            fill="currentColor"
            aria-hidden="true"
          >
            <path
              fill-rule="evenodd"
              d="M7.21 14.77a.75.75 0 0 1 .02-1.06L11.168 10 7.23 6.29a.75.75 0 1 1 1.04-1.08l4.5 4.25a.75.75 0 0 1 0 1.08l-4.5 4.25a.75.75 0 0 1-1.06-.02Z"
              clip-rule="evenodd"
            />
          </svg>
          <div class="min-w-0">
            <h3 class="text-sm font-semibold text-black-900 dark:text-white-100">{group.title}</h3>
            {#if group.desc}
              <p class="mt-0.5 text-xs text-black-700 dark:text-black-600 whitespace-pre-line">{group.desc}</p>
            {/if}
          </div>
        </summary>
        <div class="p-5 flex flex-col gap-4">
          {#if group.simple.length > 0}
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-6 gap-y-5">
              {#each group.simple as field (field.key)}
                {#if visible(field)}
                  {@render simpleFieldBlock(field)}
                {/if}
              {/each}
            </div>
          {/if}
          {#each group.kvlists as field (field.key)}
            {#if visible(field)}
              {@render kvSubBlock(field)}
            {/if}
          {/each}
        </div>
      </details>
    {/each}
  </div>
{/if}
