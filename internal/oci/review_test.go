// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// With passThrough the org in a request is whatever the client typed. A name
// Quay never served must not become a metric series of its own.
func TestPassThroughMadeUpNamesAddNoMetricSeries(t *testing.T) {
	h := setup(t, `,"passThrough":true`)
	addLocalOrg(h)
	for i := 0; i < 50; i++ {
		h.get(t, "GET", fmt.Sprintf("/v2/made-up-%d/x/manifests/v1", i), "cluster", "wrong")
		h.get(t, "GET", fmt.Sprintf("/v2/made-up-%d/x/manifests/v1", i), "cluster", "s3cret")
		h.get(t, "GET", fmt.Sprintf("/v2/made-up-%d/x/tags/list", i), "cluster", "s3cret")
	}
	if m := h.metrics(t); strings.Contains(m, "made-up-") {
		t.Fatalf("a made-up org name reached the metrics:\n%s", m)
	}
	// An org that Quay does serve is still named, so a retired org can be
	// told from one in use.
	if resp, _ := h.get(t, "GET", localPath+"/manifests/v1", "cluster", "s3cret"); resp.StatusCode != 200 {
		t.Fatalf("plain org: got %d", resp.StatusCode)
	}
	if m := h.metrics(t); !strings.Contains(m, `org="team-ai"`) && !strings.Contains(m, `namespace="team-ai"`) {
		t.Fatalf("an org that served a pull must be named in the metrics:\n%s", m)
	}
}

// A ping that carries a login Quay has not answered for yet is a request to
// Quay, so it must count against the in-flight limit and not run beside it.
// A login already answered for is served from memory and is never shed.
func TestPingWithLoginCountsAgainstInFlightLimit(t *testing.T) {
	h := setupOpts(t, "", Options{MaxInFlight: 1})
	h.p.sem <- struct{}{} // the one slot is taken
	resp, _ := h.get(t, "GET", "/v2/", "cluster", "s3cret")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("ping with a login at the limit: want 503, got %d", resp.StatusCode)
	}
	if n := h.q.authHits.Load(); n != 0 {
		t.Fatalf("Quay was asked %d times while the proxy was at its limit", n)
	}
	// A ping without a login costs nothing and still gets its challenge.
	if resp, _ := h.get(t, "GET", "/v2/", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ping without a login at the limit: want 401, got %d", resp.StatusCode)
	}
	<-h.p.sem
	if resp, _ := h.get(t, "GET", "/v2/", "cluster", "s3cret"); resp.StatusCode != 200 {
		t.Fatalf("ping with a login below the limit: want 200, got %d", resp.StatusCode)
	}
	h.p.sem <- struct{}{} // at the limit again, with the login now known
	if resp, _ := h.get(t, "GET", "/v2/", "cluster", "s3cret"); resp.StatusCode != 200 {
		t.Fatalf("ping with a known login at the limit: want 200, got %d", resp.StatusCode)
	}
	<-h.p.sem
}

func TestPingIsReadOnly(t *testing.T) {
	h := setup(t, "")
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		if resp, _ := h.get(t, m, "/v2/", "cluster", "s3cret"); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s /v2/: want 405, got %d", m, resp.StatusCode)
		}
	}
}

// A storage redirect is a pre-signed URL. When following it fails, the
// signature must not be written to the log.
func TestSignedStorageURLIsNotLogged(t *testing.T) {
	var buf syncBuffer
	h := setupLog(t, `,"streamBlobs":true`, Options{}, slog.New(slog.NewJSONHandler(&buf, nil)))
	h.q.storage.Close() // every request to storage now fails to connect
	resp, _ := h.get(t, "GET", "/v2/redhat-operators/openshift-pipelines/controller/blobs/"+dBlob, "cluster", "s3cret")
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("want 502 when storage is unreachable, got %d", resp.StatusCode)
	}
	out := buf.String()
	if !strings.Contains(out, "upstream error") {
		t.Fatalf("the failure was not logged:\n%s", out)
	}
	if strings.Contains(out, "sig=") || strings.Contains(out, "?") {
		t.Fatalf("the log carries the signed part of the storage URL:\n%s", out)
	}
}

func TestRedactURL(t *testing.T) {
	in := &url.Error{Op: "Get", URL: "https://user:pw@s3.example.com/bucket/sha256/ab?X-Amz-Signature=secret#f", Err: errors.New("dial failed")}
	got := redactURL(in).Error()
	if strings.Contains(got, "secret") || strings.Contains(got, "pw") || !strings.Contains(got, "https://s3.example.com/bucket/sha256/ab") || !strings.Contains(got, "dial failed") {
		t.Fatalf("redactURL: got %q", got)
	}
	plain := errors.New("no url here")
	if redactURL(plain) != plain {
		t.Fatal("an error without a URL must come back unchanged")
	}
}

func TestSameOrigin(t *testing.T) {
	mustURL := func(s string) *url.URL { u, _ := url.Parse(s); return u }
	cases := []struct {
		loc, upstream string
		want          bool
	}{
		{"https://quay.example.com/v2/a/blobs/x", "https://quay.example.com", true},
		{"https://QUAY.example.com/v2/a", "https://quay.example.com", true},
		{"http://quay.example.com/v2/a", "https://quay.example.com", false}, // step down: no token
		{"https://quay.example.com/v2/a", "http://quay.example.com", true},  // step up is fine
		{"http://quay.example.com/v2/a", "http://quay.example.com", true},
		{"https://s3.example.com/v2/a", "https://quay.example.com", false},
	}
	for _, c := range cases {
		if got := sameOrigin(mustURL(c.loc), mustURL(c.upstream)); got != c.want {
			t.Errorf("sameOrigin(%s, %s) = %v, want %v", c.loc, c.upstream, got, c.want)
		}
	}
}

func TestCheckRealm(t *testing.T) {
	mustURL := func(s string) *url.URL { u, _ := url.Parse(s); return u }
	cases := []struct {
		upstream, realm string
		ok              bool
	}{
		{"https://quay.example.com", "https://quay.example.com/v2/auth", true},
		{"https://quay-app.quay.svc:443", "https://quay.apps.example.com/v2/auth", true}, // Quay names its public host
		{"http://quay.example.com", "http://quay.example.com/v2/auth", true},
		{"http://quay.example.com", "https://quay.example.com/v2/auth", true},
		{"https://quay.example.com", "http://quay.example.com/v2/auth", false}, // logins in clear text
		{"https://quay.example.com", "ftp://quay.example.com/v2/auth", false},
		{"https://quay.example.com", "/v2/auth", false},
		{"https://quay.example.com", "https://user:pw@quay.example.com/v2/auth", false},
	}
	for _, c := range cases {
		if err := checkRealm(mustURL(c.upstream), c.realm); (err == nil) != c.ok {
			t.Errorf("checkRealm(%s, %s): err %v, want ok=%v", c.upstream, c.realm, err, c.ok)
		}
	}
}

// Storage answers the client's own Range and If-None-Match headers. Those
// answers go back to the client and are not upstream failures.
func TestStorageRangeAndConditionalAnswersAreRelayed(t *testing.T) {
	for _, code := range []int{http.StatusNotModified, http.StatusRequestedRangeNotSatisfiable} {
		h := setup(t, `,"streamBlobs":true`)
		storage := h.q.storage.Config.Handler
		h.q.storage.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" || r.Header.Get("If-None-Match") != "" {
				w.WriteHeader(code)
				return
			}
			storage.ServeHTTP(w, r)
		})
		req, _ := http.NewRequest("GET", h.proxy.URL+"/v2/redhat-operators/openshift-pipelines/controller/blobs/"+dBlob, nil)
		req.SetBasicAuth("cluster", "s3cret")
		req.Header.Set("Range", "bytes=9999-")
		req.Header.Set("If-None-Match", `"abc"`)
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		b.ReadFrom(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != code {
			t.Errorf("storage answered %d: the client got %d %s", code, resp.StatusCode, b.String())
		}
	}
}
