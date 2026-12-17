// Package oci implements the read-only OCI distribution (registry v2)
// virtual repository handler.
package oci

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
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

func NewProxy(store *config.Store, client *http.Client, log *slog.Logger, m *metrics.Metrics, svcUser, svcPass string) *Proxy {
	return NewProxyWithOptions(store, client, log, m, svcUser, svcPass, Options{})
}

func NewProxyWithOptions(store *config.Store, client *http.Client, log *slog.Logger, m *metrics.Metrics, svcUser, svcPass string, opts Options) *Proxy {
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
	if svcUser != "" {
		p.serviceAuthz = "Basic " + base64.StdEncoding.EncodeToString([]byte(svcUser+":"+svcPass))
	}
	return p
}

// access is what the proxy learns about one request, written as one log line
// when the request ends. Every call is logged, whatever its outcome, so the
// logs of the main and backup instances together show which mirror served
// each pull and how long it took.
type access struct {
	http.ResponseWriter
	status  int
	bytes   int64
	kind    string // ping, manifest, blob, tags, referrers, other
	virtual string // virtual repo key, when resolved
	ns      string // real namespace that served it, on a hit
	repo    string // repository as the client asked for it
	ref     string // tag or digest
	tried   int    // namespaces asked
	err     string
}

func (a *access) WriteHeader(code int) {
	if a.status == 0 {
		a.status = code
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *access) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	n, err := a.ResponseWriter.Write(b)
	a.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach Flush and write deadlines.
func (a *access) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// note records request details on the access record, if there is one.
func note(w http.ResponseWriter, f func(*access)) {
	if a, ok := w.(*access); ok {
		f(a)
	}
}

// result names the outcome in words, for logs and metrics.
func (a *access) result() string {
	switch {
	case a.err != "" && a.status < 400:
		return "aborted"
	case a.status < 400:
		return "hit"
	case a.status == http.StatusNotFound:
		return "not_found"
	case a.status == http.StatusUnauthorized:
		return "auth"
	case a.status == http.StatusServiceUnavailable:
		return "shed"
	case a.status == http.StatusMethodNotAllowed:
		return "read_only"
	case a.status >= 500:
		return "upstream_error"
	default:
		return "bad_request"
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	a := &access{ResponseWriter: w, kind: "other"}
	p.serveRegistry(a, r)
	if a.status == 0 {
		a.status = http.StatusOK
	}
	d := time.Since(start)
	res := a.result()
	p.m.Result(a.virtual, a.kind, res)
	lvl := slog.LevelInfo
	if res == "upstream_error" || res == "aborted" || res == "shed" {
		lvl = slog.LevelWarn
	}
	p.log.Log(r.Context(), lvl, "request", "kind", a.kind, "result", res, "status", a.status,
		"method", r.Method, "virtual", a.virtual, "repo", a.repo, "ref", a.ref, "org", a.ns,
		"tried", a.tried, "bytes", a.bytes, "ms", float64(d.Microseconds())/1000,
		"client", clientIP(r), "agent", r.UserAgent(), "err", a.err)
}

func (p *Proxy) serveRegistry(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	path := r.URL.Path
	cfg := p.store.Get()

	if path == "/v2" || path == "/v2/" {
		note(w, func(a *access) { a.kind = "ping" })
		if _, ok := p.clientAuthz(r, cfg); !ok {
			p.challenge(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}"))
		return
	}
	if !strings.HasPrefix(path, "/v2/") {
		http.NotFound(w, r)
		return
	}
	if p.sem != nil {
		select {
		case p.sem <- struct{}{}:
			defer func() { <-p.sem }()
		default:
			p.m.Event("shed")
			w.Header().Set("Retry-After", "2")
			p.fail(w, "other", http.StatusServiceUnavailable, "TOOMANYREQUESTS", "proxy is at its concurrent request limit")
			return
		}
	}
	p.m.InFlight(1)
	defer p.m.InFlight(-1)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		p.fail(w, "other", http.StatusMethodNotAllowed, "UNSUPPORTED", "this registry is a read-only virtual repository")
		return
	}
	if uploadPath.MatchString(path) {
		p.fail(w, "other", http.StatusMethodNotAllowed, "UNSUPPORTED", "this registry is a read-only virtual repository")
		return
	}
	if path == "/v2/_catalog" {
		p.fail(w, "other", http.StatusNotFound, "UNSUPPORTED", "catalog is not supported")
		return
	}

	authz, ok := p.clientAuthz(r, cfg)
	if !ok {
		p.challenge(w)
		return
	}

	switch {
	case manifestPath.MatchString(path):
		m := manifestPath.FindStringSubmatch(path)
		if !tagRe.MatchString(m[2]) && !digestRe.MatchString(m[2]) {
			p.fail(w, "manifest", http.StatusBadRequest, "MANIFEST_INVALID", "invalid reference")
			return
		}
		p.fetch(w, r, cfg, authz, "manifest", m[1], "/manifests/"+m[2])
	case referrersPath.MatchString(path):
		m := referrersPath.FindStringSubmatch(path)
		if !digestRe.MatchString(m[2]) {
			p.fail(w, "referrers", http.StatusBadRequest, "DIGEST_INVALID", "invalid digest")
			return
		}
		p.fetch(w, r, cfg, authz, "referrers", m[1], "/referrers/"+m[2])
	case blobPath.MatchString(path):
		m := blobPath.FindStringSubmatch(path)
		if !digestRe.MatchString(m[2]) {
			p.fail(w, "blob", http.StatusBadRequest, "DIGEST_INVALID", "invalid digest")
			return
		}
		p.fetch(w, r, cfg, authz, "blob", m[1], "/blobs/"+m[2])
	case tagsPath.MatchString(path):
		m := tagsPath.FindStringSubmatch(path)
		p.tags(w, r, cfg, authz, m[1])
	default:
		p.fail(w, "other", http.StatusNotFound, "NAME_UNKNOWN", "unknown endpoint")
	}
}

// clientAuthz returns the Authorization header to present to Quay's token
// endpoint. Clients authenticate to the proxy with Basic credentials.
func (p *Proxy) clientAuthz(r *http.Request, cfg *config.Config) (string, bool) {
	h := r.Header.Get("Authorization")
	if h != "" {
		if scheme, _, _ := strings.Cut(h, " "); strings.EqualFold(scheme, "basic") {
			return h, true
		}
		return "", false
	}
	if cfg.AllowAnonymous {
		return p.serviceAuthz, true // may be "" (anonymous to Quay as well)
	}
	return "", false
}

func (p *Proxy) challenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="quay-virtual-repos"`)
	p.fail(w, "auth", http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
}

func (p *Proxy) fail(w http.ResponseWriter, kind string, status int, code, msg string) {
	p.m.Request(kind, status)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"errors": []map[string]string{{"code": code, "message": msg}},
	})
}

type outcome int

const (
	missed outcome = iota
	authFailed
	upstreamFailed
)

// fetch tries each candidate namespace in order; first hit wins.
func (p *Proxy) fetch(w http.ResponseWriter, r *http.Request, cfg *config.Config, authz, kind, name, suffix string) {
	start := time.Now()
	note(w, func(a *access) { a.kind, a.repo, a.ref = kind, name, suffix[strings.LastIndex(suffix, "/")+1:] })
	if !nameRe.MatchString(name) {
		p.fail(w, kind, http.StatusBadRequest, "NAME_INVALID", "invalid repository name")
		return
	}
	key, candidates, ok := cfg.Resolve(name)
	note(w, func(a *access) { a.virtual = key })
	if !ok {
		p.fail(w, kind, http.StatusNotFound, "NAME_UNKNOWN", "not a virtual repository: "+name)
		return
	}

	// A digest names exactly one piece of content, so any namespace that has
	// it is correct. A tag does not: the same tag in two namespaces can mean
	// two versions, and the configured order decides.
	ref := suffix[strings.LastIndex(suffix, "/")+1:]
	byDigest := digestRe.MatchString(ref) && strings.Contains(ref, ":")
	if byDigest && p.loc != nil {
		if hit, ok := p.loc.get(cfg, name, ref); ok {
			candidates = promote(candidates, hit)
		}
	}

	var authFails, upstreamErrs int
	for _, repo := range candidates {
		ns := strings.SplitN(repo, "/", 2)[0]
		note(w, func(a *access) { a.tried++ })
		resp, res, err := p.tryOne(r, cfg, authz, kind, repo, suffix)
		if resp == nil {
			switch res {
			case authFailed:
				authFails++
				p.m.Upstream(key, ns, kind, "auth_denied")
			case upstreamFailed:
				upstreamErrs++
				p.m.Upstream(key, ns, kind, "error")
				p.log.Warn("upstream error", "kind", kind, "repo", repo, "err", err)
				note(w, func(a *access) { a.err = errString(err) })
			default:
				p.m.Upstream(key, ns, kind, "miss")
			}
			if res == upstreamFailed && !byDigest {
				// An earlier namespace could not answer, so a later one
				// might hand back an older version of this tag. Fail
				// instead; the client retries or uses its next mirror.
				break
			}
			continue
		}
		p.m.Upstream(key, ns, kind, "hit")
		if byDigest && p.loc != nil {
			p.loc.put(cfg, name, ref, repo)
		}
		_, serr := p.serve(w, r, kind, resp)
		if serr != nil {
			p.m.Aborted(kind)
		} else {
			p.m.Observe(kind, time.Since(start))
		}
		note(w, func(a *access) { a.ns, a.err = ns, errString(serr) })
		return
	}

	switch {
	case authFails == len(candidates):
		p.challenge(w)
	case upstreamErrs > 0:
		p.fail(w, kind, http.StatusBadGateway, "UNAVAILABLE", "upstream error while resolving "+name)
	default:
		code := "MANIFEST_UNKNOWN"
		if kind == "blob" {
			code = "BLOB_UNKNOWN"
		}
		p.fail(w, kind, http.StatusNotFound, code, "not found in any namespace of virtual repository "+key)
	}
}

// tryOne fetches from one candidate repo. It returns a response to serve, or
// nil with the reason it was skipped.
func (p *Proxy) tryOne(r *http.Request, cfg *config.Config, authz, kind, repo, suffix string) (*http.Response, outcome, error) {
	target := cfg.UpstreamURL().String() + "/v2/" + repo + suffix
	for attempt := 0; ; attempt++ {
		tok, err := p.tokens.token(r.Context(), cfg.UpstreamURL(), authz, repo)
		if errors.Is(err, errAuth) {
			return nil, authFailed, nil
		}
		if err != nil {
			return nil, upstreamFailed, err
		}
		resp, err := p.do(r.Context(), r.Method, target, tok, r.Header)
		if err != nil {
			return nil, upstreamFailed, err
		}

		switch {
		case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent ||
			resp.StatusCode == http.StatusNotModified:
			return resp, 0, nil
		case isRedirect(resp.StatusCode):
			return p.handleRedirect(r, cfg, kind, tok, resp, 0)
		case resp.StatusCode == http.StatusUnauthorized && attempt == 0 && tok != "" &&
			(strings.Contains(strings.ToLower(resp.Header.Get("WWW-Authenticate")), "invalid_token") ||
				tokenGrantsPull(tok, repo)):
			// Quay says the token itself is bad (expired early, or Quay
			// restarted with new signing keys). Get a fresh one and retry
			// once, rather than reporting the image as missing.
			drain(resp)
			p.tokens.invalidate(cfg.UpstreamURL(), authz, repo)
			p.m.Event("token_retry")
			continue
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized ||
			resp.StatusCode == http.StatusForbidden:
			// Quay answers 401/403 for repos that don't exist or aren't readable.
			drain(resp)
			return nil, missed, nil
		default:
			drain(resp)
			return nil, upstreamFailed, fmt.Errorf("status %d from %s", resp.StatusCode, target)
		}
	}
}

// handleRedirect relays Quay's storage redirect to the client (layers bypass
// the proxy) or follows it server-side and streams. Redirects back to Quay
// itself are always followed here, because the client has no Quay token.
func (p *Proxy) handleRedirect(r *http.Request, cfg *config.Config, kind, tok string, resp *http.Response, hops int) (*http.Response, outcome, error) {
	drain(resp)
	loc, err := resp.Request.URL.Parse(resp.Header.Get("Location"))
	if err != nil || resp.Header.Get("Location") == "" {
		return nil, upstreamFailed, fmt.Errorf("bad redirect location %q", resp.Header.Get("Location"))
	}
	sameHost := strings.EqualFold(loc.Host, cfg.UpstreamURL().Host)
	// Only relay GETs: pre-signed URLs are signed for one method, so a HEAD
	// sent to a GET-signed URL would fail at the storage endpoint.
	if kind == "blob" && !sameHost && !cfg.StreamBlobs && r.Method == http.MethodGet {
		// Hand the pre-signed URL to the client.
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": {loc.String()}},
			Body:       http.NoBody,
			Request:    resp.Request,
		}, 0, nil
	}
	if hops >= 5 {
		return nil, upstreamFailed, errors.New("too many redirects")
	}
	// The Quay token goes only to Quay's own registry API. It is never sent
	// to object storage, nor to Quay's storage proxy path (/_storage_proxy/),
	// whose URL already carries its own signature: S3-style endpoints reject
	// a request that has both a signed URL and an Authorization header.
	bearer := ""
	if sameHost && strings.HasPrefix(loc.Path, "/v2/") {
		bearer = tok
	}
	// Pre-signed URLs are signed for GET. Answer a HEAD by starting a GET and
	// reading only the headers.
	next, err := p.do(r.Context(), r.Method, loc.String(), bearer, r.Header)
	if err != nil {
		return nil, upstreamFailed, err
	}
	if r.Method == http.MethodHead && bearer == "" && next.StatusCode >= 400 {
		// Pre-signed URLs are normally signed for GET only, so storage
		// refuses the HEAD. Start a GET and read just the headers.
		drain(next)
		next, err = p.do(r.Context(), http.MethodGet, loc.String(), "", r.Header)
		if err != nil {
			return nil, upstreamFailed, err
		}
		if next.StatusCode == http.StatusOK || next.StatusCode == http.StatusPartialContent {
			next.Body.Close() // headers only; do not download the layer
			next.Body = http.NoBody
		}
	}
	switch {
	case next.StatusCode == http.StatusOK || next.StatusCode == http.StatusPartialContent:
		return next, 0, nil
	case isRedirect(next.StatusCode):
		return p.handleRedirect(r, cfg, kind, tok, next, hops+1)
	default:
		drain(next)
		return nil, upstreamFailed, fmt.Errorf("status %d following redirect", next.StatusCode)
	}
}

func (p *Proxy) do(ctx context.Context, method, target, bearer string, in http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, err
	}
	for _, h := range []string{"Accept", "Range", "If-None-Match", "If-Modified-Since"} {
		for _, v := range in.Values(h) {
			req.Header.Add(h, v)
		}
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return p.client.Do(req)
}

// serve writes the upstream response to the client. It returns the body bytes
// sent and an error if the body was cut short.
func (p *Proxy) serve(w http.ResponseWriter, r *http.Request, kind string, resp *http.Response) (int64, error) {
	defer resp.Body.Close()
	if isRedirect(resp.StatusCode) {
		p.m.Request(kind, resp.StatusCode)
		w.Header().Set("Location", resp.Header.Get("Location"))
		w.WriteHeader(resp.StatusCode)
		return 0, nil
	}
	for _, h := range passHeaders {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if kind != "blob" {
		// Manifests are small: read fully so a truncated or oversized body
		// becomes a clean 502 instead of a short response.
		var body []byte
		if r.Method != http.MethodHead && resp.StatusCode != http.StatusNotModified {
			var err error
			body, err = io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
			if err != nil || len(body) > maxManifestBytes {
				for _, h := range passHeaders {
					w.Header().Del(h)
				}
				p.fail(w, kind, http.StatusBadGateway, "UNAVAILABLE", "upstream manifest unreadable or too large")
				if err == nil {
					err = errors.New("manifest larger than limit")
				}
				return 0, err
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
		p.m.Request(kind, resp.StatusCode)
		w.WriteHeader(resp.StatusCode)
		n, err := w.Write(body)
		p.m.Bytes(int64(n))
		return int64(n), err
	}

	p.m.Request(kind, resp.StatusCode)
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return 0, nil
	}
	n, err := p.stream(w, resp.Body)
	p.m.Bytes(n)
	if err == nil && resp.ContentLength >= 0 && n != resp.ContentLength {
		err = fmt.Errorf("short body: sent %d of %d bytes", n, resp.ContentLength)
	}
	return n, err
}

var copyBufs = sync.Pool{New: func() any { b := make([]byte, 256<<10); return &b }}

// stream copies a layer to the client and gives up when nothing moves for
// StreamIdleTimeout, so a hung storage backend or a vanished node cannot hold
// a connection (and a slot of the in-flight limit) forever.
func (p *Proxy) stream(w http.ResponseWriter, body io.ReadCloser) (int64, error) {
	idle := p.opts.StreamIdleTimeout
	rc := http.NewResponseController(w)
	stall := time.AfterFunc(idle, func() { body.Close() })
	defer stall.Stop()

	bp := copyBufs.Get().(*[]byte)
	defer copyBufs.Put(bp)
	buf := *bp
	var total int64
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			stall.Reset(idle)
			rc.SetWriteDeadline(time.Now().Add(idle)) // not supported by every writer; best effort
			wn, werr := w.Write(buf[:n])
			if total == 0 {
				rc.Flush() // send headers and first bytes now, so the client's own timers start
			}
			total += int64(wn)
			if werr != nil {
				return total, werr
			}
		}
		if rerr == io.EOF {
			rc.SetWriteDeadline(time.Time{})
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		return strings.TrimSpace(first)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// promote moves repo to the front of candidates, keeping the rest in order.
func promote(candidates []string, repo string) []string {
	for i, c := range candidates {
		if c == repo {
			if i == 0 {
				return candidates
			}
			out := make([]string, 0, len(candidates))
			out = append(out, repo)
			out = append(out, candidates[:i]...)
			return append(out, candidates[i+1:]...)
		}
	}
	return candidates
}

// locationCache remembers which namespace served a digest, so the layers of
// an image found in the third namespace don't each walk the first two again.
// It only reorders the candidates: every request still goes to Quay with the
// caller's own token, so it can never grant access.
type locationCache struct {
	ttl time.Duration
	max int
	mu  sync.Mutex
	m   map[string]locEntry
}

type locEntry struct {
	repo    string
	expires time.Time
}

func newLocationCache(ttl time.Duration, max int) *locationCache {
	return &locationCache{ttl: ttl, max: max, m: map[string]locEntry{}}
}

func locKey(cfg *config.Config, name, digest string) string {
	return cfg.Upstream + "|" + name + "|" + digest
}

func (c *locationCache) get(cfg *config.Config, name, digest string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[locKey(cfg, name, digest)]
	if !ok || time.Now().After(e.expires) {
		return "", false
	}
	return e.repo, true
}

func (c *locationCache) put(cfg *config.Config, name, digest, repo string) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= c.max {
		for k, e := range c.m {
			if now.After(e.expires) {
				delete(c.m, k)
			}
		}
		if len(c.m) >= c.max { // still full: drop everything, it refills cheaply
			c.m = map[string]locEntry{}
		}
	}
	c.m[locKey(cfg, name, digest)] = locEntry{repo: repo, expires: now.Add(c.ttl)}
}

// tags merges tag lists from every candidate namespace.
func (p *Proxy) tags(w http.ResponseWriter, r *http.Request, cfg *config.Config, authz, name string) {
	if !nameRe.MatchString(name) {
		p.fail(w, "tags", http.StatusBadRequest, "NAME_INVALID", "invalid repository name")
		return
	}
	key, candidates, ok := cfg.Resolve(name)
	note(w, func(a *access) { a.kind, a.repo, a.virtual, a.tried = "tags", name, key, len(candidates) })
	if !ok {
		p.fail(w, "tags", http.StatusNotFound, "NAME_UNKNOWN", "not a virtual repository: "+name)
		return
	}
	set := map[string]struct{}{}
	found, authFails, upstreamErrs := false, 0, 0
	for _, repo := range candidates {
		ns := strings.SplitN(repo, "/", 2)[0]
		tags, res, err := p.listTags(r.Context(), cfg, authz, repo)
		switch {
		case err != nil:
			upstreamErrs++
			p.m.Upstream(key, ns, "tags", "error")
			p.log.Warn("upstream error", "kind", "tags", "repo", repo, "err", err)
			continue
		case res == authFailed:
			authFails++
			p.m.Upstream(key, ns, "tags", "auth_denied")
			continue
		case tags == nil:
			p.m.Upstream(key, ns, "tags", "miss")
			continue
		}
		p.m.Upstream(key, ns, "tags", "hit")
		found = true
		for _, t := range tags {
			set[t] = struct{}{}
		}
	}
	if upstreamErrs > 0 {
		// A partial list would silently hide a namespace's tags.
		p.fail(w, "tags", http.StatusBadGateway, "UNAVAILABLE", "upstream error while listing tags of "+name)
		return
	}
	if !found {
		if authFails == len(candidates) {
			p.challenge(w)
			return
		}
		p.fail(w, "tags", http.StatusNotFound, "NAME_UNKNOWN", "repository not found in virtual repository "+key)
		return
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	p.m.Request("tags", http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"name": name, "tags": out})
}

// listTags returns nil tags (and no error) when the repo is absent.
func (p *Proxy) listTags(ctx context.Context, cfg *config.Config, authz, repo string) ([]string, outcome, error) {
	tok, err := p.tokens.token(ctx, cfg.UpstreamURL(), authz, repo)
	if errors.Is(err, errAuth) {
		return nil, authFailed, nil
	}
	if err != nil {
		return nil, upstreamFailed, err
	}
	next := cfg.UpstreamURL().String() + "/v2/" + repo + "/tags/list?n=1000"
	var all []string
	for page := 0; next != "" && page < 100; page++ {
		resp, err := p.do(ctx, http.MethodGet, next, tok, http.Header{})
		if err != nil {
			return nil, upstreamFailed, err
		}
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized ||
			resp.StatusCode == http.StatusForbidden {
			drain(resp)
			return nil, missed, nil
		}
		if resp.StatusCode != http.StatusOK {
			drain(resp)
			return nil, upstreamFailed, fmt.Errorf("tags list status %d", resp.StatusCode)
		}
		var body struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, maxManifestBytes)).Decode(&body)
		link := resp.Header.Get("Link")
		resp.Body.Close()
		if err != nil {
			return nil, upstreamFailed, err
		}
		all = append(all, body.Tags...)
		next = nextLink(resp.Request.URL, link)
	}
	if all == nil {
		all = []string{}
	}
	return all, 0, nil
}

// nextLink parses: Link: </v2/x/tags/list?n=1000&last=foo>; rel="next"
func nextLink(base *url.URL, link string) string {
	if link == "" {
		return ""
	}
	for _, part := range strings.Split(link, ",") {
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		s, e := strings.Index(part, "<"), strings.Index(part, ">")
		if s < 0 || e <= s {
			continue
		}
		u, err := base.Parse(part[s+1 : e])
		if err == nil && strings.EqualFold(u.Host, base.Host) {
			return u.String()
		}
	}
	return ""
}

func isRedirect(code int) bool {
	return code == http.StatusMovedPermanently || code == http.StatusFound ||
		code == http.StatusSeeOther || code == http.StatusTemporaryRedirect ||
		code == http.StatusPermanentRedirect
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}

// Ready reports whether the upstream registry answers its /v2/ endpoint right
// now. It always asks, so readiness follows the real state of the registry.
func (p *Proxy) Ready(ctx context.Context) error {
	_, err := p.tokens.probe(ctx, p.store.Get().UpstreamURL())
	return err
}
