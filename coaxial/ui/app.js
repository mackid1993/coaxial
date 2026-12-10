/* Coaxial UI. Plain JavaScript, no dependencies, no outside requests. */
(function () {
  'use strict';

  var params = new URLSearchParams(location.search);

  // ---------- small helpers ----------
  function $(sel, root) { return (root || document).querySelector(sel); }
  function add(el, kid) {
    if (kid == null || kid === false) return;
    if (Array.isArray(kid)) { kid.forEach(function (k) { add(el, k); }); return; }
    el.appendChild(kid.nodeType ? kid : document.createTextNode(String(kid)));
  }
  function h(tag, attrs) {
    var el = document.createElement(tag), k, v, i;
    for (k in attrs || {}) {
      v = attrs[k];
      if (v == null || v === false) continue;
      if (k === 'class') el.className = v;
      else if (k === 'text') el.textContent = v;
      else if (k === 'html') el.innerHTML = v; // fixed icon markup only, never user data
      else if (k.slice(0, 2) === 'on') el.addEventListener(k.slice(2), v);
      else el.setAttribute(k, v === true ? '' : v);
    }
    for (i = 2; i < arguments.length; i++) add(el, arguments[i]);
    return el;
  }
  function setText(el, text) { if (el.textContent !== text) el.textContent = text; }
  function clone(o) { return JSON.parse(JSON.stringify(o)); }

  var PATHS = {
    plus: '<path d="M12 5v14M5 12h14"/>',
    up: '<path d="M12 19V5M6 11l6-6 6 6"/>',
    down: '<path d="M12 5v14M6 13l6 6 6-6"/>',
    trash: '<path d="M4 7h16M10 11v6M14 11v6M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12M9 7V4h6v3"/>',
    eye: '<path d="M2 12s3.6-7 10-7 10 7 10 7-3.6 7-10 7S2 12 2 12Z"/><circle cx="12" cy="12" r="3"/>',
    eyeOff: '<path d="M3 3l18 18M10.6 5.1A10.9 10.9 0 0 1 12 5c6.4 0 10 7 10 7a17.6 17.6 0 0 1-3.2 4.1M6.5 6.6C3.6 8.5 2 12 2 12s3.6 7 10 7c1.8 0 3.4-.5 4.8-1.3M9.9 9.9a3 3 0 0 0 4.2 4.2"/>',
    check: '<path d="M5 12.5l4.5 4.5L19 7.5"/>',
    alert: '<circle cx="12" cy="12" r="9"/><path d="M12 8v5M12 16.2v.3"/>',
    info: '<circle cx="12" cy="12" r="9"/><path d="M12 11v5M12 7.8v.3"/>',
    chevron: '<path d="M6 9l6 6 6-6"/>',
    arrow: '<path d="M5 12h14M13 6l6 6-6 6"/>',
    x: '<path d="M6 6l12 12M18 6L6 18"/>',
    refresh: '<path d="M20 11a8 8 0 0 0-14.3-4.3L4 8.5M4 4v4.5h4.5M4 13a8 8 0 0 0 14.3 4.3L20 15.5M20 20v-4.5h-4.5"/>'
  };
  function icon(name, size) {
    size = size || 16;
    return '<svg class="ic" width="' + size + '" height="' + size + '" viewBox="0 0 24 24" fill="none" stroke="currentColor" ' +
      'stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' + PATHS[name] + '</svg>';
  }

  async function api(method, path, body) {
    var res = await fetch(path, {
      method: method,
      cache: 'no-store',
      headers: body ? { 'Content-Type': 'application/json' } : undefined,
      body: body ? JSON.stringify(body) : undefined
    });
    var data = null;
    try { data = await res.json(); } catch (e) { /* not JSON */ }
    return { ok: res.ok, status: res.status, data: data };
  }

  var toastTimer;
  function toast(message, bad) {
    var el = $('#toast');
    clearTimeout(toastTimer);
    el.className = 'toast' + (bad ? ' bad' : '');
    el.innerHTML = icon(bad ? 'alert' : 'check', 18);
    el.appendChild(h('span', { text: message }));
    el.hidden = false;
    toastTimer = setTimeout(function () {
      el.classList.add('out');
      toastTimer = setTimeout(function () { el.hidden = true; }, 260);
    }, 4200);
  }

  // ---------- status view ----------
  var st = { active: false, timer: null, clock: null, data: null, at: 0, fails: 0, pings: [] };
  var FORMAT = { ts: 'MPEG-TS', hls: 'HLS' };
  // Ring colors from the logo, one per provider. Green and rose come last because they also mean up and down.
  var RING = ['#22D3EE', '#E879F9', '#3B82F6', '#FFD60A', '#34D399', '#F43F5E'];

  function fmtDuration(total) {
    total = Math.max(0, Math.floor(total));
    var hrs = Math.floor(total / 3600), min = Math.floor(total % 3600 / 60), sec = total % 60;
    function two(n) { return n < 10 ? '0' + n : '' + n; }
    if (hrs) return hrs + 'h ' + two(min) + 'm ' + two(sec) + 's';
    if (min) return min + 'm ' + two(sec) + 's';
    return sec + 's';
  }
  function fmtData(mb) {
    mb = Number(mb) || 0;
    if (mb >= 1024) return (mb / 1024).toFixed(2) + ' GB';
    return (mb >= 100 ? Math.round(mb) : mb.toFixed(1)) + ' MB';
  }
  function plural(n, word) { return n + ' ' + word + (n === 1 ? '' : 's'); }
  function fmtAgo(iso) {
    var t = Date.parse(iso);
    if (isNaN(t)) return '';
    var s = Math.max(0, (Date.now() - t) / 1000);
    if (s < 60) return 'just now';
    if (s < 3600) return plural(Math.floor(s / 60), 'minute') + ' ago';
    if (s < 86400) return plural(Math.floor(s / 3600), 'hour') + ' ago';
    return plural(Math.floor(s / 86400), 'day') + ' ago';
  }

  // Keyed list update: rows keep their DOM nodes so nothing jumps between polls.
  function reconcile(box, items, keyOf, create, update) {
    var old = {}, prev = null;
    Array.prototype.slice.call(box.children).forEach(function (el) {
      if (el.dataset.key == null) el.remove(); else old[el.dataset.key] = el;
    });
    items.forEach(function (item) {
      var key = keyOf(item), el = old[key];
      if (el) delete old[key];
      else { el = create(item); el.dataset.key = key; if (st.painted) el.classList.add('enter'); }
      update(el, item);
      var want = prev ? prev.nextSibling : box.firstChild;
      if (el !== want) box.insertBefore(el, want);
      prev = el;
    });
    Object.keys(old).forEach(function (k) { old[k].remove(); });
  }

  function drawSpark() {
    var pts = st.pings, line = $('#spark-line'), area = $('#spark-area');
    var vals = pts.filter(function (p) { return p != null; });
    if (vals.length < 2) { line.setAttribute('d', ''); area.setAttribute('d', ''); return; }
    var lo = Math.min.apply(null, vals), hi = Math.max.apply(null, vals);
    var pad = Math.max(4, (hi - lo) * 0.3); lo -= pad; hi += pad;
    var step = 120 / (Math.max(pts.length, 10) - 1), x0 = 120 - (pts.length - 1) * step, d = '', first = null, last = 0, pen = false;
    pts.forEach(function (p, i) {
      if (p == null) { pen = false; return; }
      var x = (x0 + i * step).toFixed(1), y = (26 - (p - lo) / (hi - lo) * 24).toFixed(1);
      d += (pen ? 'L' : 'M') + x + ' ' + y;
      if (first == null) first = x;
      last = x; pen = true;
    });
    line.setAttribute('d', d);
    area.setAttribute('d', d.indexOf('M', 1) < 0 ? d + 'L' + last + ' 28L' + first + ' 28Z' : '');
  }

  function renderLive() {
    var live = $('#live'), lost = st.fails >= 2;
    live.dataset.state = lost ? 'lost' : st.data ? 'live' : 'wait';
    setText($('#live-text'), lost ? 'Reconnecting' : st.data ? 'Live' : 'Connecting');
    $('#status-error').hidden = !lost;
    $('#status-body').classList.toggle('stale', lost);
  }

  // The VPN client (its program is fetched at start; a newer one is looked for every 3 hours).
  var progBusy = '';
  function when(iso) {
    var t = Date.parse(iso || ''); if (!t) return '';
    var m = Math.max(0, Math.round((Date.now() - t) / 60000));
    return m < 1 ? 'just now' : m < 60 ? m + ' min ago' : Math.round(m / 60) + ' h ago';
  }
  function paintProgram(vpn) {
    var p = vpn.program, u = vpn.update || {}, box = $('#vpn-prog');
    if (!p || !p.version) { box.hidden = true; return; }
    box.hidden = false;
    var chk = $('#vpn-prog-check'), upd = $('#vpn-prog-update');
    if (!chk.dataset.ready) {
      chk.dataset.ready = '1';
      chk.querySelector('.ico').innerHTML = icon('refresh', 14);
      upd.querySelector('.ico').innerHTML = icon('up', 14);
    }
    setText($('#vpn-prog-ver'), vpn.native ? 'coaxial ' + p.version + ', built-in WireGuard' : 'gluetun ' + p.version);
    var sv = vpn.server, pickLine = $('#vpn-pick'), pickBtn = $('#vpn-pick-go');
    pickLine.hidden = !sv;
    if (sv) {
      if (!pickBtn.dataset.ready) { pickBtn.dataset.ready = '1'; pickBtn.querySelector('.ico').innerHTML = icon('refresh', 14); }
      var swBtn = $('#vpn-switch-go');
      if (!swBtn.dataset.ready) { swBtn.dataset.ready = '1'; swBtn.querySelector('.ico').innerHTML = icon('up', 14); }
      var now = sv.now, b = sv.better, n = sv.count || 0, pl = sv.played;
      var ping = function (p) { return Math.round(p.median_ms) + ' ms' + (p.loss > 0 ? ', ' + Math.round(p.loss) + '% of pings lost' : ''); };
      setText($('#vpn-pick-text'), sv.switching ? 'Moving to ' + (sv.to || 'a better server') + '. Anything playing stops for a few seconds.'
        : sv.why_not === 'named' ? 'You named a server in Settings, so Coaxial uses that one and does not look for a better one.'
        : sv.why_not === 'city' ? 'Pick a city in Settings and Coaxial keeps you on the closest healthy server there. It does not do this for a whole country or region: there are too many servers.'
        : (sv.name ? 'Server ' + sv.name + (now ? ': ' + ping(now) : '') + (sv.at ? ', chosen ' + when(sv.at) : '') + '. ' : '')
          + (sv.checked_at ? 'Last check ' + when(sv.checked_at) + ': ' + (sv.answered || 0) + ' of ' + plural(n, 'server') + ' in your cities answered'
              + (sv.rank && sv.name ? ', and this one ranks ' + sv.rank + ' of ' + n + '.' : '.')
              + (sv.decision ? ' Coaxial ' + sv.decision + '.' : '')
            : 'When nothing is playing, Coaxial pings every server in your cities every 3 hours, keeps a record of them, and moves only when another server has been clearly better for a while.')
          + (b && b.ready ? ' It moves by itself once nothing has played for 10 minutes.' : '')
          + (pl && pl.hours > 0 ? ' While in use this server carried ' + pl.hours + ' hours of live video; delivery fell more than 2 seconds behind ' + plural(pl.behind_2s || 0, 'time') + ', and the longest wait for video was ' + Math.round(pl.longest_wait_s || 0) + ' seconds (a record only: it moves nothing).' : ''));
      pickBtn.hidden = !sv.possible; pickBtn.disabled = !!(sv.checking || sv.switching); pickBtn.classList.toggle('busy', !!sv.checking);
      swBtn.hidden = !(sv.possible && sv.switch_to); swBtn.disabled = !!sv.switching; swBtn.classList.toggle('busy', !!sv.switching);
    }
    var text = '', state = 'ok';
    if (progBusy === 'update') { text = 'Updating. The VPN is reconnecting.'; state = 'new'; }
    else if (progBusy === 'check') text = 'Checking for a newer one.';
    else if (u.available) { text = vpn.native ? 'coaxial ' + (u.newest || '') + ' is out. Update now installs it and starts coaxial again.' : 'A newer VPN client is out. It installs by itself once nothing has played for 10 minutes.'; state = 'new'; }
    else if (u.error) { text = 'The last check failed, ' + when(u.checked_at) + '.'; state = 'bad'; }
    else if (u.checked_at) text = 'Up to date. Checked ' + when(u.checked_at) + '.';
    setText($('#vpn-prog-text'), text);
    box.dataset.state = state;
    var showUpd = !!u.available || progBusy === 'update';
    upd.hidden = !showUpd; chk.hidden = showUpd;
    chk.classList.toggle('busy', progBusy === 'check'); upd.classList.toggle('busy', progBusy === 'update');
    chk.disabled = upd.disabled = !!progBusy;
  }
  // ask: a question in the page's own style, in place of the browser's box. title, a few short lines, the main
  // button's words, and a warning line if there is one. Resolves true only for the main button; Escape, Cancel
  // and a click outside the panel all mean no. The keyboard starts in the panel and goes back to "from" after.
  function ask(title, lines, yes, warn, from, unwise) {
    return new Promise(function (resolve) {
      // unwise: the words for saying no. Then no is the main button and yes the quiet, red one.
      var no = h('button', { type: 'button', class: unwise ? 'btn primary' : 'btn ghost', text: unwise || 'Cancel' });
      var ok = h('button', { type: 'button', class: unwise ? 'btn danger' : 'btn primary', text: yes });
      var box = h('div', { class: 'ask card', role: 'dialog', 'aria-modal': 'true', 'aria-label': title },
        h('h3', { class: 'ask-title', text: title }),
        lines.map(function (t) { return h('p', { class: 'ask-line', text: t }); }),
        warn ? h('p', { class: unwise ? 'ask-warn bad' : 'ask-warn', text: warn }) : null,
        h('div', { class: 'ask-btns' }, no, ok));
      var back = h('div', { class: 'ask-back' }, box);
      function done(answer) {
        document.removeEventListener('keydown', key, true);
        back.remove();
        if (from && from.focus) from.focus();
        resolve(answer);
      }
      function key(e) {
        if (e.key === 'Escape') { e.preventDefault(); done(false); }
        else if (e.key === 'Tab') { // (the keyboard stays between the two buttons)
          e.preventDefault();
          (document.activeElement === ok ? no : ok).focus();
        }
      }
      no.addEventListener('click', function () { done(false); });
      ok.addEventListener('click', function () { done(true); });
      back.addEventListener('mousedown', function (e) { if (e.target === back) done(false); });
      document.addEventListener('keydown', key, true);
      document.body.appendChild(back);
      (unwise ? no : ok).focus();
    });
  }

  // "Refresh channel names" on a provider's card: says what it does first, then asks Coaxial to fetch them.
  async function namesAct(el) {
    var btn = $('.pn-btn', el);
    if (btn.disabled) return;
    var busy = !!(st.data && st.data.playing && st.data.playing.length);
    var go = await ask('Refresh channel names for ' + (el.dataset.name || 'this provider') + '?',
      ['This contacts your provider once: one login and its channel list.',
        'Coaxial also does this by itself once a day, after an hour with nothing playing.'],
      'Yes, do this',
      busy ? 'Something is playing or recording right now. A login to your provider during a stream can disturb it. To be safe, do this when nothing is playing.' : '',
      btn);
    if (!go) return;
    btn.disabled = true; btn.classList.add('busy');
    try {
      var r = await api('POST', '/api/provider/names?port=' + encodeURIComponent(el.dataset.port));
      var done = r.ok && !!r.data && r.data.ok !== false;
      toast(done ? 'Fetched ' + r.data.channels + ' channel names.' : (r.data && r.data.message) || 'The channel names could not be fetched.', !done);
    } catch (e) { toast('Could not reach Coaxial.', true); }
    btn.disabled = false; btn.classList.remove('busy');
    if (typeof poll === "function") poll();
  }
  async function programAct(kind) {
    if (progBusy) return;
    var native = !!(st.data && st.data.vpn && st.data.vpn.native);
    if (kind === 'update' && !window.confirm(native ? 'Update coaxial now? coaxial starts again, so anything playing stops for a few seconds.' : 'Update the VPN client now? The VPN reconnects, so anything playing stops for a few seconds.')) return;
    progBusy = kind; if (st.data) paintProgram(st.data.vpn || {});
    try {
      var r = await api('POST', '/api/vpn/program/' + kind);
      var done = r.ok && !!r.data && r.data.ok !== false;
      if (kind === 'update') toast(native && r.data && r.data.message ? r.data.message : done ? 'The VPN client was updated. The VPN is reconnecting.' : (r.data && r.data.message) || 'The update did not go through.', !done);
      else if (r.ok && r.data && r.data.update && !r.data.update.available) toast(r.data.update.error ? (native ? 'Could not reach GitHub to check.' : 'Could not reach the registry to check.') : (native ? 'coaxial is up to date.' : 'The VPN client is up to date.'), !!r.data.update.error);
    } catch (e) { toast('Could not reach Coaxial.', true); }
    progBusy = '';
    if (typeof poll === "function") poll(); else if (st.data) paintProgram(st.data.vpn || {});
  }
  async function pickNow() {
    try {
      var r = await api('POST', '/api/vpn/server/pick');
      var d = r.data || {};
      toast(d.ok ? (d.message || 'Pinging the servers. This takes a few seconds.') : (d.message || 'That did not start.'), !d.ok);
    } catch (e) { toast('Could not reach Coaxial.', true); }
    if (typeof poll === 'function') { poll(); setTimeout(poll, 5000); }
  }
  async function switchNow() {
    var sv = (st.data && st.data.vpn && st.data.vpn.server) || {}, b = sv.better || {};
    if (!window.confirm('Move to ' + (sv.switch_to || b.name || 'the better server') + ' now? The VPN reconnects, so anything playing or recording stops for a few seconds.' +
      (sv.locked ? ' A provider here is locked to one address, so it may refuse new streams for a while after the move.' : ''))) return;
    try {
      var r = await api('POST', '/api/vpn/server/switch');
      var d = r.data || {};
      toast(d.ok ? (d.message || 'Moving to the better server.') : (d.message || 'That did not start.'), !d.ok);
    } catch (e) { toast('Could not reach Coaxial.', true); }
    if (typeof poll === 'function') poll();
  }
  document.addEventListener('click', function (e) {
    if (e.target.closest && e.target.closest('#vpn-pick-go')) pickNow();
    if (e.target.closest && e.target.closest('#vpn-switch-go')) switchNow();
    if (e.target.closest && e.target.closest('#vpn-prog-check')) programAct('check');
    if (e.target.closest && e.target.closest('#vpn-prog-update')) programAct('update');
  });

  // Why the tunnel is down, when Coaxial knows it: a settings.json it could not read, VPN settings it does not
  // start the VPN with, or a VPN that stopped before it connected (most often a setting the VPN client refused).
  function downReason(d) {
    var why = String(d.problem || (d.vpn && d.vpn.note) || '');
    return why && !/[.!?]$/.test(why) ? why + '.' : why;
  }

  function renderStatus() {
    var d = st.data, vpn = d.vpn || {}, provs = d.providers || [], playing = d.playing || [];
    var socks = d.mode === 'socks5' ? d.socks_port : 0; // SOCKS5 mode: no providers or streams, the proxy address instead
    var place = [vpn.city, vpn.country].filter(Boolean).join(', ');

    var finding = !!(vpn.server && vpn.server.switching); // the tunnel comes and goes on purpose: one steady state, not up, down, up
    $('#vpn').dataset.state = finding ? 'finding' : vpn.up ? 'up' : 'down';
    setText($('#vpn-state'), finding ? 'Moving to a better server' : vpn.up ? 'Tunnel is up' : 'Tunnel is down');
    setText($('#vpn-sub'), finding ? 'Reconnecting to a closer, healthier server. Streams are on hold for a few seconds.'
      : vpn.up ? (place ? 'Your streams leave through ' + place + '.' : 'Your streams leave through the VPN.')
      : downReason(d) || 'Waiting for the VPN to reconnect. Streams are on hold until it does.');
    setText($('#vpn-city'), vpn.up && vpn.city ? vpn.city : 'n/a');
    setText($('#vpn-country'), vpn.up && vpn.country ? vpn.country : 'n/a');
    var cc = vpn.up && /^[A-Za-z]{2}$/.test(vpn.country || '') ? vpn.country.toUpperCase() : '';
    var flag = $('#vpn-flag'), src = cc ? 'flags/' + cc.toLowerCase() + '.svg' : '';
    if (flag.getAttribute('data-src') !== src) {
      flag.setAttribute('data-src', src);
      flag.onerror = function () { flag.hidden = true; };
      flag.onload = function () { flag.hidden = false; };
      if (src) flag.src = src; else { flag.removeAttribute('src'); flag.hidden = true; }
    }
    // The address is the VPN program's own record where there is one; else Coaxial looks it up, and it measures
    // the ping, only when nothing has played for a while. In between the last answer is shown, with its age.
    var since = function (s) { s = Number(s) || 0; return s < 5400 ? Math.max(1, Math.round(s / 60)) + ' min ago' : Math.round(s / 3600) + ' h ago'; };
    setText($('#vpn-ip'), vpn.up && vpn.ip ? vpn.ip : vpn.up ? 'not known yet' : 'n/a');
    $('#vpn-ip').title = !vpn.up ? '' : !vpn.ip ? 'Coaxial looks the address up only when nothing has played for a while.'
      : vpn.address_from === 'vpn' ? 'As the VPN program found it when it connected, ' + since(vpn.address_age_s) + '.'
      : 'Looked up ' + since(vpn.address_age_s) + '. Looked up again only when nothing has played for a while.';
    var ipOld = vpn.up && vpn.ip && vpn.address_from === 'lookup' && vpn.address_age_s >= 600;
    setText($('#vpn-ip-age'), ipOld ? 'looked up ' + since(vpn.address_age_s) : ''); $('#vpn-ip-age').hidden = !ipOld;
    $('#vpn-ip-age').title = ipOld ? 'Looked up again only when nothing has played for a while.' : '';
    var net = vpn.up && vpn.network ? String(vpn.network).replace(/^AS\d+\s+/, '') : '';
    setText($('#vpn-net'), net); $('#vpn-net').hidden = !net; $('#vpn-net').title = vpn.network || '';
    setText($('#vpn-sub'), !finding && vpn.up && place && net ? 'Your streams leave through ' + place + ', on ' + net + '.' : $('#vpn-sub').textContent);
    paintProgram(vpn);
    // (0: not measured yet. The page's own ping waits until nothing has played for a while; until then the last
    // check of the servers gives it, ping_from "check".)
    var hasPing = vpn.up && vpn.ping_ms > 0;
    setText($('#vpn-ping'), hasPing ? String(Math.round(vpn.ping_ms)) : (vpn.up ? 'not measured yet' : 'n/a'));
    $('#vpn-ping-unit').hidden = !hasPing;
    var byCheck = hasPing && vpn.ping_from === 'check';
    var pingOld = hasPing && (byCheck || vpn.ping_age_s >= 90);
    setText($('#vpn-ping-age'), pingOld ? (byCheck ? 'from the server check ' : 'measured ') + since(vpn.ping_age_s) : ''); $('#vpn-ping-age').hidden = !pingOld;
    $('#vpn-ping-age').title = byCheck ? 'Measured by the last check of the servers.' :
      (pingOld ? 'The ping is measured only when nothing has played for a while.' : (hasPing ? '' : 'The ping is measured once nothing has played for a while, or by a check of the servers.'));
    drawSpark();

    var devices = {};
    playing.forEach(function (p) { devices[p.device] = 1; });
    var nDev = Object.keys(devices).length;
    setText($('#status-summary'), finding ? 'Moving to a better server. Streams are on hold for a moment.' : !vpn.up ? 'The tunnel is down.'
      : socks ? 'The tunnel is up. Your app\'s proxy: ' + socksURL(socks)
      : !provs.length ? 'The tunnel is up. Add a provider to start watching.'
      : !playing.length ? 'The tunnel is up and nothing is playing.'
      : plural(playing.length, 'stream') + ' playing on ' + plural(nDev, 'device') + '.');

    if (d.version) { var v = $('#version'); setText(v, /^v/.test(d.version) ? d.version : 'v' + d.version); v.hidden = false; }

    // Providers (none in SOCKS5 mode: the section is left out)
    $('#socks-box').hidden = !socks;
    if (socks) setText($('#socks-url'), socksURL(socks));
    $('#providers-head').hidden = !!socks;
    $('#providers').hidden = !provs.length || !!socks;
    $('#providers-empty').hidden = !!provs.length || !!socks;
    reconcile($('#providers'), provs, function (p) { return p.name + '|' + p.port; }, function () {
      var el = h('article', { class: 'card prov' },
        h('div', { class: 'prov-top' }, h('div', { class: 'prov-id' }, h('span', { class: 'tap' }), h('h3', { class: 'prov-name' })), h('span', { class: 'pill' })),
        h('dl', { class: 'prov-stats' },
          h('div', null, h('dt', { text: 'Port' }), h('dd', { class: 'mono' })),
          h('div', null, h('dt', { text: 'Format' }), h('dd')),
          h('div', null, h('dt', { text: 'Open channels' }), h('dd'))),
        h('p', { class: 'prov-warn', hidden: true, text: 'Enter how many connections you bought' }),
        h('div', { class: 'prov-names' }, h('span', { class: 'pn-text' }),
          h('button', { type: 'button', class: 'btn sm pn-btn', text: 'Refresh channel names',
            title: 'Contacts this provider once for its channel list. Best done when nothing is playing. Also done by itself once a day, after an hour with nothing playing.' })));
      $('.pn-btn', el).addEventListener('click', function () { namesAct(el); });
      return el;
    }, function (el, p) {
      var dd = el.querySelectorAll('dd'), pill = $('.pill', el), up = p.up ? '1' : p.unchecked ? '2' : '0';
      $('.tap', el).style.setProperty('--c', RING[provs.indexOf(p) % RING.length]);
      if (el.dataset.up !== up) { el.dataset.up = up; pill.dataset.up = up; }
      setText($('.prov-name', el), p.name || 'Unnamed provider');
      setText(pill, p.up ? 'Up' : p.unchecked ? 'Not checked' : 'Down');
      pill.title = p.unchecked ? 'Coaxial does not log in to a provider while anything is playing. It checks once nothing has played for 10 minutes.' : '';
      setText(dd[0], String(p.port));
      setText(dd[1], FORMAT[p.live_tv] || String(p.live_tv || 'n/a').toUpperCase());
      setText(dd[2], String(p.channels_open || 0));
      $('.prov-warn', el).hidden = !p.connections_missing;
      el.dataset.port = String(p.port); el.dataset.name = p.name || '';
      setText($('.pn-text', el), p.names ? p.names + ' channel names' + (p.names_at ? ', fetched ' + when(p.names_at) : '') : 'Channel names not fetched yet');
    });

    // Players asking for HLS on their own (a provider set to MPEG-TS): one line each, newest first
    var asks = d.hls_asks || [], hb = $('#hls-asks');
    hb.hidden = !asks.length;
    hb.replaceChildren.apply(hb, asks.map(function (a) {
      var ch = a.channel_name ? a.channel_name + ' (' + a.channel_id + ')' : 'channel ' + a.channel_id;
      return h('p', null, h('b', null, a.device + ' is asking for HLS'),
        ' (' + ch + (a.provider ? ' on ' + a.provider : '') + ', last asked ' + when(a.at) + '). Coaxial serves this provider as MPEG-TS: set this player to MPEG-TS.');
    }));

    // Playing (left out in SOCKS5 mode: a plain proxy through the VPN, nothing to list)
    $('#playing-head').hidden = !!socks;
    $('#playing-card').hidden = !!socks;
    $('#playing-skel').hidden = true;
    $('#playing-table').hidden = !playing.length;
    $('#playing-empty').hidden = !!playing.length;
    var count = $('#playing-count');
    count.hidden = !playing.length; setText(count, String(playing.length));
    reconcile($('#playing'), playing, function (p) { return p.device + '|' + p.provider + '|' + p.channel_id; }, function () {
      return h('tr', null,
        h('td', { class: 'c-device mono' }),
        h('td', { class: 'c-channel' }, h('span', { class: 'ch-name' }), h('span', { class: 'ch-id' })),
        h('td', { class: 'c-provider' }, h('span', { class: 'pv' }, h('span', { class: 'tap' }), h('span', { class: 'pv-name' }))),
        h('td', { class: 'c-format' }, h('span', { class: 'chip' })),
        h('td', { class: 'c-time r' }),
        h('td', { class: 'c-data r' }));
    }, function (el, p) {
      var td = el.children;
      setText(td[0], p.device || '');
      td[0].title = p.device || '';
      setText($('.ch-name', el), p.channel_name || 'Name not fetched');
      $('.ch-name', el).classList.toggle('unknown', !p.channel_name);
      td[1].title = p.channel_name ? p.channel_name + (p.channel_id ? ' #' + p.channel_id : '') : 'Channel #' + p.channel_id + ': press "Refresh channel names" on the provider to see its name';
      td[2].title = p.provider || '';
      setText($('.ch-id', el), p.channel_id ? '#' + p.channel_id : '');
      setText($('.pv-name', el), p.provider || '');
      var pi = provs.findIndex(function (q) { return q.name === p.provider; });
      $('.tap', el).style.setProperty('--c', pi < 0 ? '' : RING[pi % RING.length]);
      // (short label in the chip; the full one on hover)
      setText($('.chip', el), FORMAT_SHORT[p.format] || p.format || '');
      td[3].title = p.format || '';
      el._secs = Number(p.seconds) || 0;
      setText(td[4], fmtDuration(el._secs));
      setText(td[5], fmtData(p.mb_sent));
    });
    st.painted = true;
    renderLive();
  }

  // The address an app is given in SOCKS5 mode: this page's host and the proxy port, with socks5:// in front.
  function socksURL(port) { return 'socks5://' + location.hostname + ':' + port; }
  document.addEventListener('click', function (e) {
    var btn = e.target.closest && e.target.closest('[data-copy]');
    if (!btn) return;
    var box = document.getElementById(btn.getAttribute('data-copy'));
    var text = box.textContent, ok = false;
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(function () { toast('Copied ' + text); }, function () { toast('Select the address and copy it', true); });
      return;
    }
    var r = document.createRange(); r.selectNodeContents(box);
    var sel = window.getSelection(); sel.removeAllRanges(); sel.addRange(r);
    try { ok = document.execCommand('copy'); } catch (x) { ok = false; }
    toast(ok ? 'Copied ' + text : 'Select the address and copy it', !ok);
  });

  var FORMAT_SHORT = { 'MPEG-TS fed from HLS': 'TS from HLS' };

  // Durations tick every second between polls so the table feels live.
  function tickClock() {
    if (!st.data || st.fails) return;
    var extra = (Date.now() - st.at) / 1000;
    Array.prototype.forEach.call($('#playing').children, function (tr) {
      setText(tr.children[4], fmtDuration(tr._secs + extra));
    });
  }

  async function poll() {
    try {
      var r = await api('GET', '/api/status');
      if (!r.ok || !r.data) throw new Error('bad status');
      st.data = r.data; st.at = Date.now(); st.fails = 0;
      // A page left open across an update of the container still runs the old page's code. When the version
      // the server reports changes, the page loads itself again (not over unsaved settings).
      if (r.data.version) {
        if (!st.version) st.version = r.data.version;
        else if (st.version !== r.data.version && !isDirty()) { location.reload(); return; }
      }
      var vpn = r.data.vpn || {};
      st.pings.push(vpn.up && vpn.ping_ms != null ? Number(vpn.ping_ms) : null);
      if (st.pings.length > 40) st.pings.shift();
      renderStatus();
    } catch (e) {
      st.fails++;
      renderLive();
    }
    clearTimeout(st.timer);
    if (st.active && !document.hidden) st.timer = setTimeout(poll, 2000);
  }
  function startStatus() {
    if (st.active) return;
    st.active = true;
    poll();
    st.clock = setInterval(tickClock, 1000);
  }
  function stopStatus() {
    st.active = false;
    clearTimeout(st.timer); clearInterval(st.clock);
  }
  document.addEventListener('visibilitychange', function () {
    if (!st.active) return;
    clearTimeout(st.timer);
    if (!document.hidden) poll();
  });

  // ---------- settings view ----------
  var S = { base: null, cur: null, setup: false, saving: false, errors: {}, general: [], failed: false };

  // Server data from the VPN client: /api/vpn/options. Without it the VPN fields are plain free text.
  var O = { data: null, tried: false, busy: false, err: '' }, combos = [];
  // Display names for the service ids the VPN client reports.
  var VPNS = {
    airvpn: 'AirVPN', cyberghost: 'CyberGhost', expressvpn: 'ExpressVPN', fastestvpn: 'FastestVPN', giganews: 'Giganews',
    hidemyass: 'HideMyAss', ipvanish: 'IPVanish', ivpn: 'IVPN', mullvad: 'Mullvad', nordvpn: 'NordVPN',
    'perfect privacy': 'Perfect Privacy', privado: 'Privado', 'private internet access': 'PIA', privatevpn: 'PrivateVPN',
    protonvpn: 'Proton VPN', purevpn: 'PureVPN', slickvpn: 'SlickVPN', surfshark: 'Surfshark', torguard: 'TorGuard',
    'vpn unlimited': 'VPN Unlimited', vyprvpn: 'VyprVPN', windscribe: 'Windscribe', custom: 'Your own config'
  };
  function lower(s) { return s.toLowerCase(); }
  // kind: providers, or countries / cities for the service typed in right now.
  // The servers of the service typed in that gluetun would connect to with the VPN settings as they stand (every
  // setting and extra variable that narrows its list counts): asked for again when any of them changes. The
  // servers named are left out of the ask (they are picked from these lists), and so is anything secret.
  function serverAsk() {
    var v = clone(payload(S.cur).vpn);
    delete v.server_names; delete v.server_hostnames;
    Object.keys(v).forEach(function (k) { if (/(password|private_key|_set)$/.test(k)) delete v[k]; });
    Object.keys(v.extra || {}).forEach(function (k) {
      if (/(password|passphrase|secret|token|private_key|preshared_key|protection_key)$/i.test(k) || /^(server_names|server_name|server_hostnames|server_hostname)$/i.test(k)) delete v.extra[k];
    });
    return v;
  }
  function serverKey() { return JSON.stringify(serverAsk()); }
  async function loadServers() {
    if (!S.cur || !S.cur.vpn.service_provider.trim()) return;
    var k = serverKey();
    O.servers = O.servers || {};
    if (O.servers[k] || O.serversBusy === k) return;
    O.serversBusy = k;
    try {
      var r = await api('POST', '/api/vpn/servers', serverAsk());
      O.servers[k] = r.ok && r.data ? r.data : { names: [], hostnames: [] };
    } catch (e) { O.servers[k] = { names: [], hostnames: [] }; /* the fields take free text */ }
    if (O.serversBusy === k) O.serversBusy = '';
    combos.forEach(function (sync) { sync(); });
  }
  function vpnList(kind) {
    if (kind === 'names' || kind === 'hostnames') {
      var got = ((O.servers || {})[serverKey()] || {})[kind];
      if (!got) loadServers(); // (a setting changed since the last ask, an extra variable say: ask again)
      return (Array.isArray(got) ? got : []).map(function (x) { x = String(x); return [x, x]; });
    }
    var d = O.data || {}, list = kind === 'providers' ? d.providers : (d[kind] || {})[S.cur.vpn.service_provider.trim().toLowerCase()];
    return (Array.isArray(list) ? list : []).map(function (x) { x = String(x); return [x, kind === 'providers' && VPNS[x] || x]; });
  }
  function syncCombos() { combos.forEach(function (sync) { sync(); }); loadServers(); }

  function normalize(d) {
    d = d || {};
    var p = d.player || {}, v = d.vpn || {}, x = v.extra || {};
    return {
      player: { user: p.user || '', password: '', password_set: !!p.password_set },
      providers: (d.providers || []).map(function (q) {
        return {
          name: q.name || '', url: q.url || '', user: q.user || '', password: '', password_set: !!q.password_set,
          port: q.port == null ? '' : String(q.port), connections: q.connections == null ? '' : String(q.connections),
          live_tv: q.live_tv === 'hls' ? 'hls' : 'ts',
          advanced: advOf(q.advanced)
        };
      }),
      ui: { port: d.ui && d.ui.port != null ? String(d.ui.port) : '', log_level: LOGLEVELS.some(function (x) { return d.ui && x[0] === d.ui.log_level; }) ? d.ui.log_level : 'detailed' },
      vpn: {
        // type as saved: none means gluetun's own default (OpenVPN), and is sent back as none
        service_provider: v.service_provider || '', type: v.type == null ? '' : String(v.type),
        wireguard_private_key: '', wireguard_private_key_set: !!v.wireguard_private_key_set,
        wireguard_addresses: v.wireguard_addresses || '', server_countries: v.server_countries || '',
        server_cities: v.server_cities || '', server_regions: v.server_regions || '',
        server_names: v.server_names || '', server_hostnames: v.server_hostnames || '',
        openvpn_user: v.openvpn_user || '', openvpn_password: '', openvpn_password_set: !!v.openvpn_password_set,
        extra: Object.keys(x).map(function (k) { return { k: k, v: String(x[k]) }; })
      }
    };
  }
  function portOut(s) { s = String(s).trim(); return /^\d+$/.test(s) ? parseInt(s, 10) : s; }
  // A provider's advanced options as the page keeps them: numbers as typed text. Old settings without them get
  // the defaults. Each number: [lowest, highest, default, the option it belongs to].
  var ADV_NUM = {
    address_wait_seconds: [10, 600, '90', 'locked_to_address'],
    share_minutes: [1, 1440, '10', 'share_lists'], movie_mbps: [1, 10000, '100', 'limit_movie_speed']
  };
  function advOf(a) {
    a = a || {};
    function num(k) { var v = a[k]; return v == null || v === '' ? ADV_NUM[k][2] : String(v); }
    return {
      stay_under_limit: a.stay_under_limit !== false,
      one_per_channel: !!a.one_per_channel, one_per_item: !!a.one_per_item,
      locked_to_address: !!a.locked_to_address, address_wait_seconds: num('address_wait_seconds'),
      send_app_name: !!a.send_app_name, app_name: a.app_name == null ? '' : String(a.app_name),
      share_lists: !!a.share_lists, share_minutes: num('share_minutes'),
      limit_movie_speed: !!a.limit_movie_speed, movie_mbps: num('movie_mbps')
    };
  }
  // What is saved: numbers as numbers ("" for blank). A value under an option that is off is sent as its default,
  // so turning an option on, changing it and turning it off again leaves nothing to save.
  function advOut(a) {
    Object.keys(ADV_NUM).forEach(function (k) { a[k] = portOut(a[ADV_NUM[k][3]] ? a[k] : ADV_NUM[k][2]); });
    a.app_name = a.send_app_name ? a.app_name.trim() : '';
  }
  function payload(m) {
    var out = clone(m), extra = {};
    out.providers.forEach(function (p) {
      p.name = p.name.trim(); p.url = p.url.trim(); p.user = p.user.trim(); p.port = portOut(p.port);
      p.connections = portOut(p.connections);
      advOut(p.advanced);
    });
    out.player.user = out.player.user.trim();
    out.ui.port = portOut(out.ui.port);
    m.vpn.extra.forEach(function (row) { var k = row.k.trim(); if (k) extra[k] = row.v; });
    out.vpn.extra = extra;
    ['service_provider', 'wireguard_addresses', 'server_countries', 'server_cities'].forEach(function (k) {
      out.vpn[k] = out.vpn[k].trim();
    });
    return out;
  }
  function isDirty() { return !!S.cur && JSON.stringify(payload(S.cur)) !== JSON.stringify(payload(S.base)); }
  function vpnChanged() { return !!S.cur && JSON.stringify(payload(S.cur).vpn) !== JSON.stringify(payload(S.base).vpn); }
  function onlyLogChanged() { // the log detail alone: applied at once, nothing restarts
    if (!S.cur) return false;
    var a = payload(S.cur), b = payload(S.base);
    if (a.ui.log_level === b.ui.log_level) return false;
    a.ui.log_level = b.ui.log_level;
    return JSON.stringify(a) === JSON.stringify(b);
  }

  function refreshBar() {
    var dirty = isDirty(), onSettings = route() === 'settings';
    var nErr = Object.keys(S.errors).length + S.general.length;
    $('#savebar').hidden = !(dirty && onSettings);
    $('#nav-dirty').hidden = !dirty;
    document.body.classList.toggle('dirty', dirty && onSettings);
    $('#savebar').classList.toggle('bad', nErr > 0);
    setText($('#save-title'), nErr ? plural(nErr, 'thing') + ' to fix before saving' : 'Unsaved changes');
    setText($('#save-sub'), S.general.length ? S.general.join(' ')
      : nErr ? 'Check the fields marked in red.'
      : onlyLogChanged() ? 'The new log detail is applied at once. Nothing restarts.'
      : vpnChanged() ? 'Saving restarts the proxy and reconnects the VPN.'
      : 'Saving restarts the proxy. The VPN stays connected.');
    $('#save').classList.toggle('busy', S.saving);
    $('#save').disabled = S.saving; $('#discard').disabled = S.saving;
    setText($('#save-label'), S.saving ? 'Saving' : 'Save changes');
  }

  function fieldBox(path) {
    var all = document.querySelectorAll('[data-path]');
    for (var i = 0; i < all.length; i++) if (all[i].dataset.path === path) return all[i];
    return null;
  }
  function paintErrors() {
    Array.prototype.forEach.call(document.querySelectorAll('[data-path]'), function (box) {
      var msg = S.errors[box.dataset.path];
      var input = box.querySelector(':scope > .control input, :scope > .control select, :scope > .seg input, :scope > input');
      var err = box.querySelector(':scope > .msg > .err, :scope > .err');
      box.classList.toggle('invalid', !!msg);
      if (err) err.textContent = msg || '';
      if (input) { if (msg) input.setAttribute('aria-invalid', 'true'); else input.removeAttribute('aria-invalid'); }
    });
    // A problem inside a provider's advanced options opens them, so it can be seen.
    Array.prototype.forEach.call(document.querySelectorAll('details.adv'), function (d) { if (d.querySelector('.invalid')) d.open = true; });
  }
  function setErrors(list) {
    S.errors = {}; S.general = [];
    (list || []).forEach(function (e) {
      var path = String(e.field || ''), m = /^vpn\.extra(?:\.|\[["']?)(.+?)(?:["']?\])?$/.exec(path);
      if (m) { // extra variables are reported by key or by row number
        var idx = /^\d+$/.test(m[1]) ? +m[1] : S.cur.vpn.extra.findIndex(function (r) { return r.k.trim() === m[1]; });
        if (idx >= 0) path = 'vpn.extra[' + idx + ']';
      }
      if (path && fieldBox(path)) S.errors[path] = e.message || 'Not valid.';
      else S.general.push((path ? path + ': ' : '') + (e.message || 'Not valid.'));
    });
    paintErrors(); refreshBar();
    var first = Array.prototype.filter.call(document.querySelectorAll('.invalid input, .invalid select'), function (el) { return el.getClientRects().length > 0; })[0];
    if (first) first.focus();
  }
  function clearError(path) {
    if (S.general.length) S.general = [];
    if (!S.errors[path]) return;
    delete S.errors[path];
    paintErrors();
  }
  function touched(path) { clearError(path); refreshBar(); }

  var uid = 0;
  // One labeled input. o: label, path, value, set, hint, placeholder, mono, secret, isSet, span, numeric
  function field(o) {
    var id = 'f' + (++uid);
    var input = h('input', {
      id: id, class: 'input' + (o.mono ? ' mono' : '') + (o.secret ? ' has-btn' : '') + (o.secret && o.isSet ? ' saved' : ''),
      type: o.secret ? 'password' : 'text',
      placeholder: o.secret && o.isSet ? 'Saved. Type to replace it.' : o.placeholder,
      autocomplete: o.secret ? 'new-password' : 'off', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false',
      inputmode: o.numeric ? 'numeric' : null, 'aria-describedby': id + '-m'
    });
    input.value = o.value || '';
    var reveal = null;
    if (o.secret) {
      reveal = h('button', { type: 'button', class: 'icon-btn reveal', 'aria-label': 'Show ' + o.label.toLowerCase(), 'aria-pressed': 'false', hidden: true, html: icon('eye') });
      reveal.addEventListener('click', function () {
        var show = input.type === 'password';
        input.type = show ? 'text' : 'password';
        reveal.setAttribute('aria-pressed', String(show));
        reveal.innerHTML = icon(show ? 'eyeOff' : 'eye');
        input.focus();
      });
    }
    input.addEventListener('input', function () {
      if (o.numeric) { var digits = input.value.replace(/\D+/g, '').slice(0, 5); if (digits !== input.value) input.value = digits; }
      o.set(input.value);
      if (reveal) {
        reveal.hidden = !input.value;
        if (!input.value && input.type !== 'password') { input.type = 'password'; reveal.setAttribute('aria-pressed', 'false'); reveal.innerHTML = icon('eye'); }
      }
      touched(o.path);
    });
    return h('div', { class: 'field' + (o.span ? ' span-2' : ''), 'data-path': o.path },
      h('label', { for: id, text: o.label }),
      h('div', { class: 'control' }, input, reveal),
      h('p', { class: 'msg', id: id + '-m' }, o.hint ? h('span', { class: 'hint', text: o.hint }) : null, h('span', { class: 'err' })));
  }

  function segmented(o) {
    var name = 's' + (++uid), labelId = name + '-l';
    var group = h('div', { class: 'seg', role: 'radiogroup', 'aria-labelledby': labelId });
    var cur = o.value, radios = {}, tones = {}, field;
    function toned() { if (field) field.setAttribute('data-tone', tones[cur] || ''); }
    o.options.forEach(function (opt) {
      tones[opt[0]] = opt[2] || '';
      if (opt[2]) group.classList.add('toned');
      var radio = h('input', { type: 'radio', name: name, value: opt[0] });
      radio.checked = o.value === opt[0];
      radios[opt[0]] = radio;
      radio.addEventListener('change', function () {
        if (!radio.checked) return;
        function take() { cur = opt[0]; o.set(opt[0]); touched(o.path); toned(); }
        if (!o.before) { take(); return; }
        // (o.before asks first: a no puts the choice back where it was)
        o.before(opt[0], radio).then(function (yes) {
          if (yes) take();
          else if (radios[cur]) radios[cur].checked = true;
          else radio.checked = false;
        });
      });
      group.appendChild(h('label', null, radio, opt[2]
        ? h('span', { 'data-tone': opt[2] }, opt[1], h('em', { class: 'seg-tag', text: opt[3] || '' }))
        : h('span', { text: opt[1] })));
    });
    field = h('div', { class: 'field', 'data-path': o.path },
      h('span', { class: 'label', id: labelId, text: o.label }), group,
      h('p', { class: 'msg' }, o.hint ? h('span', { class: 'hint', text: o.hint }) : null, h('span', { class: 'err' })));
    toned();
    return field;
  }

  // Text input with a suggestion list. Any typed value is accepted. With o.multi it holds several
  // values, shown as chips and kept as one comma separated string.
  // o: label, path, get, set, options (function), hint (function of "has a list"), placeholder, mono, multi
  function combo(o) {
    var id = 'c' + (++uid), active = -1, shown = [];
    var input = h('input', {
      id: id, class: o.multi ? 'tags-input' : 'input' + (o.mono ? ' mono' : ''), type: 'text', role: 'combobox', 'aria-autocomplete': 'list',
      'aria-expanded': 'false', 'aria-controls': id + '-list', 'aria-describedby': id + '-m', placeholder: o.placeholder,
      autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false'
    });
    var list = h('ul', { class: 'combo-list', id: id + '-list', role: 'listbox', 'aria-label': o.label, 'aria-multiselectable': o.multi ? 'true' : null, hidden: true });
    var tags = o.multi ? h('div', { class: 'input tags' }, input) : null;
    var hint = h('span', { class: 'hint' });
    var box = h('div', { class: 'control combo' }, tags || input, h('span', { class: 'combo-caret', html: icon('chevron') }), list);

    function vals() { return o.get().split(',').map(function (s) { return s.trim(); }).filter(Boolean); }
    function chips() {
      var cur = vals();
      Array.prototype.forEach.call(tags.querySelectorAll('.tag'), function (t) { t.remove(); });
      cur.forEach(function (name, i) {
        var x = h('button', { type: 'button', tabindex: '-1', 'aria-label': 'Remove ' + name, html: icon('x', 12) });
        x.addEventListener('click', function () { cur.splice(i, 1); store(cur); input.focus(); });
        tags.insertBefore(h('span', { class: 'tag' }, h('span', { text: name }), x), input);
      });
      input.placeholder = cur.length ? '' : o.placeholder;
    }
    function store(cur) { o.set(cur.join(',')); chips(); touched(o.path); if (!list.hidden) draw(true); }
    // Add what was typed. A name that is in the list takes the list's spelling.
    function commit() {
      var cur = vals(), low = cur.map(lower), opts = o.options(), typed = input.value;
      input.value = '';
      typed.split(',').forEach(function (s) {
        s = s.trim();
        var hit = opts.filter(function (v) { return v[0].toLowerCase() === s.toLowerCase(); })[0];
        if (hit) s = hit[0];
        if (s && low.indexOf(s.toLowerCase()) < 0) { cur.push(s); low.push(s.toLowerCase()); }
      });
      if (typed.trim()) store(cur);
    }

    function draw(filter) {
      var q = input.value.trim().toLowerCase(), cur = o.multi ? vals().map(lower) : [q], opts = o.options();
      function at(v) { var a = v[0].toLowerCase().indexOf(q), b = v[1].toLowerCase().indexOf(q); return a < 0 ? b : b < 0 ? a : Math.min(a, b); }
      // Names that start with the typed text come first.
      shown = filter && q ? opts.filter(function (v) { return at(v) === 0; }).concat(opts.filter(function (v) { return at(v) > 0; })) : opts;
      var more = shown.length > 300; // (a service can have thousands of servers)
      if (more) shown = shown.slice(0, 300);
      list.textContent = '';
      shown.forEach(function (v, i) {
        var li = h('li', { role: 'option', id: id + '-o' + i, 'aria-selected': String(cur.indexOf(v[0].toLowerCase()) >= 0) }, h('span', { text: v[1] }),
          o.multi ? h('span', { class: 'combo-check', html: icon('check', 15) }) : v[1] !== v[0] ? h('small', { text: v[0] }) : null);
        li.addEventListener('mousedown', function (e) { e.preventDefault(); pick(i); });
        list.appendChild(li);
      });
      if (more) list.appendChild(h('li', { class: 'combo-none', text: 'Showing the first 300. Type to narrow the list.' }));
      if (!shown.length) list.appendChild(h('li', { class: 'combo-none', text: o.multi ? 'Not in the list. Press Enter to add it as typed.' : 'Not in the list. It will be used as typed.' }));
      // While filtering a multi-pick list, Enter takes the first match.
      mark(o.multi && filter && q && shown.length ? 0 : -1);
    }
    function mark(i) {
      active = i;
      Array.prototype.forEach.call(list.children, function (li, n) { li.classList.toggle('active', n === i); });
      if (i >= 0) { input.setAttribute('aria-activedescendant', id + '-o' + i); list.children[i].scrollIntoView({ block: 'nearest' }); }
      else input.removeAttribute('aria-activedescendant');
    }
    function open(filter) {
      if (!o.options().length) { close(); return; }
      draw(filter); list.hidden = false; box.classList.add('open'); input.setAttribute('aria-expanded', 'true');
    }
    function close() { list.hidden = true; box.classList.remove('open'); input.setAttribute('aria-expanded', 'false'); mark(-1); }
    function pick(i) {
      var name = shown[i][0];
      if (!o.multi) { input.value = name; o.set(name); touched(o.path); close(); return; }
      var cur = vals(), at = cur.map(lower).indexOf(name.toLowerCase());
      if (at < 0) cur.push(name); else cur.splice(at, 1);
      input.value = '';
      store(cur); // the list stays open for the next pick
      mark(shown.findIndex(function (v) { return v[0] === name; }));
    }
    // Runs when the server data arrives or the chosen service changes.
    function sync() {
      var has = o.options().length > 0;
      box.classList.toggle('free', !has);
      setText(hint, o.hint(has));
      if (!list.hidden) { if (has) draw(true); else close(); }
    }

    input.addEventListener('input', function () {
      if (!o.multi) { o.set(input.value); touched(o.path); }
      else if (input.value.indexOf(',') >= 0) commit();
      open(true);
    });
    if (tags) tags.addEventListener('mousedown', function (e) { if (e.target !== input) e.preventDefault(); }); // keep the focus in the box
    (tags || input).addEventListener('click', function (e) {
      if (e.target.closest('button')) return;
      input.focus();
      if (list.hidden) open(false);
    });
    input.addEventListener('blur', function () { if (o.multi) commit(); close(); });
    input.addEventListener('keydown', function (e) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        if (list.hidden) { open(false); return; }
        if (shown.length) mark((active + (e.key === 'ArrowDown' ? 1 : -1) + shown.length + (active < 0 && e.key === 'ArrowUp' ? 1 : 0)) % shown.length);
      } else if (e.key === 'Enter') {
        if (!list.hidden && active >= 0) { e.preventDefault(); pick(active); }
        else if (o.multi && input.value.trim()) { e.preventDefault(); commit(); }
      } else if (e.key === 'Escape' && !list.hidden) { e.preventDefault(); close(); }
      else if (o.multi && e.key === 'Backspace' && !input.value) { var cur = vals(); if (cur.length) { cur.pop(); store(cur); } }
    });
    if (o.multi) chips(); else input.value = o.get();
    sync(); combos.push(sync);
    return h('div', { class: 'field' + (o.span ? ' span-2' : ''), 'data-path': o.path },
      h('label', { for: id, text: o.label }), box,
      h('p', { class: 'msg', id: id + '-m' }, hint, h('span', { class: 'err' })));
  }

  // Refresh button and the age of the server list. State lives in O so it survives a redraw.
  function serverRow() {
    var btn = h('button', { type: 'button', class: 'btn', id: 'vpn-refresh' }, h('span', { class: 'spin', 'aria-hidden': 'true' }), h('span', { html: icon('refresh') }), 'Refresh server list');
    btn.addEventListener('click', refreshServers);
    return h('div', { class: 'servers span-2' }, btn,
      h('div', { class: 'servers-text' },
        h('p', { id: 'vpn-updated', 'aria-live': 'polite' }),
        h('p', { class: 'hint', text: 'The list is not refreshed on its own: the download goes through the VPN and could disturb what is playing. Set update_hours in settings.json to have it refreshed on a timer anyway.' })));
  }
  function paintServers() {
    var btn = $('#vpn-refresh'), line = $('#vpn-updated');
    if (!btn) return;
    var at = O.data && O.data.updated_at, ago = at ? fmtAgo(at) : '';
    btn.classList.toggle('busy', O.busy);
    if (O.busy) btn.setAttribute('aria-disabled', 'true'); else btn.removeAttribute('aria-disabled');
    line.classList.toggle('bad', !!O.err && !O.busy);
    line.title = ago && !O.err ? new Date(at).toLocaleString() : '';
    setText(line, O.busy ? 'Refreshing the server list.' : O.err ? O.err
      : ago ? 'Server list updated ' + ago
      : !O.tried ? 'Checking the server list.'
      : O.data ? 'Server list loaded.' : 'No server list yet. You can type the names instead.');
  }
  async function loadOptions() {
    try {
      var r = await api('GET', '/api/vpn/options');
      if (r.ok && r.data) O.data = r.data;
    } catch (e) { /* keep what we have; the fields take free text */ }
    O.tried = true;
    syncCombos(); paintServers();
  }
  async function refreshServers() {
    if (O.busy) return;
    O.busy = true; O.err = ''; paintServers();
    try {
      var r = await api('POST', '/api/vpn/refresh');
      if (r.ok && r.data && r.data.ok) {
        if (O.data && r.data.updated_at) O.data.updated_at = r.data.updated_at;
        await loadOptions();
      } else {
        O.err = (r.data && r.data.message) || 'Could not refresh the server list (error ' + r.status + ').';
      }
    } catch (e) {
      O.err = 'Could not reach Coaxial. The server list was not refreshed.';
    }
    O.busy = false; paintServers();
  }

  function section(title, text) {
    var body = h('div', { class: 'set-body' });
    for (var i = 2; i < arguments.length; i++) add(body, arguments[i]);
    return h('section', { class: 'set' }, h('div', { class: 'set-info' }, h('h2', { text: title }), h('p', { text: text })), body);
  }

  function providerCard(p, i) {
    var base = 'providers[' + i + ']';
    var title = h('h3', { class: 'pcard-title' + (p.name ? '' : ' blank'), text: p.name || 'New provider' });
    var remove = h('button', { type: 'button', class: 'icon-btn danger', 'aria-label': 'Remove ' + (p.name || 'this provider'), title: 'Remove provider', html: icon('trash') });
    remove.addEventListener('click', function () {
      S.cur.providers.splice(i, 1);
      S.errors = {}; S.general = [];
      renderSettings(); refreshBar();
      var next = document.querySelectorAll('.pcard .icon-btn.danger')[Math.min(i, S.cur.providers.length - 1)] || $('#add-provider');
      if (next) next.focus();
    });
    function mover(dir, label, name) {
      var to = i + dir, b = h('button', { type: 'button', class: 'icon-btn move', 'aria-label': label + ' ' + (p.name || 'this provider'), title: label, html: icon(name) });
      b.disabled = to < 0 || to >= S.cur.providers.length;
      b.addEventListener('click', function () {
        var list = S.cur.providers, x = list[i]; list[i] = list[to]; list[to] = x;
        S.errors = {}; S.general = [];
        renderSettings(); refreshBar();
        var again = document.querySelectorAll('.pcard')[to];
        again = again && again.querySelector('.icon-btn.move' + (dir < 0 ? '' : ':last-of-type'));
        if (again && !again.disabled) again.focus();
      });
      return b;
    }
    var moves = h('span', { class: 'pcard-moves' }, mover(-1, 'Move up', 'up'), mover(1, 'Move down', 'down'));
    return h('article', { class: 'card panel pcard', 'data-path': base },
      h('div', { class: 'pcard-head' }, h('span', { class: 'pcard-num', text: String(i + 1) }), title, moves, remove),
      h('div', { class: 'grid' },
        field({ label: 'Name', path: base + '.name', value: p.name, placeholder: 'Provider One', set: function (v) {
          p.name = v; title.textContent = v.trim() || 'New provider'; title.classList.toggle('blank', !v.trim());
        } }),
        field({ label: 'Server URL', path: base + '.url', value: p.url, placeholder: 'https://example.com', mono: true, set: function (v) { p.url = v; } }),
        field({ label: 'Username', path: base + '.user', value: p.user, set: function (v) { p.user = v; } }),
        field({ label: 'Password', path: base + '.password', value: p.password, secret: true, isSet: p.password_set, set: function (v) { p.password = v; } }),
        field({ label: 'Connections you bought', path: base + '.connections', value: p.connections, numeric: true, mono: true, placeholder: 'Required',
          hint: 'How many connections your plan allows. Coaxial never opens more than this.', set: function (v) { p.connections = v; } }),
        field({ label: 'Local port', path: base + '.port', value: p.port, numeric: true, mono: true, placeholder: '8095', hint: S.native ? 'Players reach this provider on this port. Any free port on this machine.' : 'Players reach this provider on this port. Docker must open it too: add it as a PORT_n line in the .env file next to your compose file (or as -p in docker run).', set: function (v) { p.port = v; } }),
        segmented({ label: 'Live format', path: base + '.live_tv', value: p.live_tv, options: [['ts', 'MPEG-TS', 'good', 'Recommended'], ['hls', 'HLS', 'bad', 'Unsupported']], hint: 'How live channels are sent to players. Use MPEG-TS. HLS is unsupported.', set: function (v) { p.live_tv = v; },
          before: function (v, from) {
            if (v !== 'hls') return Promise.resolve(true);
            return ask('Use HLS for this provider?',
              ['MPEG-TS is the format Coaxial is built and tested for. HLS is kept as a courtesy for the rare provider or player that offers nothing else, and it comes as it is.',
                'Coaxial passes HLS along exactly as your provider sends it, changing only the addresses. If it stalls, freezes or will not play, there is nothing to fix on this side: the remedy is MPEG-TS.',
                'A recorder or player that asks for MPEG-TS is fed from the HLS in whole pieces, a few seconds at a time.'],
              'Use HLS anyway',
              'Choose this only if you have no alternative. HLS is unsupported.',
              from, 'Keep MPEG-TS');
          } })),
      advancedPanel(p, i),
      h('p', { class: 'err' }));
  }

  // ---------- a provider's advanced options ----------
  // App names offered for "Send an app name": [label, the exact text sent].
  var APPS = [
    // (each written as the app itself sends it, taken from server logs and the apps' own documentation)
    ['TiviMate', 'TiviMate/5.2.0 (Linux; Android 11)'],
    ['IPTV Smarters Pro', 'IPTVSmartersPro'],
    ['VLC', 'VLC/3.0.21 LibVLC/3.0.21'],
    ['OTT Navigator', 'OTT Navigator/1.7.5.2 (Linux;Android 12)'],
    ['Kodi (Fire TV)', 'Kodi/21.2 (Linux; Android 9.0; AFTSSS Build/PS7714.5507N) Android TV/9.0.0 Sys_CPU/armv7l App_Bitness/32 Version/21.2-(21.2.0)-Git:20250115-d1a1d48c3c'],
    ['Apple TV player', 'AppleCoreMedia/1.0.0.23L773 (Apple TV; U; CPU OS 26_6 like Mac OS X; en_us)'],
    ['Android TV (Chromecast)', 'Dalvik/2.1.0 (Linux; U; Android 12; Chromecast Build/STTE.230615.004)'],
    ['MAG box', 'Mozilla/5.0 (QtEmbedded; U; Linux; C) AppleWebKit/533.3 (KHTML, like Gecko) MAG200 stbapp ver: 2 rev: 250 Safari/533.3'],
    ['Chrome (Windows)', 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36']
  ];
  function appPreset(name) { for (var k = 0; k < APPS.length; k++) if (APPS[k][1] === name) return k; return -1; }
  var ADV = [
    { key: 'stay_under_limit', name: 'Stay under my connection limit',
      help: 'Coaxial will not open more streams than the connections you bought, so nobody gets kicked off. Turn this off only if your provider has no limit.' },
    { key: 'one_per_channel', name: 'One connection per channel',
      help: 'Only one stream of each channel at a time. Rewinding a channel someone else is watching or recording waits until they finish.' },
    { key: 'one_per_item', name: 'One connection per movie or episode',
      help: 'Only one TV plays a movie or episode at a time.' },
    { key: 'locked_to_address', name: 'My provider locks my account to one address',
      help: 'Coaxial will not switch VPN servers on its own, and waits a moment before streaming after a switch.',
      num: { key: 'address_wait_seconds', label: 'Wait after a switch (seconds)', placeholder: '90' } },
    { key: 'send_app_name', name: 'Send an app name to my provider',
      help: 'Some providers only let certain apps in. Pick the one your provider names, or try TiviMate, then IPTV Smarters.', app: true },
    { key: 'share_lists', name: 'Share list and guide downloads',
      help: 'Coaxial downloads the channel list and guide once and hands the same copy to every TV for a few minutes.',
      num: { key: 'share_minutes', label: 'Minutes', placeholder: '10' } },
    { key: 'limit_movie_speed', name: 'Limit movie download speed',
      help: 'Movies and episodes download no faster than a set speed, so it looks like normal watching. Set it above the movie\'s own bitrate, or it stops to buffer. 100 suits 4K remuxes.',
      num: { key: 'movie_mbps', label: 'Mbit/s', placeholder: '100' } }
  ];
  var TROUBLE = [
    ['A recording stops when someone rewinds, or plays the same channel from earlier', 'one_per_channel'],
    ['Someone gets kicked off when another TV starts watching', 'stay_under_limit'],
    ['Two TVs on the same movie keep stopping each other', 'one_per_item'],
    ['Nothing plays for a while after the VPN changes server', 'locked_to_address'],
    ['Channels list fine but will not play', 'send_app_name'],
    ['The guide or channel list fails or is slow when several TVs start', 'share_lists'],
    ['Your account gets warned or blocked after watching movies', 'limit_movie_speed']
  ];
  // Page-only state per provider (open or closed, Custom picked), kept across redraws and never saved.
  var advUI = typeof WeakMap === 'function' ? new WeakMap() : null;
  var advWasOpen = {}; // by card number, so a panel stays open over a save or a discard
  function advState(p, i) {
    var ui = advUI && advUI.get(p);
    if (!ui) {
      var name = p.advanced.app_name.trim();
      ui = { open: !!advWasOpen[i], custom: name !== '' && appPreset(name) < 0 };
      if (advUI) advUI.set(p, ui);
    }
    return ui;
  }
  function advSummary(a) {
    var n = ADV.filter(function (o) { return o.key !== 'stay_under_limit' && a[o.key]; }).length, parts = [];
    if (n) parts.push(n + ' on');
    if (!a.stay_under_limit) parts.push('limit off');
    return parts.join(', ');
  }

  // The app name: a list of common apps, the exact text sent under it, and Custom with a text box.
  function appPicker(a, path, ui) {
    var id = 'f' + (++uid);
    var sel = h('select', { id: id, class: 'input select', 'aria-describedby': id + '-m' });
    APPS.forEach(function (x, k) { sel.appendChild(h('option', { value: String(k), text: x[0] })); });
    sel.appendChild(h('option', { value: 'custom', text: 'Custom...' }));
    var text = h('input', { class: 'input mono', type: 'text', maxlength: '200', 'aria-label': 'App name to send', placeholder: 'Exactly as your provider wrote it',
      autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false', 'aria-describedby': id + '-m' });
    var textBox = h('div', { class: 'control adv-custom' }, text);
    var sent = h('code');
    var sentLine = h('span', { class: 'hint adv-sent' }, 'Sent as ', sent);
    function paint() {
      var k = appPreset(a.app_name.trim());
      sel.value = ui.custom || k < 0 ? 'custom' : String(k);
      textBox.hidden = !ui.custom && k >= 0;
      sentLine.hidden = !textBox.hidden;
      if (text.value !== a.app_name) text.value = a.app_name;
      setText(sent, a.app_name.trim());
    }
    sel.addEventListener('change', function () {
      if (sel.value === 'custom') { ui.custom = true; paint(); text.focus(); }
      else { ui.custom = false; a.app_name = APPS[+sel.value][1]; paint(); }
      touched(path);
    });
    text.addEventListener('input', function () { a.app_name = text.value; setText(sent, text.value.trim()); touched(path); });
    var box = h('div', { class: 'field adv-more adv-app', 'data-path': path },
      h('label', { for: id, text: 'App' }),
      h('div', { class: 'control' }, sel, h('span', { class: 'combo-caret', html: icon('chevron') })),
      textBox,
      h('p', { class: 'msg', id: id + '-m' }, sentLine, h('span', { class: 'err' })));
    box.paint = paint;
    paint();
    return box;
  }

  // How much Coaxial writes to the container's log (ui.log_level).
  var LOGLEVELS = [['everything', 'Everything'], ['detailed', 'Detailed'], ['normal', 'Normal'], ['quiet', 'Quiet']];
  var LOGHINT = {
    everything: 'Detailed, plus one line for every video piece sent to a player and every time a live playlist moves on. A lot of lines: for finding a problem, not for every day.',
    detailed: 'Every stream start and end, every answer from your providers, pauses of 15 s or more and what Coaxial does in the background. Problems stand out as WRN lines.',
    normal: 'Who watches what, when channels start and stop, and every problem.',
    quiet: 'Problems only.'
  };
  function logLevelField(m) {
    var id = 'f' + (++uid);
    var sel = h('select', { id: id, class: 'input select', 'aria-describedby': id + '-m' });
    LOGLEVELS.forEach(function (x) { sel.appendChild(h('option', { value: x[0], text: x[1] })); });
    sel.value = m.ui.log_level;
    var hint = h('span', { class: 'hint' });
    function paint() { setText(hint, LOGHINT[m.ui.log_level] + ' Applied at once, without a restart. ' + (S.native ? 'The command coaxial logs shows it.' : 'With the compose file, Docker keeps at most 30 MB of log.')); }
    sel.addEventListener('change', function () { m.ui.log_level = sel.value; paint(); touched('ui.log_level'); });
    paint();
    return h('div', { class: 'field', 'data-path': 'ui.log_level' },
      h('label', { for: id, text: 'Log detail' }),
      h('div', { class: 'control' }, sel, h('span', { class: 'combo-caret', html: icon('chevron') })),
      h('p', { class: 'msg', id: id + '-m' }, hint, h('span', { class: 'err' })));
  }

  function advancedPanel(p, i) {
    var a = p.advanced, base = 'providers[' + i + '].advanced', ui = advState(p, i), rows = {};
    var count = h('span', { class: 'count adv-count' });
    function paintCount() { var t = advSummary(a); count.hidden = !t; setText(count, t); }

    var opts = ADV.map(function (o) {
      var id = 'a' + (++uid);
      var sw = h('input', { type: 'checkbox', class: 'switch', role: 'switch', id: id, 'aria-describedby': id + '-h' });
      sw.checked = !!a[o.key];
      var more = null, subPath = '';
      if (o.num) {
        subPath = base + '.' + o.num.key;
        more = h('div', { class: 'adv-more adv-num' }, field({ label: o.num.label, path: subPath, value: a[o.num.key], numeric: true, mono: true,
          placeholder: o.num.placeholder, set: function (v) { a[o.num.key] = v; } }));
      } else if (o.app) {
        subPath = base + '.app_name';
        more = appPicker(a, subPath, ui);
      }
      if (more) more.hidden = !sw.checked;
      sw.addEventListener('change', function () {
        a[o.key] = sw.checked;
        // Turned on for the first time: the first app in the list is picked.
        if (o.app && sw.checked && !a.app_name.trim() && !ui.custom) a.app_name = APPS[0][1];
        if (more) { more.hidden = !sw.checked; if (more.paint) more.paint(); }
        if (subPath && !sw.checked) clearError(subPath); // (what is off is not checked)
        paintCount(); touched(base + '.' + o.key);
      });
      var row = h('div', { class: 'adv-opt' },
        h('label', { class: 'adv-head', for: id },
          h('span', { class: 'adv-text' }, h('span', { class: 'adv-name', text: o.name }), h('span', { class: 'adv-help', id: id + '-h', text: o.help })),
          sw),
        more);
      rows[o.key] = row;
      return row;
    });

    var trouble = h('ul', { class: 'adv-trouble' }, TROUBLE.map(function (t) {
      var name = ADV.filter(function (o) { return o.key === t[1]; })[0].name;
      var go = h('button', { type: 'button', class: 'adv-go', html: icon('arrow', 13) }, h('span', { text: name }));
      go.addEventListener('click', function () {
        var row = rows[t[1]];
        row.scrollIntoView({ block: 'center', behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
        row.classList.remove('flash'); void row.offsetWidth; row.classList.add('flash');
        row.querySelector('.switch').focus({ preventScroll: true });
      });
      return h('li', null, h('span', { class: 'adv-sym', text: t[0] }), go);
    }));

    var box = h('details', { class: 'adv' },
      h('summary', { class: 'adv-sum' }, h('span', { text: 'Advanced options' }), count, h('span', { class: 'adv-caret', html: icon('chevron') })),
      h('div', { class: 'adv-body' },
        h('p', { class: 'adv-intro', text: 'Most providers need none of these. If something goes wrong, find it below and turn on what it points to.' }),
        h('div', { class: 'adv-help-box' }, h('p', { class: 'label-cap', text: 'Having trouble?' }), trouble),
        h('div', { class: 'adv-opts' }, opts)));
    box.open = ui.open;
    box.addEventListener('toggle', function () { ui.open = advWasOpen[i] = box.open; });
    paintCount();
    return box;
  }

  function extraEditor() {
    var rows = S.cur.vpn.extra, box = h('div', { class: 'card panel' });
    if (rows.length) {
      box.appendChild(h('div', { class: 'kv-head', 'aria-hidden': 'true' }, h('span', { class: 'label-cap', text: 'Variable' }), h('span', { class: 'label-cap', text: 'Value' }), h('span')));
      var list = h('div', { class: 'kv-rows' });
      rows.forEach(function (row, i) {
        var path = 'vpn.extra[' + i + ']';
        var key = h('input', { class: 'input mono', type: 'text', placeholder: 'VARIABLE_NAME', 'aria-label': 'Variable name', autocomplete: 'off', autocapitalize: 'characters', spellcheck: 'false' });
        var val = h('input', { class: 'input mono', type: 'text', placeholder: 'value', 'aria-label': 'Value', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false' });
        key.value = row.k; val.value = row.v;
        key.addEventListener('input', function () {
          var clean = key.value.toUpperCase().replace(/[\s-]+/g, '_').replace(/[^A-Z0-9_]/g, '');
          if (clean !== key.value) key.value = clean;
          row.k = clean; touched(path);
        });
        val.addEventListener('input', function () { row.v = val.value; touched(path); });
        var del = h('button', { type: 'button', class: 'icon-btn danger', 'aria-label': 'Remove variable ' + (row.k || i + 1), title: 'Remove variable', html: icon('trash') });
        del.addEventListener('click', function () {
          rows.splice(i, 1); S.errors = {}; S.general = [];
          renderSettings(); refreshBar();
          var keep = document.querySelectorAll('.kv-row .icon-btn')[Math.min(i, rows.length - 1)] || $('#add-extra');
          if (keep) keep.focus();
        });
        list.appendChild(h('div', { class: 'kv-row', 'data-path': path }, key, val, del, h('p', { class: 'err' })));
      });
      box.appendChild(list);
    } else {
      box.appendChild(h('p', { class: 'kv-empty', text: 'No extra variables. Most setups do not need any.' }));
    }
    var addBtn = h('button', { type: 'button', class: 'btn', id: 'add-extra', html: icon('plus') }, 'Add variable');
    addBtn.addEventListener('click', function () {
      rows.push({ k: '', v: '' });
      renderSettings(); refreshBar();
      var keys = document.querySelectorAll('.kv-row input:first-child');
      if (keys.length) keys[keys.length - 1].focus();
    });
    box.appendChild(addBtn);
    box.appendChild(h('p', { class: 'hint kv-note', text: 'Anything the VPN client supports can go here. A variable set here overrides the fields above.' }));
    return box;
  }

  function addProvider() {
    var ports = S.cur.providers.map(function (p) { return parseInt(p.port, 10) || 0; });
    var next = ports.length ? Math.max.apply(null, ports) + 1 : 8095;
    var offered = (S.native && S.ports || []).filter(function (n) { return ports.indexOf(n) < 0; }); // (the ports coaxial setup asked for)
    if (offered.length) next = offered[0];
    S.cur.providers.push({ name: '', url: '', user: '', password: '', password_set: false, port: String(next), connections: '', live_tv: 'ts', advanced: advOf() });
    renderSettings();
    var cards = document.querySelectorAll('.pcard');
    var last = cards[cards.length - 1];
    if (last) { last.classList.add('enter'); $('input', last).focus(); }
  }

  function setupPanel() {
    var start = h('button', { type: 'button', class: 'btn primary lg' }, 'Start setup', h('span', { html: icon('arrow') }));
    start.addEventListener('click', function () { S.setup = true; addProvider(); refreshBar(); });
    return h('div', { class: 'card setup' },
      h('div', null,
        h('div', { class: 'setup-brand', role: 'img', 'aria-label': 'Coaxial' },
          h('img', { class: 'brand-icon', src: 'coaxial-icon.svg', width: '64', height: '64', alt: '' }),
          h('img', { class: 'brand-word', src: 'coaxial-wordmark-dark.svg', width: '215', height: '52', alt: '' })),
        h('h2', { text: 'Welcome. Let\u2019s get you watching.' }),
        S.problem ? h('div', { class: 'note setup-problem', html: icon('alert') }, h('span', { text: S.problem +
          '. Setting up here replaces that file. To keep what it holds, put the file right by hand and restart the container.' })) : null,
        h('p', { class: 'setup-lead', text: 'Coaxial carries your IPTV streams through a VPN tunnel and shares one provider connection per channel between all of your devices. Setup takes about two minutes.' }),
        start,
        h('p', { class: 'setup-foot' }, 'Everything is kept in ', h('code', { text: 'settings.json' }), ' in your own folder. Nothing is sent anywhere else.')),
      h('ol', { class: 'steps' },
        h('li', null, h('strong', { text: 'Add an IPTV provider' }), h('span', { text: 'The server URL, username and password your provider gave you.' })),
        h('li', null, h('strong', { text: 'Connect the VPN' }), h('span', { text: 'Pick your VPN service and paste its WireGuard key.' })),
        h('li', null, h('strong', { text: 'Choose a player login' }), h('span', { text: 'The username and password your apps use to reach Coaxial.' }))));
  }

  function renderSettings() {
    var root = $('#settings-root');
    root.textContent = ''; combos = [];
    if (S.failed) {
      var retry = h('button', { type: 'button', class: 'btn' }, 'Try again');
      retry.addEventListener('click', loadSettings);
      root.appendChild(h('div', { class: 'card load-fail' }, h('p', { class: 'empty-title', text: 'Could not load settings' }),
        h('p', { class: 'empty-text', text: 'Coaxial did not answer. Check that the container is running.' }), retry));
      return;
    }
    if (!S.cur) { root.appendChild(h('div', { class: 'set-skel skeleton' })); return; }
    if (!S.socks && !S.base.providers.length && !S.setup) { root.appendChild(setupPanel()); return; }

    var m = S.cur, v = m.vpn, wg = v.type === 'wireguard';
    function placeHint(has) { return has ? 'Pick from the list or type. Leave empty for any.' : 'Comma separated. Leave empty for any.'; }
    var addBtn = h('button', { type: 'button', class: 'btn dashed', id: 'add-provider', html: icon('plus') }, m.providers.length ? 'Add another provider' : 'Add a provider');
    addBtn.addEventListener('click', addProvider);

    add(root, [
      S.socks ? section('SOCKS5 proxy', S.native ? 'Coaxial runs as a SOCKS5 proxy (chosen in coaxial setup): no IPTV providers and no player login.' : 'Coaxial runs as a SOCKS5 proxy (MODE=socks5 in the .env file): no IPTV providers and no player login.',
        h('div', { class: 'note', html: icon('info') }, h('span', null, 'Set your app\'s proxy to ', h('code', { text: socksURL(S.socks) }),
          '. No username or password. The port speaks SOCKS5 only: an app set to http:// or https:// is refused, and the log says why. Every connection leaves through the VPN below. Once no traffic has gone through for a while, Coaxial checks the servers and keeps the VPN on the fastest one. ' + (S.native ? 'The port is set in coaxial setup.' : 'The port is SOCKS_PORT in the .env file, and Docker must publish it too: set PORT_1 to the same port.'))))
        : section('Providers', 'Your IPTV services. Each one gets its own local port, and Coaxial opens one connection per channel no matter how many devices watch.',
        m.providers.map(providerCard), addBtn),

      section('VPN', 'The tunnel every stream travels through. Changing anything here reconnects the VPN when you save.',
        h('div', { class: 'card panel' }, h('div', { class: 'grid' },
          combo({ label: 'VPN service', path: 'vpn.service_provider', mono: true, placeholder: 'protonvpn',
            options: function () { return vpnList('providers'); }, get: function () { return v.service_provider; }, set: function (x) { v.service_provider = x; syncCombos(); },
            hint: function (has) { return has ? 'Pick one or type the name your VPN service goes by.' : 'Type the name your VPN service goes by.'; } }),
          segmented({ label: 'Connection type', path: 'vpn.type', value: v.type || (S.native ? 'wireguard' : 'openvpn'), options: S.native ? [['wireguard', 'WireGuard']] : [['wireguard', 'WireGuard'], ['openvpn', 'OpenVPN']], set: function (x) { v.type = x; renderSettings(); refreshBar(); } }),
          wg ? field({ label: 'WireGuard private key', path: 'vpn.wireguard_private_key', value: v.wireguard_private_key, secret: true, isSet: v.wireguard_private_key_set, mono: true, span: true, set: function (x) { v.wireguard_private_key = x; } }) : null,
          wg ? field({ label: 'WireGuard addresses', path: 'vpn.wireguard_addresses', value: v.wireguard_addresses, mono: true, span: true, placeholder: '10.2.0.2/32', hint: 'The interface address from your VPN account.', set: function (x) { v.wireguard_addresses = x; } }) : null,
          !wg ? field({ label: 'OpenVPN username', path: 'vpn.openvpn_user', value: v.openvpn_user, mono: true, hint: 'The OpenVPN username from your VPN account. It is often not your account email.', set: function (x) { v.openvpn_user = x; } }) : null,
          !wg ? field({ label: 'OpenVPN password', path: 'vpn.openvpn_password', value: v.openvpn_password, secret: true, isSet: v.openvpn_password_set, mono: true, set: function (x) { v.openvpn_password = x; } }) : null,
          combo({ label: 'Server countries', path: 'vpn.server_countries', multi: true, placeholder: 'Any',
            options: function () { return vpnList('countries'); }, get: function () { return v.server_countries; }, set: function (x) { v.server_countries = x; loadServers(); }, hint: placeHint }),
          combo({ label: 'Server cities', path: 'vpn.server_cities', multi: true, placeholder: 'Any',
            options: function () { return vpnList('cities'); }, get: function () { return v.server_cities; }, set: function (x) { v.server_cities = x; loadServers(); }, hint: placeHint }),
          combo({ label: 'Server regions', path: 'vpn.server_regions', multi: true, placeholder: 'Any',
            options: function () { return vpnList('regions'); }, get: function () { return v.server_regions; }, set: function (x) { v.server_regions = x; loadServers(); },
            hint: function (has) { return has ? 'Pick from the list or type. Leave empty for any.' : 'Only some services have regions. Leave empty for any.'; } }),
          combo({ label: 'Servers by hostname', path: 'vpn.server_hostnames', multi: true, mono: true, placeholder: 'Any',
            options: function () { return vpnList('hostnames'); }, get: function () { return v.server_hostnames; }, set: function (x) { v.server_hostnames = x; },
            hint: function (has) { return has ? 'The servers in the places picked above. Leave empty for any.' : 'Comma separated. Leave empty for any.'; } }),
          combo({ label: 'Servers by name', path: 'vpn.server_names', multi: true, mono: true, placeholder: 'Any', span: true,
            options: function () { return vpnList('names'); }, get: function () { return v.server_names; }, set: function (x) { v.server_names = x; },
            hint: function (has) { return (has ? 'For services that name their servers.' : 'Only some services name their servers.') + ' Pick a city and leave both server boxes empty, and Coaxial pings every server in that city and keeps you on the closest healthy one.'; } }),
          serverRow()))),

      section('Extra VPN variables', 'Anything else the built-in VPN client understands, passed straight through as environment variables.', extraEditor()),

      S.socks ? null : section('Player login', 'The username and password your TV apps use to connect to Coaxial. This is separate from your provider logins.',
        h('div', { class: 'card panel' }, h('div', { class: 'grid' },
          field({ label: 'Username', path: 'player.user', value: m.player.user, set: function (x) { m.player.user = x; } }),
          field({ label: 'Password', path: 'player.password', value: m.player.password, secret: true, isSet: m.player.password_set, set: function (x) { m.player.password = x; } })))),

      section('Web interface', 'Where this page is served, and how much goes into the container\'s log.',
        h('div', { class: 'card panel' }, h('div', { class: 'grid' },
          field({ label: 'Port', path: 'ui.port', value: m.ui.port, numeric: true, mono: true, placeholder: '8195', hint: S.native ? 'After a change, this page is served on the new port only: open it there.' : 'Docker must open it too: UI_PORT in the .env file. After a change, this page is served on the new port only: open it there.', set: function (x) { m.ui.port = x; } }),
          logLevelField(m))))
    ]);
    paintErrors(); paintServers();
    paintPortWarn();
  }

  async function loadSettings() {
    S.failed = false;
    try {
      var r = await api('GET', '/api/settings');
      if (!r.ok || !r.data) throw new Error('bad settings');
      S.base = normalize(r.data); S.cur = clone(S.base); S.problem = r.data.problem || '';
      S.socks = r.data.mode === 'socks5' ? r.data.socks_port : 0;
      S.native = !!r.data.native; S.ports = r.data.ports || [];
      S.errors = {}; S.general = [];
    } catch (e) {
      S.failed = true;
    }
    renderSettings(); refreshBar();
  }

  function localCheck() {
    var errs = [], seen = {};
    function port(path, val) {
      var n = portOut(val);
      if (typeof n !== 'number' || n < 1 || n > 65535) errs.push({ field: path, message: 'Enter a port from 1 to 65535.' });
    }
    S.cur.providers.forEach(function (p, i) {
      port('providers[' + i + '].port', p.port);
      // How many connections were bought: needed, as Coaxial asks for it too.
      var c = String(p.connections).trim(), cn = portOut(c);
      if (!c) errs.push({ field: 'providers[' + i + '].connections', message: 'Enter how many connections you bought.' });
      else if (typeof cn !== 'number' || cn < 1 || cn > 999) errs.push({ field: 'providers[' + i + '].connections', message: 'Enter a whole number from 1 to 999.' });
      // Advanced options: only what is on is checked, as Coaxial does.
      var a = p.advanced, at = 'providers[' + i + '].advanced.';
      Object.keys(ADV_NUM).forEach(function (k) {
        var r = ADV_NUM[k], v = String(a[k]).trim();
        if (!a[r[3]]) return;
        var n = portOut(v);
        if (typeof n !== 'number' || n < r[0] || n > r[1]) errs.push({ field: at + k, message: 'Enter a whole number from ' + r[0] + ' to ' + r[1] + '.' });
      });
      if (a.send_app_name) {
        var name = a.app_name.trim();
        if (!name) errs.push({ field: at + 'app_name', message: 'Type the app name to send, or turn this off.' });
        else if (!/^[\x20-\x7e]+$/.test(name)) errs.push({ field: at + 'app_name', message: 'Use plain letters, digits, spaces and punctuation only.' });
        else if (name.length > 200) errs.push({ field: at + 'app_name', message: 'Keep it to 200 characters or fewer.' });
      }
    });
    port('ui.port', S.cur.ui.port);
    S.cur.vpn.extra.forEach(function (row, i) {
      var k = row.k.trim();
      if (!k && row.v.trim()) errs.push({ field: 'vpn.extra[' + i + ']', message: 'Give this variable a name.' });
      else if (k && seen[k]) errs.push({ field: 'vpn.extra[' + i + ']', message: k + ' is listed twice.' });
      seen[k] = 1;
    });
    return errs;
  }

  // A port typed here is only reachable if Docker publishes it. The page cannot see Docker's settings, so
  // after a save it tries each provider's port from this browser and says so when one does not answer.
  var portCheck = 0;
  function reach(port) {
    var ctl = new AbortController(), t = setTimeout(function () { ctl.abort(); }, 2500);
    return fetch(location.protocol + '//' + location.hostname + ':' + port + '/healthz', { mode: 'no-cors', cache: 'no-store', signal: ctl.signal })
      .then(function () { clearTimeout(t); return true; }, function () { clearTimeout(t); return false; });
  }
  async function checkPorts(seconds) {
    var mine = ++portCheck, until = Date.now() + seconds * 1000, bad = [];
    S.portWarn = {}; paintPortWarn();
    for (;;) {
      bad = [];
      var list = (S.base && S.base.providers) || [];
      for (var i = 0; i < list.length; i++) {
        if (!list[i].port) continue;
        if (!(await reach(list[i].port))) bad.push(String(list[i].port));
        if (mine !== portCheck) return;
      }
      if (!bad.length || Date.now() > until) break;
      await new Promise(function (r) { setTimeout(r, 1500); });
      if (mine !== portCheck) return;
    }
    if (bad.length) { // the proxy waits for the VPN: until it is up no port answers, whatever Docker publishes
      var now = null;
      try { now = (await api('GET', '/api/status')).data; } catch (e) { /* not known: warn as below */ }
      if (mine !== portCheck) return;
      if (now && now.vpn && !now.vpn.up) {
        toast('Saved, but the VPN has not connected, so no provider answers yet. ' + (downReason(now) || 'The container log has the reason.'), true);
        return;
      }
    }
    S.portWarn = {}; bad.forEach(function (p) { S.portWarn[p] = 1; });
    paintPortWarn();
    if (bad.length) toast('Saved, but port ' + bad.join(', ') + (bad.length > 1 ? ' do' : ' does') + ' not answer from this browser. ' + (S.native ? 'Another program may be using ' + (bad.length > 1 ? 'them' : 'it') + ', or a firewall blocks ' + (bad.length > 1 ? 'them' : 'it') + '.' : 'Docker is probably not publishing ' + (bad.length > 1 ? 'them' : 'it') + '.'), true);
  }
  function paintPortWarn() {
    document.querySelectorAll('.port-warn').forEach(function (n) { n.remove(); });
    var warn = S.portWarn || {};
    document.querySelectorAll('.pcard').forEach(function (card, i) {
      var p = S.cur && S.cur.providers[i];
      if (!p || !warn[String(p.port)]) return;
      card.appendChild(S.native ? h('div', { class: 'note port-warn', html: icon('alert') }, h('span', null,
        'Port ' + p.port + ' does not answer from this browser. Another program may be using it, or a firewall on this machine blocks it.'))
        : h('div', { class: 'note port-warn', html: icon('alert') }, h('span', null,
        'Port ' + p.port + ' does not answer from this browser. If Docker has not opened it, add a line such as ',
        h('code', { text: 'PORT_3=' + p.port }), ' (the next free PORT_n) to the ', h('code', { text: '.env' }), ' file next to your compose file, or ',
        h('code', { text: '-p ' + p.port + ':' + p.port }), ' to docker run, then recreate the container.')));
    });
  }

  async function save() {
    if (S.saving || !isDirty()) return;
    var errs = localCheck();
    if (errs.length) { setErrors(errs); return; }
    var vpnToo = vpnChanged();
    S.saving = true; S.errors = {}; S.general = []; paintErrors(); refreshBar();
    // Ports that are new: ask Coaxial to listen there for a moment and try them from this browser first.
    var had = {}, shut = [];
    ((S.base && S.base.providers) || []).forEach(function (p) { had[String(p.port)] = 1; });
    for (var pi = 0; pi < S.cur.providers.length; pi++) {
      var port = String(S.cur.providers[pi].port || '').trim();
      if (!/^[1-9][0-9]{0,4}$/.test(port) || had[port]) continue;
      try {
        var t = await api('POST', '/api/port/try?port=' + port);
        if (t.ok && !(await reach(port)) && !(await reach(port))) shut.push({ field: 'providers[' + pi + '].port',
          message: S.native ? 'Port ' + port + ' does not answer from this browser: a firewall on this machine may block it. Allow it, then save again.' : 'Port ' + port + ' is not opened by Docker. Add a line such as PORT_3=' + port + ' (the next free PORT_n) to the .env file next to your compose file (or -p ' + port + ':' + port + ' to docker run), recreate the container, then save again.' });
      } catch (e) { /* the check could not run: let the save go on, the check after saving still warns */ }
    }
    // The page's own port: after saving, the page moves there. If Docker does not open it, the page would be
    // out of reach, so it is tried first in the same way.
    var uiNew = String(S.cur.ui.port || '').trim(), uiOld = String((S.base && S.base.ui && S.base.ui.port) || '').trim();
    if (/^[1-9][0-9]{0,4}$/.test(uiNew) && uiNew !== uiOld) {
      try {
        var u = await api('POST', '/api/port/try?port=' + uiNew);
        if (u.ok && !(await reach(uiNew)) && !(await reach(uiNew))) shut.push({ field: 'ui.port',
          message: S.native ? 'Port ' + uiNew + ' does not answer from this browser, so this page could not be reached there: a firewall on this machine may block it.' : 'Port ' + uiNew + ' is not opened by Docker, so this page could not be reached there. Set UI_PORT=' + uiNew + ' in the .env file next to your compose file (or -p ' + uiNew + ':' + uiNew + ' to docker run), recreate the container, then save again.' });
      } catch (e) { /* the check could not run */ }
    }
    if (shut.length) { S.saving = false; setErrors(shut); return; }
    try {
      var r = await api('PUT', '/api/settings', payload(S.cur));
      S.saving = false;
      if (r.ok) {
        S.setup = false;
        await loadSettings();
        var rs = r.data && r.data.restarting;
        toast(vpnToo ? 'Saved. The proxy is restarting and the VPN is reconnecting.' : rs && !rs.proxy ? 'Saved. Nothing had to restart.' : 'Saved. The proxy is restarting.');
        if (/^[1-9][0-9]{0,4}$/.test(uiNew) && uiNew !== uiOld) { // (this address stops answering in a moment)
          toast('Saved. This page now answers at ' + location.protocol + '//' + location.hostname + ':' + uiNew + '/ only. Open it there.');
          return;
        }
        checkPorts(vpnToo ? 45 : 20);
      } else if (r.status === 400 && r.data && r.data.errors && r.data.errors.length) {
        setErrors(r.data.errors);
      } else {
        S.general = ['Coaxial answered with an error (' + r.status + '). Nothing was saved.'];
        refreshBar();
      }
    } catch (e) {
      S.saving = false;
      S.general = ['Could not reach Coaxial. Nothing was saved.'];
      refreshBar();
    }
  }

  function discard() {
    S.cur = clone(S.base); S.errors = {}; S.general = []; S.setup = false;
    renderSettings(); refreshBar();
  }

  // ---------- Test VPN ----------
  // One test at a time, run in Coaxial (vpntest.go): the provider's channel list, the channel typed next to the
  // button or else one picked at random, 3 minutes of it through the VPN, and pings to the VPN server. The page
  // says all of that before it starts.
  var vt = { data: null, timer: null, asking: false, want: {}, live: '', enter: '', asked: false }; // want: the channel in each provider's field (by port); live: the provider whose run this page saw under way; enter: the field Enter went down in
  var VT_STEP = { pending: 'Waiting\u2026', scanning: 'Fetching the channel list through your VPN\u2026', streaming: 'Playing a channel through your VPN\u2026',
    done: 'Done.', failed: 'The test could not finish.', stopped: 'The test stopped.' };
  var VT_VERDICT = { good: 'This channel played well through your VPN.', fair: 'This channel played through your VPN, with some weak spots.',
    poor: 'This channel did not play well through your VPN.',
    failed: 'The test could not be completed: your VPN server does not answer pings, so it cannot be tested accurately.' };
  function vtRunning(t) { return !!t && (t.step === 'pending' || t.step === 'scanning' || t.step === 'streaming'); }
  // A run that finishes while this page is open leaves its channel in that provider's channel field, so pressing
  // the button again repeats the same channel. Only then: a result that was already there when the page was
  // opened or loaded again fills nothing, and a field cleared or typed over afterwards stays as the user left it.
  function vtKeepChannel(t) {
    if (vtRunning(t)) { vt.live = String(t.port); return; } // (a run seen under way)
    if (!t || !vt.live) return;
    if (t.step === 'done' && t.channel && String(t.port) === vt.live) vt.want[t.port] = String(t.channel);
    vt.live = '';
  }
  async function pollTest() {
    clearTimeout(vt.timer);
    if (route() !== 'test' || vt.asking) return; // (one chain of looks at a time)
    vt.asking = true;
    try {
      var r = await api('GET', '/api/vpntest');
      vt.data = r.ok && r.data ? r.data.test : null;
      vtKeepChannel(vt.data);
    } catch (e) { /* keep the last */ }
    vt.asking = false;
    renderTest();
    clearTimeout(vt.timer);
    if (route() === 'test') vt.timer = setTimeout(pollTest, vtRunning(vt.data) ? 1500 : 6000);
  }
  async function startTest(p, btn) {
    var want = (vt.want[p.port] || '').trim().replace(/^#\s*/, ''); // ("#123", as the page prints a channel, is channel 123)
    if (vt.asked) return; // (one question at a time)
    vt.asked = true;
    var go;
    try { go = await vtAsk(p, want, btn); } finally { vt.asked = false; }
    if (!go) return;
    btn.disabled = true;
    try {
      var r = await api('POST', '/api/vpntest?port=' + encodeURIComponent(p.port) + (want ? '&channel=' + encodeURIComponent(want) : ''));
      if (!r.ok) toast((r.data && r.data.message) || 'The test could not start.', true);
      else vt.live = String(p.port); // (its channel goes into the field when it ends)
    } catch (e) { toast('Could not reach Coaxial.', true); }
    btn.disabled = false;
    pollTest();
  }
  function vtAsk(p, want, btn) {
    return ask('Test your VPN with ' + p.name + '?',
      ['This fetches ' + p.name + '\u2019s list of channels: one login and the list, through your VPN.',
        want ? 'It looks in that list for the channel in the field next to the button (\u201c' + want + '\u201d: a channel\u2019s number, or part of its name; the first one by number if several fit) and plays it through your VPN for 3 minutes, measuring how steadily the video arrives. If no channel fits, or the channel does not play, the test says so and plays nothing else.'
          : 'It picks one channel at random from that list (another if it does not play) and plays it through your VPN for 3 minutes, measuring how steadily the video arrives.',
        'That uses one line of your ' + p.name + ' account for 3 minutes. Make sure nothing else is watching or recording on ' + p.name + ': the test will not start if something is, and stops at once if something starts.',
        'Coaxial can only see what goes through it. If a device uses ' + p.name + ' directly, not through Coaxial, the test may cut it off or be refused.',
        'The channel is played as MPEG-TS, whatever this provider\u2019s Live format is set to.',
        'No server check, server move or VPN update runs during the test. If one is under way, the test waits for it.',
        'At the same time it pings your VPN server 100 times.',
        'Nothing is sent to your provider outside the VPN.'],
      'Run the test', '', btn);
  }
  function renderTest() {
    var root = $('#test-root');
    if (!root) return;
    // (The page is drawn again at every look: a channel field being typed in keeps its place.)
    var typing = document.activeElement, held = null;
    if (typing && typing.classList && typing.classList.contains('vt-want') && root.contains(typing)) {
      held = { port: typing.dataset.port, from: typing.selectionStart, to: typing.selectionEnd };
    }
    root.textContent = '';
    if (!S.base) { root.appendChild(h('div', { class: 'card vt-intro' }, h('p', { text: 'Loading\u2026' }))); return; }
    var provs = S.base.providers || [];
    if (!provs.length) {
      root.appendChild(h('div', { class: 'card vt-intro' }, h('p', { text: 'Add a provider in Settings first: the test runs against your provider.' })));
      return;
    }
    root.appendChild(h('div', { class: 'card vt-intro' },
      h('p', { text: 'A VPN can look fast in a speed test and still freeze live TV. What matters is whether video keeps arriving steadily from your provider, minute after minute. This test checks that against your real provider, through your VPN:' }),
      h('ul', null,
        h('li', { text: 'Video kept ahead of real time: the most important one. Players freeze when delivery falls behind and their buffer runs dry. A channel can arrive with a head start or with none (one nobody was watching often starts with none); that is the provider\u2019s side, so a small head start is not marked down: falling behind real time is.' }),
        h('li', { text: 'Silences: stretches with nothing arriving. Providers pause between parts; a silence counts when it used up the video in hand, or lasted 20 seconds or more (most players give up on a connection by then).' }),
        h('li', { text: 'Speed against what the channel needs: marked only when the channel arrived slower than it plays. How long the first video took is shown too; that is mostly the provider and the channel (one nobody was watching takes longer to start).' }),
        h('li', { text: 'Lost pings and jitter to your VPN server.' })),
      h('p', { class: 'vt-note', text: 'The test sees one channel through your VPN, so it cannot always tell the provider from the VPN: it says what arrived and what that usually means. One channel can have a bad moment of its own. If a result surprises you, run the test again: after a run, while this page stays open, the field next to the button holds that channel\u2019s number, so pressing the button repeats the same channel (a channel that was just played often starts faster and with more of a head start). Clear the field for one picked at random, or type a channel\u2019s number or part of its name to test a channel you know.' })));
    var t = vt.data, busy = vtRunning(t);
    provs.forEach(function (p) {
      var mine = t && String(t.port) === String(p.port);
      var btn = h('button', { type: 'button', class: 'btn primary', text: mine && busy ? 'Testing\u2026' : 'Run the test' });
      btn.disabled = busy;
      btn.addEventListener('click', function () { startTest(p, btn); });
      var want = h('input', { type: 'text', class: 'input vt-want', maxlength: '100', autocomplete: 'off', spellcheck: 'false',
        placeholder: 'Any channel', 'aria-label': 'Channel to test on ' + p.name + ': its number or part of its name. Empty: one picked at random.',
        title: 'A channel\u2019s number or part of its name. Empty: one picked at random.' });
      want.dataset.port = p.port;
      want.value = vt.want[p.port] || '';
      want.disabled = busy;
      want.addEventListener('input', function () { vt.want[p.port] = want.value; });
      // Enter in the field asks as the button does. The question opens when the key is let go, and a key held
      // down is not taken again: the press that opens the question must never be the one that answers it.
      want.addEventListener('keydown', function (e) {
        if (e.key !== 'Enter') return;
        e.preventDefault();
        if (!e.repeat && !btn.disabled) vt.enter = String(p.port);
      });
      want.addEventListener('keyup', function (e) {
        if (e.key !== 'Enter' || vt.enter !== String(p.port)) return;
        vt.enter = '';
        e.preventDefault();
        if (!btn.disabled) startTest(p, btn);
      });
      if (held && String(held.port) === String(p.port) && !busy) held.el = want;
      var card = h('div', { class: 'card vt-card' }, h('div', { class: 'vt-top' }, h('span', { class: 'prov-name', text: p.name }),
        h('span', { class: 'vt-go' }, want, btn)));
      if (mine) {
        var step = (t.step === 'pending' && t.note) ? t.note : (VT_STEP[t.step] || t.step);
        if (t.step === 'streaming' && t.channel) {
          step = 'Playing ' + (t.channel_name || 'channel') + ' (#' + t.channel + ') through your VPN: ' + Math.floor(t.elapsed || 0) + ' s of 180, ' + (t.mb || 0) + ' MB.';
        }
        if (t.step === 'scanning' && t.channels) step = t.channels + ' channels found.';
        card.appendChild(h('p', { class: 'vt-step', text: step }));
        if (t.step === 'streaming') {
          var bar = h('div', { class: 'vt-bar' }, h('span'));
          bar.firstChild.style.width = Math.min(100, (t.elapsed || 0) / 1.8) + '%';
          card.appendChild(bar);
        }
        if (t.tried && t.tried.length) card.appendChild(h('p', { class: 'vt-note', text: 'Did not play, so another was picked: ' + t.tried.join(', ') + '.' }));
        if (t.note && t.step !== 'pending') card.appendChild(h('p', { class: 'vt-note', text: t.note }));
        if (t.want && t.channel && t.matched > 1) card.appendChild(h('p', { class: 'vt-note', text: t.matched + ' channels have \u201c' + t.want + '\u201d in their names. The first one by number was used: ' + (t.channel_name || 'channel') + ' (#' + t.channel + ').' }));
        if (t.step === 'done') {
          card.appendChild(h('p', { class: 'vt-verdict', 'data-v': t.verdict, text: VT_VERDICT[t.verdict] || '' }));
          var ul = h('ul', { class: 'vt-checks' });
          (t.checks || []).forEach(function (c) {
            ul.appendChild(h('li', null, h('i', { class: 'vt-mark', 'data-l': c.level }), h('div', null, h('b', { text: c.name }), h('span', { text: c.text }))));
          });
          card.appendChild(ul);
          card.appendChild(h('p', { class: 'vt-note', text: 'Channel: ' + (t.channel_name || '') + ' (#' + t.channel + ') of ' + t.channels + (t.want ? ', the channel asked for' : ', picked at random') + ', ' + t.mb + ' MB in ' + Math.round(t.elapsed) + ' s.' }));
          if (String(vt.want[p.port] || '') === String(t.channel)) card.appendChild(h('p', { class: 'vt-note', text: 'The field next to the button now holds this channel\u2019s number: press Run the test to test the same channel again, or clear the field for one picked at random.' }));
          if (t.verdict !== 'failed') card.appendChild(h('p', { class: 'vt-note', text: 'This is what one channel did on its way through your VPN. The test cannot see the provider without the VPN, so a weak result can be the provider, the channel or the VPN: the same weak spot on several channels points to the VPN.' }));
        }
      }
      root.appendChild(card);
    });
    if (held && held.el) {
      held.el.focus();
      try { held.el.setSelectionRange(held.from, held.to); } catch (e) { /* (not every browser) */ }
    }
  }

  // ---------- routing ----------
  function route() { var r = location.hash.replace(/^#\/?/, ''); return r === 'settings' || r === 'test' ? r : 'status'; }
  function show() {
    var r = route();
    $('#view-status').hidden = r !== 'status';
    $('#view-settings').hidden = r !== 'settings';
    $('#view-test').hidden = r !== 'test';
    if (r === 'test') { renderTest(); pollTest(); }
    Array.prototype.forEach.call(document.querySelectorAll('[data-nav]'), function (a) {
      if (a.dataset.nav === r) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
    });
    document.title = (r === 'settings' ? 'Settings' : r === 'test' ? 'Test VPN' : 'Status') + ' \u00b7 Coaxial';
    if (r === 'status') startStatus(); else stopStatus();
    refreshBar();
    window.scrollTo(0, 0);
  }

  async function boot() {
    $('#save').addEventListener('click', save);
    $('#discard').addEventListener('click', discard);
    document.addEventListener('keydown', function (e) {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's' && route() === 'settings') { e.preventDefault(); save(); }
    });
    window.addEventListener('beforeunload', function (e) { if (isDirty()) { e.preventDefault(); e.returnValue = ''; } });
    window.addEventListener('hashchange', show);
    renderSettings();
    loadOptions();
    setInterval(paintServers, 30000);
    var fresh = !location.hash;
    if (!fresh) show();
    await loadSettings();
    if (route() === 'test') renderTest();
    // First run lands on Settings, where the setup panel is.
    if (fresh) {
      if (S.base && (S.socks ? !S.base.vpn.service_provider : !S.base.providers.length)) history.replaceState(null, '', '#/settings');
      show();
    }
  }

  if (params.has('mock')) {
    var tag = document.createElement('script');
    tag.src = 'mock.js'; tag.onload = boot; tag.onerror = boot;
    document.head.appendChild(tag);
  } else {
    boot();
  }
})();
