(() => {
  const root = document.querySelector('#tunnel-dashboard');
  if (!root || root.dataset.initialized) return;
  root.dataset.initialized = 'true';
  const $ = selector => root.querySelector(selector);
  const base = '/tools/tunnel';
  const message = text => { $('#message').textContent = text; };
  let busy = false, refreshing = false, catalogLoaded = false;
  async function request(path, options = {}) {
    const response = await fetch(path, {credentials: 'same-origin', ...options});
    if (!response.ok) {
      let detail = '';
      try { detail = (await response.json()).error || ''; } catch {}
      throw new Error(detail || 'Request failed (HTTP ' + response.status + ')');
    }
    return response.json();
  }
  function render(data) {
    $('#runtime').textContent = 'Host ' + data.host + ' · Wick managed clients';
    for (const p of data.providers || []) {
      const card = [...root.querySelectorAll('[data-card]')].find(c => c.dataset.card === p.provider);
      if (!card) continue;
      card.querySelector('[data-enabled]').textContent = p.enabled ? 'Enabled' : 'Disabled';
      const badge = card.querySelector('[data-state]');
      badge.textContent = p.state;
      badge.classList.toggle('text-green-600', p.state === 'connected' || p.state === 'running');
      badge.classList.toggle('text-red-600', p.state === 'attention');
      card.querySelector('[data-detail]').textContent = p.detail || '';
      card.querySelector('[data-source]').textContent = p.binary_source || 'unavailable';
      card.querySelector('[data-action="start"]').disabled = busy || !p.enabled || !!p.external || ['running','connected','connecting'].includes(p.state);
      card.querySelector('[data-action="stop"]').disabled = busy || !p.enabled || !!p.external || p.state === 'stopped';
      card.querySelector('[data-action="install"]').disabled = busy;
    }
    for (const field of root.querySelectorAll('[data-config]')) {
      const value = data.config?.[field.dataset.config];
      field.textContent = typeof value === 'boolean' ? (value ? 'Stored' : 'Not configured') : (value || 'Not configured');
    }
    $('#refresh-state').textContent = 'Updated ' + new Date().toLocaleTimeString();
  }
  async function refresh() {
    if (refreshing || !root.isConnected) return;
    refreshing = true;
    try { render(await request(base + '/api/status', {cache:'no-store'})); }
    catch (error) { $('#refresh-state').textContent = 'Refresh failed: ' + error.message + ' · showing last known state'; }
    finally { refreshing = false; }
  }
  root.addEventListener('click', async event => {
    const button = event.target.closest('[data-action]');
    if (!button || busy || button.disabled) return;
    busy = true;
    for (const b of root.querySelectorAll('[data-action]')) b.disabled = true;
    message('Working…');
    try {
      await request(base + '/api/action/' + encodeURIComponent(button.dataset.provider) + '/' + encodeURIComponent(button.dataset.action), {
        method:'POST', headers:{'X-Requested-With':'fetch'}
      });
      message(button.dataset.action === 'install' ? 'Client installed.' : 'Action sent.');
    } catch (error) { message(error.message); }
    finally { busy = false; await refresh(); }
  });
  $('#catalog-panel').addEventListener('toggle', async event => {
    if (!event.target.open || catalogLoaded) return;
    $('#catalog').textContent = 'Loading connectors…';
    try {
      const data = await request('/manager/api/connectors');
      const rows = Array.isArray(data) ? data : (data.connectors || data.items || []);
      $('#catalog').replaceChildren();
      for (const row of rows) {
        const div = document.createElement('div');
        div.className = 'border-b py-2';
        div.textContent = (row.name || row.key || 'Connector') + ' · ' + Number(row.active_count || 0) + ' active · ' + Number(row.needs_setup_count || 0) + ' need setup';
        $('#catalog').append(div);
      }
      if (!rows.length) $('#catalog').textContent = 'No connector definitions returned.';
      catalogLoaded = true;
    } catch (error) { $('#catalog').textContent = error.message + ' · close and reopen to retry'; }
  });
  async function poll() {
    if (!root.isConnected) return;
    if (!document.hidden) await refresh();
    setTimeout(poll, 6000);
  }
  poll();
})();
