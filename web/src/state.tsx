// App state: Firebase household -> profile -> IPTV line -> home-proxy session.
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import * as cloud from './cloud';
import type { FavoriteDoc, Line, Profile, ProgressDoc, CategoryTag } from './cloud';
import type { FilterCtx } from './catalog';
import * as proxy from './proxy';
import { browserName } from './util';

export type Phase = 'loading' | 'signin' | 'profiles' | 'lines' | 'connecting' | 'ready' | 'proxy-error';

interface State {
  phase: Phase;
  error: string;
  owner: string | null;
  ownerName: string;
  isAccount: boolean;
  profiles: Profile[];
  lines: Line[];
  profile: Profile | null;
  line: Line | null;
  account: proxy.Account | null;
  favorites: FavoriteDoc[];
  progress: ProgressDoc[];
  filter: FilterCtx;
}

interface Actions {
  joined: () => Promise<void>;
  pickProfile: (p: Profile) => void;
  pickLine: (l: Line) => void;
  switchProfile: () => void;
  retryProxy: () => void;
  leave: () => Promise<void>;
  isFavorite: (kind: string, id: number) => boolean;
}

const Ctx = createContext<(State & Actions) | null>(null);
export const useApp = () => useContext(Ctx)!;

const showAdultPref = (p: Profile | null) => !!(p?.prefs && (p.prefs as Record<string, unknown>).showAdult);

export function AppProvider({ children }: { children: ReactNode }) {
  const [phase, setPhase] = useState<Phase>('loading');
  const [error, setError] = useState('');
  const [owner, setOwner] = useState<string | null>(null);
  const [ownerName, setOwnerName] = useState('');
  const [isAccount, setIsAccount] = useState(false);
  const [profiles, setProfiles] = useState<Profile[]>([]);
  const [lines, setLines] = useState<Line[]>([]);
  const [profileId, setProfileId] = useState<string | null>(null);
  const [lineId, setLineId] = useState<string | null>(null);
  const [account, setAccount] = useState<proxy.Account | null>(null);
  const [favorites, setFavorites] = useState<FavoriteDoc[]>([]);
  const [progress, setProgress] = useState<ProgressDoc[]>([]);
  const [tags, setTags] = useState<Record<string, CategoryTag>>({});
  const [kidsScores, setKidsScores] = useState<Record<string, number> | null>(null);
  const connected = useRef<string>(''); // "<lineId>:<username>" the proxy session is for

  const profile = profiles.find(p => p.id === profileId) || null;
  const line = lines.find(l => l.id === lineId) || null;

  /** After sign-in or pairing: open the household. */
  const joined = useCallback(async () => {
    const h = await cloud.household();
    if (!h) { setPhase('signin'); return; }
    setOwner(h.owner);
    setOwnerName(h.ownerName);
    setIsAccount(cloud.isAccountUser(cloud.currentUser()));
    cloud.setDeviceName(`Web (${browserName()})`);
    cloud.watchHousehold(h.owner, {
      onProfiles: setProfiles,
      onLines: setLines,
      onRemoved: () => { cloud.leave(null).finally(() => { setOwner(null); setPhase('signin'); }); }
    });
    setPhase('profiles');
  }, []);

  useEffect(() => {
    cloud.start().then(() => joined()).catch(e => { setError(String(e?.message || e)); setPhase('signin'); });
  }, [joined]);

  // Profiles arrived: reuse the last one if it needs no PIN.
  useEffect(() => {
    if (phase !== 'profiles' || profileId || !profiles.length) return;
    const last = profiles.find(p => p.id === cloud.lastProfileId());
    if (last && !(last.prefs && (last.prefs as Record<string, unknown>).pinHash && !last.kids)) setProfileId(last.id);
  }, [phase, profiles, profileId]);

  // Profile chosen: pick the line (the last one, or the only one).
  useEffect(() => {
    if (!profileId || !lines.length) return;
    if (lineId && lines.some(l => l.id === lineId)) return;
    const last = lines.find(l => l.id === cloud.lastLineId());
    if (last || lines.length === 1) setLineId((last || lines[0]).id);
    else setPhase('lines');
  }, [profileId, lines, lineId]);

  // Line chosen (or its login changed on the phone): start the proxy session.
  const connect = useCallback(async (l: Line) => {
    const tag = `${l.id}:${l.username}:${l.password}`;
    if (connected.current === tag) return;
    connected.current = tag;
    setPhase('connecting');
    setError('');
    try {
      proxy.clearCache();
      setAccount(await proxy.signIn(l.username, l.password));
      setPhase('ready');
    } catch (e) {
      connected.current = '';
      const err = e as proxy.ProxyError;
      setError(err.status === 401
        ? `${err.message} Ask the owner to add this line on the mini PC (install.ps1 -AddLogin).`
        : err.status === 429 ? 'Too many wrong logins from this network. Try again in an hour.'
          : `Couldn't reach the home proxy: ${err.message}`);
      setPhase('proxy-error');
    }
  }, []);

  useEffect(() => {
    if (owner && profile && line) connect(line);
  }, [owner, profile, line, connect]);

  // Profile + line: sync favorites and progress, category tags and kids scores.
  useEffect(() => {
    if (!owner || !profileId || !lineId) return;
    cloud.startSession(owner, profileId, lineId, { onFavorites: setFavorites, onProgress: setProgress });
    const offTags = cloud.watchLineTags(owner, lineId, setTags);
    return () => { offTags(); cloud.stopSession(); };
  }, [owner, profileId, lineId]);

  const kids = !!profile?.kids;
  useEffect(() => {
    setKidsScores(null);
    if (!owner || !lineId || !kids) return;
    return cloud.watchKidsTitles(owner, lineId, setKidsScores);
  }, [owner, lineId, kids]);

  const filter = useMemo<FilterCtx>(() => ({ kids, showAdult: showAdultPref(profile), tags, kidsScores }), [kids, profile, tags, kidsScores]);
  const favSet = useMemo(() => new Set(favorites.map(f => `${f.kind}:${f.id}`)), [favorites]);

  const actions: Actions = {
    joined,
    pickProfile: p => { setProfileId(p.id); if (phase === 'profiles' && line) setPhase(connected.current ? 'ready' : 'connecting'); },
    pickLine: l => { cloud.rememberLine(l.id); setLineId(l.id); },
    switchProfile: () => { setProfileId(null); setPhase('profiles'); },
    retryProxy: () => { connected.current = ''; if (line) connect(line); },
    leave: async () => {
      await proxy.signOut();
      await cloud.leave(owner);
      connected.current = '';
      setOwner(null); setProfiles([]); setLines([]); setProfileId(null); setLineId(null); setAccount(null);
      setPhase('signin');
    },
    isFavorite: (kind, id) => favSet.has(`${kind}:${id}`)
  };

  const value = {
    phase, error, owner, ownerName, isAccount, profiles, lines, profile, line, account, favorites, progress, filter, ...actions
  };
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}
