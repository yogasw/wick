<script>
  import { onMount, tick } from 'svelte';
  import { loadOwnerOverview, revokeOwnerNode, readOwnerRevocation } from './owner-client.js';

  let { allowRevoke = false } = $props();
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
      updatedAt = Date.now();
      state = 'ready';
    } catch (error) {
      if (active === controller) state = Object.hasOwn(messages, error?.code) ? error.code : 'unavailable';
    }
  }

  async function openRevoke(node, retry = false) {
    if (!allowRevoke || revokePending || state !== 'ready' || (!retry && node.revokedAt !== null)) return;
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
    if (!allowRevoke || revokePending || !target || confirmId !== target.id) return;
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
        text: error?.code === 'access_required'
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

  onMount(() => {
    void reload();
    return () => {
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
      <a href="#owner-nodes">Node</a><a href="#owner-audit">Audit &amp; keamanan</a>
    </nav>
    <footer>{allowRevoke ? 'Pengelolaan terbatas' : 'Baca saja'} · akses pemilik</footer>
  </aside>

  <main id="main-owner" tabindex="-1">
    <div class="toolbar">
      <strong>Registry pengelolaan</strong>
      <label class="inline">Tema
        <select bind:value={theme}><option value="system">Sistem</option><option value="light">Terang</option><option value="dark">Gelap</option></select>
      </label>
    </div>
    <div class="banner">
      <strong>{allowRevoke ? 'Pengelolaan terbatas' : 'Baca saja'}</strong>
      <span>{allowRevoke ? 'Akses node dapat dicabut setelah konfirmasi. Pairing, persetujuan, dan backup tidak tersedia.' : 'Data dari API pengelolaan. Dashboard ini tidak menerbitkan pairing, persetujuan, perintah, atau backup.'}</span>
    </div>
    <div class="heading">
      <p class="eyebrow">CONTROL PLANE</p>
      <h1>Node dan audit</h1>
      <p>Status dikelola melalui Cloudflare Access pada origin yang sama. Tidak ada token yang perlu ditempel.</p>
    </div>
    <div class="status-bar"><p role="status">
      {#if state === 'loading'}Memuat registry…
      {:else if state === 'ready'}Terakhir diambil: {localTime(updatedAt)}
      {/if}
    </p><button disabled={state === 'loading' || revokePending} onclick={reload}>Muat ulang</button></div>
    {#if state !== 'ready' && state !== 'loading'}
      <p class="callout warning" role="alert">{messages[state]}</p>
    {/if}
    {#if actionResult}
      <p class="callout" class:warning={actionResult.error} role={actionResult.error ? 'alert' : 'status'}>{actionResult.text}</p>
      {#if actionResult.retryNode}
        <button type="button" onclick={() => openRevoke(actionResult.retryNode, true)}>Lanjutkan pencabutan</button>
      {/if}
    {/if}
    <section id="owner-nodes" class="section" aria-busy={state === 'loading'}>
      <h2 tabindex="-1" bind:this={nodeHeading}>Node</h2>
      {#if state === 'ready' && pendingRevocations}
        <p class="callout warning" role="status">{pendingRevocations}{pendingRevocations === 1000 ? '+' : ''} pencabutan masih menunggu konfirmasi layanan lain.</p>
      {/if}
      {#if state === 'ready' && nodes.length}
        <div class="cards">
          {#each nodes as node (node.id)}
            <article class="card">
              <h3>{node.label}</h3>
              <p><span class="pill" class:warning={node.revokedAt !== null}>{node.revokedAt !== null ? 'Akses dicabut' : node.lastSeen === null ? 'Belum ada heartbeat' : 'Heartbeat tercatat'}</span></p>
              <dl class="facts">
                <div><dt>Platform</dt><dd>{node.platform}</dd></div>
                <div><dt>Versi</dt><dd>{node.version ?? '—'}</dd></div>
                <div><dt>Terdaftar</dt><dd>{localTime(node.createdAt)}</dd></div>
                <div><dt>Heartbeat terakhir</dt><dd>{localTime(node.lastSeen)}</dd></div>
                {#if node.revokedAt !== null}<div><dt>Dicabut</dt><dd>{localTime(node.revokedAt)}</dd></div>{/if}
              </dl>
              <details class="node-identifiers"><summary>Identitas node</summary>
                <dl><dt>ID</dt><dd><code>{node.id}</code></dd><dt>Sidik jari terdaftar</dt><dd><code>{node.fingerprint}</code></dd></dl>
              </details>
              {#if allowRevoke && node.revokedAt === null}
                <button class="revoke-button" disabled={revokePending} onclick={() => openRevoke(node)}>Cabut akses <span class="sr-only">{node.label}</span></button>
              {/if}
            </article>
          {/each}
        </div>
      {:else if state === 'ready'}<p class="card">Belum ada node terdaftar.</p>
      {/if}
    </section>
    <section id="owner-audit" class="section" aria-busy={state === 'loading'}>
      <h2>Audit &amp; keamanan</h2>
      {#if state === 'ready' && events.length}
        <ol class="audit card">
          {#each events as event}
            <li><strong>{labels[event.operation]}</strong>
              <small>{localTime(event.at)}{event.target ? ' · Node ' + event.target : ''}</small>
              {#if event.reference}<small>Referensi <code>{event.reference}</code></small>{/if}
            </li>
          {/each}
        </ol>
      {:else if state === 'ready'}<p class="card">Belum ada peristiwa audit.</p>
      {/if}
    </section>
  </main>

  {#if allowRevoke}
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
  {/if}
</div>
