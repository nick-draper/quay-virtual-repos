// quay-virtual-repos: a read-only "virtual repository" in front of Red Hat Quay.
//
// Quay has no JFrog-style virtual repos. This service exposes one namespace
// (e.g. redhat-operators) and resolves every pull against an ordered list of
// real Quay namespaces (e.g. pipelines-1-20, then pipelines-1-19). Point the
// IDMS at the proxy once; add or retire versions by editing the config file
// and deleting Quay orgs, with no MachineConfig rollout.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
	"github.com/nick-draper/quay-virtual-repos/internal/metrics"
	"github.com/nick-draper/quay-virtual-repos/internal/oci"
)

// version is set at build time: -ldflags "-X main.version=1.0.0".
var version = "dev"

func main() {
	var (
		addr        = flag.String("listen", envOr("QUAY_VREPOS_LISTEN", ":8080"), "registry listen address (clients pull from here)")
		adminAddr   = flag.String("admin-listen", envOr("QUAY_VREPOS_ADMIN_LISTEN", ":8081"), "listen address for /metrics, /healthz and /readyz; empty serves them on the registry port")
		configPath  = flag.String("config", envOr("QUAY_VREPOS_CONFIG", "/etc/quay-virtual-repos/config.json"), "config file")
		caFile      = flag.String("ca-file", envOr("QUAY_VREPOS_CA_FILE", ""), "extra PEM CA bundle for Quay and storage TLS")
		tlsCert     = flag.String("tls-cert", envOr("QUAY_VREPOS_TLS_CERT", ""), "serve HTTPS on the registry port with this certificate (PEM, full chain)")
		tlsKey      = flag.String("tls-key", envOr("QUAY_VREPOS_TLS_KEY", ""), "private key for --tls-cert")
		name        = flag.String("instance-name", envOr("QUAY_VREPOS_INSTANCE_NAME", "main"), "which instance this is (main, backup); added to every log line and metric as vrepo")
		logLevel    = flag.String("log-level", envOr("QUAY_VREPOS_LOG_LEVEL", "info"), "debug, info, warn, error")
		maxInFlight = flag.Int("max-in-flight", envInt("QUAY_VREPOS_MAX_IN_FLIGHT", 1024), "concurrent registry requests before answering 503; -1 disables")
		idle        = flag.Duration("stream-idle-timeout", envDur("QUAY_VREPOS_STREAM_IDLE_TIMEOUT", 2*time.Minute), "abort a streamed layer when no bytes move for this long")
		drainDelay  = flag.Duration("drain-delay", envDur("QUAY_VREPOS_DRAIN_DELAY", 5*time.Second), "after SIGTERM, report not-ready for this long before closing listeners")
		grace       = flag.Duration("shutdown-grace", envDur("QUAY_VREPOS_SHUTDOWN_GRACE", 100*time.Second), "after the drain delay, wait this long for in-flight pulls to finish")
		showVersion = flag.Bool("version", false, "print version and exit")
		checkConfig = flag.Bool("check-config", false, "validate the config file, TLS files and CA file, then exit; nothing is started")
	)
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	if *checkConfig {
		os.Exit(runCheck(*configPath, *tlsCert, *tlsKey, *caFile))
	}

	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(*logLevel)); err != nil {
		lvl = slog.LevelInfo
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})).With("proxy", *name)

	if (*tlsCert == "") != (*tlsKey == "") {
		log.Error("--tls-cert and --tls-key must be set together")
		os.Exit(2)
	}

	m := metrics.NewVersion(version)
	m.SetName(*name)
	store, err := config.NewStoreWithHook(*configPath, log, m.ConfigLoaded)
	if err != nil {
		log.Error("cannot load config", "err", err)
		os.Exit(1)
	}

	client, err := upstreamClient(*caFile)
	if err != nil {
		log.Error("cannot build upstream client", "err", err)
		os.Exit(1)
	}

	p := oci.NewProxyWithOptions(store, client, log, m,
		os.Getenv("QUAY_VREPOS_QUAY_USERNAME"), os.Getenv("QUAY_VREPOS_QUAY_PASSWORD"),
		oci.Options{MaxInFlight: *maxInFlight, StreamIdleTimeout: *idle})

	var draining atomic.Bool
	healthz := func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) }
	readyz := func(w http.ResponseWriter, r *http.Request) {
		if draining.Load() {
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := p.Ready(ctx); err != nil {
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
	if *adminAddr == "" {
		mux.Handle("/metrics", m)
		mux.HandleFunc("/readyz", readyz)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second, // requests have no bodies
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		// No WriteTimeout: streamed layers can be large. Stalled streams are
		// cut by the stream idle timeout instead.
	}
	var reloader *certReloader
	if *tlsCert != "" {
		reloader, err = newCertReloader(*tlsCert, *tlsKey, log)
		if err != nil {
			log.Error("cannot load TLS certificate", "err", err)
			os.Exit(1)
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: reloader.get}
	}
	servers := []*http.Server{srv}
	if *adminAddr != "" {
		servers = append(servers, &http.Server{
			Addr: *adminAddr, Handler: admin,
			ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
		})
	}

	stop := make(chan struct{})
	go store.Watch(10*time.Second, stop)
	if reloader != nil {
		go reloader.watch(time.Minute, stop)
	}

	errc := make(chan error, len(servers))
	for _, s := range servers {
		go func(s *http.Server) {
			var err error
			if s.TLSConfig != nil {
				err = s.ListenAndServeTLS("", "")
			} else {
				err = s.ListenAndServe()
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- fmt.Errorf("%s: %w", s.Addr, err)
			}
		}(s)
	}
	log.Info("listening", "version", version, "addr", *addr, "admin", *adminAddr, "tls", *tlsCert != "",
		"maxInFlight", *maxInFlight)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	exit := 0
	select {
	case err := <-errc:
		log.Error("server failed", "err", err)
		exit = 1
	case <-ctx.Done():
		// Go not-ready first so the router or load balancer stops sending
		// new pulls, then let in-flight layer downloads finish.
		draining.Store(true)
		log.Info("shutting down", "drainDelay", drainDelay.String(), "grace", grace.String())
		time.Sleep(*drainDelay)
	}
	close(stop)
	sctx, c := context.WithTimeout(context.Background(), *grace)
	defer c()
	var wg sync.WaitGroup
	for _, s := range servers {
		wg.Add(1)
		go func(s *http.Server) {
			defer wg.Done()
			if err := s.Shutdown(sctx); err != nil {
				log.Warn("shutdown cut in-flight requests", "addr", s.Addr, "err", err)
				s.Close()
			}
		}(s)
	}
	wg.Wait()
	log.Info("stopped")
	os.Exit(exit)
}

// runCheck validates everything an operator can get wrong in a file, so a bad
// edit is caught before it is rolled out. It prints what it found and returns
// the process exit code.
func runCheck(configPath, tlsCert, tlsKey, caFile string) int {
	data, err := os.ReadFile(configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	cfg, err := config.Parse(data)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("config ok: upstream %s, streamBlobs %v, allowAnonymous %v\n", cfg.Upstream, cfg.StreamBlobs, cfg.AllowAnonymous)
	for k, orgs := range cfg.VirtualRepos {
		fmt.Printf("  %s -> %s\n", k, strings.Join(orgs, ", "))
	}
	if (tlsCert == "") != (tlsKey == "") {
		fmt.Fprintln(os.Stderr, "--tls-cert and --tls-key must be set together")
		return 1
	}
	if tlsCert != "" {
		cert, err := tls.LoadX509KeyPair(tlsCert, tlsKey)
		if err != nil {
			fmt.Fprintln(os.Stderr, "tls:", err)
			return 1
		}
		if leaf, err := x509.ParseCertificate(cert.Certificate[0]); err == nil {
			fmt.Printf("tls ok: %s, names %v, expires %s\n", leaf.Subject.CommonName, leaf.DNSNames, leaf.NotAfter.Format(time.RFC3339))
			if time.Now().After(leaf.NotAfter) {
				fmt.Fprintln(os.Stderr, "tls: certificate has expired")
				return 1
			}
		}
	}
	if _, err := upstreamClient(caFile); err != nil {
		fmt.Fprintln(os.Stderr, "ca-file:", err)
		return 1
	}
	return 0
}

// certReloader serves the certificate from disk and picks up a renewed one
// without a restart.
type certReloader struct {
	certFile, keyFile string
	log               *slog.Logger
	mu                sync.RWMutex
	cert              *tls.Certificate
	stamp             string
}

func newCertReloader(certFile, keyFile string, log *slog.Logger) (*certReloader, error) {
	r := &certReloader{certFile: certFile, keyFile: keyFile, log: log}
	if err := r.load(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *certReloader) fileStamp() string {
	var b strings.Builder
	for _, f := range []string{r.certFile, r.keyFile} {
		if fi, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "%d/%d;", fi.ModTime().UnixNano(), fi.Size())
		}
	}
	return b.String()
}

func (r *certReloader) load() error {
	stamp := r.fileStamp()
	cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return err
	}
	notAfter := ""
	if leaf, err := x509.ParseCertificate(cert.Certificate[0]); err == nil {
		notAfter = leaf.NotAfter.Format(time.RFC3339)
	}
	r.mu.Lock()
	r.cert, r.stamp = &cert, stamp
	r.mu.Unlock()
	r.log.Info("TLS certificate loaded", "file", r.certFile, "notAfter", notAfter)
	return nil
}

func (r *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cert, nil
}

func (r *certReloader) watch(interval time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			r.mu.RLock()
			changed := r.stamp != r.fileStamp()
			r.mu.RUnlock()
			if changed {
				if err := r.load(); err != nil {
					r.log.Error("TLS certificate reload failed; keeping the previous one", "err", err)
				}
			}
		}
	}
}

func upstreamClient(caFile string) (*http.Client, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("no certificates found in " + caFile)
		}
	}
	tr := &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		DialContext:     (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		// HTTP/1.1 on purpose: every streamed layer gets its own connection,
		// so one slow download cannot stall the others behind a shared
		// HTTP/2 flow-control window.
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   128,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		// Layers are already compressed; never ask for or undo gzip.
		DisableCompression: true,
	}
	return &http.Client{Transport: tr}, nil
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(k))); err == nil {
		return v
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(strings.TrimSpace(os.Getenv(k))); err == nil {
		return v
	}
	return def
}
