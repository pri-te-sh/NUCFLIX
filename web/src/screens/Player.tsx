import Hls from 'hls.js';
import { useEffect, useMemo, useRef, useState } from 'react';
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { decodeBase64, formatTitle, playability } from '../catalog';
import * as cloud from '../cloud';
import * as proxy from '../proxy';
import { useApp } from '../state';
import { episodesOf } from './Detail';

type Problem = { title: string; text: string; retry?: boolean } | null;

interface Source {
  url: string; live: boolean; title: string; subtitle?: string; artwork?: string; ext: string;
  progress: (pos: number, dur: number) => cloud.ProgressInput;
  next?: string; // route of the next episode
}

/** Player: hls.js for live TV (Safari plays HLS itself), the video element for movies and episodes. */
export function Player({ kind }: { kind: 'movie' | 'episode' | 'live' }) {
  const app = useApp();
  const nav = useNavigate();
  const params = useParams();
  const [search] = useSearchParams();
  const video = useRef<HTMLVideoElement>(null);
  const [src, setSrc] = useState<Source | null>(null);
  const [problem, setProblem] = useState<Problem>(null);
  const [noSound, setNoSound] = useState(false);
  const [epg, setEpg] = useState<{ now?: string; next?: string }>({});
  const [attempt, setAttempt] = useState(0);
  const resume = search.get('resume') === '1';

  // Resolve what to play.
  useEffect(() => {
    let live = true;
    setSrc(null);
    setProblem(null);
    (async () => {
      if (kind === 'movie') {
        const id = Number(params.id);
        const d = await proxy.vodInfo(id);
        const ext = d.movie_data?.container_extension || 'mp4';
        const title = formatTitle(d.movie_data?.name || d.info?.name || '').clean;
        const artwork = d.info?.movie_image || '';
        return { url: proxy.playURL.movie(id, ext), live: false, title, artwork, ext,
          progress: (position, duration) => ({ kind: 'movie', id, streamId: id, title, artwork, ext, position, duration }) } as Source;
      }
      if (kind === 'episode') {
        const seriesId = Number(params.series), epId = String(params.ep);
        const info = await proxy.seriesInfo(seriesId);
        const all = [...episodesOf(info).values()].flat();
        const i = all.findIndex(e => e.id === epId);
        const e = all[i];
        if (!e) throw new Error('Episode not found.');
        const title = formatTitle(info.info?.name || '').clean;
        const subtitle = `S${e.season} E${e.num}${e.title ? ' • ' + formatTitle(e.title).clean : ''}`;
        const artwork = info.info?.cover || '';
        const nextEp = all[i + 1];
        return { url: proxy.playURL.episode(e.id, e.ext), live: false, title, subtitle, artwork, ext: e.ext,
          next: nextEp ? `/watch/episode/${seriesId}/${nextEp.id}` : undefined,
          progress: (position, duration) => ({ kind: 'episode', id: e.id, episodeId: e.id, seriesId, season: e.season, episode: e.num, title, subtitle, artwork, ext: e.ext, position, duration }) } as Source;
      }
      const id = Number(params.id);
      const fav = app.favorites.find(f => f.kind === 'live' && Number(f.id) === id);
      const recent = app.progress.find(p => p.kind === 'live' && Number(p.streamId) === id);
      let title = fav?.title || recent?.title || '';
      let artwork = fav?.artwork || recent?.artwork || '';
      if (!title) {
        // The channel's name: look in the live list (cached by the proxy and in memory here).
        const ch = (await proxy.streams('live').catch(() => [])).find(x => x.id === id);
        title = ch?.cleanName || 'Live TV';
        artwork = ch?.image || '';
      }
      return { url: proxy.playURL.live(id), live: true, title, artwork, ext: 'm3u8',
        progress: () => ({ kind: 'live', id, streamId: id, title, artwork, position: 0, duration: 0 }) } as Source;
    })().then(s => live && setSrc(s)).catch(e => live && setProblem({ title: 'Couldn’t open this title', text: String(e?.message || e), retry: true }));
    return () => { live = false; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [kind, params.id, params.series, params.ep, attempt]);

  // Explain a failure: line busy, provider refusal, or a format the browser can't decode.
  const explain = async (httpStatus?: number, decode?: boolean) => {
    const busy = await proxy.lineBusy();
    if (busy?.busy) {
      setProblem({ title: 'Your line is in use', text: `This IPTV line allows ${busy.max} stream${busy.max === 1 ? '' : 's'} at a time, and ${busy.active === 1 ? 'one is' : `${busy.active} are`} in use on another device. Stop playback there, then try again.`, retry: true });
      return;
    }
    if (decode || !httpStatus || httpStatus < 400) {
      if (src && !src.live && playability(src.ext) !== 'yes') {
        setProblem({ title: 'This browser can’t play this file', text: `It's ${src.ext.toUpperCase()}, often with HEVC video or Dolby/DTS audio, which browsers don't decode. Play it in the NucFlix app on your phone or TV. (Browser playback for these files is planned.)` });
      } else {
        setProblem({ title: 'Playback failed', text: 'The stream stopped or couldn’t be decoded by this browser.', retry: true });
      }
      return;
    }
    setProblem({ title: 'The provider refused the stream', text: httpStatus === 401 || httpStatus === 403
      ? `It answered ${httpStatus}. If another device just stopped, wait a few seconds; the provider counts a closed stream for a moment.`
      : `It answered ${httpStatus}.`, retry: true });
  };

  // Play.
  useEffect(() => {
    const v = video.current;
    if (!src || !v) return;
    let hls: Hls | null = null;
    let cancelled = false;
    setProblem(null);
    setNoSound(false);
    (async () => {
      await proxy.ensureSession();
      if (cancelled) return;
      const saved = !src.live && resume ? app.progress.find(p => p.key.endsWith(`:${kind}:${kind === 'episode' ? params.ep : params.id}`)) : undefined;
      const start = saved && saved.position > 5 && (!saved.duration || saved.position < saved.duration - 30) ? saved.position : 0;
      if (src.live && Hls.isSupported()) {
        hls = new Hls({ lowLatencyMode: false, backBufferLength: 30, xhrSetup: x => { x.withCredentials = true; } });
        hls.on(Hls.Events.ERROR, (_e, data) => {
          if (!data.fatal) return;
          if (data.type === Hls.ErrorTypes.NETWORK_ERROR) {
            const code = (data.response && 'code' in data.response) ? Number(data.response.code) : 0;
            hls?.destroy();
            explain(code || 502);
          } else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) {
            hls?.recoverMediaError();
          } else { hls?.destroy(); explain(undefined, true); }
        });
        hls.loadSource(src.url);
        hls.attachMedia(v);
      } else {
        v.src = src.url;
        if (start) v.currentTime = start;
      }
      v.play().catch(() => { /* autoplay blocked: the controls are there */ });
      cloud.saveProgress(src.progress(start, 0), true);
    })();

    const onError = () => {
      if (hls) return;
      const err = v.error;
      // The element doesn't expose the HTTP status: ask the proxy with a HEAD request.
      fetch(src.url, { method: 'HEAD', credentials: 'same-origin' })
        .then(r => explain(r.status, err?.code === MediaError.MEDIA_ERR_DECODE || err?.code === MediaError.MEDIA_ERR_SRC_NOT_SUPPORTED && r.ok))
        .catch(() => explain(502));
    };
    const tick = () => {
      if (!src.live && v.duration && isFinite(v.duration)) cloud.saveProgress(src.progress(v.currentTime, v.duration));
    };
    const onPause = () => { tick(); cloud.flush(); };
    const onEnded = () => { tick(); cloud.flush(); if (src.next) nav(src.next); };
    // Video playing but no audio decoded: AC3 / E-AC3 / DTS tracks, which Chrome skips silently.
    const soundCheck = setTimeout(() => {
      const anyV = v as HTMLVideoElement & { webkitAudioDecodedByteCount?: number; mozHasAudio?: boolean };
      if (!v.paused && v.currentTime > 2 && (anyV.webkitAudioDecodedByteCount === 0 || anyV.mozHasAudio === false)) setNoSound(true);
    }, 8000);
    v.addEventListener('error', onError);
    v.addEventListener('timeupdate', tick);
    v.addEventListener('pause', onPause);
    v.addEventListener('ended', onEnded);
    return () => {
      cancelled = true;
      clearTimeout(soundCheck);
      tick();
      cloud.flush();
      v.removeEventListener('error', onError);
      v.removeEventListener('timeupdate', tick);
      v.removeEventListener('pause', onPause);
      v.removeEventListener('ended', onEnded);
      hls?.destroy();
      v.removeAttribute('src');
      v.load();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [src]);

  // Now / next for live TV.
  useEffect(() => {
    if (kind !== 'live' || !params.id) return;
    let live = true;
    const load = () => proxy.shortEPG(Number(params.id), 3).then(r => {
      const now = Date.now() / 1000;
      const l = (r.epg_listings || []).map(e => ({ t: decodeBase64(e.title), s: Number(e.start_timestamp), e: Number(e.stop_timestamp) }));
      const cur = l.find(x => x.s <= now && x.e > now);
      const nxt = l.find(x => x.s > now);
      const hm = (ts: number) => new Date(ts * 1000).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
      if (live) setEpg({ now: cur ? `${cur.t} · until ${hm(cur.e)}` : undefined, next: nxt ? `${hm(nxt.s)} ${nxt.t}` : undefined });
    }).catch(() => { });
    load();
    const t = setInterval(load, 60000);
    return () => { live = false; clearInterval(t); };
  }, [kind, params.id]);

  const fav = useMemo(() => (kind === 'live' ? app.isFavorite('live', Number(params.id)) : false), [kind, app, params.id]);

  return (
    <div className="player">
      <video ref={video} controls autoPlay playsInline />
      <div className="player-top">
        <button className="back" onClick={() => nav(-1)} aria-label="Back">‹</button>
        <div className="player-title">
          <div className="t">{src?.title}</div>
          {src?.subtitle && <div className="s">{src.subtitle}</div>}
          {epg.now && <div className="s">Now: {epg.now}</div>}
          {epg.next && <div className="s muted">Next: {epg.next}</div>}
        </div>
        {kind === 'live' && src && (
          <button className="btn small" onClick={() => cloud.setFavorite(!fav, { kind: 'live', id: Number(params.id), title: src.title, artwork: src.artwork })}>{fav ? '★ Favourite' : '☆ Favourite'}</button>
        )}
        {src?.next && <Link className="btn small" to={src.next}>Next episode ›</Link>}
      </div>
      {noSound && !problem && (
        <div className="toast">No sound? This file's audio (probably Dolby or DTS) isn't supported by browsers. The NucFlix app plays it with sound.</div>
      )}
      {problem && (
        <div className="problem">
          <h2>{problem.title}</h2>
          <p>{problem.text}</p>
          <div className="row-btns">
            {problem.retry && <button className="btn primary" onClick={() => { setProblem(null); setAttempt(a => a + 1); }}>Try again</button>}
            <button className="btn" onClick={() => nav(-1)}>Back</button>
          </div>
        </div>
      )}
    </div>
  );
}
