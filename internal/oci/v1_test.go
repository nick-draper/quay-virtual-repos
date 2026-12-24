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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/metrics"
)

const (
	repo119 = "pipelines-1-19/openshift-pipelines/controller"
	repo120 = "pipelines-1-20/openshift-pipelines/controller"
)

// Regression: 0.1.0 cached "no auth needed" forever if Quay answered 503 on
// the very first request, and then reported every image as missing.
func TestUpstreamDownAtStartupIsNotCached(t *testing.T) {
	h := setup(t, "")
	h.q.down.Store(true)
	resp, _ := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 502 {
		t.Fatalf("Quay down: want 502 (so the client uses its next mirror), got %d", resp.StatusCode)
	}
	h.q.down.Store(false)
	resp, body := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != `{"v":"1.19"}` {
		t.Fatalf("after Quay recovers: want 200, got %d %s", resp.StatusCode, body)
	}
}

func TestReadyFollowsUpstream(t *testing.T) {
	h := setup(t, "")
	p := h.p
	if err := p.Ready(t.Context()); err != nil {
		t.Fatalf("ready: %v", err)
	}
	h.q.down.Store(true)
	if err := p.Ready(t.Context()); err == nil {
		t.Fatal("readiness must fail while Quay is down, even after an earlier success")
	}
}

// A tag must never silently resolve to an older namespace because the newer
// one errored. Digests may fall through (same content wherever it is).
func TestTagDoesNotFallThroughUpstreamError(t *testing.T) {
	h := setup(t, "")
	h.q.fail500[repo120] = true
	resp, body := h.get(t, "GET", repoPath+"/manifests/latest", "cluster", "s3cret")
	if resp.StatusCode != 502 {
		t.Fatalf("tag with failing first namespace: want 502, got %d %s", resp.StatusCode, body)
	}
	resp, _ = h.get(t, "GET", repoPath+"/tags/list", "cluster", "s3cret")
	if resp.StatusCode != 502 {
		t.Fatalf("partial tag list must be 502, got %d", resp.StatusCode)
	}
}

func TestRejectedTokenIsRefreshedOnce(t *testing.T) {
	h := setup(t, "")
	h.get(t, "GET", repoPath+"/manifests/"+d120, "cluster", "s3cret") // warm the token cache
	h.q.mu.Lock()
	h.q.rejectToken[repo120] = true
	h.q.mu.Unlock()
	resp, body := h.get(t, "GET", repoPath+"/manifests/"+d120, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != `{"v":"1.20"}` {
		t.Fatalf("token rejected by Quay should be refreshed and retried, got %d %s", resp.StatusCode, body)
	}
}

func TestConcurrentPullsShareOneTokenRequest(t *testing.T) {
	h := setup(t, "")
	h.q.authDelay = 100 * time.Millisecond
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("GET", h.proxy.URL+repoPath+"/manifests/"+d120, nil)
			req.SetBasicAuth("cluster", "s3cret")
			resp, err := noFollow.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("status %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	if n := h.q.authHits.Load(); n != 1 {
		t.Fatalf("40 concurrent pulls of one repo should make 1 token request, made %d", n)
	}
}

func TestBadCredentialsAreNotReplayedToQuay(t *testing.T) {
	h := setup(t, "")
	h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "wrong")
	before := h.q.authHits.Load()
	for i := 0; i < 5; i++ {
		resp, _ := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "wrong")
		if resp.StatusCode != 401 {
			t.Fatalf("want 401, got %d", resp.StatusCode)
		}
	}
	if after := h.q.authHits.Load(); after != before {
		t.Fatalf("refused login should be remembered briefly: %d extra login attempts at Quay", after-before)
	}
}

func TestLocationCacheSkipsNamespacesAlreadyKnownToMiss(t *testing.T) {
	h := setup(t, `,"streamBlobs":true`)
	h.get(t, "GET", repoPath+"/blobs/"+dBlob, "cluster", "s3cret") // found in 1.19 after missing 1.20
	h.q.mu.Lock()
	before := h.q.hits[repo120]
	h.q.mu.Unlock()
	resp, body := h.get(t, "GET", repoPath+"/blobs/"+dBlob, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != "layer119" {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	if h.q.hits[repo120] != before {
		t.Fatal("second pull of the same digest should go straight to the namespace that has it")
	}
}

// Quay with FEATURE_PROXY_STORAGE redirects blobs to its own host under
// /_storage_proxy/ with a signed URL. The registry token must not go there.
func TestQuayStorageProxyRedirectGetsNoBearerToken(t *testing.T) {
	h := setup(t, "")
	h.q.storageProxy = true
	resp, body := h.get(t, "GET", repoPath+"/blobs/"+dBlob, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != "layer119" {
		t.Fatalf("blob through Quay's storage proxy: got %d %q", resp.StatusCode, body)
	}
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	if h.q.storageSawAuthz {
		t.Fatal("registry token was sent to the storage proxy path")
	}
}

// Real object storage signs URLs for GET only; 0.1.0 answered HEAD with 502.
func TestHeadBlobWithGetOnlySignedURL(t *testing.T) {
	h := setup(t, "")
	h.q.signForGetOnly = true
	resp, body := h.get(t, "HEAD", repoPath+"/blobs/"+dBlob, "cluster", "s3cret")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Length") != "8" || body != "" {
		t.Fatalf("HEAD blob: got %d len=%q body=%q", resp.StatusCode, resp.Header.Get("Content-Length"), body)
	}
}

func TestStalledLayerIsAborted(t *testing.T) {
	h := setupOpts(t, `,"streamBlobs":true`, Options{StreamIdleTimeout: 150 * time.Millisecond})
	h.q.stallStorage = make(chan struct{})
	defer close(h.q.stallStorage)
	req, _ := http.NewRequest("GET", h.proxy.URL+repoPath+"/blobs/"+dBlob, nil)
	req.SetBasicAuth("cluster", "s3cret")
	done := make(chan string, 1)
	go func() {
		resp, err := noFollow.Do(req)
		if err != nil {
			done <- "request error: " + err.Error()
			return
		}
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil {
			done <- "body completed, expected it to be cut"
			return
		}
		done <- ""
	}()
	select {
	case msg := <-done:
		if msg != "" {
			t.Fatal(msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stalled stream was never aborted")
	}
	if !strings.Contains(h.metrics(t), `quay_virtual_repos_aborted_total{kind="blob"} 1`) {
		t.Fatal("aborted stream not counted")
	}
}

func TestLoadSheddingAtInFlightLimit(t *testing.T) {
	h := setupOpts(t, `,"streamBlobs":true`, Options{MaxInFlight: 1})
	h.q.stallStorage = make(chan struct{})
	started := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		req, _ := http.NewRequest("GET", h.proxy.URL+repoPath+"/blobs/"+dBlob, nil)
		req.SetBasicAuth("cluster", "s3cret")
		resp, err := noFollow.Do(req)
		if err != nil {
			close(started)
			return
		}
		close(started) // headers received: the slot is held
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}()
	<-started
	resp, _ := h.get(t, "GET", repoPath+"/manifests/"+d120, "cluster", "s3cret")
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("over the limit: want 503 with Retry-After, got %d", resp.StatusCode)
	}
	// The ping is exempt so CRI-O can still negotiate auth.
	resp, _ = h.get(t, "GET", "/v2/", "cluster", "s3cret")
	if resp.StatusCode != 200 {
		t.Fatalf("ping should not be shed, got %d", resp.StatusCode)
	}
	close(h.q.stallStorage)
	<-finished
}

func TestManifestHasExactContentLength(t *testing.T) {
	h := setup(t, "")
	resp, body := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.Header.Get("Content-Length") != fmt.Sprint(len(body)) {
		t.Fatalf("Content-Length %q for %d bytes", resp.Header.Get("Content-Length"), len(body))
	}
}

func TestTokenGrantsPull(t *testing.T) {
	mk := func(payload string) string {
		return "h." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".s"
	}
	granted := mk(`{"access":[{"type":"repository","name":"a/b","actions":["pull"]}]}`)
	empty := mk(`{"access":[]}`)
	if !tokenGrantsPull(granted, "a/b") {
		t.Fatal("token with pull on a/b should grant")
	}
	if tokenGrantsPull(granted, "a/c") || tokenGrantsPull(empty, "a/b") || tokenGrantsPull("opaque", "a/b") {
		t.Fatal("must not report a grant that is not in the token")
	}
}

func TestMetricsCarryVersionAndLatency(t *testing.T) {
	h := setup(t, "")
	h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	out := h.metrics(t)
	for _, want := range []string{
		"quay_virtual_repos_build_info{version=",
		`quay_virtual_repos_request_duration_seconds_count{kind="manifest"} 1`,
		"quay_virtual_repos_in_flight_requests 0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics missing %q", want)
		}
	}
}

func (h *harness) metrics(t *testing.T) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.p.m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

var _ = slog.Default

// Every call is logged once with its outcome, the namespace that served it,
// size and time, so the log shows what served a pull.
func TestEveryCallIsLoggedWithOutcome(t *testing.T) {
	var buf syncBuffer
	h := setupLog(t, `,"streamBlobs":true`, Options{}, slog.New(slog.NewJSONHandler(&buf, nil)))
	h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	h.get(t, "GET", repoPath+"/blobs/"+dBlob, "cluster", "s3cret")
	h.get(t, "GET", repoPath+"/manifests/"+dNone, "cluster", "s3cret")
	h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "wrong")
	h.get(t, "PUT", repoPath+"/manifests/x", "cluster", "s3cret")
	h.get(t, "GET", "/v2/", "cluster", "s3cret")

	var lines []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["msg"] == "request" {
			lines = append(lines, m)
		}
	}
	if len(lines) != 6 {
		t.Fatalf("want 6 request lines, got %d:\n%s", len(lines), buf.String())
	}
	want := []struct{ kind, result, ns string }{
		{"manifest", "hit", "pipelines-1-19"}, {"blob", "hit", "pipelines-1-19"},
		{"manifest", "not_found", ""}, {"manifest", "auth", ""}, {"other", "read_only", ""}, {"ping", "hit", ""},
	}
	for i, w := range want {
		l := lines[i]
		if l["kind"] != w.kind || l["result"] != w.result || l["org"] != w.ns {
			t.Errorf("line %d: got kind=%v result=%v org=%v, want %+v", i, l["kind"], l["result"], l["org"], w)
		}
		if _, ok := l["ms"].(float64); !ok {
			t.Errorf("line %d has no duration", i)
		}
	}
	if lines[1]["bytes"].(float64) != 8 || lines[0]["tried"].(float64) != 2 || lines[0]["virtual"] != "redhat-operators" {
		t.Errorf("bytes/tried/virtual wrong: %v %v %v", lines[1]["bytes"], lines[0]["tried"], lines[0]["virtual"])
	}
	out := h.metrics(t)
	for _, wantM := range []string{
		`quay_virtual_repos_results_total{virtual="redhat-operators",kind="manifest",result="hit"} 1`,
		`quay_virtual_repos_results_total{virtual="redhat-operators",kind="manifest",result="not_found"} 1`,
		`quay_virtual_repos_results_total{virtual="redhat-operators",kind="manifest",result="auth"} 1`,
	} {
		if !strings.Contains(out, wantM) {
			t.Errorf("metrics missing %s", wantM)
		}
	}
}

func TestMetricsCarryInstanceName(t *testing.T) {
	m := metrics.New("1.0.0")
	m.SetName("second")
	m.Result("redhat-operators", "manifest", "hit")
	m.InFlight(1)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	out := rec.Body.String()
	for _, want := range []string{
		`quay_virtual_repos_results_total{proxy="second",virtual="redhat-operators",kind="manifest",result="hit"} 1`,
		`quay_virtual_repos_in_flight_requests{proxy="second"} 1`,
		`quay_virtual_repos_build_info{proxy="second",version="1.0.0"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s\n%s", want, out)
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The ping checks a login with Quay, so `podman login` against the proxy
// fails for a wrong password instead of always reporting success.
func TestPingChecksTheLoginWithQuay(t *testing.T) {
	h := setup(t, "")
	if resp, _ := h.get(t, "GET", "/v2/", "cluster", "wrong"); resp.StatusCode != 401 ||
		!strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") {
		t.Fatalf("wrong password: want 401 with a Basic challenge, got %d", resp.StatusCode)
	}
	if resp, _ := h.get(t, "GET", "/v2/", "nobody", "s3cret"); resp.StatusCode != 401 {
		t.Fatalf("unknown user: want 401, got %d", resp.StatusCode)
	}
	if resp, _ := h.get(t, "GET", "/v2/", "cluster", "s3cret"); resp.StatusCode != 200 {
		t.Fatalf("good login: want 200, got %d", resp.StatusCode)
	}
	// The answer is cached: more pings do not reach Quay's token endpoint.
	before := h.q.authHits.Load()
	for i := 0; i < 5; i++ {
		h.get(t, "GET", "/v2/", "cluster", "s3cret")
	}
	if got := h.q.authHits.Load() - before; got != 0 {
		t.Fatalf("5 repeated pings made %d token requests, want 0", got)
	}
}

func TestPingWithLoginWhileQuayIsDown(t *testing.T) {
	h := setup(t, "")
	h.q.down.Store(true)
	if resp, _ := h.get(t, "GET", "/v2/", "cluster", "s3cret"); resp.StatusCode != 502 {
		t.Fatalf("Quay down: want 502, got %d", resp.StatusCode)
	}
	// A ping without a login is only a challenge and needs nothing from Quay.
	if resp, _ := h.get(t, "GET", "/v2/", "", ""); resp.StatusCode != 401 {
		t.Fatalf("ping without login while Quay is down: want 401, got %d", resp.StatusCode)
	}
	h.q.down.Store(false)
	if resp, _ := h.get(t, "GET", "/v2/", "cluster", "s3cret"); resp.StatusCode != 200 {
		t.Fatalf("after Quay recovers: want 200, got %d", resp.StatusCode)
	}
}

func TestAnonymousPingNeedsNoLogin(t *testing.T) {
	h := setup(t, `,"allowAnonymous":true`)
	if resp, _ := h.get(t, "GET", "/v2/", "", ""); resp.StatusCode != 200 {
		t.Fatalf("anonymous ping with allowAnonymous: want 200, got %d", resp.StatusCode)
	}
}
