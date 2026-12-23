import { randomId } from './util.js';

const STYLE = `
:root{--bg:#f5f5f2;--card:#fff;--line:#e2e2dc;--ink:#1c1c1a;--mute:#66665f;--ok:#2e8b57;--bad:#b03024}
@media (prefers-color-scheme:dark){:root{--bg:#161615;--card:#20201e;--line:#373733;--ink:#f1f1ec;--mute:#a5a59c;--ok:#5fbd88;--bad:#ef8578}}
*{box-sizing:border-box}[hidden]{display:none!important}
body{margin:0;min-height:100vh;font:16px/1.5 "Segoe UI",system-ui,-apple-system,sans-serif;background:var(--bg);color:var(--ink)}
main{max-width:760px;margin:0 auto;padding:48px 16px 64px}
.brand{font-weight:700;display:flex;align-items:center;gap:8px;margin-bottom:40px}.brand i{width:10px;height:10px;border-radius:50%;background:#e33}
h1{font-size:28px;line-height:1.2;margin:0 0 6px;overflow-wrap:anywhere}p{margin:0 0 20px;color:var(--mute)}
button,.btn{font:inherit;font-weight:600;display:inline-block;padding:12px 22px;border-radius:8px;border:0;background:var(--ink);color:var(--bg);cursor:pointer;text-decoration:none}
button:disabled{opacity:.5;cursor:default}button:focus-visible,a:focus-visible,input:focus-visible{outline:3px solid #5b8def;outline-offset:2px}
input{font:inherit;padding:11px 14px;border-radius:8px;border:1px solid var(--line);background:var(--card);color:var(--ink);width:100%;max-width:280px;margin:0 8px 8px 0}
ul{list-style:none;margin:28px 0 0;padding:0;border:1px solid var(--line);border-radius:10px;background:var(--card);overflow:hidden}
li+li{border-top:1px solid var(--line)}
li a{display:flex;gap:16px;justify-content:space-between;padding:12px 16px;color:inherit;text-decoration:none}li a:hover{background:var(--bg)}
li span:first-child{overflow-wrap:anywhere}li span:last-child{white-space:nowrap;color:var(--mute);font-variant-numeric:tabular-nums}
li.ok span:last-child{color:var(--ok)}
.msg{min-height:1.5em;margin-top:14px}.err{color:var(--bad)}`;

function page(title, body, script = '') {
  const nonce = randomId(20);
  return new Response(`<!DOCTYPE html><html lang="de"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex"><title>${title}</title><style nonce="${nonce}">${STYLE}</style></head>
<body><main><div class="brand"><i></i> Laser Studios</div>${body}</main>${script && `<script nonce="${nonce}">${script}</script>`}</body></html>`, {
    headers: {
      'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store', 'Referrer-Policy': 'no-referrer', 'X-Content-Type-Options': 'nosniff',
      'Content-Security-Policy': `default-src 'none'; style-src 'nonce-${nonce}'; script-src 'nonce-${nonce}'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'`
    }
  });
}

export const homePage = () => page('Laser Upload', `<h1>Laser Upload</h1>
<p>Für Windows 10 und 11. Herunterladen, doppelklicken, Passwort eingeben.</p><a class="btn" href="/app">App herunterladen</a>`);

export const sharePage = () => page('Download | Laser Studios', `
<section id="lock" hidden><h1>Passwort eingeben</h1><p>Diese Dateien sind geschützt.</p>
<form id="pw"><input type="password" aria-label="Passwort" autocomplete="current-password" required><button>Öffnen</button></form></section>
<section id="list" hidden><h1 id="name"></h1><p id="meta"></p><button id="all">Alles herunterladen</button><p class="msg" id="status" role="status"></p><ul id="files"></ul></section>
<p class="msg err" id="err" role="alert"></p>`, `(${client})()`);

// Läuft im Browser des Kunden.
function client() {
  const $ = id => document.getElementById(id);
  const base = location.pathname.replace(/\/$/, '');
  const size = b => {
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    let k = 0;
    while (b >= 1000 && k < 4) { b /= 1000; k++; }
    return b.toLocaleString('de-DE', { maximumFractionDigits: k > 2 ? 1 : 0 }) + ' ' + u[k];
  };
  const fail = e => { $('err').textContent = e.message || String(e); };
  async function call(path, options) {
    const r = await fetch(base + path, options);
    const j = await r.json();
    if (!r.ok) throw new Error(j.error);
    return j;
  }
  let info;
  async function load() {
    info = await call('/info');
    $('lock').hidden = !info.locked;
    $('list').hidden = !!info.locked;
    if (info.locked) return;
    $('name').textContent = info.name;
    const parts = [info.files.length + (info.files.length === 1 ? ' Datei' : ' Dateien'), size(info.files.reduce((s, f) => s + f.size, 0))];
    if (!info.complete) parts.push('es kommen noch weitere Dateien dazu');
    if (info.expiresAt) parts.push('verfügbar bis ' + new Date(info.expiresAt).toLocaleDateString('de-DE'));
    $('meta').textContent = parts.join(' · ');
    $('all').hidden = !info.files.length;
    $('files').hidden = !info.files.length;
    $('files').replaceChildren(...info.files.map(f => {
      const li = document.createElement('li'), a = document.createElement('a'), n = document.createElement('span'), s = document.createElement('span');
      n.textContent = f.path; s.textContent = size(f.size);
      a.href = base + '/f/' + f.i; a.append(n, s); li.append(a); f.li = li; f.label = s;
      return li;
    }));
  }
  $('pw').onsubmit = async e => {
    e.preventDefault(); $('err').textContent = '';
    try {
      await call('/unlock', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ password: e.target.elements[0].value }) });
      await load();
    } catch (x) { fail(x); }
  };

  const wait = ms => new Promise(r => setTimeout(r, ms));
  async function save(root, f, progress) {
    const names = f.path.split('/').map(s => s.replace(/[<>:"|?*]/g, '_'));
    let dir = root;
    for (const n of names.slice(0, -1)) dir = await dir.getDirectoryHandle(n, { create: true });
    const h = await dir.getFileHandle(names[names.length - 1], { create: true });
    if ((await h.getFile()).size === f.size) return progress(f.size);
    const out = await h.createWritable();
    let got = 0, tries = 0;
    try {
      while (got < f.size) {
        try {
          const r = await fetch(base + '/f/' + f.i, { headers: got ? { Range: 'bytes=' + got + '-' } : {} });
          if (r.status !== (got ? 206 : 200)) throw Object.assign(new Error('Download nicht möglich (' + r.status + ').'), { stop: r.status === 403 || r.status === 404 });
          const rd = r.body.getReader();
          for (;;) {
            const { done, value } = await rd.read();
            if (done) break;
            try { await out.write(value); } catch (e) { e.stop = true; throw e; }
            got += value.length; tries = 0; progress(got);
          }
        } catch (e) {
          if (e.stop || ++tries > 30) throw e;
          await wait(Math.min(30000, 1000 * tries * tries));
        }
      }
      await out.close();
    } catch (e) { await out.abort().catch(() => {}); throw e; }
  }

  // Chrome und Edge schreiben direkt in einen gewählten Ordner, mit Unterordnern und Fortsetzen.
  // Andere Browser laden die Dateien nacheinander herunter.
  $('all').onclick = async () => {
    $('err').textContent = '';
    if (!window.showDirectoryPicker) {
      for (const f of info.files) { f.li.firstChild.click(); await wait(1500); }
      $('status').textContent = 'Die Downloads laufen in deinem Browser.';
      return;
    }
    let dir;
    try { dir = await window.showDirectoryPicker({ mode: 'readwrite' }); } catch (e) { return; }
    $('all').disabled = true;
    const total = info.files.reduce((s, f) => s + f.size, 0), got = info.files.map(() => 0);
    const tick = setInterval(() => {
      const g = got.reduce((a, b) => a + b, 0);
      $('status').textContent = size(g) + ' von ' + size(total) + '. Bitte dieses Fenster offen lassen.';
    }, 500);
    let next = 0;
    const worker = async () => {
      while (next < info.files.length) {
        const k = next++, f = info.files[k];
        await save(dir, f, g => { got[k] = g; f.label.textContent = g < f.size ? Math.floor(100 * g / f.size) + ' %' : size(f.size); });
        f.li.className = 'ok'; f.label.textContent = '✓ ' + size(f.size);
      }
    };
    try {
      await Promise.all([worker(), worker(), worker()]);
      $('status').textContent = 'Fertig. Alle Dateien sind gespeichert.';
    } catch (e) {
      next = info.files.length; $('status').textContent = '';
      fail(new Error('Abgebrochen: ' + e.message + ' Noch einmal starten und denselben Ordner wählen, fertige Dateien werden übersprungen.'));
    }
    clearInterval(tick); $('all').disabled = false;
  };
  load().catch(fail);
}
