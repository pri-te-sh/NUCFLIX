package main

// Live traffic statistics for the dashboard: requests in flight, recently
// finished requests, throughput history, and where each stream spends its time
// (waiting for the provider or waiting for the player's connection).

import (
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	recentMax = 200 // finished requests kept for the dashboard
	seriesLen = 300 // seconds of throughput history
)

// Flow is one request being served.
type Flow struct {
	id     uint64
	start  time.Time
	ip     string
	method string
	path   string // credentials masked
	kind   string
	how    string // how access was granted: network, login, link, token
	target string // unmasked upstream URL; never sent to the dashboard

	status    atomic.Int64
	ttfb      atomic.Int64 // ns until the provider's response headers
	bytesOut  atomic.Int64 // to the player
	bytesIn   atomic.Int64 // from the provider
	readWait  atomic.Int64 // ns blocked reading from the provider
	writeWait atomic.Int64 // ns blocked writing to the player
	via       atomic.Pointer[string]
	err       atomic.Pointer[string]
}

func (f *Flow) setVia(s string) { f.via.Store(&s) }
func (f *Flow) setErr(s string) { f.err.Store(&s) }

// FlowView is what the dashboard sees of a flow.
type FlowView struct {
	ID       uint64  `json:"id"`
	Start    int64   `json:"start"` // unix ms
	Active   bool    `json:"active"`
	IP       string  `json:"ip"`
	Method   string  `json:"method"`
	Path     string  `json:"path"`
	Kind     string  `json:"kind"`
	How      string  `json:"how,omitempty"`
	Via      string  `json:"via,omitempty"`
	Status   int     `json:"status"`
	Bytes    int64   `json:"bytes"`
	BytesIn  int64   `json:"bytesIn"`
	Ms       int64   `json:"ms"`
	TTFBMs   int64   `json:"ttfbMs"`
	WaitProv float64 `json:"waitProvider"` // share of time blocked on the provider, 0..1
	WaitPlay float64 `json:"waitPlayer"`   // share of time blocked on the player's link, 0..1
	Err      string  `json:"err,omitempty"`
}

func (f *Flow) view(now time.Time, active bool) FlowView {
	el := now.Sub(f.start)
	v := FlowView{
		ID: f.id, Start: f.start.UnixMilli(), Active: active, IP: f.ip, Method: f.method,
		Path: f.path, Kind: f.kind, How: f.how, Status: int(f.status.Load()),
		Bytes: f.bytesOut.Load(), BytesIn: f.bytesIn.Load(), Ms: el.Milliseconds(),
		TTFBMs: time.Duration(f.ttfb.Load()).Milliseconds(),
	}
	if v.Status == 0 && v.Bytes > 0 {
		v.Status = http.StatusOK
	}
	if el > 0 {
		v.WaitProv = min(1, float64(f.readWait.Load())/float64(el))
		v.WaitPlay = min(1, float64(f.writeWait.Load())/float64(el))
	}
	if s := f.via.Load(); s != nil {
		v.Via = *s
	}
	if s := f.err.Load(); s != nil {
		v.Err = *s
	}
	return v
}

// errPlayerClosed is the normal end of most streams, not a fault.
const errPlayerClosed = "player closed the connection"

type bucket struct{ sec, out, in int64 }

type Stats struct {
	start time.Time

	mu       sync.Mutex
	nextID   uint64
	active   map[uint64]*Flow
	recent   []FlowView // ring buffer
	recentAt int
	requests int64
	errors   int64 // 5xx and failed streams
	denied   int64 // 401/403/429
	totalOut int64
	totalIn  int64
	series   [seriesLen]bucket
	lastVOD  string // most recent movie/episode URL that played, for the provider test
}

func newStats() *Stats {
	return &Stats{start: time.Now(), active: map[uint64]*Flow{}}
}

func (s *Stats) begin(ip netip.Addr, method, maskedPath, kind, how, target string) *Flow {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	f := &Flow{id: s.nextID, start: time.Now(), ip: ip.String(), method: method,
		path: maskedPath, kind: kind, how: how, target: target}
	s.active[f.id] = f
	return f
}

func (s *Stats) end(f *Flow) {
	v := f.view(time.Now(), false)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.active, f.id)
	s.push(v)
	if v.Status >= 500 || (v.Err != "" && v.Err != errPlayerClosed && v.Status < 400) {
		s.errors++
	}
	if (f.kind == "movie" || f.kind == "series") && (v.Status == 200 || v.Status == 206) && f.target != "" {
		s.lastVOD = f.target
	}
}

// reject records a request that was refused before reaching the provider.
func (s *Stats) reject(ip netip.Addr, method, maskedPath, kind string, status int, reason string) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.denied++
	s.push(FlowView{ID: s.nextID, Start: now.UnixMilli(), IP: ip.String(), Method: method,
		Path: maskedPath, Kind: kind, Status: status, Err: reason})
}

// push must be called with s.mu held.
func (s *Stats) push(v FlowView) {
	s.requests++
	if len(s.recent) < recentMax {
		s.recent = append(s.recent, v)
		return
	}
	s.recent[s.recentAt] = v
	s.recentAt = (s.recentAt + 1) % recentMax
}

func (s *Stats) add(out, in int64) {
	sec := time.Now().Unix()
	s.mu.Lock()
	b := &s.series[sec%seriesLen]
	if b.sec != sec {
		*b = bucket{sec: sec}
	}
	b.out += out
	b.in += in
	s.totalOut += out
	s.totalIn += in
	s.mu.Unlock()
}

func (s *Stats) lastVODURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastVOD
}

type Point struct {
	T   int64 `json:"t"` // unix seconds
	Out int64 `json:"out"`
	In  int64 `json:"in"`
}

type Totals struct {
	Requests int64 `json:"requests"`
	Errors   int64 `json:"errors"`
	Denied   int64 `json:"denied"`
	BytesOut int64 `json:"bytesOut"`
	BytesIn  int64 `json:"bytesIn"`
}

// snapshot returns active flows (oldest first), recent flows (newest first),
// throughput per second for the last seriesLen seconds, and totals.
func (s *Stats) snapshot() (active, recent []FlowView, series []Point, t Totals) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.active {
		active = append(active, f.view(now, true))
	}
	for i := 0; i < len(s.recent); i++ {
		// Walk the ring from newest to oldest.
		j := (s.recentAt - 1 - i + 2*len(s.recent)) % len(s.recent)
		recent = append(recent, s.recent[j])
	}
	cur := now.Unix()
	for sec := cur - seriesLen; sec < cur; sec++ {
		b := s.series[(sec+seriesLen)%seriesLen]
		p := Point{T: sec}
		if b.sec == sec {
			p.Out, p.In = b.out, b.in
		}
		series = append(series, p)
	}
	t = Totals{Requests: s.requests, Errors: s.errors, Denied: s.denied, BytesOut: s.totalOut, BytesIn: s.totalIn}
	sortFlows(active)
	return
}

func sortFlows(fs []FlowView) {
	for i := 1; i < len(fs); i++ {
		for j := i; j > 0 && fs[j].ID < fs[j-1].ID; j-- {
			fs[j], fs[j-1] = fs[j-1], fs[j]
		}
	}
}

// meterWriter counts bytes sent to the player and the time spent blocked
// sending them (a slow player connection shows up as write time).
type meterWriter struct {
	http.ResponseWriter
	f *Flow
	s *Stats
}

func (m *meterWriter) WriteHeader(code int) {
	m.f.status.Store(int64(code))
	m.ResponseWriter.WriteHeader(code)
}

func (m *meterWriter) Write(b []byte) (int, error) {
	t := time.Now()
	n, err := m.ResponseWriter.Write(b)
	m.f.writeWait.Add(int64(time.Since(t)))
	m.f.bytesOut.Add(int64(n))
	m.s.add(int64(n), 0)
	return n, err
}

func (m *meterWriter) FlushError() error {
	t := time.Now()
	err := http.NewResponseController(m.ResponseWriter).Flush()
	m.f.writeWait.Add(int64(time.Since(t)))
	return err
}

func (m *meterWriter) Unwrap() http.ResponseWriter { return m.ResponseWriter }

// meterReader counts bytes read from the provider and the time spent waiting for them.
type meterReader struct {
	rc io.ReadCloser
	f  *Flow
	s  *Stats
}

func (m *meterReader) Read(b []byte) (int, error) {
	t := time.Now()
	n, err := m.rc.Read(b)
	m.f.readWait.Add(int64(time.Since(t)))
	m.f.bytesIn.Add(int64(n))
	m.s.add(0, int64(n))
	return n, err
}

func (m *meterReader) Close() error { return m.rc.Close() }

// kindOf classifies a request path for the dashboard.
func kindOf(escPath, rawQuery string) string {
	segs := strings.Split(strings.Trim(escPath, "/"), "/")
	switch segs[0] {
	case "movie":
		return "movie"
	case "series":
		return "series"
	case "live":
		return "live"
	case "timeshift":
		return "catch-up"
	case "_u", "hls", "hlsr":
		return "segment"
	case "player_api.php":
		if strings.Contains(rawQuery, "action=") {
			return "catalogue"
		}
		return "login"
	case "get.php":
		return "playlist"
	case "xmltv.php":
		return "guide"
	case "images":
		return "image"
	}
	if len(segs) == 3 && !reservedFirst[segs[0]] && !strings.Contains(segs[0], ".") {
		return "live"
	}
	return "other"
}
