// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// retryDelays are the waits before each new attempt after the upstream
// answers 429 Too Many Requests. Quay answers so in two cases. It can be set
// to limit how fast one login may ask for tokens, and a virtual repository
// with several orgs asks for one token per org in quick succession. And
// after a failed login with an account name and password it refuses every
// login for that account for a moment, the right password included: half a
// second after one failure, about doubling with each further one. Both clear
// within a second or two in the usual case.
var retryDelays = []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second}

// maxRetryAfter is the longest Retry-After from the upstream that is waited
// for. An upstream that asks for more will not answer in a time a pull can
// wait, so its refusal is handed back at once and the client can move on to
// its next mirror.
const maxRetryAfter = 3 * time.Second

type retryGateKey struct{}

// withRetryGate lets the sender of a request say, while the request waits to
// be sent again, that another attempt has become pointless or harmful. The
// transport asks open before and after each wait. Once it answers false the
// last 429 is handed back as it is.
func withRetryGate(ctx context.Context, open func() bool) context.Context {
	return context.WithValue(ctx, retryGateKey{}, open)
}

func retryAllowed(ctx context.Context) bool {
	open, ok := ctx.Value(retryGateKey{}).(func() bool)
	return !ok || open()
}

// retryTransport sends a request again when the upstream refuses it with 429.
// Every request the proxy makes upstream is a GET or HEAD without a body, so
// sending one twice is safe. After the last attempt the 429 is returned as it
// is and the caller reports an upstream error.
type retryTransport struct {
	next    http.RoundTripper
	delays  []time.Duration
	onRetry func()
	sleep   func(ctx context.Context, d time.Duration) error
}

func newRetryTransport(next http.RoundTripper, onRetry func()) *retryTransport {
	if next == nil {
		next = http.DefaultTransport
	}
	return &retryTransport{next: next, delays: retryDelays, onRetry: onRetry, sleep: sleepCtx}
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := t.next.RoundTrip(req)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests {
			return resp, err
		}
		if attempt >= len(t.delays) || (req.Body != nil && req.Body != http.NoBody) {
			return resp, nil
		}
		wait, ok := retryWait(resp.Header.Get("Retry-After"), t.delays[attempt])
		if !ok || !retryAllowed(req.Context()) {
			return resp, nil
		}
		// Keep the refusal, so that it can still be handed back if the gate
		// closes during the wait.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(body))
		if err := t.sleep(req.Context(), wait); err != nil {
			return nil, err
		}
		if !retryAllowed(req.Context()) {
			return resp, nil
		}
		if t.onRetry != nil {
			t.onRetry()
		}
	}
}

// retryWait picks the wait before the next attempt: the upstream's
// Retry-After in seconds when it sends one, otherwise the fallback with up to
// a quarter added at random so that requests refused together do not all come
// back together. Quay sends whole seconds rounded down, so 0 means "under a
// second" and takes the fallback too. ok is false when the upstream asks for
// longer than maxRetryAfter: then no new attempt is made.
func retryWait(retryAfter string, fallback time.Duration) (wait time.Duration, ok bool) {
	if s, err := strconv.Atoi(retryAfter); err == nil && s > 0 {
		if s > int(maxRetryAfter/time.Second) {
			return 0, false
		}
		return time.Duration(s) * time.Second, true
	}
	return fallback + time.Duration(rand.Int64N(int64(fallback)/4+1)), true
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
