package oci

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
)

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
