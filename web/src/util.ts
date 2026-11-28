import { sha256 } from '@noble/hashes/sha256';
import { bytesToHex, utf8ToBytes } from '@noble/hashes/utils';
import qrcode from 'qrcode-generator';

/**
 * Profile PIN hash, identical to the Fire TV and phone apps. Uses a JS SHA-256 because crypto.subtle only
 * exists on secure origins and the home proxy serves the app over plain http.
 */
export const pinHash = (profileId: string, pin: string) => bytesToHex(sha256(utf8ToBytes(`nucflix-pin:${profileId}:${pin}`)));

/** A QR code as an SVG string, with the standard quiet zone. */
export function qrSVG(text: string, size = 220): string {
  const q = qrcode(0, 'M');
  q.addData(text);
  q.make();
  const n = q.getModuleCount(), quiet = 4, total = n + quiet * 2;
  let path = '';
  for (let r = 0; r < n; r++) for (let c = 0; c < n; c++) if (q.isDark(r, c)) path += `M${c + quiet},${r + quiet}h1v1h-1z`;
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${total} ${total}" width="${size}" height="${size}" shape-rendering="crispEdges"><rect width="${total}" height="${total}" fill="#fff"/><path d="${path}" fill="#000"/></svg>`;
}

/** "Chrome on Mac" and the like, shown on the phone while approving and next to progress saved here. */
export function browserName(): string {
  const ua = navigator.userAgent;
  const browser = /Edg\//.test(ua) ? 'Edge' : /OPR\//.test(ua) ? 'Opera' : /Firefox\//.test(ua) ? 'Firefox'
    : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'Browser';
  const os = /iPhone|iPad|iPod/.test(ua) ? 'iOS' : /Android/.test(ua) ? 'Android' : /Mac OS X/.test(ua) ? 'Mac'
    : /Windows/.test(ua) ? 'Windows' : /CrOS/.test(ua) ? 'Chromebook' : /Linux/.test(ua) ? 'Linux' : '';
  return os ? `${browser} on ${os}` : browser;
}

export function formatDuration(sec: number): string {
  if (!isFinite(sec) || sec <= 0) return '';
  const h = Math.floor(sec / 3600), m = Math.round((sec % 3600) / 60);
  return h ? `${h}h ${m}m` : `${m}m`;
}

/** Profile avatar colours, by name, as in the other apps. */
export const AVATAR_COLORS: Record<string, string> = {
  red: '#E50914', blue: '#1F80E0', green: '#299E5C', yellow: '#F2B81A',
  purple: '#7A47D9', orange: '#F5731A', teal: '#1A999E', pink: '#ED4D94'
};
export const avatarColor = (name?: string) => AVATAR_COLORS[name || ''] || AVATAR_COLORS.red;

/**
 * The original URL of a catalogue image. The proxy hands out provider-hosted images as /api/asset/<b64>.<sig>/…
 * links that only it understands; synced documents (progress, My List) must keep the original URL so the other
 * apps can show the artwork too.
 */
export function portableImage(src?: string): string | undefined {
  const m = src && /^\/api\/asset\/([A-Za-z0-9_-]+)\./.exec(src);
  if (!m) return src;
  try { return atob(m[1].replace(/-/g, '+').replace(/_/g, '/')); } catch { return undefined; }
}
