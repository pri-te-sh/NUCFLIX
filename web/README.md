# NucFlix Web

The NucFlix browser app. It's served by the home proxy (`server/iptv-proxy`) at `/app/`, so pages, catalogue and
video share one origin over plain http.

- **Stack:** Vite + React + TypeScript. Plus hls.js (live TV), the Firebase JS SDK (same household documents as
  the other apps) and qrcode-generator.
- **Sign-in** (`src/cloud.ts`):
  - pair the browser with a code approved on the phone (anonymous user + `pairing/{code}`, like a Fire TV)
  - the `deviceSignIn` code flow
  - email and password
- **Proxy session** (`src/proxy.ts`):
  - The line's login goes to `POST /api/session` once.
  - Afterwards only the HttpOnly cookie is used.
  - On a 401 (proxy restarted) the login is sent again automatically.
- **Filters** (`src/catalog.ts`): adult and kids rules ported from the Fire TV app.
- **PIN hash:** pure-JS SHA-256 (`src/util.ts`), because `crypto.subtle` doesn't exist on plain-http origins.

## Develop

```bash
npm install
NUCFLIX_PROXY=http://127.0.0.1:47081 npm run dev   # Vite forwards /api, /play, /_e to a local iptv-proxy
```

Run a local proxy against the US proxy (this Mac's IP must be allowed there), or against a fake provider:

```bash
go run ../server/iptv-proxy -listen :47081 -upstream http://<home-ip>:47080 -logins logins.txt
```

`VITE_EMULATORS=9099,8181,5001` at build or dev time points Firebase at the local emulators
(auth, firestore, functions).

## Build

`npm run build` writes `dist/`. `server/iptv-proxy/build.sh` copies it into the proxy's `webui/` and builds the
Windows exes.
