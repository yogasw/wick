(function () {
  'use strict';

  const MAX_RETRIES = 3;
  let retries = 0;
  let iframe = null;
  let base = '';

  function init() {
    const root = document.getElementById('webtty-root');
    if (!root) return;
    base = root.dataset.base || '';

    iframe = document.getElementById('webtty-frame');
    if (!iframe) return;

    iframe.addEventListener('load', onFrameLoad);

    const startBtn = document.getElementById('webtty-start');
    const stopBtn = document.getElementById('webtty-stop');
    if (startBtn) startBtn.addEventListener('click', startSession);
    if (stopBtn) stopBtn.addEventListener('click', stopSession);
  }

  function onFrameLoad() {
    retries++;
    if (retries >= MAX_RETRIES) {
      setStatus('error', 'Terminal failed to connect after ' + MAX_RETRIES + ' attempts. Check server logs.');
      iframe.style.display = 'none';
    }
  }

  function setStatus(state, msg) {
    const el = document.getElementById('webtty-status');
    if (!el) return;
    el.textContent = msg;
    el.className = el.className.replace(/\bstatus-\S+/g, '');
    el.classList.add('status-' + state);
  }

  function setPlaceholder(visible) {
    const el = document.getElementById('webtty-placeholder');
    if (el) el.style.display = visible ? '' : 'none';
  }

  function terminalResponse(response, action) {
    if (response.ok) return;
    if (response.status === 428 && response.headers.get('X-Wick-Sensitive-Passkey') === 'webtty') {
      const query = new URLSearchParams({gate: 'webtty', next: '/tools/webtty/'});
      window.location.assign('/auth/passkey/verify?' + query);
      throw new Error('Verify with your passkey, then ' + action + ' again.');
    }
    return response.text().then(function (body) {
      throw new Error(action + ' failed (' + response.status + '): ' + (body || '').trim());
    });
  }

  function startSession() {
    retries = 0;
    // The first start may download gotty, so it can take a while.
    setStatus('starting', 'Starting…');
    fetch(base + '/tty/start', { method: 'POST' })
      .then(function (r) { return terminalResponse(r, 'start'); })
      .then(function () {
        setStatus('running', 'Running');
        setPlaceholder(false);
        if (iframe) {
          iframe.style.display = '';
          iframe.src = iframe.src; // reload
        }
      })
      .catch(function (e) {
        setStatus('error', e.message);
      });
  }

  function stopSession() {
    fetch(base + '/tty/stop', { method: 'POST' })
      .then(function (r) { return terminalResponse(r, 'stop'); })
      .then(function () {
        setStatus('stopped', 'Stopped');
        setPlaceholder(true);
        if (iframe) iframe.style.display = 'none';
      })
      .catch(function (e) {
        setStatus('error', e.message);
      });
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
