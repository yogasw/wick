<script lang="ts">
  /* The "HISTORY" chart of a usage panel, from every recorded reading of a
     rate-limit window (not one row per day). Two views:
       Remaining — utilization over time on a fixed 0–100% axis, the grey
                   band above the line is what is left, resets show as the
                   line dropping, a dashed line extends the current pace
                   up to the reset.
       Change    — how much was added per minute / hour / day; a reset is
                   a blue bar below zero.
     Readings arrive with every usage update, so re-rendering with new
     points is all "live" takes. Renders nothing without readings. */
  import {
    bucketSeries,
    projectRunOut,
    ringTone,
    RESOLUTION_STEP_MS,
    historyWindowLabel,
    type Resolution,
    type UsageSeries,
  } from "./base/index.js";

  type Props = { series: UsageSeries[] | null | undefined; now?: number; focusKey?: string };
  let { series, now = Date.now(), focusKey = "" }: Props = $props();

  const ORDER = ["five_hour", "seven_day"];
  let keys = $derived(
    (series ?? []).map((s) => s.key).sort((a, b) => (ORDER.indexOf(a) + 99) % 99 - (ORDER.indexOf(b) + 99) % 99),
  );
  let picked = $state("");
  // a new focus (another ring clicked) wins over an earlier manual pick
  $effect(() => {
    void focusKey;
    picked = "";
  });
  let key = $derived(
    picked && keys.includes(picked) ? picked : focusKey && keys.includes(focusKey) ? focusKey : (keys[0] ?? ""),
  );
  let view = $state<"remaining" | "change">("remaining");
  let res = $state<Resolution>("hour");

  let s = $derived((series ?? []).find((x) => x.key === key));
  let buckets = $derived(s ? bucketSeries(s.points, res, now) : []);
  let cur = $derived(s?.points.length ? s.points[s.points.length - 1].pct : 0);
  let proj = $derived(s ? projectRunOut(s.points, s.resetsAt, now, key === "five_hour" ? 1_800_000 : 3 * 3_600_000) : null);

  const toneClass = { ok: "text-green-500", warn: "text-cau-400", full: "text-neg-400" } as const;
  let tone = $derived(toneClass[ringTone(proj?.runsOutAt ? 100 : cur)]);

  // geometry
  const W = 600, H = 180, X0 = 34, Y0 = 158, PH = 140;
  let n = $derived(buckets.length || 1);
  let bw = $derived((W - X0 - 8) / n);
  let x = (i: number) => X0 + i * bw + bw / 2;
  let yPct = (v: number) => Y0 - (Math.max(0, Math.min(100, v)) / 100) * PH;

  let line = $derived(
    buckets.map((b, i) => (b.value === null ? null : `${x(i)},${yPct(b.value)}`)).filter(Boolean).join(" L"),
  );
  let firstX = $derived(x(buckets.findIndex((b) => b.value !== null)));
  let lastX = $derived(x(n - 1));

  // projection: from the last bucket, at the pace, until 100% or the reset
  let projEnd = $derived.by(() => {
    if (!proj || proj.pacePerHour <= 0 || !s) return null;
    const step = RESOLUTION_STEP_MS[res];
    const reset = Date.parse(s.resetsAt);
    const until = proj.runsOutAt || (Number.isFinite(reset) ? reset : now + 3 * step);
    const steps = Math.min((until - now) / step, 8);
    const v = cur + proj.pacePerHour * ((steps * step) / 3_600_000);
    return { x: lastX + steps * bw, y: yPct(Math.min(100, v)) };
  });

  // change view scale
  let maxUp = $derived(Math.max(0.5, ...buckets.map((b) => b.up)));
  let minDown = $derived(Math.min(0, ...buckets.map((b) => b.down)));
  let yChg = (v: number) => Y0 - ((v - minDown) / (maxUp - minDown)) * PH;
  let avgUp = $derived(buckets.reduce((a, b) => a + b.up, 0) / n);
  let peak = $derived(Math.max(0, ...buckets.map((b) => b.up)));

  const RES_LABEL: Record<Resolution, string> = { minute: "Minute", hour: "Hour", day: "Day" };
  const AXIS: Record<Resolution, [string, string, string]> = {
    minute: ["-60m", "-30m", "now"],
    hour: ["-24h", "-12h", "now"],
    day: ["-7d", "-3d", "today"],
  };
  const UNIT: Record<Resolution, string> = { minute: "min", hour: "h", day: "day" };

  function clock(t: number): string {
    const d = new Date(t);
    return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
  }
  const seg = (on: boolean) =>
    `px-2 py-0.5 ${on ? "bg-white-300 dark:bg-navy-600 font-semibold text-black-900 dark:text-white-100" : "text-black-700 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-700"}`;
</script>

{#if s && buckets.length > 0}
  <div data-testid="usage-history-chart" class="space-y-1.5">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <p class="text-[11px] font-semibold tracking-wide text-black-700 dark:text-black-600">HISTORY</p>
      <div class="flex flex-wrap items-center gap-1.5 text-[10px]">
        {#if keys.length > 1}
          <div class="inline-flex rounded-md border border-white-300 dark:border-navy-600 overflow-hidden">
            {#each keys as k (k)}
              <button type="button" data-testid="usage-chart-window" class={seg(k === key)} onclick={() => (picked = k)}>{historyWindowLabel(k)}</button>
            {/each}
          </div>
        {/if}
        <div class="inline-flex rounded-md border border-white-300 dark:border-navy-600 overflow-hidden">
          <button type="button" data-testid="usage-chart-remaining" class={seg(view === "remaining")} onclick={() => (view = "remaining")}>Remaining</button>
          <button type="button" data-testid="usage-chart-change" class={seg(view === "change")} onclick={() => (view = "change")}>Change</button>
        </div>
        <div class="inline-flex rounded-md border border-white-300 dark:border-navy-600 overflow-hidden">
          {#each ["minute", "hour", "day"] as const as r (r)}
            <button type="button" data-testid="usage-chart-res-{r}" class={seg(res === r)} onclick={() => (res = r)}>{RES_LABEL[r]}</button>
          {/each}
        </div>
      </div>
    </div>

    <svg viewBox="0 0 {W} {H + 16}" class="w-full text-black-700 dark:text-black-600" role="img" aria-label="{historyWindowLabel(key)} usage history">
      {#if view === "remaining"}
        {#each [0, 50, 100] as v (v)}
          <line x1={X0} x2={W - 8} y1={yPct(v)} y2={yPct(v)} stroke="currentColor" stroke-opacity="0.25" stroke-dasharray="2 4" />
          <text x="0" y={yPct(v) + 3} font-size="10" fill="currentColor">{v}%</text>
        {/each}
        {#if line}
          <!-- left: the band between the line and 100% -->
          <path d="M{firstX},{yPct(100)} L{line} L{lastX},{yPct(100)} Z" fill="currentColor" fill-opacity="0.12" />
          <g class={tone}>
            <path d="M{line} L{lastX},{Y0} L{firstX},{Y0} Z" fill="currentColor" fill-opacity="0.18" />
            <path d="M{line}" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round" />
            {#if projEnd}
              <line x1={lastX} y1={yPct(cur)} x2={projEnd.x} y2={projEnd.y} stroke="currentColor" stroke-width="1.5" stroke-dasharray="5 4" />
            {/if}
            <circle cx={lastX} cy={yPct(cur)} r="3.5" fill="currentColor" />
          </g>
          {#each buckets as b, i (b.start)}
            {#if b.reset}
              <line x1={x(i)} x2={x(i)} y1={yPct(100)} y2={Y0} class="text-link-400" stroke="currentColor" stroke-opacity="0.6" stroke-dasharray="3 3" />
            {/if}
          {/each}
          <text x={X0 + 6} y={yPct(100) + 14} font-size="11" fill="currentColor">{Math.round(100 - cur)}% left</text>
        {/if}
      {:else}
        <line x1={X0} x2={W - 8} y1={yChg(0)} y2={yChg(0)} stroke="currentColor" stroke-opacity="0.4" />
        <text x="0" y={yChg(maxUp) + 3} font-size="10" fill="currentColor">+{maxUp.toFixed(1)}</text>
        <text x="0" y={yChg(0) + 3} font-size="10" fill="currentColor">0</text>
        {#if minDown < 0}<text x="0" y={yChg(minDown) + 3} font-size="10" fill="currentColor">{Math.round(minDown)}</text>{/if}
        {#each buckets as b, i (b.start)}
          {#if b.up > 0}
            <rect
              x={X0 + i * bw + 1} y={yChg(b.up)} width={Math.max(1, bw - 2)} height={yChg(0) - yChg(b.up)} rx="1"
              class={b.up > avgUp * 3 ? "text-neg-400" : b.up > avgUp * 1.6 ? "text-cau-400" : "text-green-500"}
              fill="currentColor"
            ><title>+{b.up.toFixed(2)}%</title></rect>
          {/if}
          {#if b.down < 0}
            <rect x={X0 + i * bw + 1} y={yChg(0)} width={Math.max(1, bw - 2)} height={yChg(b.down) - yChg(0)} rx="1" class="text-link-400" fill="currentColor"
            ><title>{b.down.toFixed(1)}% (reset)</title></rect>
          {/if}
        {/each}
      {/if}
      {#each AXIS[res] as label, i (label)}
        <text x={i === 0 ? X0 : i === 1 ? (X0 + W - 8) / 2 - 10 : W - 8 - 22} y={H + 12} font-size="10" fill="currentColor">{label}</text>
      {/each}
    </svg>

    <div class="flex flex-wrap justify-between gap-x-3 text-[10px] text-black-600 dark:text-black-700">
      {#if view === "remaining"}
        <span>{historyWindowLabel(key)} · used {Math.round(cur)}% · {Math.round(100 - cur)}% left</span>
        {#if proj && proj.pacePerHour > 0}
          <span class={proj.runsOutAt ? "text-neg-400" : ""}>
            pace +{proj.pacePerHour.toFixed(1)}%/h ·
            {proj.runsOutAt ? `runs out ~${clock(proj.runsOutAt)}, before reset` : proj.atReset !== null ? `~${Math.round(proj.atReset)}% at reset` : ""}
          </span>
        {/if}
      {:else}
        <span>Added per {UNIT[res]} · blue = dropped by a reset</span>
        <span>peak +{peak.toFixed(1)}%/{UNIT[res]}</span>
      {/if}
    </div>
  </div>
{/if}
