import { Hub } from './hub.js';
import { ApiError } from './util.js';
import { homePage, sharePage } from './pages.js';

export { Hub };

const APP_URL = 'https://github.com/LaserStudios/laser-upload/releases/download/app/LaserUpload.exe';

const json = (data, status = 200, headers = {}) => new Response(JSON.stringify(data ?? {}), {
  status, headers: { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store', ...headers }
});

export default {
  async fetch(request, env) {
    try { return await route(request, env); }
    catch (e) {
      if (e instanceof ApiError) return json({ error: e.message }, e.status);
      console.error(e);
      return json({ error: 'Serverfehler, bitte noch einmal versuchen.' }, 500);
    }
  }
};

function hubFor(env) {
  const ns = env.LOCAL_DEV ? env.HUB : env.HUB.jurisdiction('eu');
  const stub = ns.get(ns.idFromName('hub'));
  const unwrap = r => {
    if (r.error) throw new ApiError(r.status, r.error);
    return r.ok;
  };
  const hub = async (method, ...args) => unwrap(await stub.call(method, ...args));
  hub.as = bearer => ({
    plain: async (method, ...args) => unwrap(await stub.callAs(bearer, method, false, ...args)),
    device: async (method, ...args) => unwrap(await stub.callAs(bearer, method, true, ...args))
  });
  return hub;
}

async function route(request, env) {
  const url = new URL(request.url);
  const hub = hubFor(env);
  const seg = url.pathname.split('/').filter(Boolean);
  const ip = request.headers.get('CF-Connecting-IP') || 'local';
  if (seg[0] === 'api') return api(request, env, hub, seg.slice(1), ip);
  if (seg[0] === 'd' && seg[1]) return share(request, env, hub, seg[1], seg.slice(2), ip);
  if (request.method !== 'GET' && request.method !== 'HEAD') throw new ApiError(405, 'Nicht möglich.');
  if (seg.length === 0) return homePage();
  if (seg[0] === 'app') return Response.redirect(APP_URL, 302);
  throw new ApiError(404, 'Seite nicht gefunden.');
}

// -------------------------------------------------------------------- App
async function api(request, env, hub, seg, ip) {
  const m = request.method;
  const at = (method, ...pattern) => m === method && seg.length === pattern.length && pattern.every((p, k) => p === '*' || p === seg[k]);

  if (at('POST', 'login')) {
    const b = await request.json();
    return json(await hub('login', b.password, b.device, ip));
  }
  const { plain, device } = hub.as((request.headers.get('Authorization') || '').replace(/^Bearer /, ''));

  if (at('GET', 'state')) return json(await device('state'));
  if (at('POST', 'release')) return json(await device('release'));
  if (at('GET', 'google')) return json(await plain('googleToken'));
  if (at('POST', 'google')) return json(await plain('connectGoogle', await request.json()));
  if (at('DELETE', 'devices', '*')) return json(await plain('removeDevice', seg[1]));

  if (at('POST', 'jobs')) return json(await device('createJob', await request.json()));
  const id = seg[1];
  if (at('PATCH', 'jobs', '*')) return json(await plain('editJob', id, await request.json()));
  if (at('DELETE', 'jobs', '*')) return json(await plain('deleteJob', id));
  if (at('GET', 'jobs', '*', 'files')) return json(await plain('listFiles', id));
  if (at('POST', 'jobs', '*', 'files')) return json(await plain('addFiles', id, await request.json()));
  if (at('POST', 'jobs', '*', 'open')) return json(await plain('openJob', id, await request.json()));
  if (at('POST', 'jobs', '*', 'claim')) return json(await device('claim', id, await request.json()));
  if (at('POST', 'jobs', '*', 'beat')) return json(await device('beat', id, await request.json()));
  if (at('POST', 'jobs', '*', 'release')) return json(await device('release', id));

  const i = Number(seg[3]);
  if (at('POST', 'jobs', '*', 'files', '*', 'release')) return json(await device('release', id, i));
  if (at('POST', 'jobs', '*', 'files', '*', 'session')) return json(await device('setUpload', id, i, (await request.json()).upload));
  if (at('POST', 'jobs', '*', 'files', '*', 'start')) return json(await startMultipart(env, device, id, i));
  if (at('PUT', 'jobs', '*', 'files', '*', 'whole')) return json(await putWhole(request, env, device, id, i));
  if (at('PUT', 'jobs', '*', 'files', '*', 'parts', '*')) return json(await putPart(request, env, device, id, i, Number(seg[5])));
  if (at('POST', 'jobs', '*', 'files', '*', 'complete')) return json(await complete(env, device, id, i));
  throw new ApiError(404, 'Unbekannte Anfrage.');
}

function needR2(f) { if (f.target !== 'r2') throw new ApiError(400, 'Dieser Upload geht nicht zu Cloudflare.'); }
function needLength(request, expected) {
  if (Number(request.headers.get('Content-Length')) !== expected) throw new ApiError(400, 'Die Größe stimmt nicht.');
}

async function startMultipart(env, device, id, i) {
  const f = await device('held', id, i);
  needR2(f);
  if (f.upload) await env.BUCKET.resumeMultipartUpload(f.key, f.upload).abort().catch(() => {});
  const up = await env.BUCKET.createMultipartUpload(f.key);
  await device('setUpload', id, i, up.uploadId);
}

// Kleine Dateien in einem Stück. Cloudflare vergleicht dabei die MD5-Prüfsumme.
async function putWhole(request, env, device, id, i) {
  const f = await device('held', id, i);
  needR2(f);
  if (f.state !== 2) {
    needLength(request, f.size);
    const md5 = request.headers.get('X-MD5') || '';
    if (!/^[0-9a-f]{32}$/.test(md5)) throw new ApiError(400, 'Prüfsumme fehlt.');
    await env.BUCKET.put(f.key, f.size ? request.body : new Uint8Array(0), { md5 });
  }
  return finish(env, device, id, i, f.key);
}

async function putPart(request, env, device, id, i, n) {
  const f = await device('held', id, i);
  needR2(f);
  const count = Math.ceil(f.size / f.partSize);
  if (!f.upload || !Number.isInteger(n) || n < 1 || n > count) throw new ApiError(400, 'Teil unbekannt.');
  needLength(request, n < count ? f.partSize : f.size - (count - 1) * f.partSize);
  let part;
  try { part = await env.BUCKET.resumeMultipartUpload(f.key, f.upload).uploadPart(n, request.body); }
  catch (e) {
    // Cloudflare verwirft angefangene Uploads nach 7 Tagen. Dann beginnt nur diese Datei neu.
    if (/NoSuchUpload|does not exist/i.test(e.message)) throw new ApiError(410, 'Angefangener Upload ist abgelaufen.');
    throw e;
  }
  await device('addPart', id, i, n, part.etag);
}

async function complete(env, device, id, i) {
  const f = await device('partList', id, i);
  if (f.state !== 2 && f.target === 'r2') {
    const count = Math.ceil(f.size / f.partSize);
    let size;
    try {
      if (f.parts.length !== count) throw new ApiError(410, 'Es fehlen noch Teile.');
      size = (await env.BUCKET.resumeMultipartUpload(f.key, f.upload).complete(f.parts)).size;
    } catch (e) {
      // War die Antwort beim ersten Mal verloren gegangen, liegt die Datei schon fertig da.
      size = (await env.BUCKET.head(f.key))?.size;
      if (size === undefined) throw e instanceof ApiError ? e : new ApiError(410, 'Angefangener Upload ist abgelaufen.');
    }
    if (size !== f.size) throw new ApiError(410, 'Die Größe bei Cloudflare stimmt nicht.');
  }
  return finish(env, device, id, i, f.key);
}

// Wurde der Upload währenddessen gelöscht, darf die eben gespeicherte Datei nicht liegen bleiben.
async function finish(env, device, id, i, key) {
  try { return await device('finishFile', id, i); }
  catch (e) {
    if (e.status === 404) await env.BUCKET.delete(key);
    throw e;
  }
}

// -------------------------------------------------------------------- Kunde
async function share(request, env, hub, slug, rest, ip) {
  const cookie = /(?:^|;\s*)dl=([0-9a-f]{64})/.exec(request.headers.get('Cookie') || '')?.[1] || '';
  if (rest.length === 0 && request.method === 'GET') return sharePage();
  if (rest[0] === 'info' && request.method === 'GET') return json(await hub('shareInfo', slug, cookie));
  if (rest[0] === 'unlock' && request.method === 'POST') {
    const t = await hub('unlock', slug, String((await request.json()).password), ip);
    return json({}, 200, t ? { 'Set-Cookie': `dl=${t}; Path=/d/${slug}; HttpOnly; Secure; SameSite=Lax; Max-Age=604800` } : {});
  }
  if (rest[0] === 'f' && rest.length === 2 && (request.method === 'GET' || request.method === 'HEAD')) {
    return download(request, env, await hub('shareFile', slug, Number(rest[1]), cookie));
  }
  throw new ApiError(404, 'Seite nicht gefunden.');
}

async function download(request, env, f) {
  const head = await env.BUCKET.head(f.key);
  if (!head) throw new ApiError(404, 'Datei nicht gefunden.');
  const h = new Headers({
    'Content-Type': 'application/octet-stream', 'Accept-Ranges': 'bytes', ETag: head.httpEtag, 'Cache-Control': 'private, no-store',
    'X-Content-Type-Options': 'nosniff',
    'Content-Disposition': `attachment; filename="${f.name.replace(/[^\x20-\x7e]|["\\%]/g, '_')}"; filename*=UTF-8''${encodeURIComponent(f.name).replace(/['()*]/g, c => '%' + c.charCodeAt(0).toString(16))}`
  });
  const range = parseRange(request, head);
  if (range === null) return new Response(null, { status: 416, headers: { 'Content-Range': `bytes */${head.size}` } });
  const length = range ? range.length : head.size;
  h.set('Content-Length', String(length));
  if (range) h.set('Content-Range', `bytes ${range.offset}-${range.offset + length - 1}/${head.size}`);
  const status = range ? 206 : 200;
  if (request.method === 'HEAD' || head.size === 0) return new Response(null, { status, headers: h });
  const obj = await env.BUCKET.get(f.key, range ? { range } : undefined);
  if (!obj) throw new ApiError(404, 'Datei nicht gefunden.');
  return new Response(obj.body, { status, headers: h });
}

// undefined = ganze Datei, null = Bereich nicht möglich
function parseRange(request, head) {
  const m = /^bytes=(\d*)-(\d*)$/.exec(request.headers.get('Range') || '');
  if (!m || (!m[1] && !m[2])) return undefined;
  const ifRange = request.headers.get('If-Range');
  if (ifRange && ifRange !== head.httpEtag) return undefined;
  const start = m[1] ? Number(m[1]) : Math.max(0, head.size - Number(m[2]));
  const end = m[1] && m[2] ? Math.min(Number(m[2]), head.size - 1) : head.size - 1;
  if (start > end || start >= head.size) return null;
  return { offset: start, length: end - start + 1 };
}
