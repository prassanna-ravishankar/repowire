export const escape = (text: string) => text.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

// work's result, or null once ms pass; work itself is not cancelled.
export async function within<T>(work: Promise<T>, ms: number): Promise<T | null> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  return Promise.race([work, new Promise<null>((resolve) => { timer = setTimeout(() => resolve(null), Math.max(ms, 0)); })])
    .finally(() => clearTimeout(timer));
}

export class HttpError extends Error {
  constructor(public status: number, message: string) { super(message); }
}

export function identifier(value: unknown, name: string): string {
  if (typeof value !== 'string' || !/^[a-zA-Z0-9_-]{1,80}$/.test(value)) {
    throw new HttpError(400, `${name} must contain 1–80 letters, digits, underscores or hyphens`);
  }
  return value;
}

// Names the mesh gives the human (or the surfaces they write from) on every
// machine. An agent may not take one, so a message to it is never mistaken
// for one to the human.
const RESERVED_AGENT_IDS = new Set(['human', 'dashboard', 'telegram', 'slack']);

// A new agent's id: an identifier that is not one of the human's names.
export function agentId(value: unknown): string {
  const id = identifier(value, 'id');
  if (RESERVED_AGENT_IDS.has(id.toLowerCase())) throw new HttpError(422, `id "${id}" is reserved for the human`);
  return id;
}

// Constant-time comparison of the request's bearer token with token.
async function bearerIs(request: Request, token: string): Promise<boolean> {
  const supplied = request.headers.get('Authorization') ?? '';
  const encode = new TextEncoder();
  const [actual, expected] = await Promise.all([
    crypto.subtle.digest('SHA-256', encode.encode(supplied)),
    crypto.subtle.digest('SHA-256', encode.encode(`Bearer ${token}`)),
  ]);
  const a = new Uint8Array(actual), b = new Uint8Array(expected);
  let difference = 0;
  for (let i = 0; i < a.length; i++) difference |= a[i] ^ b[i];
  return difference === 0;
}

export async function authenticate(request: Request, token?: string): Promise<void> {
  if (!token) throw new HttpError(503, 'Hosted authentication is not configured');
  if (!await bearerIs(request, token)) throw new HttpError(401, 'Unauthorized');
}

// Who is calling: the relay, with its control token. It names the owner per
// request; without one it reaches only the admin routes. End users never
// choose the tenant: they reach this service through the relay, which names
// them.
export interface Caller { owner: string | null }

export async function authorize(request: Request, env: { CONTROL_TOKEN?: string }): Promise<Caller> {
  if (!env.CONTROL_TOKEN) throw new HttpError(503, 'Hosted authentication is not configured');
  if (!await bearerIs(request, env.CONTROL_TOKEN)) throw new HttpError(401, 'Unauthorized');
  const owner = request.headers.get('X-Repowire-Owner');
  return { owner: owner ? identifier(owner, 'owner') : null };
}

// A JSON object body. With optional, an empty body reads as {}; anything else
// still has to be a valid object.
export async function body(request: Request, optional = false): Promise<Record<string, unknown>> {
  // Bound the streamed body too: Content-Length is optional and untrusted.
  const reader = request.body?.getReader();
  if (!reader) {
    if (optional) return {};
    throw new HttpError(400, 'JSON body required');
  }
  const chunks: Uint8Array[] = [];
  let size = 0;
  for (;;) {
    const next = await reader.read();
    if (next.done) break;
    size += next.value.byteLength;
    if (size > 65536) {
      await reader.cancel();
      throw new HttpError(413, 'Body exceeds 64 KiB');
    }
    chunks.push(next.value);
  }
  const bytes = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) { bytes.set(chunk, offset); offset += chunk.byteLength; }
  if (optional && size === 0) return {};
  try {
    const value = JSON.parse(new TextDecoder().decode(bytes));
    if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error();
    return value;
  } catch { throw new HttpError(400, 'JSON object required'); }
}

// The sender a mesh delivery names, bounded and shape-checked. Absent for
// direct API callers.
export function source(value: unknown) {
  if (value == null) return undefined;
  if (typeof value !== 'object' || Array.isArray(value)) throw new HttpError(400, 'source must be an object');
  const input = value as Record<string, unknown>;
  const field = (key: string, required: boolean) => {
    const item = input[key];
    if (item == null && !required) return undefined;
    if (typeof item !== 'string' || !item || item.length > 200) throw new HttpError(400, `source.${key} must be 1–200 characters`);
    return item;
  };
  const result: Record<string, string> = { from: field('from', true)!, type: field('type', true)! };
  for (const key of ['fromPeerId', 'correlationId']) {
    const item = field(key, false);
    if (item) result[key] = item;
  }
  return result;
}

export function scopedName(owner: string, id: string): string {
  return JSON.stringify([owner, id]);
}
