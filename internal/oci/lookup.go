// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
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

// lookup is one question put to a virtual repository: this kind of object,
// under this repository name, with this tag or digest.
type lookup struct {
	kind   string // manifest, blob or referrers
	name   string // repository as the client asked for it
	suffix string // path after the repository, e.g. /manifests/v1
}

// ref is the tag or digest being asked for.
func (l lookup) ref() string { return l.suffix[strings.LastIndex(l.suffix, "/")+1:] }

// byDigest reports whether the lookup names content by digest. A digest names
// exactly one piece of content, so any org that has it is correct. A tag does
// not: the same tag in two orgs can mean two versions, and the configured
// order decides.
func (l lookup) byDigest() bool {
	ref := l.ref()
	return digestRe.MatchString(ref) && strings.Contains(ref, ":")
}

// verdict says how a lookup ended.
type verdict int

const (
	found        verdict = iota // resp is the upstream response to relay
	invalidName                 // the repository name is not valid
	notVirtual                  // no virtual repository covers the name
	notFound                    // no org has it
	unauthorized                // every org refused the credentials
	unavailable                 // an org could not answer, so no safe answer exists
)

// resolution is the answer to a lookup. It carries no HTTP writing: fetch
// turns it into a response.
type resolution struct {
	verdict verdict
	virtual string         // virtual repository key, when one matched
	org     string         // org that has the content, on found
	resp    *http.Response // upstream response, on found; the caller closes it
	tried   int            // orgs asked
	err     error          // last upstream error seen, if any
}

// resolve applies the lookup rule: ask each org of the virtual repository in
// the configured order and take the first that has the content.
//
// For a digest, an org that fails is skipped and the next one is asked. For a
// tag, an org that fails ends the lookup, because a later org could hand back
// an older version of that tag. When Quay itself cannot be reached the lookup
// ends for a digest too: every org is the same Quay, and each further try
// would make the client wait again before it can use its next mirror.
func (p *Proxy) resolve(r *http.Request, cfg *config.Config, authz string, l lookup) resolution {
	if !nameRe.MatchString(l.name) {
		return resolution{verdict: invalidName}
	}
	key, candidates, ok := cfg.Resolve(l.name)
	if !ok {
		return resolution{verdict: notVirtual}
	}
	res := resolution{virtual: key}

	ref, byDigest := l.ref(), l.byDigest()
	if byDigest && p.loc != nil {
		if hit, ok := p.loc.get(cfg, l.name, ref); ok {
			candidates = promote(candidates, hit)
		}
	}

	var authFails, upstreamErrs int
	for _, repo := range candidates {
		org := strings.SplitN(repo, "/", 2)[0]
		res.tried++
		resp, out, err := p.tryOne(r, cfg, authz, l.kind, repo, l.suffix)
		if resp != nil {
			p.m.Upstream(key, metricOrg(key, org, true), l.kind, "hit")
			if byDigest && p.loc != nil {
				p.loc.put(cfg, l.name, ref, repo)
			}
			res.verdict, res.org, res.resp = found, org, resp
			return res
		}
		switch out {
		case authFailed:
			authFails++
			p.m.Upstream(key, metricOrg(key, org, false), l.kind, "auth_denied")
		case upstreamFailed:
			upstreamErrs++
			res.err = err
			p.m.Upstream(key, metricOrg(key, org, false), l.kind, "error")
			p.log.Warn("upstream error", "kind", l.kind, "repo", repo, "err", err)
		default:
			p.m.Upstream(key, metricOrg(key, org, false), l.kind, "miss")
		}
		if out == upstreamFailed && (!byDigest || unreachable(err)) {
			break
		}
	}

	switch {
	case authFails == len(candidates):
		res.verdict = unauthorized
	case upstreamErrs > 0:
		res.verdict = unavailable
	default:
		res.verdict = notFound
	}
	return res
}

// unreachable reports whether err means that no answer came from the upstream
// at all: the connection failed, was cut, or timed out. An HTTP status, even
// a 5xx, is an answer and is not unreachable.
func unreachable(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue)
}

// metricOrg is the org label for the upstream metric. Under a virtual repo the
// org comes from the config file. With passThrough it is the first part of
// the path the client asked for, so it is only used once Quay has served
// something from it: otherwise anyone who can reach the proxy could add a
// metric series, and the memory behind it, with every made-up name.
func metricOrg(key, org string, hit bool) string {
	if key == "" && !hit {
		return ""
	}
	return org
}

// fetch answers a manifest, blob or referrers request: it resolves the lookup
// and writes the result.
func (p *Proxy) fetch(w http.ResponseWriter, r *http.Request, cfg *config.Config, authz string, l lookup) {
	start := time.Now()
	a := record(r.Context())
	a.kind, a.repo, a.ref = l.kind, l.name, l.ref()

	res := p.resolve(r, cfg, authz, l)
	a.virtual, a.tried, a.err = res.virtual, res.tried, errString(res.err)

	switch res.verdict {
	case found:
		_, err := p.serve(w, r, l.kind, res.resp)
		if err != nil {
			p.m.Aborted(l.kind)
		} else {
			p.m.Observe(l.kind, time.Since(start))
		}
		a.ns, a.err = res.org, errString(err)
	case invalidName:
		p.fail(w, l.kind, http.StatusBadRequest, "NAME_INVALID", "invalid repository name")
	case notVirtual:
		p.fail(w, l.kind, http.StatusNotFound, "NAME_UNKNOWN", "not a virtual repository: "+l.name)
	case unauthorized:
		p.challenge(w)
	case unavailable:
		p.fail(w, l.kind, http.StatusBadGateway, "UNAVAILABLE", "upstream error while resolving "+l.name)
	default:
		code := "MANIFEST_UNKNOWN"
		if l.kind == "blob" {
			code = "BLOB_UNKNOWN"
		}
		msg := "not found in any namespace of virtual repository " + res.virtual
		if res.virtual == "" {
			msg = "not found: " + l.name
		}
		p.fail(w, l.kind, http.StatusNotFound, code, msg)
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
			resp.StatusCode == http.StatusNotModified || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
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
