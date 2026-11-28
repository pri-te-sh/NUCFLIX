import { useEffect, useRef, useState } from 'react';
import * as cloud from '../cloud';
import { useApp } from '../state';
import { browserName, qrSVG } from '../util';

type Mode = 'pair' | 'phone' | 'email';

/** Sign-in: add this browser to a household (default), sign in with the phone, or email + password. */
export function SignIn() {
  const app = useApp();
  const [mode, setMode] = useState<Mode>('pair');
  return (
    <div className="signin">
      <div className="brand big">NUCFLIX</div>
      <div className="signin-card">
        <div className="seg">
          <button className={mode === 'pair' ? 'on' : ''} onClick={() => setMode('pair')}>Add to my household</button>
          <button className={mode === 'phone' ? 'on' : ''} onClick={() => setMode('phone')}>Sign in with phone</button>
          <button className={mode === 'email' ? 'on' : ''} onClick={() => setMode('email')}>Email</button>
        </div>
        {mode === 'email' ? <EmailForm onDone={app.joined} /> : <CodeFlow key={mode} mode={mode} onDone={app.joined} />}
        {app.error && <p className="err">{app.error}</p>}
      </div>
    </div>
  );
}

function CodeFlow({ mode, onDone }: { mode: 'pair' | 'phone'; onDone: () => Promise<void> }) {
  const [code, setCode] = useState<cloud.CodeWait | null>(null);
  const [error, setError] = useState('');
  const [now, setNow] = useState(Date.now());
  const [attempt, setAttempt] = useState(0);
  const done = useRef(false);

  useEffect(() => {
    let wait: cloud.CodeWait | null = null;
    let cancelled = false;
    setError('');
    setCode(null);
    const name = browserName();
    const finish = () => { done.current = true; onDone(); };
    const fail = (e: Error) => setError(e.message || String(e));
    (mode === 'pair' ? cloud.beginPairing(name, finish, fail) : cloud.beginPhoneSignIn(name, finish, fail))
      .then(w => { if (cancelled) w.cancel(); else { wait = w; setCode(w); } })
      .catch(fail);
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => { cancelled = true; clearInterval(t); if (!done.current) wait?.cancel(); };
  }, [mode, attempt, onDone]);

  const expired = code && now > code.expiresAt;
  const qr = code ? `nucflix://${mode === 'pair' ? 'pair' : 'signin'}?code=${code.code}` : '';
  return (
    <div className="codeflow">
      <p className="lead">
        {mode === 'pair'
          ? <>On the household owner's iPhone or Android phone, open NucFlix and scan this code, or go to <b>Account › Pair a TV</b> and type it. This browser joins the household like a Fire TV.</>
          : <>On a phone that's signed in to NucFlix, scan this code, or open <b>Account › Sign in another device</b> and type it. This browser signs in as that account.</>}
      </p>
      {error ? (
        <div className="code-box"><p className="err">{error}</p><button className="btn" onClick={() => setAttempt(a => a + 1)}>Try again</button></div>
      ) : !code ? (
        <div className="code-box"><div className="spinner" /></div>
      ) : expired ? (
        <div className="code-box"><p>The code expired.</p><button className="btn" onClick={() => setAttempt(a => a + 1)}>New code</button></div>
      ) : (
        <div className="code-box">
          <div className="qr" dangerouslySetInnerHTML={{ __html: qrSVG(qr, 200) }} />
          <div className="code">{code.code.slice(0, 4)} {code.code.slice(4)}</div>
          <div className="muted">Waiting for approval · {Math.max(1, Math.round((code.expiresAt - now) / 60000))} min left</div>
        </div>
      )}
    </div>
  );
}

function EmailForm({ onDone }: { onDone: () => Promise<void> }) {
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError('');
    try {
      await cloud.emailSignIn(email, password);
      await onDone();
    } catch (err) {
      const code = (err as { code?: string }).code || '';
      setError(/invalid-credential|wrong-password|user-not-found/.test(code) ? 'Wrong email or password.'
        : code === 'auth/too-many-requests' ? 'Too many attempts. Try again later.' : (err as Error).message);
    } finally { setBusy(false); }
  };
  return (
    <form className="email-form" onSubmit={submit}>
      <p className="lead">The household account's email and password, as on the iPhone. Google sign-in works on the phone; use one of the code options for a Google account.</p>
      <input type="email" autoComplete="username" placeholder="Email" value={email} onChange={e => setEmail(e.target.value)} required />
      <input type="password" autoComplete="current-password" placeholder="Password" value={password} onChange={e => setPassword(e.target.value)} required />
      <button className="btn primary" disabled={busy}>{busy ? 'Signing in…' : 'Sign in'}</button>
      {error && <p className="err">{error}</p>}
    </form>
  );
}
