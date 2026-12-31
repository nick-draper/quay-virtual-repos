// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// A next-page link that cannot be followed must not shorten the tag list.
// The proxy already refuses to answer with a part of the list when an org
// fails; a list cut short after its first page is the same harm.
func TestTagsNextLinkToAnotherHostIsNotAShortList(t *testing.T) {
	h := setup(t, "")
	h.q.tagsLinkBase = "https://other.example"
	resp, body := h.get(t, "GET", repoPath+"/tags/list", "cluster", "s3cret")
	if resp.StatusCode != 502 {
		t.Fatalf("want 502, got %d with a list cut short: %s", resp.StatusCode, body)
	}
}

// When Quay cannot be reached at all, asking the next org cannot help: it is
// the same Quay. A pull by digest must give up after the first org, so the
// client moves on to its next mirror at once. Asking every org multiplies
// the wait by the number of orgs, and each wait can be a full timeout.
func TestUnreachableQuayIsAskedOncePerPullByDigest(t *testing.T) {
	h := setup(t, "")
	orgs := []string{"pipelines-1-20", "pipelines-1-19", "pipelines-1-18", "pipelines-1-17", "pipelines-1-16", "pipelines-1-15"}
	cfg := fmt.Sprintf(`{"upstream":%q,"virtualRepos":{"redhat-operators":["%s"]}}`, h.q.srv.URL, strings.Join(orgs, `","`))
	if err := os.WriteFile(h.cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.store.Reload(true); err != nil {
		t.Fatal(err)
	}
	// One good pull first, so the proxy knows the token endpoint, as a
	// running proxy does.
	if resp, _ := h.get(t, "GET", repoPath+"/manifests/"+d119, "cluster", "s3cret"); resp.StatusCode != 200 {
		t.Fatalf("pull before the outage: %d", resp.StatusCode)
	}

	h.q.dropConns.Store(true)
	resp, _ := h.get(t, "GET", repoPath+"/manifests/"+dNone, "cluster", "s3cret")
	if resp.StatusCode != 502 {
		t.Fatalf("Quay unreachable: want 502, got %d", resp.StatusCode)
	}
	// One org costs at most two requests: the token, then the manifest.
	if n := h.q.dropped.Load(); n > 2 {
		t.Fatalf("an unreachable Quay was asked %d times for one pull over %d orgs; want one org asked", n, len(orgs))
	}
}
