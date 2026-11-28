// Client for the home proxy's /api routes. The page's own origin is the proxy. The IPTV login goes to the
// proxy once, in a POST body (/api/session); after that the HttpOnly cookie identifies the session. If the
// proxy forgets the session (it restarted), the login is sent again once, transparently.
import { apiType, toCategory, toItem, type Category, type Item, type Kind } from './catalog';

export interface Account { auth?: string | number; status?: string; exp_date?: string | null; is_trial?: string; active_cons?: string | number; max_connections?: string | number }

export class ProxyError extends Error {
  constructor(message: string, public status: number) { super(message); }
}

let login: { username: string; password: string } | null = null;
let signingIn: Promise<Account> | null = null;

async function errorText(r: Response): Promise<string> {
  const t = await r.text().catch(() => '');
  try { return JSON.parse(t).error || t; } catch { return t.trim() || r.statusText; }
}

/** Starts a proxy session for a line. Keeps the login in memory only, to sign in again if the proxy restarts. */
export async function signIn(username: string, password: string): Promise<Account> {
  login = { username, password };
  return renew();
}

function renew(): Promise<Account> {
  if (!login) return Promise.reject(new ProxyError('Not signed in to the home proxy.', 401));
  if (signingIn) return signingIn;
  const body = JSON.stringify(login);
  signingIn = (async () => {
    try {
      const r = await fetch('/api/session', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body, credentials: 'same-origin' });
      if (!r.ok) throw new ProxyError(await errorText(r), r.status);
      return (await r.json()).account as Account;
    } finally { signingIn = null; }
  })();
  return signingIn;
}

export async function signOut() {
  login = null;
  await fetch('/api/logout', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }).catch(() => { });
}

/** Ensures the proxy still knows this browser's session (used before handing a /play URL to the video element). */
export async function ensureSession(): Promise<void> {
  const r = await fetch('/api/session', { credentials: 'same-origin' });
  if (r.ok && (await r.json()).signedIn) return;
  await renew();
}

async function getJSON<T>(path: string, signal?: AbortSignal): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    const r = await fetch(path, { credentials: 'same-origin', signal });
    if (r.status === 401 && attempt === 0 && login) { await renew(); continue; }
    if (!r.ok) throw new ProxyError(await errorText(r), r.status);
    return r.json() as Promise<T>;
  }
}

const memo = new Map<string, Promise<unknown>>();
function cached<T>(key: string, load: () => Promise<T>): Promise<T> {
  let p = memo.get(key) as Promise<T> | undefined;
  if (!p) {
    p = load();
    memo.set(key, p);
    p.catch(() => memo.delete(key));
  }
  return p;
}
export function clearCache() { memo.clear(); }

export const account = () => getJSON<Account>('/api/account');

export function categories(kind: Kind): Promise<Category[]> {
  return cached(`cats:${kind}`, async () =>
    (await getJSON<Record<string, unknown>[]>(`/api/categories?type=${apiType(kind)}`)).map(toCategory));
}

/** Titles in one category, or every title of a kind (category omitted; large). */
export function streams(kind: Kind, category?: string): Promise<Item[]> {
  return cached(`streams:${kind}:${category ?? '*'}`, async () => {
    const q = category ? `&category=${encodeURIComponent(category)}` : '';
    const list = await getJSON<Record<string, unknown>[]>(`/api/streams?type=${apiType(kind)}${q}`);
    return Array.isArray(list) ? list.map(m => toItem(kind, m)) : [];
  });
}

export const vodInfo = (id: number) => cached(`vod:${id}`, () => getJSON<VodInfo>(`/api/vod/${id}`));
export const seriesInfo = (id: number) => cached(`series:${id}`, () => getJSON<SeriesInfo>(`/api/series/${id}`));
export const shortEPG = (id: number, limit = 4) => getJSON<{ epg_listings?: EPGRaw[] }>(`/api/epg/${id}?limit=${limit}`);

export interface VodInfo {
  info?: { name?: string; movie_image?: string; cover_big?: string; backdrop_path?: string[] | string; plot?: string; description?: string; genre?: string; releasedate?: string; duration?: string; duration_secs?: number; rating?: string | number; cast?: string; director?: string; tmdb_id?: string };
  movie_data?: { stream_id?: number; name?: string; container_extension?: string; category_id?: string };
}
export interface EpisodeRaw { id: string; episode_num?: number | string; title?: string; container_extension?: string; season?: number | string; info?: { duration_secs?: number; duration?: string; plot?: string; movie_image?: string; releasedate?: string } }
export interface SeriesInfo {
  info?: { name?: string; cover?: string; backdrop_path?: string[] | string; plot?: string; genre?: string; releaseDate?: string; rating?: string | number; cast?: string };
  episodes?: Record<string, EpisodeRaw[]> | EpisodeRaw[][];
}
export interface EPGRaw { id?: string; title?: string; description?: string; start_timestamp?: string | number; stop_timestamp?: string | number }

/** Playback URLs: same origin, no login in them; the proxy adds it. */
export const playURL = {
  movie: (id: number, ext: string) => `/play/movie/${id}.${ext || 'mp4'}`,
  episode: (id: string | number, ext: string) => `/play/series/${id}.${ext || 'mp4'}`,
  live: (id: number) => `/play/live/${id}.m3u8`
};

/** An image from the catalogue or from a synced document; provider-hosted ones go through the proxy. */
export function imageURL(src: string | undefined | null): string {
  if (!src) return '';
  if (src.startsWith('/api/')) return src;
  if (/^https?:\/\//i.test(src)) return src;
  return '';
}
export const proxiedImage = (src: string) => `/api/img?u=${encodeURIComponent(src)}`;

/** Whether the line's connections are all in use (another device is streaming). */
export async function lineBusy(): Promise<{ busy: boolean; active: number; max: number } | null> {
  try {
    const a = await account();
    const active = Number(a.active_cons ?? 0), max = Number(a.max_connections ?? 0);
    return { busy: max > 0 && active >= max, active, max };
  } catch { return null; }
}
