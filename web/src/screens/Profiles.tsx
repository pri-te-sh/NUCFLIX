import { useEffect, useState } from 'react';
import * as cloud from '../cloud';
import type { Profile } from '../cloud';
import { useApp } from '../state';
import { avatarColor, AVATAR_COLORS, pinHash } from '../util';

const MAX_PROFILES = 6;
const isLocked = (p: Profile) => !p.kids && !!(p.prefs && (p.prefs as Record<string, unknown>).pinHash);

/** "Who's watching?", with the optional profile PIN and adding a profile (as on the Fire TV). */
export function Profiles() {
  const app = useApp();
  const [locked, setLocked] = useState<Profile | null>(null);
  const [adding, setAdding] = useState(false);

  if (locked) return <PinPad profile={locked} onCancel={() => setLocked(null)} onOk={() => { setLocked(null); app.pickProfile(locked); }} />;
  if (adding) return <AddProfile onDone={() => setAdding(false)} />;
  return (
    <div className="who">
      <h1>Who's watching?</h1>
      {!app.profiles.length && <p className="muted">Loading profiles…</p>}
      <div className="who-grid">
        {app.profiles.map(p => (
          <button key={p.id} className="who-tile" onClick={() => (isLocked(p) ? setLocked(p) : app.pickProfile(p))}>
            <div className="who-avatar" style={{ background: avatarColor(p.avatar) }}>
              {(p.name || '?').slice(0, 1).toUpperCase()}
              {p.kids && <span className="who-kids">KIDS</span>}
              {isLocked(p) && <span className="who-lock">🔒</span>}
            </div>
            <div className="who-name">{p.name}</div>
          </button>
        ))}
        {app.profiles.length > 0 && app.profiles.length < MAX_PROFILES && (
          <button className="who-tile add" onClick={() => setAdding(true)}>
            <div className="who-avatar">+</div>
            <div className="who-name">Add Profile</div>
          </button>
        )}
      </div>
      <p className="muted small">{app.ownerName ? `Household: ${app.ownerName}` : ''}</p>
      <button className="link" onClick={app.leave}>{app.isAccount ? 'Sign out' : 'Remove this browser from the household'}</button>
    </div>
  );
}

function PinPad({ profile, onOk, onCancel }: { profile: Profile; onOk: () => void; onCancel: () => void }) {
  const [pin, setPin] = useState('');
  const [msg, setMsg] = useState('');
  useEffect(() => {
    if (pin.length < 4) return;
    if (pinHash(profile.id, pin) === (profile.prefs as Record<string, unknown>).pinHash) onOk();
    else { setMsg('Wrong PIN'); setPin(''); }
  }, [pin, profile, onOk]);
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (/^[0-9]$/.test(e.key)) setPin(p => (p.length < 4 ? p + e.key : p));
      else if (e.key === 'Backspace') setPin(p => p.slice(0, -1));
      else if (e.key === 'Escape') onCancel();
    };
    window.addEventListener('keydown', key);
    return () => window.removeEventListener('keydown', key);
  }, [onCancel]);
  return (
    <div className="who">
      <h1>Enter the PIN for {profile.name}</h1>
      <div className="pin-dots">{[0, 1, 2, 3].map(i => <i key={i} className={i < pin.length ? 'on' : ''} />)}</div>
      <p className="err">{msg}</p>
      <div className="pin-pad">
        {['1', '2', '3', '4', '5', '6', '7', '8', '9', '', '0', '⌫'].map((k, i) => k === '' ? <span key={i} /> : (
          <button key={i} onClick={() => setPin(p => (k === '⌫' ? p.slice(0, -1) : p.length < 4 ? p + k : p))}>{k}</button>
        ))}
      </div>
      <button className="link" onClick={onCancel}>Cancel</button>
    </div>
  );
}

function AddProfile({ onDone }: { onDone: () => void }) {
  const app = useApp();
  const [name, setName] = useState('');
  const [kids, setKids] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const save = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!app.owner || !name.trim()) return;
    setBusy(true);
    try {
      const used = new Set(app.profiles.map(p => p.avatar));
      const avatar = Object.keys(AVATAR_COLORS).find(c => !used.has(c)) || 'red';
      const order = Math.max(0, ...app.profiles.map(p => p.order || 0)) + 1;
      const p = await cloud.createProfile(app.owner, { name: name.trim().slice(0, 40), avatar, kids, order });
      onDone();
      app.pickProfile(p);
    } catch (err) { setError((err as Error).message); setBusy(false); }
  };
  return (
    <form className="who add-form" onSubmit={save}>
      <h1>Add a profile</h1>
      <p className="muted">It's shared with the household's phones and TVs.</p>
      <input autoFocus maxLength={40} placeholder="Name" value={name} onChange={e => setName(e.target.value)} />
      <label className="check"><input type="checkbox" checked={kids} onChange={e => setKids(e.target.checked)} /> Kids profile (only titles checked as suitable for children)</label>
      <div className="row-btns">
        <button className="btn primary" disabled={busy || !name.trim()}>Save</button>
        <button type="button" className="btn" onClick={onDone}>Cancel</button>
      </div>
      {error && <p className="err">{error}</p>}
    </form>
  );
}
