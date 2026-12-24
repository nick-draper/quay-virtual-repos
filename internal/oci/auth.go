// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

// errAuth means Quay refused the credentials (or the scope) at the token
// endpoint. The proxy treats it as "not available in this namespace" and moves
// on; only if every candidate fails this way does the client get a 401.
//
// A login that Quay refused is refused whatever is asked for, so the next
// candidates are answered from memory (see tokenSource.refused) and a wrong
// password reaches the client as a 401 after a single request to Quay.
var errAuth = errors.New("upstream token request unauthorized")

// challenge is the Bearer challenge Quay returns from GET /v2/.
type challenge struct {
	realm   string
	service string
}

// tokenSource discovers Quay's token endpoint and caches repo-scoped tokens.
//
// Clients send Basic credentials to the proxy. The proxy exchanges those same
// credentials at Quay's /v2/auth for a pull token scoped to each candidate
// repository, exactly as podman/CRI-O would. Quay therefore stays the
// authority for who may pull what.
type tokenSource struct {
	client *http.Client

	mu        sync.Mutex
	chal      *challenge
	chalFor   string // upstream base URL the challenge was discovered for
	chalAt    time.Time
	tokens    map[string]cachedToken
	inflight  map[string]*tokenCall
	lastSweep time.Time

	// refused remembers, per login, until when Quay's refusal of that login
	// is trusted. With a login sent, Quay answers 401 at the token endpoint
	// only when it refuses the login itself, never because of the scope
	// (a login without access gets a token that grants nothing). So one 401
	// settles every scope, and a virtual repository with several orgs must
	// not send the same refused password once per org: Quay counts each as a
	// failed login and, while it blocks the account for a moment after a
	// failure, answers the rest with 429.
	refused map[string]time.Time

	// accepted remembers, per login, until when Quay's acceptance of that
	// login is trusted: as long as the token it came with, five minutes at
	// most. A login check on the ping then needs no request to Quay for a
	// login that is already pulling.
	accepted map[string]time.Time
}

type cachedToken struct {
	token   string
	denied  bool // negative entry: Quay refused these credentials for this scope
	expires time.Time
}

// tokenCall is one in-flight token request that concurrent callers share, so
// a pull storm (every node asking for the same image at once) produces one
// request to Quay's token endpoint per repository instead of one per layer.
type tokenCall struct {
	done  chan struct{}
	token string
	err   error
}

const (
	// challengeTTL bounds how long the discovered token endpoint is trusted.
	challengeTTL = 5 * time.Minute
	// deniedTTL is how long a refused login or scope is remembered. Short,
	// so a password put right or a permission granted in Quay starts working
	// within seconds, but long enough that a node with a bad pull secret
	// cannot hammer Quay's login: Quay counts every failed login and blocks
	// the account for longer each time.
	deniedTTL = 10 * time.Second
)

func newTokenSource(client *http.Client) *tokenSource {
	return &tokenSource{
		client:   client,
		tokens:   map[string]cachedToken{},
		refused:  map[string]time.Time{},
		accepted: map[string]time.Time{},
		inflight: map[string]*tokenCall{},
	}
}

func (t *tokenSource) discover(ctx context.Context, upstream *url.URL) (*challenge, error) {
	t.mu.Lock()
	if t.chal != nil && t.chalFor == upstream.String() && time.Since(t.chalAt) < challengeTTL {
		c := t.chal
		t.mu.Unlock()
		return c, nil
	}
	stale := t.chal
	staleFor := t.chalFor
	t.mu.Unlock()

	c, err := t.probe(ctx, upstream)
	if err != nil {
		// Quay is unreachable or unhealthy. Keep using the last good
		// challenge for the same upstream rather than failing every pull;
		// never cache a bad answer.
		if stale != nil && staleFor == upstream.String() {
			return stale, nil
		}
		return nil, err
	}
	t.mu.Lock()
	t.chal, t.chalFor, t.chalAt = c, upstream.String(), time.Now()
	t.mu.Unlock()
	return c, nil
}

// probe asks the upstream's /v2/ endpoint how it wants clients to log in. Only
// two answers are valid: 401 with a Bearer challenge (normal Quay), or 200
// (registry open without tokens). Anything else, such as a 502/503 from the
// router while Quay restarts, is an error and is never cached.
func (t *tokenSource) probe(ctx context.Context, upstream *url.URL) (*challenge, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.String()+"/v2/", nil)
	if err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("discover token endpoint: %w", err)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusUnauthorized:
		for _, h := range resp.Header.Values("WWW-Authenticate") {
			if parsed := parseBearerChallenge(h); parsed != nil {
				if err := checkRealm(upstream, parsed.realm); err != nil {
					return nil, err
				}
				return parsed, nil
			}
		}
		return nil, errors.New("discover token endpoint: 401 from upstream /v2/ without a Bearer challenge")
	case http.StatusOK:
		return &challenge{}, nil
	default:
		return nil, fmt.Errorf("discover token endpoint: status %d from upstream /v2/", resp.StatusCode)
	}
}

// checkRealm refuses a token endpoint that clients' logins must not be sent
// to. The realm is whatever address the upstream names, and Quay names its
// own public host name, which can differ from the address the proxy uses to
// reach it. So the host is trusted, as every registry client trusts it, but
// the address must be a plain http(s) URL and must not step down from https
// to http, which would send logins in clear text.
func checkRealm(upstream *url.URL, realm string) error {
	u, err := url.Parse(realm)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("discover token endpoint: upstream names an invalid token realm %q", realm)
	}
	if upstream.Scheme == "https" && u.Scheme != "https" {
		return fmt.Errorf("discover token endpoint: upstream is https but its token realm %q is not", realm)
	}
	return nil
}

// invalidate drops a cached token, used when Quay rejects a token the proxy
// believed was still valid (for example after Quay restarted with new keys).
func (t *tokenSource) invalidate(upstream *url.URL, authz, repo string) {
	key := cacheKey(upstream.String(), authz, "repository:"+repo+":pull")
	t.mu.Lock()
	delete(t.tokens, key)
	t.mu.Unlock()
}

// token returns a pull token for repo, using the client's Authorization header
// (Basic credentials) or empty for anonymous.
func (t *tokenSource) token(ctx context.Context, upstream *url.URL, authz, repo string) (string, error) {
	return t.tokenFor(ctx, upstream, authz, "repository:"+repo+":pull")
}

// login checks a credential the way `podman login` does: it asks the token
// endpoint for a token with no scope. Quay answers that with a token for any
// account it knows and 401 for one it does not. The answer is cached like any
// other token, so repeated logins do not reach Quay each time. It returns
// errAuth when Quay refuses the credential.
func (t *tokenSource) login(ctx context.Context, upstream *url.URL, authz string) error {
	_, err := t.tokenFor(ctx, upstream, authz, "")
	return err
}

// loginKnown reports whether login would answer from memory, without a
// request to Quay: Quay refused the credential a moment ago, or accepted it
// and that is still trusted.
func (t *tokenSource) loginKnown(upstream *url.URL, authz string) bool {
	if authz == "" {
		return false
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	login := cacheKey(upstream.String(), authz)
	return t.refusedLocked(login, now) || now.Before(t.accepted[login])
}

func (t *tokenSource) tokenFor(ctx context.Context, upstream *url.URL, authz, scope string) (string, error) {
	c, err := t.discover(ctx, upstream)
	if err != nil {
		return "", err
	}
	if c.realm == "" {
		return "", nil
	}
	key := cacheKey(upstream.String(), authz, scope)
	// login names the credential itself, whatever it is used for. It stays
	// empty for a client without a login: Quay answers those per scope.
	login := ""
	if authz != "" {
		login = cacheKey(upstream.String(), authz)
	}

	now := time.Now()
	t.mu.Lock()
	if t.refusedLocked(login, now) {
		t.mu.Unlock()
		return "", errAuth
	}
	if scope == "" && login != "" && now.Before(t.accepted[login]) {
		// A login check for a login Quay accepted a moment ago.
		t.mu.Unlock()
		return "", nil
	}
	if ct, ok := t.tokens[key]; ok && now.Before(ct.expires) {
		t.mu.Unlock()
		if ct.denied {
			return "", errAuth
		}
		return ct.token, nil
	}
	if call, ok := t.inflight[key]; ok {
		t.mu.Unlock()
		select {
		case <-call.done:
			return call.token, call.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	call := &tokenCall{done: make(chan struct{})}
	t.inflight[key] = call
	t.sweepLocked(now)
	t.mu.Unlock()

	// The shared request must not die with the first caller's connection.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	call.token, call.err = t.fetch(fctx, c, authz, scope, key, login, now)
	cancel()
	t.mu.Lock()
	delete(t.inflight, key)
	t.mu.Unlock()
	close(call.done)
	return call.token, call.err
}

func (t *tokenSource) fetch(ctx context.Context, c *challenge, authz, scope, key, login string, now time.Time) (string, error) {
	u, err := url.Parse(c.realm)
	if err != nil {
		return "", fmt.Errorf("bad token realm %q: %w", c.realm, err)
	}
	q := u.Query()
	if c.service != "" {
		q.Set("service", c.service)
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	u.RawQuery = q.Encode()

	if login != "" {
		// A 429 here can be Quay's block on an account after a failed login.
		// Sending the request again sends the password again, so stop as
		// soon as this login is known to be refused: another request with
		// it, on its way at the same time, may have been told so meanwhile.
		ctx = withRetryGate(ctx, func() bool { return !t.isRefused(login) })
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized && login != "":
		// Quay refused the login itself. That holds for every scope.
		t.mu.Lock()
		t.refused[login] = time.Now().Add(deniedTTL)
		delete(t.accepted, login)
		t.mu.Unlock()
		return "", errAuth
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		t.mu.Lock()
		t.tokens[key] = cachedToken{denied: true, expires: now.Add(deniedTTL)}
		t.mu.Unlock()
		return "", errAuth
	case resp.StatusCode == http.StatusTooManyRequests && t.isRefused(login):
		// The block that follows the refusal of this same login.
		return "", errAuth
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("token request: unexpected status %d", resp.StatusCode)
	}
	if login != "" {
		// Quay accepted the login. Whatever was remembered against it is
		// out of date, for example after the password was put right.
		t.mu.Lock()
		delete(t.refused, login)
		t.mu.Unlock()
	}
	var tr struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", fmt.Errorf("token response: %w", err)
	}
	tok := tr.Token
	if tok == "" {
		tok = tr.AccessToken
	}
	if tok == "" {
		return "", errors.New("token response: no token")
	}
	// Registry token spec default is 60s. Refresh 10s early, cap at 5 minutes
	// so a credential revoked in Quay stops working promptly.
	ttl := 60 * time.Second
	if tr.ExpiresIn > 0 {
		ttl = time.Duration(tr.ExpiresIn) * time.Second
	}
	ttl -= 10 * time.Second
	if ttl > 5*time.Minute {
		ttl = 5 * time.Minute
	}
	if ttl > 0 {
		t.mu.Lock()
		t.tokens[key] = cachedToken{token: tok, expires: now.Add(ttl)}
		if login != "" {
			t.accepted[login] = now.Add(ttl)
		}
		t.mu.Unlock()
	}
	return tok, nil
}

func (t *tokenSource) sweepLocked(now time.Time) {
	if now.Sub(t.lastSweep) < time.Minute {
		return
	}
	t.lastSweep = now
	for k, v := range t.tokens {
		if now.After(v.expires) {
			delete(t.tokens, k)
		}
	}
	for k, until := range t.refused {
		if now.After(until) {
			delete(t.refused, k)
		}
	}
	for k, until := range t.accepted {
		if now.After(until) {
			delete(t.accepted, k)
		}
	}
}

// isRefused reports whether Quay refused this login a moment ago.
func (t *tokenSource) isRefused(login string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.refusedLocked(login, time.Now())
}

func (t *tokenSource) refusedLocked(login string, now time.Time) bool {
	if login == "" {
		return false
	}
	until, ok := t.refused[login]
	return ok && now.Before(until)
}

// tokenGrantsPull reports whether a registry JWT says it allows pulling repo.
// Quay issues a token even for a repository the user cannot read, with an
// empty access list, and then answers 401 on use: that is a genuine "not
// here". A 401 for a token that does list the repository means the token
// itself was rejected, which is worth one retry with a new token. The token is
// only inspected, never trusted: Quay still decides. Unparseable tokens
// report false.
func tokenGrantsPull(tok, repo string) bool {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return false
	}
	var claims struct {
		Access []struct {
			Type    string   `json:"type"`
			Name    string   `json:"name"`
			Actions []string `json:"actions"`
		} `json:"access"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return false
	}
	for _, a := range claims.Access {
		if a.Type == "repository" && a.Name == repo {
			for _, act := range a.Actions {
				if act == "pull" || act == "*" {
					return true
				}
			}
		}
	}
	return false
}

// cacheKey never stores raw credentials.
func cacheKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// parseBearerChallenge parses: Bearer realm="https://q/v2/auth",service="q"
func parseBearerChallenge(h string) *challenge {
	scheme, params, ok := strings.Cut(strings.TrimSpace(h), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return nil
	}
	c := &challenge{}
	for _, kv := range splitParams(params) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"`)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "realm":
			c.realm = v
		case "service":
			c.service = v
		}
	}
	if c.realm == "" {
		return nil
	}
	return c
}

// splitParams splits on commas that are not inside quotes.
func splitParams(s string) []string {
	var out []string
	var b strings.Builder
	inQuote := false
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
			b.WriteRune(r)
		case r == ',' && !inQuote:
			out = append(out, b.String())
			b.Reset()
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}
