<script lang="ts">
  import { onMount } from "svelte";
  import { workflowAPI, type WorkflowShare } from "$lib/api/workflow";

  /* Share a workflow with people by email. A share makes them a holder of
     the workflow's owner tag: it shows in their list and they can edit it.
     Their own project access still applies when they save. */
  type Props = { id: string; name: string; onclose: () => void };
  let { id, name, onclose }: Props = $props();

  let shares  = $state<WorkflowShare[]>([]);
  let loading = $state(true);
  let email   = $state("");
  let busy    = $state(false);
  let error   = $state<string | null>(null);

  onMount(async () => {
    try {
      shares = (await workflowAPI.shares(id)).shares ?? [];
    } catch (e) {
      error = (e as Error).message;
    } finally {
      loading = false;
    }
  });

  async function add() {
    const v = email.trim();
    if (!v || busy) return;
    busy = true;
    error = null;
    try {
      shares = (await workflowAPI.addShare(id, v)).shares ?? [];
      email = "";
    } catch (e) {
      error = (e as Error).message;
    } finally {
      busy = false;
    }
  }

  async function remove(s: WorkflowShare) {
    if (busy) return;
    busy = true;
    error = null;
    try {
      shares = (await workflowAPI.removeShare(id, s.user_id)).shares ?? [];
    } catch (e) {
      error = (e as Error).message;
    } finally {
      busy = false;
    }
  }
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<!-- svelte-ignore a11y_click_events_have_key_events -->
<div class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm"
     data-testid="workflow-share-modal"
     onclick={(e) => { e.stopPropagation(); if (e.target === e.currentTarget) onclose(); }}>
  <div class="w-full max-w-md mx-4 rounded-2xl bg-white-100 dark:bg-navy-700 border border-white-300 dark:border-navy-600 shadow-lg overflow-hidden select-text">
    <div class="flex items-center justify-between px-5 py-4 border-b border-white-300 dark:border-navy-600">
      <div class="min-w-0">
        <h2 class="font-semibold text-black-800 dark:text-white-100">Share workflow</h2>
        <p class="text-xs text-black-700 dark:text-black-600 truncate">{name}</p>
      </div>
      <button class="text-black-600 hover:text-black-800 dark:hover:text-white-100 transition-colors" aria-label="Close" onclick={onclose}>
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5"><path d="M18 6 6 18M6 6l12 12"/></svg>
      </button>
    </div>

    <div class="px-5 pt-4 pb-3">
      <label for="wf-share-email" class="block text-xs font-medium text-black-700 dark:text-black-500 mb-1.5">Add people by email</label>
      <div class="flex gap-2">
        <input
          id="wf-share-email"
          type="email"
          bind:value={email}
          placeholder="name@company.com"
          autocomplete="off"
          class="flex-1 min-w-0 bg-white-200 dark:bg-navy-800 border border-white-300 dark:border-navy-600 rounded-lg px-3 py-2 text-sm text-black-800 dark:text-white-100 placeholder-black-700 dark:placeholder-black-600 focus:outline-none focus:border-green-500 focus:ring-2 focus:ring-green-500/20"
          onkeydown={(e) => e.key === "Enter" && add()}
        />
        <button
          class="px-4 py-2 rounded-lg bg-green-500 hover:bg-green-400 text-white-100 text-sm font-medium disabled:opacity-50 transition-colors"
          onclick={add}
          disabled={busy || !email.trim()}
        >{busy ? "…" : "Share"}</button>
      </div>
      <p class="mt-1.5 text-[11px] text-black-700 dark:text-black-600">They see it in their Workflows list and can edit it. Saving still checks their own access to the projects it uses.</p>
      {#if error}
        <p class="mt-2 text-xs text-red-500 dark:text-red-400" data-testid="workflow-share-error">{error}</p>
      {/if}
    </div>

    <div class="px-5 pb-5">
      <div class="text-xs font-medium text-black-700 dark:text-black-500 mb-1.5">People with access</div>
      {#if loading}
        <p class="text-sm text-black-700 dark:text-black-600">Loading…</p>
      {:else if shares.length === 0}
        <p class="text-sm text-black-700 dark:text-black-600">Only you.</p>
      {:else}
        <ul class="flex flex-col divide-y divide-white-300 dark:divide-navy-600 rounded-xl border border-white-300 dark:border-navy-600 max-h-64 overflow-y-auto">
          {#each shares as s (s.user_id)}
            <li class="flex items-center gap-3 px-3 py-2">
              <div class="flex-1 min-w-0">
                <div class="text-sm text-black-800 dark:text-white-100 truncate">{s.name}</div>
                {#if s.email}<div class="text-[11px] text-black-700 dark:text-black-600 truncate">{s.email}</div>{/if}
              </div>
              {#if s.owner}
                <span class="text-[11px] text-black-700 dark:text-black-600">Owner</span>
              {:else}
                <button
                  class="text-xs text-red-500 hover:text-red-400 disabled:opacity-50"
                  onclick={() => remove(s)}
                  disabled={busy}
                >Remove</button>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    </div>
  </div>
</div>
