<script>
  import { onMount, tick } from 'svelte';
  import { dataset, decide, modes, requestState, selectionPreview } from './model.js';
  import { initialNodes, pages } from './fixtures.js';

  let page = $state('ringkasan');
  let title = $state();
  let online = $state(true);
  let theme = $state('system');
  let mode = $state('exclude');
  let picked = $state([]);
  let excluded = $state([]);
  let search = $state('');
  let now = $state(Date.now());
  let request = $state({ state: 'pending', expiresAt: Date.now() + 120_000 });
  let verified = $state(false);
  let nodes = $state(initialNodes);
  let addNode = $state(false);
  let nodeName = $state('');
  let conflict = $state('');
  let backupStep = $state(0);
  let backupChecked = $state(false);
  let audit = $state([]);
  let notice = $state('');
  let active = $derived(pages.find(([id]) => id === page) ?? pages[0]);
  let preview = $derived(selectionPreview(mode, picked, excluded));
  let visibleTables = $derived(dataset.filter((table) => `${table.label} ${table.id} ${table.group}`.toLowerCase().includes(search.trim().toLowerCase())));
  let state = $derived(requestState(request, now));
  let seconds = $derived(Math.max(0, Math.ceil((request.expiresAt - now) / 1000)));
  const groups = ['Connector', 'Aplikasi', 'Riwayat', 'Belum ditinjau'];
  const navLabels = pages.slice(0, 4);
  const mobileLabels = { persetujuan: 'Izin', sinkronisasi: 'Sync' };
  const dateFormat = new Intl.DateTimeFormat('id-ID', { dateStyle: 'medium', timeStyle: 'short', timeZone: 'Asia/Jakarta' });
  const countFormat = new Intl.NumberFormat('id-ID');
  const statuses = {
    pending: 'Menunggu keputusan', approved: 'Disetujui dalam simulasi',
    denied: 'Ditolak dalam simulasi', expired: 'Kedaluwarsa',
  };

  onMount(() => {
    syncRoute(false);
    const timer = window.setInterval(() => { now = Date.now(); }, 1000);
    return () => window.clearInterval(timer);
  });

  async function syncRoute(focus = true) {
    const target = window.location.hash.slice(1);
    page = pages.some(([id]) => id === target) ? target : 'ringkasan';
    if (focus) {
      await tick();
      title?.focus();
    }
  }

  function toggle(values, item) {
    return values.includes(item) ? values.filter((value) => value !== item) : [...values, item];
  }

  function groupToggle(group) {
    const members = dataset.filter((table) => table.group === group).map((table) => table.id);
    const newValues = picked.filter((id) => !members.includes(id));
    picked = members.every((id) => picked.includes(id)) ? newValues : [...newValues, ...members];
  }

  function report(label) {
    notice = label;
    audit = [{ label, at: Date.now() }, ...audit];
  }

  function approve(value) {
    const updated = decide(request, value, verified, online, Date.now());
    if (updated === request) return;
    request = updated;
    report(value ? 'Simulasi keputusan setuju dicatat.' : 'Simulasi keputusan tolak dicatat.');
  }

  function submitNode(event) {
    event.preventDefault();
    if (!nodeName.trim() || !online) return;
    nodes = [...nodes, { id: `demo-${nodes.length + 1}`, name: nodeName.trim(), platform: 'Belum dipasangkan', version: '—', connection: 'Menunggu pairing', lock: 'Terkunci', sync: 'Nonaktif' }];
    report('Node demo ditambahkan ke daftar. Tidak ada perangkat yang dipasangkan.');
    addNode = false;
    nodeName = '';
  }

  function nextRestore() {
    if (!online) return;
    if (backupStep === 2 && !backupChecked) return;
    backupStep += 1;
    if (backupStep === 3) report('Latihan restore selesai. Tidak ada data yang ditulis.');
  }
</script>

<svelte:window onhashchange={() => syncRoute()} />

<div class="app" data-theme={theme}>
  <a href="#content" class="skip" onclick={(event) => { event.preventDefault(); title?.focus(); }}>Lewati ke konten</a>
  <aside class="sidebar">
    <a class="brand" href="#ringkasan"><span class="mark" aria-hidden="true">W</span><span>Wick <small>Control Plane</small></span></a>
    <nav aria-label="Navigasi utama">
      {#each pages as [id, label] (id)}
        <a href={'#' + id} aria-current={page === id ? 'page' : undefined}>{label}</a>
      {/each}
    </nav>
    <footer><span class="signal" aria-hidden="true"></span> Workspace demo</footer>
  </aside>
  <main id="content">
    <div class="toolbar">
      <span>Workspace <strong>Lab Wick</strong></span>
      <label class="inline">Tema
        <select bind:value={theme}><option value="system">Sistem</option><option value="light">Terang</option><option value="dark">Gelap</option></select>
      </label>
    </div>
    <div class="banner"><strong>Mode demo</strong><span>Data sintetis. Aksi tidak menghubungi layanan, tidak menyimpan perubahan, dan tidak memakai credential produksi.</span></div>
    <div class="heading">
      <p class="eyebrow">CONTROL PLANE</p>
      <h1 bind:this={title} tabindex="-1">{active[1]}</h1>
      <p>{active[2]}</p>
    </div>
    <div class="status-bar"><span class="pill" class:warning={!online}>{online ? '● Online (demo)' : '◐ Offline (demo)'}</span><label><input type="checkbox" bind:checked={online}> Koneksi simulasi</label></div>
    {#if !online}
      <p class="warning callout" role="status">Data contoh terakhir: {dateFormat.format(Date.now() - 300_000)} WIB. Tindakan persetujuan, pairing, dan restore dinonaktifkan.</p>
    {/if}
    <p aria-live="polite" class:notice={notice}>{notice}</p>

    {#if page === 'ringkasan'}
      <section aria-label="Statistik workspace" class="metrics">
        <article class="card metric"><p>Node terdaftar</p><strong>{nodes.length}</strong><a href="#node">Lihat node</a></article>
        <article class="card metric"><p>Butuh persetujuan</p><strong>{state === 'pending' ? 1 : 0}</strong><a href="#persetujuan">Tinjau permintaan</a></article>
        <article class="card metric"><p>Checkpoint backup</p><strong>10:42 WIB</strong><a href="#backup">Lihat salinan</a></article>
      </section>
      <section class="card section"><h2>Perlu perhatian</h2><p>Termux belum terhubung. Antrean tertahan sampai perangkat terkoneksi lagi.</p><a href="#sinkronisasi">Lihat sinkronisasi</a></section>

    {:else if page === 'node'}
      <div class="section cards">
        {#each nodes as node (node.id)}
          <article class="card">
            <h2>{node.name}</h2><p>{node.platform} · {node.version}</p>
            <dl class="facts"><div><dt>Koneksi</dt><dd>{node.connection}</dd></div><div><dt>Kunci</dt><dd>{node.lock}</dd></div><div><dt>Sync</dt><dd>{node.sync}</dd></div></dl>
          </article>
        {/each}
      </div>
      <section class="card section">
        <h2>Pairing perangkat</h2>
        {#if addNode}
          <form onsubmit={submitNode}>
            <label>Nama node demo <input class="entry" required maxlength="64" bind:value={nodeName} placeholder="Contoh: laptop uji"></label>
            <p>Pairing nyata memerlukan persetujuan pemilik dan pencocokan identitas perangkat.</p>
            <div class="actions"><button class="primary" disabled={!online}>Simpan node demo</button><button type="button" onclick={() => { addNode = false; }}>Batal</button></div>
          </form>
        {:else}
          <button class="primary" disabled={!online} onclick={() => { addNode = true; }}>Tambah node demo</button>
        {/if}
      </section>

    {:else if page === 'persetujuan'}
      <section class="card section">
        <div class="spread"><h2>Buka kunci setelah restart?</h2><span class="pill" class:warning={state === 'expired'}>{statuses[state]}</span></div>
        <dl class="facts">
          <div><dt>Tujuan</dt><dd>Kilo (demo)</dd></div>
          <div><dt>Cakupan</dt><dd>Core dan Secure Exchange</dd></div>
          <div><dt>Sidik jari terdaftar</dt><dd><code>DEMO:9E:8B:31</code></dd></div>
          <div><dt>Sisa waktu</dt><dd>{state === 'pending' ? `${seconds} detik` : '—'}</dd></div>
        </dl>
        <p class="warning callout">Setelah unlock, proses node dapat membaca data yang dilindungi selama sesi aktif. Tolak jika tidak melakukan restart.</p>
        {#if state === 'pending'}
          <label class="check"><input type="checkbox" bind:checked={verified} disabled={!online}> Saya telah mencocokkan node dan sidik jari demo.</label>
          <div class="actions"><button disabled={!online} onclick={() => approve(false)}>Tolak (demo)</button><button class="primary" disabled={!online || !verified} onclick={() => approve(true)}>Setujui (demo)</button></div>
        {:else}
          <button onclick={() => { request = { state: 'pending', expiresAt: Date.now() + 120_000 }; verified = false; }}>Ulangi latihan</button>
        {/if}
      </section>

    {:else if page === 'sinkronisasi'}
      <section class="card section">
        <h2>Antrean per node</h2>
        <dl class="facts"><div><dt>Kilo</dt><dd>2 paket menunggu verifikasi</dd></div><div><dt>Termux</dt><dd>Offline · checkpoint 10:42 WIB</dd></div></dl>
      </section>
      <section class="card section">
        <h2>Konflik contoh: judul workflow</h2>
        <div class="cards"><article><h3>Versi lokal</h3><p>Rekap pagi · versi 12</p></article><article><h3>Versi remote</h3><p>Rekap operasional · versi 13</p></article></div>
        <fieldset><legend>Pilih untuk simulasi</legend><label class="check"><input type="radio" value="lokal" bind:group={conflict}> Pertahankan lokal</label><label class="check"><input type="radio" value="remote" bind:group={conflict}> Pertahankan remote</label></fieldset>
        <button class="primary" disabled={!online || !conflict} onclick={() => report(`Pilihan versi ${conflict} dicatat untuk latihan.`)}>Terapkan (demo)</button>
      </section>

    {:else if page === 'data'}
      <fieldset class="mode-fieldset"><legend>Isi database</legend>
        <div class="mode-grid">
          {#each modes as choice (choice.id)}
            <label class="mode-card" class:chosen={mode === choice.id}><input type="radio" name="dataset" value={choice.id} bind:group={mode}><span><strong>{choice.name}</strong><small>{choice.detail}</small></span></label>
          {/each}
        </div>
      </fieldset>
      <section class="card section preview">
        <h2>Pratinjau pilihan</h2>
        {#if preview.valid}
          <dl class="facts"><div><dt>Tabel dipilih</dt><dd>{preview.included.length} / {dataset.length}</dd></div><div><dt>Baris</dt><dd>{countFormat.format(preview.rows)}</dd></div><div><dt>Perkiraan data mentah</dt><dd>{countFormat.format(Math.ceil(preview.bytes / 1024))} KiB</dd></div><div><dt>Credential connector</dt><dd>{preview.potentialCredentials ? 'Berpotensi ikut; isi belum diperiksa' : preview.credentialPresence === 'unverified' ? 'Belum diketahui' : 'Tidak ada tabel credential connector yang terklasifikasi dalam pilihan'}</dd></div></dl>
          {#if preview.needsTableClassification}<p class="warning callout">Ada tabel dalam skema yang belum diklasifikasi. Tinjau sebelum aktivasi atau pemberian akses.</p>{/if}
          {#if preview.needsOwnerMapping}<p class="warning callout">Pemetaan pemilik akun belum diverifikasi.</p>{/if}
          {#if preview.needsAccessPolicyMapping}<p class="warning callout">Pemetaan izin akses belum diverifikasi. Berbagi tetap terkunci.</p>{/if}
          {#if preview.needsConfigProjection}<p class="warning callout">Konfigurasi connector perlu dibatasi ke pilihan dan akun yang diizinkan.</p>{/if}
          {#if preview.sensitiveConfiguration}<p class="warning callout">Tabel konfigurasi bisa berisi data sensitif. Isinya tidak diperiksa di pratinjau.</p>{/if}
        {/if}
        {#each preview.issues as issue (issue)}<p class="warning callout" role="alert">{issue}</p>{/each}
        {#if mode === 'custom' && !picked.length}<p>Belum ada tabel dipilih.</p>{/if}
      </section>
      <section class="card section">
        <label>Cari tabel <input class="entry" type="search" bind:value={search} placeholder="Nama tabel atau grup"></label>
        {#if !visibleTables.length}<p role="status">Tidak ada tabel yang cocok.</p>{/if}
        {#each groups as group (group)}
          {@const tables = visibleTables.filter((table) => table.group === group)}
          {#if tables.length}
            <fieldset class="table-group">
              <legend>{group}</legend>
              {#if mode === 'custom' && !search.trim()}
                {@const total = tables.filter((t) => picked.includes(t.id)).length}
                <label class="check"><input type="checkbox" checked={total === tables.length} indeterminate={total > 0 && total < tables.length} onchange={() => groupToggle(group)}> Pilih semua tabel dalam grup {group}</label>
              {/if}
              {#each tables as table (table.id)}
                {@const selected = preview.included.some((entry) => entry.id === table.id)}
                <div class="table-row">
                  <span><strong>{table.label}</strong><small><code>{table.id}</code> · {countFormat.format(table.rows)} baris</small></span>
                  <span class="pill">{!preview.valid ? 'Belum diverifikasi' : preview.required.has(table.id) ? 'Dependensi' : selected ? 'Termasuk' : 'Dikecualikan'}</span>
                  {#if mode === 'custom'}
                    <label class="check"><input type="checkbox" checked={picked.includes(table.id)} onchange={() => { picked = toggle(picked, table.id); }}> Pilih<span class="sr-only"> {table.label}</span></label>
                  {:else if mode === 'exclude' && group !== 'Riwayat' && group !== 'Belum ditinjau'}
                    <label class="check"><input type="checkbox" checked={excluded.includes(table.id)} onchange={() => { excluded = toggle(excluded, table.id); }}> Kecualikan<span class="sr-only"> {table.label}</span></label>
                  {/if}
                </div>
              {/each}
            </fieldset>
          {/if}
        {/each}
      </section>
      <section class="card section"><h2>Setelah pratinjau</h2><p>Backup memberi salinan terenkripsi. Berbagi meminta izin node terpisah untuk menggunakannya. Keduanya belum terhubung di demo.</p><div class="actions"><button disabled>Backup ke R2</button><button disabled>Bagikan ke node</button></div></section>

    {:else if page === 'enkripsi'}
      <section class="card section"><h2>Provider dan kunci</h2><dl class="facts"><div><dt>Provider</dt><dd>Local PQ (contoh)</dd></div><div><dt>Core</dt><dd>Bundle tersendiri</dd></div><div><dt>Secure Exchange</dt><dd>Bundle tersendiri</dd></div><div><dt>Data sync</dt><dd>Belum dikonfigurasi</dd></div></dl><p>Remote KMS belum terhubung. Instalasi lama tidak mengganti provider otomatis.</p></section>

    {:else if page === 'connector'}
      <section class="cards section">
        <article class="card"><h2>Obsidian (demo)</h2><dl class="facts"><div><dt>Aktual</dt><dd>Siap di Kilo</dd></div><div><dt>Tujuan</dt><dd>Baca saja di Termux</dd></div></dl></article>
        <article class="card"><h2>Workspace (demo)</h2><dl class="facts"><div><dt>Aktual</dt><dd>Menunggu unlock</dd></div><div><dt>Tujuan</dt><dd>Kilo saja</dd></div></dl></article>
      </section>
      <section class="card section" aria-labelledby="demo-reauthorization">
        <h2 id="demo-reauthorization">Perlu otorisasi ulang (demo)</h2>
        <p>Permintaan refresh akun demo kedaluwarsa. Token lama mungkin sudah diganti oleh provider; percobaan lama tetap terkunci.</p>
        <details>
          <summary>Lihat langkah pemulihan untuk pemilik</summary>
          <ol>
            <li>Pastikan akun dan provider yang akan disambungkan ulang benar.</li>
            <li>Hubungkan ulang akun dari pengaturan connector Wick. Jangan masukkan token di dashboard ini.</li>
            <li>Tunggu konfirmasi provider dan Wick sebelum memakai akun lagi. Percobaan lama tidak diaktifkan kembali.</li>
          </ol>
          <p>Demo ini tidak menghubungi provider, mengubah credential, atau melakukan retry otomatis.</p>
        </details>
      </section>

    {:else if page === 'backup'}
      <section class="card section">
        <h2>Checkpoint uji · 10:42 WIB</h2>
        <dl class="facts"><div><dt>Cakupan</dt><dd>Connector saja</dd></div><div><dt>Ukuran contoh</dt><dd>12 KiB</dd></div><div><dt>Versi skema</dt><dd>1</dd></div></dl>
        {#if backupStep === 0}
          <button class="primary" disabled={!online} onclick={nextRestore}>Mulai latihan restore</button>
        {:else if backupStep === 1}
          <h3>1. Tujuan salinan</h3><p>Gunakan workspace demo terisolasi. Node aktif dan antrean historis tidak disentuh.</p><button class="primary" disabled={!online} onclick={nextRestore}>Lihat perbandingan</button>
        {:else if backupStep === 2}
          <h3>2. Perbandingan data</h3><p>3 definisi dan 2 akun contoh akan terlihat dalam salinan latihan. Tidak ada data nyata yang ditulis.</p>
          <label class="check"><input type="checkbox" bind:checked={backupChecked}> Saya sudah meninjau tujuan dan cakupan.</label>
          <button class="primary" disabled={!online || !backupChecked} onclick={nextRestore}>Selesaikan simulasi</button>
        {:else}
          <p role="status">Latihan restore selesai. Tidak ada data yang ditulis.</p>
          <button onclick={() => { backupStep = 0; backupChecked = false; }}>Ulangi latihan</button>
        {/if}
      </section>

    {:else if page === 'audit'}
      <section class="card section"><h2>Riwayat sesi demo</h2>
        {#if audit.length}
          <ol class="audit">{#each audit as event}<li><strong>{event.label}</strong><small>{dateFormat.format(event.at)} WIB</small></li>{/each}</ol>
        {:else}
          <p>Belum ada peristiwa. Coba latihan persetujuan, pairing atau restore.</p>
        {/if}
      </section>
    {/if}
  </main>
  <nav class="mobile-nav" aria-label="Navigasi HP">
    {#each navLabels as [id, label] (id)}<a href={'#' + id} aria-label={mobileLabels[id] ? mobileLabels[id] + " · " + label : label} aria-current={page === id ? 'page' : undefined}>{mobileLabels[id] ?? label}</a>{/each}
    <details><summary>Lainnya</summary><div>
      {#each pages.slice(4) as [id, label] (id)}<a href={'#' + id} aria-current={page === id ? 'page' : undefined} onclick={(event) => { event.currentTarget.closest('details').open = false; }}>{label}</a>{/each}
    </div></details>
  </nav>
</div>

