// Package regsync compares two container registries and copies what is
// missing, so a main registry and its backup hold the same images.
//
// Comparing uses only the standard registry API (catalog, tag list, manifest
// HEAD). Copying is delegated to skopeo, which is the supported tool for
// moving images between registries.
package regsync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrNotFound means the repository or reference does not exist (or is not
// readable: Quay answers 401 for both).
var ErrNotFound = errors.New("not found")

const acceptManifests = "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json"

// Registry is a minimal read-only registry v2 client with token auth.
type Registry struct {
	Name string // label for logs and reports: "source" or "dest"
	Base *url.URL
	User string
	Pass string
	HTTP *http.Client

	mu     sync.Mutex
	realm  string
	svc    string
	probed bool
	tokens map[string]tok
}

type tok struct {
	value   string
	expires time.Time
}

func NewRegistry(name, base, user, pass string, client *http.Client) (*Registry, error) {
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%s: invalid registry URL %q", name, base)
	}
	return &Registry{Name: name, Base: u, User: user, Pass: pass, HTTP: client, tokens: map[string]tok{}}, nil
}

// Host is the registry host[:port], as used in image references.
func (r *Registry) Host() string { return r.Base.Host }

func (r *Registry) probe(ctx context.Context) error {
	r.mu.Lock()
	done := r.probed
	r.mu.Unlock()
	if done {
		return nil
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, r.Base.String()+"/v2/", nil)
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s: cannot reach registry: %w", r.Name, err)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	realm, svc := "", ""
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		for _, h := range resp.Header.Values("WWW-Authenticate") {
			scheme, params, _ := strings.Cut(strings.TrimSpace(h), " ")
			if !strings.EqualFold(scheme, "bearer") {
				continue
			}
			for _, kv := range strings.Split(params, ",") {
				k, v, _ := strings.Cut(strings.TrimSpace(kv), "=")
				v = strings.Trim(v, `"`)
				switch strings.ToLower(k) {
				case "realm":
					realm = v
				case "service":
					svc = v
				}
			}
		}
		if realm == "" {
			return fmt.Errorf("%s: registry gave 401 without a Bearer challenge", r.Name)
		}
	default:
		return fmt.Errorf("%s: registry /v2/ answered status %d", r.Name, resp.StatusCode)
	}
	r.mu.Lock()
	r.realm, r.svc, r.probed = realm, svc, true
	r.mu.Unlock()
	return nil
}

func (r *Registry) token(ctx context.Context, scope string) (string, error) {
	if err := r.probe(ctx); err != nil {
		return "", err
	}
	r.mu.Lock()
	realm, svc := r.realm, r.svc
	if t, ok := r.tokens[scope]; ok && time.Now().Before(t.expires) {
		r.mu.Unlock()
		return t.value, nil
	}
	r.mu.Unlock()
	if realm == "" {
		return "", nil
	}
	u, err := url.Parse(realm)
	if err != nil {
		return "", fmt.Errorf("%s: bad token realm %q", r.Name, realm)
	}
	q := u.Query()
	if svc != "" {
		q.Set("service", svc)
	}
	q.Set("scope", scope)
	u.RawQuery = q.Encode()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if r.User != "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(r.User+":"+r.Pass)))
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s: token request: %w", r.Name, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", fmt.Errorf("%s: login refused for user %q (status %d)", r.Name, r.User, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: token request status %d", r.Name, resp.StatusCode)
	}
	var tr struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", fmt.Errorf("%s: token response: %w", r.Name, err)
	}
	if tr.Token == "" {
		tr.Token = tr.AccessToken
	}
	ttl := 50 * time.Second
	if tr.ExpiresIn > 20 {
		ttl = time.Duration(tr.ExpiresIn-10) * time.Second
	}
	if ttl > 5*time.Minute {
		ttl = 5 * time.Minute
	}
	r.mu.Lock()
	r.tokens[scope] = tok{value: tr.Token, expires: time.Now().Add(ttl)}
	r.mu.Unlock()
	return tr.Token, nil
}

// do sends a request with a token for scope, retrying transient failures.
func (r *Registry) do(ctx context.Context, method, rawURL, scope string) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * 500 * time.Millisecond):
			}
		}
		t, err := r.token(ctx, scope)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", acceptManifests)
		if t != "" {
			req.Header.Set("Authorization", "Bearer "+t)
		}
		resp, err := r.HTTP.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
			continue
		}
		return resp, nil
	}
	return nil, fmt.Errorf("%s: %s %s: %w", r.Name, method, rawURL, lastErr)
}

// Catalog lists every repository the user can see. It follows pagination.
func (r *Registry) Catalog(ctx context.Context) ([]string, error) {
	next := r.Base.String() + "/v2/_catalog?n=100"
	var all []string
	for page := 0; next != "" && page < 10000; page++ {
		resp, err := r.do(ctx, http.MethodGet, next, "registry:catalog:*")
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			return nil, fmt.Errorf("%s: catalog status %d (use --repos-file if this registry has no catalog)", r.Name, resp.StatusCode)
		}
		var body struct {
			Repositories []string `json:"repositories"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&body)
		link := resp.Header.Get("Link")
		reqURL := resp.Request.URL
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: catalog response: %w", r.Name, err)
		}
		all = append(all, body.Repositories...)
		next = nextLink(reqURL, link)
	}
	return all, nil
}

// Tags lists the tags of repo. A missing repository returns ErrNotFound.
func (r *Registry) Tags(ctx context.Context, repo string) ([]string, error) {
	next := r.Base.String() + "/v2/" + repo + "/tags/list?n=1000"
	scope := "repository:" + repo + ":pull"
	all := []string{}
	for page := 0; next != "" && page < 10000; page++ {
		resp, err := r.do(ctx, http.MethodGet, next, scope)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized ||
			resp.StatusCode == http.StatusForbidden {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			return nil, ErrNotFound
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("%s: tags of %s: status %d", r.Name, repo, resp.StatusCode)
		}
		var body struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&body)
		link := resp.Header.Get("Link")
		reqURL := resp.Request.URL
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: tags of %s: %w", r.Name, repo, err)
		}
		all = append(all, body.Tags...)
		next = nextLink(reqURL, link)
	}
	return all, nil
}

// Digest returns the manifest digest a tag points at.
func (r *Registry) Digest(ctx context.Context, repo, tag string) (string, error) {
	resp, err := r.do(ctx, http.MethodHead, r.Base.String()+"/v2/"+repo+"/manifests/"+tag, "repository:"+repo+":pull")
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		d := resp.Header.Get("Docker-Content-Digest")
		if d == "" {
			return "", fmt.Errorf("%s: %s:%s: registry sent no Docker-Content-Digest", r.Name, repo, tag)
		}
		return d, nil
	case http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden:
		return "", ErrNotFound
	default:
		return "", fmt.Errorf("%s: %s:%s: status %d", r.Name, repo, tag, resp.StatusCode)
	}
}

func nextLink(base *url.URL, link string) string {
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
