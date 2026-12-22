/** URL_SAFE_ALPHABET is the base64url alphabet: letters, digits, "-" and "_". */
export const URL_SAFE_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

/** PASSWORD_ALPHABET omits visually ambiguous characters (0/O/I/l/1). */
export const PASSWORD_ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789";

/** SECRET_LENGTH is the length of a generated secret (32 characters, 192 bits). */
export const SECRET_LENGTH = 32;

/**
 * randomFromAlphabet returns length characters drawn uniformly from alphabet
 * using the browser's CSPRNG with rejection sampling (zero modulo bias).
 */
export function randomFromAlphabet(alphabet: string, length: number): string {
  const n = alphabet.length;
  const limit = 256 - (256 % n);
  let out = "";
  while (out.length < length) {
    const bytes = crypto.getRandomValues(new Uint8Array(Math.max(length * 2, 16)));
    for (const b of bytes) {
      if (b < limit && out.length < length) out += alphabet[b % n];
    }
  }
  return out;
}

/**
 * randomSecret returns length characters of the URL-safe alphabet, drawn
 * with the browser's secure generator.
 */
export function randomSecret(length = SECRET_LENGTH): string {
  return randomFromAlphabet(URL_SAFE_ALPHABET, length);
}

/**
 * generatePassword returns length random characters from an alphabet
 * without look-alikes, drawn with the browser's secure generator.
 */
export function generatePassword(length = 24): string {
  return randomFromAlphabet(PASSWORD_ALPHABET, length);
}
