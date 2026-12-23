// node totp.mjs < answer.json
// Prints the current RFC 6238 code (SHA-1, 30 s, 6 digits) for the base32
// "secret" of the JSON document on stdin, as Zitadel's POST
// /v2/users/{id}/totp answers it.
import { createHmac } from 'node:crypto';

let input = '';
for await (const chunk of process.stdin) input += chunk;
const secret = JSON.parse(input).secret.replace(/=+$/, '').toUpperCase();
const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
let bits = '';
for (const ch of secret) {
  const v = alphabet.indexOf(ch);
  if (v < 0) {
    process.stderr.write('totp.mjs: the secret is not base32\n');
    process.exit(1);
  }
  bits += v.toString(2).padStart(5, '0');
}
const key = Buffer.from(bits.match(/.{8}/g).map((b) => parseInt(b, 2)));
const counter = Buffer.alloc(8);
counter.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000)));
const h = createHmac('sha1', key).update(counter).digest();
const o = h[h.length - 1] & 15;
process.stdout.write(`${String((h.readUInt32BE(o) & 0x7fffffff) % 1000000).padStart(6, '0')}\n`);
