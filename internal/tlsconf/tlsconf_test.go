package tlsconf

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
	"slices"
	"testing"
	"time"
)

func writePair(t *testing.T, dir, cn string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func leafCN(t *testing.T, raw []byte) string {
	t.Helper()
	c, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c.Subject.CommonName
}

func TestDisabled(t *testing.T) {
	c, err := Config(Options{})
	if err != nil || c != nil {
		t.Fatalf("want nil config, got %v, %v", c, err)
	}
}

func TestInvalidCombinations(t *testing.T) {
	for _, o := range []Options{
		{CertFile: "a.pem"},
		{KeyFile: "a.pem"},
		{CertFile: "a.pem", KeyFile: "b.pem", Domains: []string{"x.example.com"}},
	} {
		if _, err := Config(o); err == nil {
			t.Errorf("%+v: want error", o)
		}
	}
}

func TestCertFilesReload(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writePair(t, dir, "one.example.com")
	c, err := Config(Options{CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.GetCertificate(nil)
	if err != nil || leafCN(t, got.Certificate[0]) != "one.example.com" {
		t.Fatalf("first load: %v", err)
	}

	r := &fileReloader{certFile: certFile, keyFile: keyFile}
	if _, err := r.load(); err != nil {
		t.Fatal(err)
	}
	writePair(t, dir, "two.example.com") // simulate a renewal
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(certFile, future, future); err != nil {
		t.Fatal(err)
	}
	r.checked = time.Time{} // skip the once-a-minute check interval
	got, err = r.getCertificate(nil)
	if err != nil || leafCN(t, got.Certificate[0]) != "two.example.com" {
		t.Fatalf("reload: %v", err)
	}
}

func TestAutocertConfig(t *testing.T) {
	c, err := Config(Options{Domains: []string{"api.example.com"}, CacheDir: filepath.Join(t.TempDir(), "certs")})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(c.NextProtos, "acme-tls/1") {
		t.Errorf("TLS-ALPN-01 protocol missing: %v", c.NextProtos)
	}
}
