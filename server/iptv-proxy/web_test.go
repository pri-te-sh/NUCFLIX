package main

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	webUser = "alice"
	webPass = "s3cret-pw"
)

// webProvider is a fake Xtream panel for the web routes. Streams redirect to an edge host.
type webProvider struct {
	panel, edge *httptest.Server
	apiCalls    atomic.Int64
	sawCookie   atomic.Bool
}

func newWebProvider(t *testing.T) *webProvider {
	wp := &webProvider{}
	wp.edge = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			wp.sawCookie.Store(true)
		}
		switch r.URL.Path {
		case "/s/movie.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "movie.mp4", time.Time{}, bytes.NewReader(movie))
		case "/hls/5/index.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXTINF:10,\nseg1.ts\n"+
				"#EXTINF:10,\n"+wp.panel.URL+"/live/"+webUser+"/"+webPass+"/5/seg2.ts\n")
		case "/hls/5/seg1.ts":
			io.WriteString(w, "EDGE SEGMENT 1")
		case "/hls/5/key.bin":
			io.WriteString(w, "KEY")
		default:
			http.NotFound(w, r)
		}
	}))
	wp.panel = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			wp.sawCookie.Store(true)
		}
		p := r.URL.Path
		if strings.HasPrefix(p, "/live/") || strings.HasPrefix(p, "/movie/") || strings.HasPrefix(p, "/series/") {
			if !strings.HasPrefix(strings.SplitN(p, "/", 3)[2], webUser+"/"+webPass+"/") {
				http.Error(w, "bad login", http.StatusUnauthorized)
				return
			}
		}
		switch {
		case p == "/movie/"+webUser+"/"+webPass+"/1.mp4":
			http.Redirect(w, r, wp.edge.URL+"/s/movie.mp4", http.StatusFound)
		case p == "/live/"+webUser+"/"+webPass+"/5.m3u8":
			http.Redirect(w, r, wp.edge.URL+"/hls/5/index.m3u8", http.StatusFound)
		case p == "/live/"+webUser+"/"+webPass+"/5/seg2.ts":
			io.WriteString(w, "PANEL SEGMENT 2")
		case p == "/images/poster.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			io.WriteString(w, "JPEG")
		case p == "/player_api.php":
			q := r.URL.Query()
			if q.Get("username") != webUser || q.Get("password") != webPass {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"user_info":{"auth":0}}`)
				return
			}
			wp.apiCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch q.Get("action") {
			case "":
				io.WriteString(w, `{"user_info":{"auth":1,"username":"`+webUser+`","password":"`+webPass+`","status":"Active","active_cons":"0","max_connections":"1","exp_date":"1800000000"},"server_info":{"url":"panel"}}`)
			case "get_vod_streams":
				cat := q.Get("category_id")
				io.WriteString(w, `[{"name":"Film `+cat+`","stream_id":1,"container_extension":"mp4","stream_icon":"`+wp.panel.URL+`/images/poster.jpg","rating":7.5,`+
					`"direct_source":"`+wp.panel.URL+`/movie/`+webUser+`/`+webPass+`/1.mp4"},`+
					`{"name":"Other","stream_id":2,"stream_icon":"https://image.tmdb.org/t/p/w300/x.jpg","note":"http://x/`+webUser+`/`+webPass+`/2"}]`)
			case "get_vod_categories":
				io.WriteString(w, `[{"category_id":"7","category_name":"Action"}]`)
			default:
				io.WriteString(w, `[]`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() { wp.panel.Close(); wp.edge.Close() })
	return wp
}

type webEnv struct {
	srv *httptest.Server
	wp  *webProvider
	web *Web
}

func newWebEnv(t *testing.T, staticDir string) *webEnv {
	wp := newWebProvider(t)
	p, err := NewProxy(wp.panel.URL, "127.0.0.0/8,::1/128", "", log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if p.auth, err = NewAuth([]string{HashLogin(webUser, webPass)}); err != nil {
		t.Fatal(err)
	}
	if p.web, err = NewWeb(p, staticDir); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return &webEnv{srv: srv, wp: wp, web: p.web}
}

func newClient(t *testing.T) *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func do(t *testing.T, c *http.Client, method, u, ctype, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, strings.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, string(data)
}

func signIn(t *testing.T, e *webEnv) *http.Client {
	t.Helper()
	c := newClient(t)
	resp, body := do(t, c, "POST", e.srv.URL+"/api/session", "application/json",
		`{"username":"`+webUser+`","password":"`+webPass+`"}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("sign-in: %d %s", resp.StatusCode, body)
	}
	return c
}

func TestWebStaticAndRedirect(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><title>NucFlix</title>"), 0o644)
	os.MkdirAll(filepath.Join(dir, "assets"), 0o755)
	os.WriteFile(filepath.Join(dir, "assets", "app-1a2b.js"), []byte("console.log(1)"), 0o644)
	e := newWebEnv(t, dir)
	c := newClient(t)

	resp, _ := do(t, c, "GET", e.srv.URL+"/", "", "", nil)
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/app/" {
		t.Fatalf("/ -> %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, body := do(t, c, "GET", e.srv.URL+"/app/", "", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "NucFlix") || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("index: %d %q %q", resp.StatusCode, body, resp.Header.Get("Cache-Control"))
	}
	resp, body = do(t, c, "GET", e.srv.URL+"/app/movies/12", "", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "NucFlix") {
		t.Fatalf("SPA fallback: %d", resp.StatusCode)
	}
	resp, body = do(t, c, "GET", e.srv.URL+"/app/assets/app-1a2b.js", "", "", nil)
	if resp.StatusCode != 200 || body != "console.log(1)" || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("asset: %d %q %q", resp.StatusCode, body, resp.Header.Get("Cache-Control"))
	}
	resp, _ = do(t, c, "GET", e.srv.URL+"/app/assets/missing.js", "", "", nil)
	if resp.StatusCode != 404 {
		t.Fatalf("missing asset: %d", resp.StatusCode)
	}
	_, body = do(t, c, "GET", e.srv.URL+"/app/%2e%2e/%2e%2e/web.go", "", "", nil)
	if strings.Contains(body, "package main") {
		t.Fatal("path escaped the web folder")
	}
}

func TestWebRoutesNeedSessionEvenFromAllowedNetwork(t *testing.T) {
	e := newWebEnv(t, "")
	c := newClient(t) // the test client is on loopback, which is in the allow list
	for _, p := range []string{"/api/categories?type=vod", "/api/account", "/play/movie/1.mp4", "/play/live/5.m3u8", "/_e/abc/x.ts"} {
		resp, _ := do(t, c, "GET", e.srv.URL+p, "", "", nil)
		if resp.StatusCode != 401 {
			t.Errorf("%s without a session: %d, want 401", p, resp.StatusCode)
		}
	}
	// The raw Xtream paths still work for an allowed network, without a cookie.
	resp, _ := do(t, c, "GET", e.srv.URL+"/movie/"+webUser+"/"+webPass+"/1.mp4", "", "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("raw path: %d", resp.StatusCode)
	}
	resp, body := do(t, c, "GET", e.srv.URL+"/api/session", "", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"signedIn":false`) {
		t.Fatalf("session status: %d %s", resp.StatusCode, body)
	}
}

func TestWebLogin(t *testing.T) {
	e := newWebEnv(t, "")
	c := newClient(t)
	resp, _ := do(t, c, "POST", e.srv.URL+"/api/session", "application/x-www-form-urlencoded",
		"username="+webUser+"&password="+webPass, nil)
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("form post: %d, want 415", resp.StatusCode)
	}
	resp, _ = do(t, c, "POST", e.srv.URL+"/api/session", "application/json", `{"username":"alice","password":"nope"}`, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("wrong password: %d", resp.StatusCode)
	}

	resp, body := do(t, c, "POST", e.srv.URL+"/api/session", "application/json",
		`{"username":"`+webUser+`","password":"`+webPass+`"}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("sign-in: %d %s", resp.StatusCode, body)
	}
	if strings.Contains(body, webPass) || strings.Contains(body, `"username"`) || !strings.Contains(body, `"max_connections":"1"`) {
		t.Fatalf("sign-in body leaks the login or lacks account info: %s", body)
	}
	sc := resp.Header.Get("Set-Cookie")
	for _, want := range []string{sessionCookie + "=", "HttpOnly", "SameSite=Strict", "Path=/"} {
		if !strings.Contains(sc, want) {
			t.Errorf("cookie %q lacks %q", sc, want)
		}
	}
	resp, body = do(t, c, "GET", e.srv.URL+"/api/session", "", "", nil)
	if !strings.Contains(body, `"signedIn":true`) {
		t.Fatalf("session status after sign-in: %s", body)
	}
	resp, _ = do(t, c, "POST", e.srv.URL+"/api/logout", "application/json", "{}", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	resp, _ = do(t, c, "GET", e.srv.URL+"/api/account", "", "", nil)
	if resp.StatusCode != 401 {
		t.Fatalf("after logout: %d", resp.StatusCode)
	}
}

func TestWebLoginLockout(t *testing.T) {
	e := newWebEnv(t, "")
	c := newClient(t)
	var last int
	for i := 0; i < failLimit+1; i++ {
		resp, _ := do(t, c, "POST", e.srv.URL+"/api/session", "application/json", `{"username":"x","password":"y"}`, nil)
		last = resp.StatusCode
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("after %d bad logins: %d, want 429", failLimit+1, last)
	}
}

func TestWebCatalogueScrubbedAndCached(t *testing.T) {
	e := newWebEnv(t, "")
	c := signIn(t, e)
	before := e.wp.apiCalls.Load()

	resp, body := do(t, c, "GET", e.srv.URL+"/api/streams?type=vod&category=7", "", "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("streams: %d %s", resp.StatusCode, body)
	}
	if strings.Contains(body, webPass) || strings.Contains(body, "direct_source") {
		t.Fatalf("catalogue leaks the login: %s", body)
	}
	if !strings.Contains(body, `"name":"Film 7"`) || !strings.Contains(body, `"rating":7.5`) {
		t.Fatalf("catalogue content changed: %s", body)
	}
	if !strings.Contains(body, "https://image.tmdb.org/t/p/w300/x.jpg") {
		t.Fatalf("third-party image rewritten: %s", body)
	}
	icon := regexp.MustCompile(`"stream_icon":"(/api/asset/[^"]+)"`).FindStringSubmatch(body)
	if icon == nil {
		t.Fatalf("provider image not rewritten: %s", body)
	}
	etag := resp.Header.Get("ETag")

	resp, _ = do(t, c, "GET", e.srv.URL+"/api/streams?type=vod&category=7", "", "", map[string]string{"If-None-Match": etag})
	if resp.StatusCode != 304 {
		t.Fatalf("revalidation: %d, want 304", resp.StatusCode)
	}
	resp, _ = do(t, c, "GET", e.srv.URL+"/api/streams?type=vod&category=7", "", "", map[string]string{"Accept-Encoding": "gzip"})
	if resp.StatusCode != 200 {
		t.Fatalf("gzip: %d", resp.StatusCode)
	}
	if n := e.wp.apiCalls.Load() - before; n != 1 {
		t.Fatalf("provider called %d times for one cached catalogue, want 1", n)
	}

	resp, body = do(t, c, "GET", e.srv.URL+icon[1], "", "", nil)
	if resp.StatusCode != 200 || body != "JPEG" {
		t.Fatalf("asset: %d %q", resp.StatusCode, body)
	}
	resp, _ = do(t, c, "GET", e.srv.URL+strings.Replace(icon[1], ".", ".x", 1), "", "", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("tampered asset link: %d", resp.StatusCode)
	}
	resp, body = do(t, c, "GET", e.srv.URL+"/api/img?u="+url.QueryEscape(e.wp.panel.URL+"/images/poster.jpg"), "", "", nil)
	if resp.StatusCode != 200 || body != "JPEG" {
		t.Fatalf("img: %d %q", resp.StatusCode, body)
	}
	for _, u := range []string{"http://127.0.0.1:1/x.jpg", "http://192.168.1.1/", e.wp.edge.URL + "/s/movie.mp4"} {
		if resp, _ := do(t, c, "GET", e.srv.URL+"/api/img?u="+url.QueryEscape(u), "", "", nil); resp.StatusCode != 403 {
			t.Errorf("img %s: %d, want 403", u, resp.StatusCode)
		}
	}
	for _, bad := range []string{"/api/streams?type=books", "/api/streams?type=vod&category=1%20OR%201", "/api/vod/abc", "/api/epg/5?limit=999"} {
		resp, _ = do(t, c, "GET", e.srv.URL+bad, "", "", nil)
		if resp.StatusCode != 400 && resp.StatusCode != 404 {
			t.Errorf("%s: %d, want 400/404", bad, resp.StatusCode)
		}
	}
	if e.wp.sawCookie.Load() {
		t.Fatal("the session cookie was sent to the provider")
	}
}

func TestWebPlayMovieSeeks(t *testing.T) {
	e := newWebEnv(t, "")
	c := signIn(t, e)
	resp, body := do(t, c, "GET", e.srv.URL+"/play/movie/1.mp4", "", "", map[string]string{"Range": "bytes=16-31"})
	if resp.StatusCode != 206 || body != "0123456789abcdef" {
		t.Fatalf("range: %d %q", resp.StatusCode, body)
	}
	if e.wp.sawCookie.Load() {
		t.Fatal("the session cookie was sent to the provider")
	}
	resp, _ = do(t, c, "GET", e.srv.URL+"/play/movie/1.mkv", "", "", nil)
	if resp.StatusCode != 404 {
		t.Fatalf("unknown movie: %d", resp.StatusCode)
	}
}

func TestWebLivePlaylistSealed(t *testing.T) {
	e := newWebEnv(t, "")
	c := signIn(t, e)
	resp, body := do(t, c, "GET", e.srv.URL+"/play/live/5.m3u8", "", "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("playlist: %d %s", resp.StatusCode, body)
	}
	edge, _ := url.Parse(e.wp.edge.URL)
	panel, _ := url.Parse(e.wp.panel.URL)
	if strings.Contains(body, webUser) || strings.Contains(body, webPass) || strings.Contains(body, edge.Host) ||
		strings.Contains(body, panel.Host) || strings.Contains(body, "/_u/") {
		t.Fatalf("playlist leaks a login or provider URL:\n%s", body)
	}
	links := regexp.MustCompile(`(/_e/[A-Za-z0-9_-]+/[^\s"]+)`).FindAllString(body, -1)
	if len(links) != 3 {
		t.Fatalf("want 3 sealed links (key + 2 segments), got %d:\n%s", len(links), body)
	}
	want := []string{"KEY", "EDGE SEGMENT 1", "PANEL SEGMENT 2"}
	for i, l := range links {
		resp, got := do(t, c, "GET", e.srv.URL+l, "", "", nil)
		if resp.StatusCode != 200 || got != want[i] {
			t.Errorf("link %d: %d %q, want %q", i, resp.StatusCode, got, want[i])
		}
	}
	// Tampered, other session, no session.
	tampered := strings.Replace(links[1], "/_e/", "/_e/A", 1)
	if resp, _ := do(t, c, "GET", e.srv.URL+tampered, "", "", nil); resp.StatusCode != 403 {
		t.Errorf("tampered link: %d, want 403", resp.StatusCode)
	}
	other := signIn(t, e)
	if resp, _ := do(t, other, "GET", e.srv.URL+links[1], "", "", nil); resp.StatusCode != 403 {
		t.Errorf("another session's link: %d, want 403", resp.StatusCode)
	}
	if resp, _ := do(t, newClient(t), "GET", e.srv.URL+links[1], "", "", nil); resp.StatusCode != 401 {
		t.Errorf("link without a session: %d, want 401", resp.StatusCode)
	}
	// Expired.
	e.web.now = func() time.Time { return time.Now().Add(sealTTL + time.Minute) }
	if resp, _ := do(t, c, "GET", e.srv.URL+links[1], "", "", nil); resp.StatusCode != 403 {
		t.Errorf("expired link: %d, want 403", resp.StatusCode)
	}
}
