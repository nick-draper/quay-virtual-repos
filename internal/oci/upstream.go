// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nick-draper/quay-virtual-repos/internal/config"
)

// handleRedirect relays Quay's storage redirect to the client (layers bypass
// the proxy) or follows it server-side and streams. Redirects back to Quay
// itself are always followed here, because the client has no Quay token.
func (p *Proxy) handleRedirect(r *http.Request, cfg *config.Config, kind, tok string, resp *http.Response, hops int) (*http.Response, outcome, error) {
	drain(resp)
	loc, err := resp.Request.URL.Parse(resp.Header.Get("Location"))
	if err != nil || resp.Header.Get("Location") == "" {
		return nil, upstreamFailed, fmt.Errorf("bad redirect location %q", resp.Header.Get("Location"))
	}
	sameHost := sameOrigin(loc, cfg.UpstreamURL())
	// Only relay GETs: pre-signed URLs are signed for one method, so a HEAD
	// sent to a GET-signed URL would fail at the storage endpoint.
	if kind == "blob" && !sameHost && !cfg.StreamBlobs && r.Method == http.MethodGet {
		// Hand the pre-signed URL to the client.
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": {loc.String()}},
			Body:       http.NoBody,
			Request:    resp.Request,
		}, 0, nil
	}
	if hops >= 5 {
		return nil, upstreamFailed, errors.New("too many redirects")
	}
	// The Quay token goes only to Quay's own registry API. It is never sent
	// to object storage, nor to Quay's storage proxy path (/_storage_proxy/),
	// whose URL already carries its own signature: S3-style endpoints reject
	// a request that has both a signed URL and an Authorization header.
	bearer := ""
	if sameHost && strings.HasPrefix(loc.Path, "/v2/") {
		bearer = tok
	}
	// Pre-signed URLs are signed for GET. Answer a HEAD by starting a GET and
	// reading only the headers.
	next, err := p.do(r.Context(), r.Method, loc.String(), bearer, r.Header)
	if err != nil {
		return nil, upstreamFailed, err
	}
	if r.Method == http.MethodHead && bearer == "" && next.StatusCode >= 400 {
		// Pre-signed URLs are normally signed for GET only, so storage
		// refuses the HEAD. Start a GET and read just the headers.
		drain(next)
		next, err = p.do(r.Context(), http.MethodGet, loc.String(), "", r.Header)
		if err != nil {
			return nil, upstreamFailed, err
		}
		if next.StatusCode == http.StatusOK || next.StatusCode == http.StatusPartialContent {
			next.Body.Close() // headers only; do not download the layer
			next.Body = http.NoBody
		}
	}
	switch {
	case next.StatusCode == http.StatusOK || next.StatusCode == http.StatusPartialContent:
		return next, 0, nil
	case next.StatusCode == http.StatusNotModified || next.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		// The client's own Range and If-None-Match headers went to storage,
		// so these are answers to the client, not failures.
		return next, 0, nil
	case isRedirect(next.StatusCode):
		return p.handleRedirect(r, cfg, kind, tok, next, hops+1)
	default:
		drain(next)
		return nil, upstreamFailed, fmt.Errorf("status %d following redirect", next.StatusCode)
	}
}

func (p *Proxy) do(ctx context.Context, method, target, bearer string, in http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, err
	}
	for _, h := range []string{"Accept", "Range", "If-None-Match", "If-Modified-Since"} {
		for _, v := range in.Values(h) {
			req.Header.Add(h, v)
		}
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, redactURL(err)
	}
	return resp, nil
}

// sameOrigin reports whether loc is the upstream registry itself: the same
// host, and not a step down from https to http. The Quay token is only ever
// sent to such an address.
func sameOrigin(loc, upstream *url.URL) bool {
	return strings.EqualFold(loc.Host, upstream.Host) &&
		(loc.Scheme == upstream.Scheme || loc.Scheme == "https")
}

// redactURL removes the query from the URL in a request error. A storage
// redirect is a pre-signed URL: its query is a credential for that layer for
// a few minutes, and the error text ends up in the log.
func redactURL(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	u, perr := url.Parse(ue.URL)
	if perr != nil {
		return &url.Error{Op: ue.Op, URL: "(unreadable URL)", Err: ue.Err}
	}
	u.RawQuery, u.Fragment, u.User = "", "", nil
	return &url.Error{Op: ue.Op, URL: u.String(), Err: ue.Err}
}

// serve writes the upstream response to the client. It returns the body bytes
// sent and an error if the body was cut short.
func (p *Proxy) serve(w http.ResponseWriter, r *http.Request, kind string, resp *http.Response) (int64, error) {
	defer resp.Body.Close()
	if isRedirect(resp.StatusCode) {
		p.m.Request(kind, resp.StatusCode)
		w.Header().Set("Location", resp.Header.Get("Location"))
		w.WriteHeader(resp.StatusCode)
		return 0, nil
	}
	for _, h := range passHeaders {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if kind != "blob" {
		// Manifests are small: read fully so a truncated or oversized body
		// becomes a clean 502 instead of a short response.
		var body []byte
		if r.Method != http.MethodHead && resp.StatusCode != http.StatusNotModified {
			var err error
			body, err = io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
			if err != nil || len(body) > maxManifestBytes {
				for _, h := range passHeaders {
					w.Header().Del(h)
				}
				p.fail(w, kind, http.StatusBadGateway, "UNAVAILABLE", "upstream manifest unreadable or too large")
				if err == nil {
					err = errors.New("manifest larger than limit")
				}
				return 0, err
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
		p.m.Request(kind, resp.StatusCode)
		w.WriteHeader(resp.StatusCode)
		n, err := w.Write(body)
		p.m.Bytes(int64(n))
		return int64(n), err
	}

	p.m.Request(kind, resp.StatusCode)
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return 0, nil
	}
	n, err := p.stream(w, resp.Body)
	p.m.Bytes(n)
	if err == nil && resp.ContentLength >= 0 && n != resp.ContentLength {
		err = fmt.Errorf("short body: sent %d of %d bytes", n, resp.ContentLength)
	}
	return n, err
}

var copyBufs = sync.Pool{New: func() any { b := make([]byte, 256<<10); return &b }}

// stream copies a layer to the client and gives up when nothing moves for
// StreamIdleTimeout, so a hung storage backend or a vanished node cannot hold
// a connection (and a slot of the in-flight limit) forever.
func (p *Proxy) stream(w http.ResponseWriter, body io.ReadCloser) (int64, error) {
	idle := p.opts.StreamIdleTimeout
	rc := http.NewResponseController(w)
	stall := time.AfterFunc(idle, func() { body.Close() })
	defer stall.Stop()

	bp := copyBufs.Get().(*[]byte)
	defer copyBufs.Put(bp)
	buf := *bp
	var total int64
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			stall.Reset(idle)
			rc.SetWriteDeadline(time.Now().Add(idle)) // not supported by every writer; best effort
			wn, werr := w.Write(buf[:n])
			if total == 0 {
				rc.Flush() // send headers and first bytes now, so the client's own timers start
			}
			total += int64(wn)
			if werr != nil {
				return total, werr
			}
		}
		if rerr == io.EOF {
			rc.SetWriteDeadline(time.Time{})
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

func isRedirect(code int) bool {
	return code == http.StatusMovedPermanently || code == http.StatusFound ||
		code == http.StatusSeeOther || code == http.StatusTemporaryRedirect ||
		code == http.StatusPermanentRedirect
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}
