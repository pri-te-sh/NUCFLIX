package main

import (
	"crypto/tls"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

// HTTPS for one domain name with a free Let's Encrypt certificate. The certificate is
// requested and renewed automatically over the HTTPS port itself (TLS-ALPN-01), so only
// that port has to be reachable from the internet.

func newTLSServer(domain, listen, cacheDir, email string, h http.Handler, logger *log.Logger) (*http.Server, *autocert.Manager) {
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(domain),
		Cache:      autocert.DirCache(cacheDir),
		Email:      email,
	}
	cfg := m.TLSConfig()
	cfg.MinVersion = tls.VersionTLS12
	return &http.Server{
		Addr:              listen,
		Handler:           h,
		TLSConfig:         cfg,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          log.New(certErrors{logger}, "", 0),
	}, m
}

// serveTLS runs the HTTPS listener. If the port is busy or the listener stops, it logs
// that and tries again each minute: HTTPS trouble must never take plain HTTP down.
func serveTLS(srv *http.Server, logger *log.Logger) {
	for {
		err := srv.ListenAndServeTLS("", "")
		if err == http.ErrServerClosed {
			return
		}
		logger.Printf("HTTPS on %s not running: %v (retrying in a minute)", srv.Addr, err)
		time.Sleep(time.Minute)
	}
}

// warmCert fetches the certificate soon after start, so the first visitor doesn't wait
// and the log says straight away whether it worked.
func warmCert(m *autocert.Manager, domain, listen string, logger *log.Logger) {
	time.Sleep(2 * time.Second)
	c, err := m.GetCertificate(&tls.ClientHelloInfo{ServerName: domain, SupportedProtos: []string{"h2", "http/1.1"}})
	if err != nil {
		logger.Printf("TLS certificate for %s not ready: %v (does the name point at the home IP, and does TCP %s reach this PC?)", domain, err, listen)
		return
	}
	if c.Leaf != nil {
		logger.Printf("TLS certificate for %s ready, valid until %s", domain, c.Leaf.NotAfter.Format("2006-01-02"))
	} else {
		logger.Printf("TLS certificate for %s ready", domain)
	}
}

// certErrors keeps certificate problems in the log and drops the handshake noise that
// internet scanners cause on any open HTTPS port.
type certErrors struct{ l *log.Logger }

func (c certErrors) Write(b []byte) (int, error) {
	s := strings.TrimSpace(string(b))
	if strings.Contains(s, "acme") && !strings.Contains(s, "not configured") && !strings.Contains(s, "missing server name") {
		c.l.Printf("TLS %s", s)
	}
	return len(b), nil
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}
