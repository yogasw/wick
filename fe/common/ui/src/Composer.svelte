<script lang="ts">
  /* The single message composer used everywhere — the new-session page, the
     project landing, and the live session. One component so the input, toolbar,
     attachments, and `@`/`/` autocomplete stay identical across all of them.

     Everything context-specific is a prop:
       - provider/project/preset: themed toolbar dropdowns (omit → hidden)
       - notifyKey: enables the notification bell (omit → hidden)
       - mentionFiles/onSearchFiles: `@` file search (omit → `@` inert)
       - commands: `/` command menu (omit → `/` inert)
       - submitLabel: text beside the send arrow (omit → icon only) */
  import type { Snippet } from "svelte";
  import EffortPicker from "./EffortPicker.svelte";
  import type { EffortPickerConfig } from "./effort-picker.mjs";
  import { toastOk, toastError } from "@wick-fe/common-stores";
  import ImageEditor from "./ImageEditor.svelte";
  import CapabilityChips from "./CapabilityChips.svelte";
  import CapabilityModal from "./CapabilityModal.svelte";
  import ProviderIcon from "./ProviderIcon.svelte";
  import UsageMiniRings from "./usage/UsageMiniRings.svelte";
  import { usageStore, loadUsage, type UsageGlance } from "./usage/base/index.js";
  import { modelListMeta, describeModelListMeta, type ModelListMeta } from "./model-list-meta.js";
  import type { ComposerCommand, ComposerSelect, ComposerSelectOption, ComposerModelOption, ComposerMentionAgent } from "./composer-types.js";
  import { agentMentionRows, fileMentionRows } from "./mention-menu.js";
  import { matchModelFilter } from "./modelFilter.js";
  import { decodePath, decodePin, encodePath, encodePin } from "./model-path.js";

  type Props = {
    onSend: (msg: { text: string; files: File[] }) => void;
    /** Esc in the textarea while no menu of the composer is open. Return
        true when it was used (e.g. cancelling a reply) so it goes no further. */
    onEscape?: () => boolean;
    disabled?: boolean;
    /** Locks the textarea too (not just Send) — a chat the viewer can only read. */
    readOnly?: boolean;
    placeholder?: string;
    submitLabel?: string;
    /** Initial textarea height in rows (grows with content up to a cap). 1 = the
        compact single-line session composer; 3 = the taller new-session box. */
    minRows?: number;
    /** When false, the send button stays enabled even when empty (the caller's
        onSend validates instead) — matches the new-session page. Default true:
        disabled until there's text or a file (the live session composer). */
    requireContent?: boolean;
    /** localStorage key for the notification-bell preference; omit to hide the bell. */
    notifyKey?: string;
    provider?: ComposerSelect;
    /** A provider shown but not pickable here: the chip draws its icon and
        a click calls onClick instead of opening the picker. Used when
        `provider` is omitted. */
    providerChip?: { value: string; title: string; onClick: () => void };
    project?: ComposerSelect;
    preset?: ComposerSelect;
    /** `@` mention: client-side fallback list used only when onSearchFiles is absent. */
    mentionFiles?: string[];
    /** `@` mention: backend search; when set it drives the menu (fresh per keystroke). */
    onSearchFiles?: (query: string) => Promise<string[]>;
    /** `@` mention: agents reachable from this conversation. Listed above
        files, because naming an agent asks for work while naming a file
        only supplies context — the more consequential pick goes first. */
    mentionAgents?: ComposerMentionAgent[];
    /** Draws a Team row's avatar in the `@` menu. A snippet rather than an
        import so common-ui stays free of the avatar package. */
    mentionAvatar?: Snippet<[{ shape?: string; color?: string }]>;
    /** `/` command menu entries (built-in actions + skills). */
    commands?: ComposerCommand[];
    /** Context-window meter shown as a ring next to the provider chip.
        Omit to hide it — a session that has never run a turn has no
        window to report, and an empty ring reads as "0% used" rather
        than "not measured yet". */
    contextMeter?: ContextMeter;
    /** Rate-limit meter beside the context ring: the 5h and 7d rings plus
        ✦N saved resets of this session's provider account, kept current
        by the caller (every usage update re-renders it). Click opens the
        caller's usage panel. Omit for a provider that reports no limits. */
    limitMeter?: LimitMeter;
    /** One short line about this chat (an agent's connector count), shown
        in the toolbar beside the context meter rather than on a row of
        its own under the composer. */
    caption?: string;
    /** A turn is running: with onStop set and the box empty, the Send
        button becomes Stop. With a draft it stays Send (Enter or a click
        queues it behind the turn) and holding it offers Send / Stop. */
    running?: boolean;
    /** The agent is waiting for a pool slot: the action button reads
        "Cancel" and drops the queued spawn instead. */
    queued?: boolean;
    /** While queued: where it stands ("#2 · 19/20 running"), shown beside
        a spinner before Cancel so a wait reads as a wait, not a hang. */
    queueLabel?: string;
    /** Stop the running turn / cancel the queued spawn. Omit → no button. */
    onStop?: () => void;
    /** Extra controls drawn in the toolbar after the bell and project chip,
        for a caller-specific setting (a remote agent's repository and
        branch). The caller owns its own popover. */
    toolbarExtra?: Snippet;
    /** Model-specific effort options, resolved and persisted by the caller. */
    effort?: EffortPickerConfig;
  };

  /** ContextMeter is the composer's view of the model's context window.
      `pct` is 0-100; `window` 0 means the provider never said how big
      the window is, and then the ring is replaced by a plain token count
      (a fill bar needs a denominator to mean anything). */
  type LimitMeter = {
    glance: UsageGlance | null | undefined;
    /** At the current pace a window runs out before it resets: the rings pulse. */
    alert?: boolean;
    title?: string;
    /** Called with the ring clicked: "five_hour", "seven_day" or "saved_resets". */
    onClick: (key: string) => void;
  };

  type ContextMeter = {
    pct: number;
    used: number;
    window: number;
    title?: string;
    onClick: () => void;
  };

  let {
    onSend,
    onEscape,
    disabled = false,
    readOnly = false,
    placeholder = "Message…",
    submitLabel,
    minRows = 1,
    requireContent = true,
    notifyKey,
    provider,
    providerChip,
    project,
    preset,
    mentionFiles = [],
    onSearchFiles,
    mentionAgents = [],
    mentionAvatar,
    contextMeter,
    limitMeter,
    caption,
    commands = [],
    running = false,
    queued = false,
    queueLabel = "",
    onStop,
    toolbarExtra,
    effort,
  }: Props = $props();

  let text = $state("");
  let files: File[] = $state([]);
  let fileInputEl: HTMLInputElement | undefined = $state();
  let textareaEl: HTMLTextAreaElement | undefined = $state();

  /* ── notification bell ──────────────────────────────────────────────── */
  let notifyOn = $state(
    !!notifyKey && typeof localStorage !== "undefined" && localStorage.getItem(notifyKey) === "true",
  );
  let bellDenied = $state(
    typeof Notification !== "undefined" && Notification.permission === "denied",
  );

  async function handleBellClick() {
    if (typeof Notification === "undefined" || !notifyKey) return;
    if (notifyOn) {
      notifyOn = false;
      try { localStorage.setItem(notifyKey, "false"); } catch { /* blocked */ }
      toastOk("Notifications muted");
      return;
    }
    if (Notification.permission === "denied") {
      bellDenied = true;
      toastError("Notifications blocked — enable them in your browser settings");
      return;
    }
    if (Notification.permission === "default") {
      const perm = await Notification.requestPermission();
      if (perm !== "granted") {
        bellDenied = perm === "denied";
        toastError("Notifications blocked — enable them in your browser settings");
        return;
      }
    }
    notifyOn = true;
    bellDenied = false;
    try { localStorage.setItem(notifyKey, "true"); } catch { /* blocked */ }
    toastOk("Notifications enabled");
  }

  /* ── @-mention / slash-command autocomplete ─────────────────────────────
     Typing `@` (at start or after whitespace) opens a file picker; typing `/`
     at the very start opens the command menu. A dedicated search input in the
     popup owns the query so spaces work ("a b"); the `@…`/`/…` in the textarea
     is a placeholder replaced on select. */
  type MenuItem = ComposerCommand; // files use {value,label}; commands add category/run
  let menuOpen = $state(false);
  let menuKind = $state<"@" | "/" | null>(null);
  let menuQuery = $state("");
  let menuTriggerPos = $state(0);
  let menuTextEnd = $state(0);
  let menuIndex = $state(0);
  let searchInputEl: HTMLInputElement | undefined = $state();
  let menuEl: HTMLDivElement | undefined = $state();
  let listEl: HTMLDivElement | undefined = $state();
  let rootEl: HTMLDivElement | undefined = $state();
  // Where the popup opens relative to the input. Chosen on open by whichever
  // side has more room: "top" (above) for a bottom-anchored session composer,
  // "bottom" (below) for the new-session/landing composer near the top of the
  // page — otherwise it clips against the content above it.
  let menuPlacement = $state<"top" | "bottom">("top");

  // The `+` toolbar menu (attach file, notifications) — Claude-style.
  let plusOpen = $state(false);
  // Which side the popup aligns to: "left" (opened from the + button) or
  // "right" (opened from the project/provider chip on the right).
  let plusAnchor = $state<"left" | "right">("left");
  let plusEl: HTMLDivElement | undefined = $state();
  let plusMenuEl: HTMLDivElement | undefined = $state();
  $effect(() => {
    if (!plusOpen) return;
    function onDown(e: MouseEvent) {
      // Close on any click outside the popup itself — but ignore clicks on the
      // toolbar triggers (+ / chips), which own their open/close.
      const t = e.target as HTMLElement;
      if (plusMenuEl?.contains(t)) return;
      if (t.closest?.('[data-plus-trigger]')) return;
      plusOpen = false;
    }
    function onKey(e: KeyboardEvent) {
      if (e.key === "Escape") plusOpen = false;
    }
    window.addEventListener("mousedown", onDown, true);
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("mousedown", onDown, true);
      window.removeEventListener("keydown", onKey);
    };
  });

  let fileResults = $state<string[]>([]);
  let searchSeq = 0;

  $effect(() => {
    if (!menuOpen || menuKind !== "@" || !onSearchFiles) return;
    const q = menuQuery;
    const seq = ++searchSeq;
    const t = setTimeout(() => {
      onSearchFiles(q)
        .then((res) => { if (seq === searchSeq) fileResults = res; })
        .catch(() => { if (seq === searchSeq) fileResults = []; });
    }, 120);
    return () => clearTimeout(t);
  });

  const filtered = $derived.by<MenuItem[]>(() => {
    if (!menuOpen || !menuKind) return [];
    if (menuKind === "/") {
      const q = menuQuery.toLowerCase();
      const matches = q
        ? commands.filter((i) => i.value.toLowerCase().includes(q) || i.label.toLowerCase().includes(q))
        : commands;
      return matches.slice(0, 50);
    }
    // Team, then Sub-agents, then Files — see mention-menu.ts.
    const agentRows = agentMentionRows(mentionAgents, menuQuery);
    const titled = mentionAgents.length > 0;

    if (onSearchFiles) {
      return [...agentRows, ...fileMentionRows(fileResults, titled)].slice(0, 50);
    }
    const terms = menuQuery.toLowerCase().split(/\s+/).filter(Boolean);
    const scored: { path: string; score: number }[] = [];
    for (const p of mentionFiles) {
      const s = scoreFile(p, terms);
      if (s !== null) scored.push({ path: p, score: s });
    }
    scored.sort((a, b) => a.score - b.score);
    return [...agentRows, ...fileMentionRows(scored.map((s) => s.path), titled)].slice(0, 50);
  });

  $effect(() => {
    void filtered.length;
    menuIndex = 0;
  });

  // Keep the arrow-highlighted row visible — scroll it into the list's view so
  // keyboard nav doesn't require the mouse. `nearest` avoids jumping the page.
  $effect(() => {
    void menuIndex;
    if (!menuOpen || !listEl) return;
    const active = listEl.querySelector<HTMLElement>('[aria-selected="true"]');
    active?.scrollIntoView?.({ block: "nearest" });
  });

  // Click outside closes the popup. Capture phase so a parent that
  // stopPropagation()s mousedown can't swallow it.
  $effect(() => {
    if (!menuOpen) return;
    function onDown(e: MouseEvent) {
      const target = e.target as Node;
      if (menuEl && menuEl.contains(target)) return;
      if (textareaEl && textareaEl.contains(target)) return;
      // Clicking away is a refusal too, not an accident to undo on the
      // next keystroke.
      closeMenu(true);
    }
    window.addEventListener("mousedown", onDown, true);
    return () => window.removeEventListener("mousedown", onDown, true);
  });

  function detectTrigger(before: string): { kind: "@" | "/"; query: string; pos: number } | null {
    // `/` and `@` both fire at the start of the line OR right after whitespace,
    // so a command/mention can be inserted mid-message, not just as a prefix.
    const slash = /(?:^|\s)\/(\S*)$/.exec(before);
    if (slash) return { kind: "/", query: slash[1], pos: before.length - slash[1].length - 1 };
    // A mention may span spaces ("src main"), but a fresh whitespace-led `@`
    // starts a new token — so the query never crosses ` @`, and the match is
    // always the LAST mention on the line, not the first.
    const at = /(?:^|\s)@((?:\S(?:(?!\s@)[^\n])*)?)$/.exec(before);
    if (at) return { kind: "@", query: at[1], pos: before.length - at[1].length - 1 };
    return null;
  }

  function scoreFile(path: string, terms: string[]): number | null {
    const p = path.toLowerCase();
    let score = 0;
    for (const t of terms) {
      const idx = p.indexOf(t);
      if (idx === -1) return null;
      score += idx;
    }
    if (terms.length) {
      const base = p.slice(p.lastIndexOf("/") + 1);
      if (base.includes(terms[terms.length - 1])) score -= 1000;
    }
    return score + p.length;
  }

  function refreshMenu() {
    const caret = textareaEl?.selectionStart ?? text.length;
    const t = detectTrigger(text.slice(0, caret));
    if (!t) { dismissedPos = null; closeMenu(); return; }
    const hasSource = t.kind === "@"
      ? (!!onSearchFiles || mentionFiles.length > 0 || mentionAgents.length > 0)
      : commands.length > 0;
    if (!hasSource) { closeMenu(); return; }
    // Still editing the token the human dismissed — stay out of the way.
    if (dismissedPos === t.pos) { closeMenu(); return; }
    const wasClosed = !menuOpen;
    menuKind = t.kind;
    menuTriggerPos = t.pos;
    menuTextEnd = caret;
    menuQuery = t.query;
    if (wasClosed) {
      menuIndex = 0;
      // Open toward whichever side has more room so the popup doesn't clip.
      if (rootEl) {
        const r = rootEl.getBoundingClientRect();
        menuPlacement = window.innerHeight - r.bottom > r.top ? "bottom" : "top";
      }
      menuOpen = true;
      queueMicrotask(() => searchInputEl?.focus());
    }
  }

  /* closeMenu(dismiss) — dismiss=true means the human said no.

     Without the distinction, Esc was useless: refreshMenu runs on every
     keystroke and the `@foo` you are still typing keeps matching, so the
     popup reappeared on the very next character and sat over the composer
     saying "No matches". A dismissal therefore sticks to the token it was
     made against, and is remembered by trigger position.

     It clears itself the moment detectTrigger stops matching — deleting
     the token or moving off it. So typing a FRESH `@` opens the menu
     again (the token was gone in between), while editing the dismissed
     one leaves it shut. */
  let dismissedPos = $state<number | null>(null);

  function closeMenu(dismiss = false) {
    if (dismiss && menuKind) dismissedPos = menuTriggerPos;
    menuOpen = false;
    menuKind = null;
  }

  function selectItem(item: MenuItem | undefined) {
    if (!menuKind || !item || item.disabled) return;
    const prefix = text.slice(0, menuTriggerPos);
    const suffix = text.slice(menuTextEnd);
    if (item.run) {
      text = prefix + suffix;
      closeMenu();
      // Reset the caret/height, but DON'T re-focus the textarea: a command that
      // run()s owns focus — e.g. /provider opens the provider picker and focuses
      // its list. Re-focusing here (in a later microtask) would steal it back,
      // leaving the picker open but unfocused so ↑/↓ don't reach it until the
      // user clicks. The command decides where focus lands.
      queueMicrotask(() => {
        textareaEl?.setSelectionRange(prefix.length, prefix.length);
        autoResize();
      });
      item.run();
      return;
    }
    const token = menuKind + item.value + " ";
    text = prefix + token + suffix;
    closeMenu();
    const nextCaret = (prefix + token).length;
    queueMicrotask(() => {
      textareaEl?.focus();
      textareaEl?.setSelectionRange(nextCaret, nextCaret);
      autoResize();
    });
  }

  function handleMenuKeys(e: KeyboardEvent): boolean {
    if (!menuOpen) return false;
    if (e.key === "Escape") { e.preventDefault(); closeMenu(true); textareaEl?.focus(); return true; }
    if (filtered.length === 0) return false;
    if (e.key === "ArrowDown") { e.preventDefault(); menuIndex = (menuIndex + 1) % filtered.length; return true; }
    if (e.key === "ArrowUp") { e.preventDefault(); menuIndex = (menuIndex - 1 + filtered.length) % filtered.length; return true; }
    if (e.key === "Enter" || e.key === "Tab") { e.preventDefault(); selectItem(filtered[menuIndex]); return true; }
    return false;
  }

  const isDesktop = () => typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia("(pointer: fine)").matches;

  function focusTextarea() {
    textareaEl?.focus();
  }

  $effect(() => {
    if (textareaEl && isDesktop()) textareaEl.focus();
  });

  $effect(() => {
    if (!isDesktop()) return;
    function onGlobalKeydown(e: KeyboardEvent) {
      if (!textareaEl) return;
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      if (e.key.length !== 1) return;
      const active = document.activeElement;
      if (active === textareaEl) return;
      if (active instanceof HTMLInputElement || active instanceof HTMLTextAreaElement || (active as HTMLElement)?.isContentEditable) return;
      textareaEl.focus();
    }
    window.addEventListener("keydown", onGlobalKeydown);
    return () => window.removeEventListener("keydown", onGlobalKeydown);
  });

  const canSend = $derived(!disabled && !readOnly && (!requireContent || text.trim().length > 0 || files.length > 0));

  const minHeightPx = $derived(minRows > 1 ? minRows * 22 + 16 : 43);
  const MAX_HEIGHT = 240;

  /* Grow (and shrink) the box to its content without flashing the page.
     The obvious two-liner — height:auto, read scrollHeight, set it back —
     collapses the textarea to one row for the duration of that reflow.
     Inside a sticky composer at the bottom of a scrolling page that is
     visible: the page's content height drops, the browser clamps scrollTop
     to the shorter document, and the height goes straight back. The result
     is a jump downward on almost every keystroke, which is what "blink
     waktu ngetik, dipaksa turun" was.

     Two fixes, and both matter:
       - GROWING (every keystroke that adds a line) needs no collapse at
         all: if scrollHeight already exceeds the current height, the
         content is taller than the box and that number IS the answer.
       - SHRINKING (a deleted line, a cleared draft) does need the collapse,
         so the scroll positions of every scrollable ancestor are captured
         first and put back after — the clamp happens during OUR reflow, so
         restoring afterwards is enough and nothing is ever painted wrong. */
  function autoResize() {
    if (!textareaEl) return;
    const clamp = (n: number) => Math.max(minHeightPx, Math.min(n, MAX_HEIGHT));
    const current = textareaEl.clientHeight;

    // Growing: no collapse, no reflow of the page, no jump.
    if (textareaEl.scrollHeight > current) {
      textareaEl.style.height = clamp(textareaEl.scrollHeight) + "px";
      return;
    }
    // Already at the cap and still overflowing: nothing to recompute.
    if (current >= MAX_HEIGHT && textareaEl.scrollHeight > MAX_HEIGHT) return;

    const scrollers: Array<[Element, number]> = [];
    for (let el: Element | null = textareaEl.parentElement; el; el = el.parentElement) {
      if (el.scrollHeight > el.clientHeight) scrollers.push([el, el.scrollTop]);
    }
    const docTop = window.scrollY;

    textareaEl.style.height = "auto";
    const next = clamp(textareaEl.scrollHeight);
    textareaEl.style.height = next + "px";

    for (const [el, top] of scrollers) {
      if (el.scrollTop !== top) el.scrollTop = top;
    }
    if (window.scrollY !== docTop) window.scrollTo({ top: docTop });
  }

  function doSend() {
    if (!canSend) return;
    onSend({ text: text.trim(), files: [...files] });
    text = "";
    files = [];
    closeMenu();
    if (textareaEl) textareaEl.style.height = `${minHeightPx}px`;
  }

  /* ── Send or Stop while a turn runs ──────────────────────────────────
     An empty box while the agent works means the only thing to do is stop
     it, so the action slot reads Stop. Once something is typed the slot
     reads Send again — the draft is what the reader is about to act on —
     and Stop moves behind a hold (long-press, mouse hold, right-click) or,
     from the keyboard, ArrowUp / the context-menu key on the focused
     button. The hold opens a small menu instead of acting directly so a
     press that ran long never stops a turn by accident. */
  const hasDraft = $derived(text.trim().length > 0 || files.length > 0);
  const holdable = $derived(!!onStop && running && !queued);
  const HOLD_MS = 500;
  let holdOpen = $state(false);
  let holdTimer: ReturnType<typeof setTimeout> | undefined;
  // Set when a hold opened the menu, so the click the release produces
  // does not also send.
  let holdFired = false;
  let holdMenuEl: HTMLDivElement | undefined = $state();

  function holdStart(e: PointerEvent) {
    if (!holdable || e.button > 0) return;
    holdFired = false;
    clearTimeout(holdTimer);
    holdTimer = setTimeout(() => {
      holdFired = true;
      holdOpen = true;
    }, HOLD_MS);
  }

  function holdCancel() {
    clearTimeout(holdTimer);
    holdTimer = undefined;
  }

  function sendClick() {
    if (holdFired) {
      holdFired = false;
      return;
    }
    doSend();
  }

  function openHoldMenu(focusFirst: boolean) {
    holdCancel();
    holdOpen = true;
    if (focusFirst) {
      requestAnimationFrame(() => holdMenuEl?.querySelector<HTMLButtonElement>("[role=menuitem]")?.focus());
    }
  }

  function sendContextMenu(e: MouseEvent) {
    if (!holdable) return;
    // Mobile browsers raise contextmenu on a long-press too; the menu is
    // the answer to both, and the native one would cover it.
    e.preventDefault();
    holdFired = true;
    openHoldMenu(false);
  }

  function sendKeyDown(e: KeyboardEvent) {
    if (!holdable) return;
    if (e.key === "ArrowUp" || e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey)) {
      e.preventDefault();
      openHoldMenu(true);
    }
  }

  function closeHoldMenu() {
    holdOpen = false;
    holdFired = false;
  }

  function holdPick(action: "send" | "stop") {
    closeHoldMenu();
    if (action === "send") doSend();
    else onStop?.();
  }

  // The menu belongs to the Send-while-running state only: once the box
  // empties (it became Stop) or the turn ended, there is nothing to pick.
  $effect(() => {
    if (holdOpen && (!holdable || !hasDraft)) closeHoldMenu();
  });

  $effect(() => {
    if (!holdOpen) return;
    function onDown(e: PointerEvent) {
      const t = e.target as Node | null;
      if (t && holdMenuEl?.parentElement?.contains(t)) return;
      closeHoldMenu();
    }
    function onKey(e: KeyboardEvent) {
      if (e.key === "Escape") {
        e.preventDefault();
        closeHoldMenu();
      }
    }
    window.addEventListener("pointerdown", onDown, true);
    window.addEventListener("keydown", onKey, true);
    return () => {
      window.removeEventListener("pointerdown", onDown, true);
      window.removeEventListener("keydown", onKey, true);
    };
  });

  $effect(() => () => clearTimeout(holdTimer));

  function handleKeyDown(e: KeyboardEvent) {
    if (handleMenuKeys(e)) return;
    // A menu owns Esc while it is open (the + menu closes on its own window
    // listener); only a bare Esc reaches the host.
    if (e.key === "Escape" && !e.defaultPrevented && !plusOpen && !holdOpen && onEscape?.()) {
      e.preventDefault();
      return;
    }
    if (e.key === "Enter" && !e.shiftKey && !e.ctrlKey && !e.metaKey) {
      e.preventDefault();
      doSend();
    }
  }

  function handleInput() {
    autoResize();
    refreshMenu();
  }

  // `+` menu → "Add context": drop an `@` at the caret and open the file search.
  function addMention() {
    plusOpen = false;
    const sep = text && !text.endsWith(" ") ? " " : "";
    text = text + sep + "@";
    queueMicrotask(() => {
      textareaEl?.focus();
      const end = text.length;
      textareaEl?.setSelectionRange(end, end);
      autoResize();
      refreshMenu();
    });
  }

  const hasMentionSource = $derived(
    !!onSearchFiles || mentionFiles.length > 0 || mentionAgents.length > 0,
  );

  // Pick above/below by whichever side of the composer has more room, so a
  // toolbar menu doesn't clip when the composer sits high on the page.
  function computePlacement() {
    if (!rootEl) return;
    const r = rootEl.getBoundingClientRect();
    menuPlacement = window.innerHeight - r.bottom > r.top ? "bottom" : "top";
  }

  function togglePlus() {
    if (plusOpen) { plusOpen = false; return; }
    plusView = "root";
    modelDrillOpt = null;
    plusAnchor = "left"; // the + button lives at the far left
    computePlacement();
    plusOpen = true;
  }

  // Toolbar chips open the + menu straight at the matching drill-in. The
  /* ctxTone maps window fill to a colour. Green below 75% is deliberate:
     most of a session lives there and a permanently amber chip teaches
     people to ignore it. */
  function ctxTone(pct: number) {
    if (pct >= 90)
      return {
        btn: "border-red-500/40 bg-red-500/10 text-red-600 dark:text-red-400 hover:bg-red-500/20",
      };
    if (pct >= 75)
      return {
        btn: "border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-400 hover:bg-amber-500/20",
      };
    return {
      btn: "border-green-500/40 bg-green-500/10 text-green-600 dark:text-green-400 hover:bg-green-500/20",
    };
  }

  /* meterTone colours the one shield holding the context ring, the 5h /
     7d rings and ✦N by whichever is fullest — same palette as the context chip, the ring
     thresholds (amber from 80%, red at the limit or when the current
     pace runs out before the reset). */
  function meterTone() {
    const top = Math.max(0, ...(limitMeter?.glance?.windows ?? []).map((w) => w.utilization || 0));
    const lim = limitMeter?.alert || top >= 100 ? 100 : top >= 80 ? 75 : 0;
    return ctxTone(Math.max(lim, contextMeter?.pct ?? 0));
  }

  /* ctxShort is the fallback label when no window size is known — the
     raw token count, compacted. */
  function ctxShort(n: number): string {
    if (!Number.isFinite(n) || n <= 0) return "0";
    if (n < 1000) return String(n);
    if (n < 1_000_000) return `${Math.round(n / 1000)}k`;
    return `${(n / 1_000_000).toFixed(1)}M`;
  }

  // project + provider chips sit on the RIGHT of the toolbar, so their popup
  // right-aligns to them instead of flying out from the far-left + button.
  function openProjectPicker() {
    plusView = "project";
    plusAnchor = "right";
    computePlacement();
    plusOpen = true;
  }
  function openProviderPicker() {
    plusAnchor = "right";
    computePlacement();
    plusOpen = true;
    enterProviderView(); // jump straight to the current provider's models if it has any
  }
  // Imperative open for the parent (e.g. a `/provider` command routes here so
  // the slash menu and the toolbar chip share ONE picker — no separate modal).
  export function openProvider() {
    openProviderPicker();
  }
  // Same, for `/project` — opens the project picker (when a project selector is
  // wired). No-op if the parent didn't pass a `project` select.
  export function openProject() {
    if (project) openProjectPicker();
  }
  // Imperative start for the parent (e.g. "Ask Captain" → "@captain "):
  // puts `prefix` in front of the draft unless it already starts with it,
  // and focuses the box with the caret at the end.
  export function prefill(prefix: string) {
    if (!text.startsWith(prefix)) text = prefix + text;
    queueMicrotask(() => {
      if (!textareaEl) return;
      textareaEl.focus();
      textareaEl.setSelectionRange(text.length, text.length);
    });
  }

  /* ── screenshot + image editor ──────────────────────────────────────── */
  const canScreenshot = typeof navigator !== "undefined" && !!navigator.mediaDevices?.getDisplayMedia;
  let editorOpen = $state(false);
  let editorSrc = $state("");
  let editorName = $state("image.png");
  let editorTarget = $state(-1); // index in files to replace; -1 = add new

  function isImage(f: File): boolean {
    return f.type.startsWith("image/");
  }
  function openEditor(src: string, name: string, target: number) {
    editorSrc = src;
    editorName = name;
    editorTarget = target;
    editorOpen = true;
  }
  function editImageAt(i: number) {
    const f = files[i];
    if (!f) return;
    const reader = new FileReader();
    reader.onload = () => openEditor(String(reader.result), f.name, i);
    reader.readAsDataURL(f);
  }
  function onEditorDone(file: File) {
    if (editorTarget >= 0) files = files.map((f, i) => (i === editorTarget ? file : f));
    else files = [...files, file];
    editorOpen = false;
  }
  async function takeScreenshot() {
    plusOpen = false;
    if (!canScreenshot) return;
    try {
      const stream = await navigator.mediaDevices.getDisplayMedia({ video: true });
      const video = document.createElement("video");
      video.srcObject = stream;
      await video.play();
      await new Promise((r) => requestAnimationFrame(r));
      const c = document.createElement("canvas");
      c.width = video.videoWidth;
      c.height = video.videoHeight;
      c.getContext("2d")?.drawImage(video, 0, 0);
      stream.getTracks().forEach((t) => t.stop());
      openEditor(c.toDataURL("image/png"), "screenshot.png", -1);
    } catch {
      /* user cancelled the picker, or capture unsupported */
    }
  }

  // The `+` menu is a small hub: a root list, plus drill-in views for the
  // provider/project/preset selectors (everything except + and the bell lives
  // here). `plusView` tracks which view is shown.
  type PlusView = "root" | "provider" | "project" | "preset";
  let plusView = $state<PlusView>("root");
  const plusSelect = $derived(
    plusView === "provider" ? provider : plusView === "project" ? project : plusView === "preset" ? preset : undefined,
  );
  // Provider picker is up to 3 levels: TYPE ▸ INSTANCE ▸ MODEL, each
  // collapsing when it has only one choice.
  //   typeDrillKey  — which provider TYPE is drilled into (level 2), or "".
  //   modelDrillOpt — which INSTANCE option is drilled into for models (lvl 3).
  let typeDrillKey = $state<string>("");
  let modelDrillOpt = $state<ComposerSelectOption | null>(null);
  function closeModelDrill() {
    modelDrillOpt = null;
    modelDrillSearch = "";
    setStack = [];
  }
  function closeTypeDrill() {
    typeDrillKey = "";
  }
  // Usage at a glance on instance rows: refresh the shared store for the
  // drilled type's instances. loadUsage serves fresh entries without a
  // request and shares in-flight ones, so opening the menu stays instant.
  $effect(() => {
    const base = provider?.usageBase;
    if (base === undefined || !typeDrillKey) return;
    for (const o of providerGroups.find((g) => g.type === typeDrillKey)?.opts ?? []) {
      void loadUsage(base, splitModelPin(o.value).key);
    }
  });
  // A single-instance type never shows the instance list (its type row
  // applies or drills straight to models), so its glance rides on the type
  // row and the model-drill header instead. Refresh those the same way.
  $effect(() => {
    const base = provider?.usageBase;
    if (base === undefined || plusView !== "provider") return;
    for (const g of providerGroups) {
      if (g.opts.length === 1) void loadUsage(base, splitModelPin(g.opts[0].value).key);
    }
  });
  // soleInstance: the drilled option when it is the only instance of its
  // type — the case where the model drill is the only place to show usage.
  function soleInstance(o: ComposerSelectOption): boolean {
    return providerGroups.find((g) => g.type === rawType(o.value))?.opts.length === 1;
  }

  // Lazy live-model loading for the drilled provider. `modelCache` holds the
  // list keyed by option value once fetched; `modelLoading` is the set of
  // values currently in flight. Cache persists across open/close so a second
  // drill is instant. On error we simply keep the static list (no cache
  // entry), so the picker never blocks on discovery.
  let modelCache = $state<Record<string, ComposerModelOption[]>>({});
  let modelLoading = $state<Set<string>>(new Set());
  let modelDrillSearch = $state("");
  let modelDrillSearchEl = $state<HTMLInputElement | undefined>();

  // Level 4+: LIVE rows opened inside the model drill, as a stack (wick: a
  // live set; omp/opencode: provider, then account). setDrill is the deepest
  // one; each level's list is cached under its path so reopening is instant.
  // Back pops one level.
  let setStack = $state<ComposerModelOption[]>([]);
  const setDrill = $derived<ComposerModelOption | null>(setStack.length ? setStack[setStack.length - 1] : null);
  const setPath = $derived(setStack.map((x) => x.id));
  // Which model row's full capability breakdown is open (ⓘ on a chip).
  let capsModalFor = $state<ComposerModelOption | null>(null);
  function setCacheKey(optValue: string, path: string[]): string {
    return `${optValue}::set::${encodePath(path)}`;
  }
  function isLiveSet(m: ComposerModelOption): boolean {
    return !!m.live;
  }

  // The list to render: for a live-set drill (level 4), the set's expansion;
  // otherwise the drilled provider's models (fetched or static).
  const drillBaseModels = $derived.by<ComposerModelOption[]>(() => {
    if (!modelDrillOpt) return [];
    if (setDrill) return modelCache[setCacheKey(modelDrillOpt.value, setPath)] ?? [];
    return modelCache[modelDrillOpt.value] ?? modelDrillOpt.models ?? [];
  });
  function modelRowMatches(m: ComposerModelOption, q: string): boolean {
    return matchModelFilter(`${m.id} ${m.label}`, q);
  }
  const drillModels = $derived.by(() => {
    const q = modelDrillSearch.trim();
    return q ? drillBaseModels.filter((m) => modelRowMatches(m, q)) : drillBaseModels;
  });

  // ── keyboard nav for the + menu (arrow up/down + Enter) ────────────────
  // A flat list of the CURRENT view's selectable rows, each with an action to
  // fire on Enter/click. Rebuilds per view so ↑/↓ always walks what's shown.
  let plusIndex = $state(0);
  type PlusRow = { run: () => void };
  const plusRows = $derived.by<PlusRow[]>(() => {
    if (!plusOpen) return [];
    if (modelDrillOpt) {
      const drill = modelDrillOpt;
      const rows: PlusRow[] = [];
      // "Use default" row only shows at the provider level, not filtering.
      if (!setDrill && !modelDrillSearch.trim()) {
        rows.push({ run: () => { provider?.onChange(drill.value); closeModelDrill(); plusView = "root"; plusOpen = false; } });
      }
      for (const m of drillModels) {
        // A live row opens one level deeper; a plain model selects.
        if (isLiveSet(m)) rows.push({ run: () => openSetDrill(m) });
        else rows.push({ run: () => selectModel(drill, m.id) });
      }
      return rows;
    }
    if (plusView === "provider" && provider) {
      if (typeDrillKey) {
        const group = providerGroups.find((g) => g.type === typeDrillKey);
        return (group?.opts ?? []).map((o) => ({ run: () => pickInstance(o) }));
      }
      return providerGroups.map((g) => ({ run: () => pickType(g) }));
    }
    if ((plusView === "project" || plusView === "preset") && plusSelect) {
      return plusSelect.options.map((o) => ({ run: () => { plusSelect.onChange(o.value); plusView = "root"; plusOpen = false; } }));
    }
    return [];
  });
  // Reset the highlight whenever the view/list changes.
  $effect(() => { void plusRows.length; void plusView; void modelDrillOpt; void setStack.length; plusIndex = 0; });

  function handlePlusKeys(e: KeyboardEvent) {
    if (e.key === "Escape") { e.preventDefault(); plusOpen = false; return; }
    const n = plusRows.length;
    if (n === 0) return;
    if (e.key === "ArrowDown") { e.preventDefault(); plusIndex = (plusIndex + 1) % n; }
    else if (e.key === "ArrowUp") { e.preventDefault(); plusIndex = (plusIndex - 1 + n) % n; }
    else if (e.key === "Enter") { e.preventDefault(); plusRows[plusIndex]?.run(); }
    else return; // not a nav key — let it fall through (typing in the search box)
    // A nav key was handled here; stop it bubbling to the menu container's own
    // handler, which would otherwise run handlePlusKeys a SECOND time and
    // double-step the highlight. Only the innermost handler acts.
    e.stopPropagation();
  }

  // scrollIfActive keeps the keyboard-highlighted row visible: when `active`
  // flips true (arrow nav landed on this row), scroll it into the nearest
  // edge of the scroll container. Without this a long list (wick / OmniRoute)
  // scrolls off-screen and ↑/↓ looks like it "does nothing".
  function scrollIfActive(node: HTMLElement, active: boolean) {
    const apply = (on: boolean) => {
      // scrollIntoView is absent in JSDOM (tests) and old engines — guard it.
      if (on && typeof node.scrollIntoView === "function") node.scrollIntoView({ block: "nearest" });
    };
    apply(active);
    return { update: apply };
  }

  // Kick off (or reuse) a live-model load and focus the filter box whenever we
  // drill into a provider's model list.
  function openModelDrill(o: ComposerSelectOption) {
    modelDrillSearch = "";
    setStack = [];
    modelDrillOpt = o;
    void loadModelsFor(o);
  }
  // "Last updated" per loaded list (omp/opencode live lists, see
  // model-list-meta.ts), keyed like modelCache.
  let modelMeta = $state<Record<string, ModelListMeta>>({});
  function noteMeta(key: string, list: unknown) {
    const m = modelListMeta(list);
    if (m) modelMeta = { ...modelMeta, [key]: m };
  }
  // The stamp shown for a level: its own load's, else (top level only) the
  // one the option row came with. The footer and Refresh read the same.
  function levelMeta(key: string, o: ComposerSelectOption, inSet = !!setDrill): ModelListMeta | undefined {
    return modelMeta[key] ?? (inSet ? undefined : modelListMeta(o.models));
  }
  async function loadModelsFor(o: ComposerSelectOption, refresh = false) {
    if (!provider?.loadModels) return; // no loader wired → static list only
    if ((modelCache[o.value] && !refresh) || modelLoading.has(o.value)) return; // cached / in flight
    const next = new Set(modelLoading);
    next.add(o.value);
    modelLoading = next;
    try {
      const live = refresh ? await provider.loadModels(o.value, { refresh: true }) : await provider.loadModels(o.value);
      noteMeta(o.value, live);
      if (live && live.length > 0) modelCache = { ...modelCache, [o.value]: live };
    } catch {
      // Non-fatal — keep the static list.
    } finally {
      const done = new Set(modelLoading);
      done.delete(o.value);
      modelLoading = done;
    }
  }

  // Level 4: open a live-set row and load its expansion (vendor list narrowed
  // by the set's filter), cached under a per-set key.
  function openSetDrill(m: ComposerModelOption) {
    modelDrillSearch = "";
    setStack = [...setStack, m];
    void loadSetModels(setStack.map((x) => x.id));
  }
  function closeSetDrill() { setStack = setStack.slice(0, -1); modelDrillSearch = ""; }
  async function loadSetModels(path: string[], refresh = false) {
    const o = modelDrillOpt;
    if (!o || !provider?.loadModels || path.length === 0) return;
    const key = setCacheKey(o.value, path);
    const entry = encodePath(path);
    if ((modelCache[key] && !refresh) || modelLoading.has(key)) return;
    const next = new Set(modelLoading);
    next.add(key);
    modelLoading = next;
    try {
      const live = await provider.loadModels(o.value, refresh ? { entry, refresh: true } : { entry });
      noteMeta(key, live);
      modelCache = { ...modelCache, [key]: live ?? [] };
    } catch {
      modelCache = { ...modelCache, [key]: [] };
    } finally {
      const done = new Set(modelLoading);
      done.delete(key);
      modelLoading = done;
    }
  }

  // Reload button: drop the current view's cached list and re-fetch, so a
  // stale vendor list (models added/removed since first drill) can be
  // refreshed without reopening the whole picker.
  // For an omp/opencode live list the server may run the CLI once
  // (refresh): only when it says this caller may (can_refresh).
  function reloadDrill() {
    const o = modelDrillOpt;
    if (!o) return;
    const key = setDrill ? setCacheKey(o.value, setPath) : o.value;
    const refresh = !!levelMeta(key, o)?.canRefresh;
    // Every level of this provider goes: a new login can add a provider or
    // an account row above the open one, not only models in it.
    const next = { ...modelCache };
    for (const k of Object.keys(next)) if (k === o.value || k.startsWith(`${o.value}::set::`)) delete next[k];
    modelCache = next;
    if (!setDrill) { void loadModelsFor(o, refresh); return; }
    const path = [...setPath];
    void loadSetModels(path, refresh).then(() => {
      void loadModelsFor(o);
      for (let i = 1; i < path.length; i++) void loadSetModels(path.slice(0, i));
    });
  }

  // Commit a model selection and close the whole menu. Inside live rows the
  // pick is "<path>@<model>" (model-path.ts): wick "<entryID>@<vendorID>",
  // omp/opencode "<provider>/<account>@<model>" — the backend resolves the
  // path, then the concrete model.
  function selectModel(o: ComposerSelectOption, modelID: string) {
    const pin = encodePin(setPath, modelID);
    provider?.onChange(`${o.value}::${pin}`);
    closeModelDrill();
    plusView = "root";
    plusOpen = false;
  }

  $effect(() => {
    if (modelDrillOpt && modelDrillSearchEl) { modelDrillSearchEl.focus(); return; }
    // No search input in this view → focus the popup so ↑/↓/Enter land on it.
    if (plusOpen && !modelDrillOpt && plusMenuEl) plusMenuEl.focus();
  });

  // rawType extracts the raw provider TYPE segment from an option value
  // ("claude/timA" → "claude"; a bare "wick" → "wick"). Distinct from
  // providerBrand (which normalizes to a fixed brand set for the icon).
  function rawType(value: string): string {
    const key = splitModelPin(value).key;
    const slash = key.indexOf("/");
    return slash < 0 ? key : key.slice(0, slash);
  }

  // Provider options grouped by type, preserving order. Used to render the
  // level-1 (type) list and level-2 (instances of a type) list.
  const providerGroups = $derived.by(() => {
    const groups: { type: string; opts: ComposerSelectOption[] }[] = [];
    const idx = new Map<string, number>();
    for (const o of provider?.options ?? []) {
      const t = rawType(o.value);
      let i = idx.get(t);
      if (i === undefined) {
        i = groups.length;
        idx.set(t, i);
        groups.push({ type: t, opts: [] });
      }
      groups[i].opts.push(o);
    }
    return groups;
  });

  // hasModelDrill: an option worth a 3rd (model) level. True when it already
  // ships >1 static model, OR a live loader is wired — in that case we drill
  // in and fetch the vendor list on demand, even if the option shipped with no
  // (or one) static model. Lets a provider expose its full live model list
  // from the picker without prefetching every provider up front.
  function hasModelDrill(o: ComposerSelectOption): boolean {
    if (o.models && o.models.length > 1) return true;
    return !!provider?.loadModels;
  }

  // Entering the provider view from the root menu / chip. If a provider is
  // already selected and can drill into models, jump straight to its model
  // list (fetching live models on the way) — no bouncing back through the
  // whole type list. And when the selection is a live-set model, drill ONE
  // level further into that set's expansion (level 4), so clicking the
  // already-selected provider lands right on the chosen model's list instead
  // of stopping at the set row (the "click selected provider doesn't go all the
  // way to the picked model list" bug).
  function enterProviderView() {
    typeDrillKey = "";
    modelDrillOpt = null;
    const { key, modelID } = splitModelPin(provider?.value ?? "");
    const cur = provider?.options.find((o) => o.value === key);
    if (cur && hasModelDrill(cur)) {
      plusView = "provider";
      void openModelDrillTo(cur, liveSetEntryOf(modelID));
      return;
    }
    plusView = "provider";
  }

  // liveSetEntryOf pulls the set-entry id out of a pinned model id: a live-set
  // pick is encoded "<entryID>@<vendorID>" (or bare "<entryID>" for the set's
  // default). Returns "" for a plain model id (no "@", not a set).
  function liveSetEntryOf(modelID: string): string {
    if (modelID === "") return "";
    const { path, grouped } = decodePin(modelID);
    return grouped ? encodePath(path) : modelID;
  }

  // openModelDrillTo opens the provider's model list (level 3) and, if the
  // given entry id resolves to a live-set row once the list is loaded, drills
  // straight into that set (level 4). entryHint "" = stop at level 3.
  async function openModelDrillTo(o: ComposerSelectOption, entryHint: string) {
    openModelDrill(o);
    if (entryHint === "") return;
    await loadModelsFor(o);
    // Walk the pinned path one level at a time (wick: one set; omp/opencode:
    // provider, then account), stopping where a level no longer has it.
    for (const seg of decodePath(entryHint)) {
      const set = drillBaseModels.find((m) => m.id === seg && isLiveSet(m));
      if (!set) break;
      setStack = [...setStack, set];
      await loadSetModels(setStack.map((x) => x.id));
    }
  }

  // Selecting a provider TYPE at level 1: if it collapses to a single flat
  // choice, apply it directly; otherwise drill into level 2 (instances) or
  // level 3 (models). Keeps every level that has only one option invisible.
  function pickType(g: { type: string; opts: ComposerSelectOption[] }) {
    if (g.opts.length === 1) {
      const only = g.opts[0];
      if (hasModelDrill(only)) { openModelDrill(only); return; }
      provider?.onChange(only.value);
      plusView = "root"; plusOpen = false;
      return;
    }
    typeDrillKey = g.type;
  }

  // Selecting an INSTANCE at level 2: drill to models if it has them, else
  // apply directly.
  function pickInstance(o: ComposerSelectOption) {
    if (hasModelDrill(o)) { openModelDrill(o); return; }
    provider?.onChange(o.value);
    typeDrillKey = ""; plusView = "root"; plusOpen = false;
  }
  // Splits a selector value into its option key and an optional pinned
  // model id — "wick/wick::m_abc123" (3rd-level model pick) vs a plain
  // "type/name" (no model pin, or a provider without a models list).
  function splitModelPin(value: string): { key: string; modelID: string } {
    const i = value.indexOf("::");
    return i < 0 ? { key: value, modelID: "" } : { key: value.slice(0, i), modelID: value.slice(i + 2) };
  }
  function selLabel(s: ComposerSelect | undefined): string {
    if (!s) return "";
    const { key, modelID } = splitModelPin(s.value);
    const opt = s.options.find((o) => o.value === key);
    if (!opt) return "";
    if (!modelID) return opt.label;
    const model = opt.models?.find((m) => m.id === modelID);
    return model ? `${opt.label} · ${model.label}` : opt.label;
  }
  // Badge of the currently-selected option (e.g. "AI Router"), or "".
  function selBadge(s: ComposerSelect | undefined): string {
    if (!s) return "";
    const { key } = splitModelPin(s.value);
    return s.options.find((o) => o.value === key)?.badge ?? "";
  }
  // A selector is "active" when it has a real value (not the default/empty one).
  function isActive(s: ComposerSelect | undefined): boolean {
    return !!s && !!s.value;
  }

  // The `/` toolbar button: same command menu as typing `/`. Prefix a `/` at the
  // start (if missing) and open the menu.
  function openSlashMenu() {
    if (!text.startsWith("/")) text = "/" + text;
    queueMicrotask(() => {
      textareaEl?.focus();
      textareaEl?.setSelectionRange(1, 1);
      refreshMenu();
    });
  }

  function handleFileChange(e: Event) {
    const input = e.currentTarget as HTMLInputElement;
    if (!input.files) return;
    files = [...files, ...Array.from(input.files)];
    input.value = "";
  }

  function removeFile(index: number) {
    files = files.filter((_, i) => i !== index);
  }

  function handleDrop(e: DragEvent) {
    e.preventDefault();
    if (!e.dataTransfer) return;
    const dropped = Array.from(e.dataTransfer.files);
    if (dropped.length > 0) files = [...files, ...dropped];
  }

  function handlePaste(e: ClipboardEvent) {
    if (!e.clipboardData) return;
    const pasted = Array.from(e.clipboardData.items)
      .filter((item) => item.kind === "file")
      .map((item) => item.getAsFile())
      .filter((f): f is File => f !== null);
    if (pasted.length > 0) files = [...files, ...pasted];
  }
</script>

{#snippet provIcon(value: string, cls: string)}
  <ProviderIcon {value} class={cls} />
{/snippet}

<!-- The click handler is a mouse-only convenience (click empty space →
     focus the textarea); keyboard users tab straight into the textarea, so
     no keyboard equivalent is needed. Drag handlers power file drops. -->
<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<!-- svelte-ignore a11y_click_events_have_key_events -->
<div
  bind:this={rootEl}
  role="region"
  aria-label="Message composer"
  class="relative"
  data-composer-drop
  ondragover={(e) => e.preventDefault()}
  ondrop={handleDrop}
  onclick={(e) => {
    const t = e.target as HTMLElement;
    if (t.tagName !== "BUTTON" && t.tagName !== "INPUT" && t.tagName !== "TEXTAREA" && t.tagName !== "SELECT" && !t.closest("button") && !t.closest("input") && !t.closest("select")) {
      focusTextarea();
    }
  }}
>
  {#if menuOpen}
    <!-- Popup sits OUTSIDE the overflow-hidden box (as a sibling here) so it
         isn't clipped when it renders above the composer. -->
    <div bind:this={menuEl} class="absolute left-0 right-0 z-20 rounded-xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-800 shadow-lg overflow-hidden {menuPlacement === 'top' ? 'bottom-full mb-2' : 'top-full mt-2'}">
      <div class="flex items-center gap-2 border-b border-white-300 dark:border-navy-600 px-3 py-2">
        <span class="text-xs font-mono text-black-500 dark:text-black-600">{menuKind}</span>
        <input
          bind:this={searchInputEl}
          bind:value={menuQuery}
          onkeydown={handleMenuKeys}
          type="text"
          class="w-full bg-transparent text-sm text-black-900 dark:text-white-100 placeholder:text-black-600 dark:placeholder:text-black-700 outline-none"
          placeholder={menuKind === "@" ? (mentionAgents.length > 0 ? "Search agents and files…" : "Search files… (space-separate terms)") : "Search commands…"}
          aria-label={menuKind === "@" ? "Search files" : "Search commands"}
        />
      </div>
      {#if filtered.length > 0}
        <div bind:this={listEl} class="max-h-64 overflow-y-auto" role="listbox" aria-label={menuKind === "@" ? "File mentions" : "Commands"}>
          <!-- Keyed on `key` first: `value` is the inserted text and is not
               unique across skills (see ComposerCommand.key). A duplicate key
               aborts the whole each block, which is how one clashing skill
               name emptied the entire menu. -->
          {#each filtered as item, i (item.key ?? item.value)}
            {#if item.category && item.category !== filtered[i - 1]?.category}
              <div class="px-3 pt-2 pb-1 text-[10px] font-semibold uppercase tracking-wide text-black-500 dark:text-black-600">{item.category}</div>
            {/if}
            <button
              type="button"
              role="option"
              aria-selected={i === menuIndex}
              aria-disabled={item.disabled ? "true" : undefined}
              class="flex w-full items-center justify-between gap-3 px-3 py-1.5 text-left text-xs transition-colors
                {item.disabled ? 'cursor-not-allowed opacity-50' : ''}
                {i === menuIndex
                  ? 'bg-green-500/10 text-slate-800 dark:text-white-100'
                  : 'text-black-800 dark:text-white-200 hover:bg-white-200 dark:hover:bg-navy-700'}"
              onmousedown={(e) => { e.preventDefault(); selectItem(item); }}
              onmouseenter={() => (menuIndex = i)}
            >
              <!-- `/` command menu: fixed-width name column so every hint lines
                   up in a straight second column (esp. skills). `@` file mentions
                   have no hint — let the filename use the full row instead. -->
              {#if item.avatar}
                <!-- Team row: avatar + name, the @handle and tagline as the hint. -->
                <span class="flex min-w-0 shrink-0 items-center gap-2" data-testid="mention-team-row">
                  {#if mentionAvatar}{@render mentionAvatar(item.avatar)}{/if}
                  <span class="truncate font-medium">{item.label}</span>
                </span>
              {:else}
                <span class="truncate font-mono {menuKind === '/' ? 'w-36 sm:w-44 shrink-0' : ''}">{item.label}</span>
              {/if}
              {#if item.hint}
                <span class="min-w-0 flex-1 truncate text-[10px] text-black-500 dark:text-black-600">{item.hint}</span>
              {/if}
            </button>
          {/each}
        </div>
      {:else}
        <div class="px-3 py-2 text-xs text-black-500 dark:text-black-600">No matches</div>
      {/if}
    </div>
  {/if}

  <!-- Bordered box; overflow-hidden clips the toolbar's tint to the rounded corners. -->
  <div class="flex flex-col rounded-2xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 shadow-sm">
  {#if files.length > 0}
    <div class="flex flex-wrap gap-1.5 px-3 pt-3">
      {#each files as file, i}
        <span class="inline-flex items-center gap-1 rounded-lg border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-800 px-2 py-1 text-xs text-black-900 dark:text-white-100">
          <span class="truncate max-w-[160px]">{file.name}</span>
          {#if isImage(file)}
            <button
              type="button"
              aria-label={`Edit ${file.name}`}
              title="Edit image"
              class="shrink-0 text-black-500 hover:text-green-600 dark:text-black-600 dark:hover:text-green-400"
              onclick={() => editImageAt(i)}
            >
              <svg viewBox="0 0 16 16" class="h-3.5 w-3.5" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
                <path d="M11.5 2.5l2 2L6 12l-2.5.5L4 10l7.5-7.5z" stroke-linecap="round" stroke-linejoin="round"></path>
              </svg>
            </button>
          {/if}
          <button
            type="button"
            aria-label={`Remove ${file.name}`}
            class="shrink-0 text-black-500 hover:text-black-900 dark:text-black-600 dark:hover:text-white-100"
            onclick={() => removeFile(i)}
          >×</button>
        </span>
      {/each}
    </div>
  {/if}

  <textarea
    class="no-scrollbar block w-full resize-none border-0 bg-transparent px-4 pb-2 pt-3.5 text-sm text-black-900 dark:text-white-100 placeholder-black-600 dark:placeholder-black-700 focus:outline-none focus:ring-0 leading-relaxed"
    style="overflow-y: auto; height: {minHeightPx}px;"
    rows={minRows}
    {placeholder}
    disabled={readOnly}
    bind:this={textareaEl}
    bind:value={text}
    onkeydown={handleKeyDown}
    onpaste={handlePaste}
    oninput={handleInput}
    onclick={refreshMenu}
  ></textarea>

  <input
    bind:this={fileInputEl}
    type="file"
    multiple
    class="hidden"
    onchange={handleFileChange}
    aria-label="File attachment picker"
  />

  <!-- Toolbar: everything lives in the + menu (attach, context, commands,
       provider/project/preset) except the + button and the notification bell.
       Right side is just the send button. -->
  <div bind:this={plusEl} inert={readOnly} data-testid="composer-toolbar" class="relative flex items-center gap-2 rounded-b-2xl border-t border-white-300 dark:border-navy-600 bg-white-200/60 dark:bg-navy-800/40 px-3 py-2 {readOnly ? 'opacity-60' : ''}">
    <!-- + hub menu -->
    <div class="shrink-0">
      <button
        type="button"
        aria-label="Add"
        title="Attach, context, commands, provider/project/preset"
        data-plus-trigger
        onclick={togglePlus}
        class="inline-flex items-center justify-center h-8 w-8 rounded-lg border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 text-black-700 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-600 transition-colors"
      >
        <svg viewBox="0 0 16 16" class="h-4 w-4" fill="none" stroke="currentColor" stroke-width="1.75"><path d="M8 3v10M3 8h10" stroke-linecap="round"/></svg>
      </button>
      {#if plusOpen}
        <!-- Anchored to whichever control opened it: left for the + button,
             right for the provider/project chips (they sit on the right).
             onkeydown drives ↑/↓/Enter row navigation for every view. -->
        <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
        <!-- In the model drill the inner list owns the scroll (fixed header +
             scrolling rows), so the outer must NOT also scroll — otherwise you
             get two nested scrollbars. Other views scroll on the outer box. -->
        <div bind:this={plusMenuEl} role="menu" tabindex="-1" onkeydown={handlePlusKeys} class="absolute {plusAnchor === 'right' ? 'right-2' : 'left-2'} z-30 w-[min(20rem,calc(100%-1rem))] max-h-80 {modelDrillOpt ? 'overflow-hidden flex flex-col' : 'overflow-y-auto'} rounded-xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-800 shadow-lg py-1 {menuPlacement === 'top' ? 'bottom-full mb-2' : 'top-full mt-2'}">
          {#if plusView === "root"}
            <button
              type="button"
              onclick={() => { plusOpen = false; fileInputEl?.click(); }}
              class="flex w-full items-center gap-2.5 px-3 py-2 text-left text-sm text-slate-800 dark:text-white-100 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
            >
              <svg viewBox="0 0 24 24" class="h-4 w-4 shrink-0 text-black-800 dark:text-black-600" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m21.44 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 7.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg>
              Attach file or photo
            </button>
            {#if canScreenshot}
              <button
                type="button"
                onclick={takeScreenshot}
                class="flex w-full items-center gap-2.5 px-3 py-2 text-left text-sm text-slate-800 dark:text-white-100 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
              >
                <svg viewBox="0 0 24 24" class="h-4 w-4 shrink-0 text-black-800 dark:text-black-600" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="5" width="18" height="14" rx="2"/><circle cx="12" cy="12" r="3"/><path d="M8 5l1.5-2h5L16 5"/></svg>
                Take screenshot
              </button>
            {/if}
            {#if hasMentionSource}
              <button
                type="button"
                onclick={addMention}
                class="flex w-full items-center gap-2.5 px-3 py-2 text-left text-sm text-slate-800 dark:text-white-100 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
              >
                <svg viewBox="0 0 16 16" class="h-4 w-4 shrink-0 text-black-800 dark:text-black-600" fill="none" stroke="currentColor" stroke-width="1.5"><circle cx="8" cy="8" r="3"/><path d="M11 8v1.5a2 2 0 0 0 4 0V8a7 7 0 1 0-2.8 5.6" stroke-linecap="round"/></svg>
                Add context (@)
              </button>
            {/if}
            {#if commands.length > 0}
              <button
                type="button"
                onclick={() => { plusOpen = false; openSlashMenu(); }}
                class="flex w-full items-center gap-2.5 px-3 py-2 text-left text-sm text-slate-800 dark:text-white-100 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
              >
                <span class="inline-flex h-4 w-4 shrink-0 items-center justify-center font-mono text-black-800 dark:text-black-600">/</span>
                Commands
              </button>
            {/if}

            {#if project || provider || preset}
              <div class="my-1 border-t border-white-300 dark:border-navy-600"></div>
            {/if}
            {#each [{ key: "project", sel: project, label: "Project" }, { key: "provider", sel: provider, label: "Provider" }, { key: "preset", sel: preset, label: "Preset" }] as row (row.key)}
              {#if row.sel}
                {@const iconCls = `h-4 w-4 shrink-0 ${isActive(row.sel) ? "text-green-600 dark:text-green-400" : "text-black-800 dark:text-black-600"}`}
                <button
                  type="button"
                  onclick={() => { if (row.key === "provider") enterProviderView(); else plusView = row.key as PlusView; }}
                  class="flex w-full items-center justify-between gap-3 px-3 py-2 text-left text-sm text-slate-800 dark:text-white-100 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
                >
                  <span class="flex items-center gap-2 min-w-0">
                    {#if row.key === "project"}
                      <svg viewBox="0 0 16 16" class={iconCls} fill="none" stroke="currentColor" stroke-width="1.5"><path d="M2 4a1 1 0 011-1h3l1.5 1.5H13a1 1 0 011 1V12a1 1 0 01-1 1H3a1 1 0 01-1-1V4z" stroke-linejoin="round"/></svg>
                    {:else if row.key === "provider"}
                      {@render provIcon(row.sel.value, iconCls)}
                    {:else}
                      <svg viewBox="0 0 16 16" class={iconCls} fill="none" stroke="currentColor" stroke-width="1.5"><path d="M2 5h6M11 5h3M2 11h3M8 11h6" stroke-linecap="round"/><circle cx="9.5" cy="5" r="1.5"/><circle cx="6.5" cy="11" r="1.5"/></svg>
                    {/if}
                    <span class="text-black-800 dark:text-black-600">{row.label}</span>
                    <span class="truncate {isActive(row.sel) ? '' : 'text-black-800 dark:text-black-600'}">{selLabel(row.sel) || "—"}</span>
                  </span>
                  <svg viewBox="0 0 16 16" class="h-3.5 w-3.5 shrink-0 text-black-700 dark:text-black-600" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M6 4l4 4-4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
                </button>
              {/if}
            {/each}
          {:else if modelDrillOpt}
            {@const drill = modelDrillOpt}
            {@const inSet = setDrill}
            {@const loading = inSet ? modelLoading.has(setCacheKey(drill.value, setPath)) : modelLoading.has(drill.value)}
            {@const showDefaultRow = !inSet && !modelDrillSearch.trim()}
            <!-- Header: back + breadcrumb trail + inline search. The trail shows
                 how deep the drill is — "wick › <set>" — with each crumb
                 clickable to jump back to that level. The search lives here
                 (always visible, auto-focused) so drilling in lands straight on
                 a typeable field. Back returns one level: from a live-set (lvl 4)
                 to the model list, else to the provider list. -->
            <div class="shrink-0 flex items-center gap-2 px-2 py-2 border-b border-white-300 dark:border-navy-600">
              <button
                type="button"
                onclick={inSet ? closeSetDrill : closeModelDrill}
                aria-label={inSet ? "Back to models" : "Back to providers"}
                class="shrink-0 rounded-md p-1 text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
              >
                <svg viewBox="0 0 16 16" class="h-4 w-4" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M10 4L6 8l4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
              </button>
              {@render provIcon(drill.value, "h-4 w-4 shrink-0")}
              <!-- Breadcrumb: provider crumb (→ model list) then, inside a set,
                   the set crumb. Only shown when there's depth to show; kept
                   compact so the search field still gets the room. -->
              <div class="flex items-center gap-1 shrink-0 max-w-[45%] text-xs font-medium">
                <button
                  type="button"
                  onclick={inSet ? () => { setStack = []; modelDrillSearch = ""; } : undefined}
                  class="truncate {inSet ? 'text-black-800 dark:text-black-600 hover:text-black-900 dark:hover:text-white-100' : 'text-black-900 dark:text-white-100 cursor-default'}"
                  title={drill.label}
                >{drill.label}</button>
                {#each setStack as crumb, ci (ci)}
                  {@const last = ci === setStack.length - 1}
                  <svg viewBox="0 0 16 16" class="h-3 w-3 shrink-0 text-black-700 dark:text-black-600" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M6 4l4 4-4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
                  <button
                    type="button"
                    onclick={last ? undefined : () => { setStack = setStack.slice(0, ci + 1); modelDrillSearch = ""; }}
                    class="truncate {last ? 'text-black-900 dark:text-white-100 cursor-default' : 'text-black-800 dark:text-black-600 hover:text-black-900 dark:hover:text-white-100'}"
                    title={crumb.label}
                  >{crumb.label}</button>
                {/each}
              </div>
              <span class="shrink-0 text-black-400 dark:text-navy-500">·</span>
              <input
                type="text"
                bind:this={modelDrillSearchEl}
                bind:value={modelDrillSearch}
                onkeydown={handlePlusKeys}
                placeholder={inSet ? `Search ${inSet.label}…` : `Search ${drill.label} models…`}
                class="min-w-0 flex-1 bg-transparent text-sm text-black-900 dark:text-white-100 placeholder:text-black-700 outline-none"
              />
              <!-- Usage at a glance for a single-instance type: it skips the
                   instance list (where multi-instance types show it), so the
                   drill header carries it instead. -->
              {#if provider?.usageBase !== undefined && soleInstance(drill)}
                <UsageMiniRings glance={$usageStore[splitModelPin(drill.value).key]?.glance} />
              {/if}
              {#if loading}
                <svg class="shrink-0 h-3.5 w-3.5 animate-spin text-black-600" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 3a9 9 0 1 0 9 9" stroke-linecap="round"/></svg>
              {:else if provider?.loadModels}
                <!-- Reload: drop this list's cache and re-fetch (vendor list may
                     have changed since it was first loaded). -->
                <button type="button" onclick={reloadDrill} aria-label="Refresh models" title="Refresh models" class="shrink-0 rounded-md p-1 text-black-700 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors">
                  <svg viewBox="0 0 24 24" class="h-3.5 w-3.5" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/></svg>
                </button>
              {/if}
            </div>
            <div class="flex-1 min-h-0 overflow-y-auto py-1">
              <!-- "Use default" pins the provider without a specific model, so
                   a drilled-in provider is still selectable on its own. Hidden
                   inside a live-set (level 4). -->
              {#if showDefaultRow}
                {@const isDefaultSel = provider?.value === drill.value}
                {@const hi = plusIndex === 0}
                <button
                  type="button"
                  use:scrollIfActive={hi}
                  onmouseenter={() => (plusIndex = 0)}
                  onclick={() => { provider?.onChange(drill.value); closeModelDrill(); plusView = "root"; plusOpen = false; }}
                  class="flex w-full items-center justify-between gap-3 px-3 py-1.5 text-left text-sm transition-colors {hi ? 'bg-green-500/10 text-slate-800 dark:text-white-100' : isDefaultSel ? 'bg-green-500/5 text-slate-800 dark:text-white-100' : 'text-black-800 dark:text-white-200 hover:bg-white-200 dark:hover:bg-navy-700'}"
                >
                  <span class="truncate">Use {drill.label} <span class="text-black-700 dark:text-black-600">(default model)</span></span>
                  {#if isDefaultSel}<span class="shrink-0 text-green-600 dark:text-green-400">✓</span>{/if}
                </button>
                <div class="mx-3 my-1 border-t border-white-300 dark:border-navy-600"></div>
              {/if}
              {#each drillModels as m, mi (m.id)}
                {@const live = isLiveSet(m)}
                {@const pinnedValue = `${drill.value}::${encodePin(setPath, m.id)}`}
                {@const isSel = !live && (provider?.value === pinnedValue || (provider?.value === drill.value && m.default))}
                {@const rowIdx = (showDefaultRow ? 1 : 0) + mi}
                {@const hi = plusIndex === rowIdx}
                <button
                  type="button"
                  use:scrollIfActive={hi}
                  onmouseenter={() => (plusIndex = rowIdx)}
                  onclick={() => { if (live) openSetDrill(m); else selectModel(drill, m.id); }}
                  class="flex w-full items-start justify-between gap-3 px-3 py-1.5 text-left transition-colors {hi ? 'bg-green-500/10 text-slate-800 dark:text-white-100' : isSel ? 'bg-green-500/5 text-slate-800 dark:text-white-100' : 'text-black-800 dark:text-white-200 hover:bg-white-200 dark:hover:bg-navy-700'}"
                >
                  <span class="flex flex-col min-w-0">
                    <span class="flex items-center gap-2 text-sm">
                      <span class="truncate">{m.label}</span>
                      {#if m.default}<span class="shrink-0 rounded-full bg-green-500/10 px-1.5 py-0.5 text-[10px] font-medium text-green-600 dark:text-green-400">default</span>{/if}
                      {#if live && !inSet}<span class="shrink-0 rounded-full bg-green-500/10 px-1.5 py-0.5 text-[10px] font-medium text-green-600 dark:text-green-400">live set</span>{/if}
                    </span>
                    {#if m.desc}<span class="text-[11px] text-black-700 dark:text-black-600 leading-snug">{m.desc}</span>{/if}
                    <!-- Capability chips (vendor-declared) — gated on the
                         provider's global toggle; ⓘ opens the detail modal. -->
                    {#if provider?.showCapabilities !== false}
                      <CapabilityChips caps={m.caps} mode={provider?.capabilityMode ?? "list"} onInfo={() => (capsModalFor = m)} />
                    {/if}
                  </span>
                  {#if live}
                    <svg viewBox="0 0 16 16" class="h-3.5 w-3.5 shrink-0 mt-0.5 text-black-700 dark:text-black-600" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M6 4l4 4-4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
                  {:else if isSel}<span class="shrink-0 mt-0.5 text-green-600 dark:text-green-400">✓</span>{/if}
                </button>
              {:else}
                <div class="px-3 py-3 text-xs text-black-700 dark:text-black-600">
                  {#if loading}Loading models…{:else if modelDrillSearch.trim()}No models match “{modelDrillSearch}”.{:else}No extra models — use the default above.{/if}
                </div>
              {/each}
            </div>
            {@const drillMeta = levelMeta(inSet ? setCacheKey(drill.value, setPath) : drill.value, drill, !!inSet)}
            {#if drillMeta}
              <div class="flex items-center justify-between gap-2 border-t border-white-300 dark:border-navy-600 px-3 py-1.5 text-[11px] text-black-700 dark:text-black-600" data-testid="composer-models-updated">
                <span>{describeModelListMeta(drillMeta)}</span>
                {#if drillMeta.canRefresh}
                  <button type="button" disabled={loading} onclick={reloadDrill} class="text-green-600 dark:text-green-400 hover:underline disabled:opacity-50" data-testid="composer-models-refresh">{loading ? "Refreshing…" : "Refresh"}</button>
                {/if}
              </div>
            {/if}
          {:else if typeDrillKey && provider}
            {@const group = providerGroups.find((g) => g.type === typeDrillKey)}
            <button
              type="button"
              onclick={closeTypeDrill}
              class="flex w-full items-center gap-2 px-3 py-2 text-left text-xs font-semibold text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
            >
              <svg viewBox="0 0 16 16" class="h-3.5 w-3.5" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M10 4L6 8l4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
              {@render provIcon(typeDrillKey, "h-4 w-4")}
              {typeDrillKey}
            </button>
            <div class="border-t border-white-300 dark:border-navy-600"></div>
            {#each group?.opts ?? [] as opt, oi (opt.value)}
              {@const isSel = splitModelPin(provider.value).key === opt.value}
              {@const hi = plusIndex === oi}
              <button
                type="button"
                use:scrollIfActive={hi}
                onmouseenter={() => (plusIndex = oi)}
                onclick={() => pickInstance(opt)}
                class="flex w-full items-center justify-between gap-3 px-3 py-1.5 text-left text-sm transition-colors {hi ? 'bg-green-500/10 text-slate-800 dark:text-white-100' : isSel ? 'bg-green-500/5 text-slate-800 dark:text-white-100' : 'text-black-800 dark:text-white-200 hover:bg-white-200 dark:hover:bg-navy-700'}"
              >
                <span class="flex items-center gap-2 min-w-0">
                  <span class="truncate">{opt.label}</span>
                  {#if opt.badge}<span class="shrink-0 rounded-full bg-green-500/10 px-1.5 py-0.5 text-[10px] font-medium text-green-600 dark:text-green-400">{opt.badge}</span>{/if}
                </span>
                {#if provider.usageBase !== undefined}
                  <UsageMiniRings glance={$usageStore[splitModelPin(opt.value).key]?.glance} />
                {/if}
                {#if hasModelDrill(opt)}
                  <svg viewBox="0 0 16 16" class="h-3.5 w-3.5 shrink-0 text-black-700 dark:text-black-600" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M6 4l4 4-4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
                {:else if isSel}
                  <span class="shrink-0 text-green-600 dark:text-green-400">✓</span>
                {/if}
              </button>
            {/each}
          {:else if plusView === "provider" && provider}
            {@const selKey = splitModelPin(provider.value).key}
            <button
              type="button"
              onclick={() => (plusView = "root")}
              class="flex w-full items-center gap-2 px-3 py-2 text-left text-xs font-semibold text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
            >
              <svg viewBox="0 0 16 16" class="h-3.5 w-3.5" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M10 4L6 8l4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
              {@render provIcon(provider.value, "h-4 w-4")}
              Provider
            </button>
            <div class="border-t border-white-300 dark:border-navy-600"></div>
            {#each providerGroups as g, gi (g.type)}
              {@const single = g.opts.length === 1 ? g.opts[0] : null}
              {@const nested = g.opts.length > 1 || (single ? hasModelDrill(single) : false)}
              {@const isSel = rawType(provider.value) === g.type}
              {@const hi = plusIndex === gi}
              <button
                type="button"
                use:scrollIfActive={hi}
                onmouseenter={() => (plusIndex = gi)}
                onclick={() => pickType(g)}
                class="flex w-full items-center justify-between gap-3 px-3 py-1.5 text-left text-sm transition-colors {hi ? 'bg-green-500/10 text-slate-800 dark:text-white-100' : isSel ? 'bg-green-500/5 text-slate-800 dark:text-white-100' : 'text-black-800 dark:text-white-200 hover:bg-white-200 dark:hover:bg-navy-700'}"
              >
                <span class="flex items-center gap-2 min-w-0">
                  {@render provIcon(g.type, "h-4 w-4 shrink-0")}
                  <span class="truncate">{single ? single.label : g.type}</span>
                  {#if single?.badge}<span class="shrink-0 rounded-full bg-green-500/10 px-1.5 py-0.5 text-[10px] font-medium text-green-600 dark:text-green-400">{single.badge}</span>{/if}
                </span>
                {#if single && provider.usageBase !== undefined}
                  <UsageMiniRings glance={$usageStore[splitModelPin(single.value).key]?.glance} />
                {/if}
                {#if nested}
                  <svg viewBox="0 0 16 16" class="h-3.5 w-3.5 shrink-0 text-black-700 dark:text-black-600" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M6 4l4 4-4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
                {:else if single && single.value === selKey}
                  <span class="shrink-0 text-green-600 dark:text-green-400">✓</span>
                {/if}
              </button>
            {/each}
          {:else if plusSelect}
            {@const sel = plusSelect}
            <button
              type="button"
              onclick={() => (plusView = "root")}
              class="flex w-full items-center gap-2 px-3 py-2 text-left text-xs font-semibold text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-700 transition-colors"
            >
              <svg viewBox="0 0 16 16" class="h-3.5 w-3.5" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M10 4L6 8l4 4" stroke-linecap="round" stroke-linejoin="round"/></svg>
              {#if plusView === "project"}
                <svg viewBox="0 0 16 16" class="h-4 w-4" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M2 4a1 1 0 011-1h3l1.5 1.5H13a1 1 0 011 1V12a1 1 0 01-1 1H3a1 1 0 01-1-1V4z" stroke-linejoin="round"/></svg>
              {:else}
                <svg viewBox="0 0 16 16" class="h-4 w-4" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M2 5h6M11 5h3M2 11h3M8 11h6" stroke-linecap="round"/><circle cx="9.5" cy="5" r="1.5"/><circle cx="6.5" cy="11" r="1.5"/></svg>
              {/if}
              {plusView === "project" ? "Project" : "Preset"}
            </button>
            <div class="border-t border-white-300 dark:border-navy-600"></div>
            {#each sel.options as opt, si (opt.value)}
              {@const hi = plusIndex === si}
              <button
                type="button"
                onmouseenter={() => (plusIndex = si)}
                onclick={() => { sel.onChange(opt.value); plusView = "root"; plusOpen = false; }}
                class="flex w-full items-center justify-between gap-3 px-3 py-1.5 text-left text-sm transition-colors {hi ? 'bg-green-500/10 text-slate-800 dark:text-white-100' : opt.value === sel.value ? 'bg-green-500/5 text-slate-800 dark:text-white-100' : 'text-black-800 dark:text-white-200 hover:bg-white-200 dark:hover:bg-navy-700'}"
              >
                <span class="flex items-center gap-2 min-w-0">
                  <span class="truncate">{opt.label}</span>
                  {#if opt.badge}<span class="shrink-0 rounded-full bg-green-500/10 px-1.5 py-0.5 text-[10px] font-medium text-green-600 dark:text-green-400">{opt.badge}</span>{/if}
                </span>
                {#if opt.value === sel.value}
                  <span class="shrink-0 text-green-600 dark:text-green-400">✓</span>
                {/if}
              </button>
            {/each}
          {/if}
        </div>
      {/if}
    </div>

    <!-- notification bell (standalone icon) -->
    {#if notifyKey}
      <button
        type="button"
        aria-label="Notifications"
        title={bellDenied ? "Notifications blocked" : notifyOn ? "Mute notifications" : "Enable notifications"}
        onclick={handleBellClick}
        class="relative inline-flex items-center justify-center h-8 w-8 shrink-0 rounded-lg border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-700 text-black-700 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-600 transition-colors"
      >
        <svg viewBox="0 0 16 16" class="h-4 w-4" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
          <path d="M8 2.25c-2.07 0-3.75 1.68-3.75 3.75v2.25L3 9.75v.75h10v-0.75L11.75 8.25V6c0-2.07-1.68-3.75-3.75-3.75z" stroke-linejoin="round"></path>
          <path d="M6.5 12a1.5 1.5 0 0 0 3 0" stroke-linecap="round"></path>
          {#if bellDenied}<path d="M3 3l10 10" stroke-linecap="round"></path>{/if}
        </svg>
        {#if notifyOn && !bellDenied}
          <span class="absolute -top-0.5 -right-0.5 h-2 w-2 rounded-full bg-green-500 ring-2 ring-white-100 dark:ring-navy-700" aria-hidden="true"></span>
        {/if}
      </button>
    {/if}

    <!-- active project chip (icon only) — shows ONLY when a project is set. -->
    {#if project && project.value}
      <button
        type="button"
        aria-label="Project"
        title={(selLabel(project) || "Project").replace(/^📁\s*/, "")}
        data-plus-trigger
        onclick={openProjectPicker}
        class="inline-flex items-center justify-center h-8 w-8 shrink-0 rounded-lg border border-green-500/40 bg-green-500/10 text-green-600 dark:text-green-400 hover:bg-green-500/20 transition-colors"
      >
        <svg viewBox="0 0 16 16" class="h-5 w-5" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M2 4a1 1 0 011-1h3l1.5 1.5H13a1 1 0 011 1V12a1 1 0 01-1 1H3a1 1 0 01-1-1V4z" stroke-linejoin="round"/></svg>
      </button>
    {/if}

    {#if toolbarExtra}{@render toolbarExtra()}{/if}

    <!-- right: context ring + provider chip (Claude-style) + send -->
    <div class="ml-auto flex items-center gap-2 min-w-0">
      {#if effort && (effort.options.length > 1 || effort.disabledReason)}<EffortPicker config={effort}/>{/if}
      {#if caption}
        <span data-testid="composer-caption" title={caption} class="min-w-0 truncate text-[11px] text-black-600 dark:text-black-700" style="max-width: 14rem">{caption}</span>
      {/if}
      {#if contextMeter || limitMeter?.glance?.supported}
        <!-- One shield for everything this session spends: the context
             window ring and the account's 5h / 7d limit rings with ✦N
             saved resets. Each ring is a gauge first (how full), the
             exact figure is one click away; the shield takes the colour
             of whichever is closest to running out. -->
        <span
          data-testid="composer-meters"
          class="inline-flex items-center h-8 shrink-0 rounded-lg border px-0.5 gap-0.5 transition-colors {meterTone().btn} {limitMeter?.alert ? 'animate-pulse' : ''}"
        >
          {#if contextMeter}
            <button
              type="button"
              aria-label="Context window"
              data-testid="composer-context-meter"
              title={contextMeter.title ?? "Context window"}
              onclick={contextMeter.onClick}
              class="relative inline-flex items-center justify-center h-7 shrink-0 rounded-md {contextMeter.window > 0 ? 'w-7' : 'px-1.5'} {contextMeter.pct >= 90 ? 'text-neg-400' : contextMeter.pct >= 75 ? 'text-cau-400' : 'text-green-500'}"
            >
              {#if contextMeter.window > 0}
                <svg viewBox="0 0 26 26" class="absolute inset-0 -rotate-90" style="width:26px;height:26px;margin:auto" aria-hidden="true">
                  <circle cx="13" cy="13" r="11" fill="none" stroke="currentColor" stroke-width="2.5" class="opacity-25" />
                  <circle
                    cx="13" cy="13" r="11" fill="none" stroke="currentColor" stroke-width="2.5"
                    stroke-linecap="round"
                    stroke-dasharray="{(Math.max(0, Math.min(100, contextMeter.pct)) / 100) * 69.12} 69.12"
                    style="transition: stroke-dasharray 0.6s ease"
                  />
                </svg>
                <span class="relative font-bold leading-none tabular-nums" style="font-size:8px">{Math.round(contextMeter.pct)}%</span>
              {:else}
                <span class="text-xs font-medium tabular-nums">{ctxShort(contextMeter.used)}</span>
              {/if}
            </button>
          {/if}
          {#if limitMeter?.glance?.supported}
            {#if contextMeter}<span class="h-4 w-px bg-current opacity-25" aria-hidden="true"></span>{/if}
            <span
              role="group"
              aria-label={limitMeter.title ?? "Usage limits"}
              data-testid="composer-limit-meter"
              class="inline-flex items-center h-7 shrink-0 px-0.5"
            >
              <UsageMiniRings glance={limitMeter.glance} size={26} onPick={limitMeter.onClick} />
            </span>
          {/if}
        </span>
      {/if}
      {#if provider}
        <button
          type="button"
          aria-label="Provider"
          title={selBadge(provider) ? `${selLabel(provider) || "Provider"} · via ${selBadge(provider)}` : selLabel(provider) || "Provider"}
          data-plus-trigger
          onclick={openProviderPicker}
          class="relative inline-flex items-center justify-center h-8 w-8 shrink-0 rounded-lg border border-green-500/40 bg-green-500/10 text-green-600 dark:text-green-400 hover:bg-green-500/20 transition-colors"
        >
          {@render provIcon(provider.value, "h-5 w-5")}
          {#if selBadge(provider)}<span class="absolute -top-0.5 -right-0.5 h-2 w-2 rounded-full bg-green-500 ring-2 ring-white-100 dark:ring-navy-700" aria-hidden="true"></span>{/if}
        </button>
      {:else if providerChip}
        <button
          type="button"
          aria-label="Provider"
          title={providerChip.title}
          onclick={providerChip.onClick}
          class="inline-flex items-center justify-center h-8 w-8 shrink-0 rounded-lg border border-white-300 dark:border-navy-600 text-black-800 dark:text-black-600 hover:bg-white-200 dark:hover:bg-navy-600 transition-colors"
        >
          {@render provIcon(providerChip.value, "h-5 w-5")}
        </button>
      {/if}
      {#if queued}
        <span
          class="inline-flex items-center gap-1.5 h-8 shrink-0 rounded-lg border border-white-300 dark:border-navy-600 px-2.5 text-xs text-black-800 dark:text-black-600"
          title="Waiting for a free agent slot"
          data-testid="composer-queued"
        >
          <svg viewBox="0 0 24 24" class="stop-ring h-3.5 w-3.5 text-cau-400" fill="none" stroke="currentColor" stroke-width="2.5" aria-hidden="true">
            <circle cx="12" cy="12" r="10" stroke-opacity="0.3"></circle>
            <path d="M12 2a10 10 0 0 1 10 10" stroke-linecap="round"></path>
          </svg>
          <span class="whitespace-nowrap">Queued{queueLabel ? ` ${queueLabel}` : ""}</span>
        </span>
      {/if}
      {#if onStop && queued}
        <!-- One action slot: while the spawn waits for a pool slot it
             reads Cancel; Enter still queues a typed message. -->
        <button
          type="button"
          aria-label="Cancel the queued agent"
          title="Cancel (the agent is still waiting for a slot)"
          data-testid="composer-stop"
          class="inline-flex items-center justify-center shrink-0 h-8 px-3 rounded-lg border border-white-300 dark:border-navy-600 text-xs font-medium text-neg-400 hover:bg-neg-100 dark:hover:bg-navy-600 transition-colors"
          onclick={onStop}
        >Cancel</button>
      {:else if holdable && !hasDraft}
        <!-- Send turns into Stop while a turn runs and the box is empty: a
             ring spins around ■. Typing turns it back into Send. -->
        <button
          type="button"
          aria-label="Stop"
          title="Stop (the chat history is kept)"
          data-testid="composer-stop"
          class="relative inline-flex items-center justify-center shrink-0 h-8 w-8 rounded-lg bg-green-500 text-white-100 transition-colors hover:bg-green-600 active:bg-green-700"
          onclick={onStop}
        >
          <svg viewBox="0 0 24 24" class="stop-ring absolute h-6 w-6" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
            <circle cx="12" cy="12" r="10" stroke-opacity="0.3"></circle>
            <path d="M12 2a10 10 0 0 1 10 10" stroke-linecap="round"></path>
          </svg>
          <svg viewBox="0 0 16 16" class="h-2.5 w-2.5" fill="currentColor" aria-hidden="true"><rect x="2" y="2" width="12" height="12" rx="2"></rect></svg>
        </button>
      {:else}
        <span class="relative inline-flex shrink-0">
          <!-- While a turn runs this Send also carries Stop behind a hold
               (or ArrowUp / the context-menu key from the keyboard). -->
          <button
            type="button"
            aria-label={holdable ? "Send (hold for Stop)" : "Send"}
            title={holdable ? "Send — hold for Stop" : undefined}
            aria-haspopup={holdable ? "menu" : undefined}
            aria-expanded={holdable ? holdOpen : undefined}
            disabled={!canSend}
            data-testid="composer-send"
            class="inline-flex items-center justify-center gap-1.5 shrink-0 rounded-lg bg-green-500 text-white-100 font-medium transition-colors hover:bg-green-600 active:bg-green-700 disabled:opacity-50 disabled:cursor-not-allowed {submitLabel ? 'px-3 py-1.5 text-xs' : 'h-8 w-8'} {holdable ? 'select-none touch-manipulation [-webkit-touch-callout:none]' : ''}"
            onclick={sendClick}
            onpointerdown={holdStart}
            onpointerup={holdCancel}
            onpointerleave={holdCancel}
            onpointercancel={holdCancel}
            oncontextmenu={sendContextMenu}
            onkeydown={sendKeyDown}
          >
            {#if submitLabel}<span>{submitLabel}</span>{/if}
            <svg viewBox="0 0 16 16" class="h-3.5 w-3.5" fill="none" stroke="currentColor" stroke-width="2.5">
              <path d="M2.5 8h11M9 3.5L13.5 8 9 12.5" stroke-linecap="round" stroke-linejoin="round"></path>
            </svg>
          </button>
          {#if holdOpen}
            <!-- Opens above the button and hugs its right edge, so on a
                 390px screen it grows inward and never off the side. -->
            <div
              bind:this={holdMenuEl}
              role="menu"
              aria-label="Send or stop"
              data-testid="composer-hold-menu"
              class="hold-menu absolute bottom-full right-0 z-30 mb-2 w-36 overflow-hidden rounded-xl border border-white-300 bg-white-100 py-1 shadow-lg dark:border-navy-600 dark:bg-navy-800"
            >
              <button
                type="button"
                role="menuitem"
                class="flex min-h-10 w-full items-center gap-2 px-3 text-left text-sm text-black-900 hover:bg-white-200 focus:bg-white-200 focus:outline-none dark:text-white-100 dark:hover:bg-navy-700 dark:focus:bg-navy-700"
                onclick={() => holdPick("send")}
              >
                <svg viewBox="0 0 16 16" class="h-3.5 w-3.5 text-green-600 dark:text-green-400" fill="none" stroke="currentColor" stroke-width="2.5" aria-hidden="true">
                  <path d="M2.5 8h11M9 3.5L13.5 8 9 12.5" stroke-linecap="round" stroke-linejoin="round"></path>
                </svg>
                Send
              </button>
              <button
                type="button"
                role="menuitem"
                class="flex min-h-10 w-full items-center gap-2 px-3 text-left text-sm text-neg-400 hover:bg-neg-100 focus:bg-neg-100 focus:outline-none dark:hover:bg-navy-700 dark:focus:bg-navy-700"
                onclick={() => holdPick("stop")}
              >
                <svg viewBox="0 0 16 16" class="h-3 w-3" fill="currentColor" aria-hidden="true"><rect x="2" y="2" width="12" height="12" rx="2"></rect></svg>
                Stop
              </button>
            </div>
          {/if}
        </span>
      {/if}
    </div>
  </div>
  </div>
</div>

<ImageEditor
  open={editorOpen}
  src={editorSrc}
  name={editorName}
  onDone={onEditorDone}
  onCancel={() => (editorOpen = false)}
/>

<!-- Full capability breakdown for a model row (opened from the ⓘ on a chip). -->
<CapabilityModal
  open={capsModalFor !== null}
  onClose={() => (capsModalFor = null)}
  caps={capsModalFor?.caps}
  modelId={capsModalFor?.id ?? ""}
/>

<style>
  /* Keep the textarea and the dropdown strip scrollable but hide the scrollbar
     chrome — a visible track looks broken in the compact composer. */
  .no-scrollbar {
    scrollbar-width: none; /* Firefox */
    -ms-overflow-style: none; /* old Edge/IE */
  }
  .no-scrollbar::-webkit-scrollbar {
    display: none; /* Chrome / Safari */
  }
  /* The ring on the Stop button; reduced motion keeps a still ■ + ring. */
  .stop-ring {
    animation: stop-ring-spin 1s linear infinite;
  }
  @keyframes stop-ring-spin {
    to { transform: rotate(360deg); }
  }
  /* The Send/Stop menu fades up out of the button it belongs to. */
  .hold-menu {
    animation: hold-menu-in 120ms ease-out;
  }
  @keyframes hold-menu-in {
    from { opacity: 0; transform: translateY(4px); }
  }
  @media (prefers-reduced-motion: reduce) {
    .stop-ring { animation: none; }
    .hold-menu { animation: none; }
  }
</style>
