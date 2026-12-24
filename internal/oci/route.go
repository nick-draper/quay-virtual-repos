// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
)

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	a := &access{ResponseWriter: w, kind: "other"}
	r = r.WithContext(withAccess(r.Context(), a))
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
		record(r.Context()).kind = "ping"
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			p.fail(w, "ping", http.StatusMethodNotAllowed, "UNSUPPORTED", "this registry is a read-only virtual repository")
			return
		}
		authz, ok := p.clientAuthz(r, cfg)
		if !ok {
			p.challenge(w)
			return
		}
		// A client that sent a login gets it checked by Quay, so that
		// `podman login` against the proxy fails for a wrong password
		// instead of reporting success. A login Quay has already answered
		// for is served from memory, so a node can always negotiate. One
		// that needs a request to Quay counts against the in-flight limit
		// like any other request.
		if r.Header.Get("Authorization") != "" && !p.tokens.loginKnown(cfg.UpstreamURL(), authz) {
			release, ok := p.acquire(w)
			if !ok {
				return
			}
			defer release()
		}
		if r.Header.Get("Authorization") != "" {
			if err := p.tokens.login(r.Context(), cfg.UpstreamURL(), authz); errors.Is(err, errAuth) {
				p.challenge(w)
				return
			} else if err != nil {
				record(r.Context()).err = err.Error()
				p.fail(w, "ping", http.StatusBadGateway, "UNAVAILABLE", "cannot check the login: the registry did not answer")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}"))
		return
	}
	if !strings.HasPrefix(path, "/v2/") {
		http.NotFound(w, r)
		return
	}
	release, ok := p.acquire(w)
	if !ok {
		return
	}
	defer release()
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
		p.fetch(w, r, cfg, authz, lookup{kind: "manifest", name: m[1], suffix: "/manifests/" + m[2]})
	case referrersPath.MatchString(path):
		m := referrersPath.FindStringSubmatch(path)
		if !digestRe.MatchString(m[2]) {
			p.fail(w, "referrers", http.StatusBadRequest, "DIGEST_INVALID", "invalid digest")
			return
		}
		p.fetch(w, r, cfg, authz, lookup{kind: "referrers", name: m[1], suffix: "/referrers/" + m[2]})
	case blobPath.MatchString(path):
		m := blobPath.FindStringSubmatch(path)
		if !digestRe.MatchString(m[2]) {
			p.fail(w, "blob", http.StatusBadRequest, "DIGEST_INVALID", "invalid digest")
			return
		}
		p.fetch(w, r, cfg, authz, lookup{kind: "blob", name: m[1], suffix: "/blobs/" + m[2]})
	case tagsPath.MatchString(path):
		m := tagsPath.FindStringSubmatch(path)
		p.tags(w, r, cfg, authz, m[1])
	default:
		p.fail(w, "other", http.StatusNotFound, "NAME_UNKNOWN", "unknown endpoint")
	}
}

// acquire takes one slot of the in-flight limit. When none is free it answers
// 503, which a node treats as "try the next mirror", and reports false.
func (p *Proxy) acquire(w http.ResponseWriter) (release func(), ok bool) {
	if p.sem != nil {
		select {
		case p.sem <- struct{}{}:
		default:
			p.m.Event("shed")
			w.Header().Set("Retry-After", "2")
			p.fail(w, "other", http.StatusServiceUnavailable, "TOOMANYREQUESTS", "proxy is at its concurrent request limit")
			return nil, false
		}
	}
	p.m.InFlight(1)
	return func() {
		p.m.InFlight(-1)
		if p.sem != nil {
			<-p.sem
		}
	}, true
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
