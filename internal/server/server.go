// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

// Package server wires the proxy to its listeners: the registry port, the
// admin port, TLS with certificate reload, and a graceful shutdown.
package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"os"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
	"github.com/nick-draper/quay-virtual-repos/internal/metrics"
	"github.com/nick-draper/quay-virtual-repos/internal/oci"
)

// Options is everything Run needs. The command fills it from flags and the
// environment; tests fill it directly.
type Options struct {
	Version      string
	InstanceName string // added to every log line and metric as the proxy label

	Listen      string // registry address
	AdminListen string // /metrics, /healthz, /readyz; empty serves them on Listen
	ConfigPath  string
	CAFile      string
	TLSCert     string
	TLSKey      string

	// ServiceUsername and ServicePassword are the Quay account the proxy uses
	// for clients that send no credentials, when the config allows anonymous
	// pulls.
	ServiceUsername string
	ServicePassword string

	MaxInFlight       int
	StreamIdleTimeout time.Duration
	DrainDelay        time.Duration // after ctx ends, report not-ready this long before closing
	ShutdownGrace     time.Duration // then wait this long for in-flight pulls

	ConfigPollInterval time.Duration // 0 means 10 seconds
	CertPollInterval   time.Duration // 0 means 1 minute

	Log *slog.Logger

	// OnListen, if set, is called once both listeners are open. admin is nil
	// when AdminListen is empty.
	OnListen func(registry, admin net.Addr)
}

// Run serves until ctx ends or a listener fails. It returns nil after a clean
// shutdown.
func Run(ctx context.Context, o Options) error {
	log := o.Log
	if (o.TLSCert == "") != (o.TLSKey == "") {
		return errors.New("--tls-cert and --tls-key must be set together")
	}
	if o.ConfigPollInterval == 0 {
		o.ConfigPollInterval = 10 * time.Second
	}
	if o.CertPollInterval == 0 {
		o.CertPollInterval = time.Minute
	}

	m := metrics.New(o.Version)
	m.SetName(o.InstanceName)
	store, err := config.NewStore(o.ConfigPath, log, m.ConfigLoaded)
	if err != nil {
		return fmt.Errorf("cannot load config: %w", err)
	}
	client, err := UpstreamClient(o.CAFile)
	if err != nil {
		return fmt.Errorf("cannot build upstream client: %w", err)
	}
	p := oci.NewProxy(store, client, log, m, oci.Options{
		MaxInFlight: o.MaxInFlight, StreamIdleTimeout: o.StreamIdleTimeout,
		ServiceUsername: o.ServiceUsername, ServicePassword: o.ServicePassword,
	})

	var draining atomic.Bool
	healthz := func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) }
	readyz := func(w http.ResponseWriter, r *http.Request) {
		if draining.Load() {
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		rctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := p.Ready(rctx); err != nil {
			http.Error(w, "upstream not reachable: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	}

	mux := http.NewServeMux()
	mux.Handle("/v2/", p)
	mux.Handle("/v2", p)
	mux.HandleFunc("/healthz", healthz) // harmless, and handy for load balancer checks

	admin := http.NewServeMux()
	admin.Handle("/metrics", m)
	admin.HandleFunc("/healthz", healthz)
	admin.HandleFunc("/readyz", readyz)
	if o.AdminListen == "" {
		mux.Handle("/metrics", m)
		mux.HandleFunc("/readyz", readyz)
	}

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second, // requests have no bodies
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		// No WriteTimeout: streamed layers can be large. Stalled streams are
		// cut by the stream idle timeout instead.
	}
	var reloader *CertReloader
	if o.TLSCert != "" {
		reloader, err = NewCertReloader(o.TLSCert, o.TLSKey, log)
		if err != nil {
			return fmt.Errorf("cannot load TLS certificate: %w", err)
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: reloader.GetCertificate}
	}

	type listening struct {
		s *http.Server
		l net.Listener
	}
	ln, err := net.Listen("tcp", o.Listen)
	if err != nil {
		return err
	}
	servers := []listening{{srv, ln}}
	var adminAddr net.Addr
	if o.AdminListen != "" {
		aln, err := net.Listen("tcp", o.AdminListen)
		if err != nil {
			ln.Close()
			return err
		}
		adminAddr = aln.Addr()
		servers = append(servers, listening{&http.Server{
			Handler:           admin,
			ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
		}, aln})
	}

	stop := make(chan struct{})
	defer close(stop)
	go store.Watch(o.ConfigPollInterval, stop)
	if reloader != nil {
		go reloader.Watch(o.CertPollInterval, stop)
	}

	errc := make(chan error, len(servers))
	for _, sv := range servers {
		go func(s *http.Server, l net.Listener) {
			var err error
			if s.TLSConfig != nil {
				err = s.ServeTLS(l, "", "")
			} else {
				err = s.Serve(l)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- fmt.Errorf("%s: %w", l.Addr(), err)
			}
		}(sv.s, sv.l)
	}
	log.Info("listening", "version", o.Version, "addr", ln.Addr().String(), "admin", o.AdminListen,
		"tls", o.TLSCert != "", "maxInFlight", o.MaxInFlight)
	if o.OnListen != nil {
		o.OnListen(ln.Addr(), adminAddr)
	}

	var runErr error
	select {
	case err := <-errc:
		runErr = fmt.Errorf("server failed: %w", err)
	case <-ctx.Done():
		// Go not-ready first so the router or load balancer stops sending
		// new pulls, then let in-flight layer downloads finish.
		draining.Store(true)
		log.Info("shutting down", "drainDelay", o.DrainDelay.String(), "grace", o.ShutdownGrace.String())
		time.Sleep(o.DrainDelay)
	}
	sctx, cancel := context.WithTimeout(context.Background(), o.ShutdownGrace)
	defer cancel()
	var wg sync.WaitGroup
	for _, sv := range servers {
		wg.Add(1)
		go func(s *http.Server, l net.Listener) {
			defer wg.Done()
			if err := s.Shutdown(sctx); err != nil {
				log.Warn("shutdown cut in-flight requests", "addr", l.Addr().String(), "err", err)
				s.Close()
			}
		}(sv.s, sv.l)
	}
	wg.Wait()
	log.Info("stopped")
	return runErr
}

// Check validates everything an operator can get wrong in a file, so a bad
// edit is caught before it is rolled out. It writes what it found to out and
// returns the first problem. Nothing is started.
func Check(out io.Writer, configPath, tlsCert, tlsKey, caFile string) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	cfg, err := config.Parse(data)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "config ok: upstream %s, streamBlobs %v, allowAnonymous %v, passThrough %v\n", cfg.Upstream, cfg.StreamBlobs, cfg.AllowAnonymous, cfg.PassThrough)
	keys := make([]string, 0, len(cfg.VirtualRepos))
	for k := range cfg.VirtualRepos {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(out, "  %s -> %s\n", k, strings.Join(cfg.VirtualRepos[k], ", "))
	}
	if (tlsCert == "") != (tlsKey == "") {
		return errors.New("--tls-cert and --tls-key must be set together")
	}
	if tlsCert != "" {
		cert, err := tls.LoadX509KeyPair(tlsCert, tlsKey)
		if err != nil {
			return fmt.Errorf("tls: %w", err)
		}
		if leaf, err := x509.ParseCertificate(cert.Certificate[0]); err == nil {
			fmt.Fprintf(out, "tls ok: %s, names %v, expires %s\n", leaf.Subject.CommonName, leaf.DNSNames, leaf.NotAfter.Format(time.RFC3339))
			if time.Now().After(leaf.NotAfter) {
				return errors.New("tls: certificate has expired")
			}
		}
	}
	if _, err := UpstreamClient(caFile); err != nil {
		return fmt.Errorf("ca-file: %w", err)
	}
	return nil
}
