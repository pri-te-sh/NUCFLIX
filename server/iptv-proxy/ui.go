package main

// The dashboard at /_ui/: speed tests between the player and the proxy, a
// provider test from the proxy, live traffic, and recent requests for debugging.
//
// Access: allowed networks (home LAN, Tailscale) open it directly. From any
// other network the browser asks for the username and password of an allowed
// IPTV line (HTTP Basic), with the same lockout as the streams.

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed ui.html
var uiHTML []byte

const (
	maxDownMB     = 2000
	maxUpload     = 2 << 30
	providerSecs  = 8 * time.Second
	providerBytes = 64 << 20
)

var randomBlock = sync.OnceValue(func() []byte {
	b := make([]byte, 1<<20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
})

// serveUI handles every path under /_ui. path is relative to any token prefix.
func (p *Proxy) serveUI(w http.ResponseWriter, r *http.Request, ip netip.Addr, allowed bool, how, escPath string) {
	if !p.ui {
		http.NotFound(w, r)
		return
	}
	user, pass, ok := p.uiAccess(w, r, ip, allowed)
	if !ok {
		return
	}
	if !allowed {
		how = "login"
	}
	sub := strings.TrimPrefix(escPath, "/_ui")
	if sub == "" {
		http.Redirect(w, r, r.URL.Path+"/", http.StatusFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(sub, "/api/") && r.Method == http.MethodPost && r.Header.Get("X-Requested-With") != "ui" {
		// A custom header can't be sent cross-site without CORS, so this stops other
		// web pages from driving the dashboard through the viewer's browser.
		http.Error(w, "missing X-Requested-With", http.StatusForbidden)
		return
	}
	switch sub {
	case "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:")
		writeBody(w, r, http.StatusOK, uiHTML)
	case "/api/stats":
		p.uiStats(w, r, ip, how)
	case "/api/ping":
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "pong")
	case "/api/down":
		p.uiDown(w, r, ip, how)
	case "/api/up":
		p.uiUp(w, r, ip, how)
	case "/api/provider":
		if r.Method != http.MethodPost {
			http.Error(w, "use POST", http.StatusMethodNotAllowed)
			return
		}
		p.uiProvider(w, r, ip, how, user, pass)
	case "/api/unban":
		if r.Method != http.MethodPost || p.auth == nil {
			http.Error(w, "use POST", http.StatusMethodNotAllowed)
			return
		}
		a, err := netip.ParseAddr(r.URL.Query().Get("ip"))
		if err != nil {
			http.Error(w, "bad ip", http.StatusBadRequest)
			return
		}
		p.auth.Unban(a)
		p.logger.Printf("UNBAN %s by %s", a, ip)
		writeJSON(w, r, map[string]bool{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

// uiAccess checks access to the dashboard. Credentials are returned when the
// viewer logged in with an allowed IPTV line, so the provider test can use them.
func (p *Proxy) uiAccess(w http.ResponseWriter, r *http.Request, ip netip.Addr, allowed bool) (string, string, bool) {
	user, pass, hasBasic := r.BasicAuth()
	valid := hasBasic && p.auth != nil && p.auth.Valid(user, pass)
	if allowed {
		if valid {
			return user, pass, true
		}
		return "", "", true
	}
	masked := "/_ui"
	if p.auth == nil {
		p.stats.reject(ip, r.Method, masked, "dashboard", http.StatusForbidden, "not in allow list")
		http.Error(w, fmt.Sprintf("forbidden: %s is not in the allow list", ip), http.StatusForbidden)
		return "", "", false
	}
	if p.auth.Banned(ip) {
		http.Error(w, "too many failed logins; try again later", http.StatusTooManyRequests)
		return "", "", false
	}
	if valid {
		return user, pass, true
	}
	if hasBasic {
		// Only a wrong login counts towards the lockout: browsers always make a
		// first request without one.
		locked := p.auth.Fail(ip)
		p.logger.Printf("AUTH-FAIL %s %s %s (wrong login)%s", ip, r.Method, masked,
			map[bool]string{true: " -> locked for " + banTime.String(), false: ""}[locked])
		p.stats.reject(ip, r.Method, masked, "dashboard", http.StatusUnauthorized, "wrong login")
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="iptv-proxy dashboard (IPTV username and password)", charset="UTF-8"`)
	http.Error(w, "login required: use the username and password of an allowed IPTV line", http.StatusUnauthorized)
	return "", "", false
}

type banView struct {
	IP    string `json:"ip"`
	Until int64  `json:"until"` // unix ms
}

type youView struct {
	IP        string `json:"ip"`
	How       string `json:"how"`
	Tailscale bool   `json:"tailscale"`
	Private   bool   `json:"private"`
}

func (p *Proxy) uiStats(w http.ResponseWriter, r *http.Request, ip netip.Addr, how string) {
	active, recent, series, totals := p.stats.snapshot()
	if n, err := strconv.Atoi(r.URL.Query().Get("recent")); err == nil && n >= 0 && n < len(recent) {
		recent = recent[:n]
	}
	logins, bans := 0, []banView{}
	if p.auth != nil {
		logins = len(p.auth.entries)
		bans = p.auth.Bans()
	}
	ts := netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(ip)
	writeJSON(w, r, map[string]any{
		"version":  version,
		"upstream": p.upstream.String(),
		"uptime":   int64(time.Since(p.stats.start).Seconds()),
		"now":      time.Now().UnixMilli(),
		"you":      youView{IP: ip.String(), How: how, Tailscale: ts, Private: ip.IsPrivate() || ip.IsLoopback()},
		"logins":   logins,
		"token":    p.token != "",
		"totals":   totals,
		"active":   orEmpty(active),
		"recent":   orEmpty(recent),
		"series":   series,
		"bans":     bans,
	})
}

func orEmpty(v []FlowView) []FlowView {
	if v == nil {
		return []FlowView{}
	}
	return v
}

// uiDown sends incompressible bytes for the download test.
func (p *Proxy) uiDown(w http.ResponseWriter, r *http.Request, ip netip.Addr, how string) {
	mb, err := strconv.Atoi(r.URL.Query().Get("mb"))
	if err != nil || mb <= 0 {
		mb = 100
	}
	mb = min(mb, maxDownMB)
	f := p.stats.begin(ip, r.Method, "/_ui/api/down?mb="+strconv.Itoa(mb), "speed test", how, "")
	defer p.stats.end(f)
	mw := &meterWriter{ResponseWriter: w, f: f, s: p.stats}
	mw.Header().Set("Content-Type", "application/octet-stream")
	mw.Header().Set("Content-Length", strconv.Itoa(mb<<20))
	mw.WriteHeader(http.StatusOK)
	block := randomBlock()
	for i := 0; i < mb; i++ {
		if _, err := mw.Write(block); err != nil {
			return
		}
	}
}

// uiUp reads and discards the upload test body, and reports what arrived.
func (p *Proxy) uiUp(w http.ResponseWriter, r *http.Request, ip netip.Addr, how string) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	f := p.stats.begin(ip, r.Method, "/_ui/api/up", "speed test", how, "")
	defer p.stats.end(f)
	t := time.Now()
	n, err := io.Copy(io.Discard, io.LimitReader(r.Body, maxUpload))
	f.bytesIn.Store(n)
	f.status.Store(http.StatusOK)
	if err != nil {
		// The dashboard stops the last upload when the test time is up.
		f.setErr(errPlayerClosed)
		return
	}
	writeJSON(w, r, map[string]int64{"bytes": n, "ms": time.Since(t).Milliseconds()})
}

type probeResult struct {
	URL       string `json:"url,omitempty"`
	Status    int    `json:"status,omitempty"`
	DNSMs     int64  `json:"dnsMs"`
	ConnectMs int64  `json:"connectMs"`
	TTFBMs    int64  `json:"ttfbMs"`
	Err       string `json:"err,omitempty"`
}

type dlResult struct {
	Source string  `json:"source"` // "recent" or "catalogue"; empty when nothing could be tested
	Host   string  `json:"host,omitempty"`
	Status int     `json:"status,omitempty"`
	TTFBMs int64   `json:"ttfbMs"`
	Bytes  int64   `json:"bytes"`
	Ms     int64   `json:"ms"`
	Mbps   float64 `json:"mbps"`
	Err    string  `json:"err,omitempty"`
}

// uiProvider tests the leg between the proxy and the provider: can the panel be
// reached, how fast does a real movie download, and what public IP the home has.
func (p *Proxy) uiProvider(w http.ResponseWriter, r *http.Request, ip netip.Addr, how, user, pass string) {
	if !p.testMu.TryLock() {
		http.Error(w, "a provider test is already running", http.StatusConflict)
		return
	}
	defer p.testMu.Unlock()
	ctx := r.Context()

	var wg sync.WaitGroup
	var panel probeResult
	var publicIP, publicErr string
	wg.Add(2)
	go func() { defer wg.Done(); panel = p.probePanel(ctx) }()
	go func() { defer wg.Done(); publicIP, publicErr = p.lookupPublicIP(ctx) }()
	wg.Wait()

	dl := p.downloadTest(ctx, ip, how, user, pass)
	p.logger.Printf("TEST %s provider: panel %d in %dms, download %s from %s at %.1f Mbps %s",
		ip, panel.Status, panel.TTFBMs, humanBytes(dl.Bytes), dl.Host, dl.Mbps, dl.Err)
	writeJSON(w, r, map[string]any{"panel": panel, "download": dl, "publicIP": publicIP, "publicIPErr": publicErr})
}

func (p *Proxy) probePanel(ctx context.Context) probeResult {
	res := probeResult{URL: p.upstream.String()}
	var t0, dns0, conn0 time.Time
	trace := &httptrace.ClientTrace{
		DNSStart:     func(httptrace.DNSStartInfo) { dns0 = time.Now() },
		DNSDone:      func(httptrace.DNSDoneInfo) { res.DNSMs = time.Since(dns0).Milliseconds() },
		ConnectStart: func(string, string) { conn0 = time.Now() },
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				res.ConnectMs = time.Since(conn0).Milliseconds()
			}
		},
		GotFirstResponseByte: func() { res.TTFBMs = time.Since(t0).Milliseconds() },
	}
	ctx, cancel := context.WithTimeout(httptrace.WithClientTrace(ctx, trace), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.upstream.String()+"/player_api.php", nil)
	req.Header.Set("User-Agent", "iptv-proxy/"+version)
	// A fresh connection, so DNS and connect times are measured.
	c := &http.Client{
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true,
			DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t0 = time.Now()
	resp, err := c.Do(req)
	if err != nil {
		res.Err = shortErr(err)
		return res
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	res.Status = resp.StatusCode
	return res
}

func (p *Proxy) lookupPublicIP(ctx context.Context) (string, string) {
	if p.publicIPURL == "" {
		return "", "disabled"
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.publicIPURL, nil)
	resp, err := p.client.Do(req)
	if err != nil {
		return "", shortErr(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 100))
	a, err := netip.ParseAddr(strings.TrimSpace(string(b)))
	if err != nil {
		return "", "unexpected answer"
	}
	return a.String(), ""
}

// downloadTest downloads the start of a real movie through the provider's
// redirects, as a player would, but without sending it anywhere.
func (p *Proxy) downloadTest(ctx context.Context, ip netip.Addr, how, user, pass string) dlResult {
	var res dlResult
	target := p.stats.lastVODURL()
	if target != "" {
		res.Source = "recent"
	} else if user != "" {
		t, err := p.firstMovie(ctx, user, pass)
		if err != nil {
			res.Err = "could not pick a movie from the catalogue: " + shortErr(err)
			return res
		}
		target, res.Source = t, "catalogue"
	} else {
		res.Err = "no movie to test with yet: play any movie through the proxy, then run the test again"
		return res
	}

	u, _ := url.Parse(target)
	f := p.stats.begin(ip, http.MethodGet, maskPath(u.Path, u.RawQuery), "provider test", how, "")
	defer p.stats.end(f)

	ctx, cancel := context.WithTimeout(ctx, providerSecs+30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	req.Header.Set("Range", "bytes=0-")
	req.Header.Set("User-Agent", "VLC/3.0.20 LibVLC/3.0.20")
	t0 := time.Now()
	resp, err := p.client.Do(req)
	if err != nil {
		res.Err = shortErr(err)
		f.setErr(res.Err)
		return res
	}
	defer resp.Body.Close()
	res.TTFBMs = time.Since(t0).Milliseconds()
	res.Status = resp.StatusCode
	res.Host = resp.Request.URL.Host
	f.status.Store(int64(resp.StatusCode))
	f.ttfb.Store(int64(time.Since(t0)))
	f.setVia(res.Host)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		res.Err = "provider answered " + resp.Status
		f.setErr(res.Err)
		return res
	}

	body := &meterReader{rc: resp.Body, f: f, s: p.stats}
	buf := make([]byte, 64<<10)
	t1 := time.Now()
	for time.Since(t1) < providerSecs && res.Bytes < providerBytes {
		n, err := body.Read(buf)
		res.Bytes += int64(n)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				res.Err = shortErr(err)
			}
			break
		}
	}
	el := time.Since(t1)
	res.Ms = el.Milliseconds()
	if el > 0 {
		res.Mbps = float64(res.Bytes) * 8 / el.Seconds() / 1e6
	}
	return res
}

// firstMovie asks the provider's catalogue for one movie to test with.
func (p *Proxy) firstMovie(ctx context.Context, user, pass string) (string, error) {
	q := url.Values{"username": {user}, "password": {pass}, "action": {"get_vod_streams"}}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.upstream.String()+"/player_api.php?"+q.Encode(), nil)
	resp, err := p.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New(resp.Status)
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return "", errors.New("unexpected catalogue format")
	}
	for dec.More() {
		var m struct {
			ID  any    `json:"stream_id"`
			Ext string `json:"container_extension"`
		}
		if err := dec.Decode(&m); err != nil {
			return "", err
		}
		id := fmt.Sprint(m.ID)
		if id == "" || id == "<nil>" || m.Ext == "" {
			continue
		}
		return p.upstream.String() + "/movie/" + url.PathEscape(user) + "/" + url.PathEscape(pass) + "/" +
			url.PathEscape(id) + "." + url.PathEscape(m.Ext), nil
	}
	return "", errors.New("the catalogue has no movies")
}

// shortErr turns network errors into something readable, without URLs (which
// could carry credentials).
func shortErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.As(err, &dnsErr):
		return "DNS lookup failed: " + dnsErr.Err
	}
	s := err.Error()
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func writeJSON(w http.ResponseWriter, r *http.Request, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeBody(w, r, http.StatusOK, data)
}
