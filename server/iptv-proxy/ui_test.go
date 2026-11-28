package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// call makes a request with optional Basic auth and the dashboard's header.
func call(t *testing.T, method, rawURL string, body io.Reader, user, pass string, uiHeader bool) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, rawURL, body)
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	if uiHeader {
		req.Header.Set("X-Requested-With", "ui")
	}
	resp, err := (&http.Transport{DisableCompression: true}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

type statsJSON struct {
	Version string     `json:"version"`
	Active  []FlowView `json:"active"`
	Recent  []FlowView `json:"recent"`
	Series  []Point    `json:"series"`
	Totals  Totals     `json:"totals"`
	Bans    []banView  `json:"bans"`
	You     youView    `json:"you"`
}

func stats(t *testing.T, base, user, pass string) (statsJSON, string) {
	t.Helper()
	resp, body := call(t, "GET", base+"/_ui/api/stats", nil, user, pass, true)
	if resp.StatusCode != 200 {
		t.Fatalf("stats: status %d %s", resp.StatusCode, body)
	}
	var s statsJSON
	if err := json.Unmarshal(body, &s); err != nil {
		t.Fatal(err)
	}
	return s, string(body)
}

func TestDashboardAccess(t *testing.T) {
	fp := newFakeProvider(t)
	px, p := newAuthProxy(t, fp.panel.URL)

	// Browsers ask without a login first; that must not count towards the lockout.
	for i := 0; i < failLimit+5; i++ {
		resp, _ := call(t, "GET", px.URL+"/_ui/", nil, "", "", false)
		if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Basic") {
			t.Fatalf("no login: status %d, WWW-Authenticate %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
	resp, body := call(t, "GET", px.URL+"/_ui/", nil, "u", "p", false)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "<title>iptv-proxy dashboard</title>") {
		t.Fatalf("good login: status %d", resp.StatusCode)
	}
	if resp, _ := call(t, "GET", px.URL+"/_ui", nil, "u", "p", false); resp.StatusCode != 302 || resp.Header.Get("Location") != "/_ui/" {
		t.Errorf("/_ui: status %d location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	for i := 0; i < failLimit; i++ {
		call(t, "GET", px.URL+"/_ui/", nil, "u", "guess", false)
	}
	if resp, _ := call(t, "GET", px.URL+"/_ui/", nil, "u", "p", false); resp.StatusCode != 429 {
		t.Errorf("after %d wrong logins: status %d, want 429", failLimit, resp.StatusCode)
	}

	// Allowed networks need no login; the dashboard can be switched off.
	p.allow = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	if resp, _ := call(t, "GET", px.URL+"/_ui/", nil, "", "", false); resp.StatusCode != 200 {
		t.Errorf("allowed network: status %d", resp.StatusCode)
	}
	p.ui = false
	if resp, _ := call(t, "GET", px.URL+"/_ui/", nil, "", "", false); resp.StatusCode != 404 {
		t.Errorf("dashboard off: status %d, want 404", resp.StatusCode)
	}

	// Without login-based access, other networks are simply refused.
	other := newTestProxy(t, fp.panel.URL, "10.0.0.0/8", "")
	if resp, _ := call(t, "GET", other.URL+"/_ui/", nil, "u", "p", false); resp.StatusCode != 403 {
		t.Errorf("not allowed, no logins: status %d, want 403", resp.StatusCode)
	}
}

func TestDashboardStats(t *testing.T) {
	fp := newFakeProvider(t)
	px, _ := newAuthProxy(t, fp.panel.URL)

	get(t, px.URL+"/movie/u/p/1.mkv", nil)
	get(t, px.URL+"/movie/u/WRONG/1.mkv", nil)

	s, raw := stats(t, px.URL, "u", "p")
	if strings.Contains(raw, "/u/p/") || strings.Contains(raw, "WRONG") || strings.Contains(raw, "token=abc") {
		t.Errorf("stats reveal a login or a stream token: %s", raw)
	}
	if len(s.Recent) != 2 {
		t.Fatalf("recent: %+v", s.Recent)
	}
	bad, mv := s.Recent[0], s.Recent[1]
	if bad.Status != 401 || bad.Err != "wrong login" || bad.Kind != "movie" {
		t.Errorf("refused request: %+v", bad)
	}
	if mv.Status != 200 || mv.Bytes != int64(len(movie)) || mv.BytesIn != int64(len(movie)) ||
		mv.Kind != "movie" || mv.How != "login" || mv.Via == "" || mv.Path != "/movie/***/***/1.mkv" {
		t.Errorf("movie: %+v", mv)
	}
	if s.Totals.Denied != 1 || s.Totals.BytesOut < int64(len(movie)) {
		t.Errorf("totals: %+v", s.Totals)
	}
	var out int64
	for _, pt := range s.Series {
		out += pt.Out
	}
	if len(s.Series) != seriesLen || out < int64(len(movie)) {
		// The movie may land in the current second, which is not reported yet.
		time.Sleep(1100 * time.Millisecond)
		s, _ = stats(t, px.URL, "u", "p")
		out = 0
		for _, pt := range s.Series {
			out += pt.Out
		}
		if len(s.Series) != seriesLen || out < int64(len(movie)) {
			t.Errorf("series: %d points, %d bytes out", len(s.Series), out)
		}
	}
	if s.You.How != "login" || s.Version != version {
		t.Errorf("you/version: %+v %s", s.You, s.Version)
	}
}

func TestDashboardShowsActiveStream(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.Write(make([]byte, 32<<10))
		w.(http.Flusher).Flush()
		<-release
	}))
	defer up.Close()
	px := newTestProxy(t, up.URL, "127.0.0.0/8", "")

	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Get(px.URL + "/live/u/p/5.ts")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	var live FlowView
	for i := 0; i < 50 && live.Bytes == 0; i++ {
		time.Sleep(20 * time.Millisecond)
		s, _ := stats(t, px.URL, "", "")
		if len(s.Active) == 1 {
			live = s.Active[0]
		}
	}
	close(release)
	<-done
	if !live.Active || live.Kind != "live" || live.Bytes != 32<<10 || live.How != "network" || live.WaitProv <= 0 {
		t.Errorf("active stream: %+v", live)
	}
	if s, _ := stats(t, px.URL, "", ""); len(s.Active) != 0 || len(s.Recent) != 1 {
		t.Errorf("after the stream: active %d, recent %d", len(s.Active), len(s.Recent))
	}
}

func TestSpeedTestEndpoints(t *testing.T) {
	px := newTestProxy(t, "http://127.0.0.1:1", "127.0.0.0/8", "")

	if resp, body := call(t, "GET", px.URL+"/_ui/api/ping", nil, "", "", true); resp.StatusCode != 200 || string(body) != "pong" {
		t.Errorf("ping: %d %q", resp.StatusCode, body)
	}
	resp, body := call(t, "GET", px.URL+"/_ui/api/down?mb=2", nil, "", "", true)
	if resp.StatusCode != 200 || len(body) != 2<<20 || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("down: status %d, %d bytes", resp.StatusCode, len(body))
	}
	up := strings.NewReader(strings.Repeat("x", 3<<20))
	resp, body = call(t, "POST", px.URL+"/_ui/api/up", up, "", "", true)
	var r struct{ Bytes int64 }
	if resp.StatusCode != 200 || json.Unmarshal(body, &r) != nil || r.Bytes != 3<<20 {
		t.Errorf("up: status %d body %s", resp.StatusCode, body)
	}
	if resp, _ := call(t, "POST", px.URL+"/_ui/api/up", strings.NewReader("x"), "", "", false); resp.StatusCode != 403 {
		t.Errorf("POST without X-Requested-With: status %d, want 403", resp.StatusCode)
	}
	s, _ := stats(t, px.URL, "", "")
	if len(s.Recent) != 2 || s.Recent[0].Kind != "speed test" || s.Recent[0].BytesIn != 3<<20 || s.Recent[1].Bytes != 2<<20 {
		t.Errorf("speed tests in recent: %+v", s.Recent)
	}
}

func TestProviderTest(t *testing.T) {
	fp := newFakeProvider(t)
	ipify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "203.0.113.7\n")
	}))
	defer ipify.Close()
	px, p := newAuthProxy(t, fp.panel.URL)
	p.publicIPURL = ipify.URL

	type result struct {
		Panel    probeResult `json:"panel"`
		Download dlResult    `json:"download"`
		PublicIP string      `json:"publicIP"`
	}
	run := func(user, pass string) result {
		t.Helper()
		resp, body := call(t, "POST", px.URL+"/_ui/api/provider", nil, user, pass, true)
		var r result
		if resp.StatusCode != 200 || json.Unmarshal(body, &r) != nil {
			t.Fatalf("provider test: status %d body %s", resp.StatusCode, body)
		}
		if strings.Contains(string(body), "/u/p/") {
			t.Errorf("provider test reveals the login: %s", body)
		}
		return r
	}

	// Nothing played yet: the viewer's login is used to pick a movie from the catalogue.
	r := run("u", "p")
	if r.Panel.Status != 401 || r.Panel.Err != "" || r.PublicIP != "203.0.113.7" {
		t.Errorf("panel/public IP: %+v %q", r.Panel, r.PublicIP)
	}
	d := r.Download
	if d.Source != "catalogue" || d.Bytes != int64(len(movie)) || d.Status != 206 || d.Err != "" || d.Host == "" {
		t.Errorf("catalogue download: %+v", d)
	}

	// After a movie plays, that movie is used, even without a login (allowed network).
	get(t, px.URL+"/movie/u/p/1.mkv", nil)
	p.allow = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	if d := run("", "").Download; d.Source != "recent" || d.Bytes != int64(len(movie)) {
		t.Errorf("recent download: %+v", d)
	}

	// Allowed network, no login, nothing played: explain what to do.
	px2, p2 := newAuthProxy(t, fp.panel.URL)
	p2.allow = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	p2.publicIPURL = ""
	resp, body := call(t, "POST", px2.URL+"/_ui/api/provider", nil, "", "", true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "play any movie") {
		t.Errorf("nothing to test: %d %s", resp.StatusCode, body)
	}
}

func TestUnban(t *testing.T) {
	fp := newFakeProvider(t)
	px, p := newAuthProxy(t, fp.panel.URL)
	for i := 0; i < failLimit; i++ {
		get(t, px.URL+"/movie/u/guess/1.mkv", nil)
	}
	p.allow = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	if s, _ := stats(t, px.URL, "", ""); len(s.Bans) != 1 || s.Bans[0].IP != "127.0.0.1" {
		t.Fatalf("bans: %+v", s.Bans)
	}
	if resp, _ := call(t, "POST", px.URL+"/_ui/api/unban?ip=127.0.0.1", nil, "", "", true); resp.StatusCode != 200 {
		t.Fatalf("unban: status %d", resp.StatusCode)
	}
	if s, _ := stats(t, px.URL, "", ""); len(s.Bans) != 0 {
		t.Errorf("still banned: %+v", s.Bans)
	}
	p.allow = nil
	if r, _ := get(t, px.URL+"/movie/u/p/1.mkv", nil); r.StatusCode != 200 {
		t.Errorf("after unban: status %d", r.StatusCode)
	}
}

func TestKindOf(t *testing.T) {
	for path, want := range map[string]string{
		"/movie/u/p/1.mkv": "movie", "/series/u/p/2.mp4": "series", "/live/u/p/5.ts": "live",
		"/u/p/77": "live", "/timeshift/u/p/60/x/5.ts": "catch-up", "/_u/abc/seg.ts": "segment",
		"/hlsr/t/6/seg1.ts": "segment", "/player_api.php": "login", "/get.php": "playlist", "/": "other",
	} {
		if got := kindOf(path, ""); got != want {
			t.Errorf("kindOf(%q) = %q, want %q", path, got, want)
		}
	}
	if kindOf("/player_api.php", "username=u&password=p&action=get_live_streams") != "catalogue" {
		t.Error("catalogue not recognised")
	}
}
