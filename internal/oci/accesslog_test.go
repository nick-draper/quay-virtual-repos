// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The access record travels in the request context, so it is filled in even
// when the handler is reached through a wrapper that replaces the
// ResponseWriter.
func TestAccessRecordSurvivesAWrappedResponseWriter(t *testing.T) {
	var buf syncBuffer
	h := setupLog(t, "", Options{}, slog.New(slog.NewJSONHandler(&buf, nil)))
	a := &access{ResponseWriter: httptest.NewRecorder(), kind: "other"}
	req := httptest.NewRequest("GET", repoPath+"/manifests/"+d119, nil)
	req.SetBasicAuth("cluster", "s3cret")
	req = req.WithContext(withAccess(req.Context(), a))

	type wrapped struct{ http.ResponseWriter } // not an *access
	h.p.serveRegistry(wrapped{a}, req)

	if a.kind != "manifest" || a.virtual != "redhat-operators" || a.ns != "pipelines-1-19" || a.tried != 2 {
		t.Fatalf("record not filled through the wrapper: kind=%q virtual=%q org=%q tried=%d", a.kind, a.virtual, a.ns, a.tried)
	}
	if a.repo != strings.TrimPrefix(repoPath, "/v2/") || a.ref != d119 {
		t.Fatalf("repo/ref = %q %q", a.repo, a.ref)
	}
}

func TestRecordWithoutContextIsAScratchRecord(t *testing.T) {
	a := record(context.Background())
	if a == nil {
		t.Fatal("record must never be nil")
	}
	a.tried++ // must not panic
}

// A manifest hit logs which virtual repository was asked, which org served
// it and how many orgs were tried.
func TestManifestHitLogsVirtualOrgAndTried(t *testing.T) {
	var buf syncBuffer
	h := setupLog(t, "", Options{}, slog.New(slog.NewJSONHandler(&buf, nil)))
	h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret")
	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["msg"] == "request" {
			line = m
		}
	}
	if line == nil {
		t.Fatalf("no request line:\n%s", buf.String())
	}
	if line["virtual"] != "redhat-operators" || line["org"] != "pipelines-1-19" || line["tried"].(float64) != 2 || line["result"] != "hit" {
		t.Fatalf("got virtual=%v org=%v tried=%v result=%v", line["virtual"], line["org"], line["tried"], line["result"])
	}
}
