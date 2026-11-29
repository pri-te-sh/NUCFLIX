package main

// NucFlix Web: the browser app served at /app/, and the routes it uses.
//
// The browser signs in to NucFlix (Firebase) like the other apps, reads its
// household's IPTV line, and hands that login to POST /api/session once, in a
// JSON body. The proxy checks it (logins file, then the provider), keeps it in
// memory for the session, and sets an HttpOnly cookie. From then on:
//
//   /api/...           catalogue JSON, with the login added here and scrubbed out
//   /play/<kind>/<id>  movie, episode or live stream, login added here
//   /_e/<sealed>/name  every URL the proxy writes into a playlist for the
//                      browser: encrypted, bound to the session, expiring
//
// so the login never appears in a browser URL, playlist or storage. The raw
// Xtream paths used by the apps are not affected.

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:webui
var webuiFS embed.FS

const (
	sessionCookie = "nf_s"
	sessionIdle   = 30 * 24 * time.Hour // a session not used for this long is dropped
	sessionMax    = 2000                // sessions kept in memory
	sealTTL       = 12 * time.Hour      // lifetime of /_e/ links
	apiCacheMax   = 48                  // cached catalogue responses
)

// Catalogue cache lifetimes per player_api action.
var apiTTL = map[string]time.Duration{
	"get_vod_categories":    15 * time.Minute,
	"get_series_categories": 15 * time.Minute,
	"get_live_categories":   15 * time.Minute,
	"get_vod_streams":       15 * time.Minute,
	"get_series":            15 * time.Minute,
	"get_live_streams":      15 * time.Minute,
	"get_vod_info":          time.Hour,
	"get_series_info":       time.Hour,
	"get_short_epg":         5 * time.Minute,
}

type session struct {
	id         string
	user, pass string
	created    time.Time
	seen       time.Time
}

type cacheEntry struct {
	body    []byte // scrubbed JSON
	gz      []byte // gzipped body
	etag    string
	expires time.Time
	used    time.Time
}

type inflight struct {
	done chan struct{}
	ent  *cacheEntry
	code int
	err  error
}

type Web struct {
	p      *Proxy
	static fs.FS
	aead   cipher.AEAD
	macKey []byte
	now    func() time.Time

	httpsBase string // "https://name[:port]" when HTTPS is on: plain-HTTP visits to the app move there

	mu       sync.Mutex
	sessions map[string]*session
	cache    map[string]*cacheEntry
	pending  map[string]*inflight
}

func NewWeb(p *Proxy, dir string) (*Web, error) {
	var static fs.FS
	if dir != "" {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("-web-dir %q is not a folder", dir)
		}
		static = os.DirFS(dir)
	} else {
		sub, err := fs.Sub(webuiFS, "webui")
		if err != nil {
			return nil, err
		}
		static = sub
	}
	key := make([]byte, 64)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key[:32])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Web{p: p, static: static, aead: aead, macKey: key[32:], now: time.Now,
		sessions: map[string]*session{}, cache: map[string]*cacheEntry{}, pending: map[string]*inflight{}}, nil
}

var playPath = regexp.MustCompile(`^/play/(movie|series|live)/([0-9]{1,12})\.([A-Za-z0-9]{1,5})$`)

// isWebPath reports whether a request belongs to the web app rather than the
// raw Xtream passthrough.
func isWebPath(escPath string) bool {
	return escPath == "/" || escPath == "/app" || strings.HasPrefix(escPath, "/app/") ||
		strings.HasPrefix(escPath, "/api/") || strings.HasPrefix(escPath, "/_e/") || playPath.MatchString(escPath)
}

func (wb *Web) serve(w http.ResponseWriter, r *http.Request, ip netip.Addr, ipAllowed bool, escPath string) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	if wb.httpsBase != "" && r.TLS == nil && (escPath == "/" || escPath == "/app" || strings.HasPrefix(escPath, "/app/")) &&
		strings.EqualFold(hostOnly(r.Host), hostOnly(strings.TrimPrefix(wb.httpsBase, "https://"))) {
		http.Redirect(w, r, wb.httpsBase+r.URL.RequestURI(), http.StatusMovedPermanently)
		return
	}
	switch {
	case escPath == "/" || escPath == "/app":
		http.Redirect(w, r, "/app/", http.StatusFound)
	case strings.HasPrefix(escPath, "/app/"):
		wb.serveStatic(w, r, strings.TrimPrefix(escPath, "/app/"))
	case escPath == "/api/session":
		if r.Method == http.MethodPost {
			wb.login(w, r, ip, ipAllowed)
			return
		}
		s := wb.sessionFrom(r)
		writeJSON(w, r, map[string]any{"signedIn": s != nil})
	case escPath == "/api/logout":
		if !wb.checkPost(w, r) {
			return
		}
		if c, err := r.Cookie(sessionCookie); err == nil {
			wb.mu.Lock()
			delete(wb.sessions, c.Value)
			wb.mu.Unlock()
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		writeJSON(w, r, map[string]any{"ok": true})
	default:
		s := wb.sessionFrom(r)
		if s == nil {
			h.Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":"signin"}`)
			return
		}
		switch {
		case strings.HasPrefix(escPath, "/api/"):
			wb.api(w, r, s, strings.TrimPrefix(escPath, "/api/"))
		case strings.HasPrefix(escPath, "/_e/"):
			wb.sealed(w, r, ip, s, strings.TrimPrefix(escPath, "/_e/"))
		default:
			wb.play(w, r, ip, s, escPath)
		}
	}
}

// ---------------------------------------------------------------- static files

func (wb *Web) serveStatic(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, _ = url.PathUnescape(name)
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "" {
		name = "index.html"
	}
	data, err := fs.ReadFile(wb.static, name)
	if err != nil && path.Ext(name) == "" {
		name = "index.html" // a client-side route
		data, err = fs.ReadFile(wb.static, name)
	}
	if err != nil {
		if name == "index.html" {
			http.Error(w, "The NucFlix web app is not built into this copy of iptv-proxy.", http.StatusNotFound)
			return
		}
		http.NotFound(w, r)
		return
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	w.Header().Set("Content-Type", ct)
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // file names carry a content hash
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if name == "index.html" {
		w.Header().Set("X-Frame-Options", "DENY")
	}
	if isText(ct) {
		writeBody(w, r, http.StatusOK, data)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		return
	}
	w.Write(data)
}

// ---------------------------------------------------------------- sessions

// checkPost accepts only POSTs with a JSON body type, which a cross-site form cannot send.
func (wb *Web) checkPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

func (wb *Web) login(w http.ResponseWriter, r *http.Request, ip netip.Addr, ipAllowed bool) {
	if !wb.checkPost(w, r) {
		return
	}
	a := wb.p.auth
	if a != nil && a.Banned(ip) {
		http.Error(w, "too many failed logins; try again later", http.StatusTooManyRequests)
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil ||
		body.Username == "" || body.Password == "" {
		http.Error(w, "expected {username, password}", http.StatusBadRequest)
		return
	}
	fail := func(status int, msg string) {
		if a != nil {
			locked := a.Fail(ip)
			wb.p.logger.Printf("WEB-LOGIN-FAIL %s (%s)%s", ip, msg,
				map[bool]string{true: " -> locked for " + banTime.String(), false: ""}[locked])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
	switch {
	case a != nil:
		if !a.Valid(body.Username, body.Password) {
			fail(http.StatusUnauthorized, "This IPTV line is not allowed on the home proxy.")
			return
		}
	case !ipAllowed:
		// Without a logins file there is nothing to check a login against.
		http.Error(w, "web sign-in needs a logins file on the proxy", http.StatusForbidden)
		return
	}
	s := &session{user: body.Username, pass: body.Password}
	acct, code, err := wb.account(r, s)
	if err != nil {
		http.Error(w, "provider unreachable: "+shortErr(err), http.StatusBadGateway)
		return
	}
	if code != http.StatusOK || acct["auth"] != json.Number("1") {
		fail(http.StatusUnauthorized, "The provider rejected this IPTV login.")
		return
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	now := wb.now()
	s.id, s.created, s.seen = base64.RawURLEncoding.EncodeToString(id), now, now
	wb.mu.Lock()
	wb.pruneSessions(now)
	wb.sessions[s.id] = s
	wb.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: s.id, Path: "/", MaxAge: int(sessionIdle / time.Second),
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
	wb.p.logger.Printf("WEB-LOGIN %s ok", ip)
	writeJSON(w, r, map[string]any{"signedIn": true, "account": acct})
}

// pruneSessions drops idle sessions, and the oldest ones beyond sessionMax. wb.mu must be held.
func (wb *Web) pruneSessions(now time.Time) {
	for id, s := range wb.sessions {
		if now.Sub(s.seen) > sessionIdle {
			delete(wb.sessions, id)
		}
	}
	for len(wb.sessions) >= sessionMax {
		var oldest *session
		for _, s := range wb.sessions {
			if oldest == nil || s.seen.Before(oldest.seen) {
				oldest = s
			}
		}
		delete(wb.sessions, oldest.id)
	}
}

func (wb *Web) sessionFrom(r *http.Request) *session {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	now := wb.now()
	wb.mu.Lock()
	defer wb.mu.Unlock()
	s := wb.sessions[c.Value]
	if s == nil || now.Sub(s.seen) > sessionIdle {
		return nil
	}
	s.seen = now
	return s
}

// ---------------------------------------------------------------- sealed links

func (wb *Web) seal(sid, target string) string {
	nonce := make([]byte, wb.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	plain := sid + "\n" + strconv.FormatInt(wb.now().Add(sealTTL).Unix(), 10) + "\n" + target
	return base64.RawURLEncoding.EncodeToString(wb.aead.Seal(nonce, nonce, []byte(plain), nil))
}

func (wb *Web) unseal(sid, tok string) (*url.URL, error) {
	raw, err := base64.RawURLEncoding.DecodeString(tok)
	ns := wb.aead.NonceSize()
	if err != nil || len(raw) < ns {
		return nil, errors.New("bad link")
	}
	plain, err := wb.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return nil, errors.New("bad link")
	}
	parts := strings.SplitN(string(plain), "\n", 3)
	if len(parts) != 3 || !subtleEq(parts[0], sid) {
		return nil, errors.New("link belongs to another session")
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || wb.now().Unix() > exp {
		return nil, errors.New("link expired")
	}
	return url.Parse(parts[2])
}

func subtleEq(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

// sealLink is the linkFunc for responses to the browser.
func (wb *Web) sealLink(s *session) linkFunc {
	return func(ref *url.URL, raw string) string {
		u, err := ref.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return raw
		}
		name := path.Base(u.Path)
		if name == "/" || name == "." || name == "" {
			name = "x"
		}
		return "/_e/" + wb.seal(s.id, u.String()) + "/" + url.PathEscape(name)
	}
}

// assetLink signs a provider image URL. It needs no session binding (catalogue
// responses are cached per line), but fetching it still needs a session.
func (wb *Web) assetLink(target string) string {
	enc := base64.RawURLEncoding.EncodeToString([]byte(target))
	return "/api/asset/" + enc + "." + wb.mac(enc) + "/" + url.PathEscape(path.Base(target))
}

func (wb *Web) mac(s string) string {
	m := hmac.New(sha256.New, wb.macKey)
	io.WriteString(m, s)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:16])
}

// ---------------------------------------------------------------- playback

func (wb *Web) play(w http.ResponseWriter, r *http.Request, ip netip.Addr, s *session, escPath string) {
	m := playPath.FindStringSubmatch(escPath)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	kind, id, ext := m[1], m[2], strings.ToLower(m[3])
	target, err := url.Parse(wb.p.upstream.String() + "/" + kind + "/" + url.PathEscape(s.user) + "/" +
		url.PathEscape(s.pass) + "/" + id + "." + ext)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	wb.forward(w, r, ip, s, target, kind, escPath)
}

func (wb *Web) sealed(w http.ResponseWriter, r *http.Request, ip netip.Addr, s *session, rest string) {
	target, err := wb.unseal(s.id, firstSegment(rest))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	wb.forward(w, r, ip, s, target, "segment", "/_e/["+target.Host+"]")
}

// forward fetches target for the browser: redirects followed, Range passed
// through, playlists rewritten to sealed links, no cookies either way.
func (wb *Web) forward(w http.ResponseWriter, r *http.Request, ip netip.Addr, s *session, target *url.URL, kind, label string) {
	p := wb.p
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	start := time.Now()
	f := p.stats.begin(ip, r.Method, label, kind, "web", target.String())
	defer p.stats.end(f)
	w = &meterWriter{ResponseWriter: w, f: f, s: p.stats}

	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), nil)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	copyRequestHeaders(req.Header, r.Header)
	for _, k := range []string{"Cookie", "Origin", "Referer", "Authorization"} {
		req.Header.Del(k)
	}
	for k := range req.Header {
		if strings.HasPrefix(k, "Sec-") {
			req.Header.Del(k)
		}
	}
	t0 := time.Now()
	resp, err := p.client.Do(req)
	f.ttfb.Store(int64(time.Since(t0)))
	if err != nil {
		if r.Context().Err() == nil {
			p.logger.Printf("ERR  %s %s %s: %s", ip, r.Method, label, shortErr(err))
			f.setErr("provider unreachable: " + shortErr(err))
			http.Error(w, "upstream error", http.StatusBadGateway)
		} else {
			f.setErr(errPlayerClosed)
		}
		return
	}
	defer resp.Body.Close()
	resp.Body = &meterReader{rc: resp.Body, f: f, s: p.stats}
	resp.Header.Del("Set-Cookie")
	final := resp.Request.URL
	if final.Host != target.Host {
		f.setVia(final.Host)
	}
	if kind == "image" {
		w.Header().Set("Cache-Control", "private, max-age=86400")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	n, werr := p.writeResponseWith(w, r, resp, final, "", wb.sealLink(s))
	status := ""
	if werr != nil && r.Context().Err() != nil {
		status = " (client closed)"
		f.setErr(errPlayerClosed)
	} else if werr != nil {
		status = " (" + shortErr(werr) + ")"
		f.setErr("stream broke: " + shortErr(werr))
	}
	p.logger.Printf("%s %s %s [web] -> %d %s in %s%s", ip, r.Method, label, resp.StatusCode, humanBytes(n),
		time.Since(start).Round(time.Millisecond), status)
}

// ---------------------------------------------------------------- catalogue API

var numericID = regexp.MustCompile(`^[0-9]{1,12}$`)

func (wb *Web) api(w http.ResponseWriter, r *http.Request, s *session, route string) {
	if strings.HasPrefix(route, "asset/") {
		wb.asset(w, r, s, strings.TrimPrefix(route, "asset/"))
		return
	}
	if route == "img" {
		// Artwork saved in synced documents by the other apps: provider-hosted images only (they are
		// region-blocked from India); the browser loads other hosts itself.
		u, err := url.Parse(r.URL.Query().Get("u"))
		if err != nil || !sameOrigin(u, wb.p.upstream) || hasSecret(u.String(), s) {
			http.Error(w, "only provider images", http.StatusForbidden)
			return
		}
		wb.forward(w, r, clientIP(r), s, u, "image", "/api/img/["+path.Base(u.Path)+"]")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	params := url.Values{}
	seg := strings.Split(route, "/")
	typeAction := func(prefix, suffix string) bool {
		t := q.Get("type")
		switch t {
		case "vod", "live":
			params.Set("action", prefix+t+suffix)
		case "series":
			if suffix == "_streams" {
				params.Set("action", "get_series")
			} else {
				params.Set("action", "get_series"+suffix)
			}
		default:
			http.Error(w, "type must be vod, live or series", http.StatusBadRequest)
			return false
		}
		return true
	}
	switch {
	case route == "account":
		acct, code, err := wb.account(r, s)
		if err != nil {
			http.Error(w, "provider unreachable: "+shortErr(err), http.StatusBadGateway)
			return
		}
		if code != http.StatusOK {
			http.Error(w, "provider error", code)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, r, acct)
		return
	case route == "categories":
		if !typeAction("get_", "_categories") {
			return
		}
	case route == "streams":
		if !typeAction("get_", "_streams") {
			return
		}
		if c := q.Get("category"); c != "" {
			if !numericID.MatchString(c) {
				http.Error(w, "bad category", http.StatusBadRequest)
				return
			}
			params.Set("category_id", c)
		}
	case len(seg) == 2 && seg[0] == "vod" && numericID.MatchString(seg[1]):
		params.Set("action", "get_vod_info")
		params.Set("vod_id", seg[1])
	case len(seg) == 2 && seg[0] == "series" && numericID.MatchString(seg[1]):
		params.Set("action", "get_series_info")
		params.Set("series_id", seg[1])
	case len(seg) == 2 && seg[0] == "epg" && numericID.MatchString(seg[1]):
		params.Set("action", "get_short_epg")
		params.Set("stream_id", seg[1])
		if l := q.Get("limit"); l != "" {
			if n, err := strconv.Atoi(l); err != nil || n < 1 || n > 50 {
				http.Error(w, "bad limit", http.StatusBadRequest)
				return
			}
			params.Set("limit", l)
		}
	default:
		http.NotFound(w, r)
		return
	}

	ent, code, err := wb.cached(r, s, params)
	if err != nil {
		http.Error(w, "provider unreachable: "+shortErr(err), http.StatusBadGateway)
		return
	}
	if code != http.StatusOK {
		http.Error(w, "provider error", code)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", ent.etag)
	h.Add("Vary", "Accept-Encoding")
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == ent.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	data := ent.body
	if acceptsGzip(r) && len(ent.gz) > 0 {
		data = ent.gz
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(data)
	}
}

// cached returns a scrubbed player_api response, from the cache when fresh.
// Concurrent requests for the same response share one provider call.
func (wb *Web) cached(r *http.Request, s *session, params url.Values) (*cacheEntry, int, error) {
	key := s.user + "\x00" + s.pass + "\x00" + params.Encode()
	now := wb.now()
	wb.mu.Lock()
	if e := wb.cache[key]; e != nil && now.Before(e.expires) {
		e.used = now
		wb.mu.Unlock()
		return e, http.StatusOK, nil
	}
	if c := wb.pending[key]; c != nil {
		wb.mu.Unlock()
		select {
		case <-c.done:
			return c.ent, c.code, c.err
		case <-r.Context().Done():
			return nil, 0, r.Context().Err()
		}
	}
	c := &inflight{done: make(chan struct{})}
	wb.pending[key] = c
	wb.mu.Unlock()

	c.ent, c.code, c.err = wb.fetchAPI(s, params, r.UserAgent())
	wb.mu.Lock()
	delete(wb.pending, key)
	if c.err == nil && c.code == http.StatusOK {
		c.ent.expires = now.Add(apiTTL[params.Get("action")])
		c.ent.used = now
		wb.cache[key] = c.ent
		for len(wb.cache) > apiCacheMax {
			var oldK string
			var old *cacheEntry
			for k, e := range wb.cache {
				if old == nil || e.used.Before(old.used) {
					oldK, old = k, e
				}
			}
			delete(wb.cache, oldK)
		}
	}
	wb.mu.Unlock()
	close(c.done)
	return c.ent, c.code, c.err
}

func (wb *Web) fetchAPI(s *session, params url.Values, ua string) (*cacheEntry, int, error) {
	data, code, err := wb.playerAPI(s, params, ua)
	if err != nil || code != http.StatusOK {
		return nil, code, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, 0, errors.New("provider sent invalid JSON")
	}
	out, err := json.Marshal(wb.scrub(v, s))
	if err != nil {
		return nil, 0, err
	}
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
	zw.Write(out)
	zw.Close()
	sum := sha256.Sum256(out)
	return &cacheEntry{body: out, gz: gz.Bytes(), etag: `"` + hex.EncodeToString(sum[:12]) + `"`}, http.StatusOK, nil
}

// playerAPI calls the provider's player_api.php with the session's login.
func (wb *Web) playerAPI(s *session, params url.Values, ua string) ([]byte, int, error) {
	q := url.Values{"username": {s.user}, "password": {s.pass}}
	for k, v := range params {
		q[k] = v
	}
	req, err := http.NewRequest(http.MethodGet, wb.p.upstream.String()+"/player_api.php?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, err
	}
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := wb.p.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRewriteBody))
	if err != nil {
		return nil, 0, err
	}
	return data, resp.StatusCode, nil
}

// account returns the parts of the provider's login response the web app needs.
func (wb *Web) account(r *http.Request, s *session) (map[string]any, int, error) {
	data, code, err := wb.playerAPI(s, url.Values{}, r.UserAgent())
	if err != nil || code != http.StatusOK {
		return nil, code, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var m struct {
		UserInfo map[string]any `json:"user_info"`
	}
	if err := dec.Decode(&m); err != nil || m.UserInfo == nil {
		return map[string]any{"auth": json.Number("0")}, http.StatusOK, nil
	}
	out := map[string]any{}
	for _, k := range []string{"auth", "status", "exp_date", "is_trial", "active_cons", "max_connections", "created_at"} {
		if v, ok := m.UserInfo[k]; ok {
			out[k] = v
		}
	}
	// Some panels send auth as a number, some as a string.
	if a, ok := out["auth"].(string); ok {
		out["auth"] = json.Number(a)
	}
	return out, http.StatusOK, nil
}

// scrub removes anything carrying the login from a catalogue response and
// points provider-hosted images at signed /api/asset links.
func (wb *Web) scrub(v any, s *session) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if k == "direct_source" {
				delete(t, k)
				continue
			}
			t[k] = wb.scrub(val, s)
		}
		return t
	case []any:
		for i := range t {
			t[i] = wb.scrub(t[i], s)
		}
		return t
	case string:
		if hasSecret(t, s) {
			return ""
		}
		if strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://") {
			if u, err := url.Parse(t); err == nil && sameOrigin(u, wb.p.upstream) {
				return wb.assetLink(t)
			}
		}
		return t
	}
	return v
}

func hasSecret(v string, s *session) bool {
	if !strings.Contains(v, s.user) && !strings.Contains(v, url.PathEscape(s.user)) {
		return false
	}
	return strings.Contains(v, s.pass) || strings.Contains(v, url.PathEscape(s.pass)) ||
		strings.Contains(v, url.QueryEscape(s.pass))
}

func (wb *Web) asset(w http.ResponseWriter, r *http.Request, s *session, rest string) {
	tok := firstSegment(rest)
	enc, sig, ok := strings.Cut(tok, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(wb.mac(enc))) {
		http.Error(w, "bad link", http.StatusForbidden)
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		http.Error(w, "bad link", http.StatusForbidden)
		return
	}
	u, err := url.Parse(string(raw))
	if err != nil || !sameOrigin(u, wb.p.upstream) {
		http.Error(w, "bad link", http.StatusForbidden)
		return
	}
	ip := clientIP(r)
	wb.forward(w, r, ip, s, u, "image", "/api/asset/["+path.Base(u.Path)+"]")
}
