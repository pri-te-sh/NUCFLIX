// A public demo IPTV line for app reviewers and trying NucFlix without a subscription.
//
// It answers the Xtream Codes API the apps use (username "demo", password "demo") with a few free test
// streams: live HLS test channels from Apple, Mux and Unified Streaming, and the Blender Foundation's open
// films (CC BY) from the Internet Archive. Nothing is hosted here: playback URLs redirect to those servers.
//
// In an app: Add line → server https://us-central1-<project>.cloudfunctions.net/demoLine, demo / demo.

import { onRequest } from 'firebase-functions/v2/https';

const USER = 'demo';
const PASS = 'demo';

const LIVE = [
    { id: 1, name: 'Unified Streaming Live (test clock)', url: 'https://demo.unified-streaming.com/k8s/live/stable/live.isml/.m3u8' },
    { id: 2, name: 'Apple Test Pattern (bipbop)', url: 'https://devstreaming-cdn.apple.com/videos/streaming/examples/img_bipbop_adv_example_fmp4/master.m3u8' },
    { id: 3, name: 'Big Buck Bunny (Mux test stream)', url: 'https://test-streams.mux.dev/x36xhzz/x36xhzz.m3u8' },
    { id: 4, name: 'Tears of Steel (Unified Streaming)', url: 'https://demo.unified-streaming.com/k8s/features/stable/video/tears-of-steel/tears-of-steel.ism/.m3u8' },
];

const MOVIES = [
    {
        id: 101, name: 'Big Buck Bunny (2008)', year: '2008', mins: 10, rating: '7.2', genre: 'Animation, Comedy',
        director: 'Sacha Goedegebure', url: 'https://archive.org/download/BigBuckBunny_124/Content/big_buck_bunny_720p_surround.mp4',
        poster: 'https://upload.wikimedia.org/wikipedia/commons/c/c5/Big_buck_bunny_poster_big.jpg',
        plot: 'A giant rabbit takes revenge on three bullying rodents. An open movie by the Blender Foundation (CC BY 3.0).',
    },
    {
        id: 102, name: 'Sintel (2010)', year: '2010', mins: 15, rating: '7.4', genre: 'Animation, Fantasy',
        director: 'Colin Levy', url: 'https://archive.org/download/Sintel/sintel-2048-surround.mp4',
        poster: 'https://upload.wikimedia.org/wikipedia/commons/8/8f/Sintel_poster.jpg',
        plot: 'A young woman searches for the baby dragon she raised. An open movie by the Blender Foundation (CC BY 3.0).',
    },
    {
        id: 103, name: 'Tears of Steel (2012)', year: '2012', mins: 12, rating: '6.1', genre: 'Science Fiction',
        director: 'Ian Hubert', url: 'https://archive.org/download/Tears-of-Steel/tears_of_steel_720p.mp4',
        poster: 'https://upload.wikimedia.org/wikipedia/commons/7/70/Tos-poster.png',
        plot: 'Scientists in Amsterdam try to save the world from robots. An open movie by the Blender Foundation (CC BY 3.0).',
    },
    {
        id: 104, name: 'Elephants Dream (2006)', year: '2006', mins: 11, rating: '6.5', genre: 'Animation, Science Fiction',
        director: 'Bassam Kurdali', url: 'https://archive.org/download/ElephantsDream/ed_hd.mp4', poster: '',
        plot: 'Two men explore a vast, strange machine. The first open movie by the Blender Foundation (CC BY 2.5).',
    },
];

const ADDED = '1764547200'; // 2025-12-01

function serverInfo(req) {
    const now = new Date();
    return {
        url: req.get('host') || '', port: '443', https_port: '443', server_protocol: 'https', rtmp_port: '0',
        timezone: 'UTC', timestamp_now: Math.floor(now.getTime() / 1000),
        time_now: now.toISOString().replace('T', ' ').slice(0, 19),
    };
}

function userInfo() {
    return {
        username: USER, password: PASS, message: 'NucFlix demo line: free test streams only.', auth: 1,
        status: 'Active', exp_date: '1893456000', is_trial: '0', active_cons: '0', created_at: ADDED,
        max_connections: '10', allowed_output_formats: ['m3u8', 'ts'],
    };
}

const liveStream = (c, i) => ({
    num: i + 1, name: c.name, stream_type: 'live', stream_id: c.id, stream_icon: '', epg_channel_id: null,
    added: ADDED, category_id: '1', category_ids: [1], custom_sid: '', tv_archive: 0, direct_source: '',
    tv_archive_duration: 0,
});

const vodStream = (m, i) => ({
    num: i + 1, name: m.name, title: m.name, year: m.year, stream_type: 'movie', stream_id: m.id,
    stream_icon: m.poster, rating: m.rating, rating_5based: Number(m.rating) / 2, added: ADDED,
    category_id: '2', category_ids: [2], container_extension: 'mp4', custom_sid: '', direct_source: '',
});

const vodInfo = m => ({
    info: {
        name: m.name, o_name: m.name, cover_big: m.poster, movie_image: m.poster, releasedate: `${m.year}-01-01`,
        duration_secs: m.mins * 60, duration: `00:${String(m.mins).padStart(2, '0')}:00`, plot: m.plot,
        description: m.plot, cast: '', director: m.director, genre: m.genre, rating: m.rating, country: 'Netherlands',
        backdrop_path: [], youtube_trailer: '', tmdb_id: '',
    },
    movie_data: { stream_id: m.id, name: m.name, added: ADDED, category_id: '2', container_extension: 'mp4', custom_sid: '', direct_source: '' },
});

function api(req) {
    const q = req.query;
    if (q.username !== USER || q.password !== PASS) return { user_info: { auth: 0 } };
    switch (q.action || '') {
        case '': return { user_info: userInfo(), server_info: serverInfo(req) };
        case 'get_live_categories': return [{ category_id: '1', category_name: 'Test Channels', parent_id: 0 }];
        case 'get_live_streams': return q.category_id && q.category_id !== '1' ? [] : LIVE.map(liveStream);
        case 'get_vod_categories': return [{ category_id: '2', category_name: 'Open Movies (Blender Foundation)', parent_id: 0 }];
        case 'get_vod_streams': return q.category_id && q.category_id !== '2' ? [] : MOVIES.map(vodStream);
        case 'get_vod_info': {
            const m = MOVIES.find(x => String(x.id) === String(q.vod_id));
            return m ? vodInfo(m) : { info: [], movie_data: [] };
        }
        case 'get_series_categories': return [];
        case 'get_series': return [];
        case 'get_series_info': return { seasons: [], info: {}, episodes: {} };
        case 'get_short_epg': return { epg_listings: [] };
        default: return [];
    }
}

/** /live/demo/demo/1.m3u8, /demo/demo/1.m3u8 (legacy HLS) or /movie/demo/demo/101.mp4 → the real stream. */
function streamTarget(path) {
    const m = path.match(/^\/(?:(live|movie)\/)?([^/]+)\/([^/]+)\/(\d+)\.[a-z0-9]+$/i);
    if (!m || m[2] !== USER || m[3] !== PASS) return null;
    const id = Number(m[4]);
    const list = m[1] === 'movie' ? MOVIES : LIVE;
    return list.find(x => x.id === id)?.url || null;
}

export const demoLine = onRequest(
    { region: 'us-central1', memory: '128MiB', timeoutSeconds: 10, maxInstances: 3, invoker: 'public' },
    (req, res) => {
        res.set('Cache-Control', 'no-store');
        if (req.method !== 'GET' && req.method !== 'HEAD') return res.status(405).send('GET only');
        const path = req.path.replace(/\/+$/, '') || '/';
        if (path === '/player_api.php' || path === '/') return res.json(api(req));
        const target = streamTarget(path);
        if (target) return res.redirect(302, target);
        return res.status(404).send('Not found');
    },
);
