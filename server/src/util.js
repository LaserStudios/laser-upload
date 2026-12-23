export class ApiError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

const enc = new TextEncoder();
const hex = buf => [...new Uint8Array(buf)].map(b => b.toString(16).padStart(2, '0')).join('');

export const sha256 = async text => hex(await crypto.subtle.digest('SHA-256', enc.encode(text)));

export async function hmac(key, text) {
  const k = await crypto.subtle.importKey('raw', enc.encode(key), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
  return hex(await crypto.subtle.sign('HMAC', k, enc.encode(text)));
}

// Beide Seiten sind Hex-Hashes gleicher Länge, der Vergleich läuft immer über alle Zeichen.
export function sameHash(a, b) {
  if (typeof a !== 'string' || typeof b !== 'string' || a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return diff === 0;
}

const ALPHABET = 'abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789';
export function randomId(length) {
  let out = '';
  while (out.length < length) {
    for (const b of crypto.getRandomValues(new Uint8Array(length * 2))) {
      if (b < ALPHABET.length * 4 && out.length < length) out += ALPHABET[b % ALPHABET.length];
    }
  }
  return out;
}

const MIB = 1024 * 1024;
// Cloudflare nimmt höchstens 100 MB pro Anfrage und 10.000 Teile pro Datei an.
export const partSize = size => (size <= 600 * 1024 * MIB ? 64 * MIB : 95 * MIB);
export const MAX_FILE = 95 * MIB * 10000;

// Relativer Pfad mit "/", ohne leere, "."- oder ".."-Teile.
export function validPath(p) {
  return typeof p === 'string' && p.length > 0 && enc.encode(p).length <= 900 && !/[\u0000-\u001f\\]/.test(p)
    && p.split('/').every(s => s !== '' && s !== '.' && s !== '..');
}
