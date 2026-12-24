// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"context"
	"errors"
	"io"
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
	for header, want := range map[string]time.Duration{"1": time.Second, "3": maxRetryAfter} {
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
		if resp.StatusCode != http.StatusOK || len(waits) != 1 || waits[0] != want {
			t.Errorf("Retry-After %q gave status %d and waits %v; want 200 after one wait of %v", header, resp.StatusCode, waits, want)
		}
	}
}

// Quay sends Retry-After in whole seconds, rounded down. 0 means "under a
// second": the ordinary delays apply.
func TestRetryTransportTreatsRetryAfterZeroAsNoHint(t *testing.T) {
	srv, calls := limited(1, "0")
	defer srv.Close()
	var waits []time.Duration
	var retries int
	client := &http.Client{Transport: testRetry(&waits, &retries)}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || calls.Load() != 2 || len(waits) != 1 || waits[0] < retryDelays[0] {
		t.Fatalf("status %d after %d calls and waits %v; want 200 after 2 calls and one wait of at least %v",
			resp.StatusCode, calls.Load(), waits, retryDelays[0])
	}
}

// An upstream that asks for a longer wait than a pull can afford is not
// waited for: the refusal goes back at once, with its body.
func TestRetryTransportDoesNotWaitForALongRetryAfter(t *testing.T) {
	for _, header := range []string{"4", "600", "9223372036854775807"} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", header)
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte("slow down"))
		}))
		var waits []time.Duration
		var retries int
		client := &http.Client{Transport: testRetry(&waits, &retries)}
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode != http.StatusTooManyRequests || string(body) != "slow down" ||
			calls.Load() != 1 || len(waits) != 0 || retries != 0 {
			t.Errorf("Retry-After %q: status %d, body %q, %d calls, waits %v, %d retries; want the 429 as it is after 1 call",
				header, resp.StatusCode, body, calls.Load(), waits, retries)
		}
	}
}

// The sender of a request can close a gate to stop further attempts. Closed
// from the start, nothing is sent twice. Closed during the wait, the 429
// that was already read is handed back whole.
func TestRetryGateStopsFurtherAttempts(t *testing.T) {
	for _, closeDuringWait := range []bool{false, true} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte("Too many login attempts."))
		}))
		var open atomic.Bool
		open.Store(closeDuringWait)
		var retries, sleeps int
		rt := newRetryTransport(nil, func() { retries++ })
		rt.sleep = func(context.Context, time.Duration) error { sleeps++; open.Store(false); return nil }

		req, _ := http.NewRequestWithContext(withRetryGate(context.Background(), open.Load), http.MethodGet, srv.URL, nil)
		resp, err := (&http.Client{Transport: rt}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		srv.Close()
		wantSleeps := 0
		if closeDuringWait {
			wantSleeps = 1
		}
		if resp.StatusCode != http.StatusTooManyRequests || string(body) != "Too many login attempts." ||
			calls.Load() != 1 || sleeps != wantSleeps || retries != 0 {
			t.Errorf("gate closed during the wait=%v: status %d, body %q, %d calls, %d waits, %d retries; want the 429 whole after 1 call and %d waits",
				closeDuringWait, resp.StatusCode, body, calls.Load(), sleeps, retries, wantSleeps)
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
