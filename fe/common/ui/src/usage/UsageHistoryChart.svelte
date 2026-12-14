<script lang="ts">
  /* The "HISTORY" chart of a usage panel, from every recorded reading of a
     rate-limit window (not one row per day). Two views:
       Remaining — utilization over time on a fixed 0–100% axis, the grey
                   band above the line is what is left, resets show as the
                   line dropping, a dashed line extends the current pace
                   up to the reset.
       Change    — how much was added per bucket; a reset is a blue bar
                   below zero.
     The time axis moves like a canvas: hold and drag to move along it,
     pinch (touch or trackpad, or ctrl+scroll) to zoom in and out,
     double-click to go back to "now". Hovering (or tapping) highlights
     one moment with its value. The range buttons are presets that follow
     now. Renders nothing without readings. */
  import {
    bucketRange,
    bucketStep,
    clampView,
    historyWindowLabel,
    projectRunOut,
    runOutLookback,
    runOutLabel,
    usageColor,
    usageGradientStops,
    tickLabel,
    timeTicks,
    valueAt,
    zoomView,
    RESOLUTION_SPAN,
    type ChartView,
    type Resolution,
    type UsageSeries,
  } from "./base/index.js";

  type Props = { series: UsageSeries[] | null | undefined; now?: number; focusKey?: string };
  let { series, now, focusKey = "" }: Props = $props();

  // a fixed `now` (tests, mockups) wins; otherwise the clock ticks so the
  // live range keeps sliding with time
  let clock = $state(Date.now());
  $effect(() => {
    if (now !== undefined) return;
    const id = setInterval(() => (clock = Date.now()), 30_000);
    return () => clearInterval(id);
  });
  let nowT = $derived(now ?? clock);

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
  let mode = $state<"remaining" | "change">("remaining");
  let res = $state<Resolution>("hour");
  // null = follow now with the preset range; set once the user moves it
  let manual = $state<ChartView | null>(null);

  let s = $derived((series ?? []).find((x) => x.key === key));
  let pts = $derived(s?.points ?? []);
  let first = $derived(pts.length ? pts[0].t : nowT);
  let view = $derived(clampView(manual ?? { end: nowT, span: RESOLUTION_SPAN[res] }, first, nowT));
  let from = $derived(view.end - view.span);
  let to = $derived(view.end);

  let cur = $derived(pts.length ? pts[pts.length - 1].pct : 0);
  let lastT = $derived(pts.length ? pts[pts.length - 1].t : nowT);
  let proj = $derived(s ? projectRunOut(pts, s.resetsAt, nowT, runOutLookback(key)) : null);

  /* The line and area follow how full the window is (yellow → red, same
     blend as the composer rings); a projected run-out is a warning in the
     footer text, it does not repaint a half-empty chart red. */
  let toneColor = $derived(usageColor(cur));
  /* The line and area are painted by a vertical gradient in plot space,
     so each part of the line takes the colour of the level it sits at:
     a low stretch stays green even when the latest reading is high. */
  const levelStops = usageGradientStops();

  // geometry (viewBox units)
  const W = 600, H = 180, X0 = 34, X1 = W - 8, Y0 = 158, PH = 140;
  const PW = X1 - X0;
  let tx = $derived((t: number) => X0 + ((t - from) / view.span) * PW);
  const yPct = (v: number) => Y0 - (Math.max(0, Math.min(100, v)) / 100) * PH;

  // remaining: the readings inside the range, entering at the left edge
  // with the value carried in from before it
  let linePts = $derived.by(() => {
    const out: Array<[number, number]> = [];
    const before = valueAt(pts, from);
    if (before !== null) out.push([X0, yPct(before)]);
    for (const p of pts) {
      if (p.t <= from) continue;
      if (p.t > to) break;
      out.push([tx(p.t), yPct(p.pct)]);
    }
    return out;
  });
  let line = $derived(linePts.map(([a, b]) => `${a},${b}`).join(" L"));
  let firstX = $derived(linePts.length ? linePts[0][0] : X0);
  let lastX = $derived(linePts.length ? linePts[linePts.length - 1][0] : X0);
  let lastVisible = $derived(lastT > from && lastT <= to);

  // drops between two readings: a reset (or a saved reset spent)
  let resets = $derived.by(() => {
    const out: number[] = [];
    for (let i = 1; i < pts.length; i++) {
      const p = pts[i];
      if (p.t <= from || p.t > to) continue;
      if (p.pct < pts[i - 1].pct - 0.5) out.push(p.t);
    }
    return out;
  });

  // projection: from the last reading, at the pace, until 100%, the reset
  // or the right edge, whichever comes first
  let projEnd = $derived.by(() => {
    if (!proj || proj.pacePerHour <= 0 || !s || !lastVisible) return null;
    const reset = Date.parse(s.resetsAt);
    let until = Math.min(to, proj.runsOutAt || (Number.isFinite(reset) ? reset : to));
    if (until <= nowT) return null;
    const v = cur + proj.pacePerHour * ((until - nowT) / 3_600_000);
    return { x: tx(until), y: yPct(Math.min(100, v)) };
  });

  // change: round buckets over the range
  let step = $derived(bucketStep(view.span));
  let buckets = $derived.by(() => {
    const start = Math.floor(from / step) * step;
    return bucketRange(pts, start, step, Math.ceil((to - start) / step));
  });
  let bwx = $derived((step / view.span) * PW);
  let maxUp = $derived(Math.max(0.5, ...buckets.map((b) => b.up)));
  let minDown = $derived(Math.min(0, ...buckets.map((b) => b.down)));
  let yChg = $derived((v: number) => Y0 - ((v - minDown) / (maxUp - minDown)) * PH);
  let avgUp = $derived(buckets.length ? buckets.reduce((a, b) => a + b.up, 0) / buckets.length : 0);
  let peak = $derived(Math.max(0, ...buckets.map((b) => b.up)));

  let ticks = $derived(timeTicks(from, to, 5).filter((t) => tx(t) > X0 + 14 && tx(t) < X1 - 14));

  const RES_LABEL: Record<Resolution, string> = { minute: "1h", hour: "24h", day: "7d" };
  const RES_TITLE: Record<Resolution, string> = { minute: "Last hour", hour: "Last 24 hours", day: "Last 7 days" };

  function clockLabel(t: number): string {
    const d = new Date(t);
    return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
  }
  function stamp(t: number): string {
    const d = new Date(t);
    return `${d.toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" })} ${clockLabel(t)}`;
  }
  function stepLabel(ms: number): string {
    if (ms >= 86_400_000) return `${Math.round(ms / 86_400_000)}d`;
    if (ms >= 3_600_000) return `${Math.round(ms / 3_600_000)}h`;
    return `${Math.round(ms / 60_000)}m`;
  }
  const seg = (on: boolean) =>
    `px-2 py-0.5 ${on ? "bg-white-300 dark:bg-navy-600 font-semibold text-black-900 dark:text-white-100" : "text-black-700 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-700"}`;

  // ---- canvas-style interaction ----
  let svg = $state<SVGSVGElement | null>(null);
  let hoverT = $state<number | null>(null);
  let grabbing = $state(false);
  const ptrs = new Map<number, { x: number; y: number }>();
  let drag: { x0: number; v0: ChartView; moved: boolean } | null = null;
  let pinch: { d0: number; mid0: number; a0: number; v0: ChartView } | null = null;

  function geom() {
    const r = svg!.getBoundingClientRect();
    const scale = W / (r.width || W);
    return { r, scale, plotPx: PW / scale };
  }
  function fracAt(clientX: number): number {
    const { r, scale } = geom();
    return ((clientX - r.left) * scale - X0) / PW;
  }
  function setView(v: ChartView) {
    manual = clampView(v, first, nowT);
  }
  function pair() {
    const [a, b] = [...ptrs.values()];
    return { d: Math.hypot(a.x - b.x, a.y - b.y) || 1, mid: (a.x + b.x) / 2 };
  }

  function down(e: PointerEvent) {
    if (e.pointerType === "mouse" && e.button !== 0) return;
    try {
      svg?.setPointerCapture?.(e.pointerId);
    } catch {
      // a pointer the browser no longer tracks: drag still works without capture
    }
    ptrs.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (ptrs.size === 1) {
      drag = { x0: e.clientX, v0: view, moved: false };
      grabbing = true;
    } else if (ptrs.size === 2) {
      const { d, mid } = pair();
      pinch = { d0: d, mid0: mid, a0: fracAt(mid), v0: view };
      drag = null;
      hoverT = null;
    }
  }
  function move(e: PointerEvent) {
    if (!svg) return;
    if (ptrs.has(e.pointerId)) ptrs.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (pinch && ptrs.size >= 2) {
      const { d, mid } = pair();
      const z = zoomView(pinch.v0, pinch.d0 / d, pinch.a0);
      const shift = ((mid - pinch.mid0) / geom().plotPx) * z.span;
      setView({ end: z.end - shift, span: z.span });
      return;
    }
    if (drag && ptrs.has(e.pointerId)) {
      const dx = e.clientX - drag.x0;
      if (Math.abs(dx) > 4) drag.moved = true;
      if (drag.moved) {
        hoverT = null;
        setView({ end: drag.v0.end - (dx / geom().plotPx) * drag.v0.span, span: drag.v0.span });
      }
      return;
    }
    if (e.pointerType === "mouse") hover(e.clientX);
  }
  function up(e: PointerEvent) {
    const tap = drag && !drag.moved;
    ptrs.delete(e.pointerId);
    if (ptrs.size < 2) pinch = null;
    if (ptrs.size === 1) {
      const [p] = [...ptrs.values()];
      drag = { x0: p.x, v0: view, moved: true };
      return;
    }
    if (ptrs.size === 0) {
      drag = null;
      grabbing = false;
      if (tap) hover(e.clientX);
    }
  }
  function hover(clientX: number) {
    const f = fracAt(clientX);
    hoverT = f < 0 || f > 1 ? null : from + f * view.span;
  }

  // wheel: pinch on a trackpad (and ctrl/cmd + scroll) zooms, a sideways
  // scroll moves; a plain vertical scroll is left to the page
  $effect(() => {
    const el = svg;
    if (!el) return;
    const onWheel = (e: WheelEvent) => {
      const px = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? 400 : 1;
      if (e.ctrlKey || e.metaKey) {
        e.preventDefault();
        setView(zoomView(view, Math.exp(e.deltaY * px * 0.01), fracAt(e.clientX)));
      } else if (Math.abs(e.deltaX) > Math.abs(e.deltaY)) {
        e.preventDefault();
        setView({ end: view.end + ((e.deltaX * px) / geom().plotPx) * view.span, span: view.span });
      }
    };
    el.addEventListener("wheel", onWheel, { passive: false });
    return () => el.removeEventListener("wheel", onWheel);
  });

  let hv = $derived.by(() => {
    if (hoverT === null) return null;
    const t = hoverT;
    if (mode === "remaining") {
      const v = t > lastT ? null : valueAt(pts, t);
      return { x: tx(t), y: v === null ? null : yPct(v), pct: v, text: v === null ? stamp(t) : `${stamp(t)} · used ${Math.round(v)}% · ${Math.round(100 - v)}% left` };
    }
    const b = buckets.find((k) => t >= k.start && t < k.start + step);
    if (!b) return null;
    const txt = `${stamp(b.start)}–${clockLabel(b.start + step)} · +${b.up.toFixed(2)}%${b.down < 0 ? ` · reset ${b.down.toFixed(1)}%` : ""}`;
    return { x: tx(b.start) + bwx / 2, y: null, pct: null, text: txt };
  });
</script>

{#if s && pts.length > 0}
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
          <button type="button" data-testid="usage-chart-remaining" class={seg(mode === "remaining")} onclick={() => (mode = "remaining")}>Remaining</button>
          <button type="button" data-testid="usage-chart-change" class={seg(mode === "change")} onclick={() => (mode = "change")}>Change</button>
        </div>
        <div class="inline-flex rounded-md border border-white-300 dark:border-navy-600 overflow-hidden">
          {#each ["minute", "hour", "day"] as const as r (r)}
            <button
              type="button"
              data-testid="usage-chart-res-{r}"
              title={RES_TITLE[r]}
              class={seg(!manual && res === r)}
              onclick={() => {
                res = r;
                manual = null;
              }}>{RES_LABEL[r]}</button>
          {/each}
        </div>
      </div>
    </div>

    <div class="relative">
    <svg
      bind:this={svg}
      viewBox="0 0 {W} {H + 16}"
      class="w-full select-none text-black-700 dark:text-black-600 {grabbing ? 'cursor-grabbing' : 'cursor-grab'}"
      style="touch-action: pan-y"
      role="img"
      aria-label="{historyWindowLabel(key)} usage history"
      onpointerdown={down}
      onpointermove={move}
      onpointerup={up}
      onpointercancel={up}
      onpointerleave={(e) => {
        if (e.pointerType === "mouse" && !ptrs.size) hoverT = null;
      }}
      ondblclick={() => {
        manual = null;
        hoverT = null;
      }}
    >
      <defs>
        <clipPath id="usage-plot-clip"><rect x={X0} y={0} width={PW} height={H} /></clipPath>
        <linearGradient id="usage-level-grad" data-testid="usage-level-grad" gradientUnits="userSpaceOnUse" x1="0" x2="0" y1={yPct(0)} y2={yPct(100)}>
          {#each levelStops as st (st.offset)}<stop offset={st.offset} stop-color={st.color} />{/each}
        </linearGradient>
      </defs>
      {#if mode === "remaining"}
        {#each [0, 50, 100] as v (v)}
          <line x1={X0} x2={X1} y1={yPct(v)} y2={yPct(v)} stroke="currentColor" stroke-opacity="0.25" stroke-dasharray="2 4" />
          <text x="0" y={yPct(v) + 3} font-size="10" fill="currentColor">{v}%</text>
        {/each}
        <g clip-path="url(#usage-plot-clip)">
          {#if line}
            <!-- left: the band between the line and 100% -->
            <path d="M{firstX},{yPct(100)} L{line} L{lastX},{yPct(100)} Z" fill="currentColor" fill-opacity="0.12" />
            <path d="M{line} L{lastX},{Y0} L{firstX},{Y0} Z" fill="url(#usage-level-grad)" fill-opacity="0.18" />
            <path d="M{line}" data-testid="usage-chart-line" fill="none" stroke="url(#usage-level-grad)" stroke-width="2" stroke-linejoin="round" />
            {#if projEnd}
              <line x1={lastX} y1={yPct(cur)} x2={projEnd.x} y2={projEnd.y} stroke="url(#usage-level-grad)" stroke-width="1.5" stroke-dasharray="5 4" />
            {/if}
            {#if lastVisible}<circle cx={lastX} cy={yPct(cur)} r="3.5" fill={toneColor} />{/if}
          {/if}
          {#each resets as t (t)}
            <line x1={tx(t)} x2={tx(t)} y1={yPct(100)} y2={Y0} class="text-link-400" stroke="currentColor" stroke-opacity="0.6" stroke-dasharray="3 3" />
          {/each}
        </g>
        {#if lastVisible}
          <text x={X0 + 6} y={yPct(100) + 14} font-size="11" fill="currentColor">{Math.round(100 - cur)}% left</text>
        {/if}
      {:else}
        <line x1={X0} x2={X1} y1={yChg(0)} y2={yChg(0)} stroke="currentColor" stroke-opacity="0.4" />
        <text x="0" y={yChg(maxUp) + 3} font-size="10" fill="currentColor">+{maxUp.toFixed(1)}</text>
        <text x="0" y={yChg(0) + 3} font-size="10" fill="currentColor">0</text>
        {#if minDown < 0}<text x="0" y={yChg(minDown) + 3} font-size="10" fill="currentColor">{Math.round(minDown)}</text>{/if}
        <g clip-path="url(#usage-plot-clip)">
          {#each buckets as b (b.start)}
            {#if b.up > 0}
              <rect
                x={tx(b.start) + 0.5} y={yChg(b.up)} width={Math.max(1, bwx - 1)} height={yChg(0) - yChg(b.up)} rx="1"
                class={b.up > avgUp * 3 ? "text-neg-400" : b.up > avgUp * 1.6 ? "text-cau-400" : "text-green-500"}
                fill="currentColor"
              />
            {/if}
            {#if b.down < 0}
              <rect x={tx(b.start) + 0.5} y={yChg(0)} width={Math.max(1, bwx - 1)} height={yChg(b.down) - yChg(0)} rx="1" class="text-link-400" fill="currentColor" />
            {/if}
          {/each}
        </g>
      {/if}

      {#if hv}
        <g data-testid="usage-chart-highlight" pointer-events="none">
          <line x1={hv.x} x2={hv.x} y1={yPct(100)} y2={Y0} stroke="currentColor" stroke-opacity="0.7" />
          {#if hv.y !== null}<circle cx={hv.x} cy={hv.y} r="3.5" fill={usageColor(hv.pct ?? cur)} stroke="white" stroke-width="1" />{/if}
        </g>
      {/if}

      {#each ticks as t (t)}
        <text x={tx(t)} y={H + 12} font-size="10" fill="currentColor" text-anchor="middle">{tickLabel(t, view.span)}</text>
      {/each}
    </svg>
    {#if hv}
      <!-- the highlight label is HTML, not SVG text: theme colours come
           from bg/text classes the stylesheet always carries -->
      <div
        data-testid="usage-chart-highlight-label"
        class="pointer-events-none absolute whitespace-nowrap rounded border border-white-300 bg-white-100 px-1.5 py-0.5 text-[10px] text-black-900 shadow-sm dark:border-navy-600 dark:bg-navy-700 dark:text-white-100"
        style={`top: 0; ${hv.x / W > 0.6 ? `right: ${100 - (hv.x / W) * 100}%` : `left: ${Math.max(0, (hv.x / W) * 100)}%`}`}
      >{hv.text}</div>
    {/if}
    </div>

    <div class="flex flex-wrap justify-between gap-x-3 text-[10px] text-black-600 dark:text-black-700">
      {#if mode === "remaining"}
        <span>{historyWindowLabel(key)} · used {Math.round(cur)}% · {Math.round(100 - cur)}% left</span>
        {#if proj && proj.pacePerHour > 0}
          <span class={proj.runsOutAt ? "text-cau-400" : ""}>
            pace +{proj.pacePerHour.toFixed(1)}%/h ·
            {proj.runsOutAt ? `runs out ~${runOutLabel(proj.runsOutAt, nowT)}, before reset` : proj.atReset !== null ? `~${Math.round(proj.atReset)}% at reset` : ""}
          </span>
        {/if}
      {:else}
        <span>Added per {stepLabel(step)} · blue = dropped by a reset</span>
        <span>peak +{peak.toFixed(1)}%/{stepLabel(step)}</span>
      {/if}
    </div>
    <div class="flex flex-wrap items-center justify-between gap-x-3 text-[10px] text-black-600 dark:text-black-700">
      <span>{stamp(from)} → {to >= nowT ? "now" : stamp(to)}</span>
      <span class="flex items-center gap-2">
        <span class="hidden sm:inline">drag to move · pinch to zoom</span>
        {#if manual}
          <button type="button" data-testid="usage-chart-reset-view" class="text-link-400 hover:underline" onclick={() => (manual = null)}>↺ back to now</button>
        {/if}
      </span>
    </div>
  </div>
{/if}
