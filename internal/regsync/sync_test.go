package regsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeReg is a registry with token auth, a paginated catalog and tag list,
// and manifest HEAD. repos: repo -> tag -> digest.
type fakeReg struct {
	srv   *httptest.Server
	mu    sync.Mutex
	repos map[string]map[string]string
	heads int
	fail  map[string]bool // repo -> 500 on tag list
}

func newFakeReg(t *testing.T) *fakeReg {
	f := &fakeReg{repos: map[string]map[string]string{}, fail: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeReg) put(repo, tag, digest string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.repos[repo] == nil {
		f.repos[repo] = map[string]string{}
	}
	f.repos[repo][tag] = digest
}

func page(all []string, r *http.Request, w http.ResponseWriter, path string) []string {
	sort.Strings(all)
	n := 2 // tiny pages so pagination is always exercised
	last := r.URL.Query().Get("last")
	var out []string
	for _, x := range all {
		if x > last && len(out) < n {
			out = append(out, x)
		}
	}
	if len(out) == n && out[n-1] != all[len(all)-1] {
		w.Header().Set("Link", fmt.Sprintf(`<%s?n=%d&last=%s>; rel="next"`, path, n, out[n-1]))
	}
	return out
}

func (f *fakeReg) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/v2/" {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/v2/auth",service="fake"`, f.srv.URL))
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/v2/auth" {
		u, p, _ := r.BasicAuth()
		if u != "sync" || p != "pw" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"token": "t:" + r.URL.Query().Get("scope"), "expires_in": 300})
		return
	}
	auth := r.Header.Get("Authorization")
	rest := strings.TrimPrefix(r.URL.Path, "/v2/")
	switch {
	case rest == "_catalog":
		if auth != "Bearer t:registry:catalog:*" {
			w.WriteHeader(401)
			return
		}
		var all []string
		for k := range f.repos {
			all = append(all, k)
		}
		json.NewEncoder(w).Encode(map[string]any{"repositories": page(all, r, w, "/v2/_catalog")})
	case strings.HasSuffix(rest, "/tags/list"):
		repo := strings.TrimSuffix(rest, "/tags/list")
		tags, ok := f.repos[repo]
		if auth != "Bearer t:repository:"+repo+":pull" || !ok {
			w.WriteHeader(401) // Quay: 401 for missing repos
			return
		}
		if f.fail[repo] {
			w.WriteHeader(500)
			return
		}
		var all []string
		for k := range tags {
			all = append(all, k)
		}
		json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": page(all, r, w, r.URL.Path)})
	case strings.Contains(rest, "/manifests/"):
		i := strings.LastIndex(rest, "/manifests/")
		repo, tag := rest[:i], rest[i+len("/manifests/"):]
		d, ok := f.repos[repo][tag]
		if !ok {
			w.WriteHeader(404)
			return
		}
		f.heads++
		w.Header().Set("Docker-Content-Digest", d)
		w.Header().Set("Content-Length", strconv.Itoa(2))
	default:
		w.WriteHeader(404)
	}
}

// fakeCopier applies the copy to the fake registries, like skopeo would.
type fakeCopier struct {
	regs   map[string]*fakeReg // host -> registry
	mu     sync.Mutex
	copies []string
	failOn string
}

func (c *fakeCopier) Copy(_ context.Context, srcRef, dstRef string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failOn != "" && strings.Contains(srcRef, c.failOn) {
		return errors.New("boom")
	}
	split := func(ref string) (host, repo, tag string) {
		host, rest, _ := strings.Cut(ref, "/")
		i := strings.LastIndex(rest, ":")
		return host, rest[:i], rest[i+1:]
	}
	sh, repo, tag := split(srcRef)
	dh, _, _ := split(dstRef)
	c.regs[sh].mu.Lock()
	d := c.regs[sh].repos[repo][tag]
	c.regs[sh].mu.Unlock()
	c.regs[dh].put(repo, tag, d)
	c.copies = append(c.copies, srcRef+" -> "+dstRef)
	return nil
}

const hexA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type env struct {
	src, dst *fakeReg
	copier   *fakeCopier
	opts     Options
}

func newEnv(t *testing.T) *env {
	src, dst := newFakeReg(t), newFakeReg(t)
	// In sync already.
	src.put("ops-4.20/quay/quay-rhel8", "v3.15", "sha256:111")
	dst.put("ops-4.20/quay/quay-rhel8", "v3.15", "sha256:111")
	src.put("ops-4.20/quay/quay-rhel8", hexA, "sha256:"+hexA)
	dst.put("ops-4.20/quay/quay-rhel8", hexA, "sha256:"+hexA)
	// Tag missing on dest; tag moved on source; tag only on dest.
	src.put("ops-4.20/quay/quay-rhel8", "v3.16", "sha256:222")
	src.put("ops-4.20/rhel9/postgresql", "latest", "sha256:new")
	dst.put("ops-4.20/rhel9/postgresql", "latest", "sha256:old")
	dst.put("ops-4.20/rhel9/postgresql", "retired", "sha256:999")
	// Whole repo missing on dest (several tags, to cross page boundaries).
	for i := 0; i < 5; i++ {
		src.put("ops-4.21/compliance/operator", fmt.Sprintf("v%d", i), fmt.Sprintf("sha256:c%d", i))
	}
	// Out of scope: must never be touched.
	src.put("platform/tool", "1.0", "sha256:abc")

	rs, _ := NewRegistry("source", src.srv.URL, "sync", "pw", http.DefaultClient)
	rd, _ := NewRegistry("dest", dst.srv.URL, "sync", "pw", http.DefaultClient)
	c := &fakeCopier{regs: map[string]*fakeReg{rs.Host(): src, rd.Host(): dst}}
	return &env{src: src, dst: dst, copier: c, opts: Options{
		Source: rs, Dest: rd, Namespaces: []string{"ops-4.20", "ops-4.21"},
		OverwriteChanged: true, Copier: c, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
}

func TestCompareReportsDriftAndCopiesNothing(t *testing.T) {
	e := newEnv(t)
	rep, err := Run(context.Background(), e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Repos != 3 || rep.Missing != 6 || rep.Changed != 1 || rep.Extra != 1 || rep.InSync != 2 {
		t.Fatalf("unexpected report: repos=%d missing=%d changed=%d extra=%d inSync=%d",
			rep.Repos, rep.Missing, rep.Changed, rep.Extra, rep.InSync)
	}
	if !rep.Drift() || len(e.copier.copies) != 0 {
		t.Fatal("compare mode must report drift and copy nothing")
	}
}

func TestSyncMakesDestMatchThenSecondRunIsClean(t *testing.T) {
	e := newEnv(t)
	e.opts.Sync = true
	rep, err := Run(context.Background(), e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Copied != 7 || rep.Failed != 0 {
		t.Fatalf("copied=%d failed=%d", rep.Copied, rep.Failed)
	}
	if e.dst.repos["ops-4.20/rhel9/postgresql"]["latest"] != "sha256:new" {
		t.Fatal("moved tag was not updated on dest")
	}
	if _, ok := e.dst.repos["ops-4.20/rhel9/postgresql"]["retired"]; !ok {
		t.Fatal("sync must never delete: dest-only tag is gone")
	}
	if _, ok := e.dst.repos["platform/tool"]; ok {
		t.Fatal("out-of-scope namespace was copied")
	}
	rep2, err := Run(context.Background(), e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Drift() || rep2.Copied != 0 {
		t.Fatalf("second run should be clean: missing=%d changed=%d copied=%d", rep2.Missing, rep2.Changed, rep2.Copied)
	}
}

func TestOverwriteOffLeavesChangedTagAlone(t *testing.T) {
	e := newEnv(t)
	e.opts.Sync, e.opts.OverwriteChanged = true, false
	rep, _ := Run(context.Background(), e.opts)
	if rep.Skipped != 1 || e.dst.repos["ops-4.20/rhel9/postgresql"]["latest"] != "sha256:old" {
		t.Fatalf("changed tag should be skipped: skipped=%d", rep.Skipped)
	}
}

func TestTwoWayCopiesBothDirectionsAndReportsConflicts(t *testing.T) {
	e := newEnv(t)
	e.opts.Sync, e.opts.TwoWay = true, true
	e.dst.put("ops-4.21/only-on-dest/img", "v1", "sha256:ddd")
	rep, err := Run(context.Background(), e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Conflicts != 1 || e.dst.repos["ops-4.20/rhel9/postgresql"]["latest"] != "sha256:old" {
		t.Fatal("two-way: a differing tag is a conflict and must not be overwritten")
	}
	if e.src.repos["ops-4.21/only-on-dest/img"]["v1"] != "sha256:ddd" ||
		e.src.repos["ops-4.20/rhel9/postgresql"]["retired"] != "sha256:999" {
		t.Fatal("two-way: dest-only content should be copied back to source")
	}
	if rep.Failed != 0 || rep.Copied != 8 {
		t.Fatalf("copied=%d failed=%d", rep.Copied, rep.Failed)
	}
}

func TestHexDigestTagsNeedNoManifestRequests(t *testing.T) {
	src, dst := newFakeReg(t), newFakeReg(t)
	for i := 0; i < 6; i++ {
		tag := strings.Repeat(fmt.Sprint(i), 64)
		src.put("ops/a/b", tag, "sha256:"+tag)
		dst.put("ops/a/b", tag, "sha256:"+tag)
	}
	rs, _ := NewRegistry("source", src.srv.URL, "sync", "pw", http.DefaultClient)
	rd, _ := NewRegistry("dest", dst.srv.URL, "sync", "pw", http.DefaultClient)
	rep, err := Run(context.Background(), Options{Source: rs, Dest: rd, Namespaces: []string{"ops"},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil || rep.InSync != 6 {
		t.Fatalf("err=%v inSync=%d", err, rep.InSync)
	}
	if src.heads+dst.heads != 0 {
		t.Fatalf("digest-named tags should be matched by name: %d manifest requests", src.heads+dst.heads)
	}
}

func TestCopyFailureAndMaxCopies(t *testing.T) {
	e := newEnv(t)
	e.opts.Sync = true
	e.copier.failOn = "compliance"
	rep, _ := Run(context.Background(), e.opts)
	if rep.Failed != 5 || rep.Copied != 2 {
		t.Fatalf("failed=%d copied=%d", rep.Failed, rep.Copied)
	}
	e2 := newEnv(t)
	e2.opts.Sync, e2.opts.MaxCopies = true, 3
	rep, _ = Run(context.Background(), e2.opts)
	if rep.Copied != 3 || rep.Skipped != 4 {
		t.Fatalf("max-copies: copied=%d skipped=%d", rep.Copied, rep.Skipped)
	}
}

func TestCompareErrorIsNotReportedAsInSync(t *testing.T) {
	e := newEnv(t)
	e.dst.fail["ops-4.20/quay/quay-rhel8"] = true
	rep, err := Run(context.Background(), e.opts)
	if err == nil || len(rep.Errors) != 1 {
		t.Fatalf("a repository that cannot be compared must fail the run: err=%v", err)
	}
}

func TestBadLoginIsAnError(t *testing.T) {
	e := newEnv(t)
	e.opts.Source.Pass = "wrong"
	if _, err := Run(context.Background(), e.opts); err == nil || !strings.Contains(err.Error(), "login refused") {
		t.Fatalf("want login error, got %v", err)
	}
}

func TestReposFileSkipsCatalog(t *testing.T) {
	e := newEnv(t)
	e.opts.Repos = []string{"ops-4.21/compliance/operator", "platform/tool"}
	rep, err := Run(context.Background(), e.opts)
	if err != nil || rep.Repos != 1 || rep.Missing != 5 {
		t.Fatalf("err=%v repos=%d missing=%d", err, rep.Repos, rep.Missing)
	}
}
