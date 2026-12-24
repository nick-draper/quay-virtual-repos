// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

// Package oci implements the read-only OCI distribution (registry v2)
// virtual repository handler.
package oci

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
	"github.com/nick-draper/quay-virtual-repos/internal/metrics"
)

var (
	// OCI distribution spec name and reference grammar.
	nameRe   = regexp.MustCompile(`^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)*$`)
	tagRe    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestRe = regexp.MustCompile(`^[a-z0-9]+(?:[+._-][a-z0-9]+)*:[a-zA-Z0-9=_-]+$`)

	manifestPath  = regexp.MustCompile(`^/v2/(.+)/manifests/([^/]+)$`)
	uploadPath    = regexp.MustCompile(`^/v2/(.+)/blobs/uploads(?:/.*)?$`)
	blobPath      = regexp.MustCompile(`^/v2/(.+)/blobs/([^/]+)$`)
	tagsPath      = regexp.MustCompile(`^/v2/(.+)/tags/list$`)
	referrersPath = regexp.MustCompile(`^/v2/(.+)/referrers/([^/]+)$`)
)

const maxManifestBytes = 16 << 20

// Headers copied from Quay to the client.
var passHeaders = []string{
	"Content-Type", "Content-Length", "Docker-Content-Digest", "ETag",
	"Last-Modified", "Content-Range", "Accept-Ranges", "Cache-Control",
	"OCI-Filters-Applied",
}

// Options tune the proxy; the zero value gives production defaults.
type Options struct {
	// MaxInFlight caps concurrent registry requests. Beyond it the proxy
	// answers 503 at once, so the client retries or moves to its next mirror
	// instead of piling up. 0 means the default (1024); negative disables.
	MaxInFlight int
	// StreamIdleTimeout aborts a streamed layer when no bytes move for this
	// long in either direction. 0 means the default (2 minutes).
	StreamIdleTimeout time.Duration
	// LocationCacheTTL is how long the proxy remembers which namespace holds
	// a digest. 0 means the default (10 minutes); negative disables.
	LocationCacheTTL time.Duration
	// ServiceUsername and ServicePassword are the Quay account used for
	// clients that send no login, when the config allows anonymous pulls.
	// Empty means such clients are anonymous to Quay as well.
	ServiceUsername string
	ServicePassword string
}

type Proxy struct {
	store  *config.Store
	tokens *tokenSource
	client *http.Client // never follows redirects; we decide per hop
	log    *slog.Logger
	m      *metrics.Metrics
	opts   Options
	sem    chan struct{}
	loc    *locationCache

	serviceAuthz string // Basic header built from service credentials, if set
}

// NewProxy builds the registry handler. client is copied; the copy never
// follows redirects, because the proxy decides per hop.
func NewProxy(store *config.Store, client *http.Client, log *slog.Logger, m *metrics.Metrics, opts Options) *Proxy {
	if opts.MaxInFlight == 0 {
		opts.MaxInFlight = 1024
	}
	if opts.StreamIdleTimeout == 0 {
		opts.StreamIdleTimeout = 2 * time.Minute
	}
	if opts.LocationCacheTTL == 0 {
		opts.LocationCacheTTL = 10 * time.Minute
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// A registry that limits request rates answers 429; wait and ask again
	// instead of failing the pull.
	noRedirect.Transport = newRetryTransport(client.Transport, func() { m.Event("rate_limit_retry") })
	p := &Proxy{
		store:  store,
		tokens: newTokenSource(&noRedirect),
		client: &noRedirect,
		log:    log,
		m:      m,
		opts:   opts,
	}
	if opts.MaxInFlight > 0 {
		p.sem = make(chan struct{}, opts.MaxInFlight)
	}
	if opts.LocationCacheTTL > 0 {
		p.loc = newLocationCache(opts.LocationCacheTTL, 100000)
	}
	if opts.ServiceUsername != "" {
		p.serviceAuthz = "Basic " + base64.StdEncoding.EncodeToString([]byte(opts.ServiceUsername+":"+opts.ServicePassword))
	}
	return p
}

// Ready reports whether the upstream registry answers its /v2/ endpoint right
// now. It always asks, so readiness follows the real state of the registry.
func (p *Proxy) Ready(ctx context.Context) error {
	_, err := p.tokens.probe(ctx, p.store.Get().UpstreamURL())
	return err
}
