package oci

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// retryDelays are the waits before each new attempt after the upstream
// answers 429 Too Many Requests. Quay can be set to limit how fast one login
// may ask for tokens, and a virtual repository with several orgs asks for one
// token per org in quick succession, so a refusal here is expected now and
// then and clears within a second or two.
var retryDelays = []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second}

// maxRetryAfter caps how long a Retry-After header from the upstream is
// honoured, so a large value cannot hold a pull open.
const maxRetryAfter = 3 * time.Second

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
		wait := retryWait(resp.Header.Get("Retry-After"), t.delays[attempt])
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if t.onRetry != nil {
			t.onRetry()
		}
		if err := t.sleep(req.Context(), wait); err != nil {
			return nil, err
		}
	}
}

// retryWait picks the wait before the next attempt: the upstream's
// Retry-After in seconds when it sends a usable one, otherwise the fallback
// with up to a quarter added at random so that requests refused together do
// not all come back together.
func retryWait(retryAfter string, fallback time.Duration) time.Duration {
	if s, err := strconv.Atoi(retryAfter); err == nil && s >= 0 {
		d := time.Duration(s) * time.Second
		if d > maxRetryAfter {
			d = maxRetryAfter
		}
		if d > 0 {
			return d
		}
	}
	return fallback + time.Duration(rand.Int64N(int64(fallback)/4+1))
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
