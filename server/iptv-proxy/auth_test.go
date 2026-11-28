package main

import (
	"bytes"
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

// newAuthProxy builds a proxy that allows NO networks, only the login u/p.
func newAuthProxy(t *testing.T, upstream string) (*httptest.Server, *Proxy) {
	t.Helper()
	p, err := NewProxy(upstream, "", "", log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if p.auth, err = NewAuth([]string{"# comment", HashLogin("u", "p"), ""}); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(p)
	t.Cleanup(s.Close)
	return s, p
}

func post(t *testing.T, rawURL string, form url.Values) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Post(rawURL, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestHashLoginRoundTrip(t *testing.T) {
	line := HashLogin("alice", "s3cr:et/pw")
	if strings.Contains(line, "alice") || strings.Contains(line, "s3cr") {
		t.Fatalf("stored line reveals the login: %s", line)
	}
	a, err := NewAuth([]string{line})
	if err != nil {
		t.Fatal(err)
	}
	if !a.Valid("alice", "s3cr:et/pw") || a.Valid("alice", "wrong") || a.Valid("bob", "s3cr:et/pw") {
		t.Error("Valid gave the wrong answer")
	}
	var out bytes.Buffer
	if err := runHashLogin(strings.NewReader("alice\r\ns3cr:et/pw\r\n"), &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := NewAuth([]string{out.String()}); b == nil || !b.Valid("alice", "s3cr:et/pw") {
		t.Error("-hash-login output does not verify")
	}
	if _, err := NewAuth([]string{"", "# only comments"}); err == nil {
		t.Error("empty logins file should be an error")
	}
}

func TestCredentialsExtraction(t *testing.T) {
	cases := []struct {
		path, query string
		user, pass  string
		ok          bool
	}{
		{"/movie/u/p/1.mkv", "", "u", "p", true},
		{"/live/u/p/5.ts", "", "u", "p", true},
		{"/series/u/p/9.mp4", "", "u", "p", true},
		{"/timeshift/u/p/60/2026-11-28:10-00/5.ts", "", "u", "p", true},
		{"/u/p/77", "", "u", "p", true},
		{"/player_api.php", "username=u&password=p&action=get_vod_streams", "u", "p", true},
		{"/get.php", "username=u&password=p&type=m3u_plus", "u", "p", true},
		{"/player_api.php", "", "", "", false},
		{"/hlsr/tok123/6/seg1.ts", "", "", "", false},
		{"/_u/abc/seg1.ts", "", "", "", false},
		{"/", "", "", "", false},
	}
	for _, c := range cases {
		q, _ := url.ParseQuery(c.query)
		u, p, ok := credentials(c.path, q)
		if u != c.user || p != c.pass || ok != c.ok {
			t.Errorf("credentials(%q, %q) = %q %q %v", c.path, c.query, u, p, ok)
		}
	}
}

func TestLoginAllowsAnyNetwork(t *testing.T) {
	fp := newFakeProvider(t)
	px, _ := newAuthProxy(t, fp.panel.URL)

	if resp, body := get(t, px.URL+"/movie/u/p/1.mkv", nil); resp.StatusCode != 200 || !bytes.Equal(body, movie) {
		t.Errorf("good login: status %d, %d bytes", resp.StatusCode, len(body))
	}
	if resp, _ := get(t, px.URL+"/movie/u/p/1.mkv", map[string]string{"Range": "bytes=10-19"}); resp.StatusCode != 206 {
		t.Errorf("seek with good login: status %d", resp.StatusCode)
	}
	if resp, _ := get(t, px.URL+"/movie/u/WRONG/1.mkv", nil); resp.StatusCode != 401 {
		t.Errorf("wrong password: status %d, want 401", resp.StatusCode)
	}
	if resp, _ := get(t, px.URL+"/player_api.php", nil); resp.StatusCode != 401 {
		t.Errorf("no login: status %d, want 401", resp.StatusCode)
	}

	// Login in the query: allowed, and server_info still rewritten.
	resp, body := get(t, px.URL+"/player_api.php?username=u&password=p", nil)
	var m struct {
		ServerInfo map[string]any `json:"server_info"`
	}
	if resp.StatusCode != 200 || json.Unmarshal(body, &m) != nil || m.ServerInfo["port"] == "80" {
		t.Errorf("login via query: status %d body %s", resp.StatusCode, body)
	}

	// Login in a POST body: checked by the proxy AND forwarded to the provider.
	resp, body = post(t, px.URL+"/player_api.php", url.Values{"username": {"u"}, "password": {"p"}})
	if resp.StatusCode != 200 || !strings.Contains(string(body), "server_info") {
		t.Errorf("login via POST: status %d body %s", resp.StatusCode, body)
	}
	if resp, _ := post(t, px.URL+"/player_api.php", url.Values{"username": {"u"}, "password": {"x"}}); resp.StatusCode != 401 {
		t.Errorf("wrong POST login: status %d, want 401", resp.StatusCode)
	}

	// Health check stays open but hides the upstream.
	resp, body = get(t, px.URL+"/_status", nil)
	if resp.StatusCode != 200 || strings.Contains(string(body), "upstream") {
		t.Errorf("status page for unknown client: %d %q", resp.StatusCode, body)
	}
}

func TestSignedLinksInPlaylists(t *testing.T) {
	fp := newFakeProvider(t)
	px, p := newAuthProxy(t, fp.panel.URL)

	for _, tc := range []struct{ playlist, want string }{
		{"/live/u/p/5.m3u8", "SEGMENT /hls/5/seg1.ts"}, // segments on an edge host
		{"/live/u/p/6.m3u8", "PANEL SEGMENT"},          // segments on the panel, no login in path
	} {
		_, body := get(t, px.URL+tc.playlist, nil)
		var seg string
		for _, line := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(line, px.URL+"/_u/") {
				seg = line
				break
			}
		}
		if seg == "" {
			t.Fatalf("%s: no signed segment link in:\n%s", tc.playlist, body)
		}
		if r, b := get(t, seg, nil); r.StatusCode != 200 || string(b) != tc.want {
			t.Errorf("%s: signed segment: status %d body %q", tc.playlist, r.StatusCode, b)
		}

		// Tampering with the signature, or using an unsigned link, is refused.
		enc := encodedTarget(strings.TrimPrefix(seg, px.URL+"/_u/"))
		if r, _ := get(t, px.URL+"/_u/"+enc+"/x.ts", nil); r.StatusCode != 401 {
			t.Errorf("unsigned link: status %d, want 401", r.StatusCode)
		}
		if r, _ := get(t, seg[:len(seg)-12]+"AAAA"+seg[len(seg)-8:], nil); r.StatusCode != 401 {
			t.Errorf("tampered link: status %d, want 401", r.StatusCode)
		}
	}

	// Links expire.
	_, body := get(t, px.URL+"/live/u/p/5.m3u8", nil)
	var seg string
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, px.URL+"/_u/") {
			seg = line
		}
	}
	p.auth.now = func() time.Time { return time.Now().Add(linkTTL + time.Minute) }
	if r, _ := get(t, seg, nil); r.StatusCode != 401 {
		t.Errorf("expired link: status %d, want 401", r.StatusCode)
	}
}

func TestLockoutAfterFailedLogins(t *testing.T) {
	fp := newFakeProvider(t)
	px, p := newAuthProxy(t, fp.panel.URL)

	for i := 0; i < failLimit; i++ {
		if r, _ := get(t, px.URL+"/movie/u/guess/1.mkv", nil); r.StatusCode != 401 {
			t.Fatalf("attempt %d: status %d, want 401", i, r.StatusCode)
		}
	}
	if r, _ := get(t, px.URL+"/movie/u/p/1.mkv", nil); r.StatusCode != 429 {
		t.Errorf("after %d failures even a good login should be locked out, got %d", failLimit, r.StatusCode)
	}
	p.auth.now = func() time.Time { return time.Now().Add(banTime + time.Minute) }
	if r, _ := get(t, px.URL+"/movie/u/p/1.mkv", nil); r.StatusCode != 200 {
		t.Errorf("after the lockout expires: status %d, want 200", r.StatusCode)
	}

	// Allowed networks are never locked out.
	p.allow = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	p.auth.now = time.Now
	for i := 0; i < failLimit+2; i++ {
		get(t, px.URL+"/movie/u/guess/1.mkv", nil)
	}
	if r, _ := get(t, px.URL+"/movie/u/p/1.mkv", nil); r.StatusCode != 200 {
		t.Errorf("allowed network: status %d, want 200", r.StatusCode)
	}
}
