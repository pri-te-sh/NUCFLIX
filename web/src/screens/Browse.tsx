import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { Link, NavLink, useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { categoryVisible, itemVisible, normalizeSearch, type Category, type Item, type Kind } from '../catalog';
import type { FavoriteDoc, ProgressDoc } from '../cloud';
import * as proxy from '../proxy';
import { useApp } from '../state';
import { avatarColor, portableImage } from '../util';

// ---------------------------------------------------------------- shared bits

export function Img({ src, alt, className }: { src?: string; alt: string; className?: string }) {
  const first = proxy.imageURL(src);
  const [url, setUrl] = useState(first);
  const [failed, setFailed] = useState(false);
  useEffect(() => { setUrl(first); setFailed(false); }, [first]);
  if (!url || failed) return <div className={`img-ph ${className || ''}`}><span>{alt.slice(0, 40)}</span></div>;
  return (
    <img className={className} src={url} alt={alt} loading="lazy" decoding="async" referrerPolicy="no-referrer"
      onError={() => {
        // Provider-hosted artwork is region-blocked from India, and /api/asset links die when the proxy
        // restarts: retry once through the home proxy with the original URL.
        const orig = portableImage(src);
        if (orig && url === first && /^https?:/i.test(orig)) setUrl(proxy.proxiedImage(orig));
        else setFailed(true);
      }} />
  );
}

export function Header() {
  const app = useApp();
  const nav = useNavigate();
  const [params] = useSearchParams();
  const [q, setQ] = useState(params.get('q') || '');
  const [menu, setMenu] = useState(false);
  const submit = (e: React.FormEvent) => { e.preventDefault(); if (q.trim()) nav(`/search?q=${encodeURIComponent(q.trim())}`); };
  return (
    <header className="top">
      <Link to="/" className="brand">NUCFLIX</Link>
      <nav>
        <NavLink to="/" end>Home</NavLink>
        <NavLink to="/movies">Movies</NavLink>
        <NavLink to="/series">Series</NavLink>
        <NavLink to="/live">Live TV</NavLink>
        <NavLink to="/list">My List</NavLink>
      </nav>
      <form className="search" onSubmit={submit}>
        <input type="search" placeholder="Search titles" value={q} onChange={e => setQ(e.target.value)} />
      </form>
      <div className="me">
        <button className="avatar" style={{ background: avatarColor(app.profile?.avatar) }} onClick={() => setMenu(m => !m)} aria-label="Profile menu">
          {(app.profile?.name || '?').slice(0, 1).toUpperCase()}
        </button>
        {menu && (
          <div className="menu" onMouseLeave={() => setMenu(false)}>
            <div className="menu-head">{app.profile?.name}{app.profile?.kids ? ' · Kids' : ''}</div>
            <button onClick={() => { setMenu(false); app.switchProfile(); }}>Switch profile</button>
            {app.lines.length > 1 && app.lines.map(l => (
              <button key={l.id} className={l.id === app.line?.id ? 'cur' : ''} onClick={() => { setMenu(false); app.pickLine(l); }}>Line: {l.name}</button>
            ))}
            <button onClick={() => { setMenu(false); nav('/account'); }}>Account</button>
            <button onClick={() => { setMenu(false); app.leave(); }}>{app.isAccount ? 'Sign out' : 'Leave household'}</button>
          </div>
        )}
      </div>
    </header>
  );
}

export function Poster({ item, progress }: { item: Item; progress?: number }) {
  const to = item.kind === 'movie' ? `/movie/${item.id}` : item.kind === 'series' ? `/show/${item.id}` : `/watch/live/${item.id}`;
  return (
    <Link to={to} className={`poster ${item.kind === 'live' ? 'wide' : ''}`} title={item.cleanName}>
      <Img src={item.image} alt={item.cleanName} />
      <div className="poster-meta">
        <span className="t">{item.cleanName}</span>
        {item.badges.length > 0 && <span className="badges">{item.badges.map(b => <i key={b}>{b}</i>)}</span>}
      </div>
      {progress != null && progress > 0 && <div className="bar"><i style={{ width: `${Math.min(100, progress * 100)}%` }} /></div>}
    </Link>
  );
}

/** A grid that renders more posters as you scroll (categories can hold thousands of titles). */
export function Grid({ items, empty }: { items: Item[]; empty?: ReactNode }) {
  const [shown, setShown] = useState(120);
  const sentinel = useRef<HTMLDivElement>(null);
  useEffect(() => setShown(120), [items]);
  useEffect(() => {
    const el = sentinel.current;
    if (!el) return;
    const io = new IntersectionObserver(es => { if (es[0].isIntersecting) setShown(n => n + 120); }, { rootMargin: '800px' });
    io.observe(el);
    return () => io.disconnect();
  }, [items]);
  if (!items.length) return <div className="empty">{empty ?? 'Nothing here.'}</div>;
  return (
    <>
      <div className={`grid ${items[0].kind === 'live' ? 'wide' : ''}`}>
        {items.slice(0, shown).map(x => <Poster key={`${x.kind}-${x.id}`} item={x} />)}
      </div>
      {shown < items.length && <div ref={sentinel} className="sentinel" />}
    </>
  );
}

function useAsync<T>(load: () => Promise<T>, deps: unknown[]): { data: T | null; error: string; loading: boolean } {
  const [s, setS] = useState<{ data: T | null; error: string; loading: boolean }>({ data: null, error: '', loading: true });
  useEffect(() => {
    let live = true;
    setS(p => ({ data: p.data, error: '', loading: true }));
    load().then(d => live && setS({ data: d, error: '', loading: false }))
      .catch(e => live && setS({ data: null, error: String(e?.message || e), loading: false }));
    return () => { live = false; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);
  return s;
}
export { useAsync };

// ---------------------------------------------------------------- Home

function progressItem(p: ProgressDoc): { to: string; title: string; subtitle?: string; artwork?: string; frac: number } {
  const to = p.kind === 'episode' ? `/watch/episode/${p.seriesId}/${p.episodeId}` : p.kind === 'movie' ? `/watch/movie/${p.streamId}` : `/watch/live/${p.streamId}`;
  return { to, title: p.title, subtitle: p.subtitle, artwork: p.artwork, frac: p.duration ? p.position / p.duration : 0 };
}

export function Home() {
  const app = useApp();
  const continuing = app.progress.filter(p => p.kind !== 'live' && p.duration > 0 && p.position > 30 && p.position / p.duration < 0.95).slice(0, 30);
  const recentLive = app.progress.filter(p => p.kind === 'live').slice(0, 12);
  return (
    <div className="page">
      <Hero />
      {continuing.length > 0 && (
        <Row title="Continue watching">
          {continuing.map(p => {
            const it = progressItem(p);
            return (
              <Link key={p.key} to={it.to} className="card">
                <Img src={it.artwork} alt={it.title} />
                <div className="card-meta"><span className="t">{it.title}</span>{it.subtitle && <span className="s">{it.subtitle}</span>}<span className="s dev">{p.device}</span></div>
                <div className="bar"><i style={{ width: `${it.frac * 100}%` }} /></div>
              </Link>
            );
          })}
        </Row>
      )}
      {recentLive.length > 0 && (
        <Row title="Recently watched channels">
          {recentLive.map(p => (
            <Link key={p.key} to={`/watch/live/${p.streamId}`} className="card wide"><Img src={p.artwork} alt={p.title} /><div className="card-meta"><span className="t">{p.title}</span></div></Link>
          ))}
        </Row>
      )}
      <FavRow favorites={app.favorites} />
      <LatestRow kind="movie" title="Recently added movies" />
      <LatestRow kind="series" title="Recently updated series" />
    </div>
  );
}

function Hero() {
  const app = useApp();
  const a = app.account;
  return (
    <div className="hero">
      <div>
        <h1>Hi {app.profile?.name}</h1>
        <p className="muted">Streaming through the home proxy{a?.max_connections ? ` · line allows ${a.max_connections} stream${Number(a.max_connections) === 1 ? '' : 's'} at a time` : ''}.</p>
      </div>
    </div>
  );
}

function FavRow({ favorites }: { favorites: FavoriteDoc[] }) {
  if (!favorites.length) return null;
  const sorted = favorites.slice().sort((a, b) => (b.addedAt?.toMillis?.() || 0) - (a.addedAt?.toMillis?.() || 0));
  return (
    <Row title="My List">
      {sorted.map(f => <FavCard key={f.key} f={f} />)}
    </Row>
  );
}

function FavCard({ f }: { f: FavoriteDoc }) {
  const to = f.kind === 'movie' ? `/movie/${f.id}` : f.kind === 'series' ? `/show/${f.id}` : `/watch/live/${f.id}`;
  return <Link to={to} className={`card ${f.kind === 'live' ? 'wide' : 'tall'}`}><Img src={f.artwork} alt={f.title} /><div className="card-meta"><span className="t">{f.title}</span></div></Link>;
}

/** The newest titles of a kind: from the first few visible categories, so Home doesn't load the whole catalogue. */
function LatestRow({ kind, title }: { kind: Kind; title: string }) {
  const app = useApp();
  const { data } = useAsync(async () => {
    const cats = (await proxy.categories(kind)).filter(c => categoryVisible(kind, c, app.filter)).slice(0, 4);
    const lists = await Promise.all(cats.map(c => proxy.streams(kind, c.id).catch(() => [] as Item[])));
    return lists.flat().filter(x => itemVisible(x, app.filter)).sort((a, b) => b.added - a.added).slice(0, 30);
  }, [kind, app.filter, app.line?.id]);
  if (!data?.length) return null;
  return <Row title={title}>{data.map(x => <Poster key={x.id} item={x} />)}</Row>;
}

export function Row({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="row">
      <h2>{title}</h2>
      <div className="row-scroll">{children}</div>
    </section>
  );
}

// ---------------------------------------------------------------- Movies / Series / Live: categories + grid

export function Browse({ kind }: { kind: Kind }) {
  const app = useApp();
  const nav = useNavigate();
  const { cat } = useParams();
  const [filter, setFilter] = useState('');
  const cats = useAsync(() => proxy.categories(kind), [kind, app.line?.id]);
  const visible = useMemo(() => (cats.data || []).filter(c => categoryVisible(kind, c, app.filter)), [cats.data, kind, app.filter]);
  const current: Category | undefined = visible.find(c => c.id === cat) || visible[0];
  const items = useAsync(() => (current ? proxy.streams(kind, current.id) : Promise.resolve([] as Item[])), [kind, current?.id, app.line?.id]);
  const shown = useMemo(() => {
    const list = (items.data || []).filter(x => itemVisible(x, app.filter));
    const q = normalizeSearch(filter);
    return q ? list.filter(x => normalizeSearch(x.cleanName).includes(q)) : list;
  }, [items.data, app.filter, filter]);
  const base = kind === 'movie' ? '/movies' : kind === 'series' ? '/series' : '/live';

  return (
    <div className="browse">
      <aside className="cats">
        {cats.loading && !cats.data && <div className="spinner small" />}
        {cats.error && <p className="err">{cats.error}</p>}
        {visible.map(c => (
          <button key={c.id} className={c.id === current?.id ? 'on' : ''} onClick={() => { setFilter(''); nav(`${base}/${c.id}`); }}>{c.cleanName}</button>
        ))}
        {app.filter.kids && kind !== 'live' && app.filter.kidsScores === null && <p className="muted small">Checking titles for kids…</p>}
      </aside>
      <main className="browse-main">
        <div className="browse-head">
          <h1>{current?.cleanName || (kind === 'movie' ? 'Movies' : kind === 'series' ? 'Series' : 'Live TV')}</h1>
          <input className="filter" placeholder={`Filter ${shown.length} titles`} value={filter} onChange={e => setFilter(e.target.value)} />
        </div>
        {items.loading && !items.data ? <div className="spinner" /> : items.error ? <p className="err">{items.error}</p> :
          kind === 'live' ? <ChannelList items={shown} /> : <Grid items={shown} />}
      </main>
    </div>
  );
}

function ChannelList({ items }: { items: Item[] }) {
  const app = useApp();
  if (!items.length) return <div className="empty">No channels in this category.</div>;
  return (
    <div className="channels">
      {items.slice(0, 600).map(x => (
        <Link key={x.id} to={`/watch/live/${x.id}`} className="channel">
          <Img src={x.image} alt={x.cleanName} className="logo" />
          <span className="t">{x.cleanName}</span>
          {x.badges.map(b => <i key={b} className="badge">{b}</i>)}
          {app.isFavorite('live', x.id) && <span className="fav">★</span>}
        </Link>
      ))}
    </div>
  );
}

// ---------------------------------------------------------------- Search (loads the full lists once)

export function Search() {
  const app = useApp();
  const [params] = useSearchParams();
  const q = normalizeSearch(params.get('q') || '');
  const all = useAsync(async () => {
    const [m, s, l] = await Promise.all((['movie', 'series', 'live'] as Kind[]).map(k => proxy.streams(k).catch(() => [] as Item[])));
    const catsOk = async (k: Kind) => new Set((await proxy.categories(k).catch(() => [])).filter(c => categoryVisible(k, c, app.filter)).map(c => c.id));
    const [cm, cs, cl] = await Promise.all([catsOk('movie'), catsOk('series'), catsOk('live')]);
    return { movie: m.filter(x => cm.has(x.categoryId)), series: s.filter(x => cs.has(x.categoryId)), live: l.filter(x => cl.has(x.categoryId)) };
  }, [app.filter, app.line?.id]);
  const hits = (k: Kind) => (all.data?.[k] || []).filter(x => itemVisible(x, app.filter) && normalizeSearch(x.cleanName).includes(q)).slice(0, 120);
  return (
    <div className="page">
      <h1 className="page-title">Results for “{params.get('q')}”</h1>
      {all.loading && <p className="muted"><span className="spinner small inline" /> Loading the whole catalogue the first time can take a while.</p>}
      {all.error && <p className="err">{all.error}</p>}
      {all.data && (['movie', 'series', 'live'] as Kind[]).map(k => {
        const h = hits(k);
        return h.length ? <section key={k} className="search-sec"><h2>{k === 'movie' ? 'Movies' : k === 'series' ? 'Series' : 'Channels'} ({h.length})</h2><Grid items={h} /></section> : null;
      })}
      {all.data && !hits('movie').length && !hits('series').length && !hits('live').length && <div className="empty">No matches.</div>}
    </div>
  );
}

export function MyList() {
  const app = useApp();
  const groups: [string, FavoriteDoc[]][] = [
    ['Movies', app.favorites.filter(f => f.kind === 'movie')],
    ['Series', app.favorites.filter(f => f.kind === 'series')],
    ['Channels', app.favorites.filter(f => f.kind === 'live')]
  ];
  return (
    <div className="page">
      <h1 className="page-title">My List</h1>
      {!app.favorites.length && <div className="empty">Add titles with “My List” on their page. The list is shared with this profile on every device.</div>}
      {groups.filter(([, l]) => l.length).map(([t, l]) => (
        <section key={t} className="search-sec"><h2>{t}</h2><div className="grid">{l.map(f => <FavCard key={f.key} f={f} />)}</div></section>
      ))}
    </div>
  );
}

export function AccountPage() {
  const app = useApp();
  const acct = useAsync(() => proxy.account(), []);
  const a = acct.data || app.account;
  const exp = a?.exp_date ? new Date(Number(a.exp_date) * 1000).toLocaleDateString() : '—';
  return (
    <div className="page narrow">
      <h1 className="page-title">Account</h1>
      <dl className="facts">
        <dt>Household</dt><dd>{app.ownerName || '—'} {app.isAccount ? '(signed in as the account)' : '(this browser is a paired device)'}</dd>
        <dt>Profile</dt><dd>{app.profile?.name}{app.profile?.kids ? ' (kids)' : ''}</dd>
        <dt>IPTV line</dt><dd>{app.line?.name}</dd>
        <dt>Status</dt><dd>{a?.status || '—'}</dd>
        <dt>Expires</dt><dd>{exp}</dd>
        <dt>Streams in use</dt><dd>{a ? `${a.active_cons ?? 0} of ${a.max_connections ?? '—'}` : '—'}</dd>
        <dt>Playback</dt><dd>Through the home proxy at {location.host}</dd>
      </dl>
      <button className="btn" onClick={app.leave}>{app.isAccount ? 'Sign out' : 'Remove this browser from the household'}</button>
    </div>
  );
}
