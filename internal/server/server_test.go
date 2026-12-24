// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// writeCert writes a self-signed certificate for 127.0.0.1 with the given
// common name and returns the PEM of the certificate.
func writeCert(t *testing.T, dir, cn string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	// Key first: a reload between the two writes sees a pair that does not
	// match, which is the half-written case the reloader must survive.
	if err := os.WriteFile(filepath.Join(dir, "tls.key"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tls.crt"), certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPEM
}

func servedCN(t *testing.T, r *CertReloader) string {
	t.Helper()
	c, err := r.GetCertificate(nil)
	if err != nil || c == nil {
		t.Fatalf("no certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf.Subject.CommonName
}

func TestCertReloaderLoadsAndPicksUpRenewal(t *testing.T) {
	dir := t.TempDir()
	writeCert(t, dir, "first")
	r, err := NewCertReloader(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if got := servedCN(t, r); got != "first" {
		t.Fatalf("serving %q, want first", got)
	}
	if changed, err := r.Reload(); changed || err != nil {
		t.Fatalf("unchanged files: changed=%v err=%v", changed, err)
	}
	writeCert(t, dir, "second")
	if changed, err := r.Reload(); !changed || err != nil {
		t.Fatalf("renewed files: changed=%v err=%v", changed, err)
	}
	if got := servedCN(t, r); got != "second" {
		t.Fatalf("serving %q, want second", got)
	}
}

func TestCertReloaderKeepsOldCertificateWhenNewOneIsBad(t *testing.T) {
	dir := t.TempDir()
	writeCert(t, dir, "good")
	crt, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	r, err := NewCertReloader(crt, key, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(crt, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.Reload(); changed || err == nil {
		t.Fatalf("bad file: changed=%v err=%v, want an error", changed, err)
	}
	if got := servedCN(t, r); got != "good" {
		t.Fatalf("serving %q after a bad reload, want good", got)
	}
	// The same bad file is reported once, not on every poll.
	if changed, err := r.Reload(); changed || err != nil {
		t.Fatalf("same bad file again: changed=%v err=%v", changed, err)
	}
	// A missing file is an error and still keeps the old certificate.
	os.Remove(key)
	if _, err := r.Reload(); err == nil {
		t.Fatal("missing key: want an error")
	}
	if got := servedCN(t, r); got != "good" {
		t.Fatalf("serving %q after the key vanished, want good", got)
	}
}

func TestNewCertReloaderFailsOnBadPair(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewCertReloader(filepath.Join(dir, "none.crt"), filepath.Join(dir, "none.key"), quiet()); err == nil {
		t.Fatal("want an error for missing files")
	}
}

func TestUpstreamClient(t *testing.T) {
	if _, err := UpstreamClient(""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := UpstreamClient(filepath.Join(dir, "missing.pem")); err == nil {
		t.Fatal("missing CA file: want an error")
	}
	empty := filepath.Join(dir, "empty.pem")
	os.WriteFile(empty, []byte("nothing here"), 0o600)
	if _, err := UpstreamClient(empty); err == nil {
		t.Fatal("CA file without certificates: want an error")
	}
	writeCert(t, dir, "ca")
	c, err := UpstreamClient(filepath.Join(dir, "tls.crt"))
	if err != nil {
		t.Fatal(err)
	}
	tr := c.Transport.(*http.Transport)
	if tr.ForceAttemptHTTP2 || tr.TLSNextProto == nil || !tr.DisableCompression {
		t.Fatal("upstream client must stay on HTTP/1.1 without compression")
	}
}

// fakeUpstream is a registry that needs no token: /v2/ answers 200.
func fakeUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/":
			w.Write([]byte("{}"))
		case "/v2/real/app/manifests/v1":
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Write([]byte(`{"schemaVersion":2}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func writeConfig(t *testing.T, dir, upstream string) string {
	t.Helper()
	path := filepath.Join(dir, "config.json")
	body := `{"upstream":"` + upstream + `","allowAnonymous":true,"virtualRepos":{"virt":["real"]}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type running struct {
	registry, admin string
	cancel          context.CancelFunc
	done            chan error
}

func start(t *testing.T, o Options) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{cancel: cancel, done: make(chan error, 1)}
	ready := make(chan struct{})
	o.Log = quiet()
	o.Version = "test"
	o.ShutdownGrace = 5 * time.Second
	o.OnListen = func(reg, admin net.Addr) {
		r.registry = reg.String()
		if admin != nil {
			r.admin = admin.String()
		}
		close(ready)
	}
	go func() { r.done <- Run(ctx, o) }()
	select {
	case <-ready:
	case err := <-r.done:
		cancel()
		t.Fatalf("Run ended before listening: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("Run did not start listening")
	}
	t.Cleanup(cancel)
	return r
}

func get(t *testing.T, c *http.Client, url string) (int, string) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRunServesBothPortsAndShutsDownCleanly(t *testing.T) {
	up := fakeUpstream(t)
	dir := t.TempDir()
	r := start(t, Options{
		InstanceName: "main", Listen: "127.0.0.1:0", AdminListen: "127.0.0.1:0",
		ConfigPath: writeConfig(t, dir, up.URL),
	})
	c := &http.Client{Timeout: 5 * time.Second}

	if code, body := get(t, c, "http://"+r.registry+"/v2/virt/app/manifests/v1"); code != 200 || !strings.Contains(body, "schemaVersion") {
		t.Fatalf("manifest through the registry port: %d %q", code, body)
	}
	if code, _ := get(t, c, "http://"+r.admin+"/readyz"); code != 200 {
		t.Fatalf("readyz = %d", code)
	}
	if code, _ := get(t, c, "http://"+r.admin+"/healthz"); code != 200 {
		t.Fatalf("healthz = %d", code)
	}
	if code, body := get(t, c, "http://"+r.admin+"/metrics"); code != 200 || !strings.Contains(body, `proxy="main"`) {
		t.Fatalf("metrics = %d, instance label missing", code)
	}
	// Metrics and readiness stay off the registry port when an admin port exists.
	if code, _ := get(t, c, "http://"+r.registry+"/metrics"); code != 404 {
		t.Fatalf("metrics on the registry port = %d, want 404", code)
	}

	// Readiness follows the upstream registry.
	up.Close()
	if code, _ := get(t, c, "http://"+r.admin+"/readyz"); code != 503 {
		t.Fatalf("readyz with upstream down = %d, want 503", code)
	}

	r.cancel()
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatalf("clean shutdown returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestRunWithoutAdminPortServesEverythingOnOnePort(t *testing.T) {
	up := fakeUpstream(t)
	r := start(t, Options{Listen: "127.0.0.1:0", ConfigPath: writeConfig(t, t.TempDir(), up.URL)})
	c := &http.Client{Timeout: 5 * time.Second}
	for _, p := range []string{"/metrics", "/readyz", "/healthz"} {
		if code, _ := get(t, c, "http://"+r.registry+p); code != 200 {
			t.Fatalf("%s = %d", p, code)
		}
	}
}

func TestRunReportsNotReadyWhileDraining(t *testing.T) {
	up := fakeUpstream(t)
	r := start(t, Options{
		Listen: "127.0.0.1:0", AdminListen: "127.0.0.1:0",
		ConfigPath: writeConfig(t, t.TempDir(), up.URL), DrainDelay: 2 * time.Second,
	})
	c := &http.Client{Timeout: 5 * time.Second}
	r.cancel()
	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		code, body := get(t, c, "http://"+r.admin+"/readyz")
		if code == 503 && strings.Contains(body, "shutting down") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("readyz stayed %d during the drain delay", code)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Pulls still work during the drain delay.
	if code, _ := get(t, c, "http://"+r.registry+"/v2/virt/app/manifests/v1"); code != 200 {
		t.Fatalf("pull during drain = %d", code)
	}
	if err := <-r.done; err != nil {
		t.Fatal(err)
	}
}

func TestRunServesTLSAndReloadsARenewedCertificate(t *testing.T) {
	up := fakeUpstream(t)
	dir := t.TempDir()
	writeCert(t, dir, "before")
	r := start(t, Options{
		Listen: "127.0.0.1:0", AdminListen: "127.0.0.1:0",
		ConfigPath: writeConfig(t, dir, up.URL),
		TLSCert:    filepath.Join(dir, "tls.crt"), TLSKey: filepath.Join(dir, "tls.key"),
		CertPollInterval: 50 * time.Millisecond,
	})
	cn := func() string {
		conn, err := tls.Dial("tcp", r.registry, &tls.Config{InsecureSkipVerify: true}) // test reads the CN only
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0].Subject.CommonName
	}
	if got := cn(); got != "before" {
		t.Fatalf("serving %q, want before", got)
	}
	writeCert(t, dir, "after")
	deadline := time.Now().Add(5 * time.Second)
	for cn() != "after" {
		if time.Now().After(deadline) {
			t.Fatal("renewed certificate was not picked up")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The admin port stays plain HTTP.
	if code, _ := get(t, &http.Client{Timeout: 5 * time.Second}, "http://"+r.admin+"/healthz"); code != 200 {
		t.Fatalf("admin healthz = %d", code)
	}
}

func TestRunRefusesBadSetup(t *testing.T) {
	up := fakeUpstream(t)
	dir := t.TempDir()
	cfg := writeConfig(t, dir, up.URL)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	cases := map[string]Options{
		"cert without key":  {Listen: "127.0.0.1:0", ConfigPath: cfg, TLSCert: "x"},
		"missing config":    {Listen: "127.0.0.1:0", ConfigPath: filepath.Join(dir, "nope.json")},
		"missing CA file":   {Listen: "127.0.0.1:0", ConfigPath: cfg, CAFile: filepath.Join(dir, "nope.pem")},
		"unreadable cert":   {Listen: "127.0.0.1:0", ConfigPath: cfg, TLSCert: "x", TLSKey: "y"},
		"port in use":       {Listen: busy.Addr().String(), ConfigPath: cfg},
		"admin port in use": {Listen: "127.0.0.1:0", AdminListen: busy.Addr().String(), ConfigPath: cfg},
	}
	for name, o := range cases {
		o.Log = quiet()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := Run(ctx, o); err == nil {
			t.Errorf("%s: Run returned nil, want an error", name)
		}
		cancel()
	}
}

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	cfg := writeConfig(t, dir, "https://quay.example.com")
	writeCert(t, dir, "check")
	crt, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")

	var out bytes.Buffer
	if err := Check(&out, cfg, crt, key, crt); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"config ok: upstream https://quay.example.com", "virt -> real", "tls ok: check"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"upstream":"nope"}`), 0o600)
	for name, err := range map[string]error{
		"missing config":   Check(io.Discard, filepath.Join(dir, "none"), "", "", ""),
		"invalid config":   Check(io.Discard, bad, "", "", ""),
		"cert without key": Check(io.Discard, cfg, crt, "", ""),
		"bad key pair":     Check(io.Discard, cfg, crt, cfg, ""),
		"bad CA file":      Check(io.Discard, cfg, "", "", cfg),
	} {
		if err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
