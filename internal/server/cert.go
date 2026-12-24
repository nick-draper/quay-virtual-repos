// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"log/slog"
	"os"
	"sync"
	"time"
)

// CertReloader serves the certificate from disk and picks up a renewed one
// without a restart. When the new files do not load, it keeps serving the
// certificate it already has.
type CertReloader struct {
	certFile, keyFile string
	log               *slog.Logger
	mu                sync.RWMutex
	cert              *tls.Certificate
	sum               string // hash of the files last looked at, good or bad
}

// NewCertReloader loads the certificate once and fails if it cannot.
func NewCertReloader(certFile, keyFile string, log *slog.Logger) (*CertReloader, error) {
	r := &CertReloader{certFile: certFile, keyFile: keyFile, log: log}
	if _, err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// Reload reads the files again and swaps the certificate if their content
// changed. It reports whether a new certificate is now being served. A broken
// pair is reported once and then left alone until the files change again.
func (r *CertReloader) Reload() (bool, error) {
	certPEM, err := os.ReadFile(r.certFile)
	if err != nil {
		return false, err
	}
	keyPEM, err := os.ReadFile(r.keyFile)
	if err != nil {
		return false, err
	}
	h := sha256.New()
	h.Write(certPEM)
	h.Write([]byte{0})
	h.Write(keyPEM)
	sum := hex.EncodeToString(h.Sum(nil))

	r.mu.RLock()
	same := sum == r.sum
	r.mu.RUnlock()
	if same {
		return false, nil
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		r.mu.Lock()
		r.sum = sum
		r.mu.Unlock()
		return false, err
	}
	notAfter := ""
	if leaf, err := x509.ParseCertificate(cert.Certificate[0]); err == nil {
		notAfter = leaf.NotAfter.Format(time.RFC3339)
	}
	r.mu.Lock()
	r.cert, r.sum = &cert, sum
	r.mu.Unlock()
	r.log.Info("TLS certificate loaded", "file", r.certFile, "notAfter", notAfter)
	return true, nil
}

// GetCertificate is for tls.Config.GetCertificate.
func (r *CertReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cert, nil
}

// Watch calls Reload every interval until stop is closed.
func (r *CertReloader) Watch(interval time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if _, err := r.Reload(); err != nil {
				r.log.Error("TLS certificate reload failed; keeping the previous one", "err", err)
			}
		}
	}
}
