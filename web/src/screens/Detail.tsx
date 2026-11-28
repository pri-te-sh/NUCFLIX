import { useMemo, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { formatTitle, playability } from '../catalog';
import * as cloud from '../cloud';
import * as proxy from '../proxy';
import { useApp } from '../state';
import { formatDuration } from '../util';
import { Img, useAsync } from './Browse';

const backdrop = (src: string) => {
  const u = proxy.imageURL(src);
  return (u ? { '--bg-img': `url("${u.replace(/"/g, '%22')}")` } : {}) as React.CSSProperties;
};
const firstBackdrop = (b: string[] | string | undefined) => (Array.isArray(b) ? b[0] : b) || '';

function FormatNote({ ext }: { ext: string }) {
  const p = playability(ext);
  if (p === 'yes') return null;
  return (
    <p className="note">
      {p === 'maybe'
        ? <>This file is <b>{ext.toUpperCase()}</b>. Chrome and Edge often play it; Safari and Firefox usually can't. If it doesn't play, or plays without sound, use the NucFlix app.</>
        : <>This file is <b>{ext.toUpperCase()}</b>, which browsers can't play yet. Use the NucFlix app on your phone or TV.</>}
    </p>
  );
}

export function MovieDetail() {
  const app = useApp();
  const id = Number(useParams().id);
  const info = useAsync(() => proxy.vodInfo(id), [id, app.line?.id]);
  const d = info.data;
  const name = formatTitle(d?.movie_data?.name || d?.info?.name || '').clean;
  const ext = d?.movie_data?.container_extension || 'mp4';
  const art = d?.info?.movie_image || d?.info?.cover_big || '';
  const p = app.progress.find(x => x.kind === 'movie' && Number(x.streamId) === id);
  const resume = p && p.duration && p.position > 30 && p.position / p.duration < 0.95 ? p.position : 0;
  const fav = app.isFavorite('movie', id);
  if (info.loading && !d) return <div className="page"><div className="spinner" /></div>;
  if (info.error) return <div className="page"><p className="err">{info.error}</p></div>;
  return (
    <div className="detail" style={backdrop(firstBackdrop(d?.info?.backdrop_path))}>
      <div className="detail-inner">
        <Img src={art} alt={name} className="detail-poster" />
        <div className="detail-text">
          <h1>{name}</h1>
          <div className="facts-line">
            {d?.info?.releasedate && <span>{String(d.info.releasedate).slice(0, 4)}</span>}
            {d?.info?.duration_secs ? <span>{formatDuration(d.info.duration_secs)}</span> : d?.info?.duration ? <span>{d.info.duration}</span> : null}
            {d?.info?.rating ? <span>★ {d.info.rating}</span> : null}
            {d?.info?.genre && <span>{d.info.genre}</span>}
            <span className="ext">{ext.toUpperCase()}</span>
          </div>
          <div className="row-btns">
            <Link className="btn primary" to={`/watch/movie/${id}${resume ? '?resume=1' : ''}`}>{resume ? `Resume (${formatDuration(resume)})` : '▶ Play'}</Link>
            {resume > 0 && <Link className="btn" to={`/watch/movie/${id}`}>Start over</Link>}
            <button className="btn" onClick={() => cloud.setFavorite(!fav, { kind: 'movie', id, title: name, artwork: art, ext, categoryId: d?.movie_data?.category_id })}>{fav ? '✓ My List' : '+ My List'}</button>
          </div>
          <FormatNote ext={ext} />
          <p className="plot">{d?.info?.plot || d?.info?.description}</p>
          {d?.info?.cast && <p className="muted small">Cast: {d.info.cast}</p>}
          {d?.info?.director && <p className="muted small">Director: {d.info.director}</p>}
        </div>
      </div>
    </div>
  );
}

export interface Episode { id: string; num: number; season: number; title: string; ext: string; duration: number; plot: string; image: string }

export function episodesOf(info: proxy.SeriesInfo | null): Map<number, Episode[]> {
  const out = new Map<number, Episode[]>();
  const raw = info?.episodes;
  if (!raw) return out;
  const lists: [number, proxy.EpisodeRaw[]][] = Array.isArray(raw)
    ? raw.map((l, i) => [Number(l?.[0]?.season ?? i + 1), l || []])
    : Object.entries(raw).map(([k, l]) => [Number(k), l || []]);
  for (const [s, l] of lists) {
    out.set(s, l.map(e => ({
      id: String(e.id), num: Number(e.episode_num) || 0, season: s, title: e.title || '', ext: e.container_extension || 'mp4',
      duration: Number(e.info?.duration_secs) || 0, plot: e.info?.plot || '', image: e.info?.movie_image || ''
    })).sort((a, b) => a.num - b.num));
  }
  return new Map([...out.entries()].sort((a, b) => a[0] - b[0]));
}

export function SeriesDetail() {
  const app = useApp();
  const id = Number(useParams().id);
  const info = useAsync(() => proxy.seriesInfo(id), [id, app.line?.id]);
  const seasons = useMemo(() => episodesOf(info.data), [info.data]);
  const lastEp = app.progress.find(x => x.kind === 'episode' && Number(x.seriesId) === id);
  const [season, setSeason] = useState<number | null>(null);
  const cur = season ?? (lastEp?.season && seasons.has(lastEp.season) ? lastEp.season : [...seasons.keys()][0]);
  const d = info.data?.info;
  const name = formatTitle(d?.name || '').clean;
  const fav = app.isFavorite('series', id);
  if (info.loading && !info.data) return <div className="page"><div className="spinner" /></div>;
  if (info.error) return <div className="page"><p className="err">{info.error}</p></div>;
  const eps = seasons.get(cur!) || [];
  const exts = new Set(eps.map(e => e.ext.toLowerCase()));
  return (
    <div className="detail" style={backdrop(firstBackdrop(d?.backdrop_path))}>
      <div className="detail-inner">
        <Img src={d?.cover} alt={name} className="detail-poster" />
        <div className="detail-text">
          <h1>{name}</h1>
          <div className="facts-line">
            {d?.releaseDate && <span>{String(d.releaseDate).slice(0, 4)}</span>}
            {d?.rating ? <span>★ {d.rating}</span> : null}
            {d?.genre && <span>{d.genre}</span>}
            <span>{seasons.size} season{seasons.size === 1 ? '' : 's'}</span>
          </div>
          <div className="row-btns">
            {lastEp && <Link className="btn primary" to={`/watch/episode/${id}/${lastEp.episodeId}?resume=1`}>Resume {lastEp.subtitle?.split(' • ')[0]}</Link>}
            <button className="btn" onClick={() => cloud.setFavorite(!fav, { kind: 'series', id, title: name, artwork: d?.cover })}>{fav ? '✓ My List' : '+ My List'}</button>
          </div>
          <p className="plot">{d?.plot}</p>
          {exts.size === 1 && <FormatNote ext={[...exts][0]} />}
        </div>
      </div>
      <div className="seasons">
        <div className="season-tabs">
          {[...seasons.keys()].map(s => <button key={s} className={s === cur ? 'on' : ''} onClick={() => setSeason(s)}>Season {s}</button>)}
        </div>
        <div className="episodes">
          {eps.map(e => {
            const p = app.progress.find(x => x.kind === 'episode' && String(x.episodeId) === e.id);
            return (
              <Link key={e.id} to={`/watch/episode/${id}/${e.id}${p ? '?resume=1' : ''}`} className="episode">
                <Img src={e.image || d?.cover} alt={e.title} className="ep-img" />
                <div className="ep-text">
                  <div className="t">{e.num}. {formatTitle(e.title).clean || `Episode ${e.num}`}</div>
                  <div className="muted small">{formatDuration(e.duration)} {e.ext !== 'mp4' && <span className="ext">{e.ext.toUpperCase()}</span>}</div>
                  <p className="small">{e.plot}</p>
                </div>
                {p && p.duration > 0 && <div className="bar"><i style={{ width: `${Math.min(100, (p.position / p.duration) * 100)}%` }} /></div>}
              </Link>
            );
          })}
        </div>
      </div>
    </div>
  );
}
