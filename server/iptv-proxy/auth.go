package main

// Login-based access: a request is allowed from any network if it carries the
// username and password of an allowed IPTV line. Xtream clients put these in
// every URL (/movie/USER/PASS/..., player_api.php?username=..&password=..),
// so existing apps work unchanged.
//
// Logins are stored as salted SHA-256 hashes, one per line ("salt:hex").
// Links the proxy writes into playlists that carry no login (segments on edge
// servers) are signed with a per-process HMAC key and expire.

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	failLimit  = 10               // bad attempts allowed per window
	failWindow = 10 * time.Minute // window for counting bad attempts
	banTime    = time.Hour        // lockout after too many bad attempts
	linkTTL    = 12 * time.Hour   // lifetime of signed /_u/ links
)

type loginEntry struct {
	salt string
	hash [32]byte
}

type failRecord struct {
	count       int
	since       time.Time
	bannedUntil time.Time
}

type Auth struct {
	entries []loginEntry
	key     []byte
	now     func() time.Time

	mu    sync.Mutex
	fails map[netip.Addr]*failRecord
}

// HashLogin returns a stored-login line for user and pass.
func HashLogin(user, pass string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	salt := hex.EncodeToString(b)
	h := sha256.Sum256([]byte(salt + user + ":" + pass))
	return salt + ":" + hex.EncodeToString(h[:])
}

func NewAuth(lines []string) (*Auth, error) {
	a := &Auth{now: time.Now, fails: map[netip.Addr]*failRecord{}}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		salt, hx, ok := strings.Cut(line, ":")
		raw, err := hex.DecodeString(hx)
		if !ok || err != nil || len(raw) != 32 || salt == "" {
			return nil, fmt.Errorf("bad login line %q", line)
		}
		var e loginEntry
		e.salt = salt
		copy(e.hash[:], raw)
		a.entries = append(a.entries, e)
	}
	if len(a.entries) == 0 {
		return nil, errors.New("no logins configured")
	}
	a.key = make([]byte, 32)
	if _, err := rand.Read(a.key); err != nil {
		return nil, err
	}
	return a, nil
}

func LoadAuth(path string) (*Auth, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return NewAuth(strings.Split(string(data), "\n"))
}

// Valid reports whether user/pass matches an allowed line.
func (a *Auth) Valid(user, pass string) bool {
	ok := false
	for _, e := range a.entries {
		h := sha256.Sum256([]byte(e.salt + user + ":" + pass))
		if subtle.ConstantTimeCompare(h[:], e.hash[:]) == 1 {
			ok = true
		}
	}
	return ok
}

func (a *Auth) Banned(ip netip.Addr) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.fails[ip]
	return r != nil && a.now().Before(r.bannedUntil)
}

// Fail records a bad attempt and reports whether the address is now locked out.
func (a *Auth) Fail(ip netip.Addr) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if len(a.fails) > 10000 { // keep memory bounded under a scan
		for k, r := range a.fails {
			if now.After(r.bannedUntil) && now.Sub(r.since) > failWindow {
				delete(a.fails, k)
			}
		}
	}
	r := a.fails[ip]
	if r == nil || now.Sub(r.since) > failWindow {
		r = &failRecord{since: now}
		a.fails[ip] = r
	}
	r.count++
	if r.count >= failLimit {
		r.bannedUntil = now.Add(banTime)
		return true
	}
	return false
}

// Bans lists addresses that are locked out now.
func (a *Auth) Bans() []banView {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	out := []banView{}
	for ip, r := range a.fails {
		if now.Before(r.bannedUntil) {
			out = append(out, banView{IP: ip.String(), Until: r.bannedUntil.UnixMilli()})
		}
	}
	return out
}

// Unban lifts a lockout and forgets the address's failed attempts.
func (a *Auth) Unban(ip netip.Addr) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.fails, ip)
}

func (a *Auth) mac(enc, exp string) string {
	m := hmac.New(sha256.New, a.key)
	io.WriteString(m, enc+"."+exp)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:16])
}

// Sign turns an encoded target into "enc.exp.sig".
func (a *Auth) Sign(enc string) string {
	exp := strconv.FormatInt(a.now().Add(linkTTL).Unix(), 10)
	return enc + "." + exp + "." + a.mac(enc, exp)
}

// VerifyLink checks a signed "enc.exp.sig" segment.
func (a *Auth) VerifyLink(seg string) bool {
	parts := strings.Split(seg, ".")
	if len(parts) != 3 {
		return false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || a.now().Unix() > exp {
		return false
	}
	return hmac.Equal([]byte(parts[2]), []byte(a.mac(parts[0], parts[1])))
}

// Path prefixes whose next two segments are the Xtream username and password.
var credPrefixes = map[string]bool{
	"movie": true, "live": true, "series": true, "timeshift": true, "play": true,
}

// reservedFirst lists first path segments that are never a username in the
// short /USER/PASS/ID form.
var reservedFirst = map[string]bool{"_u": true, "_ui": true, "_status": true, "hls": true, "hlsr": true, "images": true}

// credentials extracts an Xtream username and password from a decoded path and query.
func credentials(p string, q url.Values) (user, pass string, ok bool) {
	if u, pw := q.Get("username"), q.Get("password"); u != "" && pw != "" {
		return u, pw, true
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	if len(segs) >= 4 && credPrefixes[segs[0]] {
		return segs[1], segs[2], segs[1] != "" && segs[2] != ""
	}
	if len(segs) == 3 && !reservedFirst[segs[0]] && !strings.Contains(segs[0], ".") {
		return segs[0], segs[1], segs[0] != "" && segs[1] != ""
	}
	return "", "", false
}

// runHashLogin reads a username and a password (one per line) from r and
// prints the line to store in the logins file. Used by install.ps1.
func runHashLogin(r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	var vals []string
	for len(vals) < 2 && sc.Scan() {
		vals = append(vals, strings.TrimRight(sc.Text(), "\r"))
	}
	if len(vals) < 2 || vals[0] == "" || vals[1] == "" {
		return errors.New("expected username and password on two lines")
	}
	_, err := fmt.Fprintln(w, HashLogin(vals[0], vals[1]))
	return err
}
