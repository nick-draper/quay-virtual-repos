// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"sync"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
)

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
