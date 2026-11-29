// iptv-proxy is a small reverse proxy for one Xtream-Codes IPTV provider.
//
// It runs on a machine at the US home. Players in India connect to it over
// plain TCP, and it fetches from the provider using the home's residential IP.
// It follows the provider's redirects itself (so the player never contacts a
// stream server directly from India), supports seeking (Range), rewrites HLS
// playlists and M3U lists so every URL points back at the proxy, and rewrites
// the player_api.php login response so apps that build stream URLs from
// server_info also use the proxy.
//
// Access: a request is allowed if it comes from an allowed network, carries
// the login of an allowed IPTV line (see auth.go), uses a signed link the
// proxy wrote into a playlist, or sits under an optional secret path prefix.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

const version = "1.4.0"

const defaultAllow = "100.64.0.0/10,fd7a:115c:a1e0::/48," + // Tailscale
	"192.168.0.0/16,10.0.0.0/8,172.16.0.0/12," + // home LAN
	"127.0.0.0/8,::1/128" // this machine

// Playlists and login responses are read into memory to be rewritten.
const maxRewriteBody = 64 << 20

type Proxy struct {
	upstream *url.URL
	allow    []netip.Prefix
	token    string
	auth     *Auth // nil: login-based access is off
	client   *http.Client
	logger   *log.Logger

	ui          bool   // serve the dashboard at /_ui/
	publicIPURL string // used by the provider test to show the home's public IP
	stats       *Stats
	testMu      sync.Mutex // one provider test at a time

	web *Web // NucFlix Web: /app/, /api/, /play/, /_e/ (nil: off)
}

func main() {
	listen := flag.String("listen", ":47080", "address to listen on")
	upstream := flag.String("upstream", "", "IPTV provider base URL (required), e.g. http://provider.example")
	allow := flag.String("allow", defaultAllow, "comma-separated client CIDRs allowed without the token")
	token := flag.String("token", "", "optional secret path prefix: /<token>/... is allowed from any IP")
	logPath := flag.String("log", "", "log file (default: stderr)")
	loginsPath := flag.String("logins", "", "file of allowed IPTV logins (salted hashes); requests carrying one are allowed from any IP")
	hashLogin := flag.Bool("hash-login", false, "read username and password (two lines) from stdin, print a logins-file line, and exit")
	ui := flag.Bool("ui", true, "serve the dashboard at /_ui/ (allowed networks, or an allowed IPTV login)")
	webApp := flag.Bool("webapp", true, "serve the NucFlix web app at /app/ with its /api/ and /play/ routes")
	webDir := flag.String("web-dir", "", "serve the web app from this folder instead of the copy built into the program")
	tlsDomain := flag.String("tls-domain", "", "also serve HTTPS for this domain name, with a free Let's Encrypt certificate (TCP 443 must reach this PC)")
	tlsListen := flag.String("tls-listen", ":443", "address for HTTPS (with -tls-domain)")
	tlsCache := flag.String("tls-cache", "certs", "folder that keeps the certificate and its key (with -tls-domain)")
	tlsEmail := flag.String("tls-email", "", "optional contact email given to Let's Encrypt")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("iptv-proxy", version)
		return
	}
	if *hashLogin {
		if err := runHashLogin(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	logger := log.New(os.Stderr, "", log.LstdFlags)
	if *logPath != "" {
		// Keep one old copy so the log can't grow forever.
		if fi, err := os.Stat(*logPath); err == nil && fi.Size() > 20<<20 {
			_ = os.Rename(*logPath, *logPath+".old")
		}
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			log.Fatalf("open log: %v", err)
		}
		logger.SetOutput(f)
	}

	if *upstream == "" {
		fmt.Fprintln(os.Stderr, "iptv-proxy: -upstream is required (the IPTV provider's base URL)")
		os.Exit(2)
	}
	p, err := NewProxy(*upstream, *allow, *token, logger)
	if err != nil {
		logger.Fatalf("config: %v", err)
	}
	p.ui = *ui
	if *loginsPath != "" {
		if p.auth, err = LoadAuth(*loginsPath); err != nil {
			logger.Fatalf("logins: %v", err)
		}
	}

	if *webApp {
		if p.web, err = NewWeb(p, *webDir); err != nil {
			logger.Fatalf("web app: %v", err)
		}
	}
	if *tlsDomain != "" {
		d := strings.ToLower(strings.TrimSuffix(*tlsDomain, "."))
		if strings.ContainsAny(d, "/:* ") || !strings.Contains(d, ".") {
			logger.Fatalf("config: bad -tls-domain %q", *tlsDomain)
		}
		*tlsDomain = d
		if p.web != nil {
			p.web.httpsBase = "https://" + d
			if _, port, err := net.SplitHostPort(*tlsListen); err == nil && port != "443" {
				p.web.httpsBase += ":" + port
			}
		}
		tsrv, m := newTLSServer(d, *tlsListen, *tlsCache, *tlsEmail, p, logger)
		go serveTLS(tsrv, logger)
		go warmCert(m, d, *tlsListen, logger)
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           p,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: live streams run for hours.
	}
	logins := 0
	if p.auth != nil {
		logins = len(p.auth.entries)
	}
	httpsNote := "off"
	if *tlsDomain != "" {
		httpsNote = *tlsDomain + " on " + *tlsListen
	}
	logger.Printf("iptv-proxy %s listening on %s, upstream %s, allow %s, token %v, logins %d, dashboard %v, web app %v, https %s",
		version, *listen, p.upstream, *allow, *token != "", logins, p.ui, p.web != nil, httpsNote)
	logger.Fatal(srv.ListenAndServe())
}

func NewProxy(upstream, allow, token string, logger *log.Logger) (*Proxy, error) {
	u, err := url.Parse(strings.TrimRight(upstream, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("bad -upstream %q", upstream)
	}
	var prefixes []netip.Prefix
	for _, s := range strings.Split(allow, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(s)
		if err != nil {
			// Accept a bare address as a single-host prefix.
			a, err2 := netip.ParseAddr(s)
			if err2 != nil {
				return nil, fmt.Errorf("bad -allow entry %q", s)
			}
			pfx = netip.PrefixFrom(a, a.BitLen())
		}
		prefixes = append(prefixes, pfx.Masked())
	}
	if strings.ContainsAny(token, "/?#% ") {
		return nil, errors.New("-token must not contain / ? # % or spaces")
	}

	tr := &http.Transport{
		Proxy:                 nil, // never use a system proxy
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   16,
		ForceAttemptHTTP2:     true,
	}
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
	return &Proxy{upstream: u, allow: prefixes, token: token, client: client, logger: logger,
		ui: true, publicIPURL: "https://api.ipify.org", stats: newStats()}, nil
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	ip := clientIP(r)

	escPath := r.URL.EscapedPath()
	prefix := ""
	allowed := p.ipAllowed(ip)
	how := ""
	if allowed {
		how = "network"
	}
	if p.token != "" {
		tp := "/" + p.token
		if escPath == tp || strings.HasPrefix(escPath, tp+"/") {
			allowed = true
			how = "token"
			prefix = tp
			escPath = strings.TrimPrefix(escPath, tp)
			if escPath == "" {
				escPath = "/"
			}
		}
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Health check, open to everyone; the upstream is only shown to allowed clients.
	if escPath == "/_status" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "iptv-proxy %s ok\nyour address: %s\n", version, ip)
		if allowed {
			fmt.Fprintf(w, "upstream: %s\n", p.upstream)
		}
		return
	}
	if escPath == "/_ui" || strings.HasPrefix(escPath, "/_ui/") {
		p.serveUI(w, r, ip, allowed, how, escPath)
		return
	}
	// The web app has its own sign-in (a session cookie), checked in serveWeb.
	if p.web != nil && isWebPath(escPath) {
		p.web.serve(w, r, ip, allowed, escPath)
		return
	}
	kind := kindOf(escPath, r.URL.RawQuery)

	// Some apps send the login in a POST form body; read it so it can be checked
	// and forwarded.
	var postBody []byte
	if r.Method == http.MethodPost {
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		postBody = data
	}

	if !allowed && p.auth != nil {
		masked := maskPath(r.URL.Path, r.URL.RawQuery)
		if p.auth.Banned(ip) {
			p.logger.Printf("LOCKED %s %s %s", ip, r.Method, masked)
			p.stats.reject(ip, r.Method, masked, kind, http.StatusTooManyRequests, "locked out after too many wrong logins")
			http.Error(w, "too many failed logins; try again later", http.StatusTooManyRequests)
			return
		}
		reason := "no login"
		if strings.HasPrefix(escPath, "/_u/") {
			if p.auth.VerifyLink(firstSegment(strings.TrimPrefix(escPath, "/_u/"))) {
				allowed = true
				how = "link"
			} else {
				reason = "bad or expired link"
			}
		} else {
			decPath, _ := url.PathUnescape(escPath)
			q := r.URL.Query()
			if len(postBody) > 0 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				if form, err := url.ParseQuery(string(postBody)); err == nil {
					for k, v := range form {
						q[k] = v
					}
				}
			}
			if user, pass, ok := credentials(decPath, q); ok {
				if p.auth.Valid(user, pass) {
					allowed = true
					how = "login"
				} else {
					reason = "wrong login"
				}
			}
		}
		if !allowed {
			locked := p.auth.Fail(ip)
			p.logger.Printf("AUTH-FAIL %s %s %s (%s)%s", ip, r.Method, masked, reason,
				map[bool]string{true: " -> locked for " + banTime.String(), false: ""}[locked])
			p.stats.reject(ip, r.Method, masked, kind, http.StatusUnauthorized, reason)
			http.Error(w, "login required: use the username and password of an allowed IPTV line", http.StatusUnauthorized)
			return
		}
	}
	if !allowed {
		p.logger.Printf("DENY %s %s %s", ip, r.Method, maskPath(r.URL.Path, r.URL.RawQuery))
		p.stats.reject(ip, r.Method, maskPath(r.URL.Path, r.URL.RawQuery), kind, http.StatusForbidden, "not in allow list")
		http.Error(w, fmt.Sprintf("forbidden: %s is not in the allow list", ip), http.StatusForbidden)
		return
	}

	target, err := p.targetURL(escPath, r.URL.RawQuery)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	f := p.stats.begin(ip, r.Method, maskPath(r.URL.Path, r.URL.RawQuery), kind, how, target.String())
	defer p.stats.end(f)
	w = &meterWriter{ResponseWriter: w, f: f, s: p.stats}

	var body io.Reader
	if r.Method == http.MethodPost {
		body = bytes.NewReader(postBody)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), body)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	copyRequestHeaders(req.Header, r.Header)
	if r.Method == http.MethodPost {
		req.ContentLength = int64(len(postBody))
	}

	t0 := time.Now()
	resp, err := p.client.Do(req)
	f.ttfb.Store(int64(time.Since(t0)))
	if err != nil {
		if r.Context().Err() == nil {
			// shortErr drops the URL, which carries the login.
			p.logger.Printf("ERR  %s %s %s: %s", ip, r.Method, maskPath(r.URL.Path, r.URL.RawQuery), shortErr(err))
			f.setErr("provider unreachable: " + shortErr(err))
			http.Error(w, "upstream error", http.StatusBadGateway)
		} else {
			f.setErr(errPlayerClosed)
		}
		return
	}
	defer resp.Body.Close()
	resp.Body = &meterReader{rc: resp.Body, f: f, s: p.stats}
	final := resp.Request.URL
	if final.Host != target.Host {
		f.setVia(final.Host)
	}

	base := requestScheme(r) + "://" + r.Host + prefix
	n, werr := p.writeResponse(w, r, resp, final, base)

	via := ""
	if final.Host != target.Host {
		via = " via " + final.Host
	}
	status := ""
	if werr != nil && r.Context().Err() != nil {
		status = " (client closed)"
		f.setErr(errPlayerClosed)
	} else if werr != nil {
		status = " (" + shortErr(werr) + ")"
		f.setErr("stream broke: " + shortErr(werr))
	}
	p.logger.Printf("%s %s %s%s -> %d %s in %s%s", ip, r.Method, maskPath(r.URL.Path, r.URL.RawQuery),
		via, resp.StatusCode, humanBytes(n), time.Since(start).Round(time.Millisecond), status)
}

// targetURL maps a proxy path to the URL to fetch.
func (p *Proxy) targetURL(escPath, rawQuery string) (*url.URL, error) {
	if strings.HasPrefix(escPath, "/_u/") {
		raw, err := base64.RawURLEncoding.DecodeString(encodedTarget(strings.TrimPrefix(escPath, "/_u/")))
		if err != nil {
			return nil, errors.New("bad encoded URL")
		}
		u, err := url.Parse(string(raw))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errors.New("bad encoded URL")
		}
		return u, nil
	}
	s := p.upstream.String() + escPath
	if rawQuery != "" {
		s += "?" + rawQuery
	}
	return url.Parse(s)
}

// linkFunc rewrites a URL found in a response (relative to ref) into the URL the client should use.
type linkFunc func(ref *url.URL, s string) string

func (p *Proxy) writeResponse(w http.ResponseWriter, r *http.Request, resp *http.Response, final *url.URL, base string) (int64, error) {
	return p.writeResponseWith(w, r, resp, final, base, func(ref *url.URL, s string) string {
		return p.proxify(base, ref, s)
	})
}

func (p *Proxy) writeResponseWith(w http.ResponseWriter, r *http.Request, resp *http.Response, final *url.URL, base string, link linkFunc) (int64, error) {
	h := w.Header()
	copyResponseHeaders(h, resp.Header)
	if loc := resp.Header.Get("Location"); loc != "" {
		// Only reached if redirects could not be followed (e.g. too many).
		h.Set("Location", link(final, loc))
	}

	rewritable := r.Method != http.MethodHead && resp.StatusCode == http.StatusOK &&
		resp.Header.Get("Content-Encoding") == ""

	if rewritable && isPlaylist(resp, final) {
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxRewriteBody))
		if err != nil {
			http.Error(w, "upstream read error", http.StatusBadGateway)
			return 0, err
		}
		return writeBody(w, r, resp.StatusCode, rewriteURIs(data, final, link))
	}
	if rewritable && isLogin(final) {
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxRewriteBody))
		if err != nil {
			http.Error(w, "upstream read error", http.StatusBadGateway)
			return 0, err
		}
		if out, ok := rewriteLogin(data, r.Host, r.TLS != nil); ok {
			data = out
		}
		return writeBody(w, r, resp.StatusCode, data)
	}

	// Pass through. Compress text (big JSON catalogues) if the client accepts it.
	if rewritable && isText(resp.Header.Get("Content-Type")) && acceptsGzip(r) && resp.Header.Get("Content-Range") == "" {
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		w.WriteHeader(resp.StatusCode)
		gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		n, err := io.Copy(gz, resp.Body)
		if cerr := gz.Close(); err == nil {
			err = cerr
		}
		return n, err
	}

	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return 0, nil
	}
	return copyFlush(w, resp.Body)
}

// writeBody sends a fully rewritten body, gzipped when the client accepts it.
func writeBody(w http.ResponseWriter, r *http.Request, status int, data []byte) (int64, error) {
	h := w.Header()
	h.Del("Content-Range")
	h.Del("Accept-Ranges")
	if acceptsGzip(r) && len(data) > 1024 {
		var buf bytes.Buffer
		gz, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		gz.Write(data)
		gz.Close()
		data = buf.Bytes()
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
	}
	h.Set("Content-Length", fmt.Sprint(len(data)))
	w.WriteHeader(status)
	n, err := w.Write(data)
	return int64(n), err
}

// copyFlush streams src to the client, flushing as data arrives so video
// starts immediately and live streams never sit in a buffer.
func copyFlush(w http.ResponseWriter, src io.Reader) (int64, error) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 64<<10)
	var n int64
	for {
		nr, er := src.Read(buf)
		if nr > 0 {
			nw, ew := w.Write(buf[:nr])
			n += int64(nw)
			if ew != nil {
				return n, ew
			}
			_ = rc.Flush()
		}
		if er == io.EOF {
			return n, nil
		}
		if er != nil {
			return n, er
		}
	}
}

var uriAttr = regexp.MustCompile(`URI="([^"]*)"`)

// rewriteURIs passes every URL in an HLS playlist or M3U list through link.
func rewriteURIs(data []byte, ref *url.URL, link linkFunc) []byte {
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		cr := strings.HasSuffix(line, "\r")
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "#") {
			if strings.Contains(t, `URI="`) {
				lines[i] = uriAttr.ReplaceAllStringFunc(line, func(m string) string {
					return `URI="` + link(ref, uriAttr.FindStringSubmatch(m)[1]) + `"`
				})
			}
			continue
		}
		lines[i] = link(ref, t)
		if cr {
			lines[i] += "\r"
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

// proxify turns a (possibly relative) URL into a proxy URL.
func (p *Proxy) proxify(base string, ref *url.URL, s string) string {
	u, err := ref.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return s
	}
	// Provider URLs keep their path, unless login-based access is on and the URL
	// carries no login (it then needs a signed link to be usable from anywhere).
	if sameOrigin(u, p.upstream) {
		_, _, hasLogin := credentials(u.Path, u.Query())
		if p.auth == nil || hasLogin {
			out := base + u.EscapedPath()
			if u.RawQuery != "" {
				out += "?" + u.RawQuery
			}
			return out
		}
	}
	name := path.Base(u.Path)
	if name == "/" || name == "." {
		name = "x"
	}
	enc := base64.RawURLEncoding.EncodeToString([]byte(u.String()))
	if p.auth != nil {
		enc = p.auth.Sign(enc)
	}
	return base + "/_u/" + enc + "/" + url.PathEscape(name)
}

// firstSegment returns s up to its first "/".
func firstSegment(s string) string {
	if i := strings.IndexByte(s, '/'); i >= 0 {
		return s[:i]
	}
	return s
}

// encodedTarget returns the base64 part of a /_u/ segment: "enc" or "enc.exp.sig",
// optionally followed by "/<file-name hint>".
func encodedTarget(s string) string {
	s = firstSegment(s)
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s = s[:i]
	}
	return s
}

// rewriteLogin points server_info in a player_api.php login response at the proxy.
func rewriteLogin(data []byte, host string, secure bool) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return data, false
	}
	si, ok := m["server_info"].(map[string]any)
	if !ok {
		return data, false
	}
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		h, port = host, "80"
		if secure {
			port = "443"
		}
	}
	si["url"] = h
	si["port"] = port
	si["https_port"] = port
	si["server_protocol"] = "http"
	if secure {
		si["server_protocol"] = "https"
	}
	out, err := json.Marshal(m)
	if err != nil {
		return data, false
	}
	return out, true
}

func isPlaylist(resp *http.Response, final *url.URL) bool {
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	p := strings.ToLower(final.Path)
	return strings.Contains(ct, "mpegurl") || strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".m3u") ||
		(strings.HasSuffix(p, "/get.php") && strings.Contains(final.RawQuery, "type=m3u"))
}

func isLogin(final *url.URL) bool {
	return strings.HasSuffix(final.Path, "/player_api.php") && final.Query().Get("action") == ""
}

func isText(ct string) bool {
	ct = strings.ToLower(ct)
	return strings.HasPrefix(ct, "text/") || strings.Contains(ct, "json") ||
		strings.Contains(ct, "xml") || strings.Contains(ct, "javascript")
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip")
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) &&
		portOf(a) == portOf(b)
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (p *Proxy) ipAllowed(ip netip.Addr) bool {
	for _, pfx := range p.allow {
		if pfx.Contains(ip) {
			return true
		}
	}
	return false
}

// clientIP uses the TCP peer address only; forwarding headers are not trusted.
func clientIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap()
}

var hopHeaders = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func removeHop(h http.Header) {
	for _, f := range h.Values("Connection") {
		for _, name := range strings.Split(f, ",") {
			if name = strings.TrimSpace(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopHeaders {
		h.Del(name)
	}
}

func copyRequestHeaders(dst, src http.Header) {
	for k, vv := range src {
		dst[k] = append([]string(nil), vv...)
	}
	removeHop(dst)
	// Never reveal the player's real (India) address to the provider, and let
	// the transport negotiate compression so playlists can be rewritten.
	for _, k := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
		"X-Real-Ip", "Forwarded", "Via", "Accept-Encoding", "Host"} {
		dst.Del(k)
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for k, vv := range src {
		dst[k] = append([]string(nil), vv...)
	}
	removeHop(dst)
	dst.Del("Alt-Svc")
}

// maskPath hides Xtream credentials in log lines.
func maskPath(p, rawQuery string) string {
	if strings.HasPrefix(p, "/_u/") {
		if raw, err := base64.RawURLEncoding.DecodeString(encodedTarget(strings.TrimPrefix(p, "/_u/"))); err == nil {
			if u, err := url.Parse(string(raw)); err == nil {
				return "/_u/[" + u.Host + "]"
			}
		}
		return "/_u/[?]"
	}
	segs := strings.Split(p, "/")
	if len(segs) >= 4 {
		switch segs[1] {
		case "movie", "live", "series", "timeshift", "play", "hls", "hlsr":
			segs[2], segs[3] = "***", "***"
		case "_ui":
		default:
			if len(segs) == 4 { // short form /user/pass/id
				segs[1], segs[2] = "***", "***"
			}
		}
	}
	out := strings.Join(segs, "/")
	if rawQuery != "" {
		q, err := url.ParseQuery(rawQuery)
		if err == nil {
			for _, k := range []string{"username", "password"} {
				if q.Has(k) {
					q.Set(k, "***")
				}
			}
			out += "?" + q.Encode()
		} else {
			out += "?[unparsed]"
		}
	}
	return out
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
