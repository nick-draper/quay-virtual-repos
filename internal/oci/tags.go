// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
)

// tags merges tag lists from every candidate namespace.
func (p *Proxy) tags(w http.ResponseWriter, r *http.Request, cfg *config.Config, authz, name string) {
	if !nameRe.MatchString(name) {
		p.fail(w, "tags", http.StatusBadRequest, "NAME_INVALID", "invalid repository name")
		return
	}
	key, candidates, ok := cfg.Resolve(name)
	a := record(r.Context())
	a.kind, a.repo, a.virtual, a.tried = "tags", name, key, len(candidates)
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
			p.m.Upstream(key, metricOrg(key, ns, false), "tags", "error")
			p.log.Warn("upstream error", "kind", "tags", "repo", repo, "err", err)
			continue
		case res == authFailed:
			authFails++
			p.m.Upstream(key, metricOrg(key, ns, false), "tags", "auth_denied")
			continue
		case tags == nil:
			p.m.Upstream(key, metricOrg(key, ns, false), "tags", "miss")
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
		msg := "repository not found in virtual repository " + key
		if key == "" {
			msg = "repository not found: " + name
		}
		p.fail(w, "tags", http.StatusNotFound, "NAME_UNKNOWN", msg)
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
		if err == nil && sameOrigin(u, base) {
			return u.String()
		}
	}
	return ""
}
