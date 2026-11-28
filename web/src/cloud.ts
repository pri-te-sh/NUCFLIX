// NucFlix cloud (Firebase) for the web app: the same household documents as the iPhone, Android and Fire TV
// apps (see firebase/firestore.rules). A browser gets into a household in one of three ways:
//   - pairing: it signs in anonymously and shows a code that the owner approves on the phone, like a Fire TV;
//     it becomes users/{owner}/members/{browserUid}
//   - "sign in with your phone": the deviceSignIn function swaps an approved code for the account's sign-in
//   - email and password of the household account
// Firestore keeps its default in-memory cache, so nothing from the account (IPTV logins included) is written
// to the browser's storage. Only non-secret IDs (household, chosen profile/line) go in localStorage.
import { initializeApp } from 'firebase/app';
import {
  connectAuthEmulator, getAuth, signInAnonymously, signInWithCustomToken,
  signInWithEmailAndPassword, signOut, type Auth, type User
} from 'firebase/auth';
import {
  collection, connectFirestoreEmulator, deleteDoc, doc, getDoc, getFirestore, limit, onSnapshot, orderBy, query,
  serverTimestamp, setDoc, Timestamp, where, writeBatch, type Firestore, type Unsubscribe
} from 'firebase/firestore';
import { connectFunctionsEmulator, getFunctions, httpsCallable, type Functions } from 'firebase/functions';
import { firebaseConfig } from './firebaseConfig';
import { portableImage } from './util';

const K = { owner: 'nucflix.web.owner', ownerName: 'nucflix.web.ownerName', profile: 'nucflix.web.profile', line: 'nucflix.web.line' };
const CODE_ALPHABET = 'ABCDEFGHJKLMNPQRSTUVWXYZ23456789'; // no O/0 or I/1
const PROGRESS_INTERVAL = 20000;
const KIDS_SHARDS = 8;

export const ls = {
  get: (k: string): string | null => { try { return localStorage.getItem(k); } catch { return null; } },
  set: (k: string, v: string | null) => { try { if (v == null) localStorage.removeItem(k); else localStorage.setItem(k, v); } catch { /* private mode */ } }
};

export interface Profile { id: string; name: string; avatar?: string; kids?: boolean; order?: number; prefs?: Record<string, unknown> }
export interface Line { id: string; name: string; serverURL: string; username: string; password: string }
export interface ProgressDoc {
  key: string; lineId: string; kind: 'movie' | 'episode' | 'live'; title: string; subtitle?: string; artwork?: string;
  ext?: string; position: number; duration: number; streamId?: number; seriesId?: number; episodeId?: string;
  season?: number; episode?: number; updatedAt?: Timestamp; device?: string
}
export interface FavoriteDoc { key: string; lineId: string; kind: 'movie' | 'series' | 'live'; id: number | string; title: string; artwork?: string; ext?: string; categoryId?: string; addedAt?: Timestamp }
export type CategoryTag = { kids?: number; adult?: number; lang?: string; genre?: string };

let auth: Auth;
let db: Firestore;
let functions: Functions;
let started: Promise<User | null> | null = null;
let deviceName = 'Web browser';

/** Signs in as before (Firebase keeps the session in IndexedDB) and returns the user, if any. */
export function start(): Promise<User | null> {
  if (started) return started;
  started = (async () => {
    const app = initializeApp(firebaseConfig);
    auth = getAuth(app);
    db = getFirestore(app);
    functions = getFunctions(app, 'us-central1');
    if (import.meta.env.VITE_EMULATORS) {
      const [a, f, fn] = String(import.meta.env.VITE_EMULATORS).split(',').map(Number);
      connectAuthEmulator(auth, `http://127.0.0.1:${a || 9099}`, { disableWarnings: true });
      connectFirestoreEmulator(db, '127.0.0.1', f || 8181);
      connectFunctionsEmulator(functions, '127.0.0.1', fn || 5001);
    }
    await auth.authStateReady();
    return auth.currentUser;
  })();
  return started;
}

export const currentUser = () => auth?.currentUser ?? null;
export const isAccountUser = (u: User | null) => !!u && !u.isAnonymous;
export function setDeviceName(name: string) { deviceName = name; }

/**
 * The household this browser can open: its own account when signed in as the household user, or the
 * household it was paired with (checked against the membership document). null: not in a household.
 */
export async function household(): Promise<{ owner: string; ownerName: string } | null> {
  const u = auth.currentUser;
  if (!u) return null;
  if (!u.isAnonymous) return { owner: u.uid, ownerName: u.displayName || u.email || '' };
  const owner = ls.get(K.owner);
  if (!owner) return null;
  try {
    if (!(await getDoc(doc(db, `users/${owner}/members/${u.uid}`))).exists()) { ls.set(K.owner, null); return null; }
  } catch (e) {
    if ((e as { code?: string }).code === 'permission-denied') { ls.set(K.owner, null); return null; }
    // Offline: keep the pairing; the listeners sort it out later.
  }
  return { owner, ownerName: ls.get(K.ownerName) || '' };
}

function newCode(): string {
  const bytes = new Uint8Array(8);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, b => CODE_ALPHABET[b % CODE_ALPHABET.length]).join('');
}

async function anonymousUser(): Promise<User> {
  const u = auth.currentUser;
  if (u && u.isAnonymous) return u;
  if (u) await signOut(auth);
  return (await signInAnonymously(auth)).user;
}

export interface CodeWait { code: string; expiresAt: number; cancel: () => void }

/** Pairing like a Fire TV: a code (10 minutes) the owner approves in the phone app. */
export async function beginPairing(name: string, onPaired: (ownerName: string) => void, onError: (e: Error) => void): Promise<CodeWait> {
  const me = await anonymousUser();
  const code = newCode();
  const ref = doc(db, `pairing/${code}`);
  const expiresAt = Date.now() + 10 * 60 * 1000;
  await setDoc(ref, { tvUid: me.uid, tvName: name.slice(0, 80), status: 'pending', createdAt: serverTimestamp(), expiresAt: Timestamp.fromMillis(expiresAt) });
  const unsub = onSnapshot(ref, snap => {
    const d = snap.data();
    if (!d || d.status !== 'approved' || !d.ownerUid) return;
    unsub();
    ls.set(K.owner, d.ownerUid);
    ls.set(K.ownerName, d.ownerName || '');
    deleteDoc(ref).catch(() => { });
    onPaired(d.ownerName || '');
  }, e => onError(e));
  return { code, expiresAt, cancel: () => { unsub(); deleteDoc(ref).catch(() => { }); } };
}

/** "Sign in with your phone": the deviceSignIn function's code, then the account's own sign-in. */
export async function beginPhoneSignIn(name: string, onSignedIn: () => void, onError: (e: Error) => void): Promise<CodeWait> {
  await anonymousUser();
  const call = httpsCallable<Record<string, unknown>, { code?: string; expiresAt?: number; token?: string }>(functions, 'deviceSignIn', { timeout: 30000 });
  const started = (await call({ action: 'start', name: name.slice(0, 80), platform: 'web' })).data;
  const code = started.code!;
  let redeeming = false;
  const unsub = onSnapshot(doc(db, `deviceSignIn/${code}`), async snap => {
    if (redeeming || snap.data()?.status !== 'approved') return;
    redeeming = true;
    unsub();
    try {
      const { token } = (await call({ action: 'redeem', code })).data;
      await signInWithCustomToken(auth, token!);
      ls.set(K.owner, null);
      onSignedIn();
    } catch (e) { onError(e as Error); }
  }, () => { /* the document is deleted after redeeming */ });
  return { code, expiresAt: started.expiresAt || Date.now() + 600000, cancel: unsub };
}

export async function emailSignIn(email: string, password: string): Promise<void> {
  if (auth.currentUser?.isAnonymous) await signOut(auth);
  await signInWithEmailAndPassword(auth, email.trim(), password);
  ls.set(K.owner, null);
}

/** Leaves the household on this browser: a paired browser removes its membership; an account signs out. */
export async function leave(owner: string | null): Promise<void> {
  stopSession();
  stopHousehold();
  const u = auth.currentUser;
  if (u?.isAnonymous && owner) await deleteDoc(doc(db, `users/${owner}/members/${u.uid}`)).catch(() => { });
  ls.set(K.owner, null);
  ls.set(K.profile, null);
  ls.set(K.line, null);
  await signOut(auth);
}

// ---------------------------------------------------------------- household (profiles + lines)

let householdUnsubs: Unsubscribe[] = [];

export function watchHousehold(owner: string, cb: { onProfiles: (p: Profile[]) => void; onLines: (l: Line[]) => void; onRemoved: () => void }) {
  stopHousehold();
  const lost = (e: { code?: string }) => { if (e.code === 'permission-denied') cb.onRemoved(); };
  householdUnsubs.push(onSnapshot(collection(db, `users/${owner}/profiles`), s => {
    cb.onProfiles(s.docs.map(d => ({ id: d.id, ...d.data() }) as Profile)
      .sort((a, b) => (a.order || 0) - (b.order || 0) || String(a.name).localeCompare(b.name)));
  }, lost));
  householdUnsubs.push(onSnapshot(collection(db, `users/${owner}/lines`), s => {
    // Lines stay in memory only.
    cb.onLines(s.docs.map(d => ({ id: d.id, name: d.get('name') || 'IPTV', serverURL: d.get('serverURL'), username: d.get('username'), password: d.get('password') || '' }))
      .filter(l => l.serverURL && l.username).sort((a, b) => a.name.localeCompare(b.name)));
  }, lost));
  const u = auth.currentUser;
  if (u?.isAnonymous) {
    householdUnsubs.push(onSnapshot(doc(db, `users/${owner}/members/${u.uid}`), { includeMetadataChanges: true }, d => {
      if (!d.exists() && !d.metadata.fromCache) cb.onRemoved();
    }, lost));
  }
}

export function stopHousehold() { householdUnsubs.forEach(u => u()); householdUnsubs = []; }

export async function createProfile(owner: string, p: { name: string; avatar: string; kids: boolean; order: number }): Promise<Profile> {
  const ref = doc(collection(db, `users/${owner}/profiles`));
  const data = { ...p, prefs: { autoplayNext: true }, createdAt: serverTimestamp(), updatedAt: serverTimestamp() };
  await setDoc(ref, data);
  return { id: ref.id, ...p, prefs: data.prefs };
}

// ---------------------------------------------------------------- one profile on one line

let session: { owner: string; profileId: string; lineId: string } | null = null;
let profileUnsubs: Unsubscribe[] = [];
const pending = new Map<string, Record<string, unknown>>();
const lastWrite = new Map<string, number>();
let flushTimer: ReturnType<typeof setTimeout> | null = null;

export const lastProfileId = () => ls.get(K.profile);
export const lastLineId = () => ls.get(K.line);
export const rememberLine = (id: string) => ls.set(K.line, id);

export function startSession(owner: string, profileId: string, lineId: string,
  cb: { onFavorites: (f: FavoriteDoc[]) => void; onProgress: (p: ProgressDoc[]) => void }) {
  stopSession();
  session = { owner, profileId, lineId };
  ls.set(K.profile, profileId);
  ls.set(K.line, lineId);
  const base = `users/${owner}/profiles/${profileId}`;
  const mine = <T,>(docs: { id: string; data: (o: object) => Record<string, unknown> }[]) =>
    docs.map(d => ({ key: d.id, ...d.data({ serverTimestamps: 'estimate' }) }) as unknown as T & { lineId: string })
      .filter(d => d.lineId === lineId);
  profileUnsubs.push(onSnapshot(query(collection(db, `${base}/favorites`), where('lineId', '==', lineId)),
    s => cb.onFavorites(mine<FavoriteDoc>(s.docs)), () => cb.onFavorites([])));
  profileUnsubs.push(onSnapshot(query(collection(db, `${base}/progress`), where('lineId', '==', lineId), orderBy('updatedAt', 'desc'), limit(150)),
    s => cb.onProgress(mine<ProgressDoc>(s.docs)), () => cb.onProgress([])));
}

export function stopSession() {
  flush();
  profileUnsubs.forEach(u => u());
  profileUnsubs = [];
  session = null;
}

const clip = (s: unknown, n: number) => { const t = String(s); return t.length > n ? t.slice(0, n) : t; };
export const contentKey = (lineId: string, kind: string, id: string | number) => `${lineId}:${kind}:${id}`;

export interface FavoriteInput { kind: 'movie' | 'series' | 'live'; id: number; title: string; artwork?: string; ext?: string; categoryId?: string }

export function setFavorite(on: boolean, f: FavoriteInput) {
  if (!session) return;
  const ref = doc(db, `users/${session.owner}/profiles/${session.profileId}/favorites/${contentKey(session.lineId, f.kind, f.id)}`);
  if (!on) { deleteDoc(ref).catch(() => { }); return; }
  const d: Record<string, unknown> = { lineId: session.lineId, kind: f.kind, id: f.id, title: clip(f.title || 'Untitled', 300), addedAt: serverTimestamp() };
  const fa = portableImage(f.artwork);
  if (fa && fa.length <= 1000) d.artwork = fa;
  if (f.ext) d.ext = clip(f.ext, 10);
  if (f.categoryId) d.categoryId = clip(f.categoryId, 40);
  setDoc(ref, d).catch(e => console.warn('favorite', e));
}

export interface ProgressInput {
  kind: 'movie' | 'episode' | 'live'; id: number | string; title: string; subtitle?: string; artwork?: string; ext?: string;
  position: number; duration: number; streamId?: number; seriesId?: number; episodeId?: string; season?: number; episode?: number
}

export function saveProgress(p: ProgressInput, immediate = false) {
  if (!session) return;
  const key = contentKey(session.lineId, p.kind, p.id);
  const d: Record<string, unknown> = {
    lineId: session.lineId, kind: p.kind, title: clip(p.title || 'Untitled', 300),
    position: Math.max(0, Number(p.position) || 0), duration: Math.max(0, Number(p.duration) || 0),
    updatedAt: serverTimestamp(), device: clip(deviceName, 80)
  };
  for (const f of ['streamId', 'seriesId', 'episodeId', 'season', 'episode'] as const) {
    const v = p[f];
    if (v != null && v !== '' && !(typeof v === 'number' && Number.isNaN(v))) d[f] = v;
  }
  if (p.subtitle) d.subtitle = clip(p.subtitle, 300);
  const pa = portableImage(p.artwork);
  if (pa && pa.length <= 1000) d.artwork = pa;
  if (p.ext) d.ext = clip(p.ext, 10);
  pending.set(key, d);
  if (immediate || Date.now() - (lastWrite.get(key) || 0) >= PROGRESS_INTERVAL) write(key);
  else if (!flushTimer) flushTimer = setTimeout(flush, PROGRESS_INTERVAL);
}

function write(key: string) {
  const d = pending.get(key);
  if (!d || !session) return;
  pending.delete(key);
  lastWrite.set(key, Date.now());
  setDoc(doc(db, `users/${session.owner}/profiles/${session.profileId}/progress/${key}`), d).catch(e => console.warn('progress', e));
}

export function flush() {
  if (flushTimer) clearTimeout(flushTimer);
  flushTimer = null;
  for (const key of Array.from(pending.keys())) write(key);
}

export function deleteProgress(keys: string[]) {
  if (!session || !keys.length) return;
  const batch = writeBatch(db);
  keys.forEach(k => { pending.delete(k); batch.delete(doc(db, `users/${session!.owner}/profiles/${session!.profileId}/progress/${k}`)); });
  batch.commit().catch(() => { });
}

/** Paired devices may only change a profile's prefs (see firestore.rules). */
export function savePrefs(prefs: Record<string, unknown>) {
  if (!session) return;
  setDoc(doc(db, `users/${session.owner}/profiles/${session.profileId}`), { prefs, updatedAt: serverTimestamp() }, { merge: true }).catch(() => { });
}

// ---------------------------------------------------------------- AI category tags + kids scores

export function watchLineTags(owner: string, lineId: string, cb: (tags: Record<string, CategoryTag>) => void): Unsubscribe {
  return onSnapshot(doc(db, `users/${owner}/lineTags/${lineId}`), d => cb((d.exists() && d.get('cats')) || {}), () => cb({}));
}

/** Kids-suitability scores ('movie:12' -> 0..1), merged from the line's shards. cb(null) until all answered. */
export function watchKidsTitles(owner: string, lineId: string, cb: (scores: Record<string, number>) => void): Unsubscribe {
  const shards: (Record<string, number> | null)[] = new Array(KIDS_SHARDS).fill(null);
  let waiting = KIDS_SHARDS;
  const merged = () => Object.assign({}, ...shards.map(s => s || {}));
  const unsubs = shards.map((_, i) => {
    let first = true;
    const answered = () => { if (first) { first = false; if (--waiting === 0) cb(merged()); } else if (waiting === 0) cb(merged()); };
    return onSnapshot(doc(db, `users/${owner}/kidsTitles/${lineId}_${i}`), d => { shards[i] = (d.exists() && d.get('titles')) || {}; answered(); }, answered);
  });
  return () => unsubs.forEach(u => u());
}

window.addEventListener('pagehide', flush);
document.addEventListener('visibilitychange', () => { if (document.hidden) flush(); });
