'use strict';
const $ = id => document.getElementById(id);
const el = (tag, props = {}, ...kids) => { const e = Object.assign(document.createElement(tag), props); e.append(...kids); return e; };

let state = null;
let chosen = null;        // ausgewählte Pfade
let settings = false;
let shown = '';           // zuletzt gezeichneter Stand der Liste

async function call(path, body) {
  const r = await fetch('/local/' + path, body === undefined ? {} : { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
  const j = await r.json();
  if (!r.ok) throw new Error(j.error);
  return j;
}
const post = (path, body = {}) => call(path, body);

function showError(e) { $('error').textContent = e ? e.message : ''; $('error').hidden = !e; }
// Führt eine Aktion aus, sperrt solange den Knopf und zeigt Fehler an.
async function act(button, fn) {
  showError(null);
  if (button) button.disabled = true;
  try { await fn(); await update(); } catch (e) { showError(e); }
  if (button) button.disabled = false;
}

const number = (n, digits) => n.toLocaleString('de-DE', { minimumFractionDigits: digits, maximumFractionDigits: digits });
function size(b) {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let k = 0;
  while (b >= 1000 && k < 4) { b /= 1000; k++; }
  return number(b, k > 2 ? 1 : 0) + ' ' + units[k];
}
function duration(s) {
  if (s < 90) return 'etwa 1 Minute';
  if (s < 5400) return Math.round(s / 60) + ' Minuten';
  const h = s / 3600;
  return h < 48 ? number(h, h < 10 ? 1 : 0) + ' Stunden' : number(h / 24, 1) + ' Tage';
}
const date = t => new Date(t).toLocaleDateString('de-DE');
const plural = (n, one, many) => n.toLocaleString('de-DE') + ' ' + (n === 1 ? one : many);

function ask({ title, text, yes, input }) {
  $('askTitle').textContent = title; $('askText').textContent = text; $('askYes').textContent = yes;
  $('askInput').hidden = !input; $('askInput').value = '';
  const d = $('ask');
  d.returnValue = 'no';
  d.showModal();
  return new Promise(done => d.addEventListener('close', () => done(d.returnValue === 'yes' ? (input ? $('askInput').value : true) : null), { once: true }));
}

async function copy(text) {
  if (window.runtime?.ClipboardSetText) await window.runtime.ClipboardSetText(text);
  else await navigator.clipboard.writeText(text);
}

// ---------------------------------------------------------------- Auswahl
async function choose(paths) {
  if (!paths || !paths.length || !state?.loggedIn) return;
  chosen = paths; settings = false; showError(null);
  const last = paths[0].replace(/[\\/]+$/, '').split(/[\\/]/).pop();
  $('chosenName').textContent = paths.length === 1 ? last : plural(paths.length, 'Element', 'Elemente') + ' ausgewählt';
  $('chosenInfo').textContent = 'Dateien werden gezählt';
  $('days').value = String(state.days || 0);
  $('link').value = '';
  $('links').replaceChildren(...state.links.map(l => el('option', { value: l })));
  render();
  $('choose').scrollIntoView({ block: 'nearest' });
  try {
    const i = await post('inspect', paths);
    if (chosen === paths) $('chosenInfo').textContent = i.files ? plural(i.files, 'Datei', 'Dateien') + ', ' + size(i.bytes) : 'Keine Dateien gefunden';
  } catch (e) { if (chosen === paths) { showError(e); chosen = null; render(); } }
}
function start(button, target) {
  act(button, async () => {
    await post('start', { paths: chosen, target, link: target === 'drive' ? $('link').value.trim() : '', days: target === 'r2' ? Number($('days').value) : 0 });
    chosen = null;
  });
}

// ---------------------------------------------------------------- Liste
const TARGET = { r2: 'Cloudflare', drive: 'Google Drive' };

function jobButtons(j) {
  const b = [];
  const add = (label, fn, cls = '') => b.push(el('button', { textContent: label, className: cls, onclick: e => fn(e.currentTarget) }));
  const run = path => button => act(button, () => post('jobs/' + j.id + '/' + path));
  if (j.target === 'r2' && j.status !== 'deleting') {
    add('Link kopieren', async button => {
      try { await copy(j.link); button.textContent = 'Kopiert'; setTimeout(() => { shown = ''; render(); }, 1500); } catch (e) { showError(e); }
    }, 'primary');
  } else if (j.target === 'drive' && j.link) add('In Drive öffnen', button => act(button, () => post('open/' + j.id)), 'primary');
  if (j.status === 'open') {
    if (j.here?.running) add('Pause', run('pause'));
    else if (j.local) add(j.here?.error ? 'Noch einmal versuchen' : 'Fortsetzen', run('resume'));
    if (!j.here?.running) add(j.local ? 'Anderer Ordner' : 'Hier mitmachen', run('join'));
  }
  if (j.target === 'r2' && j.status !== 'deleting') {
    add(j.hasPassword ? 'Passwort ändern' : 'Passwort setzen', async button => {
      const p = await ask({ title: 'Passwort für den Kunden', text: 'Der Kunde muss es eingeben, bevor er herunterladen kann. Leer lassen für keinen Schutz.', yes: 'Speichern', input: true });
      if (p !== null) act(button, () => post('jobs/' + j.id + '/edit', { password: p }));
    });
  }
  if (j.status !== 'deleting') {
    const cloud = j.target === 'r2';
    add(cloud ? 'Bei Cloudflare löschen' : 'Aus Liste entfernen', async button => {
      const ok = await ask(cloud
        ? { title: '„' + j.name + '“ löschen?', text: 'Die Dateien bei Cloudflare werden endgültig gelöscht und der Downloadlink geht nicht mehr. Deine Originale bleiben.', yes: 'Löschen' }
        : { title: '„' + j.name + '“ entfernen?', text: 'Der Eintrag verschwindet hier. Die Dateien in Google Drive bleiben.', yes: 'Entfernen' });
      if (ok) run('delete')(button);
    }, 'plain danger');
  }
  return b;
}

function jobText(j) {
  const lines = [];
  const h = j.here;
  if (j.status === 'deleting') return [['Wird bei Cloudflare gelöscht.', '']];
  if (j.status === 'preparing') return [['Wird auf ' + j.createdBy + ' vorbereitet.', '']];
  if (j.status === 'done') {
    const t = ['Fertig am ' + date(j.doneAt), plural(j.files, 'Datei', 'Dateien'), size(j.bytes)];
    if (j.expiresAt) t.push('wird am ' + date(j.expiresAt) + ' gelöscht');
    return [[t.join(', '), 'ok']];
  }
  const t = [size(j.bytesDone) + ' von ' + size(j.bytes)];
  if (h?.running && h.speed > 20000 && !h.note) {
    t.push(number(h.speed * 8 / 1e6, h.speed > 1.25e6 ? 0 : 1) + ' Mbit/s', 'noch ' + duration((j.bytes - j.bytesDone) / h.speed));
  } else if (j.paused) t.push('pausiert');
  lines.push([t.join(', '), '']);
  if (h?.error) lines.push([h.error, 'bad']);
  else if (h?.running && h.note) lines.push([h.note, '']);
  if (!h?.running && j.active.length) lines.push(['Läuft gerade auf ' + j.active.join(' und '), '']);
  if (h?.running && h.missing) lines.push([plural(h.missing, 'Datei liegt', 'Dateien liegen') + ' nicht auf diesem Rechner. Dafür muss der andere Rechner laufen.', '']);
  for (const p of h?.problems || []) lines.push([p, 'bad']);
  return lines;
}

function jobRow(j) {
  const pct = j.status === 'done' ? 100 : j.bytes ? Math.min(100, 100 * j.bytesDone / j.bytes) : 0;
  const bar = el('div', { className: 'bar' + (j.status === 'done' ? ' ok' : ''), role: 'progressbar', ariaValueNow: String(Math.floor(pct)), ariaLabel: j.name }, el('i'));
  bar.firstChild.style.width = pct.toFixed(2) + '%';
  return el('article', { className: 'job' },
    el('div', { className: 'line' }, el('h3', { textContent: j.name }), el('span', { className: 'where', textContent: TARGET[j.target] })),
    bar, ...jobText(j).map(([textContent, className]) => el('p', { textContent, className })),
    el('div', { className: 'buttons' }, ...jobButtons(j)));
}

function prepRow(p) {
  const kids = [el('div', { className: 'line' }, el('h3', { textContent: p.name }), el('span', { className: 'where', textContent: TARGET[p.target] })),
    el('p', { textContent: p.error || p.step, className: p.error ? 'bad' : '' })];
  if (p.error) kids.push(el('div', { className: 'buttons' }, el('button', { textContent: 'Schließen', onclick: e => act(e.currentTarget, () => post('dismiss/' + p.key)) })));
  return el('article', { className: 'job' }, ...kids);
}

// ---------------------------------------------------------------- Einstellungen
let googleNames = null;
async function openSettings() {
  settings = true; chosen = null; googleNames = null; shown = ''; showError(null); render();
  try { googleNames = await call('google'); } catch (e) { googleNames = []; }
  shown = ''; render();
}
function renderSettings() {
  $('googleState').textContent = state.google ? 'Verbunden als ' + state.google + '. Gilt für alle deine Rechner.'
    : 'Noch nicht verbunden. Einmal verbinden reicht, danach geht es auf allen deinen Rechnern ohne Google-Anmeldung.';
  const verb = state.google ? 'Neu verbinden' : 'Verbinden';
  $('googleButtons').replaceChildren(
    ...(googleNames || []).map((n, k) => el('button', { textContent: verb + ' über rclone „' + n + '“', className: k || state.google ? '' : 'primary', onclick: e => act(e.currentTarget, () => post('google/import/' + encodeURIComponent(n))) })),
    el('button', { textContent: 'Bei Google anmelden (zuerst JSON-Datei des Desktop-Clients wählen)', onclick: e => act(e.currentTarget, () => post('google/login')) }));
  $('devices').replaceChildren(...(state.devices || []).map(d => {
    const own = d.id === state.device;
    const li = el('li', {}, el('span', { textContent: d.name + (own ? ' (dieser Rechner)' : ', zuletzt aktiv am ' + date(d.seen)) }));
    if (!own) li.append(el('button', { textContent: 'Entfernen', className: 'plain danger', onclick: async e => {
      const button = e.currentTarget;
      if (await ask({ title: d.name + ' entfernen?', text: 'Dieser Rechner braucht danach wieder das Passwort.', yes: 'Entfernen' })) act(button, () => post('devices/' + d.id + '/remove'));
    } }));
    return li;
  }));
  $('version').textContent = 'Version ' + state.version;
}

// ---------------------------------------------------------------- Zeichnen
function render() {
  if (!state) return;
  const inApp = state.loggedIn;
  $('login').hidden = inApp;
  $('home').hidden = !inApp || settings;
  $('settings').hidden = !inApp || !settings;
  $('gear').hidden = !inApp || settings;
  $('offline').hidden = !state.offline; $('offline').textContent = state.offline;
  $('choose').hidden = !chosen; $('drop').hidden = !!chosen;
  $('toDrive').disabled = state.loaded && !state.google;
  $('driveInfo').textContent = state.loaded && !state.google ? 'Erst in den Einstellungen einmal mit Google verbinden.' : 'Die Dateien landen im Ordner des Kunden.';
  const prep = state.preparing || [];
  $('drop').classList.toggle('first', !state.jobs.length && !prep.length);
  // Nur bei Änderungen neu zeichnen, damit Tastaturfokus und Klicks nicht verloren gehen.
  const now = JSON.stringify([state, settings, googleNames]);
  if (now === shown || $('ask').open) return;
  shown = now;
  if (settings) return renderSettings();
  const list = $('jobs'), focus = [...list.querySelectorAll('button')].indexOf(document.activeElement);
  list.replaceChildren(...prep.map(prepRow), ...state.jobs.map(jobRow));
  if (focus >= 0) list.querySelectorAll('button')[focus]?.focus();
}

async function update() { state = await call('state'); render(); }

$('loginForm').onsubmit = e => {
  e.preventDefault();
  act(e.submitter, async () => { await post('login', { password: $('password').value }); $('password').value = ''; });
};
$('pickFolder').onclick = e => act(e.currentTarget, async () => choose(await post('pick/folder')));
$('pickFiles').onclick = e => act(e.currentTarget, async () => choose(await post('pick/files')));
$('cancel').onclick = () => { chosen = null; showError(null); render(); };
$('toCloudflare').onclick = e => start(e.currentTarget, 'r2');
$('toDrive').onclick = e => start(e.currentTarget, 'drive');
$('gear').onclick = openSettings;
$('back').onclick = () => { settings = false; shown = ''; showError(null); render(); };
document.addEventListener('dragover', e => e.preventDefault());
document.addEventListener('drop', e => e.preventDefault());
if (window.runtime?.OnFileDrop) window.runtime.OnFileDrop((x, y, paths) => choose(paths), false);

(async function loop() {
  for (;;) {
    if (!document.hidden) await update().catch(() => {});
    await new Promise(r => setTimeout(r, 1000));
  }
})();
