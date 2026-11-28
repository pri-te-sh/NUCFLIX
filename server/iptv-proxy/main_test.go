package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

var movie = bytes.Repeat([]byte("0123456789abcdef"), 64*1024) // 1 MiB

// fakeProvider mimics an Xtream panel that redirects streams to a separate edge host.
type fakeProvider struct {
	panel, edge *httptest.Server
	lastHeaders http.Header
}

func newFakeProvider(t *testing.T) *fakeProvider {
	fp := &fakeProvider{}
	fp.edge = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fp.lastHeaders = r.Header.Clone()
		switch r.URL.Path {
		case "/stream/movie.mkv":
			if r.URL.Query().Get("token") != "abc" {
				http.Error(w, "no token", 403)
				return
			}
			w.Header().Set("Content-Type", "video/x-matroska")
			http.ServeContent(w, r, "movie.mkv", time.Time{}, bytes.NewReader(movie))
		case "/hls/5/index.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXT-X-VERSION:3\n"+
				"#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n"+
				"#EXTINF:10,\nseg1.ts\n"+
				"#EXTINF:10,\n"+fp.edge.URL+"/hls/5/seg2.ts?t=1\n")
		case "/hls/5/seg1.ts", "/hls/5/seg2.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			io.WriteString(w, "SEGMENT "+r.URL.Path)
		default:
			http.NotFound(w, r)
		}
	}))
	fp.panel = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fp.lastHeaders = r.Header.Clone()
		switch {
		case r.URL.Path == "/movie/u/p/1.mkv":
			http.Redirect(w, r, fp.edge.URL+"/stream/movie.mkv?token=abc", http.StatusFound)
		case r.URL.Path == "/live/u/p/5.m3u8":
			http.Redirect(w, r, fp.edge.URL+"/hls/5/index.m3u8", http.StatusFound)
		case r.URL.Path == "/player_api.php" && r.URL.Query().Get("action") == "":
			r.ParseForm() // login may arrive in the query or a POST body
			if r.Form.Get("username") != "u" || r.Form.Get("password") != "p" {
				http.Error(w, "bad login", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"user_info":{"auth":1,"max_connections":"1"},"server_info":{"url":"provider.example","port":"80","https_port":"443","server_protocol":"http","timestamp_now":1764300000}}`)
		case r.URL.Path == "/player_api.php":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `[{"name":"No file type","stream_id":9},`+
				strings.Repeat(`{"name":"Some Movie","stream_id":1,"container_extension":"mkv"},`, 2000)+`{"name":"last"}]`)
		case r.URL.Path == "/live/u/p/6.m3u8": // playlist on the panel itself, segments without a login
			w.Header().Set("Content-Type", "application/x-mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXTINF:10,\n/hlsr/tok123/6/seg1.ts\n")
		case r.URL.Path == "/hlsr/tok123/6/seg1.ts":
			io.WriteString(w, "PANEL SEGMENT")
		case r.URL.Path == "/get.php":
			w.Header().Set("Content-Type", "audio/x-mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXTINF:-1,Channel\n"+fp.panel.URL+"/u/p/77\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() { fp.panel.Close(); fp.edge.Close() })
	return fp
}

func newTestProxy(t *testing.T, upstream, allow, token string) *httptest.Server {
	p, err := NewProxy(upstream, allow, token, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(p)
	t.Cleanup(s.Close)
	return s
}

func get(t *testing.T, rawURL string, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("GET", rawURL, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	// Use a transport that does not add or undo gzip on its own.
	resp, err := (&http.Transport{DisableCompression: true}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestMovieFollowsRedirectAndSeeks(t *testing.T) {
	fp := newFakeProvider(t)
	px := newTestProxy(t, fp.panel.URL, "127.0.0.0/8", "")

	resp, body := get(t, px.URL+"/movie/u/p/1.mkv", map[string]string{"User-Agent": "IPTVSmartersPlayer/3.0"})
	if resp.StatusCode != 200 || !bytes.Equal(body, movie) {
		t.Fatalf("full GET: status %d, %d bytes", resp.StatusCode, len(body))
	}
	if ua := fp.lastHeaders.Get("User-Agent"); ua != "IPTVSmartersPlayer/3.0" {
		t.Errorf("User-Agent not forwarded, got %q", ua)
	}

	resp, body = get(t, px.URL+"/movie/u/p/1.mkv", map[string]string{
		"Range": "bytes=1000-1999", "X-Forwarded-For": "198.51.100.65"})
	if resp.StatusCode != 206 || !bytes.Equal(body, movie[1000:2000]) {
		t.Fatalf("range GET: status %d, %d bytes", resp.StatusCode, len(body))
	}
	if cr := resp.Header.Get("Content-Range"); cr != "bytes 1000-1999/1048576" {
		t.Errorf("Content-Range = %q", cr)
	}
	if v := fp.lastHeaders.Get("X-Forwarded-For"); v != "" {
		t.Errorf("X-Forwarded-For leaked to provider: %q", v)
	}
}

func TestHLSPlaylistRewritten(t *testing.T) {
	fp := newFakeProvider(t)
	px := newTestProxy(t, fp.panel.URL, "127.0.0.0/8", "")

	resp, body := get(t, px.URL+"/live/u/p/5.m3u8", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	pl := string(body)
	if strings.Contains(pl, fp.edge.URL) {
		t.Fatalf("playlist still points at the edge server:\n%s", pl)
	}
	var segs []string
	for _, line := range strings.Split(pl, "\n") {
		if strings.HasPrefix(line, px.URL+"/_u/") {
			segs = append(segs, line)
		}
	}
	if len(segs) != 2 || !strings.Contains(pl, `URI="`+px.URL+`/_u/`) {
		t.Fatalf("expected 2 proxied segments and a proxied key:\n%s", pl)
	}
	if !strings.HasSuffix(segs[0], "/seg1.ts") {
		t.Errorf("segment URL lost its file-name hint: %s", segs[0])
	}
	for i, want := range []string{"SEGMENT /hls/5/seg1.ts", "SEGMENT /hls/5/seg2.ts"} {
		r, b := get(t, segs[i], nil)
		if r.StatusCode != 200 || string(b) != want {
			t.Errorf("segment %d: status %d body %q", i, r.StatusCode, b)
		}
	}
}

func TestLoginServerInfoRewritten(t *testing.T) {
	fp := newFakeProvider(t)
	px := newTestProxy(t, fp.panel.URL, "127.0.0.0/8", "")
	pu, _ := url.Parse(px.URL)

	_, body := get(t, px.URL+"/player_api.php?username=u&password=p", nil)
	var m struct {
		ServerInfo map[string]any `json:"server_info"`
		UserInfo   map[string]any `json:"user_info"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("bad JSON %s: %v", body, err)
	}
	if m.ServerInfo["url"] != pu.Hostname() || m.ServerInfo["port"] != pu.Port() {
		t.Errorf("server_info not rewritten: %v", m.ServerInfo)
	}
	if m.UserInfo["max_connections"] != "1" {
		t.Errorf("user_info changed: %v", m.UserInfo)
	}
}

func TestCatalogueGzipped(t *testing.T) {
	fp := newFakeProvider(t)
	px := newTestProxy(t, fp.panel.URL, "127.0.0.0/8", "")

	resp, body := get(t, px.URL+"/player_api.php?username=u&password=p&action=get_vod_streams",
		map[string]string{"Accept-Encoding": "gzip"})
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("catalogue not gzipped")
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if !json.Valid(plain) || len(body) >= len(plain)/4 {
		t.Errorf("gzip result: valid=%v compressed=%d plain=%d", json.Valid(plain), len(body), len(plain))
	}
}

func TestM3UListRewritten(t *testing.T) {
	fp := newFakeProvider(t)
	px := newTestProxy(t, fp.panel.URL, "127.0.0.0/8", "")
	_, body := get(t, px.URL+"/get.php?username=u&password=p&type=m3u_plus", nil)
	if !strings.Contains(string(body), px.URL+"/u/p/77") || strings.Contains(string(body), fp.panel.URL) {
		t.Errorf("M3U not rewritten:\n%s", body)
	}
}

func TestAccessControl(t *testing.T) {
	fp := newFakeProvider(t)

	denied := newTestProxy(t, fp.panel.URL, "198.51.100.0/24", "")
	if resp, body := get(t, denied.URL+"/movie/u/p/1.mkv", nil); resp.StatusCode != 403 ||
		!strings.Contains(string(body), "127.0.0.1") {
		t.Errorf("non-allowed client: status %d body %q", resp.StatusCode, body)
	}

	tok := newTestProxy(t, fp.panel.URL, "198.51.100.0/24", "s3cret")
	if resp, _ := get(t, tok.URL+"/s3cret/movie/u/p/1.mkv", nil); resp.StatusCode != 200 {
		t.Errorf("token path: status %d", resp.StatusCode)
	}
	resp, body := get(t, tok.URL+"/s3cret/live/u/p/5.m3u8", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), tok.URL+"/s3cret/_u/") {
		t.Errorf("token prefix missing from rewritten playlist:\n%s", body)
	}
	if resp, _ := get(t, tok.URL+"/wrong/movie/u/p/1.mkv", nil); resp.StatusCode != 403 {
		t.Errorf("wrong token: status %d", resp.StatusCode)
	}
}

func TestStatusAndMasking(t *testing.T) {
	fp := newFakeProvider(t)
	px := newTestProxy(t, fp.panel.URL, "127.0.0.0/8", "")
	if resp, body := get(t, px.URL+"/_status", nil); resp.StatusCode != 200 || !strings.Contains(string(body), "ok") {
		t.Errorf("status page: %d %q", resp.StatusCode, body)
	}

	cases := map[string]string{
		"/movie/alice/pw123/1.mkv":                      "/movie/***/***/1.mkv",
		"/alice/pw123/77":                               "/***/***/77",
		"/player_api.php?username=alice&password=pw123": "/player_api.php?password=%2A%2A%2A&username=%2A%2A%2A",
	}
	for in, want := range cases {
		p, q, _ := strings.Cut(in, "?")
		if got := maskPath(p, q); got != want {
			t.Errorf("maskPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClientIPIgnoresForwardedHeaders(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "[::ffff:198.51.100.65]:5555"
	r.Header.Set("X-Forwarded-For", "8.8.8.8")
	if got := clientIP(r); got != netip.MustParseAddr("198.51.100.65") {
		t.Errorf("clientIP = %v", got)
	}
}
