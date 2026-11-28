// Xtream catalogue items, cleaned up the same way as the Fire TV app (NucFlixFireTV/web/xtream.js), plus the
// adult and kids filters (NucFlixFireTV/web/app.js applyCatalogFilter).
import type { CategoryTag } from './cloud';

export type Kind = 'movie' | 'series' | 'live';
export const apiType = (k: Kind) => (k === 'movie' ? 'vod' : k);

export interface Category { id: string; name: string; cleanName: string }
export interface Item {
  kind: Kind; id: number; name: string; cleanName: string; badges: string[]; image: string; categoryId: string;
  ext: string; rating: string; added: number; isAdult: boolean; isDivider: boolean; genre: string; plot: string
}

const tagRemovals: [RegExp, string][] = [
  [/⁴ᴷ/g, ''], [/³⁸⁴⁰ᴾ/g, ''], [/ᴰᵒˡᵇʸ/g, ''],
  [/ⱽᶦˢᶦᵒⁿ/g, ''], [/ᴿᴬᵂ/g, ''], [/ᴴᴰ/g, ''], [/◉/g, '']
];
const fmtCache = new Map<string, { clean: string; badges: string[]; divider: boolean }>();

function stripTags(s: string) {
  for (const [re, r] of tagRemovals) s = s.replace(re, r);
  return s.replace(/\s{2,}/g, ' ').trim();
}

export function formatTitle(raw: unknown) {
  const input = String(raw ?? '').trim();
  if (!input) return { clean: 'Untitled', badges: [], divider: false };
  const hit = fmtCache.get(input);
  if (hit) return hit;
  if (fmtCache.size > 60000) fmtCache.clear();
  let text = input;
  if ((text.match(/[#*=]/g) || []).length >= 4 || text.startsWith('###') || text.endsWith('###')) {
    const res = { clean: stripTags(text.replace(/[#*=]/g, '')) || 'Featured', badges: [], divider: true };
    fmtCache.set(input, res);
    return res;
  }
  const badges: string[] = [];
  const up = text.toUpperCase();
  if (text.includes('⁴ᴷ') || up.includes('4K') || up.includes('UHD') || text.includes('³⁸⁴⁰')) badges.push('4K');
  if (text.includes('ᴰᵒˡᵇʸ') || up.includes('DOLBY')) badges.push('DOLBY');
  if ((text.includes('ᴴᴰ') || up.endsWith(' HD') || up.includes(' HD ') || up.includes('FHD')) && !badges.includes('4K')) badges.push('HD');
  if (up.includes('HEVC')) badges.push('HEVC');
  text = stripTags(text);
  for (const sep of [' | ', '| ', ' - ', ': ']) {
    const i = text.indexOf(sep);
    if (i > 0) {
      const cand = text.slice(0, i).trim();
      if (cand.length >= 2 && cand.length <= 12) { text = text.slice(i + sep.length).trim(); break; }
    }
  }
  if (text.endsWith(')')) text = text.replace(/(\s*\([A-Za-z0-9\-\s]{2,14}\))+$/, '').trim();
  while (text && '|-/•◉ '.includes(text[text.length - 1])) text = text.slice(0, -1);
  const res = { clean: text || input, badges, divider: false };
  fmtCache.set(input, res);
  return res;
}

type Raw = Record<string, unknown>;
const str = (v: unknown) => (v == null ? '' : String(v));

function rating(m: Raw) {
  let r = str(m.rating).trim();
  if (!r || r === '0' || r === '0.0') {
    const r5 = Number(m.rating_5based ?? 0);
    r = r5 > 0 ? (r5 * 2).toFixed(1) : '';
  }
  return r;
}

export function toCategory(c: Raw): Category {
  const name = str(c.category_name || 'Category');
  return { id: str(c.category_id), name, cleanName: formatTitle(name).clean };
}

export function toItem(kind: Kind, m: Raw): Item {
  const f = formatTitle(m.name);
  const backdrop = Array.isArray(m.backdrop_path) ? str(m.backdrop_path[0]) : str(m.backdrop_path);
  return {
    kind,
    id: Number(kind === 'series' ? m.series_id : m.stream_id) || 0,
    name: str(m.name),
    cleanName: f.clean,
    badges: f.badges,
    image: kind === 'series' ? str(m.cover) || backdrop : str(m.stream_icon),
    categoryId: str(m.category_id),
    ext: str(m.container_extension) || (kind === 'live' ? 'm3u8' : 'mp4'),
    rating: kind === 'live' ? '' : rating(m),
    added: Number(m.added ?? m.last_modified ?? 0) || 0,
    isAdult: str(m.is_adult) === '1',
    isDivider: f.divider,
    genre: str(m.genre),
    plot: str(m.plot)
  };
}

// ---------------------------------------------------------------- adult + kids filters (as on the Fire TV)

const ADULT_RE = /\b(adult|xxx|18\+|porn|erotic|for adults)\b/i;
const KIDS_BLOCK_CAT_RE = /\b(adults?|xxx|porn|erotic|nsfw|uncensored|nude|sexy|horror|terror|slasher|gore|thriller|crime|war|mature|after dark|late night|ppv|ufc|wwe|mma|boxing)\b|18\s?\+/i;
const KIDS_ALLOW_CAT_RE = /\b(kids?|children'?s?|cartoons?|junior|jr|toddlers?|pre-?school|bab(y|ies)|nursery|family|nickelodeon|nick|cbeebies|boomerang|pogo)\b/i;
const KIDS_BAD_GENRES = ['adult', 'horror', 'thriller', 'crime'];
const KIDS_BLOCK_TITLE_RE = /\b(xxx|porn|erotic|nsfw|uncensored|nude|sexy|horror|slasher|gore)\b|18\s?\+/i;
const KIDS_BLOCK_GENRE_RE = /\b(horror|thriller|crime|war|erotic|adult)\b/i;

export interface FilterCtx {
  kids: boolean;
  showAdult: boolean;
  tags: Record<string, CategoryTag>; // 'live:12' -> tag
  kidsScores: Record<string, number> | null; // 'movie:12' -> 0..1; null while loading
}

const tagKind = (k: Kind) => (k === 'movie' ? 'movie' : k);

export function categoryVisible(kind: Kind, c: Category, ctx: FilterCtx): boolean {
  const tag = ctx.tags[`${tagKind(kind)}:${c.id}`];
  if (!ctx.showAdult && (ADULT_RE.test(c.name) || (tag && ((tag.adult ?? 0) > 0.7 || tag.genre === 'adult')))) return false;
  if (!ctx.kids) return true;
  if (KIDS_BLOCK_CAT_RE.test(c.name) || ADULT_RE.test(c.name)) return false;
  if (tag && ((tag.adult ?? 0) > 0.3 || KIDS_BAD_GENRES.includes(tag.genre || ''))) return false;
  return KIDS_ALLOW_CAT_RE.test(c.name) || (!!tag && (tag.kids ?? 0) >= 0.6);
}

export function itemVisible(x: Item, ctx: FilterCtx): boolean {
  if (x.isDivider) return false;
  if (!ctx.kids) return ctx.showAdult || !x.isAdult;
  if (x.isAdult || KIDS_BLOCK_TITLE_RE.test(x.name) || ADULT_RE.test(x.name) || (x.genre && KIDS_BLOCK_GENRE_RE.test(x.genre))) return false;
  if (x.kind === 'live') return true;
  const s = ctx.kidsScores?.[`${x.kind}:${x.id}`];
  return s != null && s >= 0.6;
}

// ---------------------------------------------------------------- formats a browser can play

export type Playability = 'yes' | 'maybe' | 'no';

/** Rough guess from the file extension; the player still falls back if the browser can't decode it. */
export function playability(ext: string): Playability {
  const e = ext.toLowerCase();
  if (['mp4', 'm4v', 'mov', 'm3u8', 'webm'].includes(e)) return 'yes';
  if (e === 'mkv') return 'maybe';
  return 'no';
}

export function decodeBase64(raw: unknown): string {
  const t = String(raw ?? '').trim();
  if (!t || t.includes(' ') || t.length < 4) return t;
  try {
    const bin = atob(t);
    const bytes = Uint8Array.from(bin, c => c.charCodeAt(0));
    return new TextDecoder('utf-8', { fatal: true }).decode(bytes) || t;
  } catch { return t; }
}

export function normalizeSearch(s: string) {
  return s.toLowerCase().normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/['’]/g, '').replace(/[^a-z0-9]+/g, ' ').trim();
}
