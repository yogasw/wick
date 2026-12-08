<script lang="ts">
  /* The "HISTORY" block of a usage panel: per day, how much of a
     rate-limit window was used, from the recorded usage limit history
     (served with the panel's own reading, no request of its own). Weekly
     is shown by default, a small switch picks another window. Renders
     nothing when there is no history (recording off or nothing yet). */
  import { historyKeys, historyRows, historyWindowLabel, type UsageHistory } from "./base/index.js";

  type Props = { history: UsageHistory | null | undefined };
  let { history }: Props = $props();

  let keys = $derived(historyKeys(history ?? null));
  let picked = $state("");
  let key = $derived(picked && keys.includes(picked) ? picked : (keys[0] ?? ""));
  let rows = $derived(historyRows(history ?? null, key));
  let total = $derived(Math.round(rows.reduce((s, r) => s + r.used, 0) * 10) / 10);
  let peak = $derived(Math.max(1, ...rows.map((r) => r.used)));
</script>

{#if history && rows.length > 0}
  <div data-testid="usage-history-section" class="space-y-1.5">
    <div class="flex items-center justify-between gap-2">
      <div class="text-[11px] font-bold uppercase tracking-wide text-black-800 dark:text-black-600">Used per day</div>
      {#if keys.length > 1}
        <div class="flex gap-1">
          {#each keys as k (k)}
            <button
              type="button"
              data-testid="usage-history-key"
              class="rounded px-1.5 py-0.5 text-[10px] {k === key
                ? 'bg-green-500/15 text-green-700 dark:text-green-300'
                : 'text-black-800 hover:bg-white-200 dark:text-black-600 dark:hover:bg-navy-600'}"
              onclick={() => (picked = k)}>{historyWindowLabel(k)}</button>
          {/each}
        </div>
      {/if}
    </div>
    <ul class="space-y-1">
      {#each rows as r (r.label)}
        <li class="grid grid-cols-[5.5rem_1fr_3rem] items-center gap-2 text-xs">
          <span class="truncate text-black-800 dark:text-black-600">{r.label}</span>
          <span class="h-1.5 overflow-hidden rounded-full bg-white-300 dark:bg-navy-600">
            <span class="block h-full rounded-full bg-green-500" style={`width: ${Math.min(100, (r.used / peak) * 100)}%`}></span>
          </span>
          <span class="text-right font-mono text-slate-800 dark:text-white-100" title={`ended at ${Math.round(r.last)}%${r.resets ? ", reset that day" : ""}`}
            >+{r.used}%{#if r.resets}<span class="text-cau-400">↺</span>{/if}</span>
        </li>
      {/each}
    </ul>
    <div class="flex justify-between text-[11px] text-black-800 dark:text-black-600">
      <span>{historyWindowLabel(key)} · {rows.length} day{rows.length === 1 ? "" : "s"}</span>
      <span>total +{total}%</span>
    </div>
  </div>
{/if}
