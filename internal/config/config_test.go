// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package config

import "testing"

func TestResolveLongestPrefix(t *testing.T) {
	c, err := Parse([]byte(`{"upstream":"https://q","virtualRepos":{"ops":["a"],"ops/special":["b"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	_, cands, _ := c.Resolve("ops/special/x")
	if cands[0] != "b/x" {
		t.Fatalf("longest prefix should win, got %v", cands)
	}
	_, cands, _ = c.Resolve("ops/other/x")
	if cands[0] != "a/other/x" {
		t.Fatalf("got %v", cands)
	}
	if _, _, ok := c.Resolve("opsx/y"); ok {
		t.Fatal("prefix must match on a path boundary")
	}
}

func TestParseRejectsBadConfig(t *testing.T) {
	bad := map[string]string{
		"no scheme":        `{"upstream":"quay.local","virtualRepos":{"a":["b"]}}`,
		"credentials":      `{"upstream":"https://u:p@quay.local","virtualRepos":{"a":["b"]}}`,
		"uppercase key":    `{"upstream":"https://q","virtualRepos":{"RedHat":["b"]}}`,
		"traversal":        `{"upstream":"https://q","virtualRepos":{"a":["../b"]}}`,
		"duplicate org":    `{"upstream":"https://q","virtualRepos":{"a":["b","b"]}}`,
		"empty list":       `{"upstream":"https://q","virtualRepos":{"a":[]}}`,
		"unknown field":    `{"upstream":"https://q","virtualRepos":{"a":["b"]},"typo":1}`,
		"trailing garbage": `{"upstream":"https://q","virtualRepos":{"a":["b"]}} {}`,
	}
	for name, cfg := range bad {
		if _, err := Parse([]byte(cfg)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestResolvePassThrough(t *testing.T) {
	off, err := Parse([]byte(`{"upstream":"https://q","virtualRepos":{"ops":["a"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if off.PassThrough {
		t.Fatal("passThrough must be off by default")
	}
	if _, _, ok := off.Resolve("local/app"); ok {
		t.Fatal("without passThrough a name under no key must not resolve")
	}
	on, err := Parse([]byte(`{"upstream":"https://q","virtualRepos":{"ops":["a"]},"passThrough":true}`))
	if err != nil {
		t.Fatal(err)
	}
	key, cands, ok := on.Resolve("local/app")
	if !ok || key != "" || len(cands) != 1 || cands[0] != "local/app" {
		t.Fatalf("pass-through should resolve to itself with an empty key, got %q %v %v", key, cands, ok)
	}
	key, cands, _ = on.Resolve("ops/x")
	if key != "ops" || cands[0] != "a/x" {
		t.Fatalf("virtual repos must still win, got %q %v", key, cands)
	}
}

func TestUpstreamWithAPathIsRejected(t *testing.T) {
	if _, err := Parse([]byte(`{"upstream":"https://quay.example.com/prefix","virtualRepos":{"a":["b"]}}`)); err == nil {
		t.Fatal("an upstream with a path must be rejected")
	}
	if _, err := Parse([]byte(`{"upstream":"https://quay.example.com/","virtualRepos":{"a":["b"]}}`)); err != nil {
		t.Fatalf("a trailing slash is still fine: %v", err)
	}
}
