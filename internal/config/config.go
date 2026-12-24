// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

// Package config loads, validates and hot-reloads the virtual repo map.
package config

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Config is loaded from a JSON file (normally a mounted ConfigMap) and is
// hot-reloaded when the file changes, so adding or retiring a version is a
// ConfigMap edit: no pod restart and no MachineConfig change.
type Config struct {
	// Upstream is the Quay base URL, e.g. https://quay.example.com
	Upstream string `json:"upstream"`

	// VirtualRepos maps a virtual namespace to an ordered list of Quay
	// namespaces (orgs) to search. First hit wins, so list newest first.
	//
	//   "redhat-operators": ["pipelines-1-20", "pipelines-1-19"]
	//
	// A pull of redhat-operators/openshift-pipelines/x is resolved against
	// pipelines-1-20/openshift-pipelines/x, then pipelines-1-19/openshift-pipelines/x.
	VirtualRepos map[string][]string `json:"virtualRepos"`

	// StreamBlobs makes the proxy follow Quay's storage redirect itself and
	// stream layer bytes to the client. Leave false (default) to relay Quay's
	// pre-signed storage redirect so layers bypass the proxy; set true when
	// nodes cannot reach the object storage endpoint, or Quay storage does
	// not issue redirects.
	StreamBlobs bool `json:"streamBlobs"`

	// AllowAnonymous lets clients pull without credentials; the proxy then
	// authenticates to Quay with the service credentials from the
	// QUAY_VREPOS_QUAY_USERNAME / QUAY_VREPOS_QUAY_PASSWORD environment variables.
	// Useful to avoid editing the cluster global pull secret.
	AllowAnonymous bool `json:"allowAnonymous"`

	// PassThrough serves names that match no virtual repo key from the same
	// path in Quay, so one host name serves virtual repos and plain orgs:
	// team-ai/app is fetched from team-ai/app. Off by default: such names
	// then get 404 NAME_UNKNOWN. The caller's own login is passed on as for
	// virtual repos. With AllowAnonymous and a service login, a client
	// without a login can then read every org that service login can read.
	PassThrough bool `json:"passThrough"`

	upstreamURL *url.URL
	keys        []string // virtual repo keys, longest first
}

// pathRe is the OCI repository-name grammar: lowercase path components.
var pathRe = regexp.MustCompile(`^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)*$`)

func Parse(data []byte) (*Config, error) {
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("parse config: unexpected data after the JSON object")
	}
	if c.Upstream == "" {
		return nil, errors.New("config: upstream is required")
	}
	u, err := url.Parse(strings.TrimRight(c.Upstream, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return nil, fmt.Errorf("config: invalid upstream %q (want https://host[:port])", c.Upstream)
	}
	c.upstreamURL = u
	if len(c.VirtualRepos) == 0 {
		return nil, errors.New("config: at least one virtualRepos entry is required")
	}
	for k, orgs := range c.VirtualRepos {
		clean := strings.Trim(k, "/")
		if clean == "" || clean != k || !pathRe.MatchString(k) {
			return nil, fmt.Errorf("config: invalid virtual repo key %q", k)
		}
		if len(orgs) == 0 {
			return nil, fmt.Errorf("config: virtual repo %q has no upstream namespaces", k)
		}
		seen := map[string]bool{}
		for _, o := range orgs {
			if !pathRe.MatchString(o) {
				return nil, fmt.Errorf("config: virtual repo %q has invalid namespace %q", k, o)
			}
			if seen[o] {
				return nil, fmt.Errorf("config: virtual repo %q lists namespace %q twice", k, o)
			}
			seen[o] = true
		}
		c.keys = append(c.keys, k)
	}
	sort.Slice(c.keys, func(i, j int) bool { return len(c.keys[i]) > len(c.keys[j]) })
	return &c, nil
}

// UpstreamURL is the parsed Upstream.
func (c *Config) UpstreamURL() *url.URL { return c.upstreamURL }

// Resolve maps a requested repository name to the virtual repo key, and the
// ordered list of real Quay repository names to try. With PassThrough, a name
// under no key resolves to itself with an empty key.
func (c *Config) Resolve(name string) (key string, candidates []string, ok bool) {
	for _, k := range c.keys {
		if name == k || strings.HasPrefix(name, k+"/") {
			rest := strings.TrimPrefix(name, k)
			for _, org := range c.VirtualRepos[k] {
				candidates = append(candidates, org+rest)
			}
			return k, candidates, true
		}
	}
	if c.PassThrough {
		return "", []string{name}, true
	}
	return "", nil, false
}

// Store holds the active config and reloads it when the file changes.
type Store struct {
	path string
	mu   sync.RWMutex
	cfg  *Config
	sum  [sha256.Size]byte // content of the file last looked at, good or bad
	// unreadable is set while the file cannot be read, so that is reported once.
	unreadable bool
	log        *slog.Logger

	onLoad func(ok bool)
}

// NewStore loads the file and fails if it is missing or invalid. onLoad, if
// not nil, is told about every load attempt, including this first one (for
// metrics).
func NewStore(path string, log *slog.Logger, onLoad func(ok bool)) (*Store, error) {
	s := &Store{path: path, log: log, onLoad: onLoad}
	if err := s.Reload(true); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Get() *Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// Reload reads the file and applies it if its content changed (or always,
// with force). A bad file is reported once and ignored, so a typo in the
// ConfigMap never takes the proxy down: the last good config stays active.
// Content is compared, not modification time, because a ConfigMap update can
// swap in a file of the same size within the clock's resolution.
func (s *Store) Reload(force bool) error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		// Count and report a file that cannot be read once, like a file
		// that cannot be parsed, and not again on every poll.
		s.mu.Lock()
		seen := s.unreadable
		s.unreadable = true
		s.mu.Unlock()
		if seen && !force {
			return nil
		}
		if s.onLoad != nil {
			s.onLoad(false)
		}
		return err
	}
	sum := sha256.Sum256(data)
	s.mu.Lock()
	s.unreadable = false
	unchanged := !force && sum == s.sum
	s.mu.Unlock()
	if unchanged {
		return nil
	}
	cfg, err := Parse(data)
	if s.onLoad != nil {
		s.onLoad(err == nil)
	}
	if err != nil {
		// Remember this content so the same error is logged once, not on
		// every poll.
		s.mu.Lock()
		s.sum = sum
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	s.cfg, s.sum = cfg, sum
	s.mu.Unlock()
	s.log.Info("config loaded", "path", s.path, "upstream", cfg.Upstream, "virtualRepos", cfg.VirtualRepos,
		"streamBlobs", cfg.StreamBlobs, "allowAnonymous", cfg.AllowAnonymous, "passThrough", cfg.PassThrough)
	return nil
}

func (s *Store) Watch(interval time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if err := s.Reload(false); err != nil {
				s.log.Error("config reload failed; keeping previous config", "err", err)
			}
		}
	}
}
