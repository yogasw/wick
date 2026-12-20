<script>
  import { onMount, tick } from 'svelte';
  import {
    loadOwnerOverview, revokeOwnerNode, readOwnerRevocation,
    createOwnerPairing, pairingLabel, pairingFingerprint, LOGOUT_PATH,
  } from './owner-client.js';
  import { relativeTime, summarizeNodes, nodeHealth, STALE_AFTER_MS } from './owner-view.js';

  let revokeTarget = $state(null);
  let confirmId = $state('');
  let revokePending = $state(false);
  let actionResult = $state(null);
  let dialog = $state();
  let cancelButton = $state();
  let nodeHeading = $state();
  let mutationController;

  let theme = $state('system');
  let state = $state('loading');
  let nodes = $state([]);
  let pendingRevocations = $state(0);
  let events = $state([]);
  let controller;
  let updatedAt = $state(null);
  // Mirrors the Worker's DASHBOARD_MODE; the Worker refuses writes itself.
  let mode = $state('manage');
  let canWrite = $derived(mode === 'manage');
  let now = $state(Date.now());
  let online = $state(typeof navigator === 'undefined' ? true : navigator.onLine !== false);
  let summary = $derived(summarizeNodes(nodes, now));
  let stale = $derived(state === 'ready' && updatedAt !== null && now - updatedAt > STALE_AFTER_MS);

  // Pairing: the owner copies the fingerprint the new device shows, gets a
  // one-time ticket back and types it on that device within five minutes.
  let pairLabel = $state('');
  let pairFingerprint = $state('');
  let pairPending = $state(false);
  let pairResult = $state(null);
  let pairError = $state('');
  let pairCopied = $state(false);
  let pairController;
  let pairRemaining = $derived(pairResult ? Math.max(0, Math.ceil((pairResult.expiresAt - now) / 1000)) : 0);
  let pairValid = $derived(pairingLabel(pairLabel) && pairingFingerprint(pairFingerprint.trim()));
  const pairMessages = {
    access_required: 'Pairing ditolak. Periksa sesi Cloudflare Access dan konfigurasi origin.',
    read_only: 'Dashboard sedang mode baca saja. Pairing dinonaktifkan oleh konfigurasi.',
    registry_limit: 'Terlalu banyak kode pairing aktif. Tunggu kode lama kedaluwarsa (5 menit), lalu coba lagi.',
    invalid_request: 'Registry menolak label atau sidik jari. Periksa lagi nilai dari perangkat.',
    invalid_pairing: 'Label wajib diisi (maks. 80 karakter) dan sidik jari harus 43 karakter dari perangkat.',
    invalid_response: 'Registry mengembalikan respons pairing yang tidak cocok. Kode tidak ditampilkan.',
    unavailable: 'Registry tidak dapat dijangkau. Kode pairing belum dibuat; coba lagi.',
  };
  const dates = new Intl.DateTimeFormat('id-ID', {
    dateStyle: 'medium', timeStyle: 'short', timeZone: 'Asia/Jakarta',
  });
  const labels = {
    'pairing.created': 'Kode pairing dibuat',
    'node.enrolled': 'Node dipasangkan',
    'node.revoked': 'Akses node dicabut',
    'node.revocation_complete': 'Pencabutan dikonfirmasi semua layanan',
    'command.queued': 'Perintah masuk antrean',
    'command.applied': 'Perintah diterapkan',
    'command.rejected': 'Perintah ditolak',
    'command.failed': 'Perintah gagal',
  };
  const messages = {
    access_required: 'Akses pemilik diperlukan. Buka kembali dashboard melalui hostname Cloudflare Access yang benar, lalu coba lagi.',
    unavailable: 'API pengelolaan tidak dapat dijangkau. Periksa koneksi dan rute /v1 pada origin ini.',
    invalid_response: 'API pengelolaan mengembalikan respons yang tidak cocok. Periksa rute /v1 dan versi kontraknya.',
  };

  function localTime(time) {
    return time === null ? '—' : dates.format(time) + ' WIB';
  }

  function countdown(seconds) {
    const m = Math.floor(seconds / 60);
    const s = String(seconds % 60).padStart(2, '0');
    return m + ':' + s;
  }

  async function submitPairing(event) {
    event.preventDefault();
    if (!canWrite || pairPending || !online) return;
    const label = pairLabel.trim();
    const fingerprint = pairFingerprint.trim();
    pairError = '';
    pairResult = null;
    pairCopied = false;
    pairPending = true;
    const active = new AbortController();
    pairController = active;
    try {
      const result = await createOwnerPairing({ label, fingerprint }, { signal: active.signal });
      if (active !== pairController) return;
      pairResult = { ...result, label };
      now = Date.now();
    } catch (error) {
      if (active !== pairController) return;
      pairError = pairMessages[error?.code] ?? pairMessages.unavailable;
    } finally {
      if (active === pairController) {
        pairPending = false;
        pairController = undefined;
      }
    }
    // A new enrollment shows up in the audit list as soon as the device uses
    // the ticket; refresh now so the pairing.created entry is visible.
    if (pairResult) void reload();
  }

  function resetPairing() {
    pairResult = null;
    pairError = '';
    pairCopied = false;
    pairLabel = '';
    pairFingerprint = '';
  }

  function logout() {
    // A full navigation, so Access clears its cookie and the page state goes
    // with it. Not offered while a write is in flight: its result would be lost.
    if (revokePending || pairPending) return;
    controller?.abort();
    pairController?.abort();
    window.location.assign(LOGOUT_PATH);
  }

  async function copyTicket() {
    if (!pairResult) return;
    try {
      await navigator.clipboard.writeText(pairResult.ticket);
      pairCopied = true;
    } catch {
      pairCopied = false;
      pairError = 'Salin otomatis tidak tersedia. Pilih kode lalu salin manual.';
    }
  }

  async function reload() {
    controller?.abort();
    const active = new AbortController();
    controller = active;
    state = 'loading';
    nodes = [];
    events = [];
    updatedAt = null;
    try {
      const result = await loadOwnerOverview({ signal: active.signal });
      if (active !== controller) return;
      nodes = result.nodes;
      pendingRevocations = result.pendingRevocations ?? 0;
      events = result.events;
      mode = result.mode;
      updatedAt = Date.now();
      state = 'ready';
    } catch (error) {
      if (active === controller) state = Object.hasOwn(messages, error?.code) ? error.code : 'unavailable';
    }
  }

  async function openRevoke(node, retry = false) {
    if (!canWrite || revokePending || state !== 'ready' || (!retry && node.revokedAt !== null)) return;
    revokeTarget = node;
    confirmId = '';
    actionResult = null;
    await tick();
    dialog?.showModal();
    cancelButton?.focus();
  }

  function closeRevoke() {
    if (revokePending) return;
    dialog?.close();
  }

  function revocationResult(node) {
    if (node.propagation === 'pending') return {
      error: true, retryNode: node,
      text: 'Registry lokal sudah mencabut akses ' + node.label + '. Pencabutan ke layanan lain masih tertunda.',
    };
    if (node.propagation === 'complete') return {
      text: 'Registry, penyimpanan snapshot, dan KMS mengonfirmasi akses ' + node.label + ' telah dicabut.',
    };
    if (node.propagation === 'local_only') return {
      text: 'Registry mengonfirmasi akses ' + node.label + ' telah dicabut. Layanan lain belum dikonfirmasi.',
    };
    return {error:true,text:'Registry masih menampilkan node aktif. Tidak ada pencabutan yang terkonfirmasi.'};
  }

  async function submitRevoke(event) {
    event.preventDefault();
    const target = revokeTarget;
    if (!canWrite || revokePending || !target || confirmId !== target.id) return;
    revokePending = true;
    const active = new AbortController();
    mutationController = active;
    try {
      const node = await revokeOwnerNode(target.id, { signal: active.signal });
      if (active !== mutationController) return;
      actionResult = revocationResult(node);
    } catch (error) {
      if (active !== mutationController) return;
      actionResult = {
        error: true,
        text: error?.code === 'read_only'
          ? 'Dashboard sedang mode baca saja. Pencabutan dinonaktifkan oleh konfigurasi.'
          : error?.code === 'access_required'
          ? 'Pencabutan ditolak. Periksa sesi Cloudflare Access dan konfigurasi origin.'
          : error?.code === 'node_unavailable'
            ? 'Node tidak ditemukan. Periksa daftar terbaru.'
            : 'Hasil pencabutan belum terkonfirmasi. Periksa status registry sebelum mencoba lagi.',
      };
      if (error?.code === 'unavailable' || error?.code === 'invalid_response') {
        try {
          const readback = await readOwnerRevocation(target.id, { signal: active.signal });
          if (active !== mutationController) return;
          actionResult = revocationResult(readback);
        } catch {
          // A lost response is not permission to retry a mutation silently.
        }
      }
    }
    // Refresh even if the response was lost; it is unsafe to auto-retry or
    // assume the mutation did not commit. Never retain stale node status.
    await reload();
    if (active !== mutationController) return;
    mutationController = undefined;
    revokePending = false;
    dialog?.close();
    nodeHeading?.focus();
  }

  // Count the ticket down once per second, only while one is on screen.
  $effect(() => {
    if (!pairResult) return;
    const timer = setInterval(() => { now = Date.now(); }, 1000);
    return () => clearInterval(timer);
  });

  onMount(() => {
    void reload();
    const goOnline = () => { online = true; void reload(); };
    const goOffline = () => { online = false; };
    window.addEventListener('online', goOnline);
    window.addEventListener('offline', goOffline);
    // Every 30 seconds is enough for relative times and the stale notice.
    const timer = setInterval(() => { now = Date.now(); }, 30_000);
    return () => {
      clearInterval(timer);
      window.removeEventListener('online', goOnline);
      window.removeEventListener('offline', goOffline);
      pairController?.abort();
      pairController = undefined;
      const active = controller;
      controller = undefined;
      active?.abort();
      const mutation = mutationController;
      mutationController = undefined;
      mutation?.abort();
    };
  });
</script>

<div class="app owner-app" data-theme={theme}>
  <a href="#main-owner" class="skip">Lewati ke konten</a>
  <aside class="sidebar">
    <a class="brand" href="#main-owner"><span class="mark" aria-hidden="true">W</span><span>Wick <small>Control Plane</small></span></a>
    <nav aria-label="Navigasi registry">
      <a href="#owner-nodes">Node</a>{#if canWrite}<a href="#owner-pairing">Pasangkan perangkat</a>{/if}<a href="#owner-audit">Audit &amp; keamanan</a>
    </nav>
    <footer><span class="signal" class:off={!online} aria-hidden="true"></span>{online ? 'Terhubung' : 'Offline'} · {canWrite ? 'Akses pemilik' : 'Baca saja'}</footer>
  </aside>
  <nav class="mobile-nav owner-mobile-nav" class:three={canWrite} aria-label="Navigasi registry (seluler)">
    <a href="#owner-nodes">Node</a>{#if canWrite}<a href="#owner-pairing">Pasangkan</a>{/if}<a href="#owner-audit">Audit</a>
  </nav>

  <main id="main-owner" tabindex="-1">
    <div class="toolbar">
      <strong>Registry pengelolaan</strong>
      <label class="inline">Tema
        <select bind:value={theme}><option value="system">Sistem</option><option value="light">Terang</option><option value="dark">Gelap</option></select>
      </label>
      <button type="button" class="logout" disabled={revokePending || pairPending} onclick={logout}>Keluar</button>
    </div>
    <div class="banner">
      <strong>{canWrite ? 'Akses pemilik' : 'Baca saja'}</strong>
      <span>{canWrite ? 'Perangkat baru dapat dipasangkan dan akses node dapat dicabut setelah konfirmasi. Persetujuan perintah dan backup belum terhubung ke dashboard ini.' : 'Mode baca saja diatur di konfigurasi Worker (DASHBOARD_MODE). Pairing dan pencabutan dinonaktifkan.'}</span>
    </div>
    <div class="heading">
      <p class="eyebrow">CONTROL PLANE</p>
      <h1>Node dan audit</h1>
      <p>Status dikelola melalui Cloudflare Access pada origin yang sama. Tidak ada token yang perlu ditempel.</p>
    </div>
    <div class="status-bar"><p role="status">
      {#if state === 'loading'}Memuat registry…
      {:else if state === 'ready'}Terakhir diambil: {localTime(updatedAt)}{#if stale} · <span class="stale">data sudah {relativeTime(updatedAt, now)}, muat ulang untuk status terbaru</span>{/if}
      {/if}
    </p><button disabled={state === 'loading' || revokePending} onclick={reload}>Muat ulang</button></div>
    {#if !online}
      <p class="callout warning" role="alert">Perangkat ini sedang offline. Data di bawah bisa sudah usang; dashboard memuat ulang otomatis saat koneksi kembali.</p>
    {/if}
    {#if state !== 'ready' && state !== 'loading'}
      <p class="callout warning" role="alert">{messages[state]}</p>
      {#if state === 'access_required'}
        <!-- A full navigation lets Cloudflare Access show its sign-in page. -->
        <button type="button" class="primary" onclick={() => window.location.assign('/')}>Masuk lagi</button>
      {/if}
    {/if}
    {#if actionResult}
      <p class="callout" class:warning={actionResult.error} role={actionResult.error ? 'alert' : 'status'}>{actionResult.text}</p>
      {#if canWrite && actionResult.retryNode}
        <button type="button" onclick={() => openRevoke(actionResult.retryNode, true)}>Lanjutkan pencabutan</button>
      {/if}
    {/if}
    {#if state === 'loading'}
      <div class="cards skeleton-cards" aria-hidden="true"><div class="card skeleton"></div><div class="card skeleton"></div><div class="card skeleton"></div></div>
    {/if}
    {#if state === 'ready' && nodes.length}
      <dl class="metrics owner-metrics">
        <div class="card metric"><dt>Node aktif</dt><dd>{summary.active}</dd></div>
        <div class="card metric"><dt>Belum ada heartbeat</dt><dd>{summary.never}</dd></div>
        <div class="card metric" class:warning={summary.quiet > 0}><dt>Diam &gt; 1 hari</dt><dd>{summary.quiet}</dd></div>
        <div class="card metric"><dt>Node dicabut</dt><dd>{summary.revoked}</dd></div>
      </dl>
    {/if}
    <section id="owner-nodes" class="section" aria-busy={state === 'loading'}>
      <h2 tabindex="-1" bind:this={nodeHeading}>Node</h2>
      {#if state === 'ready' && pendingRevocations}
        <p class="callout warning" role="status">{pendingRevocations}{pendingRevocations === 1000 ? '+' : ''} pencabutan masih menunggu konfirmasi layanan lain.</p>
      {/if}
      {#if state === 'ready' && nodes.length}
        <div class="cards">
          {#each nodes as node (node.id)}
            {@const health = nodeHealth(node, now)}
            <article class="card">
              <h3>{node.label}</h3>
              <p><span class="pill" class:warning={health === 'revoked' || health === 'quiet'} class:muted={health === 'never'}>{health === 'revoked' ? 'Akses dicabut' : health === 'never' ? 'Belum ada heartbeat' : health === 'quiet' ? 'Tidak ada heartbeat > 1 hari' : 'Heartbeat tercatat'}</span></p>
              <dl class="facts">
                <div><dt>Platform</dt><dd>{node.platform}</dd></div>
                <div><dt>Versi</dt><dd>{node.version ?? '—'}</dd></div>
                <div><dt>Terdaftar</dt><dd>{localTime(node.createdAt)}<small>{relativeTime(node.createdAt, now)}</small></dd></div>
                <div><dt>Heartbeat terakhir</dt><dd>{localTime(node.lastSeen)}{#if node.lastSeen !== null}<small>{relativeTime(node.lastSeen, now)}</small>{/if}</dd></div>
                {#if node.revokedAt !== null}<div><dt>Dicabut</dt><dd>{localTime(node.revokedAt)}<small>{relativeTime(node.revokedAt, now)}</small></dd></div>{/if}
              </dl>
              <details class="node-identifiers"><summary>Identitas node</summary>
                <dl><dt>ID</dt><dd><code>{node.id}</code></dd><dt>Sidik jari terdaftar</dt><dd><code>{node.fingerprint}</code></dd></dl>
              </details>
              {#if canWrite && node.revokedAt === null}
                <button class="revoke-button" disabled={revokePending} onclick={() => openRevoke(node)}>Cabut akses <span class="sr-only">{node.label}</span></button>
              {/if}
            </article>
          {/each}
        </div>
      {:else if state === 'ready'}<div class="card empty"><p>Belum ada node terdaftar.</p>{#if canWrite}<a href="#owner-pairing">Pasangkan perangkat pertama</a>{/if}</div>
      {/if}
    </section>
    
    {#if canWrite}
      <section id="owner-pairing" class="section" aria-labelledby="pairing-title">
        <h2 id="pairing-title">Pasangkan perangkat</h2>
        <div class="card pairing">
          {#if pairResult}
            <div class="ticket" role="status">
              {#if pairRemaining > 0}
                <p>Kode pairing untuk <strong>{pairResult.label}</strong>. Masukkan di perangkat tersebut dalam <strong class="countdown">{countdown(pairRemaining)}</strong>.</p>
                <code class="ticket-code" aria-label="Kode pairing">{pairResult.ticket}</code>
                <p class="hint">Kode hanya ditampilkan sekali dan tidak disimpan di browser ini.</p>
              {:else}
                <p>Kode pairing untuk <strong>{pairResult.label}</strong> sudah kedaluwarsa. Buat kode baru bila perangkat belum terpasang.</p>
              {/if}
            </div>
            <div class="actions">
              {#if pairRemaining > 0}<button type="button" class="primary" onclick={copyTicket}>{pairCopied ? 'Tersalin' : 'Salin kode'}</button>{/if}
              <button type="button" onclick={resetPairing}>Buat kode baru</button>
            </div>
          {:else}
            <form onsubmit={submitPairing}>
              <ol class="steps">
                <li>Jalankan pairing di perangkat baru; perangkat menampilkan sidik jari 43 karakter.</li>
                <li>Isi label dan salin sidik jari tersebut di sini.</li>
                <li>Masukkan kode yang muncul di perangkat dalam 5 menit.</li>
              </ol>
              <label for="pair-label">Label perangkat</label>
              <input id="pair-label" class="entry" type="text" bind:value={pairLabel} maxlength="80"
                autocomplete="off" placeholder="mis. Laptop kantor" disabled={pairPending} required>
              <label for="pair-fingerprint">Sidik jari dari perangkat</label>
              <input id="pair-fingerprint" class="entry mono" type="text" bind:value={pairFingerprint} maxlength="64"
                autocomplete="off" autocapitalize="off" spellcheck="false" disabled={pairPending} required
                aria-invalid={pairFingerprint.trim() !== '' && !pairingFingerprint(pairFingerprint.trim())}
                aria-describedby="pair-fingerprint-hint">
              <small id="pair-fingerprint-hint">{pairFingerprint.trim() === '' || pairingFingerprint(pairFingerprint.trim()) ? '43 karakter huruf, angka, - atau _.' : 'Panjang ' + pairFingerprint.trim().length + ' karakter; harus tepat 43.'}</small>
              <div class="actions">
                <button class="primary" disabled={!pairValid || pairPending || !online}>{pairPending ? 'Membuat kode…' : 'Buat kode pairing'}</button>
              </div>
            </form>
          {/if}
          {#if pairError}<p class="callout warning" role="alert">{pairError}</p>{/if}
        </div>
      </section>
    {/if}
    
    <section id="owner-audit" class="section" aria-busy={state === 'loading'}>
      <h2>Audit &amp; keamanan</h2>
      {#if state === 'ready' && events.length}
        <ol class="audit card">
          {#each events as event}
            <li><strong>{labels[event.operation]}</strong>
              <small><time datetime={new Date(event.at).toISOString()} title={localTime(event.at)}>{relativeTime(event.at, now)}</time> · {localTime(event.at)}{event.target ? ' · Node ' + event.target : ''}</small>
              {#if event.reference}<small>Referensi <code>{event.reference}</code></small>{/if}
            </li>
          {/each}
        </ol>
      {:else if state === 'ready'}<p class="card empty">Belum ada peristiwa audit.</p>
      {/if}
    </section>
  </main>

  
    <dialog bind:this={dialog} class="card revoke-dialog" aria-labelledby="revoke-title"
      oncancel={(event) => { if (revokePending) event.preventDefault(); }}
      onclose={() => { revokeTarget = null; confirmId = ''; }}>
      {#if revokeTarget}
        <form onsubmit={submitRevoke}>
          <h2 id="revoke-title">Cabut akses {revokeTarget.label}?</h2>
          <p>Node tidak dapat lagi memakai kredensial ini. Perintah yang masih antre akan dihapus; perintah yang sudah diterima bisa tetap berjalan.</p>
          <p>Untuk menghubungkan perangkat lagi, lakukan pairing baru.</p>
          <label>Ketik ID <code>{revokeTarget.id}</code> untuk mengonfirmasi
            <input class="entry" type="text" bind:value={confirmId} disabled={revokePending}
              autocomplete="off" autocapitalize="off" spellcheck="false" maxlength="64" required>
          </label>
          <div class="actions">
            <button type="button" bind:this={cancelButton} disabled={revokePending} onclick={closeRevoke}>Batal</button>
            <button class="revoke-button" disabled={revokePending || confirmId !== revokeTarget.id}>Cabut akses sekarang</button>
          </div>
          {#if revokePending}<p class="pending-revoke" role="status">Memproses pencabutan dan memuat registry…</p>{/if}
        </form>
      {/if}
    </dialog>
  
</div>
