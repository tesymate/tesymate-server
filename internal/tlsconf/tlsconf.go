// Package tlsconf builds the optional built-in HTTPS configuration.
//
// Most installs terminate TLS in a reverse proxy, Tailscale or Cloudflare Tunnel. For owners
// who have none of those, the server can serve HTTPS itself:
//
//   - TLS_DOMAIN: certificates from Let's Encrypt, obtained and renewed automatically with the
//     TLS-ALPN-01 challenge, so only port 443 has to reach the container (no port 80).
//   - TLS_CERT_FILE / TLS_KEY_FILE: a certificate you manage yourself (certbot, Synology,
//     a corporate CA). The files are re-read when they change, so renewals need no restart.
package tlsconf

import (
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

type Options struct {
	Domains  []string
	Email    string
	CertFile string
	KeyFile  string
	// CacheDir stores issued certificates and the ACME account key. It must survive restarts,
	// otherwise every restart requests a new certificate and hits Let's Encrypt rate limits.
	CacheDir string
}

// Enabled reports whether any built-in TLS mode is configured.
func (o Options) Enabled() bool {
	return len(o.Domains) > 0 || o.CertFile != "" || o.KeyFile != ""
}

// Config returns the server TLS configuration, or nil when built-in TLS is disabled.
func Config(o Options) (*tls.Config, error) {
	switch {
	case !o.Enabled():
		return nil, nil
	case o.CertFile != "" || o.KeyFile != "":
		if o.CertFile == "" || o.KeyFile == "" {
			return nil, errors.New("tls: set both TLS_CERT_FILE and TLS_KEY_FILE")
		}
		if len(o.Domains) > 0 {
			return nil, errors.New("tls: use either TLS_DOMAIN or TLS_CERT_FILE/TLS_KEY_FILE, not both")
		}
		r := &fileReloader{certFile: o.CertFile, keyFile: o.KeyFile}
		if _, err := r.load(); err != nil {
			return nil, err
		}
		return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: r.getCertificate}, nil
	default:
		if err := os.MkdirAll(o.CacheDir, 0o700); err != nil {
			return nil, fmt.Errorf("tls: certificate cache %s is not writable (mount a volume there): %w", o.CacheDir, err)
		}
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(o.Domains...),
			Cache:      autocert.DirCache(o.CacheDir),
			Email:      o.Email,
		}
		c := m.TLSConfig() // includes the acme-tls/1 protocol for the TLS-ALPN-01 challenge
		c.MinVersion = tls.VersionTLS12
		return c, nil
	}
}

// fileReloader serves a certificate from disk and picks up renewed files without a restart.
type fileReloader struct {
	certFile, keyFile string

	mu      sync.Mutex
	cert    *tls.Certificate
	modTime time.Time
	checked time.Time
}

func (r *fileReloader) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.checked) < time.Minute && r.cert != nil {
		return r.cert, nil
	}
	r.checked = time.Now()
	if fi, err := os.Stat(r.certFile); err == nil && !fi.ModTime().After(r.modTime) && r.cert != nil {
		return r.cert, nil
	}
	c, err := r.loadLocked()
	if err != nil && r.cert != nil {
		return r.cert, nil // keep serving the previous certificate during a half-written renewal
	}
	return c, err
}

func (r *fileReloader) load() (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.loadLocked()
}

func (r *fileReloader) loadLocked() (*tls.Certificate, error) {
	c, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return nil, fmt.Errorf("tls: loading %s: %w", filepath.Base(r.certFile), err)
	}
	if fi, err := os.Stat(r.certFile); err == nil {
		r.modTime = fi.ModTime()
	}
	r.cert = &c
	return r.cert, nil
}
