/* Laser Upload Dashboard
   Liest den Koordinations-Ordner "_laser-upload" im eigenen Drive (von den Agents geschrieben) und zeigt:
   Rechner, Projekte, Dateistatus, Abschlussprüfung. Läuft komplett im Browser, kein Server. */
(function () {
  'use strict';
  const C = window.LU_CONFIG;
  const API = 'https://www.googleapis.com/drive/v3/';
  const UP = 'https://www.googleapis.com/upload/drive/v3/';
  const FOLDER = 'application/vnd.google-apps.folder';
  const $ = (s, r = document) => r.querySelector(s);
  const app = $('#app');
  const S = { token: null, exp: 0, user: '', hub: null, sub: {}, projects: [], machines: [], manifests: {}, state: {}, checks: {}, cfg: null, filter: 'all', q: '', timer: null };

  // ---------------------------------------------------------------- helpers
  const esc = s => String(s == null ? '' : s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const qs = s => String(s).replace(/\\/g, '\\\\').replace(/'/g, "\\'");
  function size(b) { b = Number(b) || 0; if (b >= 1e12) return (b / 1e12).toFixed(2) + ' TB'; if (b >= 1e9) return (b / 1e9).toFixed(1) + ' GB'; if (b >= 1e6) return Math.round(b / 1e6) + ' MB'; return b + ' B'; }
  function ago(iso) { const s = (Date.now() - new Date(iso).getTime()) / 1000; if (!isFinite(s)) return '–'; if (s < 60) return 'gerade eben'; if (s < 3600) return Math.round(s / 60) + ' min'; if (s < 86400) return Math.round(s / 3600) + ' h'; return Math.round(s / 86400) + ' Tg.'; }
  const minutes = iso => (Date.now() - new Date(iso).getTime()) / 60000;
  async function pool(items, n, fn) { const out = new Array(items.length); let i = 0; await Promise.all(Array.from({ length: Math.min(n, items.length) }, async () => { while (i < items.length) { const k = i++; out[k] = await fn(items[k], k); } })); return out; }

  // ---------------------------------------------------------------- auth
  let tokenClient = null, pending = null;
  function initAuth() {
    if (!C.clientId) { $('#loginMsg').textContent = 'Noch nicht eingerichtet: in config.js fehlt die Web-Client-ID.'; $('#signin').disabled = true; return; }
    if (!window.google || !google.accounts) { setTimeout(initAuth, 200); return; }
    tokenClient = google.accounts.oauth2.initTokenClient({
      client_id: C.clientId, scope: 'https://www.googleapis.com/auth/drive', hosted_domain: C.domain, include_granted_scopes: true,
      callback: r => { if (r.error) { pending && pending.rej(new Error(r.error)); pending = null; return; }
        S.token = r.access_token; S.exp = Date.now() + (r.expires_in - 60) * 1000;
        sessionStorage.setItem('lu_tok', JSON.stringify({ t: S.token, e: S.exp })); pending && pending.res(); pending = null; },
      error_callback: e => { pending && pending.rej(new Error(e.type || 'Anmeldung abgebrochen')); pending = null; }
    });
    const saved = JSON.parse(sessionStorage.getItem('lu_tok') || 'null');
    if (saved && saved.e > Date.now()) { S.token = saved.t; S.exp = saved.e; start(); }
  }
  function getToken(prompt) { return new Promise((res, rej) => { pending = { res, rej }; tokenClient.requestAccessToken({ prompt: prompt || '' }); }); }
  async function api(path, opt = {}, retry = true) {
    if (!S.token || Date.now() > S.exp) await getToken('');
    const r = await fetch(path.startsWith('http') ? path : API + path, Object.assign({}, opt, { headers: Object.assign({ Authorization: 'Bearer ' + S.token }, opt.headers || {}) }));
    if (r.status === 401 && retry) { S.token = null; await getToken(''); return api(path, opt, false); }
    if (!r.ok) { const t = await r.text(); throw new Error('Drive ' + r.status + ': ' + t.slice(0, 200)); }
    return r;
  }
  const json = async (p, o) => (await api(p, o)).json();
  async function list(q, fields = 'id,name,mimeType,size,md5Checksum,modifiedTime', all = false) {
    let out = [], tok = '';
    do {
      const u = 'files?' + new URLSearchParams({ q, fields: 'nextPageToken,files(' + fields + ')', pageSize: '1000', supportsAllDrives: 'true', includeItemsFromAllDrives: 'true', ...(all ? { corpora: 'allDrives' } : {}), ...(tok ? { pageToken: tok } : {}) });
      const j = await json(u); out = out.concat(j.files || []); tok = j.nextPageToken || '';
    } while (tok);
    return out;
  }
  const children = (id, all) => list(`'${qs(id)}' in parents and trashed=false`, undefined, all);
  async function child(parent, name, folder) {
    const r = await list(`'${qs(parent)}' in parents and name='${qs(name)}' and trashed=false` + (folder ? ` and mimeType='${FOLDER}'` : ''), 'id,name,mimeType,modifiedTime', true);
    return r;
  }
  const readText = async id => (await api('files/' + id + '?alt=media&supportsAllDrives=true')).text();
  const readJson = async id => JSON.parse(await readText(id));
  async function writeJson(parent, name, obj) {
    const body = JSON.stringify(obj);
    const ex = await child(parent, name);
    if (ex.length) return api(UP + 'files/' + ex[0].id + '?uploadType=media', { method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body });
    const b = 'lu' + Math.random().toString(36).slice(2);
    const meta = JSON.stringify({ name, parents: [parent], mimeType: 'application/json' });
    return api(UP + 'files?uploadType=multipart', { method: 'POST', headers: { 'Content-Type': 'multipart/related; boundary=' + b },
      body: `--${b}\r\nContent-Type: application/json; charset=UTF-8\r\n\r\n${meta}\r\n--${b}\r\nContent-Type: application/json\r\n\r\n${body}\r\n--${b}--` });
  }
  async function mkdir(parent, name) {
    const ex = await child(parent, name, true); if (ex.length) return ex[0].id;
    const r = await json('files?fields=id', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name, mimeType: FOLDER, parents: [parent] }) });
    return r.id;
  }

  // ---------------------------------------------------------------- data
  async function loadHub() {
    if (!S.hub) {
      const h = await list(`name='${qs(C.hub)}' and 'root' in parents and mimeType='${FOLDER}' and trashed=false`, 'id,name');
      if (!h.length) return false;
      S.hub = h[0].id;
    }
    const top = await children(S.hub);
    for (const f of top) if (f.mimeType === FOLDER) S.sub[f.name] = f.id;
    const cfg = top.find(f => f.name === 'config.json');
    S.cfg = cfg ? await readJson(cfg.id).catch(() => null) : null;
    if (S.sub.machines) {
      const ms = (await children(S.sub.machines)).filter(f => f.name.endsWith('.json'));
      S.machines = (await pool(ms, 6, f => readJson(f.id).catch(() => null))).filter(Boolean);
    }
    if (S.sub.projects) {
      const ds = (await children(S.sub.projects)).filter(f => f.mimeType === FOLDER);
      S.projects = (await pool(ds, 6, async d => {
        const files = await children(d.id);
        const pj = files.find(f => f.name === 'project.json');
        if (!pj) return null;
        const p = await readJson(pj.id).catch(() => null); if (!p) return null;
        p._folder = d.id; p._files = files;
        p._manifestId = (files.find(f => f.name === 'manifest.json') || {}).id;
        const ck = files.find(f => f.name === 'check.json'); p._checkId = ck && ck.id; p._checkTime = ck && ck.modifiedTime;
        S.state[p.id] = parseState(files);
        return p;
      })).filter(Boolean).sort((a, b) => String(b.created).localeCompare(String(a.created)));
    }
    return true;
  }
  function parseState(files) {
    const done = {}, claims = {};
    for (const f of files) {
      let m = /^done-(\d+)\.json$/.exec(f.name); if (m) { done[+m[1]] = f; continue; }
      m = /^claim-(\d+)-(.+)\.json$/.exec(f.name);
      if (m) { const u = +m[1]; (claims[u] = claims[u] || []).push({ machine: m[2], time: f.modifiedTime, fresh: minutes(f.modifiedTime) < C.claimStaleMin }); }
    }
    return { done, claims };
  }
  async function manifest(p) {
    if (!S.manifests[p.id] && p._manifestId) S.manifests[p.id] = await readJson(p._manifestId);
    return S.manifests[p.id];
  }
  function unitStatus(p, u) {
    const st = S.state[p.id];
    if (st.done[u]) return { k: 'ok', label: 'fertig + geprüft' };
    const fr = (st.claims[u] || []).filter(c => c.fresh).sort((a, b) => a.time.localeCompare(b.time));
    if (fr.length) return { k: 'run', label: 'läuft auf ' + fr[0].machine, machine: fr[0].machine };
    if ((st.claims[u] || []).length) return { k: 'warn', label: 'unterbrochen (' + st.claims[u][0].machine + ' meldet sich nicht)' };
    return { k: 'open', label: 'fehlt noch' };
  }
  function projSummary(p, man) {
    const st = S.state[p.id]; let done = 0, run = 0, doneB = 0, runB = 0;
    const n = p.unitCount || 0;
    for (let u = 0; u < n; u++) {
      const s = unitStatus(p, u); const b = man ? Number(man.units[u].s) : (p.bytes / n);
      if (s.k === 'ok') { done++; doneB += b; } else if (s.k === 'run') { run++; runB += b; }
    }
    const active = [...new Set(Object.values(st.claims).flat().filter(c => c.fresh).map(c => c.machine))];
    return { done, run, n, doneB, runB, total: Number(p.bytes) || 1, active };
  }

  // ---------------------------------------------------------------- views
  function bar(s) { return `<div class="bar"><i class="b-ok" style="width:${(100 * s.doneB / s.total).toFixed(2)}%"></i><i class="b-run" style="width:${(100 * s.runB / s.total).toFixed(2)}%"></i></div>`; }
  function machineCards() {
    if (!S.machines.length) return '<p class="muted">Noch kein Rechner eingerichtet. Siehe „Rechner hinzufügen“.</p>';
    return '<div class="grid">' + S.machines.sort((a, b) => String(b.at).localeCompare(String(a.at))).map(m => {
      const age = minutes(m.at); const on = age < C.machineOnlineMin;
      const led = on ? (/lädt|prüft/.test(m.state) ? 'on' : 'idle') : '';
      return `<div class="card"><div class="row"><span class="led ${led}"></span><b>${esc(m.machine)}</b><span class="muted">${on ? esc(m.state) : 'offline seit ' + ago(m.at)}</span></div>
        ${on && m.projectName ? `<div class="muted" style="margin-top:6px">${esc(m.projectName)} · ${esc(m.detail)}</div>` : ''}
        ${on && m.speed ? `<div style="margin-top:4px;font-size:13px">${esc(m.speed)}</div>` : ''}
        <div class="muted" style="margin-top:6px;font-size:12px">Version ${esc(m.version)} · zuletzt ${ago(m.at)}</div></div>`;
    }).join('') + '</div>';
  }
  function home() {
    const open = S.projects.filter(p => projSummary(p).done < p.unitCount), fin = S.projects.filter(p => projSummary(p).done >= p.unitCount);
    const card = p => { const s = projSummary(p, S.manifests[p.id]); const ok = s.done >= s.n;
      return `<div class="card click" data-proj="${esc(p.id)}"><div class="row"><b>${esc(p.name)}</b>${ok ? '<span class="pill p-ok">komplett</span>' : s.active.length ? '<span class="pill p-run">läuft</span>' : '<span class="pill p-open">wartet</span>'}</div>
        ${bar(s)}<div class="muted">${size(s.doneB)} von ${size(p.bytes)} · ${s.done}/${s.n} Pakete · ${p.files} Dateien</div>
        ${s.active.length ? `<div class="muted">aktiv: ${s.active.map(esc).join(', ')}</div>` : ''}</div>`; };
    app.innerHTML = `<h1>Übersicht</h1><p class="sub">Aktualisiert sich alle 20 Sekunden.</p>
      <h2>Rechner</h2>${machineCards()}
      <h2>Laufende Projekte</h2>${open.length ? '<div class="grid">' + open.map(card).join('') + '</div>' : '<p class="muted">Keine. Neue Projekte legst du am Rechner mit der Quelle an (Laser Upload → „Neues Projekt“).</p>'}
      ${fin.length ? `<h2>Abgeschlossen</h2><div class="grid">${fin.map(card).join('')}</div>` : ''}`;
    app.querySelectorAll('[data-proj]').forEach(el => el.onclick = () => { location.hash = '#/p/' + el.dataset.proj; });
  }
  async function project(id) {
    const p = S.projects.find(x => x.id === id);
    if (!p) { app.innerHTML = '<a class="back" href="#/">← Übersicht</a><p>Projekt nicht gefunden.</p>'; return; }
    const man = await manifest(p).catch(() => null);
    const s = projSummary(p, man);
    const rows = [];
    if (man) for (const un of man.units) { const st = unitStatus(p, un.u); for (const f of un.f) rows.push({ p: f.p, s: f.s, u: un.u, st }); }
    const counts = { all: rows.length, open: 0, run: 0, ok: 0 }; rows.forEach(r => { if (r.st.k === 'ok') counts.ok++; else if (r.st.k === 'run') counts.run++; else counts.open++; });
    const filt = rows.filter(r => (S.filter === 'all' || (S.filter === 'open' ? (r.st.k === 'open' || r.st.k === 'warn') : r.st.k === S.filter)) && (!S.q || r.p.toLowerCase().includes(S.q.toLowerCase())));
    const ck = S.checks[p.id];
    const link = p.folderLink || ('https://drive.google.com/drive/folders/' + p.folderId);
    app.innerHTML = `<a class="back" href="#/">← Übersicht</a><h1>${esc(p.name)}</h1>
      <p class="sub">Ziel: <a href="${esc(link)}" target="_blank" rel="noopener">Kundenordner</a>${p.sub ? ' / ' + esc(p.sub) : ''} · angelegt von ${esc(p.createdBy)} · Quelle ${esc(p.source)}</p>
      <div class="grid"><div class="card"><div class="big">${(100 * s.doneB / s.total).toFixed(1)} %</div><div class="muted">${size(s.doneB)} von ${size(p.bytes)} fertig + geprüft</div>${bar(s)}</div>
        <div class="card"><div class="big">${counts.ok} / ${counts.all}</div><div class="muted">Dateien fertig · ${counts.run} laufen · ${counts.open} fehlen</div></div>
        <div class="card"><div class="big">${s.active.length}</div><div class="muted">Rechner aktiv${s.active.length ? ': ' + s.active.map(esc).join(', ') : ''}</div></div></div>
      <div class="tools"><button class="primary" id="final">Abschlussprüfung starten</button><span class="muted">vergleicht alle Dateien im Kundenordner mit der Liste: vorhanden, Größe, Prüfsumme, Duplikate</span></div>
      <div id="checkOut">${ck ? renderCheck(ck) : ''}</div>
      <div class="tools">${[['all', 'Alle'], ['open', 'Fehlt'], ['run', 'Läuft'], ['ok', 'Fertig']].map(([k, l]) => `<button class="chip ${S.filter === k ? 'on' : ''}" data-f="${k}">${l} (${counts[k]})</button>`).join('')}
        <input id="q" placeholder="Datei suchen" value="${esc(S.q)}"></div>
      ${man ? `<table><thead><tr><th>Datei</th><th class="num">Größe</th><th>Status</th><th class="num">Paket</th></tr></thead><tbody>
        ${filt.slice(0, 1500).map(r => `<tr><td class="path">${esc(r.p)}</td><td class="num">${size(r.s)}</td><td><span class="pill p-${r.st.k}">${esc(r.st.label)}</span></td><td class="num">${r.u + 1}</td></tr>`).join('')}
        </tbody></table>${filt.length > 1500 ? `<p class="muted">${filt.length - 1500} weitere, bitte Suche nutzen.</p>` : ''}` : '<p class="muted">Dateiliste wird geladen …</p>'}`;
    app.querySelectorAll('[data-f]').forEach(b => b.onclick = () => { S.filter = b.dataset.f; project(id); });
    const q = $('#q'); q.oninput = () => { S.q = q.value; clearTimeout(q._t); q._t = setTimeout(() => { project(id).then(() => { const n = $('#q'); n.focus(); n.setSelectionRange(n.value.length, n.value.length); }); }, 250); };
    $('#final').onclick = () => finalCheck(p);
    if (!ck && p._checkId) readJson(p._checkId).then(c => { S.checks[p.id] = c; const o = $('#checkOut'); if (o) o.innerHTML = renderCheck(c); }).catch(() => {});
  }
  function renderCheck(c) {
    if (c.running) return `<div class="result run"><b>Prüfe …</b> ${esc(c.running)}</div>`;
    const list = (t, a) => a.length ? `<p><b>${t} (${a.length})</b></p><ul>${a.slice(0, 300).map(x => `<li>${esc(x)}</li>`).join('')}</ul>` : '';
    const ok = !c.missing.length && !c.wrongSize.length && !c.wrongMd5.length && !c.dupes.length && !c.unitsOpen;
    return `<div class="result ${ok ? 'ok' : 'bad'}"><b>${ok ? 'Alles angekommen und geprüft.' : 'Noch nicht vollständig.'}</b>
      <span class="muted"> ${c.present} von ${c.total} Dateien im Kundenordner · ${c.md5ok} per Prüfsumme bestätigt · Stand ${new Date(c.at).toLocaleString('de-DE')} (${esc(c.by || '')})</span>
      ${c.unitsOpen ? `<p>${c.unitsOpen} Pakete sind noch nicht als fertig gemeldet.</p>` : ''}
      ${list('Fehlen im Kundenordner', c.missing)}${list('Falsche Größe', c.wrongSize)}${list('Prüfsumme weicht ab', c.wrongMd5)}${list('Doppelt vorhanden', c.dupes)}
      ${c.extra.length ? `<details><summary class="muted">${c.extra.length} zusätzliche Dateien im Kundenordner, die nicht zu diesem Projekt gehören</summary><ul>${c.extra.slice(0, 200).map(x => `<li>${esc(x)}</li>`).join('')}</ul></details>` : ''}</div>`;
  }
  async function finalCheck(p) {
    const out = $('#checkOut'); const btn = $('#final'); btn.disabled = true;
    const say = t => { out.innerHTML = renderCheck({ running: t }); };
    try {
      const man = await manifest(p);
      say('lese Prüfprotokolle der Rechner …');
      const st = S.state[p.id]; const md5 = {};
      const doneFiles = Object.values(st.done);
      await pool(doneFiles, 8, async f => { const d = await readJson(f.id).catch(() => null); if (d) for (const x of d.files || []) md5[x.p] = x.md5; });
      say('suche Zielordner …');
      let root = p.folderId;
      for (const seg of String(p.sub || '').split('/').filter(Boolean)) {
        const r = await child(root, seg, true);
        if (!r.length) { root = null; break; }
        root = r[0].id;
      }
      const remote = {};
      if (root) {
        let n = 0;
        const walk = async (id, prefix) => {
          const items = await children(id, true); n += items.length; say('lese Kundenordner … ' + n + ' Einträge');
          const sub = [];
          for (const it of items) { if (it.mimeType === FOLDER) sub.push([it.id, prefix + it.name + '/']); else (remote[prefix + it.name] = remote[prefix + it.name] || []).push(it); }
          await pool(sub, 6, ([i, pr]) => walk(i, pr));
        };
        await walk(root, '');
      }
      const c = { at: new Date().toISOString(), by: S.user, total: 0, present: 0, md5ok: 0, missing: [], wrongSize: [], wrongMd5: [], dupes: [], extra: [], unitsOpen: p.unitCount - Object.keys(st.done).length };
      const known = new Set();
      for (const un of man.units) for (const f of un.f) {
        c.total++; known.add(f.p);
        const r = remote[f.p];
        if (!r) { c.missing.push(f.p); continue; }
        c.present++;
        if (r.length > 1) c.dupes.push(f.p + ' (' + r.length + '×)');
        const x = r[0];
        if (Number(x.size) !== Number(f.s)) { c.wrongSize.push(f.p + ': ' + size(x.size) + ' statt ' + size(f.s)); continue; }
        if (md5[f.p] && x.md5Checksum) { if (md5[f.p] === x.md5Checksum) c.md5ok++; else c.wrongMd5.push(f.p); }
      }
      for (const k of Object.keys(remote)) if (!known.has(k)) c.extra.push(k);
      S.checks[p.id] = c;
      out.innerHTML = renderCheck(c);
      writeJson(p._folder, 'check.json', c).catch(() => {});
    } catch (e) { out.innerHTML = `<div class="result bad">Prüfung fehlgeschlagen: ${esc(e.message)}</div>`; }
    btn.disabled = false;
  }
  function setup() {
    const has = S.cfg && S.cfg.desktopClient && S.cfg.desktopClient.client_id;
    app.innerHTML = `<a class="back" href="#/">← Übersicht</a><h1>Rechner hinzufügen</h1>
      <ol class="steps">
        <li>${has ? '✓ Desktop-Client ist hinterlegt.' : 'Einmalig: Desktop-Client aus Google Cloud hinterlegen (unten).'}</li>
        <li>Auf dem neuen Rechner diese Seite öffnen und <button id="dl" ${has ? '' : 'disabled'}>LaserUpload-Setup.cmd herunterladen</button></li>
        <li>Die Datei doppelklicken. Sie installiert rclone (falls nötig) und Laser Upload, legt „Laser Upload“ auf den Desktop und öffnet Google zur Anmeldung. Dort das Laser-Studios-Konto wählen.</li>
        <li>Im Menü: <b>2</b> = neues Projekt (an dem Rechner mit der Quelle), <b>3</b> = bei einem Projekt mitmachen, <b>1</b> = hochladen.</li>
      </ol>
      <h2>Desktop-Client ${has ? 'ersetzen' : 'hinterlegen'}</h2>
      <p class="muted">Die JSON-Datei vom Desktop-Client („Laser Upload Agent“) hier hineinziehen oder den Inhalt einfügen. Sie wird nur in deinem Drive im Ordner ${esc(C.hub)} gespeichert, nicht auf GitHub.</p>
      <input type="file" id="jf" accept=".json,application/json"><textarea id="jt" placeholder='{"installed":{"client_id":"…","client_secret":"…"}}'></textarea>
      <div class="tools"><button class="primary" id="save">Speichern</button><span id="sm" class="muted"></span></div>`;
    $('#jf').onchange = async e => { const f = e.target.files[0]; if (f) $('#jt').value = await f.text(); };
    $('#save').onclick = async () => {
      try {
        const j = JSON.parse($('#jt').value); const k = j.installed || j.web || j;
        if (!k.client_id || !k.client_secret) throw new Error('client_id oder client_secret fehlt');
        $('#sm').textContent = 'speichere …';
        const cfg = Object.assign({}, S.cfg || {}, { desktopClient: { client_id: k.client_id, client_secret: k.client_secret }, updated: new Date().toISOString() });
        await writeJson(S.hub, 'config.json', cfg); S.cfg = cfg; setup(); $('#sm').textContent = 'gespeichert';
      } catch (e) { $('#sm').textContent = 'Fehler: ' + e.message; }
    };
    const dl = $('#dl'); if (dl) dl.onclick = () => {
      const k = S.cfg.desktopClient;
      const cmd = ['@echo off', 'rem Laser Upload Setup - installiert den Upload-Agent auf diesem Rechner.',
        'set "LU_CLIENT_ID=' + k.client_id + '"', 'set "LU_CLIENT_SECRET=' + k.client_secret + '"',
        'powershell -NoProfile -ExecutionPolicy Bypass -Command "[Net.ServicePointManager]::SecurityProtocol=3072; iex ((New-Object Net.WebClient).DownloadString(\'https://raw.githubusercontent.com/' + C.repo + '/main/docs/install.ps1\'))"',
        'pause', ''].join('\r\n');
      const a = document.createElement('a'); a.href = URL.createObjectURL(new Blob([cmd], { type: 'application/octet-stream' })); a.download = 'LaserUpload-Setup.cmd'; a.click();
    };
  }
  async function noHub() {
    app.innerHTML = `<h1>Noch nichts da</h1><p class="sub">Im Drive von ${esc(S.user)} gibt es den Ordner <code>${esc(C.hub)}</code> noch nicht. Er entsteht, sobald der erste Rechner eingerichtet ist, oder hier:</p>
      <button class="primary" id="mk">Ordner jetzt anlegen</button>`;
    $('#mk').onclick = async () => { const id = await mkdir('root', C.hub); S.hub = id; await mkdir(id, 'machines'); await mkdir(id, 'projects'); route(true); };
  }

  // ---------------------------------------------------------------- routing
  async function route(reload) {
    try {
      if (reload || !S.hub) { const ok = await loadHub(); if (!ok) { await noHub(); return; } }
      const h = location.hash || '#/';
      document.querySelectorAll('[data-nav]').forEach(a => a.classList.toggle('on', (h.startsWith('#/setup') ? 'setup' : 'home') === a.dataset.nav));
      if (h.startsWith('#/p/')) await project(decodeURIComponent(h.slice(4)));
      else if (h.startsWith('#/setup')) setup();
      else home();
    } catch (e) { app.innerHTML = `<div class="result bad">Fehler: ${esc(e.message)}</div>`; }
  }
  async function start() {
    try {
      const a = await json('about?fields=user(emailAddress,displayName)');
      S.user = a.user.emailAddress;
      if (!S.user.toLowerCase().endsWith('@' + C.domain)) { sessionStorage.removeItem('lu_tok'); S.token = null; $('#loginMsg').textContent = 'Nur Konten von ' + C.domain + ' haben Zugriff.'; return; }
      $('#who').textContent = S.user; $('#signout').hidden = false; $('#nav').hidden = false;
      await route(true);
      window.onhashchange = () => { if (!location.hash.startsWith('#/setup')) S.q = S.q; route(false); };
      clearInterval(S.timer);
      S.timer = setInterval(() => { if (document.hidden || location.hash.startsWith('#/setup') || document.activeElement && document.activeElement.id === 'q') return; route(true); }, 20000);
    } catch (e) { $('#loginMsg') ? $('#loginMsg').textContent = e.message : (app.innerHTML = `<div class="result bad">${esc(e.message)}</div>`); }
  }
  $('#signin').onclick = () => getToken('select_account').then(start).catch(e => { $('#loginMsg').textContent = e.message; });
  $('#signout').onclick = () => { if (S.token) google.accounts.oauth2.revoke(S.token, () => {}); sessionStorage.removeItem('lu_tok'); location.reload(); };
  window.addEventListener('load', initAuth);
})();
