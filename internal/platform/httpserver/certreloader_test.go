package httpserver_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/platform/httpserver"
)

func writeSelfSigned(t *testing.T, dir, cn string) (certPath, keyPath string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	certPath = filepath.Join(dir, "cert.pem")
	keyPath = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestCertReloaderReloadsAndFallsBack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certPath, keyPath := writeSelfSigned(t, dir, "first.example")

	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	r, err := httpserver.NewCertReloader(certPath, keyPath, nil, httpserver.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	c1, err := r.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf1, err := x509.ParseCertificate(c1.Certificate[0])
	if err != nil || leaf1.Subject.CommonName != "first.example" {
		t.Fatalf("first cert CN = %q (%v)", leaf1.Subject.CommonName, err)
	}

	// Replace with a new cert and bump mtime; before interval passes, cached cert stays.
	writeSelfSigned(t, dir, "second.example")
	future := time.Now().Add(10 * time.Second)
	_ = os.Chtimes(certPath, future, future)
	_ = os.Chtimes(keyPath, future, future)

	cStill, err := r.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	leafStill, _ := x509.ParseCertificate(cStill.Certificate[0])
	if leafStill.Subject.CommonName != "first.example" {
		t.Errorf("reloaded before interval: CN = %q", leafStill.Subject.CommonName)
	}

	// Advance clock past check interval: reloads second cert.
	now = now.Add(2 * time.Minute)
	c2, err := r.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf2, _ := x509.ParseCertificate(c2.Certificate[0])
	if leaf2.Subject.CommonName != "second.example" {
		t.Errorf("after reload: CN = %q, want second.example", leaf2.Subject.CommonName)
	}

	// Corrupt the cert file and advance clock: serves previous cert cleanly.
	_ = os.WriteFile(certPath, []byte("not pem"), 0o600)
	_ = os.Chtimes(certPath, future.Add(10*time.Second), future.Add(10*time.Second))
	now = now.Add(2 * time.Minute)
	cFallback, err := r.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	leafFallback, _ := x509.ParseCertificate(cFallback.Certificate[0])
	if leafFallback.Subject.CommonName != "second.example" {
		t.Errorf("fallback cert CN = %q, want second.example", leafFallback.Subject.CommonName)
	}
}
