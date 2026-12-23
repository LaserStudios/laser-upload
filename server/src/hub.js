import { DurableObject } from 'cloudflare:workers';
import { ApiError, MAX_FILE, hmac, partSize, randomId, sameHash, sha256, validPath } from './util.js';

const STALE_MS = 10 * 60 * 1000;        // Datei wird frei, wenn sich ein Rechner so lange nicht meldet
const BATCH_BYTES = 64 * 1024 * 1024;   // kleine Dateien werden bis zu dieser Summe gemeinsam vergeben
const LOGIN_WINDOW_MS = 15 * 60 * 1000;
const LOGIN_MAX_PER_KEY = 10;
const DAY_MS = 24 * 60 * 60 * 1000;

// Zustand einer Datei: 0 = offen
const RUNNING = 1, DONE = 2;

// Es gibt genau eine Instanz. Sie arbeitet Anfragen nacheinander ab, deshalb kann
// eine Datei nie an zwei Rechner gleichzeitig vergeben werden.
export class Hub extends DurableObject {
  constructor(ctx, env) {
    super(ctx, env);
    this.sql = ctx.storage.sql;
    this.sql.exec(`
      CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT) WITHOUT ROWID;
      CREATE TABLE IF NOT EXISTS devices (id TEXT PRIMARY KEY, name TEXT, token TEXT, created INTEGER, seen INTEGER) WITHOUT ROWID;
      CREATE TABLE IF NOT EXISTS attempts (k TEXT, at INTEGER);
      CREATE TABLE IF NOT EXISTS jobs (
        id TEXT PRIMARY KEY, name TEXT, target TEXT, slug TEXT, status TEXT, bytes INTEGER, files INTEGER,
        created INTEGER, created_by TEXT, done_at INTEGER, expire_days INTEGER, password TEXT,
        drive_link TEXT, folders TEXT, files_done INTEGER DEFAULT 0, bytes_done INTEGER DEFAULT 0) WITHOUT ROWID;
      CREATE TABLE IF NOT EXISTS files (
        job TEXT, i INTEGER, path TEXT, size INTEGER, state INTEGER DEFAULT 0, device TEXT, beat INTEGER,
        upload TEXT, sent INTEGER DEFAULT 0, PRIMARY KEY (job, i)) WITHOUT ROWID;
      CREATE TABLE IF NOT EXISTS parts (
        job TEXT, i INTEGER, n INTEGER, etag TEXT, PRIMARY KEY (job, i, n)) WITHOUT ROWID;
      CREATE INDEX IF NOT EXISTS files_partial ON files (job) WHERE state=1 OR sent>0;
    `);
    this.key = this.meta('key');
    if (!this.key) { this.key = randomId(48); this.meta('key', this.key); }
  }

  rows(q, ...args) { return this.sql.exec(q, ...args).toArray(); }
  row(q, ...args) { return this.rows(q, ...args)[0]; }
  meta(k, v) {
    if (v === undefined) return this.row('SELECT v FROM meta WHERE k=?', k)?.v;
    this.sql.exec('INSERT INTO meta (k,v) VALUES (?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v', k, v);
  }

  // Anmeldung und Aufruf in einem Schritt. Methoden mit "device" bekommen den Rechner als erstes Argument.
  async callAs(bearer, method, withDevice, ...args) {
    const a = await this.call('auth', bearer);
    if (a.error) return a;
    return this.call(method, ...(withDevice ? [a.ok] : []), ...args);
  }

  // Fehler gehen als Wert zurück, weil RPC eigene Fehlerklassen nicht erhält.
  async call(method, ...args) {
    try { return { ok: await this[method](...args) }; }
    catch (e) {
      if (e instanceof ApiError) return { status: e.status, error: e.message };
      throw e;
    }
  }

  // ---------------------------------------------------------------- Anmeldung
  limit(key) {
    const now = Date.now();
    this.sql.exec('DELETE FROM attempts WHERE at < ?', now - LOGIN_WINDOW_MS);
    if (this.row('SELECT count(*) AS c FROM attempts WHERE k=?', key).c >= LOGIN_MAX_PER_KEY) {
      throw new ApiError(429, 'Zu viele Versuche. Bitte in 15 Minuten noch einmal.');
    }
    this.sql.exec('INSERT INTO attempts (k, at) VALUES (?,?)', key, now);
  }

  async login(password, name, ip) {
    if (!this.env.APP_PASSWORD) throw new ApiError(503, 'Auf dem Server ist noch kein Passwort eingerichtet.');
    this.limit('login:' + ip);
    if (!sameHash(await sha256(String(password)), await sha256(this.env.APP_PASSWORD))) throw new ApiError(403, 'Das Passwort stimmt nicht.');
    this.sql.exec('DELETE FROM attempts WHERE k=?', 'login:' + ip);
    const id = randomId(12), token = randomId(40), now = Date.now();
    this.sql.exec('INSERT INTO devices VALUES (?,?,?,?,?)', id, String(name || 'Rechner').slice(0, 60), await sha256(token), now, now);
    return { token: id + '.' + token, device: id };
  }

  async auth(bearer) {
    const [id, token] = String(bearer || '').split('.');
    const d = id && token && this.row('SELECT * FROM devices WHERE id=?', id);
    if (!d || !sameHash(d.token, await sha256(token))) throw new ApiError(401, 'Dieser Rechner ist nicht angemeldet.');
    if (Date.now() - d.seen > 60000) this.sql.exec('UPDATE devices SET seen=? WHERE id=?', Date.now(), id);
    return d.id;
  }

  removeDevice(id) {
    this.sql.exec('DELETE FROM devices WHERE id=?', id);
    this.release(id);
  }

  // ---------------------------------------------------------------- Übersicht
  state(device) {
    const fresh = Date.now() - STALE_MS;
    const jobs = this.rows('SELECT * FROM jobs ORDER BY created DESC LIMIT 200').map(j => {
      const partial = this.rows(`SELECT f.sent, f.state, f.beat, d.name FROM files f LEFT JOIN devices d ON d.id=f.device
        WHERE f.job=? AND (f.state=1 OR f.sent>0)`, j.id);
      const active = [...new Set(partial.filter(f => f.state === RUNNING && f.beat > fresh && f.name).map(f => f.name))];
      return {
        id: j.id, name: j.name, target: j.target, slug: j.slug, status: j.status, bytes: j.bytes, files: j.files,
        filesDone: j.files_done, bytesDone: partial.reduce((sum, f) => sum + f.sent, j.bytes_done), active, created: j.created, createdBy: j.created_by, doneAt: j.done_at,
        expireDays: j.expire_days, expiresAt: j.expire_days && j.done_at ? j.done_at + j.expire_days * DAY_MS : null,
        hasPassword: !!j.password, driveLink: j.drive_link
      };
    });
    const devices = this.rows('SELECT id, name, created, seen FROM devices ORDER BY seen DESC');
    return { jobs, devices, device, google: this.meta('google_email') || null };
  }

  job(id) {
    const j = this.row('SELECT * FROM jobs WHERE id=?', id);
    if (!j || j.status === 'deleting') throw new ApiError(404, 'Diesen Upload gibt es nicht mehr.');
    return j;
  }

  // ---------------------------------------------------------------- Upload anlegen
  createJob(device, { name, target, files, bytes, expireDays }) {
    if (target !== 'r2' && target !== 'drive') throw new ApiError(400, 'Unbekanntes Ziel.');
    if (!(files > 0) || !(bytes >= 0)) throw new ApiError(400, 'Der Ordner ist leer.');
    const id = randomId(12), slug = randomId(20);
    const by = this.row('SELECT name FROM devices WHERE id=?', device)?.name || '';
    this.sql.exec(`INSERT INTO jobs (id,name,target,slug,status,bytes,files,created,created_by,expire_days)
      VALUES (?,?,?,?,'preparing',?,?,?,?,?)`,
    id, String(name || 'Upload').slice(0, 120), target, slug, bytes, files, Date.now(), by, target === 'r2' ? days(expireDays) : null);
    return { id, slug };
  }

  addFiles(id, files) {
    if (this.job(id).status !== 'preparing') throw new ApiError(409, 'Dieser Upload ist schon angelegt.');
    for (const f of files) {
      if (!validPath(f.path)) throw new ApiError(400, 'Dateiname nicht möglich: ' + f.path);
      if (!(f.size >= 0) || f.size > MAX_FILE) throw new ApiError(400, 'Datei zu groß: ' + f.path);
    }
    this.sql.exec(`INSERT OR REPLACE INTO files (job,i,path,size)
      SELECT ?, value->>'i', value->>'path', value->>'size' FROM json_each(?)`, id, JSON.stringify(files));
  }

  openJob(id, { folders, driveLink }) {
    const j = this.job(id);
    if (j.status !== 'preparing') return;
    if (this.row('SELECT count(*) AS c FROM files WHERE job=?', id).c !== j.files) throw new ApiError(409, 'Die Dateiliste ist unvollständig.');
    this.sql.exec(`UPDATE jobs SET status='open', folders=?, drive_link=? WHERE id=?`,
      folders ? JSON.stringify(folders) : null, driveLink || null, id);
  }

  listFiles(id) {
    const j = this.job(id);
    return {
      status: j.status, target: j.target, name: j.name, folders: j.folders ? JSON.parse(j.folders) : null,
      files: this.rows('SELECT i, path, size, state FROM files WHERE job=? ORDER BY i', id)
    };
  }

  // ---------------------------------------------------------------- Dateien vergeben
  // candidates: Dateien, die der Rechner vollständig hat und noch nicht erledigt glaubt.
  claim(device, id, candidates) {
    const j = this.job(id);
    if (j.status !== 'open') return { status: j.status, files: [] };
    const now = Date.now();
    const free = this.rows(`SELECT f.* FROM json_each(?) c JOIN files f ON f.job=? AND f.i=c.value
      WHERE f.state=0 OR (f.state=1 AND f.beat<?) LIMIT 32`, JSON.stringify(candidates), id, now - STALE_MS);
    const files = [];
    let total = 0;
    for (const f of free) {
      if (files.length && total + f.size > BATCH_BYTES) break;
      total += f.size;
      this.sql.exec('UPDATE files SET state=1, device=?, beat=? WHERE job=? AND i=?', device, now, id, f.i);
      files.push({
        i: f.i, path: f.path, size: f.size, upload: f.upload || '', partSize: partSize(f.size),
        parts: f.upload && j.target === 'r2' ? this.rows('SELECT n FROM parts WHERE job=? AND i=?', id, f.i).map(p => p.n) : []
      });
    }
    return { status: j.status, files, left: j.files - j.files_done };
  }

  held(device, id, i) {
    const j = this.job(id);
    const f = this.row('SELECT * FROM files WHERE job=? AND i=?', id, i);
    if (!f) throw new ApiError(404, 'Datei unbekannt.');
    if (f.state !== DONE && (f.state !== RUNNING || f.device !== device)) throw new ApiError(409, 'Diese Datei hat ein anderer Rechner übernommen.');
    return { ...f, key: id + '/' + f.path, target: j.target, partSize: partSize(f.size) };
  }

  beat(device, id, files) {
    const j = this.row('SELECT status FROM jobs WHERE id=?', id);
    if (!j || j.status === 'deleting') return { status: 'deleted', held: [] };
    const now = Date.now();
    const list = JSON.stringify(files);
    this.sql.exec(`UPDATE files SET beat=?, sent=(SELECT value->>'sent' FROM json_each(?) WHERE value->>'i'=files.i)
      WHERE job=? AND device=? AND state=1 AND i IN (SELECT value->>'i' FROM json_each(?))`, now, list, id, device, list);
    const held = this.rows('SELECT i FROM files WHERE job=? AND device=? AND state=1', id, device).map(r => r.i);
    return { status: j.status, held };
  }

  // Beim Start, bei Pause und beim Beenden: alles freigeben, was dieser Rechner hält. Der Fortschritt bleibt.
  release(device, id, i) {
    let q = 'UPDATE files SET state=0, device=NULL WHERE device=? AND state=1';
    const args = [device];
    if (id) { q += ' AND job=?'; args.push(id); }
    if (i !== undefined) { q += ' AND i=?'; args.push(i); }
    this.sql.exec(q, ...args);
  }

  setUpload(device, id, i, upload) {
    this.held(device, id, i);
    this.sql.exec('DELETE FROM parts WHERE job=? AND i=?', id, i);
    this.sql.exec('UPDATE files SET upload=?, sent=0 WHERE job=? AND i=?', upload || null, id, i);
  }

  addPart(device, id, i, n, etag) {
    const f = this.held(device, id, i);
    this.sql.exec('INSERT OR REPLACE INTO parts VALUES (?,?,?,?)', id, i, n, etag);
    return f.upload;
  }

  partList(device, id, i) {
    return { ...this.held(device, id, i), parts: this.rows('SELECT n AS partNumber, etag FROM parts WHERE job=? AND i=? ORDER BY n', id, i) };
  }

  finishFile(device, id, i) {
    const f = this.held(device, id, i);
    if (f.state !== DONE) {
      this.sql.exec('UPDATE files SET state=2, upload=NULL, sent=0 WHERE job=? AND i=?', id, i);
      this.sql.exec('DELETE FROM parts WHERE job=? AND i=?', id, i);
      this.sql.exec('UPDATE jobs SET files_done=files_done+1, bytes_done=bytes_done+? WHERE id=?', f.size, id);
    }
    const left = this.row('SELECT files-files_done AS c FROM jobs WHERE id=?', id).c;
    if (left === 0) {
      this.sql.exec(`UPDATE jobs SET status='done', done_at=? WHERE id=? AND status='open'`, Date.now(), id);
      this.schedule();
    }
    return { left };
  }

  // ---------------------------------------------------------------- Einstellungen, Löschen
  async editJob(id, { expireDays, password }) {
    const j = this.job(id);
    if (j.target !== 'r2') throw new ApiError(400, 'Das geht nur bei Cloudflare.');
    if (expireDays !== undefined) {
      // Die Frist zählt ab jetzt, damit eine nachträglich gesetzte Frist nie sofort löscht.
      this.sql.exec('UPDATE jobs SET expire_days=?, done_at=CASE WHEN done_at IS NULL THEN NULL ELSE ? END WHERE id=?', days(expireDays), Date.now(), id);
      this.schedule();
    }
    if (password !== undefined) {
      this.sql.exec('UPDATE jobs SET password=? WHERE id=?', password ? await hmac(this.key, 'pw:' + id + ':' + password) : null, id);
    }
  }

  // Bei Drive verschwindet nur der Eintrag hier. Dateien beim Kunden werden nie gelöscht.
  deleteJob(id) {
    const j = this.row('SELECT target FROM jobs WHERE id=?', id);
    if (!j) return;
    if (j.target === 'drive') return this.forget(id);
    this.sql.exec(`UPDATE jobs SET status='deleting' WHERE id=?`, id);
    this.schedule();
  }

  forget(id) {
    for (const t of ['parts', 'files']) this.sql.exec(`DELETE FROM ${t} WHERE job=?`, id);
    this.sql.exec('DELETE FROM jobs WHERE id=?', id);
  }

  schedule() {
    if (this.row(`SELECT 1 AS x FROM jobs WHERE status='deleting'`)) return this.ctx.storage.setAlarm(Date.now());
    const next = this.row(`SELECT min(done_at + expire_days*${DAY_MS}) AS t FROM jobs WHERE status='done' AND expire_days IS NOT NULL`).t;
    if (next) this.ctx.storage.setAlarm(Math.max(next, Date.now()));
  }

  async alarm() {
    this.sql.exec(`UPDATE jobs SET status='deleting' WHERE status='done' AND expire_days IS NOT NULL AND done_at + expire_days*${DAY_MS} <= ?`, Date.now());
    for (const { id } of this.rows(`SELECT id FROM jobs WHERE status='deleting'`)) {
      for (const f of this.rows('SELECT path, upload FROM files WHERE job=? AND upload IS NOT NULL LIMIT 200', id)) {
        await this.env.BUCKET.resumeMultipartUpload(id + '/' + f.path, f.upload).abort().catch(() => {});
      }
      for (;;) {
        const l = await this.env.BUCKET.list({ prefix: id + '/', limit: 1000 });
        if (!l.objects.length) break;
        await this.env.BUCKET.delete(l.objects.map(o => o.key));
      }
      this.forget(id);
    }
    this.schedule();
  }

  // ---------------------------------------------------------------- Google
  async googleGrant(grant) {
    const r = await fetch(this.env.GOOGLE_TOKEN_URL || 'https://oauth2.googleapis.com/token', {
      method: 'POST',
      body: new URLSearchParams({ grant_type: 'refresh_token', client_id: grant.clientId, client_secret: grant.clientSecret, refresh_token: grant.refreshToken })
    });
    const j = await r.json().catch(() => ({}));
    if (r.ok && j.access_token) return { token: j.access_token, expires: Date.now() + j.expires_in * 1000 };
    if (j.error === 'invalid_grant' || j.error === 'invalid_client') throw new ApiError(424, 'Google Drive muss in den Einstellungen neu verbunden werden.');
    throw new ApiError(502, 'Google antwortet gerade nicht.');
  }

  async connectGoogle({ clientId, clientSecret, refreshToken, email }) {
    if (!clientId || !clientSecret || !refreshToken) throw new ApiError(400, 'Google-Zugang unvollständig.');
    this.google = await this.googleGrant({ clientId, clientSecret, refreshToken });
    this.meta('google', JSON.stringify({ clientId, clientSecret, refreshToken }));
    this.meta('google_email', String(email || 'verbunden'));
  }

  async googleToken() {
    const g = this.meta('google');
    if (!g) throw new ApiError(424, 'Google Drive ist noch nicht verbunden.');
    if (!this.google || this.google.expires < Date.now() + 10 * 60 * 1000) this.google = await this.googleGrant(JSON.parse(g));
    return this.google;
  }

  // ---------------------------------------------------------------- Kundenseite
  shared(slug) {
    const j = this.row(`SELECT * FROM jobs WHERE slug=? AND target='r2' AND status IN ('open','done')`, slug);
    if (!j) throw new ApiError(404, 'Dieser Link ist abgelaufen oder ungültig.');
    return j;
  }
  linkToken(j) { return hmac(this.key, 'dl:' + j.id + ':' + j.password); }

  async unlock(slug, password, ip) {
    const j = this.shared(slug);
    if (!j.password) return '';
    this.limit('dl:' + slug + ':' + ip);
    if (!sameHash(await hmac(this.key, 'pw:' + j.id + ':' + password), j.password)) throw new ApiError(403, 'Das Passwort stimmt nicht.');
    return this.linkToken(j);
  }
  async allowed(j, cookie) { return !j.password || sameHash(cookie, await this.linkToken(j)); }

  async shareInfo(slug, cookie) {
    const j = this.shared(slug);
    if (!await this.allowed(j, cookie)) return { locked: true };
    return {
      name: j.name, complete: j.status === 'done', bytes: j.bytes,
      expiresAt: j.expire_days && j.done_at ? j.done_at + j.expire_days * DAY_MS : null,
      files: this.rows('SELECT i, path, size FROM files WHERE job=? AND state=2 ORDER BY path', j.id)
    };
  }

  async shareFile(slug, i, cookie) {
    const j = this.shared(slug);
    if (!await this.allowed(j, cookie)) throw new ApiError(403, 'Bitte zuerst das Passwort eingeben.');
    const f = this.row('SELECT path FROM files WHERE job=? AND i=? AND state=2', j.id, i);
    if (!f) throw new ApiError(404, 'Datei nicht gefunden.');
    return { key: j.id + '/' + f.path, name: f.path.split('/').pop() };
  }
}

function days(v) {
  if (v === null || v === undefined || v === 0) return null;
  if (!Number.isInteger(v) || v < 1 || v > 365) throw new ApiError(400, 'Frist nicht möglich.');
  return v;
}
