// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

// quay-virtual-repos: a read-only "virtual repository" in front of Red Hat Quay.
//
// Quay has no virtual repositories. This service exposes one namespace
// (e.g. redhat-operators) and resolves every pull against an ordered list of
// real Quay namespaces (e.g. pipelines-1-20, then pipelines-1-19). Point the
// IDMS at the proxy once; add or retire versions by editing the config file
// and deleting Quay orgs, with no MachineConfig rollout.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/server"
)

// version is set at build time: -ldflags "-X main.version=1.1.0".
var version = "dev"

func main() {
	var (
		addr        = flag.String("listen", envOr("QUAY_VREPOS_LISTEN", ":8080"), "registry listen address (clients pull from here)")
		adminAddr   = flag.String("admin-listen", envOr("QUAY_VREPOS_ADMIN_LISTEN", ":8081"), "listen address for /metrics, /healthz and /readyz; empty serves them on the registry port")
		configPath  = flag.String("config", envOr("QUAY_VREPOS_CONFIG", "/etc/quay-virtual-repos/config.json"), "config file")
		caFile      = flag.String("ca-file", envOr("QUAY_VREPOS_CA_FILE", ""), "extra PEM CA bundle for Quay and storage TLS")
		tlsCert     = flag.String("tls-cert", envOr("QUAY_VREPOS_TLS_CERT", ""), "serve HTTPS on the registry port with this certificate (PEM, full chain)")
		tlsKey      = flag.String("tls-key", envOr("QUAY_VREPOS_TLS_KEY", ""), "private key for --tls-cert")
		name        = flag.String("instance-name", envOr("QUAY_VREPOS_INSTANCE_NAME", "main"), "name of this instance; added to every log line and metric as the proxy label")
		logLevel    = flag.String("log-level", envOr("QUAY_VREPOS_LOG_LEVEL", "info"), "debug, info, warn, error")
		maxInFlight = flag.Int("max-in-flight", envInt("QUAY_VREPOS_MAX_IN_FLIGHT", 1024), "concurrent registry requests before answering 503; -1 disables")
		idle        = flag.Duration("stream-idle-timeout", envDur("QUAY_VREPOS_STREAM_IDLE_TIMEOUT", 2*time.Minute), "abort a streamed layer when no bytes move for this long")
		drainDelay  = flag.Duration("drain-delay", envDur("QUAY_VREPOS_DRAIN_DELAY", 5*time.Second), "after SIGTERM, report not-ready for this long before closing listeners")
		grace       = flag.Duration("shutdown-grace", envDur("QUAY_VREPOS_SHUTDOWN_GRACE", 100*time.Second), "after the drain delay, wait this long for in-flight pulls to finish")
		showVersion = flag.Bool("version", false, "print version and exit")
		checkConfig = flag.Bool("check-config", false, "validate the config file, TLS files and CA file, then exit; nothing is started")
	)
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "Usage of %s:\n", os.Args[0])
		flag.PrintDefaults()
		fmt.Fprint(out, envHelp)
	}
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	if *checkConfig {
		if err := server.Check(os.Stdout, *configPath, *tlsCert, *tlsKey, *caFile); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(*logLevel)); err != nil {
		lvl = slog.LevelInfo
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})).With("proxy", *name)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	err := server.Run(ctx, server.Options{
		Version:           version,
		InstanceName:      *name,
		Listen:            *addr,
		AdminListen:       *adminAddr,
		ConfigPath:        *configPath,
		CAFile:            *caFile,
		TLSCert:           *tlsCert,
		TLSKey:            *tlsKey,
		ServiceUsername:   os.Getenv("QUAY_VREPOS_QUAY_USERNAME"),
		ServicePassword:   os.Getenv("QUAY_VREPOS_QUAY_PASSWORD"),
		MaxInFlight:       *maxInFlight,
		StreamIdleTimeout: *idle,
		DrainDelay:        *drainDelay,
		ShutdownGrace:     *grace,
		Log:               log,
	})
	if err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// envHelp is printed after the flags by --help. The service account has no
// flags on purpose: a password on the command line shows up in the process
// list.
const envHelp = `
Every flag except --version and --check-config can also be set through the
environment: QUAY_VREPOS_ plus the flag name in capitals, with dashes as
underscores (--admin-listen is QUAY_VREPOS_ADMIN_LISTEN). A flag wins over
its variable.

Set only through the environment:
  QUAY_VREPOS_QUAY_USERNAME
  QUAY_VREPOS_QUAY_PASSWORD
    	Quay account the proxy uses for clients that send no login. Used only
    	when "allowAnonymous" is true in the config file.
`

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
