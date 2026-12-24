// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"encoding/base64"
	"net/http/httptest"
	"testing"
)

// The lookup rule, tested without any HTTP response writing: which org
// answers, how many were asked, and how the lookup ends.
func TestResolve(t *testing.T) {
	const (
		newer = "pipelines-1-20"
		older = "pipelines-1-19"
		repo  = "redhat-operators/openshift-pipelines/controller"
	)
	cases := []struct {
		name     string
		lookup   lookup
		user     string // empty means the good account
		fail500  []string
		denied   []string
		verdict  verdict
		org      string
		tried    int
		wantErr  bool
		virtual  string
		wantBody string
	}{
		{name: "digest only the older org has",
			lookup:  lookup{"manifest", repo, "/manifests/" + d119},
			verdict: found, org: older, tried: 2, virtual: "redhat-operators", wantBody: `{"v":"1.19"}`},
		{name: "digest the newer org has stops at the first org",
			lookup:  lookup{"manifest", repo, "/manifests/" + d120},
			verdict: found, org: newer, tried: 1, virtual: "redhat-operators"},
		{name: "tag in both orgs resolves to the first listed",
			lookup:  lookup{"manifest", repo, "/manifests/latest"},
			verdict: found, org: newer, tried: 1, virtual: "redhat-operators", wantBody: `{"tag":"1.20"}`},
		{name: "tag does not fall through an org that failed",
			lookup: lookup{"manifest", repo, "/manifests/latest"}, fail500: []string{newer},
			verdict: unavailable, tried: 1, wantErr: true, virtual: "redhat-operators"},
		{name: "digest falls through an org that failed",
			lookup: lookup{"manifest", repo, "/manifests/" + d119}, fail500: []string{newer},
			verdict: found, org: older, tried: 2, wantErr: true, virtual: "redhat-operators"},
		{name: "digest with every org failing",
			lookup: lookup{"manifest", repo, "/manifests/" + d119}, fail500: []string{newer, older},
			verdict: unavailable, tried: 2, wantErr: true, virtual: "redhat-operators"},
		{name: "digest no org has",
			lookup:  lookup{"manifest", repo, "/manifests/" + dNone},
			verdict: notFound, tried: 2, virtual: "redhat-operators"},
		{name: "blob no org has",
			lookup:  lookup{"blob", repo, "/blobs/" + dNone},
			verdict: notFound, tried: 2, virtual: "redhat-operators"},
		{name: "credentials every org refuses",
			lookup: lookup{"manifest", repo, "/manifests/" + d119}, user: "nobody",
			verdict: unauthorized, tried: 2, virtual: "redhat-operators"},
		{name: "org the account cannot read counts as a miss",
			lookup: lookup{"manifest", repo, "/manifests/" + d119}, denied: []string{older},
			verdict: notFound, tried: 2, virtual: "redhat-operators"},
		{name: "name outside every virtual repository",
			lookup:  lookup{"manifest", "pipelines-1-19/openshift-pipelines/controller", "/manifests/" + d119},
			verdict: notVirtual},
		{name: "invalid repository name",
			lookup:  lookup{"manifest", "Redhat-Operators/x", "/manifests/" + d119},
			verdict: invalidName},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := setup(t, "")
			for _, org := range c.fail500 {
				h.q.fail500[org+"/openshift-pipelines/controller"] = true
			}
			for _, org := range c.denied {
				h.q.denied["cluster|"+org+"/openshift-pipelines/controller"] = true
			}
			user, pass := "cluster", "s3cret"
			if c.user != "" {
				user, pass = c.user, "wrong"
			}
			authz := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
			req := httptest.NewRequest("GET", "/v2/"+c.lookup.name+c.lookup.suffix, nil)

			res := h.p.resolve(req, h.store.Get(), authz, c.lookup)
			body := ""
			if res.resp != nil {
				b := make([]byte, 64)
				n, _ := res.resp.Body.Read(b)
				body = string(b[:n])
				res.resp.Body.Close()
			}
			if res.verdict != c.verdict || res.org != c.org || res.tried != c.tried || res.virtual != c.virtual {
				t.Fatalf("got verdict=%d org=%q tried=%d virtual=%q, want verdict=%d org=%q tried=%d virtual=%q",
					res.verdict, res.org, res.tried, res.virtual, c.verdict, c.org, c.tried, c.virtual)
			}
			if (res.err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", res.err, c.wantErr)
			}
			if (res.resp != nil) != (c.verdict == found) {
				t.Fatalf("response present = %v for verdict %d", res.resp != nil, res.verdict)
			}
			if c.wantBody != "" && body != c.wantBody {
				t.Fatalf("body %q, want %q", body, c.wantBody)
			}
		})
	}
}

func TestLookupRefAndByDigest(t *testing.T) {
	for _, c := range []struct {
		suffix, ref string
		byDigest    bool
	}{
		{"/manifests/v1.2", "v1.2", false},
		{"/manifests/" + d119, d119, true},
		{"/blobs/" + dBlob, dBlob, true},
	} {
		l := lookup{suffix: c.suffix}
		if l.ref() != c.ref || l.byDigest() != c.byDigest {
			t.Errorf("%s: ref=%q byDigest=%v", c.suffix, l.ref(), l.byDigest())
		}
	}
}
