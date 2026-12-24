// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A wrong password for an account that exists must come back as a login
// error. Quay answers 401 for the first org and then, because it blocks the
// account for a moment after a failed login, 429 for the others. Reporting
// that mix as 502 hides the cause, and asking again sends the refused
// password once more, which Quay counts as one more failed login.
func TestWrongPasswordIsALoginError(t *testing.T) {
	for _, path := range []string{"/tags/list", "/manifests/latest", "/manifests/" + d119, "/blobs/" + dBlob} {
		t.Run(path, func(t *testing.T) {
			h := setup(t, "")
			h.q.lockout = 5 // longer than the retries would wait
			resp, body := h.get(t, "GET", repoPath+path, "cluster", "wrong")
			if resp.StatusCode != http.StatusUnauthorized ||
				!strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") {
				t.Fatalf("want 401 with a Basic challenge, got %d %s", resp.StatusCode, body)
			}
			if n := h.q.authHits.Load(); n != 1 {
				t.Errorf("the refused password went to the registry %d times; want once", n)
			}
			if n := h.q.failed("cluster"); n != 1 {
				t.Errorf("the registry counted %d failed logins; want 1", n)
			}
		})
	}
}

// A refused login is remembered for the login as a whole, so a later request
// with it is answered without asking the registry, whatever it asks for. The
// right password is another login and is not held back.
func TestRefusedLoginIsRememberedForEveryScope(t *testing.T) {
	h := setup(t, "")
	if resp, _ := h.get(t, "GET", "/v2/", "cluster", "wrong"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("login with a wrong password: want 401, got %d", resp.StatusCode)
	}
	asked := h.q.authHits.Load()
	for _, path := range []string{"/tags/list", "/manifests/" + d119} {
		if resp, _ := h.get(t, "GET", repoPath+path, "cluster", "wrong"); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s with the refused login: want 401, got %d", path, resp.StatusCode)
		}
	}
	if n := h.q.authHits.Load(); n != asked {
		t.Errorf("the refused login went to the registry %d more times; want 0", n-asked)
	}
	if resp, body := h.get(t, "GET", repoPath+"/tags/list", "cluster", "s3cret"); resp.StatusCode != http.StatusOK {
		t.Fatalf("the right password must not be held back: got %d %s", resp.StatusCode, body)
	}

	// Once the refusal is forgotten the registry is asked again, once.
	h.p.tokens.mu.Lock()
	for k := range h.p.tokens.refused {
		h.p.tokens.refused[k] = time.Now().Add(-time.Second)
	}
	h.p.tokens.mu.Unlock()
	asked = h.q.authHits.Load()
	if resp, _ := h.get(t, "GET", repoPath+"/tags/list", "cluster", "wrong"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}
	if n := h.q.authHits.Load() - asked; n != 1 {
		t.Errorf("after the refusal was forgotten the registry was asked %d times; want once", n)
	}
}

// Another client's failed login blocks the account for a moment. A request
// with the right password waits that out instead of failing, and does not
// add to the failed logins.
func TestRightPasswordWaitsOutAnotherClientsFailedLogin(t *testing.T) {
	h := setup(t, "")
	h.q.lockout = 1
	if resp, _ := h.get(t, "GET", "/v2/", "cluster", "wrong"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("login with a wrong password: want 401, got %d", resp.StatusCode)
	}
	resp, body := h.get(t, "GET", repoPath+"/tags/list", "cluster", "s3cret")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "v1.20.1") {
		t.Fatalf("tags with the right password: %d %s", resp.StatusCode, body)
	}
	if n := h.q.failed("cluster"); n != 1 {
		t.Errorf("the registry counted %d failed logins; want 1", n)
	}
	_, metrics := h.get(t, "GET", "/metrics", "", "")
	if !strings.Contains(metrics, `quay_virtual_repos_events_total{event="rate_limit_retry"} 1`) {
		t.Errorf("metrics do not count one retry")
	}
}

// tokenEndpoint is a registry that answers only /v2/ and /v2/auth, for tests
// of the token logic by itself.
func tokenEndpoint(t *testing.T, auth http.HandlerFunc) *url.URL {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/auth" {
			auth(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/v2/auth",service="t"`, srv.URL))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// Two requests with the same wrong password are on their way at once. The
// first is refused with 401. The second meets Quay's block and gets 429. It
// must end as a login error too, and must not be sent again: by then the
// proxy knows the password is wrong.
func TestRequestInFlightForARefusedLoginIsNotSentAgain(t *testing.T) {
	firstArrived, releaseFirst, firstDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var second atomic.Int32
	upstream := tokenEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("scope"), "first") {
			close(firstArrived)
			<-releaseFirst
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		second.Add(1)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	rt := newRetryTransport(nil, nil)
	// While the second request waits to be sent again, the first is refused.
	var once sync.Once
	rt.sleep = func(context.Context, time.Duration) error {
		once.Do(func() { close(releaseFirst) })
		<-firstDone
		return nil
	}
	ts := newTokenSource(&http.Client{Transport: rt})
	const authz = "Basic d3Jvbmc6d3Jvbmc="

	go func() {
		defer close(firstDone)
		if _, err := ts.tokenFor(context.Background(), upstream, authz, "repository:first:pull"); !errors.Is(err, errAuth) {
			t.Errorf("first request: want errAuth, got %v", err)
		}
	}()
	<-firstArrived
	_, err := ts.tokenFor(context.Background(), upstream, authz, "repository:second:pull")
	if !errors.Is(err, errAuth) {
		t.Errorf("second request: want errAuth, got %v", err)
	}
	if n := second.Load(); n != 1 {
		t.Errorf("the second request was sent %d times; want once", n)
	}
}

// Only a refused login is remembered for every scope. Quay answers 401 to a
// client without a login for some scopes and not for others, and a 403 is
// about one scope, so neither may shut out the next scope.
func TestOtherRefusalsStayWithTheirScope(t *testing.T) {
	for _, c := range []struct {
		name, authz string
		status      int
	}{
		{"no login, 401", "", http.StatusUnauthorized},
		{"login, 403", "Basic dTpw", http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			var asked atomic.Int32
			upstream := tokenEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				if strings.Contains(r.URL.Query().Get("scope"), "open") {
					w.Write([]byte(`{"token":"t"}`))
					return
				}
				w.WriteHeader(c.status)
			})
			ts := newTokenSource(&http.Client{})
			if _, err := ts.tokenFor(context.Background(), upstream, c.authz, "repository:closed:pull"); !errors.Is(err, errAuth) {
				t.Fatalf("closed scope: want errAuth, got %v", err)
			}
			tok, err := ts.tokenFor(context.Background(), upstream, c.authz, "repository:open:pull")
			if err != nil || tok != "t" || asked.Load() != 2 {
				t.Fatalf("open scope: token %q, err %v after %d requests; want the token after 2", tok, err, asked.Load())
			}
		})
	}
}

// A 429 for a login that has not been refused stays an upstream error: the
// registry may simply be limiting requests.
func TestRateLimitedLoginIsNotALoginError(t *testing.T) {
	upstream := tokenEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	rt := newRetryTransport(nil, nil)
	rt.sleep = func(context.Context, time.Duration) error { return nil }
	ts := newTokenSource(&http.Client{Transport: rt})
	_, err := ts.tokenFor(context.Background(), upstream, "Basic dTpw", "repository:a:pull")
	if err == nil || errors.Is(err, errAuth) || !strings.Contains(err.Error(), "429") {
		t.Fatalf("want an upstream error that names 429, got %v", err)
	}
}
