package main

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Over HTTPS, Xtream logins and live playlists point back at https:// on the same host.
func TestHTTPSLinksAndLogin(t *testing.T) {
	fp := newFakeProvider(t)
	p, err := NewProxy(fp.panel.URL, "127.0.0.0/8", "", log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(p)
	t.Cleanup(srv.Close)
	c := srv.Client()
	get := func(path string) string {
		resp, err := c.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}

	var m struct {
		ServerInfo map[string]any `json:"server_info"`
	}
	if err := json.Unmarshal([]byte(get("/player_api.php?username=u&password=p")), &m); err != nil {
		t.Fatal(err)
	}
	if m.ServerInfo["server_protocol"] != "https" {
		t.Errorf("server_protocol = %v, want https", m.ServerInfo["server_protocol"])
	}
	if pl := get("/live/u/p/5.m3u8"); !strings.Contains(pl, "https://"+strings.TrimPrefix(srv.URL, "https://")+"/_u/") {
		t.Errorf("playlist links not https:\n%s", pl)
	}
}

func TestRewriteLoginDefaultPorts(t *testing.T) {
	in := []byte(`{"server_info":{"url":"x","port":"80","server_protocol":"http"}}`)
	for _, tc := range []struct {
		secure         bool
		port, protocol string
	}{{false, "80", "http"}, {true, "443", "https"}} {
		out, ok := rewriteLogin(in, "nucflix.example", tc.secure)
		var m struct {
			ServerInfo map[string]any `json:"server_info"`
		}
		if !ok || json.Unmarshal(out, &m) != nil {
			t.Fatalf("rewrite failed: %s", out)
		}
		if m.ServerInfo["url"] != "nucflix.example" || m.ServerInfo["port"] != tc.port || m.ServerInfo["server_protocol"] != tc.protocol {
			t.Errorf("secure=%v: %v", tc.secure, m.ServerInfo)
		}
	}
}

// With HTTPS on, plain-HTTP visits to the app by its name move to HTTPS; visits by IP,
// and the API, stay as they are.
func TestAppRedirectsToHTTPS(t *testing.T) {
	env := newWebEnv(t, "")
	env.web.httpsBase = "https://nucflix.example"
	c := newClient(t)
	try := func(host, path string) *http.Response {
		req, _ := http.NewRequest("GET", env.srv.URL+path, nil)
		req.Host = host
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if r := try("nucflix.example:47080", "/app/movies?x=1"); r.StatusCode != http.StatusMovedPermanently ||
		r.Header.Get("Location") != "https://nucflix.example/app/movies?x=1" {
		t.Errorf("by name: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if r := try("nucflix.example", "/"); r.StatusCode != http.StatusMovedPermanently {
		t.Errorf("root by name: %d", r.StatusCode)
	}
	if r := try("198.51.100.4:47080", "/app/"); r.StatusCode == http.StatusMovedPermanently {
		t.Errorf("by IP should not redirect")
	}
	if r := try("nucflix.example:47080", "/api/session"); r.StatusCode == http.StatusMovedPermanently {
		t.Errorf("API should not redirect")
	}
}

func TestCertErrorFilter(t *testing.T) {
	var b strings.Builder
	w := certErrors{log.New(&b, "", 0)}
	io.WriteString(w, "http: TLS handshake error from 1.2.3.4:5: EOF\n")
	io.WriteString(w, `http: TLS handshake error from 1.2.3.4:5: acme/autocert: host "x" not configured in HostWhitelist`+"\n")
	io.WriteString(w, "http: TLS handshake error from 1.2.3.4:5: acme/autocert: missing server name\n")
	io.WriteString(w, "http: TLS handshake error: acme: authorization error: 403 urn:ietf:params:acme:error:unauthorized\n")
	if got := b.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "unauthorized") {
		t.Errorf("filter kept:\n%s", got)
	}
}

// The HTTPS server answers Let's Encrypt's TLS-ALPN-01 check and refuses old TLS.
func TestTLSServerConfig(t *testing.T) {
	srv, _ := newTLSServer("nucflix.example", ":0", t.TempDir(), "", http.NotFoundHandler(), log.New(io.Discard, "", 0))
	cfg := srv.TLSConfig
	if cfg.MinVersion != tls.VersionTLS12 || cfg.GetCertificate == nil || !strings.Contains(strings.Join(cfg.NextProtos, ","), "acme-tls/1") {
		t.Errorf("TLS config: min %x protos %v", cfg.MinVersion, cfg.NextProtos)
	}
}

// A busy HTTPS port is logged, not fatal.
func TestServeTLSBusyPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var b syncBuf
	srv, _ := newTLSServer("nucflix.example", ln.Addr().String(), t.TempDir(), "", http.NotFoundHandler(), log.New(io.Discard, "", 0))
	go serveTLS(srv, log.New(&b, "", 0))
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(b.String(), "not running") {
		if time.Now().After(deadline) {
			t.Fatalf("no log line; got %q", b.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
