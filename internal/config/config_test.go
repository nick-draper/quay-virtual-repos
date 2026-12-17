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

func TestNamespaces(t *testing.T) {
	c, err := Parse([]byte(`{"upstream":"https://q","virtualRepos":{"x":["b","a"],"y":["a","c/sub"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	got := c.Namespaces()
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("got %v", got)
	}
}
