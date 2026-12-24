// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A plain org with no virtual repo in front of it.
func addLocalOrg(h *harness) {
	h.q.repos["team-ai/models/server"] = &fakeRepo{
		manifests: map[string]string{d119: `{"local":true}`, "v1": `{"local":"v1"}`},
		blobs:     map[string]string{dBlob: "layer119"},
		tags:      []string{"v1", "v2"},
	}
}

const localPath = "/v2/team-ai/models/server"

func TestPassThroughOffByDefault(t *testing.T) {
	h := setup(t, "")
	addLocalOrg(h)
	resp, body := h.get(t, "GET", localPath+"/manifests/v1", "cluster", "s3cret")
	if resp.StatusCode != 404 || !strings.Contains(body, "not a virtual repository") {
		t.Fatalf("without passThrough a plain org must be 404 NAME_UNKNOWN, got %d %s", resp.StatusCode, body)
	}
	if n := h.q.hits["team-ai/models/server"]; n != 0 {
		t.Fatalf("without passThrough Quay must not be asked, saw %d requests", n)
	}
}

func TestPassThroughManifestBlobAndTags(t *testing.T) {
	h := setup(t, `,"passThrough":true,"streamBlobs":true`)
	addLocalOrg(h)

	resp, body := h.get(t, "GET", localPath+"/manifests/v1", "cluster", "s3cret")
	if resp.StatusCode != 200 || body != `{"local":"v1"}` {
		t.Fatalf("manifest by tag: got %d %s", resp.StatusCode, body)
	}
	resp, body = h.get(t, "GET", localPath+"/manifests/"+d119, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != `{"local":true}` {
		t.Fatalf("manifest by digest: got %d %s", resp.StatusCode, body)
	}
	resp, body = h.get(t, "GET", localPath+"/blobs/"+dBlob, "cluster", "s3cret")
	if resp.StatusCode != 200 || body != "layer119" {
		t.Fatalf("blob: got %d %s", resp.StatusCode, body)
	}
	resp, body = h.get(t, "GET", localPath+"/tags/list", "cluster", "s3cret")
	var out struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	json.Unmarshal([]byte(body), &out)
	if resp.StatusCode != 200 || out.Name != "team-ai/models/server" || strings.Join(out.Tags, ",") != "v1,v2" {
		t.Fatalf("tags: got %d %s", resp.StatusCode, body)
	}
}

func TestPassThroughKeepsVirtualReposFirst(t *testing.T) {
	h := setup(t, `,"passThrough":true`)
	// A real org with the same name as the virtual key must NOT win:
	// redhat-operators/... still resolves through the virtual repo.
	h.q.repos["redhat-operators/openshift-pipelines/controller"] = &fakeRepo{
		manifests: map[string]string{"latest": `{"tag":"real-org"}`},
	}
	_, body := h.get(t, "GET", repoPath+"/manifests/latest", "cluster", "s3cret")
	if body != `{"tag":"1.20"}` {
		t.Fatalf("virtual repo must take precedence over pass-through, got %s", body)
	}
}

func TestPassThroughNotFoundAndPermissions(t *testing.T) {
	h := setup(t, `,"passThrough":true`)
	addLocalOrg(h)
	resp, body := h.get(t, "GET", "/v2/team-ai/missing/manifests/v1", "cluster", "s3cret")
	if resp.StatusCode != 404 || !strings.Contains(body, "not found: team-ai/missing") {
		t.Fatalf("missing repo: got %d %s", resp.StatusCode, body)
	}
	resp, body = h.get(t, "GET", "/v2/team-ai/missing/tags/list", "cluster", "s3cret")
	if resp.StatusCode != 404 || !strings.Contains(body, "repository not found: team-ai/missing") {
		t.Fatalf("missing repo tags: got %d %s", resp.StatusCode, body)
	}
	// The caller's own Quay permissions still apply.
	h.q.denied["cluster|team-ai/models/server"] = true
	resp, _ = h.get(t, "GET", localPath+"/manifests/v1", "cluster", "s3cret")
	if resp.StatusCode == 200 {
		t.Fatal("a user Quay refuses must not get the manifest through pass-through")
	}
	// Still read-only.
	resp, _ = h.get(t, "POST", localPath+"/blobs/uploads/", "cluster", "s3cret")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("push must stay refused, got %d", resp.StatusCode)
	}
}

func TestPassThroughMetricsHaveEmptyVirtual(t *testing.T) {
	h := setup(t, `,"passThrough":true`)
	addLocalOrg(h)
	h.get(t, "GET", localPath+"/manifests/v1", "cluster", "s3cret")
	resp, err := http.Get(h.proxy.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	want := `quay_virtual_repos_upstream_total{virtual="",org="team-ai",kind="manifest",result="hit"} 1`
	if !strings.Contains(string(b), want) {
		t.Fatalf("metrics missing %s\n%s", want, b)
	}
}
