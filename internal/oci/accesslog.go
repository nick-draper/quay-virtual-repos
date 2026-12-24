// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"context"
	"net"
	"net/http"
	"strings"
)

// access is what the proxy learns about one request, written as one log line
// when the request ends. Every call is logged, whatever its outcome, so the
// logs show what served each pull and how long it took.
type access struct {
	http.ResponseWriter
	status  int
	bytes   int64
	kind    string // ping, manifest, blob, tags, referrers, other
	virtual string // virtual repo key, when resolved
	ns      string // real namespace that served it, on a hit
	repo    string // repository as the client asked for it
	ref     string // tag or digest
	tried   int    // namespaces asked
	err     string
}

func (a *access) WriteHeader(code int) {
	if a.status == 0 {
		a.status = code
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *access) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	n, err := a.ResponseWriter.Write(b)
	a.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach Flush and write deadlines.
func (a *access) Unwrap() http.ResponseWriter { return a.ResponseWriter }

type accessKey struct{}

// withAccess attaches the access record to the request context, so any code
// handling the request can add to it whatever ResponseWriter it was handed.
func withAccess(ctx context.Context, a *access) context.Context {
	return context.WithValue(ctx, accessKey{}, a)
}

// record returns the request's access record. A request that did not come
// through ServeHTTP has none and gets a scratch record, so callers never need
// a nil check.
func record(ctx context.Context) *access {
	if a, ok := ctx.Value(accessKey{}).(*access); ok {
		return a
	}
	return &access{}
}

// result names the outcome in words, for logs and metrics.
func (a *access) result() string {
	switch {
	case a.err != "" && a.status < 400:
		return "aborted"
	case a.status < 400:
		return "hit"
	case a.status == http.StatusNotFound:
		return "not_found"
	case a.status == http.StatusUnauthorized:
		return "auth"
	case a.status == http.StatusServiceUnavailable:
		return "shed"
	case a.status == http.StatusMethodNotAllowed:
		return "read_only"
	case a.status >= 500:
		return "upstream_error"
	default:
		return "bad_request"
	}
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		return strings.TrimSpace(first)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
