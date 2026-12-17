// Package config loads, validates and hot-reloads the virtual repo map.
package config

import (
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
		u.RawQuery != "" || u.Fragment != "" {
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

// Namespaces returns every real Quay namespace named in the config, sorted.
// The registry sync job uses it so the two registries stay aligned with
// whatever the proxy serves.
func (c *Config) Namespaces() []string {
	set := map[string]struct{}{}
	for _, orgs := range c.VirtualRepos {
		for _, o := range orgs {
			set[strings.SplitN(o, "/", 2)[0]] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for o := range set {
		out = append(out, o)
	}
	sort.Strings(out)
	return out
}

// UpstreamURL is the parsed Upstream.
func (c *Config) UpstreamURL() *url.URL { return c.upstreamURL }

// Resolve maps a requested repository name to the virtual repo key, and the
// ordered list of real Quay repository names to try.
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
	return "", nil, false
}

// Store holds the active config and reloads it when the file changes.
type Store struct {
	path    string
	mu      sync.RWMutex
	cfg     *Config
	modTime time.Time
	size    int64
	log     *slog.Logger

	// OnLoad, if set, is told about every load attempt (for metrics).
	OnLoad func(ok bool)
}

func NewStore(path string, log *slog.Logger) (*Store, error) {
	s := &Store{path: path, log: log}
	if err := s.Reload(true); err != nil {
		return nil, err
	}
	return s, nil
}

// NewStoreWithHook is NewStore with OnLoad set before the first load.
func NewStoreWithHook(path string, log *slog.Logger, onLoad func(ok bool)) (*Store, error) {
	s := &Store{path: path, log: log, OnLoad: onLoad}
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

// Reload re-reads the file if it changed. A bad file is logged and ignored so
// a typo in the ConfigMap never takes the proxy down.
func (s *Store) Reload(force bool) error {
	fi, err := os.Stat(s.path)
	if err != nil {
		return err
	}
	s.mu.RLock()
	unchanged := !force && fi.ModTime().Equal(s.modTime) && fi.Size() == s.size
	s.mu.RUnlock()
	if unchanged {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	cfg, err := Parse(data)
	if s.OnLoad != nil {
		s.OnLoad(err == nil)
	}
	if err != nil {
		// Remember this file version so the same error is logged once, not
		// every poll, while the last good config stays active.
		s.mu.Lock()
		s.modTime, s.size = fi.ModTime(), fi.Size()
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	s.cfg, s.modTime, s.size = cfg, fi.ModTime(), fi.Size()
	s.mu.Unlock()
	s.log.Info("config loaded", "path", s.path, "upstream", cfg.Upstream, "virtualRepos", cfg.VirtualRepos,
		"streamBlobs", cfg.StreamBlobs, "allowAnonymous", cfg.AllowAnonymous)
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
