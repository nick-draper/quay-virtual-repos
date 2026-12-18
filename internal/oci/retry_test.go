package oci

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// limited answers 429 to the first n requests and 200 afterwards.
func limited(n int32, retryAfter string) (*httptest.Server, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= n {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte("ok"))
	}))
	return srv, &calls
}

func testRetry(waits *[]time.Duration, retries *int) *retryTransport {
	rt := newRetryTransport(nil, func() { *retries++ })
	rt.sleep = func(_ context.Context, d time.Duration) error { *waits = append(*waits, d); return nil }
	return rt
}

func TestRetryTransportRetriesOn429(t *testing.T) {
	srv, calls := limited(2, "")
	defer srv.Close()
	var waits []time.Duration
	var retries int
	client := &http.Client{Transport: testRetry(&waits, &retries)}

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || calls.Load() != 3 || retries != 2 {
		t.Fatalf("status %d after %d calls and %d retries; want 200, 3, 2", resp.StatusCode, calls.Load(), retries)
	}
	for i, w := range waits {
		lo := retryDelays[i]
		if w < lo || w > lo+lo/4 {
			t.Errorf("wait %d was %v; want %v plus at most a quarter", i, w, lo)
		}
	}
}

func TestRetryTransportGivesUp(t *testing.T) {
	srv, calls := limited(100, "")
	defer srv.Close()
	var waits []time.Duration
	var retries int
	client := &http.Client{Transport: testRetry(&waits, &retries)}

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	want := int32(len(retryDelays) + 1)
	if resp.StatusCode != http.StatusTooManyRequests || calls.Load() != want {
		t.Fatalf("status %d after %d calls; want 429 after %d", resp.StatusCode, calls.Load(), want)
	}
}

func TestRetryTransportHonoursRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{"1": time.Second, "600": maxRetryAfter} {
		srv, _ := limited(1, header)
		var waits []time.Duration
		var retries int
		client := &http.Client{Transport: testRetry(&waits, &retries)}
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		srv.Close()
		if len(waits) != 1 || waits[0] != want {
			t.Errorf("Retry-After %q gave waits %v; want one of %v", header, waits, want)
		}
	}
}

func TestRetryTransportStopsWhenRequestEnds(t *testing.T) {
	srv, calls := limited(100, "")
	defer srv.Close()
	rt := newRetryTransport(nil, nil)
	rt.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	client := &http.Client{Transport: rt}

	_, err := client.Get(srv.URL)
	if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls; want context.Canceled after 1", err, calls.Load())
	}
}

func TestRetryTransportLeavesOtherAnswersAlone(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client := &http.Client{Transport: newRetryTransport(nil, nil)}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || calls.Load() != 1 {
		t.Fatalf("status %d after %d calls; want 503 after 1", resp.StatusCode, calls.Load())
	}
}

// A registry that limits how fast one login may ask for tokens refuses some
// of the token requests of a virtual repository with several orgs. The
// listing must still come back whole.
func TestTagsSurviveTokenRateLimit(t *testing.T) {
	h := setup(t, "")
	h.q.limitAuth.Store(2)
	resp, body := h.get(t, "GET", repoPath+"/tags/list", "cluster", "s3cret")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tags: %d %s", resp.StatusCode, body)
	}
	for _, tag := range []string{"v1.19.0", "v1.20.1"} {
		if !strings.Contains(body, tag) {
			t.Errorf("tags %s lack %s", body, tag)
		}
	}
	_, metrics := h.get(t, "GET", "/metrics", "", "")
	if !strings.Contains(metrics, `quay_virtual_repos_events_total{event="rate_limit_retry"} 2`) {
		t.Errorf("metrics do not count two rate limit retries")
	}
}
