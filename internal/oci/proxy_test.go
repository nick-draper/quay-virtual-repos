// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
	"github.com/nick-draper/quay-virtual-repos/internal/metrics"
)

// ---------------------------------------------------------------------------
// Fake Quay: Bearer challenge on /v2/, Basic->token exchange at /v2/auth with
// tokens scoped to one repo, 401 for repos the token doesn't cover (as Quay
// does for missing/unreadable repos), and blob downloads redirected to a
// separate "object storage" server with a pre-signed URL.
// ---------------------------------------------------------------------------

type fakeRepo struct {
	manifests map[string]string // ref (tag or digest) -> body
	blobs     map[string]string // digest -> content
	tags      []string
}

type fakeQuay struct {
	t        *testing.T
	srv      *httptest.Server
	storage  *httptest.Server
	users    map[string]string // user -> password
	denied   map[string]bool   // "user|repo" -> no access
	repos    map[string]*fakeRepo
	fail500  map[string]bool // repo -> respond 500
	authHits atomic.Int64

	mu              sync.Mutex
	storageSawAuthz bool

	// v1 test hooks
	down           atomic.Bool     // every request answers 503 (Quay restarting)
	rejectToken    map[string]bool // repo -> answer 401 invalid_token once
	hits           map[string]int  // repo -> registry requests seen
	storageProxy   bool            // redirect blobs to this host's /_storage_proxy/
	signForGetOnly bool            // pre-signed URLs valid for GET only (real S3)
	stallStorage   chan struct{}   // if set, storage sends half then blocks on it
	authDelay      time.Duration
	limitAuth      atomic.Int32 // this many token requests answer 429 first
	tagsLinkBase   string       // put in front of the tag list's next-page link, e.g. another host
	dropConns      atomic.Bool  // every connection is closed without an answer (Quay unreachable)
	dropped        atomic.Int64 // requests that arrived while dropConns was set

	// Quay's block after a failed login. With lockout set, a wrong password
	// for an account that exists answers 401 and counts as a failed login,
	// and the next lockout logins with that account name answer 429, the
	// right password included. Refusals inside the block are not counted.
	// Real Quay measures the block in time (half a second after one
	// failure, about doubling with each further one); counting logins
	// instead keeps the tests independent of the clock.
	lockout      int
	blockLeft    map[string]int // user -> logins still to refuse with 429
	failedLogins map[string]int // user -> failed logins Quay counted
}

// failed reports how many failed logins the fake Quay counted for user.
func (q *fakeQuay) failed(user string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.failedLogins[user]
}

func newFakeQuay(t *testing.T) *fakeQuay {
	q := &fakeQuay{
		t:       t,
		users:   map[string]string{"cluster": "s3cret", "svc": "svcpass"},
		denied:  map[string]bool{},
		repos:   map[string]*fakeRepo{},
		fail500: map[string]bool{},

		rejectToken: map[string]bool{},
		hits:        map[string]int{},

		blockLeft:    map[string]int{},
		failedLogins: map[string]int{},
	}
	q.storage = httptest.NewServer(http.HandlerFunc(q.serveStorage))
	q.srv = httptest.NewServer(http.HandlerFunc(q.serveQuay))
	t.Cleanup(func() { q.srv.Close(); q.storage.Close() })
	return q
}

func (q *fakeQuay) serveStorage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		q.mu.Lock()
		q.storageSawAuthz = true
		q.mu.Unlock()
		http.Error(w, "only one auth mechanism allowed", http.StatusBadRequest)
		return
	}
	sig := r.URL.Query().Get("sig")
	method := r.URL.Query().Get("m")
	if sig != "ok" || method != r.Method {
		http.Error(w, "signature mismatch", http.StatusForbidden)
		return
	}
	content := r.URL.Query().Get("c")
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.Header().Set("Content-Type", "application/octet-stream")
	if r.Method == http.MethodHead {
		return
	}
	if q.stallStorage != nil {
		io.WriteString(w, content[:len(content)/2])
		w.(http.Flusher).Flush()
		select {
		case <-q.stallStorage:
		case <-r.Context().Done():
		}
		return
	}
	io.WriteString(w, content)
}

func (q *fakeQuay) serveQuay(w http.ResponseWriter, r *http.Request) {
	if q.down.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if q.dropConns.Load() {
		q.dropped.Add(1)
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
			}
		}
		return
	}
	if strings.HasPrefix(r.URL.Path, "/_storage_proxy/") {
		q.serveStorage(w, r)
		return
	}
	switch {
	case r.URL.Path == "/v2/":
		w.Header().Set("WWW-Authenticate",
			fmt.Sprintf(`Bearer realm="%s/v2/auth",service="quay.test"`, q.srv.URL))
		w.WriteHeader(http.StatusUnauthorized)
		return
	case r.URL.Path == "/v2/auth":
		q.authHits.Add(1)
		time.Sleep(q.authDelay)
		if q.limitAuth.Add(-1) >= 0 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		user := "anonymous"
		if h := r.Header.Get("Authorization"); h != "" {
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(h, "Basic "))
			u, p, _ := strings.Cut(string(raw), ":")
			if q.lockout > 0 && q.users[u] != "" {
				q.mu.Lock()
				blocked := q.blockLeft[u] > 0
				switch {
				case blocked:
					q.blockLeft[u]--
				case q.users[u] != p:
					q.failedLogins[u]++
					q.blockLeft[u] = q.lockout
				}
				q.mu.Unlock()
				if blocked {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					io.WriteString(w, "Too many login attempts.")
					return
				}
			}
			if q.users[u] != p || q.users[u] == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			user = u
		}
		if r.URL.Query().Get("service") != "quay.test" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		scope := r.URL.Query().Get("scope") // repository:<repo>:pull
		repo := strings.TrimSuffix(strings.TrimPrefix(scope, "repository:"), ":pull")
		grant := repo
		if _, ok := q.repos[repo]; !ok || q.denied[user+"|"+repo] || user == "anonymous" {
			grant = "-" // Quay issues a token with no access
		}
		json.NewEncoder(w).Encode(map[string]any{"token": "tok|" + grant, "expires_in": 300})
		return
	}

	rest := strings.TrimPrefix(r.URL.Path, "/v2/")
	var repo, kind, ref string
	for _, k := range []string{"/manifests/", "/blobs/"} {
		if i := strings.LastIndex(rest, k); i > 0 {
			repo, kind, ref = rest[:i], strings.Trim(k, "/"), rest[i+len(k):]
		}
	}
	if strings.HasSuffix(rest, "/tags/list") {
		repo, kind = strings.TrimSuffix(rest, "/tags/list"), "tags"
	}
	if repo == "" {
		http.NotFound(w, r)
		return
	}
	q.mu.Lock()
	q.hits[repo]++
	reject := q.rejectToken[repo]
	delete(q.rejectToken, repo)
	q.mu.Unlock()
	if reject {
		w.Header().Set("WWW-Authenticate", `Bearer realm="x",error="invalid_token"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Authorization") != "Bearer tok|"+repo {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if q.fail500[repo] {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	fr := q.repos[repo]
	switch kind {
	case "manifests":
		body, ok := fr.manifests[ref]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("a", 64))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method != http.MethodHead {
			io.WriteString(w, body)
		}
	case "blobs":
		content, ok := fr.blobs[ref]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		signed := r.Method
		if q.signForGetOnly {
			signed = http.MethodGet
		}
		loc := fmt.Sprintf("%s/bucket/%s?sig=ok&m=%s&c=%s", q.storage.URL, ref, signed, content)
		if q.storageProxy {
			loc = fmt.Sprintf("%s/_storage_proxy/%s?sig=ok&m=%s&c=%s", q.srv.URL, ref, signed, content)
		}
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusFound)
	case "tags":
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n == 0 || n > 2 {
			n = 2 // small page cap so Link pagination is exercised
		}
		last := r.URL.Query().Get("last")
		var page []string
		started := last == ""
		for _, t := range fr.tags {
			if started {
				page = append(page, t)
				if len(page) == n {
					break
				}
			}
			if t == last {
				started = true
			}
		}
		if len(page) == n && page[len(page)-1] != fr.tags[len(fr.tags)-1] {
			w.Header().Set("Link", fmt.Sprintf(`<%s/v2/%s/tags/list?n=%d&last=%s>; rel="next"`, q.tagsLinkBase, repo, n, page[len(page)-1]))
		}
		json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": page})
	}
}

// ---------------------------------------------------------------------------

const (
	d119  = "sha256:1119111911191119111911191119111911191119111911191119111911191119"
	d120  = "sha256:1120112011201120112011201120112011201120112011201120112011201120"
	dBlob = "sha256:b10bb10bb10bb10bb10bb10bb10bb10bb10bb10bb10bb10bb10bb10bb10bb10b"
	dNone = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
)

type harness struct {
	p       *Proxy
	q       *fakeQuay
	proxy   *httptest.Server
	store   *config.Store
	cfgPath string
}

func setup(t *testing.T, extra string) *harness {
	t.Helper()
	return setupOpts(t, extra, Options{})
}

func setupOpts(t *testing.T, extra string, opts Options) *harness {
	t.Helper()
	return setupLog(t, extra, opts, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func setupLog(t *testing.T, extra string, opts Options, log *slog.Logger) *harness {
	t.Helper()
	q := newFakeQuay(t)
	q.repos["pipelines-1-19/openshift-pipelines/controller"] = &fakeRepo{
		manifests: map[string]string{d119: `{"v":"1.19"}`, "latest": `{"tag":"1.19"}`},
		blobs:     map[string]string{dBlob: "layer119"},
		tags:      []string{"latest", "v1.19.0"},
	}
	q.repos["pipelines-1-20/openshift-pipelines/controller"] = &fakeRepo{
		manifests: map[string]string{d120: `{"v":"1.20"}`, "latest": `{"tag":"1.20"}`},
		blobs:     map[string]string{},
		tags:      []string{"latest", "v1.20.0", "v1.20.1"},
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg := fmt.Sprintf(`{"upstream":%q,"virtualRepos":{"redhat-operators":["pipelines-1-20","pipelines-1-19"]}%s}`,
		q.srv.URL, extra)
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.NewStore(path, log, nil)
	if err != nil {
		t.Fatal(err)
	}
	opts.ServiceUsername, opts.ServicePassword = "svc", "svcpass"
	p := NewProxy(store, &http.Client{Timeout: 10 * time.Second}, log, metrics.New("dev"), opts)
	mux := http.NewServeMux()
	mux.Handle("/v2/", p)
	mux.Handle("/v2", p)
	mux.Handle("/metrics", p.m)
	ps := httptest.NewServer(mux)
	t.Cleanup(ps.Close)
	return &harness{p: p, q: q, proxy: ps, store: store, cfgPath: path}
}

var noFollow = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (h *harness) get(t *testing.T, method, path, user, pass string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, h.proxy.URL+path, nil)
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := noFollow.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

const repoPath = "/v2/redhat-operators/openshift-pipelines/controller"

func TestPingChallengesWithBasic(t *testing.T) {
	h := setup(t, "")
	resp, _ := h.get(t, "GET", "/v2/", "", "")
	if resp.StatusCode != 401 || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") {
		t.Fatalf("want 401 Basic challenge, got %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	resp, _ = h.get(t, "GET", "/v2/", "cluster", "s3cret")
	if resp.StatusCode != 200 {
		t.Fatalf("authenticated ping: want 200, got %d", resp.StatusCode)
	}
}

func TestDigestFoundInOlderNamespace(t *testing.T) {
	h := setup(t, "")
	resp, body := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != `{"v":"1.19"}` {
		t.Fatalf("want 1.19 manifest, got %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Docker-Content-Digest") == "" || resp.Header.Get("Content-Type") == "" {
		t.Fatal("manifest headers not passed through")
	}
}

func TestDigestFoundInNewerNamespace(t *testing.T) {
	h := setup(t, "")
	resp, body := h.get(t, "GET", repoPath+"/manifests/"+d120, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != `{"v":"1.20"}` {
		t.Fatalf("want 1.20 manifest, got %d %s", resp.StatusCode, body)
	}
}

func TestTagResolvesToFirstNamespace(t *testing.T) {
	h := setup(t, "")
	_, body := h.get(t, "GET", repoPath+"/manifests/latest", "cluster", "s3cret")
	if body != `{"tag":"1.20"}` {
		t.Fatalf("tag should resolve in order (1.20 first), got %s", body)
	}
}

func TestHeadManifest(t *testing.T) {
	h := setup(t, "")
	resp, body := h.get(t, "HEAD", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != "" || resp.Header.Get("Content-Length") == "" {
		t.Fatalf("HEAD: got %d body=%q len=%q", resp.StatusCode, body, resp.Header.Get("Content-Length"))
	}
}

func TestMissingDigest404(t *testing.T) {
	h := setup(t, "")
	resp, body := h.get(t, "GET", repoPath+"/manifests/"+dNone, "cluster", "s3cret")
	if resp.StatusCode != 404 || !strings.Contains(body, "MANIFEST_UNKNOWN") {
		t.Fatalf("want 404 MANIFEST_UNKNOWN, got %d %s", resp.StatusCode, body)
	}
}

func TestBlobRedirectRelayedWithoutCredentials(t *testing.T) {
	h := setup(t, "")
	resp, _ := h.get(t, "GET", repoPath+"/blobs/"+dBlob, "cluster", "s3cret")
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("want 307, got %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, h.q.storage.URL) {
		t.Fatalf("redirect should point at storage, got %q", loc)
	}
	// The client follows with no credentials: pre-signed URL is enough.
	r2, err := http.Get(loc)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	if r2.StatusCode != 200 || string(b) != "layer119" {
		t.Fatalf("storage fetch: %d %s", r2.StatusCode, b)
	}
}

func TestBlobStreamMode(t *testing.T) {
	h := setup(t, `,"streamBlobs":true`)
	resp, body := h.get(t, "GET", repoPath+"/blobs/"+dBlob, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != "layer119" {
		t.Fatalf("stream mode: got %d %q", resp.StatusCode, body)
	}
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	if h.q.storageSawAuthz {
		t.Fatal("Quay token leaked to object storage")
	}
}

func TestHeadBlobFollowsServerSide(t *testing.T) {
	h := setup(t, "")
	resp, _ := h.get(t, "HEAD", repoPath+"/blobs/"+dBlob, "cluster", "s3cret")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Length") != "8" {
		t.Fatalf("HEAD blob: got %d len=%q", resp.StatusCode, resp.Header.Get("Content-Length"))
	}
}

func TestTagsMergedAcrossNamespacesWithPagination(t *testing.T) {
	h := setup(t, "")
	// Force small pages upstream so Link pagination is exercised.
	resp, body := h.get(t, "GET", repoPath+"/tags/list", "cluster", "s3cret")
	if resp.StatusCode != 200 {
		t.Fatalf("tags: %d %s", resp.StatusCode, body)
	}
	var out struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	json.Unmarshal([]byte(body), &out)
	want := "latest,v1.19.0,v1.20.0,v1.20.1"
	if strings.Join(out.Tags, ",") != want || out.Name != "redhat-operators/openshift-pipelines/controller" {
		t.Fatalf("tags: got name=%s %v, want %s", out.Name, out.Tags, want)
	}
}

func TestBadCredentials401(t *testing.T) {
	h := setup(t, "")
	resp, _ := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "wrong")
	if resp.StatusCode != 401 || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") {
		t.Fatalf("want 401 Basic, got %d", resp.StatusCode)
	}
}

func TestNoCredentials401UnlessAnonymous(t *testing.T) {
	h := setup(t, "")
	resp, _ := h.get(t, "GET", repoPath+"/manifests/"+d119, "", "")
	if resp.StatusCode != 401 {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}
	h2 := setup(t, `,"allowAnonymous":true`)
	resp, body := h2.get(t, "GET", repoPath+"/manifests/"+d119, "", "")
	if resp.StatusCode != 200 || body != `{"v":"1.19"}` {
		t.Fatalf("anonymous mode with service credentials: got %d %s", resp.StatusCode, body)
	}
}

func TestQuayPermissionsRespected(t *testing.T) {
	h := setup(t, "")
	h.q.denied["cluster|pipelines-1-19/openshift-pipelines/controller"] = true
	resp, _ := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 404 {
		t.Fatalf("user without access to 1.19 should not see it, got %d", resp.StatusCode)
	}
}

func TestUpstreamErrorFallsThrough(t *testing.T) {
	h := setup(t, "")
	h.q.fail500["pipelines-1-20/openshift-pipelines/controller"] = true
	resp, body := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != `{"v":"1.19"}` {
		t.Fatalf("should fall through 500 to next namespace, got %d %s", resp.StatusCode, body)
	}
	h.q.fail500["pipelines-1-19/openshift-pipelines/controller"] = true
	resp, _ = h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 502 {
		t.Fatalf("all upstreams failing: want 502, got %d", resp.StatusCode)
	}
}

func TestReadOnly(t *testing.T) {
	h := setup(t, "")
	for _, c := range []struct{ method, path string }{
		{"PUT", repoPath + "/manifests/latest"},
		{"DELETE", repoPath + "/manifests/" + d119},
		{"POST", repoPath + "/blobs/uploads/"},
		{"GET", repoPath + "/blobs/uploads/abc"},
	} {
		resp, _ := h.get(t, c.method, c.path, "cluster", "s3cret")
		if resp.StatusCode != 405 {
			t.Errorf("%s %s: want 405, got %d", c.method, c.path, resp.StatusCode)
		}
	}
}

func TestOnlyVirtualNamespacesServed(t *testing.T) {
	h := setup(t, "")
	resp, _ := h.get(t, "GET", "/v2/pipelines-1-19/openshift-pipelines/controller/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 404 {
		t.Fatalf("direct namespace access should be 404, got %d", resp.StatusCode)
	}
	resp, _ = h.get(t, "GET", "/v2/redhat-operators/%2e%2e/pipelines-1-19/x/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode == 200 {
		t.Fatal("path traversal must not resolve")
	}
}

func TestTokenCached(t *testing.T) {
	h := setup(t, "")
	h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	before := h.q.authHits.Load()
	h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if after := h.q.authHits.Load(); after != before {
		t.Fatalf("token should be cached: %d extra token requests", after-before)
	}
}

func TestConfigHotReloadRetiresVersion(t *testing.T) {
	h := setup(t, "")
	resp, _ := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 200 {
		t.Fatalf("precondition: %d", resp.StatusCode)
	}
	cfg := fmt.Sprintf(`{"upstream":%q,"virtualRepos":{"redhat-operators":["pipelines-1-20"]}}`, h.q.srv.URL)
	os.WriteFile(h.cfgPath, []byte(cfg), 0o644)
	future := time.Now().Add(time.Minute)
	os.Chtimes(h.cfgPath, future, future)
	if err := h.store.Reload(false); err != nil {
		t.Fatal(err)
	}
	resp, _ = h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 404 {
		t.Fatalf("after retiring 1.19, digest should be gone: %d", resp.StatusCode)
	}
	// A broken config is ignored and the last good one kept.
	os.WriteFile(h.cfgPath, []byte(`{not json`), 0o644)
	os.Chtimes(h.cfgPath, future.Add(time.Minute), future.Add(time.Minute))
	if err := h.store.Reload(false); err == nil {
		t.Fatal("expected parse error")
	}
	resp, _ = h.get(t, "GET", repoPath+"/manifests/"+d120, "cluster", "s3cret")
	if resp.StatusCode != 200 {
		t.Fatalf("last good config should still serve: %d", resp.StatusCode)
	}
}

func TestMetricsShowWhichNamespaceServed(t *testing.T) {
	h := setup(t, "")
	h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	resp, err := http.Get(h.proxy.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	want := `quay_virtual_repos_upstream_total{virtual="redhat-operators",org="pipelines-1-19",kind="manifest",result="hit"} 1`
	if !strings.Contains(string(b), want) {
		t.Fatalf("metrics missing %s\n%s", want, b)
	}
}
