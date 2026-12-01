package httpserver

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"
)

// certCheckInterval is how often the TLS certificate files are checked for changes.
const certCheckInterval = time.Minute

// CertReloader serves a TLS certificate loaded from disk and reloads it
// lazily whenever the certificate or key file's modification time changes,
// so renewed certificates take effect without restarting the server.
type CertReloader struct {
	certFile, keyFile string
	log               *slog.Logger
	now               func() time.Time
	checkInterval     time.Duration

	mu      sync.Mutex
	cert    *tls.Certificate
	modTime time.Time
	checked time.Time
}

// CertReloaderOption configures a CertReloader.
type CertReloaderOption func(*CertReloader)

// WithClock overrides the clock used to throttle file-stat checks (defaults to time.Now).
func WithClock(now func() time.Time) CertReloaderOption {
	return func(r *CertReloader) {
		if now != nil {
			r.now = now
		}
	}
}

// WithCheckInterval overrides how often the files are checked (defaults to 1 minute).
func WithCheckInterval(d time.Duration) CertReloaderOption {
	return func(r *CertReloader) {
		if d > 0 {
			r.checkInterval = d
		}
	}
}

// NewCertReloader loads the initial key pair from certFile and keyFile.
func NewCertReloader(certFile, keyFile string, log *slog.Logger, opts ...CertReloaderOption) (*CertReloader, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	r := &CertReloader{
		certFile:      certFile,
		keyFile:       keyFile,
		log:           log,
		now:           time.Now,
		checkInterval: certCheckInterval,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	if err := r.load(r.now()); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *CertReloader) load(now time.Time) error {
	mt, err := latestModTime(r.certFile, r.keyFile)
	if err != nil {
		return fmt.Errorf("http.tls_cert_file/http.tls_key_file: %w", err)
	}
	r.checked = now
	if r.cert != nil && mt.Equal(r.modTime) {
		return nil
	}
	c, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return fmt.Errorf("http.tls_cert_file/http.tls_key_file: %w", err)
	}
	if r.cert != nil {
		r.log.Info("tls certificate reloaded", "cert_file", r.certFile)
	}
	r.cert, r.modTime = &c, mt
	return nil
}

// GetCertificate implements tls.Config.GetCertificate. If a reload fails,
// the previous certificate stays in use and the error is logged.
func (r *CertReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now := r.now(); now.Sub(r.checked) >= r.checkInterval {
		if err := r.load(now); err != nil {
			r.log.Error("tls certificate reload failed; serving the previous one", "error", err.Error())
		}
	}
	if r.cert == nil {
		return nil, errors.New("no tls certificate loaded")
	}
	return r.cert, nil
}

// latestModTime returns the newer modification time of two files.
func latestModTime(a, b string) (time.Time, error) {
	var latest time.Time
	for _, f := range []string{a, b} {
		fi, err := os.Stat(f)
		if err != nil {
			return time.Time{}, err
		}
		if fi.ModTime().After(latest) {
			latest = fi.ModTime()
		}
	}
	return latest, nil
}
