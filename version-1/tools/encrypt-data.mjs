// Encrypts docs/data.json into docs/data.enc.json and removes the plaintext.
// Light-touch gate, not strong security: each allowed email can open the data,
// so anyone who knows one of those addresses can too.
import { readFileSync, writeFileSync, unlinkSync } from 'node:fs';
import { webcrypto as crypto } from 'node:crypto';

const emails = (process.env.DASHBOARD_EMAILS || '').split(',').map(e => e.trim().toLowerCase()).filter(Boolean);
if (!emails.length) {
  console.error('DASHBOARD_EMAILS must list at least one allowed email (comma separated).');
  process.exit(1);
}

const ITERATIONS = 100000;
const random = n => crypto.getRandomValues(new Uint8Array(n));
const b64 = bytes => Buffer.from(bytes).toString('base64');
const seal = async (key, bytes) => {
  const iv = random(12);
  return { iv: b64(iv), data: b64(await crypto.subtle.encrypt({ name: 'AES-GCM', iv }, key, bytes)) };
};

// One random key encrypts the data; that key is then locked once per email.
const rawKey = random(32);
const contentKey = await crypto.subtle.importKey('raw', rawKey, 'AES-GCM', false, ['encrypt']);
const keys = [];
for (const email of emails) {
  const salt = random(16);
  const material = await crypto.subtle.importKey('raw', new TextEncoder().encode(email), 'PBKDF2', false, ['deriveKey']);
  const wrapper = await crypto.subtle.deriveKey(
    { name: 'PBKDF2', hash: 'SHA-256', salt, iterations: ITERATIONS },
    material, { name: 'AES-GCM', length: 256 }, false, ['encrypt']);
  keys.push({ salt: b64(salt), ...await seal(wrapper, rawKey) });
}

writeFileSync('docs/data.enc.json', JSON.stringify({ iterations: ITERATIONS, keys, ...await seal(contentKey, readFileSync('docs/data.json')) }));
unlinkSync('docs/data.json');
console.log(`Wrote docs/data.enc.json for ${emails.length} allowed emails and removed the plaintext export.`);
