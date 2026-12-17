package regsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Action is one difference between the registries.
type Action struct {
	Repo   string `json:"repo"`
	Tag    string `json:"tag"`
	Kind   string `json:"kind"`   // missing | changed | extra | conflict
	From   string `json:"from"`   // registry that has the wanted content
	To     string `json:"to"`     // registry that needs it ("" for extra)
	Digest string `json:"digest"` // wanted digest, when known
	Have   string `json:"have,omitempty"`
	Result string `json:"result"` // pending | copied | failed | skipped | reported
	Error  string `json:"error,omitempty"`
}

// Report is the outcome of one run, written as JSON and summarised in the log.
type Report struct {
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished"`
	Source     string    `json:"source"`
	Dest       string    `json:"dest"`
	Mode       string    `json:"mode"`
	TwoWay     bool      `json:"twoWay"`
	Namespaces []string  `json:"namespaces"`
	Repos      int       `json:"repos"`
	Tags       int       `json:"tagsCompared"`
	InSync     int       `json:"tagsInSync"`
	Missing    int       `json:"missing"`
	Changed    int       `json:"changed"`
	Extra      int       `json:"extraOnDest"`
	Conflicts  int       `json:"conflicts"`
	Copied     int       `json:"copied"`
	Failed     int       `json:"failed"`
	Skipped    int       `json:"skipped"`
	Errors     []string  `json:"errors,omitempty"`
	Actions    []Action  `json:"actions"`
}

// Drift reports whether the registries differ in a way sync would fix.
func (r *Report) Drift() bool { return r.Missing+r.Changed+r.Conflicts > 0 }

// Copier copies one image reference between registries.
type Copier interface {
	Copy(ctx context.Context, srcRef, dstRef string) error
}

type Options struct {
	Source, Dest *Registry
	Namespaces   []string // orgs to keep in sync
	Repos        []string // optional explicit repo list; skips the catalog
	Sync         bool     // false: compare only
	TwoWay       bool     // also copy what only the destination has back to the source
	// OverwriteChanged lets a one-way sync repoint a destination tag that
	// differs from the source. Without it such tags are only reported.
	OverwriteChanged bool
	Concurrency      int // parallel compares
	CopyConcurrency  int // parallel copies
	MaxCopies        int // stop copying after this many (0 = no cap)
	Copier           Copier
	Log              *slog.Logger
}

// hexTag matches the project's convention for images that had no tag: the tag
// is the manifest digest's hex. Such a tag can only ever mean one manifest, so
// if it exists on both sides it is in sync without asking for digests.
var hexTag = regexp.MustCompile(`^[a-f0-9]{64}$`)

func Run(ctx context.Context, o Options) (*Report, error) {
	if o.Concurrency <= 0 {
		o.Concurrency = 8
	}
	if o.CopyConcurrency <= 0 {
		o.CopyConcurrency = 2
	}
	rep := &Report{Started: time.Now(), Source: o.Source.Host(), Dest: o.Dest.Host(), TwoWay: o.TwoWay,
		Namespaces: o.Namespaces, Mode: "compare", Actions: []Action{}}
	if o.Sync {
		rep.Mode = "sync"
	}

	repos, err := listRepos(ctx, o)
	if err != nil {
		return rep, err
	}
	rep.Repos = len(repos)
	o.Log.Info("comparing", "source", rep.Source, "dest", rep.Dest, "namespaces", o.Namespaces, "repos", len(repos))

	// Compare every repo, a few at a time.
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, o.Concurrency)
	for _, repo := range repos {
		wg.Add(1)
		sem <- struct{}{}
		go func(repo string) {
			defer wg.Done()
			defer func() { <-sem }()
			acts, compared, same, err := compareRepo(ctx, o, repo)
			mu.Lock()
			defer mu.Unlock()
			rep.Tags += compared
			rep.InSync += same
			rep.Actions = append(rep.Actions, acts...)
			if err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", repo, err))
			}
		}(repo)
	}
	wg.Wait()
	sort.Slice(rep.Actions, func(i, j int) bool {
		a, b := rep.Actions[i], rep.Actions[j]
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		return a.Tag < b.Tag
	})
	for i := range rep.Actions {
		switch rep.Actions[i].Kind {
		case "missing":
			rep.Missing++
		case "changed":
			rep.Changed++
		case "extra":
			rep.Extra++
		case "conflict":
			rep.Conflicts++
		}
	}

	if o.Sync {
		copyAll(ctx, o, rep)
	}
	rep.Finished = time.Now()
	if len(rep.Errors) > 0 {
		return rep, fmt.Errorf("%d repositories could not be compared; first: %s", len(rep.Errors), rep.Errors[0])
	}
	return rep, nil
}

func listRepos(ctx context.Context, o Options) ([]string, error) {
	inScope := func(repo string) bool {
		for _, ns := range o.Namespaces {
			if strings.HasPrefix(repo, ns+"/") {
				return true
			}
		}
		return false
	}
	set := map[string]struct{}{}
	if len(o.Repos) > 0 {
		for _, r := range o.Repos {
			if len(o.Namespaces) == 0 || inScope(r) {
				set[r] = struct{}{}
			}
		}
	} else {
		if len(o.Namespaces) == 0 {
			return nil, errors.New("no namespaces to sync: give --namespaces, --vrepo-config or --repos-file")
		}
		regs := []*Registry{o.Source}
		if o.TwoWay {
			regs = append(regs, o.Dest)
		}
		for _, reg := range regs {
			all, err := reg.Catalog(ctx)
			if err != nil {
				return nil, err
			}
			for _, r := range all {
				if inScope(r) {
					set[r] = struct{}{}
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for r := range set {
		out = append(out, r)
	}
	sort.Strings(out)
	return out, nil
}

func compareRepo(ctx context.Context, o Options, repo string) (acts []Action, compared, same int, err error) {
	srcTags, err := o.Source.Tags(ctx, repo)
	if errors.Is(err, ErrNotFound) {
		srcTags, err = nil, nil
	}
	if err != nil {
		return nil, 0, 0, err
	}
	dstTags, err := o.Dest.Tags(ctx, repo)
	if errors.Is(err, ErrNotFound) {
		dstTags, err = nil, nil
	}
	if err != nil {
		return nil, 0, 0, err
	}
	dst := map[string]bool{}
	for _, t := range dstTags {
		dst[t] = true
	}
	src := map[string]bool{}
	for _, t := range srcTags {
		src[t] = true
	}
	srcName, dstName := o.Source.Host(), o.Dest.Host()

	for _, t := range srcTags {
		compared++
		if !dst[t] {
			d := ""
			if !hexTag.MatchString(t) {
				d, _ = o.Source.Digest(ctx, repo, t) // for the report only
			} else {
				d = "sha256:" + t
			}
			acts = append(acts, Action{Repo: repo, Tag: t, Kind: "missing", From: srcName, To: dstName, Digest: d, Result: "pending"})
			continue
		}
		if hexTag.MatchString(t) {
			same++
			continue
		}
		sd, err := o.Source.Digest(ctx, repo, t)
		if err != nil {
			return acts, compared, same, fmt.Errorf("source digest of %s: %w", t, err)
		}
		dd, err := o.Dest.Digest(ctx, repo, t)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return acts, compared, same, fmt.Errorf("dest digest of %s: %w", t, err)
		}
		switch {
		case sd == dd:
			same++
		case o.TwoWay:
			// Neither side is the authority in two-way mode, so a tag that
			// points at different images is a person's decision.
			acts = append(acts, Action{Repo: repo, Tag: t, Kind: "conflict", Digest: sd, Have: dd, Result: "reported"})
		default:
			acts = append(acts, Action{Repo: repo, Tag: t, Kind: "changed", From: srcName, To: dstName, Digest: sd, Have: dd, Result: "pending"})
		}
	}
	for _, t := range dstTags {
		if src[t] {
			continue
		}
		compared++
		if o.TwoWay {
			d := ""
			if hexTag.MatchString(t) {
				d = "sha256:" + t
			}
			acts = append(acts, Action{Repo: repo, Tag: t, Kind: "missing", From: dstName, To: srcName, Digest: d, Result: "pending"})
		} else {
			// Never deleted: the sync only adds. Reported so a person can decide.
			acts = append(acts, Action{Repo: repo, Tag: t, Kind: "extra", From: dstName, Result: "reported"})
		}
	}
	return acts, compared, same, nil
}

func copyAll(ctx context.Context, o Options, rep *Report) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, o.CopyConcurrency)
	queued := 0
	for i := range rep.Actions {
		a := &rep.Actions[i]
		if a.Result != "pending" {
			continue
		}
		if a.Kind == "changed" && !o.OverwriteChanged {
			a.Result = "skipped"
			a.Error = "tag mismatch; existing tags are not replaced"
			rep.Skipped++
			continue
		}
		if o.MaxCopies > 0 && queued >= o.MaxCopies {
			a.Result = "skipped"
			a.Error = "over --max-copies for this run"
			rep.Skipped++
			continue
		}
		if ctx.Err() != nil {
			a.Result = "skipped"
			a.Error = "run stopped: " + ctx.Err().Error()
			rep.Skipped++
			continue
		}
		queued++
		wg.Add(1)
		sem <- struct{}{}
		go func(a *Action) {
			defer wg.Done()
			defer func() { <-sem }()
			start := time.Now()
			err := o.Copier.Copy(ctx, a.From+"/"+a.Repo+":"+a.Tag, a.To+"/"+a.Repo+":"+a.Tag)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				a.Result, a.Error = "failed", err.Error()
				rep.Failed++
				o.Log.Error("copy failed", "repo", a.Repo, "tag", a.Tag, "to", a.To, "err", err)
				return
			}
			a.Result = "copied"
			rep.Copied++
			o.Log.Info("copied", "repo", a.Repo, "tag", a.Tag, "kind", a.Kind, "from", a.From, "to", a.To,
				"seconds", int(time.Since(start).Seconds()))
		}(a)
	}
	wg.Wait()
}
